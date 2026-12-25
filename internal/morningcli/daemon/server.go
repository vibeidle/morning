package daemon

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelpkg "github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
	"github.com/vibeidle/morning/pkg/version"
)

// server holds read-only runtime state within the daemon process; configuration is read only at startup.
type server struct {
	// browserAddress is set only for the service's socket, never the standalone collector's.
	browserAddress func(context.Context) (string, error)
	service        bool
	cfg            config.Config
	home           string
	startedAt      time.Time
	nonce          string
	logger         zerolog.Logger
	stopOnce       sync.Once
	stopping       chan struct{}
	// store is the local identity/index store; nil occurs only in test doubles that bypass daemon.Run.
	store *store.Store
	// scanner schedules indexing; status reports unknown when it is nil.
	scanner *scan.Scheduler
	// query reads the read-only sessions.db projection; read routes fail explicitly when it is nil.
	query *query.Reader
	// agents lists the available provider names registered at startup.
	agents []string
	// channel is the SDK connection; nil occurs only in test doubles that bypass daemon.Run.
	channel *channelpkg.Service
	// platform accesses morning /api/v1; nil means no APIKey, and Channel browsing commands fail explicitly.
	platform *platform.Client
	// platformMu protects platform status from asynchronous verification after startup.
	platformMu    sync.RWMutex
	platformState ipc.ComponentStatus
}

func (s *server) mux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /v1/status", s.handleStatus)
	mux.HandleFunc("POST /v1/stop", s.handleStop)
	mux.HandleFunc("POST /v1/route", s.handleRoute)
	if s.browserAddress != nil {
		mux.HandleFunc("GET /v1/browser-address", func(w http.ResponseWriter, r *http.Request) {
			address, err := s.browserAddress(r.Context())
			if err != nil {
				respondRouteError(w, err)
				return
			}
			respond(w, http.StatusOK, ipc.CodeOK, ipc.BrowserAddress{URL: address}, "")
		})
	}
	return mux
}

func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	respond(w, http.StatusOK, ipc.CodeOK, ipc.Health{
		PID:     os.Getpid(),
		Version: version.Current(),
		Nonce:   s.nonce,
	}, "")
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	respond(w, http.StatusOK, ipc.CodeOK, s.status(r.Context()), "")
}

// handleStop acknowledges the request before signaling Run to drain in-flight requests.
func (s *server) handleStop(w http.ResponseWriter, _ *http.Request) {
	respond(w, http.StatusOK, ipc.CodeOK, nil, "")
	s.stopOnce.Do(func() { close(s.stopping) })
}

func (s *server) handleRoute(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		respondEnvelope(w, http.StatusBadRequest, ipc.Envelope{
			Code:      ipc.CodeBadRequest,
			Message:   "Cannot read the route request",
			ErrorCode: errors.Describe(errors.ErrBadRequest).Code,
		}, nil)
		return
	}
	var req route.Request
	if err := json.Unmarshal(raw, &req); err != nil || req.Route.Resource == "" || req.Route.Scope == "" {
		respondEnvelope(w, http.StatusBadRequest, ipc.Envelope{
			Code:      ipc.CodeBadRequest,
			Message:   "Invalid route request",
			ErrorCode: errors.Describe(errors.ErrBadRequest).Code,
		}, nil)
		return
	}
	value, err := s.readRoute(r.Context(), req)
	if err != nil {
		respondRouteError(w, err)
		return
	}
	respond(w, http.StatusOK, ipc.CodeOK, value, "")
}

// readRoute dispatches local and remote Channel read-only paths; write actions remain explicitly unimplemented.
func (s *server) readRoute(ctx context.Context, req route.Request) (any, error) {
	if req.Route.Action != "" {
		return nil, ErrNotImplemented
	}
	switch req.Route.Scope {
	case route.ScopeLocal:
		return s.readLocalRoute(ctx, req)
	case route.ScopeChannel:
		return s.readChannelRoute(ctx, req)
	default:
		return nil, ErrNotImplemented
	}
}

// readLocalRoute reads only the local sessions.db projection.
func (s *server) readLocalRoute(ctx context.Context, req route.Request) (any, error) {
	if s.query == nil {
		return nil, errors.ErrInternal.New("The local index reader is not available")
	}
	q := req.Query
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	switch req.Route.Resource {
	case route.ResourceSession:
		if req.Route.List {
			if len(req.Route.IDs) != 0 {
				return nil, errors.ErrInvalidArgument.New("The session list path cannot include an ID")
			}
			return s.query.ListSessions(ctx, query.SessionOptions{
				PageOptions: pageOptions(q),
				Filter:      text(q.Filter),
			})
		}
		if len(req.Route.IDs) != 1 {
			return nil, errors.ErrInvalidArgument.New("A session detail path requires one session ID")
		}
		return s.query.GetSession(ctx, req.Route.IDs[0])
	case route.ResourceMessage:
		if req.Route.List {
			if len(req.Route.IDs) != 1 {
				return nil, errors.ErrInvalidArgument.New("A message list path requires one session ID")
			}
			return s.query.ListMessages(ctx, req.Route.IDs[0], query.MessageOptions{
				PageOptions: pageOptions(q),
				Subsession:  text(q.Subsession),
				Sender:      text(q.Sender),
				Start:       text(q.Start),
				End:         text(q.End),
				Type:        text(q.Type),
				Keyword:     text(q.Keyword),
			})
		}
		if len(req.Route.IDs) != 2 {
			return nil, errors.ErrInvalidArgument.New("A message detail path requires a session and message ID")
		}
		return s.query.GetMessage(ctx, req.Route.IDs[0], req.Route.IDs[1])
	case route.ResourceSubmessage:
		if !req.Route.List || len(req.Route.IDs) != 2 {
			return nil, errors.ErrInvalidArgument.New("A submessage list path requires a session and message ID")
		}
		return s.query.ListSubmessages(ctx, req.Route.IDs[0], req.Route.IDs[1], pageOptions(q))
	case route.ResourceSubsession:
		if req.Route.List || len(req.Route.IDs) != 2 {
			return nil, errors.ErrInvalidArgument.New("A subsession detail path requires a session and subsession ID")
		}
		return s.query.GetSubsession(ctx, req.Route.IDs[0], req.Route.IDs[1])
	default:
		return nil, ErrNotImplemented
	}
}

// readChannelRoute reads Channel resources from the connected morning instance and explicitly rejects requests without APIKey.
func (s *server) readChannelRoute(ctx context.Context, req route.Request) (any, error) {
	if s.platform == nil {
		return nil, platform.ErrMissingAPIKey
	}
	q := req.Query
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	channelID := req.Route.ChannelID
	if channelID != "" {
		var err error
		channelID, err = s.platform.ResolveChannel(ctx, channelID)
		if err != nil {
			return nil, err
		}
	}
	if req.Route.Resource != route.ResourceChannel && channelID == "" {
		return nil, errors.ErrInvalidArgument.New("A Channel ID is required")
	}
	switch req.Route.Resource {
	case route.ResourceChannel:
		if req.Route.List {
			if channelID != "" || len(req.Route.IDs) != 0 {
				return nil, errors.ErrInvalidArgument.New("The Channel list path cannot include an ID")
			}
			page, err := s.platform.Channels(ctx, platformPageOptions(q))
			if err != nil {
				return nil, err
			}
			return page, nil
		}
		if len(req.Route.IDs) != 0 {
			return nil, errors.ErrInvalidArgument.New("A Channel detail path cannot include another ID")
		}
		value, fromBackup, err := s.platform.Channel(ctx, channelID)
		if err != nil {
			return nil, err
		}
		return detailData(value, fromBackup)
	case route.ResourceSession:
		if req.Route.List {
			if len(req.Route.IDs) != 0 {
				return nil, errors.ErrInvalidArgument.New("The session list path cannot include an ID")
			}
			return s.platform.Sessions(ctx, channelID, platformPageOptions(q), text(q.Filter))
		}
		if len(req.Route.IDs) != 1 {
			return nil, errors.ErrInvalidArgument.New("A session detail path requires one session ID")
		}
		value, fromBackup, err := s.platform.Session(ctx, channelID, req.Route.IDs[0])
		if err != nil {
			return nil, err
		}
		return detailData(value, fromBackup)
	case route.ResourceMessage:
		if req.Route.List {
			if len(req.Route.IDs) != 1 {
				return nil, errors.ErrInvalidArgument.New("A message list path requires one session ID")
			}
			return s.platform.Messages(ctx, channelID, req.Route.IDs[0], platform.MessageOptions{
				PageOptions:  platformPageOptions(q),
				SubsessionID: text(q.Subsession),
				SenderID:     text(q.Sender),
				Start:        text(q.Start),
				End:          text(q.End),
				Type:         text(q.Type),
				Keyword:      text(q.Keyword),
			})
		}
		if len(req.Route.IDs) != 2 {
			return nil, errors.ErrInvalidArgument.New("A message detail path requires a session and message ID")
		}
		value, fromBackup, err := s.platform.Message(ctx, channelID, req.Route.IDs[0], req.Route.IDs[1])
		if err != nil {
			return nil, err
		}
		return detailData(value, fromBackup)
	case route.ResourceSubmessage:
		if !req.Route.List || len(req.Route.IDs) != 2 {
			return nil, errors.ErrInvalidArgument.New("A submessage list path requires a session and message ID")
		}
		return s.platform.Submessages(ctx, channelID, req.Route.IDs[0], req.Route.IDs[1], platformPageOptions(q))
	case route.ResourceSubsession:
		if req.Route.List || len(req.Route.IDs) != 2 {
			return nil, errors.ErrInvalidArgument.New("A subsession detail path requires a session and subsession ID")
		}
		value, fromBackup, err := s.platform.Subsession(ctx, channelID, req.Route.IDs[0], req.Route.IDs[1])
		if err != nil {
			return nil, err
		}
		return detailData(value, fromBackup)
	case route.ResourceContact:
		if req.Route.List {
			if len(req.Route.IDs) != 0 {
				return nil, errors.ErrInvalidArgument.New("The contact list path cannot include an ID")
			}
			return s.platform.Contacts(ctx, channelID, platformPageOptions(q))
		}
		if len(req.Route.IDs) != 1 {
			return nil, errors.ErrInvalidArgument.New("A contact detail path requires one contact ID")
		}
		value, fromBackup, err := s.platform.Contact(ctx, channelID, req.Route.IDs[0])
		if err != nil {
			return nil, err
		}
		return detailData(value, fromBackup)
	case route.ResourceGroup:
		if req.Route.List {
			if len(req.Route.IDs) != 0 {
				return nil, errors.ErrInvalidArgument.New("The group list path cannot include an ID")
			}
			return s.platform.Groups(ctx, channelID, platformPageOptions(q))
		}
		if len(req.Route.IDs) != 1 {
			return nil, errors.ErrInvalidArgument.New("A group detail path requires one group ID")
		}
		value, fromBackup, err := s.platform.Group(ctx, channelID, req.Route.IDs[0])
		if err != nil {
			return nil, err
		}
		return detailData(value, fromBackup)
	case route.ResourceMember:
		if !req.Route.List || len(req.Route.IDs) != 1 {
			return nil, errors.ErrInvalidArgument.New("A member list path requires one group ID")
		}
		return s.platform.GroupMembers(ctx, channelID, req.Route.IDs[0], platformPageOptions(q))
	case route.ResourceTool:
		if req.Route.List {
			if len(req.Route.IDs) != 0 {
				return nil, errors.ErrInvalidArgument.New("The tool list path cannot include a name")
			}
			return s.platform.Tools(ctx, channelID)
		}
		if len(req.Route.IDs) != 1 {
			return nil, errors.ErrInvalidArgument.New("A tool detail path requires one tool name")
		}
		return s.platform.Tool(ctx, channelID, req.Route.IDs[0])
	default:
		return nil, ErrNotImplemented
	}
}

// detailData preserves all fields of a single record, adding fromBackup only for offline backups.
func detailData(value any, fromBackup bool) (any, error) {
	if !fromBackup {
		return value, nil
	}
	raw, err := json.Marshal(value, base.LocalTimes)
	if err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Cannot encode the daemon response")
	}
	var object map[string]jsontext.Value
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Cannot encode the daemon response")
	}
	object["fromBackup"] = jsontext.Value("true")
	return object, nil
}

func platformPageOptions(q route.Query) platform.PageOptions {
	return platform.PageOptions{Limit: q.Limit, After: stringValue(q.After), Before: stringValue(q.Before)}
}

func pageOptions(q route.Query) query.PageOptions {
	return query.PageOptions{Limit: q.Limit, After: stringValue(q.After), Before: stringValue(q.Before)}
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// respondRouteError maps query errors to the same HTTP/IPC code. Both data and human-readable diagnostics
// retain the source's safe reason, including record_too_large for an oversized local record.
func respondRouteError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotImplemented) {
		respondEnvelope(w, http.StatusNotImplemented, ipc.Envelope{
			Code:      ipc.CodeNotImplemented,
			Message:   ErrNotImplemented.Error(),
			ErrorCode: errors.Describe(ErrNotImplemented).Code,
		}, nil)
		return
	}
	report := errors.Describe(err)
	status := errhttp.Status(report.Kind)
	var data any
	reason := platform.ReasonOf(err)
	if reason == "" && errors.Is(err, query.ErrRecordTooLarge) {
		reason = "record_too_large"
	}
	if reason != "" {
		data = map[string]string{"reason": reason}
	}
	message := report.Message
	detail := report.Detail
	if report.Detail != "" {
		message += ": " + report.Detail
	}
	if reason != "" {
		message += " (reason: " + reason + ")"
		detail += " (reason: " + reason + ")"
	}
	respondEnvelope(w, status, ipc.Envelope{Code: status, Message: message, ErrorCode: report.Code, Detail: detail}, data)
}

// status reports only information this process actually knows; placeholder components include reasons rather than fabricating online status.
func (s *server) status(ctx context.Context) ipc.Status {
	if s.service {
		return ipc.Status{
			Daemon:   ipc.DaemonStatus{State: ipc.DaemonRunning, PID: os.Getpid(), Home: s.home, StartedAt: s.startedAt.Local().Format(time.RFC3339), Version: version.Current()},
			Index:    ipc.ComponentStatus{State: "disabled", Detail: "Use morning agent-session status for collector diagnostics"},
			Agents:   ipc.AgentsStatus{State: "disabled", Detail: "This service does not collect Agent history"},
			Channel:  ipc.ComponentStatus{State: ipc.ChannelOffline, Detail: "Agent session collection runs in a separate process"},
			Platform: ipc.ComponentStatus{State: ipc.PlatformAbsent, Detail: "Use morning agent-session status for remote API credentials"},
		}
	}
	platformStatus := s.platformComponent()
	index := ipc.ComponentStatus{State: ipc.IndexUnknown, Detail: "The local index is not available in this instance"}
	if s.scanner != nil {
		state, detail := s.scanner.Status()
		progress := s.scanner.Progress()
		index = ipc.ComponentStatus{State: string(state), Detail: detail, Progress: &ipc.IndexProgress{Indexed: progress.Indexed, Discovered: progress.Discovered, OldestIndexedAt: progress.OldestIndexedAt}}
	}
	diagnostics := ipc.Diagnostics{}
	if s.store != nil {
		if counts, err := s.store.Diagnostics(ctx); err == nil {
			orphans, failures, stale := counts.Orphans, counts.ParseFailures, counts.StaleSources
			diagnostics = ipc.Diagnostics{SkippedRecords: new(counts.SkippedRecords), Orphans: &orphans, ParseFailures: &failures, StaleSources: &stale, OrphanReasons: counts.OrphanReasons}
		}
	}
	if s.scanner != nil {
		mergeProviderOrphans(&diagnostics, s.scanner.OrphanReasons())
	}
	if s.query != nil {
		tooLarge := int(s.query.RecordTooLargeCount())
		diagnostics.RecordTooLarge = &tooLarge
	}
	channelStatus := ipc.ComponentStatus{State: ipc.ChannelOffline, Detail: "No Channel connection is made in this instance"}
	if s.channel != nil {
		channelStatus = channelComponent(s.channel.State())
	}
	return ipc.Status{
		Daemon: ipc.DaemonStatus{
			State:     ipc.DaemonRunning,
			PID:       os.Getpid(),
			Home:      s.home,
			StartedAt: s.startedAt.Local().Format(time.RFC3339),
			Version:   version.Current(),
		},
		Index:       index,
		Agents:      agentsStatus(s.agents),
		Channel:     channelStatus,
		Platform:    platformStatus,
		Diagnostics: diagnostics,
	}
}

// mergeProviderOrphans merges in-memory source diagnostics into index diagnostics, retaining the provider:<agent>:<reason> key prefix.
func mergeProviderOrphans(diagnostics *ipc.Diagnostics, providerOrphans map[string]int) {
	if len(providerOrphans) == 0 {
		return
	}
	total := 0
	if diagnostics.Orphans != nil {
		total = *diagnostics.Orphans
	}
	reasons := diagnostics.OrphanReasons
	if reasons == nil {
		reasons = make(map[string]int, len(providerOrphans))
	}
	for key, count := range providerOrphans {
		total += count
		reasons[key] += count
	}
	diagnostics.Orphans = &total
	diagnostics.OrphanReasons = reasons
}

// setPlatform records platform credential status from asynchronous verification after startup.
func (s *server) setPlatform(state, detail string) {
	s.platformMu.Lock()
	defer s.platformMu.Unlock()
	s.platformState = ipc.ComponentStatus{State: state, Detail: detail}
}

// platformComponent reports known credential status and does not claim verified before verification finishes.
func (s *server) platformComponent() ipc.ComponentStatus {
	s.platformMu.RLock()
	defer s.platformMu.RUnlock()
	if s.platformState.State != "" {
		return s.platformState
	}
	if s.platform == nil {
		return ipc.ComponentStatus{State: ipc.PlatformAbsent, Detail: "Channel browsing needs MORNING_AGENT_SESSION_API_KEY; set it and restart the daemon"}
	}
	return ipc.ComponentStatus{State: ipc.PlatformUnknown, Detail: "Platform credentials are not verified yet"}
}

// channelComponent maps SDK connection phases to status components; detail contains only fixed safe summaries.
func channelComponent(state channelpkg.ConnectionState) ipc.ComponentStatus {
	component := ipc.ComponentStatus{Detail: state.Error}
	switch state.Phase {
	case channelpkg.PhaseConnecting:
		component.State = ipc.ChannelConnecting
	case channelpkg.PhaseOnline:
		component.State = ipc.ChannelOnline
	case channelpkg.PhaseConflict:
		component.State = ipc.ChannelConflict
	case channelpkg.PhaseAuthFailed:
		component.State = ipc.ChannelAuthFailed
	default:
		component.State = ipc.ChannelOffline
	}
	return component
}

// agentsStatus reports only providers actually detected at startup; absent directories still yield ready with a reason.
func agentsStatus(agents []string) ipc.AgentsStatus {
	status := ipc.AgentsStatus{State: ipc.AgentsReady, Providers: agents}
	if len(agents) == 0 {
		status.Detail = "No supported agent history directories were found"
	}
	return status
}

// withProtocol requires every request to carry the same protocol version, suggesting a restart on mismatch.
func withProtocol(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(ipc.Header) != ipc.Version {
			respondEnvelope(w, http.StatusBadRequest, ipc.Envelope{
				Code:      ipc.CodeBadRequest,
				Message:   "IPC protocol mismatch; restart morning",
				ErrorCode: errors.Describe(ErrProtocolMismatch).Code,
			}, nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func respond(w http.ResponseWriter, status, code int, data any, message string) {
	respondEnvelope(w, status, ipc.Envelope{Code: code, Message: message}, data)
}

func respondEnvelope(w http.ResponseWriter, status int, envelope ipc.Envelope, data any) {
	if data != nil {
		raw, err := json.Marshal(data, base.LocalTimes)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		envelope.Data = raw
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(ipc.Header, ipc.Version)
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
