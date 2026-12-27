package mcpclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	stderrors "errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// ProtocolVersion is the MCP protocol version negotiated by Morning (supporting 2025-11-25 and earlier).
	ProtocolVersion = "2025-11-25"

	defaultIdleTimeout       = 10 * time.Minute
	defaultIdleSweepEvery    = 60 * time.Second
	defaultConnectTimeout    = 15 * time.Second
	defaultProbeTimeout      = 20 * time.Second
	defaultHardCallTimeout   = 10 * time.Minute
	defaultCallTimeoutSecs   = 60
	defaultMinTimeoutSeconds = 5
	maxCallTimeoutSeconds    = 600
	maxPaginationPages       = 64
	probeCloseGrace          = 50 * time.Millisecond
)

// ManagerOptions configures the MCP client connection pool and call timeouts.
type ManagerOptions struct {
	Version             string
	IdleTimeout         time.Duration
	IdleSweepEvery      time.Duration
	ConnectTimeout      time.Duration
	ProbeTimeout        time.Duration
	HardCallTimeout     time.Duration
	MaxResponseBytes    int64
	CallTimeoutUnit     time.Duration // defaults to time.Second; override in tests for fast watchdog checks
	MinTimeoutSeconds   int64         // defaults to 5
	MaxReconnectRetries int           // optional override for go-sdk StreamableClientTransport.MaxRetries (0 uses SDK default 5)
	OnSnapshotCommit    SnapshotCommitFunc
}

// Manager maintains lazy Streamable HTTP MCP sessions, idle eviction, progress-resetting
// call watchdogs, and stateless Probe execution.
type Manager struct {
	version             string
	idleTimeout         time.Duration
	idleSweepEvery      time.Duration
	connectTimeout      time.Duration
	probeTimeout        time.Duration
	hardCallTimeout     time.Duration
	maxResponseBytes    int64
	callTimeoutUnit     time.Duration
	minTimeoutSeconds   int64
	maxReconnectRetries int
	onSnapshotCommit    SnapshotCommitFunc

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup

	mu             sync.Mutex
	closed         bool
	nextGen        uint64
	slots          map[string]*serverSlot
	connecting     map[string]*pendingConnect
	invalidatedGen map[string]uint64

	progressSeq atomic.Uint64
}

type serverSlot struct {
	serverID      string
	gen           uint64
	configVersion int64
	configHash    string
	session       *mcp.ClientSession
	redactor      *SecretRedactor
	metaRedactor  *SecretRedactor
	progress      *progressRegistry
	slotCtx       context.Context
	slotCancel    context.CancelFunc
	lastUsedNano  atomic.Int64
	closed        atomic.Bool
	invalidated   atomic.Bool

	callMu   sync.Mutex
	closing  bool
	inFlight sync.WaitGroup
}

func (s *serverSlot) touch() {
	s.lastUsedNano.Store(time.Now().UnixNano())
}

func (s *serverSlot) beginCall() bool {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	if s.closing {
		return false
	}
	s.inFlight.Add(1)
	return true
}

func (s *serverSlot) endCall() {
	s.inFlight.Done()
}

func (s *serverSlot) closeAsync() {
	s.callMu.Lock()
	if s.closing {
		s.callMu.Unlock()
		return
	}
	s.closing = true
	s.closed.Store(true)
	s.callMu.Unlock()

	s.slotCancel()
	go func() {
		s.inFlight.Wait()
		_ = s.session.Close()
	}()
}

type pendingConnect struct {
	done       chan struct{}
	configVer  int64
	configHash string
	slot       *serverSlot
	err        error
}

type progressRegistry struct {
	mu      sync.Mutex
	waiters map[string]chan struct{}
}

func newProgressRegistry() *progressRegistry {
	return &progressRegistry{
		waiters: make(map[string]chan struct{}),
	}
}

func (r *progressRegistry) register(token string) chan struct{} {
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	r.waiters[token] = ch
	r.mu.Unlock()
	return ch
}

func (r *progressRegistry) unregister(token string) {
	r.mu.Lock()
	delete(r.waiters, token)
	r.mu.Unlock()
}

func (r *progressRegistry) notify(token any) {
	if token == nil {
		return
	}
	key := fmt.Sprint(token)
	r.mu.Lock()
	ch := r.waiters[key]
	r.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// NewManager creates an MCP client Manager and starts its background idle-eviction loop.
func NewManager(opts ManagerOptions) *Manager {
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = defaultIdleTimeout
	}
	if opts.IdleSweepEvery <= 0 {
		opts.IdleSweepEvery = defaultIdleSweepEvery
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = defaultConnectTimeout
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = defaultProbeTimeout
	}
	if opts.HardCallTimeout <= 0 {
		opts.HardCallTimeout = defaultHardCallTimeout
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = MaxHTTPResponseBytes
	}
	if opts.CallTimeoutUnit <= 0 {
		opts.CallTimeoutUnit = time.Second
	}
	if opts.MinTimeoutSeconds <= 0 {
		opts.MinTimeoutSeconds = defaultMinTimeoutSeconds
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	m := &Manager{
		version:             strings.TrimSpace(opts.Version),
		idleTimeout:         opts.IdleTimeout,
		idleSweepEvery:      opts.IdleSweepEvery,
		connectTimeout:      opts.ConnectTimeout,
		probeTimeout:        opts.ProbeTimeout,
		hardCallTimeout:     opts.HardCallTimeout,
		maxResponseBytes:    opts.MaxResponseBytes,
		callTimeoutUnit:     opts.CallTimeoutUnit,
		minTimeoutSeconds:   opts.MinTimeoutSeconds,
		maxReconnectRetries: opts.MaxReconnectRetries,
		onSnapshotCommit:    opts.OnSnapshotCommit,
		baseCtx:             baseCtx,
		baseCancel:          baseCancel,
		slots:               make(map[string]*serverSlot),
		connecting:          make(map[string]*pendingConnect),
		invalidatedGen:      make(map[string]uint64),
	}

	m.wg.Add(1)
	go m.idleSweepLoop()
	return m
}

func (m *Manager) idleSweepLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(m.idleSweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-m.baseCtx.Done():
			return
		case now := <-ticker.C:
			m.evictIdle(now)
		}
	}
}

func (m *Manager) evictIdle(now time.Time) {
	cutoff := now.Add(-m.idleTimeout).UnixNano()
	var expired []*serverSlot

	m.mu.Lock()
	for id, slot := range m.slots {
		if slot.lastUsedNano.Load() <= cutoff {
			delete(m.slots, id)
			expired = append(expired, slot)
		}
	}
	m.mu.Unlock()

	for _, slot := range expired {
		slot.closeAsync()
	}
}

// Close shuts down the background sweeper, cancels all in-flight calls, and closes all active sessions.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	slots := make([]*serverSlot, 0, len(m.slots))
	for id, slot := range m.slots {
		delete(m.slots, id)
		slots = append(slots, slot)
	}
	m.mu.Unlock()

	for _, slot := range slots {
		slot.invalidated.Store(true)
	}
	m.baseCancel()
	for _, slot := range slots {
		slot.closeAsync()
	}
	m.wg.Wait()
	return nil
}

// Invalidate immediately detaches the active slot for serverID, cancels in-flight calls on it,
// and closes the underlying MCP session asynchronously.
func (m *Manager) Invalidate(serverID string) {
	m.CloseServer(serverID)
}

// CloseServer immediately detaches and hot-closes the active session for serverID.
func (m *Manager) CloseServer(serverID string) {
	if serverID == "" {
		return
	}
	m.mu.Lock()
	m.nextGen++
	m.invalidatedGen[serverID] = m.nextGen
	slot := m.slots[serverID]
	delete(m.slots, serverID)
	m.mu.Unlock()

	if slot != nil {
		slot.invalidated.Store(true)
		slot.closeAsync()
	}
}

func (m *Manager) evictSlot(serverID string, gen uint64) {
	m.mu.Lock()
	slot := m.slots[serverID]
	if slot != nil && slot.gen == gen {
		delete(m.slots, serverID)
	} else {
		slot = nil
	}
	m.mu.Unlock()

	if slot != nil {
		slot.closeAsync()
	}
}

// Probe establishes an isolated temporary MCP session (not pooled), collects server metadata,
// tools, resources, and resource templates, and closes the session immediately.
func (m *Manager) Probe(ctx context.Context, spec ServerSpec) ProbeResult {
	start := time.Now()
	redactor := NewSecretRedactor(spec.URL, spec.Headers)
	metaRedactor := NewMetadataSecretRedactor(spec.URL, spec.Headers)

	if _, err := ValidateEndpointURL(spec.URL); err != nil {
		return ProbeResult{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Error:     redactor.SanitizeError(err),
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, m.probeTimeout)
	defer cancel()

	session, _, err := m.connectSession(probeCtx, spec)
	if err != nil {
		return ProbeResult{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Error:     redactor.SanitizeError(err),
		}
	}

	snap, err := collectSnapshot(probeCtx, session, redactor, metaRedactor)
	closeProbeSession(probeCtx, session)
	if err != nil {
		return ProbeResult{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Error:     redactor.SanitizeError(err),
		}
	}

	return ProbeResult{
		OK:        true,
		Snapshot:  snap,
		LatencyMs: time.Since(start).Milliseconds(),
	}
}

func closeProbeSession(probeCtx context.Context, session *mcp.ClientSession) {
	closeDone := make(chan struct{})
	go func() {
		_ = session.Close()
		close(closeDone)
	}()
	grace := time.NewTimer(probeCloseGrace)
	defer grace.Stop()
	select {
	case <-closeDone:
	case <-probeCtx.Done():
	case <-grace.C:
	}
}

// CallTool executes an upstream MCP tool with progress-resetting timeout, exact single-retry on
// direct HTTP 404 session loss, pre-dispatch vs unknown-outcome error mapping, and mode-aware formatting.
func (m *Manager) CallTool(ctx context.Context, spec ServerSpec, toolName string, args any, mode CallMode) (CallToolResult, error) {
	if strings.TrimSpace(toolName) == "" {
		return CallToolResult{}, errors.ErrInvalidArgument.New("Tool name is required")
	}
	if _, err := ValidateEndpointURL(spec.URL); err != nil {
		return CallToolResult{}, err
	}
	normalizedArgs, err := normalizeCallToolArguments(args)
	if err != nil {
		return CallToolResult{}, err
	}
	if mode == "" {
		mode = CallModeModel
	}

	redactor := NewSecretRedactor(spec.URL, spec.Headers)
	hardCtx, hardCancel := context.WithTimeout(ctx, m.hardCallTimeout)
	defer hardCancel()

	for attempt := range 2 {
		slot, err := m.getOrConnect(hardCtx, spec)
		if err != nil {
			return CallToolResult{}, newPreDispatchUnavailableError(redactor.SanitizeError(err))
		}
		if !slot.beginCall() {
			if attempt == 0 && !slot.invalidated.Load() && hardCtx.Err() == nil {
				continue
			}
			return CallToolResult{}, newPreDispatchUnavailableError("MCP server connection was closed before dispatch")
		}

		res, obs, timedOut, slotCanceled, callErr := m.invokeToolOnce(hardCtx, ctx, slot, spec.TimeoutSeconds, toolName, normalizedArgs)
		slot.endCall()
		slot.touch()
		if callErr == nil {
			formatted, fmtErr := FormatToolResultWithRedactor(res, mode, slot.redactor)
			if fmtErr != nil {
				return CallToolResult{}, fmtErr
			}
			if mode == CallModeModel && formatted.IsError {
				return formatted, newUpstreamError(formatted.Output, false)
			}
			return formatted, nil
		}

		if attempt == 0 && !isCallResponseTooLarge(callErr, obs) && obs.directSession404.Load() && !slot.invalidated.Load() && hardCtx.Err() == nil {
			m.evictSlot(spec.ServerID, slot.gen)
			continue
		}

		if !obs.postSent.Load() {
			if stderrors.Is(callErr, mcp.ErrConnectionClosed) || stderrors.Is(callErr, mcp.ErrSessionMissing) {
				m.evictSlot(spec.ServerID, slot.gen)
			}
			return CallToolResult{}, newPreDispatchUnavailableError(slot.redactor.SanitizeError(callErr))
		}

		return CallToolResult{UnknownOutcome: true}, m.mapPostDispatchToolError(toolName, slot.redactor, obs, timedOut, slotCanceled, callErr)
	}

	return CallToolResult{}, newPreDispatchUnavailableError("MCP tool call could not be dispatched")
}

func (m *Manager) mapPostDispatchToolError(
	toolName string,
	redactor *SecretRedactor,
	obs *callObserver,
	timedOut bool,
	slotCanceled bool,
	callErr error,
) error {
	var msg string
	switch {
	case isCallResponseTooLarge(callErr, obs):
		msg = fmt.Sprintf("MCP tool call %q response exceeded maximum allowed size (%d bytes); outcome is unknown", toolName, m.maxResponseBytes)
	case timedOut:
		msg = fmt.Sprintf("MCP tool call %q timed out without progress; request was already sent and outcome is unknown", toolName)
	case slotCanceled:
		msg = fmt.Sprintf("MCP server connection was closed while tool call %q was in flight; outcome is unknown", toolName)
	default:
		msg = fmt.Sprintf("MCP tool call %q failed after request was sent (outcome unknown): %s", toolName, redactor.SanitizeError(callErr))
	}
	return newUpstreamError(redactor.Redact(msg), true)
}

// normalizeCallToolArguments preserves raw JSON bytes (such as 64-bit integers in jsontext.Value)
// without decoding through float64, defaulting empty/nil/null arguments to an empty JSON object.
func normalizeCallToolArguments(args any) (any, error) {
	switch v := args.(type) {
	case nil:
		return jsontext.Value(`{}`), nil
	case jsontext.Value:
		trimmed := bytes.TrimSpace(v)
		if len(trimmed) == 0 {
			return jsontext.Value(`{}`), nil
		}
		val := jsontext.Value(trimmed)
		if !val.IsValid() {
			return nil, errors.ErrInvalidArgument.New("Invalid MCP tool arguments JSON.")
		}
		if val.Kind() == 'n' {
			return jsontext.Value(`{}`), nil
		}
		if val.Kind() != '{' {
			return nil, errors.ErrInvalidArgument.New("MCP tool arguments must be a JSON object.")
		}
		return val.Clone(), nil
	default:
		return args, nil
	}
}

func (m *Manager) invokeToolOnce(
	hardCtx context.Context,
	parentCtx context.Context,
	slot *serverSlot,
	timeoutSeconds int64,
	toolName string,
	args any,
) (res *mcp.CallToolResult, obs *callObserver, timedOut bool, slotCanceled bool, err error) {
	obs = &callObserver{}
	token := fmt.Sprintf("morning-p-%d", m.progressSeq.Add(1))
	progressCh := slot.progress.register(token)
	defer slot.progress.unregister(token)

	idleDuration := m.effectiveCallTimeout(timeoutSeconds)

	callCtx, callCancel := context.WithCancel(hardCtx)
	defer callCancel()

	var timedOutFlag atomic.Bool
	var slotCanceledFlag atomic.Bool

	stopSlotWatch := context.AfterFunc(slot.slotCtx, func() {
		slotCanceledFlag.Store(true)
		callCancel()
	})
	defer stopSlotWatch()

	doneCh := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Go(func() {
		timer := time.NewTimer(idleDuration)
		defer timer.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-hardCtx.Done():
				if stderrors.Is(hardCtx.Err(), context.DeadlineExceeded) && parentCtx.Err() == nil {
					timedOutFlag.Store(true)
				}
				callCancel()
				return
			case <-progressCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(idleDuration)
			case <-timer.C:
				timedOutFlag.Store(true)
				callCancel()
				return
			}
		}
	})

	params := &mcp.CallToolParams{
		Name:      toolName,
		Arguments: args,
	}
	params.SetProgressToken(token)

	observedCtx := withCallObserver(callCtx, obs)
	res, err = slot.session.CallTool(observedCtx, params)

	close(doneCh)
	watchWG.Wait()

	return res, obs, timedOutFlag.Load(), slotCanceledFlag.Load(), err
}

func (m *Manager) effectiveCallTimeout(timeoutSeconds int64) time.Duration {
	secs := timeoutSeconds
	if secs <= 0 {
		secs = defaultCallTimeoutSecs
	}
	if secs < m.minTimeoutSeconds {
		secs = m.minTimeoutSeconds
	}
	if secs > maxCallTimeoutSeconds {
		secs = maxCallTimeoutSeconds
	}
	d := time.Duration(secs) * m.callTimeoutUnit
	if d > m.hardCallTimeout {
		return m.hardCallTimeout
	}
	return d
}

// ListResources fetches a single page of static MCP resources, filtering out ui:// entries.
func (m *Manager) ListResources(ctx context.Context, spec ServerSpec, cursor string) (ListResourcesResult, error) {
	if _, err := ValidateEndpointURL(spec.URL); err != nil {
		return ListResourcesResult{}, err
	}
	var out ListResourcesResult
	err := m.runReadOnly(ctx, spec, func(callCtx context.Context, slot *serverSlot) error {
		var params *mcp.ListResourcesParams
		if cursor != "" {
			params = &mcp.ListResourcesParams{Cursor: cursor}
		}
		res, err := slot.session.ListResources(callCtx, params)
		if err != nil {
			return err
		}
		items := make([]ResourceMeta, 0, len(res.Resources))
		for _, r := range res.Resources {
			if r == nil || strings.TrimSpace(r.URI) == "" || isUIURI(r.URI) {
				continue
			}
			items = append(items, ResourceMeta{
				URI:         r.URI,
				Name:        r.Name,
				Title:       r.Title,
				Description: truncateOnly(r.Description, MaxToolDescriptionBytes),
				MIMEType:    r.MIMEType,
			})
		}
		out = ListResourcesResult{
			Resources:  items,
			NextCursor: res.NextCursor,
		}
		return nil
	})
	return out, err
}

// ListResourceTemplates fetches a single page of MCP resource templates, filtering out ui:// entries.
func (m *Manager) ListResourceTemplates(ctx context.Context, spec ServerSpec, cursor string) (ListResourceTemplatesResult, error) {
	if _, err := ValidateEndpointURL(spec.URL); err != nil {
		return ListResourceTemplatesResult{}, err
	}
	var out ListResourceTemplatesResult
	err := m.runReadOnly(ctx, spec, func(callCtx context.Context, slot *serverSlot) error {
		var params *mcp.ListResourceTemplatesParams
		if cursor != "" {
			params = &mcp.ListResourceTemplatesParams{Cursor: cursor}
		}
		res, err := slot.session.ListResourceTemplates(callCtx, params)
		if err != nil {
			return err
		}
		items := make([]ResourceTemplateMeta, 0, len(res.ResourceTemplates))
		for _, rt := range res.ResourceTemplates {
			if rt == nil || strings.TrimSpace(rt.URITemplate) == "" || isUIURI(rt.URITemplate) {
				continue
			}
			items = append(items, ResourceTemplateMeta{
				URITemplate: rt.URITemplate,
				Name:        rt.Name,
				Title:       rt.Title,
				Description: truncateOnly(rt.Description, MaxToolDescriptionBytes),
				MIMEType:    rt.MIMEType,
			})
		}
		out = ListResourceTemplatesResult{
			ResourceTemplates: items,
			NextCursor:        res.NextCursor,
		}
		return nil
	})
	return out, err
}

// ReadResource reads raw resource contents from the upstream MCP server, rejecting ui:// URIs.
func (m *Manager) ReadResource(ctx context.Context, spec ServerSpec, uri string) ([]*mcp.ResourceContents, error) {
	if strings.TrimSpace(uri) == "" {
		return nil, errors.ErrInvalidArgument.New("Resource URI is required")
	}
	if isUIURI(uri) {
		return nil, errors.ErrInvalidArgument.New("UI resources (ui://) are not supported")
	}
	if _, err := ValidateEndpointURL(spec.URL); err != nil {
		return nil, err
	}
	var contents []*mcp.ResourceContents
	err := m.runReadOnly(ctx, spec, func(callCtx context.Context, slot *serverSlot) error {
		res, err := slot.session.ReadResource(callCtx, &mcp.ReadResourceParams{URI: uri})
		if err != nil {
			return err
		}
		contents = res.Contents
		return nil
	})
	return contents, err
}

// PreviewResource reads a resource and formats a 200 KiB bounded preview payload for the UI.
func (m *Manager) PreviewResource(ctx context.Context, spec ServerSpec, uri string) (ResourcePreviewResult, error) {
	start := time.Now()
	contents, err := m.ReadResource(ctx, spec, uri)
	if err != nil {
		return ResourcePreviewResult{}, err
	}
	return FormatResourcePreview(uri, contents, time.Since(start).Milliseconds()), nil
}

// ReadResourceForAgent reads a resource and formats it for mcp.resource_read (model vs script mode).
func (m *Manager) ReadResourceForAgent(ctx context.Context, spec ServerSpec, uri string, mode CallMode) (CallToolResult, error) {
	if mode == "" {
		mode = CallModeModel
	}
	contents, err := m.ReadResource(ctx, spec, uri)
	if err != nil {
		return CallToolResult{}, err
	}
	return FormatResourceForAgent(uri, contents, mode)
}

// runReadOnly runs a read-only MCP operation and retries once on direct session 404 or broken session.
func (m *Manager) runReadOnly(ctx context.Context, spec ServerSpec, fn func(context.Context, *serverSlot) error) error {
	redactor := NewSecretRedactor(spec.URL, spec.Headers)
	timeout := m.effectiveCallTimeout(spec.TimeoutSeconds)

	for attempt := range 2 {
		slot, err := m.getOrConnect(ctx, spec)
		if err != nil {
			return newPreDispatchUnavailableError(redactor.SanitizeError(err))
		}
		if !slot.beginCall() {
			if attempt == 0 && !slot.invalidated.Load() {
				continue
			}
			return newPreDispatchUnavailableError("MCP server connection was closed before dispatch")
		}

		obs := &callObserver{}
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		stopSlotWatch := context.AfterFunc(slot.slotCtx, cancel)
		err = fn(withCallObserver(callCtx, obs), slot)
		stopSlotWatch()
		cancel()
		slot.endCall()
		slot.touch()
		if err == nil {
			return nil
		}

		if attempt == 0 && shouldRetryReadOnly(err, obs, slot) {
			m.evictSlot(spec.ServerID, slot.gen)
			continue
		}

		if isCallResponseTooLarge(err, obs) {
			return newUpstreamError(fmt.Sprintf("MCP response exceeded maximum allowed size (%d bytes)", m.maxResponseBytes), false)
		}
		if !obs.postSent.Load() {
			return newPreDispatchUnavailableError(slot.redactor.SanitizeError(err))
		}
		return newUpstreamError(slot.redactor.SanitizeError(err), false)
	}
	return newPreDispatchUnavailableError("MCP read operation failed")
}

func shouldRetryReadOnly(err error, obs *callObserver, slot *serverSlot) bool {
	if isCallResponseTooLarge(err, obs) {
		return false
	}
	if slot != nil && slot.invalidated.Load() {
		return false
	}
	if obs != nil && obs.directSession404.Load() {
		return true
	}
	if slot != nil && slot.closed.Load() {
		return true
	}
	return stderrors.Is(err, mcp.ErrSessionMissing) || stderrors.Is(err, mcp.ErrConnectionClosed)
}

func (m *Manager) getOrConnect(ctx context.Context, spec ServerSpec) (*serverSlot, error) {
	hash := specConfigHash(spec)

	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errors.ErrUnavailable.New("MCP client manager is closed")
		}
		if slot := m.slots[spec.ServerID]; slot != nil {
			if slot.configVersion == spec.ConfigVersion && slot.configHash == hash && !slot.closed.Load() {
				slot.touch()
				m.mu.Unlock()
				return slot, nil
			}
			delete(m.slots, spec.ServerID)
			slot.invalidated.Store(true)
			slot.closeAsync()
		}
		pending := m.connecting[spec.ServerID]
		if pending == nil {
			m.nextGen++
			gen := m.nextGen
			pending = &pendingConnect{
				done:       make(chan struct{}),
				configVer:  spec.ConfigVersion,
				configHash: hash,
			}
			m.connecting[spec.ServerID] = pending
			m.wg.Add(1)
			go m.runConnect(spec, gen, hash, pending)
		}
		m.mu.Unlock()

		select {
		case <-pending.done:
			if pending.err != nil {
				if pending.configHash == hash && pending.configVer == spec.ConfigVersion {
					return nil, pending.err
				}
				continue
			}
			if pending.slot != nil && pending.slot.invalidated.Load() {
				return nil, errors.ErrUnavailable.New("MCP server connection was invalidated")
			}
			if pending.configHash == hash && pending.configVer == spec.ConfigVersion && pending.slot != nil && !pending.slot.closed.Load() {
				pending.slot.touch()
				return pending.slot, nil
			}
			continue
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (m *Manager) runConnect(spec ServerSpec, gen uint64, hash string, pending *pendingConnect) {
	defer m.wg.Done()

	slot, err := m.connectPooledSlot(spec, gen, hash)

	startSnapshotRefresh := false
	m.mu.Lock()
	if m.connecting[spec.ServerID] == pending {
		delete(m.connecting, spec.ServerID)
	}
	if err == nil {
		if m.closed || m.invalidatedGen[spec.ServerID] > gen {
			m.mu.Unlock()
			slot.invalidated.Store(true)
			slot.closeAsync()
			pending.err = errors.ErrUnavailable.New("MCP server configuration changed during connect")
			close(pending.done)
			return
		}
		m.slots[spec.ServerID] = slot
		if m.onSnapshotCommit != nil {
			m.wg.Add(1)
			startSnapshotRefresh = true
		}
	}
	pending.slot = slot
	pending.err = err
	close(pending.done)
	m.mu.Unlock()

	if err != nil {
		return
	}

	go func(s *serverSlot) {
		_ = s.session.Wait()
		m.evictSlot(s.serverID, s.gen)
	}(slot)

	if startSnapshotRefresh {
		go m.refreshAndCommitSnapshot(slot, spec.ServerID, spec.ConfigVersion)
	}
}

func (m *Manager) refreshAndCommitSnapshot(slot *serverSlot, serverID string, configVersion int64) {
	defer m.wg.Done()
	ctx, cancel := context.WithTimeout(slot.slotCtx, m.probeTimeout)
	defer cancel()
	snap, err := collectSnapshot(ctx, slot.session, slot.redactor, slot.metaRedactor)
	if err != nil || slot.closed.Load() || m.baseCtx.Err() != nil {
		return
	}
	m.onSnapshotCommit(ctx, serverID, configVersion, snap)
}

func (m *Manager) connectPooledSlot(spec ServerSpec, gen uint64, hash string) (*serverSlot, error) {
	connectCtx, cancel := context.WithTimeout(m.baseCtx, m.connectTimeout)
	defer cancel()

	session, progress, err := m.connectSession(connectCtx, spec)
	if err != nil {
		return nil, err
	}
	slotCtx, slotCancel := context.WithCancel(m.baseCtx)
	slot := &serverSlot{
		serverID:      spec.ServerID,
		gen:           gen,
		configVersion: spec.ConfigVersion,
		configHash:    hash,
		session:       session,
		redactor:      NewSecretRedactor(spec.URL, spec.Headers),
		metaRedactor:  NewMetadataSecretRedactor(spec.URL, spec.Headers),
		progress:      progress,
		slotCtx:       slotCtx,
		slotCancel:    slotCancel,
	}
	slot.touch()
	return slot, nil
}

func (m *Manager) connectSession(ctx context.Context, spec ServerSpec) (*mcp.ClientSession, *progressRegistry, error) {
	progress := newProgressRegistry()
	ver := m.version
	if ver == "" {
		ver = defaultUserAgentVersion
	}

	client := mcp.NewClient(
		&mcp.Implementation{
			Name:    "morning",
			Version: ver,
		},
		&mcp.ClientOptions{
			ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
				if req != nil && req.Params != nil {
					progress.notify(req.Params.ProgressToken)
				}
			},
		},
	)

	transport := &mcp.StreamableClientTransport{
		Endpoint:             spec.URL,
		HTTPClient:           newMCPHTTPClient(ver, spec.Headers, m.maxResponseBytes),
		DisableStandaloneSSE: true,
		MaxRetries:           m.maxReconnectRetries,
	}

	session, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{
		ProtocolVersion: ProtocolVersion,
	})
	if err != nil {
		return nil, nil, annotateProtocolVersionError(err)
	}
	return session, progress, nil
}

func annotateProtocolVersionError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *jsonrpc.Error
	if stderrors.As(err, &rpcErr) && rpcErr.Code == mcp.CodeUnsupportedProtocolVersion {
		return errors.ErrUnavailable.New("MCP server rejected protocol version 2025-11-25; Morning currently supports MCP protocol version 2025-11-25 and earlier")
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "unsupported protocol version") || strings.Contains(lower, "2026-07-28") {
		return errors.ErrUnavailable.New("MCP server requires an unsupported protocol version; Morning currently supports MCP protocol version 2025-11-25 and earlier")
	}
	return err
}

func collectSnapshot(ctx context.Context, session *mcp.ClientSession, redactor, metaRedactor *SecretRedactor) (Snapshot, error) {
	initRes := session.InitializeResult()

	var warnings []string

	tools, err := collectAllTools(ctx, session)
	if err != nil {
		return Snapshot{}, err
	}

	var resources []*mcp.Resource
	var templates []*mcp.ResourceTemplate
	if initRes != nil && initRes.Capabilities != nil && initRes.Capabilities.Resources != nil {
		resList, resErr := collectAllResources(ctx, session)
		if resErr != nil {
			warnings = append(warnings, "Failed to list MCP resources: "+redactor.SanitizeError(resErr))
		} else {
			resources = resList
		}

		tmplList, tmplErr := collectAllResourceTemplates(ctx, session)
		if tmplErr != nil {
			warnings = append(warnings, "Failed to list MCP resource templates: "+redactor.SanitizeError(tmplErr))
		} else {
			templates = tmplList
		}
	}

	return SanitizeSnapshot(BuildSnapshot(initRes, tools, resources, templates, warnings), metaRedactor), nil
}

func collectAllTools(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Tool, error) {
	var all []*mcp.Tool
	seenCursors := make(map[string]struct{})
	var cursor string

	for range maxPaginationPages {
		var params *mcp.ListToolsParams
		if cursor != "" {
			params = &mcp.ListToolsParams{Cursor: cursor}
		}
		res, err := session.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if len(all) > MaxToolsPerServer {
			break
		}
		if res.NextCursor == "" {
			break
		}
		if _, dup := seenCursors[res.NextCursor]; dup {
			break
		}
		seenCursors[res.NextCursor] = struct{}{}
		cursor = res.NextCursor
	}
	return all, nil
}

func collectAllResources(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Resource, error) {
	var all []*mcp.Resource
	seenCursors := make(map[string]struct{})
	var cursor string

	for range maxPaginationPages {
		var params *mcp.ListResourcesParams
		if cursor != "" {
			params = &mcp.ListResourcesParams{Cursor: cursor}
		}
		res, err := session.ListResources(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, r := range res.Resources {
			if r == nil || strings.TrimSpace(r.URI) == "" || isUIURI(r.URI) {
				continue
			}
			all = append(all, r)
		}
		if len(all) > MaxResourcesPerServer {
			break
		}
		if res.NextCursor == "" {
			break
		}
		if _, dup := seenCursors[res.NextCursor]; dup {
			break
		}
		seenCursors[res.NextCursor] = struct{}{}
		cursor = res.NextCursor
	}
	return all, nil
}

func collectAllResourceTemplates(ctx context.Context, session *mcp.ClientSession) ([]*mcp.ResourceTemplate, error) {
	var all []*mcp.ResourceTemplate
	seenCursors := make(map[string]struct{})
	var cursor string

	for range maxPaginationPages {
		var params *mcp.ListResourceTemplatesParams
		if cursor != "" {
			params = &mcp.ListResourceTemplatesParams{Cursor: cursor}
		}
		res, err := session.ListResourceTemplates(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, rt := range res.ResourceTemplates {
			if rt == nil || strings.TrimSpace(rt.URITemplate) == "" || isUIURI(rt.URITemplate) {
				continue
			}
			all = append(all, rt)
		}
		if len(all) > MaxResourceTemplatesPerServer {
			break
		}
		if res.NextCursor == "" {
			break
		}
		if _, dup := seenCursors[res.NextCursor]; dup {
			break
		}
		seenCursors[res.NextCursor] = struct{}{}
		cursor = res.NextCursor
	}
	return all, nil
}

func specConfigHash(spec ServerSpec) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%d\x00", spec.URL, spec.TimeoutSeconds)
	keys := slices.Sorted(maps.Keys(spec.Headers))
	for _, k := range keys {
		_, _ = fmt.Fprintf(h, "%s=%s\x00", k, spec.Headers[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}
