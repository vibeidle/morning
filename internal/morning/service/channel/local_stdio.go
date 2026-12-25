package channel

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/internal/base/childprocess"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
	"github.com/vibeidle/morning/pkg/version"
)

type stdioMultiCloser struct {
	closers []io.Closer
}

func (c stdioMultiCloser) Close() error {
	for _, closer := range c.closers {
		if closer != nil {
			_ = closer.Close()
		}
	}
	return nil
}

func (m *Service) localStdioAttempt(ctx context.Context, child *localChild) string {
	m.mu.Lock()
	child.binding = nil
	child.ready = make(chan struct{})
	m.mu.Unlock()

	command := exec.Command(child.config.Command, child.config.Args...)
	command.Dir = child.config.Dir
	stdinPipe, err := command.StdinPipe()
	if err != nil {
		return "Could not create stdin pipe for the local Channel process."
	}
	stdoutPipe, err := command.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return "Could not create stdout pipe for the local Channel process."
	}
	stderr := &childStderr{ctx: ctx, channel: string(child.info.ID), output: child.config.Stderr}
	if child.config.RedactEnv {
		stderr.redact = childRedactor(child.config.Env)
	}
	command.Stderr = stderr
	fileRoot := child.config.FileRoot
	if fileRoot == "" && child.config.Dir != "" && filepath.IsAbs(child.config.Dir) {
		fileRoot = filepath.Join(child.config.Dir, "files")
	}
	for _, value := range append(os.Environ(), child.config.Env...) {
		key, _, _ := strings.Cut(value, "=")
		switch strings.ToUpper(key) {
		case "MORNING_CHANNEL_ADDRESS", "MORNING_CHANNEL_SUPERVISED", "MORNING_CHANNEL_TYPE", "MORNING_CHANNEL_ACCOUNT_ID", "MORNING_CHANNEL_TRANSPORT", "MORNING_CHANNEL_ID", "MORNING_CHANNEL_FILE_ROOT", "MORNING_INSTALLED_CHANNELS":
		default:
			command.Env = append(command.Env, value)
		}
	}
	command.Env = append(command.Env,
		"MORNING_CHANNEL_SUPERVISED=1",
		"MORNING_CHANNEL_TRANSPORT=stdio",
		"MORNING_CHANNEL_ID="+string(child.info.ID),
		"MORNING_CHANNEL_TYPE="+child.info.ChannelType,
		"MORNING_CHANNEL_ACCOUNT_ID="+child.info.AccountID,
	)
	if fileRoot != "" {
		command.Env = append(command.Env, "MORNING_CHANNEL_FILE_ROOT="+fileRoot)
	}
	if err := childprocess.Start(command); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return "Could not start the local Channel process."
	}

	disconnectGrace := child.config.Grace / 2
	signalGrace := child.config.Grace - disconnectGrace
	attemptCtx, cancelAttempt := context.WithCancel(context.Background())
	defer cancelAttempt()
	exited := make(chan error, 1)
	go func() {
		_, err := childprocess.Wait(command, attemptCtx.Done(), signalGrace)
		exited <- err
	}()
	waited := false

	lifetime, cancel := context.WithCancel(zerolog.Ctx(ctx).WithContext(context.Background()))
	b := &binding{
		info:              child.info,
		socket:            true,
		noHeartbeatExpiry: true,
		connecting:        true,
		heartbeat:         time.Now(),
		ctx:               lifetime,
		cancel:            cancel,
	}
	stream := channelrpc.NewStdioStream(stdoutPipe, stdinPipe, stdioMultiCloser{closers: []io.Closer{stdinPipe, stdoutPipe}})
	peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{
		Handler: func(reqCtx context.Context, method string, params jsontext.Value) (any, error) {
			return m.handleStdioInbound(reqCtx, b, method, params)
		},
	})
	b.session = peer

	var stopOnce sync.Once
	stopChild := func() {
		stopOnce.Do(func() {
			_ = peer.Close()
			m.disconnectChild(child)
			if !waited {
				if disconnectGrace > 0 {
					timer := time.NewTimer(disconnectGrace)
					select {
					case <-exited:
						timer.Stop()
						waited = true
					case <-timer.C:
					}
				}
				cancelAttempt()
				if !waited {
					<-exited
					waited = true
				}
			} else {
				cancelAttempt()
			}
			stderr.flush()
		})
	}
	defer stopChild()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ""
	}
	var replacedSession liveSession
	if current := m.bindings[child.info.ID]; current != nil {
		if current.online {
			current.online = false
			m.publishStatus(current, false)
		}
		current.cancel()
		replacedSession = current.session
	}
	m.bindings[child.info.ID] = b
	child.binding = b
	m.mu.Unlock()
	if replacedSession != nil {
		_ = replacedSession.Close()
	}

	probe, probeCancel := context.WithTimeout(ctx, 10*time.Second)
	defer probeCancel()
	if _, err := peer.Initialize(probe, channelrpc.InitializeParams{
		ProtocolVersion: channelrpc.Subprotocol,
		ClientInfo:      channelrpc.PeerInfo{Name: "morning", Version: version.Current()},
		Capabilities:    map[string]any{"streaming": true, "files": true, "localFiles": fileRoot != ""},
		ChannelID:       string(child.info.ID),
		ChannelType:     child.info.ChannelType,
		AccountID:       child.info.AccountID,
	}); err != nil {
		peerErr := peer.Err()
		stopChild()
		return stdioFailureDiagnostic(peerErr, stderr, "Local Channel stdio initialize failed.")
	}

	client := channelclient.NewRPC(peer, m.timeout, channelclient.RPCOptions{
		LocalFileRoot:          fileRoot,
		DisableChunkedFileRead: true,
	})
	if err := m.prepareClient(probe, child.info.ID, b, client); err != nil {
		peerErr := peer.Err()
		stopChild()
		return stdioFailureDiagnostic(peerErr, stderr, "Local Channel stdio startup probe failed.")
	}

	pingInterval := child.config.PingInterval
	if pingInterval <= 0 {
		pingInterval = HeartbeatInterval
	}
	pingTicker := time.NewTicker(pingInterval)
	defer pingTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ""
		case <-exited:
			waited = true
			stderr.flush()
			if diag := stdioProtocolDiagnostic(peer.Err()); diag != "" {
				return diag
			}
			if failure := stderr.Failure(); failure != "" {
				return failure
			}
			return "Local Channel exited unexpectedly."
		case <-peer.Done():
			peerErr := peer.Err()
			stopChild()
			return stdioFailureDiagnostic(peerErr, stderr, "Local Channel stdio connection closed.")
		case <-pingTicker.C:
			pingCtx, pingCancel := context.WithTimeout(ctx, 10*time.Second)
			err := peer.Ping(pingCtx)
			pingCancel()
			if err != nil {
				peerErr := peer.Err()
				stopChild()
				return stdioFailureDiagnostic(peerErr, stderr, "Local Channel stdio ping timed out.")
			}
		}
	}
}

func stdioProtocolDiagnostic(err error) string {
	switch {
	case stderrors.Is(err, channelrpc.ErrProtocolViolation):
		return "Protocol error: non-JSON output on stdout."
	case stderrors.Is(err, channelrpc.ErrMessageTooLarge):
		return "Protocol error: oversized message on stdout."
	default:
		return ""
	}
}

func stdioFailureDiagnostic(peerErr error, stderr *childStderr, fallback string) string {
	if diag := stdioProtocolDiagnostic(peerErr); diag != "" {
		return diag
	}
	if stderr != nil {
		if failure := stderr.Failure(); failure != "" {
			return failure
		}
	}
	return fallback
}

func (m *Service) handleStdioInbound(ctx context.Context, b *binding, method string, params jsontext.Value) (any, error) {
	sessionCtx := context.WithValue(ctx, sessionKey{}, b)
	switch method {
	case channelrpc.MethodPing:
		return map[string]any{}, nil
	case channelrpc.MethodToolsChanged:
		return m.handleStdioDeclarationChanged(sessionCtx, b, event.ToolsChanged)
	case channelrpc.MethodResourcesListChanged:
		return m.handleStdioDeclarationChanged(sessionCtx, b, event.ResourcesChanged)
	case channelrpc.MethodEventsReport:
		return m.handleStdioEventsReport(sessionCtx, params)
	case channelrpc.MethodTasksReplace:
		return m.handleStdioTasksReplace(sessionCtx, params)
	default:
		return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "Method not found."}
	}
}

func (m *Service) handleStdioDeclarationChanged(ctx context.Context, b *binding, eventType string) (any, error) {
	info, ok := m.bindingInfo(b)
	if !ok {
		return nil, toRPCError(errors.ErrUnauthenticated, nil)
	}
	_, err := m.ReportEvent(ctx, base.ChannelEvent{
		ChannelType: info.ChannelType,
		AccountID:   info.AccountID,
		Type:        eventType,
		Data:        jsontext.Value("{}"),
	})
	if err != nil {
		return nil, toRPCError(err, nil)
	}
	return map[string]any{}, nil
}

func (m *Service) handleStdioEventsReport(ctx context.Context, params jsontext.Value) (any, error) {
	if len(params) > 1<<20 {
		return nil, &channelrpc.RPCError{Code: http.StatusRequestEntityTooLarge, Message: "Event batch exceeds 1 MiB."}
	}
	var req struct {
		Events []jsontext.Value `json:"events"`
	}
	if err := unmarshalObjectAllowUnknown(params, &req); err != nil {
		return nil, &channelrpc.RPCError{Code: http.StatusBadRequest, Message: "Invalid event batch payload."}
	}
	results, err := m.ReportRawEventBatch(ctx, req.Events)
	if err != nil {
		if results != nil {
			return nil, toRPCError(err, stdioEventResultsPayload(results))
		}
		return nil, toRPCError(err, nil)
	}
	return stdioEventResultsPayload(results), nil
}

func stdioEventResultsPayload(results []model.EventReportResult) map[string]any {
	type eventResult struct {
		Notification string `json:"notification"`
		Reason       string `json:"reason,omitempty"`
	}
	out := make([]eventResult, len(results))
	for i, res := range results {
		out[i] = eventResult{Notification: string(res.Notification), Reason: res.Reason}
	}
	return map[string]any{"events": out}
}

func (m *Service) handleStdioTasksReplace(ctx context.Context, params jsontext.Value) (any, error) {
	if len(params) > model.MaxChannelTaskBodyBytes {
		return nil, &channelrpc.RPCError{Code: http.StatusRequestEntityTooLarge, Message: "Task report exceeds 1 MiB."}
	}
	items, err := model.ParseChannelTasksJSON(params)
	if err != nil {
		return nil, toRPCError(err, nil)
	}
	if err := m.ReportTasks(ctx, items); err != nil {
		return nil, toRPCError(err, nil)
	}
	return map[string]any{}, nil
}

func unmarshalObjectAllowUnknown(raw jsontext.Value, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.ErrInvalidArgument
	}
	return json.Unmarshal(trimmed, target, jsontext.AllowDuplicateNames(false))
}

func toRPCError(err error, partial any) *channelrpc.RPCError {
	report := errors.Describe(err)
	status := errhttp.Status(report.Kind)
	msg := report.Detail
	if msg == "" {
		msg = report.Message
	}
	payload := struct {
		Code string `json:"code"`
		Data any    `json:"data,omitempty"`
	}{Code: report.Code, Data: partial}
	data, _ := json.Marshal(payload)
	return &channelrpc.RPCError{
		Code:    status,
		Message: msg,
		Data:    data,
	}
}
