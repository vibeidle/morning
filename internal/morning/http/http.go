// Package http provides morning's HTTP service, routes, and input/output boundaries.
package http

import (
	"context"
	stderrors "errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/docs"
	"github.com/vibeidle/morning/internal/morning/webui"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Service owns an independent Gin Engine; call Run after registering routes and do not change routes while running.
type Service struct {
	fileLookupOnce  sync.Once
	fileLookupSlots chan struct{}
	fileLookupWait  time.Duration

	listenerMu      sync.Mutex
	listener        net.Listener
	listenerCancel  context.CancelFunc
	listenerContext context.Context
	listenerWG      sync.WaitGroup
	listenerErrors  []error
	listenerFailed  chan struct{}
	bindError       error
	rebindable      bool
	network         LANSharingService
	updateChecker   UpdateChecker

	socket       *http.Server
	socketDone   chan error
	socketCancel context.CancelFunc

	cfg      baseconf.HTTPConfig
	engine   *gin.Engine
	logs     *xlog.Loggers
	auth     Authentication
	openapi  []byte
	jwt      JWTService
	accounts AccountService
	keys     APIKeyService

	files             FileService
	settings          SettingService
	storages          StorageService
	catalog           CatalogService
	mcp               MCPService
	mcpFullOnce       sync.Once
	mcpFullHandler    http.Handler
	mcpCompactOnce    sync.Once
	mcpCompactHandler http.Handler
	library           LibraryService
	plugins           PluginService
	pluginViews       PluginViewService
	views             ViewService
	ai                AIService
	executions        ExecutionService
	agentSessions     AgentSessionService

	bots        BotService
	automations AutomationService
	pipeline    PipelineService
	chat        ChatService
	entities    EntityService
	analyze     AnalyzeService

	links          LinkService
	channels       ChannelService
	localAgents    LocalAgentService
	outbox         OutboxService
	pendingActions PendingActionService
	attention      AttentionService
	events         EventService
	eventsHub      EventsHubService
	callTimeout    time.Duration
	// resolveLimit limits public POST /files requests by client address.
	resolveLimit *ipLimiter
	// web contains embedded console assets; page requests return unavailable when index.html is missing.
	web fs.FS
}

// Deps gathers the HTTP configuration, infrastructure, and domain services injected at assembly time.
type Deps struct {
	Config         baseconf.HTTPConfig
	Logs           *xlog.Loggers
	Auth           Authentication
	CallTimeout    time.Duration
	Accounts       AccountService
	Keys           APIKeyService
	JWT            JWTService
	Channels       ChannelService
	Outbox         OutboxService
	PendingActions PendingActionService
	Attention      AttentionService
	Events         EventService
	EventsHub      EventsHubService
	Files          FileService
	Settings       SettingService
	Storages       StorageService
	Catalog        CatalogService
	MCP            MCPService
	Library        LibraryService
	Plugins        PluginService
	PluginViews    PluginViewService
	Views          ViewService
	AI             AIService
	Executions     ExecutionService
	AgentSessions  AgentSessionService
	Bots           BotService
	Automations    AutomationService
	Pipeline       PipelineService
	Chat           ChatService
	Entities       EntityService
	Analyze        AnalyzeService
	Links          LinkService
	LocalAgents    LocalAgentService
	LANSharing     LANSharingService
	UpdateChecker  UpdateChecker
	Rebindable     bool
}

// New validates HTTP configuration and constructs routes without opening a listener or changing Gin's global mode.
func New(deps Deps) (*Service, error) {
	if err := deps.Config.Validate(); err != nil {
		return nil, err
	}
	if deps.Logs == nil {
		return nil, errors.ErrInvalidArgument.New("HTTP loggers are required.")
	}
	if deps.Auth == nil {
		return nil, errors.ErrInvalidArgument.New("HTTP authentication is required.")
	}
	document, err := docs.OpenAPI(deps.Auth.CookieName(), version.Current())
	if err != nil {
		return nil, err
	}
	s := &Service{
		cfg:            deps.Config,
		engine:         newEngine(deps.Logs, deps.Config.TrustedProxies),
		logs:           deps.Logs,
		auth:           deps.Auth,
		openapi:        document,
		jwt:            deps.JWT,
		accounts:       deps.Accounts,
		keys:           deps.Keys,
		files:          deps.Files,
		settings:       deps.Settings,
		storages:       deps.Storages,
		catalog:        deps.Catalog,
		mcp:            deps.MCP,
		library:        deps.Library,
		plugins:        deps.Plugins,
		pluginViews:    deps.PluginViews,
		views:          deps.Views,
		ai:             deps.AI,
		executions:     deps.Executions,
		agentSessions:  deps.AgentSessions,
		bots:           deps.Bots,
		automations:    deps.Automations,
		pipeline:       deps.Pipeline,
		chat:           deps.Chat,
		entities:       deps.Entities,
		analyze:        deps.Analyze,
		links:          deps.Links,
		channels:       deps.Channels,
		localAgents:    deps.LocalAgents,
		outbox:         deps.Outbox,
		pendingActions: deps.PendingActions,
		attention:      deps.Attention,
		events:         deps.Events,
		eventsHub:      deps.EventsHub,
		network:        deps.LANSharing,
		updateChecker:  deps.UpdateChecker,
		rebindable:     deps.Rebindable,
		callTimeout:    deps.CallTimeout,
		resolveLimit:   newIPLimiter(resolveRate, resolveBurst),
		web:            webui.Assets(),
	}
	s.initRouter()
	if deps.Channels != nil {
		deps.Channels.SetHandler(s.channelHandler())
	}
	return s, nil
}

// SetLocalAgents injects the instance-owned local coding agent manager after the channel socket is listening.
func (s *Service) SetLocalAgents(v LocalAgentService) { s.localAgents = v }

// SetUpdateChecker overrides the release update checker (used by tests to avoid external network calls).
func (s *Service) SetUpdateChecker(v UpdateChecker) { s.updateChecker = v }

// Handler returns the same Gin Engine for tests or other transport adapters.
func (s *Service) Handler() http.Handler { return s.engine }

// Run runs the HTTP service synchronously and drains requests after cancellation; unexpected errors and cleanup failures return to the owner.
// Call once per instance; the caller owns the log lifecycle.
func (s *Service) Run(ctx context.Context) error { return s.RunReady(ctx, nil) }

// RunReady reports readiness after binding the HTTP listener.
func (s *Service) RunReady(ctx context.Context, ready func()) error {
	return s.runReady(ctx, ready, false)
}

// RunDesktop keeps the socket service alive after an app-owned listener fails to bind.
func (s *Service) RunDesktop(ctx context.Context, ready func()) error {
	return s.runReady(ctx, ready, true)
}

func (s *Service) runReady(ctx context.Context, ready func(), allowSocketOnly bool) error {
	if ctx.Err() != nil {
		return nil
	}
	s.listenerMu.Lock()
	s.listenerContext, s.listenerCancel = context.WithCancel(ctx)
	s.listenerFailed = make(chan struct{}, 1)
	if allowSocketOnly && s.network != nil && !s.network.State().HTTPEnabled {
		s.listener = nil
		s.bindError = nil
		s.logs.Service.Info().Msg("HTTP gateway disabled; desktop continues on the local socket")
		s.listenerMu.Unlock()
	} else {
		ln, err := s.listen(ctx, s.cfg.Addr, false)
		if err != nil && !allowSocketOnly {
			s.listenerContext = nil
			s.listenerCancel()
			s.listenerMu.Unlock()
			if ctx.Err() != nil && stderrors.Is(err, ctx.Err()) {
				return nil
			}
			return err
		}
		s.bindError = err
		if err == nil {
			s.startListener(ln)
		} else {
			xlog.WithError(s.logs.Service.Warn(), err).Msg("Browser access is unavailable; desktop continues on the local socket")
		}
		s.listenerMu.Unlock()
	}
	if ready != nil {
		ready()
	}
	select {
	case <-ctx.Done():
	case <-s.listenerFailed:
	}
	s.listenerMu.Lock()
	s.listenerContext = nil
	s.listenerCancel()
	s.listenerMu.Unlock()
	s.listenerWG.Wait()
	return stderrors.Join(s.listenerErrors...)
}

// newServer converts configured seconds to runtime deadlines and connects transport error logging.
func newServer(cfg baseconf.HTTPConfig, handler http.Handler, logger zerolog.Logger) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: time.Duration(cfg.ReadHeaderTimeoutSeconds) * time.Second,
		ReadTimeout: time.Duration(cfg.ReadTimeoutSeconds) * time.Second, WriteTimeout: time.Duration(cfg.WriteTimeoutSeconds) * time.Second,
		IdleTimeout: time.Duration(cfg.IdleTimeoutSeconds) * time.Second, MaxHeaderBytes: cfg.MaxHeaderBytes,
		ErrorLog: log.New(transportLog{logger}, "", 0),
	}
}

type transportLog struct{ logger zerolog.Logger }

// Write records transport failures without leaking requests or credentials through raw diagnostics.
func (l transportLog) Write(p []byte) (int, error) {
	l.logger.Error().Msg("HTTP transport error")
	return len(p), nil
}

// serve waits for shutdown and drains requests; after timeout cancellation, still wait for handlers to release resources.
// The shutdown signal stops admission without immediately canceling accepted requests.
func serve(ctx context.Context, server *http.Server, ln net.Listener, timeout time.Duration, logger zerolog.Logger) error {
	requests, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	// Shutdown/Close stop sockets but do not join canceled handlers or closing connections.
	// Keep bounded domain finalization alive and drain connection goroutines before returning.
	var active sync.WaitGroup
	var conns sync.WaitGroup
	var gate sync.Mutex
	stopping := false
	handler := server.Handler
	if handler == nil {
		handler = http.DefaultServeMux
	}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gate.Lock()
		if stopping {
			gate.Unlock()
			return
		}
		active.Add(1)
		gate.Unlock()
		defer active.Done()
		handler.ServeHTTP(w, r)
	})
	prevConnState := server.ConnState
	server.ConnState = func(nc net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			conns.Add(1)
		case http.StateHijacked, http.StateClosed:
			conns.Done()
		}
		if prevConnState != nil {
			prevConnState(nc, state)
		}
	}
	defer func() {
		gate.Lock()
		stopping = true
		gate.Unlock()
		cancelRequests()
		active.Wait()
		conns.Wait()
	}()
	server.BaseContext = func(net.Listener) context.Context { return requests }
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-done:
		done = nil
	}
	logger.Info().Msg("stopping HTTP service")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	retired := false
	if listener, ok := ln.(*drainingListener); ok {
		retired = listener.retired.Load()
	}
	if retired {
		cancel()
		shutdownCtx, cancel = retirementContext(ctx, timeout)
	}
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	if shutdownErr != nil && stderrors.Is(context.Cause(shutdownCtx), context.DeadlineExceeded) {
		shutdownErr = context.DeadlineExceeded
	}
	var closeErr error
	if shutdownErr != nil {
		cancelRequests()
		closeErr = server.Close()
	}
	if done != nil {
		serveErr = <-done
	}
	if stderrors.Is(serveErr, http.ErrServerClosed) || (ctx.Err() != nil || retired) && stderrors.Is(serveErr, net.ErrClosed) {
		serveErr = nil
	}
	shutdownFailure := errors.ErrInternal.Wrap(shutdownErr, "Could not shut down the HTTP service.")
	if stderrors.Is(shutdownErr, context.DeadlineExceeded) {
		shutdownFailure = errors.ErrDeadlineExceeded.Wrap(shutdownErr, "HTTP requests did not finish within the shutdown timeout.")
	}
	return stderrors.Join(
		errors.ErrUnavailable.Wrap(serveErr, "The HTTP listener stopped unexpectedly."),
		shutdownFailure,
		errors.ErrInternal.Wrap(closeErr, "Could not close HTTP connections."),
	)
}

// SuccessResp is the HTTP documentation DTO for ordinary success responses; base/http handles actual output centrally.
// Use a named data type to avoid Swag field overrides contaminating the shared response schema.
type SuccessResp[T any] struct {
	// Code is "ok" on success.
	Code string `json:"code" binding:"required" enums:"ok" example:"ok"`
	// Data is this endpoint's response data, omitted when absent.
	Data T `json:"data,omitempty"`
	// Message is an optional result description.
	Message string `json:"message,omitempty"`
}

// FailureResp documents errors with operation-specific optional data; base/http writes the response.
type FailureResp[T any] struct {
	// Code is a semantic dot-separated error identifier.
	Code string `json:"code" binding:"required"`
	// Data is supplementary information for this error, omitted when absent.
	Data *T `json:"data,omitempty"`
	// Message is an optional safe English error description.
	Message string `json:"message,omitempty"`
	// MessageParams carries safe scalar parameters (string or finite number) for UI localization.
	MessageParams map[string]any `json:"messageParams,omitempty"`
}

// LoopbackURL returns the bound IPv4 loopback address after readiness.
func (s *Service) LoopbackURL() (string, error) {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	if s.bindError != nil {
		return "", s.bindError
	}
	if s.listenerContext == nil {
		return "", errors.ErrUnavailable.New("The HTTP listener is not ready.")
	}
	if s.listener == nil {
		if s.network != nil && !s.network.State().HTTPEnabled {
			return "", errors.ErrUnavailable.New("HTTP gateway is turned off. Enable it in Settings > Network > Gateway to access Morning from a browser.")
		}
		return "", errors.ErrUnavailable.New("The HTTP listener is not ready.")
	}
	host, port, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		return "", errors.ErrUnavailable.New("The HTTP listener is not ready.")
	}
	ip := net.ParseIP(host)
	if ip == nil || (!ip.IsUnspecified() && host != "127.0.0.1") || host == "::1" {
		return "", errors.ErrUnavailable.New("The HTTP listener must accept IPv4 loopback connections for browser access.")
	}
	return "http://127.0.0.1:" + port + "/", nil
}
