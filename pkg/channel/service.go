package channel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	stderrors "errors"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// Config binds one account for the service's lifetime.
type Config struct {
	// MorningURL is an HTTP(S) origin or unix:// followed by an absolute socket path.
	MorningURL string
	// Key is an API key with channelAccess permission for every HTTP request and reconnect; the Unix socket does not require it.
	Key string
	// Info is the account reported during registration.
	Info model.Info
	// Finger is a stable installation fingerprint, independent of account identity.
	Finger string
	// StateDir optionally saves registration identity and generated fingerprints for process restart.
	// The SDK names files by morning target, Channel type and account ID.
	StateDir string
}

// Service owns connections, never retries native operations or submitted events.
type Service struct {
	config             Config
	origin             string
	http               *http.Client
	mu                 sync.Mutex
	registration       model.Registration
	requestedChannelID string
	session            *tunnel.Session
	running            bool
	tools              map[string]registeredTool
	resources          map[string]registeredResource
	middleware         []func(http.Handler) http.Handler
	handler            func() http.Handler
	files              http.Handler
	// state is the latest connection phase and safe failure summary, protected by mu.
	state    ConnectionState
	tasks    []*Task
	taskWake chan struct{}
}

type sessionState struct {
	ChannelType  string             `json:"channelType"`
	AccountID    string             `json:"accountID"`
	MorningURL   string             `json:"morningURL"`
	Finger       string             `json:"finger"`
	Registration model.Registration `json:"registration"`
}

// New creates a Channel service; register tools and files before Run.
func New(config Config) (*Service, error) {
	origin, transport, err := morningTransport(config.MorningURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(config.Key) != config.Key || strings.ContainsFunc(config.Key, func(r rune) bool { return r < 32 || r == 127 }) {
		return nil, errors.ErrInvalidArgument.New("Invalid registration key.")
	}
	if !validKey(config.Info.ChannelType) || !validKey(config.Info.AccountID) {
		return nil, errors.ErrInvalidArgument.New("Channel type and account ID are required.")
	}
	if config.Info.SelfID != "" && !validKey(config.Info.SelfID) {
		return nil, errors.ErrInvalidArgument.New("Invalid self ID.")
	}
	if err := config.Info.Icon.Validate(); err != nil {
		return nil, err
	}
	config.MorningURL = strings.TrimRight(config.MorningURL, "/")
	r := &Service{config: config, tools: make(map[string]registeredTool), resources: make(map[string]registeredResource), http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, state: ConnectionState{Phase: PhaseOffline}}
	r.taskWake = make(chan struct{}, 1)
	r.origin = origin
	r.http.Transport = transport
	if config.StateDir != "" {
		raw, err := readSessionState(r.sessionFile())
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if err == nil {
			var state sessionState
			if err = json.Unmarshal(raw, &state, json.RejectUnknownMembers(true)); err != nil {
				return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid Channel session file.")
			}
			if state.MorningURL == config.MorningURL && state.ChannelType == config.Info.ChannelType && state.AccountID == config.Info.AccountID && (config.Finger == "" || config.Finger == state.Finger) {
				if state.Registration.ChannelID != "" && !validRegistration(state.Registration) {
					return nil, errors.ErrInvalidArgument.New("Invalid stored Channel session.")
				}
				r.registration = state.Registration
				r.requestedChannelID = state.Registration.ChannelID
				r.config.Finger = state.Finger
			}
		}
	}
	if r.config.Finger == "" {
		r.config.Finger = rand.Text()
	}
	if !validKey(r.config.Finger) || strings.ContainsAny(r.config.Finger, "\r\n") {
		return nil, errors.ErrInvalidArgument.New("Invalid fingerprint.")
	}
	return r, nil
}

// sessionFile keeps target and identity components out of filesystem paths.
func (r *Service) sessionFile() string {
	sum := sha256.Sum256([]byte(r.config.MorningURL + "\x00" + r.config.Info.ChannelType + "\x00" + r.config.Info.AccountID))
	return filepath.Join(r.config.StateDir, hex.EncodeToString(sum[:])+".json")
}

// Forget removes this target and identity's saved session and clears its in-memory registration.
// Stop Run before calling it; the next Run registers again. The installation fingerprint is retained.
// A missing session file is harmless. Removal failure leaves the in-memory registration unchanged.
func (r *Service) Forget() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return errors.ErrConflict.New("Stop the Channel before forgetting its session.")
	}
	if r.config.StateDir != "" {
		if err := os.Remove(r.sessionFile()); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	r.registration = model.Registration{}
	r.requestedChannelID = ""
	return nil
}

// post sends JSON through the public endpoint using Config.Key and the registered identity.
func (r *Service) post(ctx context.Context, path string, input any, reg model.Registration, output any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	if len(raw) > 1<<20 {
		return errors.ErrInvalidArgument.New("Request exceeds 1 MiB.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.origin+path, io.NopCloser(bytes.NewReader(raw)))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(raw))
	req.Header.Set("Content-Type", "application/json")
	if reg.ChannelID != "" {
		req.Header.Set("X-Channel-ID", reg.ChannelID)
		req.Header.Set("X-Finger", r.config.Finger)
	}
	if r.config.Key != "" && !strings.HasPrefix(r.config.MorningURL, "unix://") {
		req.Header.Set("Authorization", "Bearer "+r.config.Key)
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	return channelhttp.DecodeResponse(resp, output)
}

// readSessionState reads a regular session file without following links.
// It rejects links, other file types, and paths replaced during reading.
func readSessionState(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errors.ErrPermissionDenied.New("The Channel session file must be a regular file.")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return nil, errors.ErrPermissionDenied.New("The Channel session file changed while it was opened.")
	}
	return io.ReadAll(file)
}

// save atomically replaces the optional session file and updates in-memory authorization on success.
func (r *Service) save(reg model.Registration) error {
	if r.config.StateDir != "" {
		state := sessionState{ChannelType: r.config.Info.ChannelType, AccountID: r.config.Info.AccountID, MorningURL: r.config.MorningURL, Finger: r.config.Finger, Registration: reg}
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		if err = os.MkdirAll(r.config.StateDir, 0755); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(r.config.StateDir, ".channel-session-"+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		_, writeErr := f.Write(raw)
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		if err = os.Rename(f.Name(), r.sessionFile()); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.registration = reg
	if reg.ChannelID != "" {
		r.requestedChannelID = reg.ChannelID
	}
	r.mu.Unlock()
	return nil
}

func reconnectBackoffPolicy(morningURL string) (initial, maxBackoff, resetAfter time.Duration) {
	if strings.HasPrefix(morningURL, "unix://") {
		return 500 * time.Millisecond, 3 * time.Second, time.Second
	}
	return time.Second, 30 * time.Second, 5 * time.Second
}

// Run blocks until cancellation or a terminal connection failure. Reconnection uses Config.Key;
// an explicit credential rejection reports auth_failed. With MORNING_CHANNEL_SUPERVISED=1, any connection
// failure returns immediately without reconnecting. Cancellation closes all streams.
// Run publishes its final state before admitting another run. Retry messages use the logger supplied through ctx.
func (r *Service) Run(ctx context.Context) error {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return errors.ErrConflict
	}
	r.running = true
	r.mu.Unlock()
	defer func() {
		r.finishRun()
		r.mu.Lock()
		r.running = false
		r.tasks = nil
		r.mu.Unlock()
		r.http.CloseIdleConnections()
	}()
	initialBackoff, maxBackoff, resetAfter := reconnectBackoffPolicy(r.config.MorningURL)
	backoff := initialBackoff
	first := true
	for ctx.Err() == nil {
		if first {
			first = false
			r.setConnectionState(PhaseConnecting, "", false)
		}
		onlineAt, err := r.runConnection(ctx)
		if ctx.Err() != nil {
			return nil
		}
		phase, summary := connectionFailure(err)
		r.setConnectionState(phase, summary, true)
		if os.Getenv("MORNING_CHANNEL_SUPERVISED") == "1" {
			return err
		}
		if errors.Is(err, errors.ErrInvalidArgument) || errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrUnauthenticated) {
			return err
		}
		if !onlineAt.IsZero() && time.Since(onlineAt) >= resetAfter {
			backoff = initialBackoff
		}
		jitter, e := rand.Int(rand.Reader, big.NewInt(int64(backoff/2)+1))
		if e != nil {
			return e
		}
		delay := backoff/2 + time.Duration(jitter.Int64())
		event := zerolog.Ctx(ctx).Warn().Str("endpoint", r.config.MorningURL).Dur("retryIn", delay).Str("errorCode", errors.Describe(err).Code)
		if status, ok := stderrors.AsType[*channelhttp.StatusError](err); ok {
			event.Int("httpStatus", status.Status)
		}
		event.Msg("Channel connection failed; retrying")
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
	return nil
}

// runConnection restores or registers authorization, establishes a yamux connection, and maintains heartbeats.
// A 401 or 403 on the restored session's heartbeat requires fresh registration with the key.
func (r *Service) runConnection(ctx context.Context) (time.Time, error) {
	r.mu.Lock()
	reg := r.registration
	requestedChannelID := r.requestedChannelID
	r.mu.Unlock()
	if reg.ChannelID != "" {
		_, err := r.heartbeat(ctx, reg)
		if status, ok := stderrors.AsType[*channelhttp.StatusError](err); ok && (status.Status == 401 || status.Status == 403 || status.Status == 404) {
			if requestedChannelID == "" {
				requestedChannelID = reg.ChannelID
			}
			reg = model.Registration{}
			r.mu.Lock()
			r.registration = model.Registration{}
			r.requestedChannelID = requestedChannelID
			r.mu.Unlock()
		} else if err != nil {
			return time.Time{}, err
		}
	}
	if reg.ChannelID == "" {
		info := r.config.Info
		req := model.RegisterReq{ProtocolVersion: 1, Finger: r.config.Finger, ChannelType: info.ChannelType, AccountID: info.AccountID, SelfID: info.SelfID, DisplayName: info.DisplayName, AvatarURL: info.AvatarURL, Icon: info.Icon.Normalized(), Payload: info.Payload, RequestedChannelID: requestedChannelID}
		if err := r.post(ctx, "/api/channel", req, model.Registration{}, &reg); err != nil {
			if e, ok := stderrors.AsType[*channelhttp.StatusError](err); ok && (e.Status == 400 || e.Status == 401 || e.Status == 403) {
				return time.Time{}, errors.ErrUnauthenticated.Wrap(err, "Channel registration rejected.")
			}
			return time.Time{}, err
		}
		if !validRegistration(reg) {
			return time.Time{}, errors.ErrInvalidArgument.New("Invalid registration response.")
		}
		if err := r.save(reg); err != nil {
			return time.Time{}, err
		}
	}
	session, err := tunnel.DialClient(ctx, r.http, r.origin+"/api/channel/tunnel", r.connectionHeaders(reg))
	if err != nil {
		return time.Time{}, err
	}
	r.mu.Lock()
	r.session = session
	if len(r.tasks) > 0 {
		r.wakeTasks()
	}
	r.mu.Unlock()
	onlineAt := time.Now()
	r.setConnectionState(PhaseOnline, "", false)
	zerolog.Ctx(ctx).Info().Str("endpoint", r.config.MorningURL).Msg("Channel tunnel connected")
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		r.ServeHTTP(w, request.WithContext(WithChannelID(request.Context(), reg.ChannelID)))
	}), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	done := make(chan error, 1)
	go func() { done <- session.Serve(server) }()
	defer func() {
		r.mu.Lock()
		r.session = nil
		r.tasks = nil
		r.mu.Unlock()
		_ = server.Close()
		_ = session.Close()
		<-done
	}()
	ticker := time.NewTicker(time.Duration(reg.HeartbeatIntervalSeconds) * time.Second)
	defer ticker.Stop()
	taskTimer := time.NewTimer(TaskReportDelay)
	taskTimer.Stop()
	defer taskTimer.Stop()
	var taskTick <-chan time.Time
	var taskExpiry time.Time
	taskPending := false
	reportedTasks := make(map[string]*Task)
	for {
		select {
		case <-ctx.Done():
			return onlineAt, ctx.Err()
		case <-session.Done():
			return onlineAt, errors.ErrUnavailable
		case <-r.taskWake:
			if !taskPending {
				delay := TaskReportDelay
				if !taskExpiry.IsZero() {
					delay = min(delay, time.Until(taskExpiry))
				}
				taskTimer.Reset(delay)
				taskTick = taskTimer.C
				taskPending = true
			}
		case <-taskTick:
			taskTick, taskPending = nil, false
			taskExpiry = time.Time{}
			next, err := r.reportTasks(ctx, reportedTasks)
			if err != nil {
				return onlineAt, err
			}
			if !next.IsZero() {
				taskExpiry = next
				taskTimer.Reset(time.Until(next))
				taskTick = taskTimer.C
			}
		case <-ticker.C:
			alive, err := r.heartbeat(ctx, reg)
			if err != nil {
				return onlineAt, err
			}
			if !alive {
				return onlineAt, errors.ErrUnavailable
			}
		}
	}
}

// heartbeat keeps the registered connection alive.
func (r *Service) heartbeat(ctx context.Context, reg model.Registration) (bool, error) {
	var response model.HeartbeatResponse
	if err := r.post(ctx, "/api/channel/heartbeat", struct{}{}, reg, &response); err != nil {
		return false, err
	}
	return response.Alive, nil
}

// ChannelID returns the current registered identity; empty before registration.
func (r *Service) ChannelID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registration.ChannelID
}

// Report submits one fact as an event batch. Submission is never retried.
func (r *Service) Report(ctx context.Context, kind string, at *time.Time, data jsontext.Value) error {
	results, err := r.ReportEvents(ctx, []model.Event{{Type: kind, Time: at, Data: data}})
	if err != nil {
		return err
	}
	if results[0].Notification == "rejected" {
		if results[0].Reason != "" {
			return errors.ErrInvalidArgument.Newf("Event rejected: %s", results[0].Reason)
		}
		return errors.ErrInvalidArgument.New("Event rejected.")
	}
	return nil
}

// ReportEvents submits up to 200 events and retains processed results on failure.
func (r *Service) ReportEvents(ctx context.Context, events []model.Event) ([]model.EventResult, error) {
	if len(events) == 0 || len(events) > 200 {
		return nil, errors.ErrInvalidArgument.New("Expected 1 to 200 events.")
	}
	var response struct {
		Events []model.EventResult `json:"events"`
	}
	err := r.reportResult(ctx, "/api/channel/events", model.EventsReq{Events: events}, &response)
	if err == nil && len(response.Events) != len(events) {
		return response.Events, errors.ErrUpstream.New("Event result count does not match the batch.")
	}
	return response.Events, err
}

// ReportSyncDelta submits one delta; only accepted or duplicate acknowledge it.
func (r *Service) ReportSyncDelta(ctx context.Context, delta model.SyncDelta) (model.SyncStatus, error) {
	event, err := SyncDeltaEvent(delta)
	if err != nil {
		return "", err
	}
	results, err := r.ReportEvents(ctx, []model.Event{event})
	if err != nil {
		return "", err
	}
	status := model.SyncStatus(results[0].Notification)
	switch status {
	case model.SyncAccepted, model.SyncDuplicate, model.SyncConflict, model.SyncRejected:
		return status, nil
	default:
		return "", errors.ErrUpstream.New("Invalid sync.delta notification.")
	}
}

// reportResult sends a tunnel request and parses the result, returning an error when offline or over limit.
func (r *Service) reportResult(ctx context.Context, path string, input any, output any) error {
	r.mu.Lock()
	session := r.session
	r.mu.Unlock()
	if session == nil || session.IsClosed() {
		return errors.ErrUnavailable.New("Channel is offline.")
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	if len(raw) > 1<<20 {
		return errors.ErrInvalidArgument.New("Report exceeds 1 MiB.")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://morning.internal"+path, io.NopCloser(bytes.NewReader(raw)))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(raw))
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: session.Transport(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	return channelhttp.DecodeResponse(resp, output)
}

// validRegistration checks the session identity and heartbeat time limits required by a registration result.
func validRegistration(reg model.Registration) bool {
	return id.ValidCrockford(reg.ChannelID, "ch", 6, 26) && reg.HeartbeatIntervalSeconds >= 1 && reg.HeartbeatIntervalSeconds <= 300 && reg.HeartbeatTimeoutSeconds > reg.HeartbeatIntervalSeconds
}

// validKey checks source key length, UTF-8, and forbidden characters.
func validKey(v string) bool {
	return len(v) <= 512 && strings.TrimSpace(v) != "" && utf8.ValidString(v) && !strings.ContainsRune(v, 0)
}

// connectionHeaders carries identity separately from the API key, which is never persisted in StateDir.
func (r *Service) connectionHeaders(reg model.Registration) http.Header {
	headers := http.Header{"X-Channel-ID": {reg.ChannelID}, "X-Finger": {r.config.Finger}}
	if r.config.Key != "" && !strings.HasPrefix(r.config.MorningURL, "unix://") {
		headers.Set("Authorization", "Bearer "+r.config.Key)
	}
	return headers
}
