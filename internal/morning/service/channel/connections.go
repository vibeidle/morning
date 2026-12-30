// Package channel manages morning's Channel registration and current execution connections.
package channel

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
	"github.com/vibeidle/morning/pkg/version"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	// HeartbeatInterval is the application heartbeat interval issued by morning.
	HeartbeatInterval = 30 * time.Second
	// HeartbeatTimeout is morning's online inactivity threshold, not a credential lifetime.
	HeartbeatTimeout = 90 * time.Second
	// DefaultOfflineThreshold is the sustained outage duration before channel.offline is emitted.
	DefaultOfflineThreshold = 5 * time.Minute
)

// Service owns registration sessions, heartbeats, and connections; database entities do not hold runtime state.
type Service struct {
	advertisementChanged  chan struct{}
	remotes               RemoteChannels
	beforeSend            BeforeSendHook
	backups               *backupManager
	sessionTargets        *model.SessionTargets
	sessionCatalog        *onlineSessionCatalog
	identityStats         *identityStatsCache
	invalidateObserversMu sync.RWMutex
	invalidateObservers   []func(base.ChannelID)
	pending               int
	store                 *db.Store
	access                ChannelAuthorizer
	events                EventService
	eventLimit            atomic.Pointer[eventBatchLimiter]
	syncMu                sync.Mutex
	syncSlots             chan struct{}
	syncTimeout           time.Duration
	gates                 map[string]*gate
	wake                  map[string]*syncWake
	dirSyncMu             sync.Mutex
	dirSync               map[base.ChannelID]*directorySyncRuntime
	onDirectorySynced     func(base.ChannelID)
	activityMu            sync.Mutex
	lastActivity          map[string]time.Time
	fileResolveWarnMu     sync.Mutex
	fileResolveWarn       map[string]time.Time

	socketAddress         string
	load                  func(context.Context, string) (model.Channel, error)
	handler               http.Handler
	mu                    sync.Mutex
	localMorningID        base.MorningID
	bindings              map[base.ChannelID]*binding
	children              map[base.ChannelID]*localChild
	closed                bool
	wg                    sync.WaitGroup
	limit                 int
	timeout               time.Duration
	searchSourceTimeout   time.Duration
	toolConfig            ToolConfig
	tools                 map[base.ChannelID]toolCache
	sends                 map[base.ChannelID][]*sendWaiter
	startMu               sync.Mutex
	started               bool
	toolContext           context.Context
	stopTools             context.CancelFunc
	stop                  chan struct{}
	offlineThreshold      time.Duration
	offlineMonitorStarted bool
	offlineTimers         map[base.ChannelID]*offlineEntry
	offlineEmitted        map[base.ChannelID]bool
	deleting              map[base.ChannelID]bool
	beforeLocalDelete     func(base.ChannelID)
	channelDisabled       atomic.Pointer[func(base.ChannelID) bool]
	localAgentDeleter     atomic.Pointer[func(context.Context, base.ChannelID, func(context.Context) error) error]
}

type offlineEntry struct {
	since time.Time
	timer *time.Timer
}

type liveSession interface {
	Close() error
	Done() <-chan struct{}
	IsClosed() bool
}

type binding struct {
	authorization     string
	socket            bool
	noHeartbeatExpiry bool
	commit            sync.Mutex
	info              model.Channel
	session           liveSession
	client            *channelclient.Client
	ready             bool
	connecting        bool
	heartbeat         time.Time
	// online is the published online status; identical states are not republished. The connection lock protects it.
	online bool
	tasks  []model.ChannelTask
	ctx    context.Context
	cancel context.CancelFunc
}

// newConnections starts connection management and heartbeat cleanup; callers must call Close.
func newConnections(limit int, config ToolConfig, load func(context.Context, string) (model.Channel, error), checkInterval time.Duration) (*Service, error) {
	if limit < 1 || limit > 10000 {
		return nil, errors.ErrInvalidArgument.New("Invalid Channel connection limit.")
	}
	m := &Service{advertisementChanged: make(chan struct{}), sessionCatalog: newOnlineSessionCatalog(), identityStats: newIdentityStatsCache(), syncSlots: make(chan struct{}, 2), syncTimeout: 3 * time.Minute, gates: make(map[string]*gate), wake: make(map[string]*syncWake), dirSync: make(map[base.ChannelID]*directorySyncRuntime), load: load, bindings: make(map[base.ChannelID]*binding), limit: limit, timeout: config.Timeout, toolConfig: config, stop: make(chan struct{})}
	m.eventLimit.Store(newEventBatchLimiter(eventBatchRate, eventBatchBurst))
	m.tools = make(map[base.ChannelID]toolCache)
	m.children = make(map[base.ChannelID]*localChild)
	m.offlineThreshold = DefaultOfflineThreshold
	m.offlineTimers = make(map[base.ChannelID]*offlineEntry)
	m.offlineEmitted = make(map[base.ChannelID]bool)
	m.deleting = make(map[base.ChannelID]bool)
	m.toolContext, m.stopTools = context.WithCancel(context.Background())
	m.wg.Go(func() {
		ticker := time.NewTicker(checkInterval)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				m.expire(now)
				m.revalidate()
			case <-m.stop:
				return
			}
		}
	})
	return m, nil
}

// register establishes a new session after saving metadata successfully. Active connections cannot be preempted; older unconnected sessions are replaced.
// save accesses only the local database, with no network I/O or calls back into Service.
func (m *Service) register(ctx context.Context, info model.Channel, save func(context.Context, model.Channel) (model.Channel, error)) (model.Registration, error) {
	lockKey := "register\x00" + info.ChannelType + "\x00" + info.AccountID
	if info.RequestedChannelID != "" {
		lockKey = "register-id\x00" + string(info.RequestedChannelID)
	}
	release, err := m.acquire(ctx, lockKey, true)
	if err != nil {
		return model.Registration{}, err
	}
	defer release()
	principal, _ := ctx.Value(registrationPrincipalKey{}).(*auth.Principal)
	privileged := info.Accessor == "" || principal.IsAdmin()
	if m.store != nil {
		var previous model.Channel
		var err error
		if info.RequestedChannelID != "" {
			previous, err = m.store.Channel(ctx, string(info.RequestedChannelID))
		} else {
			previous, err = m.store.ChannelIdentity(ctx, info.ChannelType, info.AccountID)
		}
		if err != nil && !errors.Is(err, errors.ErrNotFound) {
			return model.Registration{}, err
		}
		if err == nil && !privileged && previous.Accessor != info.Accessor {
			return model.Registration{}, errors.ErrPermissionDenied
		}
	}
	m.mu.Lock()
	var old *binding
	if info.RequestedChannelID != "" {
		old = m.bindings[info.RequestedChannelID]
	} else {
		for _, b := range m.bindings {
			if b.info.ChannelType == info.ChannelType && b.info.AccountID == info.AccountID {
				old = b
				break
			}
		}
	}
	m.mu.Unlock()
	if old != nil {
		old.commit.Lock()
		defer old.commit.Unlock()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return model.Registration{}, errors.ErrUnavailable
	}
	if info.RequestedChannelID != "" && m.deleting[info.RequestedChannelID] {
		m.mu.Unlock()
		return model.Registration{}, errors.ErrConflict.New("Channel is being deleted.")
	}
	if old != nil && m.deleting[old.info.ID] {
		m.mu.Unlock()
		return model.Registration{}, errors.ErrConflict.New("Channel is being deleted.")
	}
	if old != nil && m.bindings[old.info.ID] != old {
		old = nil
	}
	if old != nil && old.ctx.Err() == nil && (!privileged || old.info.Accessor == info.Accessor) && ((old.connecting || old.session != nil && !old.session.IsClosed()) && (old.noHeartbeatExpiry || time.Since(old.heartbeat) < HeartbeatTimeout)) {
		m.mu.Unlock()
		return model.Registration{}, errors.ErrConflict.New("Channel already has an active connection.")
	}
	reserved := false
	for _, child := range m.children {
		if child.info.ChannelType == info.ChannelType && child.info.AccountID == info.AccountID {
			select {
			case <-child.done:
			default:
				reserved = true
			}
		}
	}
	if old == nil && !reserved && m.connectionCount() >= m.limit {
		m.mu.Unlock()
		return model.Registration{}, errors.ErrResourceExhausted
	}
	m.pending++
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.pending--; m.mu.Unlock() }()
	if err := ctx.Err(); err != nil {
		return model.Registration{}, err
	}
	resource, err := save(ctx, info)
	if err != nil {
		if m.events != nil && (errors.Is(err, model.ErrChannelIDConflict) || errors.Is(err, model.ErrChannelOwnershipClaimPending)) {
			if data, mErr := json.Marshal(struct {
				Reason    string `json:"reason"`
				ChannelID string `json:"channelID,omitempty"`
			}{Reason: "claim", ChannelID: string(info.RequestedChannelID)}); mErr == nil {
				_, _ = m.events.Publish(context.Background(), event.Event{Type: event.RemoteUpdated, Time: time.Now(), Data: jsontext.Value(data)})
			}
		}
		return model.Registration{}, err
	}
	if m.events != nil && info.RequestedChannelID != "" && resource.ID == info.RequestedChannelID {
		if data, mErr := json.Marshal(struct {
			Reason      string `json:"reason"`
			ChannelID   string `json:"channelID"`
			ChannelName string `json:"channelName"`
			ChannelType string `json:"channelType"`
		}{
			Reason:      "channel_restored",
			ChannelID:   string(resource.ID),
			ChannelName: cmp.Or(resource.DisplayName, resource.Name, string(resource.ID)),
			ChannelType: resource.ChannelType,
		}); mErr == nil {
			_, _ = m.events.Publish(context.Background(), event.Event{Type: event.RemoteUpdated, Time: time.Now(), Data: jsontext.Value(data)})
		}
	}
	m.mu.Lock()
	if m.closed || m.deleting[resource.ID] {
		m.mu.Unlock()
		return model.Registration{}, errors.ErrUnavailable
	}
	var replacedSession liveSession
	if current := m.bindings[resource.ID]; current != nil {
		m.invalidateChannelCaches(resource.ID)
		if current.online {
			current.online = false
			m.publishStatus(current, false)
		}
		current.cancel()
		replacedSession = current.session
	}
	lifetime, cancel := context.WithCancel(zerolog.Ctx(ctx).WithContext(context.Background()))
	credentials, _ := ctx.Value(credentialsKey{}).(connectionCredentials)
	m.bindings[resource.ID] = &binding{info: resource, authorization: credentials.authorization, socket: info.Accessor == "", heartbeat: time.Now(), ctx: lifetime, cancel: cancel}
	if child := m.children[resource.ID]; child != nil && child.ready != nil && child.binding == nil {
		child.binding = m.bindings[resource.ID]
	}
	m.mu.Unlock()
	if replacedSession != nil {
		_ = replacedSession.Close()
	}
	return model.Registration{ChannelID: string(resource.ID), HeartbeatIntervalSeconds: int(HeartbeatInterval / time.Second), HeartbeatTimeoutSeconds: int(HeartbeatTimeout / time.Second)}, nil
}

// connectionCount includes supervised children waiting for their next attempt.
// The caller holds the connection lock.
func (m *Service) connectionCount() int {
	count := len(m.bindings) + m.pending
	for id, child := range m.children {
		if m.bindings[id] == nil {
			select {
			case <-child.done:
			default:
				count++
			}
		}
	}
	return count
}

// authorized checks the current registration fingerprint under the connection lock.
// Network entry points must first validate the current credential with WithRequest.
func (m *Service) authorized(id base.ChannelID, finger string) (*binding, error) {
	b := m.bindings[id]
	if m.closed || b == nil || b.ctx.Err() != nil || b.info.Finger != finger {
		return nil, errors.ErrUnauthenticated
	}
	return b, nil
}

// Heartbeat renews the authorized Channel's online deadline; the fingerprint pins the current installation.
func (m *Service) Heartbeat(id base.ChannelID, finger string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.authorized(id, finger)
	if err != nil {
		return err
	}
	if time.Since(b.heartbeat) >= HeartbeatTimeout {
		b.tasks = nil
	}
	b.heartbeat = time.Now()
	return nil
}

// WithSession binds source commits to the registration session's cancellation signal; replacement or expiry cancels unfinished transactions.
func (m *Service) WithSession(ctx context.Context, id base.ChannelID, finger string, fn func(context.Context, model.Channel) error) error {
	m.mu.Lock()
	b, err := m.authorized(id, finger)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	info := b.info
	lifetime := b.ctx
	m.mu.Unlock()
	if credentials, ok := ctx.Value(credentialsKey{}).(connectionCredentials); ok {
		if err := m.checkAccess(ctx, info, credentials.authorization, credentials.socket); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()
	if lifetime.Err() != nil {
		return errors.ErrUnauthenticated
	}
	return fn(context.WithValue(ctx, sessionKey{}, b), info)
}

// Connect binds the current registration session, fetches and saves display metadata through the reverse connection, then permits calls; identity comes from the registered ChannelID.
// A closed connection's binding cannot be reused while its watcher is still cleaning it up.
func (m *Service) Connect(ctx context.Context, id base.ChannelID, finger string, upgrade func() (*tunnel.Session, error)) error {
	m.mu.Lock()
	if m.deleting[id] {
		m.mu.Unlock()
		return errors.ErrConflict.New("Channel is being deleted.")
	}
	b, err := m.authorized(id, finger)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if pinned, ok := ctx.Value(sessionKey{}).(*binding); ok && pinned != b {
		m.mu.Unlock()
		return errors.ErrUnauthenticated
	}
	if b.connecting || b.session != nil {
		m.mu.Unlock()
		return errors.ErrConflict.New("Channel already has an active connection.")
	}
	if credentials, ok := ctx.Value(credentialsKey{}).(connectionCredentials); ok {
		b.authorization, b.socket = credentials.authorization, credentials.socket
	}
	b.connecting = true
	if child := m.children[id]; child != nil && child.ready != nil && child.binding == nil {
		child.binding = b
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	success := false
	defer func() {
		if !success {
			m.remove(id, b)
		}
	}()
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(b.ctx, cancel)
	defer stop()
	session, err := upgrade()
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed || m.deleting[id] || m.bindings[id] != b || b.ctx.Err() != nil {
		m.mu.Unlock()
		_ = session.Close()
		return errors.ErrUnavailable
	}
	b.session = session
	m.mu.Unlock()
	if err := m.prepare(probe, id, b, session.Transport()); err != nil {
		return err
	}
	m.mu.Lock()
	if m.handler != nil {
		handler := m.handler
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			m.mu.Lock()
			if m.closed {
				m.mu.Unlock()
				return
			}
			m.wg.Add(1)
			m.mu.Unlock()
			defer m.wg.Done()
			handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, b)))
		}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
		m.wg.Go(func() {
			stop := context.AfterFunc(b.ctx, func() { _ = server.Close() })
			defer stop()
			defer server.Close()
			_ = session.Serve(server)
		})
	}
	m.wg.Go(func() { <-session.Done(); m.remove(id, b) })
	m.mu.Unlock()
	success = true
	return nil
}

// ConnectRPC binds the current registration session to a Transport B JSON-RPC 2.0 WebSocket peer.
// Only Morning->Channel reverse calls travel over the WebSocket; registration, heartbeat, events and tasks remain on HTTP.
func (m *Service) ConnectRPC(ctx context.Context, id base.ChannelID, finger string, upgrade func() (*channelrpc.Peer, error)) error {
	m.mu.Lock()
	if m.deleting[id] {
		m.mu.Unlock()
		return errors.ErrConflict.New("Channel is being deleted.")
	}
	b, err := m.authorized(id, finger)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if pinned, ok := ctx.Value(sessionKey{}).(*binding); ok && pinned != b {
		m.mu.Unlock()
		return errors.ErrUnauthenticated
	}
	if b.connecting || b.session != nil {
		m.mu.Unlock()
		return errors.ErrConflict.New("Channel already has an active connection.")
	}
	if credentials, ok := ctx.Value(credentialsKey{}).(connectionCredentials); ok {
		b.authorization, b.socket = credentials.authorization, credentials.socket
	}
	b.connecting = true
	if child := m.children[id]; child != nil && child.ready != nil && child.binding == nil {
		child.binding = b
	}
	info := b.info
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	success := false
	defer func() {
		if !success {
			m.remove(id, b)
		}
	}()
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(b.ctx, cancel)
	defer stop()
	peer, err := upgrade()
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed || m.deleting[id] || m.bindings[id] != b || b.ctx.Err() != nil {
		m.mu.Unlock()
		_ = peer.Close()
		return errors.ErrUnavailable
	}
	b.session = peer
	m.mu.Unlock()
	if _, err := peer.Initialize(probe, channelrpc.InitializeParams{
		ProtocolVersion: channelrpc.Subprotocol,
		ClientInfo:      channelrpc.PeerInfo{Name: "morning", Version: version.Current()},
		Capabilities:    map[string]any{"streaming": true, "files": true},
		ChannelID:       string(id),
		ChannelType:     info.ChannelType,
		AccountID:       info.AccountID,
	}); err != nil {
		return errors.ErrUpstream.Wrap(err, "Channel JSON-RPC initialize failed.")
	}
	client := channelclient.NewRPC(peer, m.timeout, channelclient.RPCOptions{})
	if err := m.prepareClient(probe, id, b, client); err != nil {
		return err
	}
	m.mu.Lock()
	m.wg.Go(func() { <-peer.Done(); m.remove(id, b) })
	m.mu.Unlock()
	success = true
	return nil
}

// prepare probes either transport and makes the same catalog, sync and call path ready.
// It serializes local commits with registration replacement so a superseded connection cannot publish metadata.
func (m *Service) prepare(probe context.Context, id base.ChannelID, b *binding, transport http.RoundTripper) error {
	return m.prepareClient(probe, id, b, channelclient.New(transport, m.timeout))
}

func (m *Service) prepareClient(probe context.Context, id base.ChannelID, b *binding, client *channelclient.Client) error {
	var err error
	m.mu.Lock()
	client.SetCaller(func(ctx context.Context, request channelclient.ToolRequest, emit func(channelclient.ToolFrame) error) (jsontext.Value, error) {
		ctx = context.WithValue(ctx, internalClientKey{}, client)
		return m.CallTool(ctx, model.ToolInvocation{CallID: base.ToolCallID(request.CallID), ChannelID: id, Name: request.Name, Arguments: request.Arguments, Stream: request.Stream}, func(frame model.ToolFrame) error {
			if emit != nil {
				return emit(channelclient.ToolFrame{ID: frame.ID, Event: frame.Event, Data: frame.Data})
			}
			return nil
		})
	})
	b.client = client
	m.mu.Unlock()
	if err := m.refreshTools(probe, id, b, client); err != nil {
		return err
	}
	var source channelclient.InfoResp
	if m.declares(id, channelclient.ToolChannelInfo) {
		source, err = client.Info(model.WithToolCaller(probe, "internal", "probe"))
		if err != nil {
			return err
		}
	}
	m.refreshResources(probe, id, b, client)
	b.commit.Lock()
	defer b.commit.Unlock()
	m.mu.Lock()
	if m.closed || m.deleting[id] || m.bindings[id] != b || !b.alive() || b.ctx.Err() != nil {
		m.mu.Unlock()
		return errors.ErrUnavailable
	}
	info := b.info
	m.mu.Unlock()
	info, err = withInfo(info, source)
	if err != nil {
		return err
	}
	saved, err := m.store.SaveInfo(probe, info)
	if err != nil {
		return err
	}
	if err := m.store.ResetSync(probe, saved.ID); err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed || m.deleting[id] || m.bindings[id] != b || b.ctx.Err() != nil {
		m.mu.Unlock()
		return errors.ErrUnavailable
	}
	info = saved
	b.info = info
	b.client = client
	b.ready = true
	if child := m.children[id]; child != nil && child.binding == b && child.ready != nil {
		child.phase, child.failure = "online", ""
		close(child.ready)
		child.ready = nil
	}
	b.connecting = false
	b.heartbeat = time.Now()
	if !b.online {
		b.online = true
		m.invalidateChannelCaches(id)
		m.publishStatus(b, true)
	}
	if m.store != nil {
		snapshot := b.info
		m.wg.Go(func() { m.RunConnected(b.ctx, snapshot) })
	}
	m.mu.Unlock()
	return nil
}

// alive is checked under the service lock.
func (b *binding) alive() bool {
	return b != nil && b.ctx.Err() == nil && (b.session != nil && !b.session.IsClosed() && (b.noHeartbeatExpiry || time.Since(b.heartbeat) < HeartbeatTimeout))
}

func (m *Service) bindingInfo(b *binding) (model.Channel, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || b == nil || b.ctx.Err() != nil {
		return model.Channel{}, false
	}
	return b.info, true
}

// remove cancels a connection before draining commits and removes only its own binding.
// Offline is published once before the drain, so slow commits cannot delay the status change.
// Closing the underlying session always happens outside m.mu to avoid lock-order deadlocks with inbound RPC handlers.
func (m *Service) remove(id base.ChannelID, b *binding) {
	m.mu.Lock()
	b.cancel()
	sess := b.session
	if m.bindings[id] == b {
		m.invalidateChannelCaches(id)
		if b.online {
			b.online = false
			m.publishStatus(b, false)
		}
	}
	m.mu.Unlock()
	if sess != nil {
		_ = sess.Close()
	}
	b.commit.Lock()
	defer b.commit.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bindings[id] == b {
		delete(m.bindings, id)
	}
}

// SetSessionTargets wires the shared live-connection session target arbitrator used by rule matching.
func (m *Service) SetSessionTargets(st *model.SessionTargets) {
	if m != nil {
		m.sessionTargets = st
	}
}

// disconnect closes a binding now, retaining its commit fence until cleanup finishes.
// The caller holds the connection lock; canceled bindings already have cleanup underway.
func (m *Service) disconnect(id base.ChannelID, b *binding) {
	if m.bindings[id] != b || b.ctx.Err() != nil {
		return
	}
	m.invalidateChannelCaches(id)
	b.cancel()
	m.wg.Go(func() { m.remove(id, b) })
}

// expire cleans up sessions with expired heartbeats and closes their connections.
func (m *Service) expire(now time.Time) {
	m.mu.Lock()
	expired := make(map[base.ChannelID]*binding)
	for id, b := range m.bindings {
		if !b.noHeartbeatExpiry && now.Sub(b.heartbeat) >= HeartbeatTimeout {
			expired[id] = b
		}
	}
	m.mu.Unlock()
	for id, b := range expired {
		m.mu.Lock()
		if m.bindings[id] == b && !b.noHeartbeatExpiry && now.Sub(b.heartbeat) >= HeartbeatTimeout {
			m.disconnect(id, b)
		}
		m.mu.Unlock()
	}
}

// SetOfflineThreshold overrides the sustained outage debounce duration before emitting channel.offline.
func (m *Service) SetOfflineThreshold(d time.Duration) {
	if m == nil || d <= 0 {
		return
	}
	m.mu.Lock()
	m.offlineThreshold = d
	m.mu.Unlock()
}

// SetChannelDisabledChecker registers a callback reporting whether a managed local Channel is disabled.
// Callers must never assume the callback runs under m.mu; Service invokes it only outside m.mu to preserve lock ordering.
func (m *Service) SetChannelDisabledChecker(fn func(base.ChannelID) bool) {
	if m == nil {
		return
	}
	if fn == nil {
		m.channelDisabled.Store(nil)
		return
	}
	m.channelDisabled.Store(&fn)
}

// SetLocalAgentDeleter registers a critical-section wrapper that atomically disables, stops, deletes, and detaches a managed local Agent Channel.
func (m *Service) SetLocalAgentDeleter(fn func(context.Context, base.ChannelID, func(context.Context) error) error) {
	if m == nil {
		return
	}
	if fn == nil {
		m.localAgentDeleter.Store(nil)
		return
	}
	m.localAgentDeleter.Store(&fn)
}

// localAgentChannelInfo reports whether a local Channel belongs to a local Agent, whether its config switch is enabled,
// and whether its Channel ID is explicitly tracked in persisted localAgents settings.
func (m *Service) localAgentChannelInfo(ctx context.Context, row model.Channel) (isLocalAgent, enabled, managedInSetting bool) {
	if _, ok := base.LookupLocalAgentByChannelType(row.ChannelType); ok || row.ChannelType == base.ChannelTypeOpenCode {
		isLocalAgent = true
	}
	if m == nil || m.store == nil || row.ID == "" {
		return isLocalAgent, false, false
	}
	raw, err := m.store.SettingValue(ctx, localAgentsSetting)
	if errors.Is(err, errors.ErrNotFound) || raw == "" {
		return isLocalAgent, false, false
	}
	if err != nil {
		return isLocalAgent, isLocalAgent, false
	}
	var state model.LocalAgentsSetting
	if json.Unmarshal([]byte(raw), &state) != nil {
		return isLocalAgent, false, false
	}
	for agent, entry := range state.Agents {
		spec, ok := base.LookupLocalAgent(agent)
		if !ok {
			continue
		}
		matchedID := entry.ChannelID == row.ID
		if !matchedID {
			for _, wslID := range entry.WSLChannels {
				if wslID == row.ID {
					matchedID = true
					break
				}
			}
		}
		if matchedID {
			return true, entry.Enabled, true
		}
		if spec.ChannelType == row.ChannelType && entry.ChannelID == "" && len(entry.WSLChannels) == 0 && entry.Enabled {
			return true, true, false
		}
	}
	return isLocalAgent, false, false
}

func (m *Service) isStarted() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	started := m.started && !m.closed
	m.mu.Unlock()
	return started
}

func (m *Service) isChannelDisabled(ctx context.Context, id base.ChannelID) bool {
	if m == nil || id == "" {
		return false
	}
	if fn := m.channelDisabled.Load(); fn != nil {
		return (*fn)(id)
	}
	if m.store == nil {
		return false
	}
	raw, err := m.store.SettingValue(ctx, localAgentsSetting)
	if errors.Is(err, errors.ErrNotFound) || raw == "" {
		return false
	}
	if err != nil {
		return true
	}
	var state model.LocalAgentsSetting
	if json.Unmarshal([]byte(raw), &state) != nil {
		return false
	}
	for agent, entry := range state.Agents {
		if _, ok := base.LookupLocalAgent(agent); !ok || entry.Enabled {
			continue
		}
		if entry.ChannelID == id {
			return true
		}
		for _, wslID := range entry.WSLChannels {
			if wslID == id {
				return true
			}
		}
	}
	return false
}

// CancelOfflineTimer stops any pending sustained-offline timer and clears outage suppression for id.
func (m *Service) CancelOfflineTimer(id base.ChannelID) {
	if m == nil || id == "" {
		return
	}
	m.mu.Lock()
	m.cancelOfflineLocked(id, true)
	m.mu.Unlock()
}

func (m *Service) scheduleOfflineLocked(id base.ChannelID, since time.Time) {
	if m.closed || id == "" || m.offlineEmitted[id] || m.offlineTimers[id] != nil {
		return
	}
	threshold := m.offlineThreshold
	if threshold <= 0 {
		threshold = DefaultOfflineThreshold
	}
	entry := &offlineEntry{since: since.UTC()}
	entry.timer = time.AfterFunc(threshold, func() { m.fireOffline(id, entry) })
	m.offlineTimers[id] = entry
}

func (m *Service) cancelOfflineLocked(id base.ChannelID, resetEmitted bool) {
	if entry := m.offlineTimers[id]; entry != nil {
		entry.timer.Stop()
		delete(m.offlineTimers, id)
	}
	if resetEmitted {
		delete(m.offlineEmitted, id)
	}
}

func (m *Service) fireOffline(id base.ChannelID, entry *offlineEntry) {
	m.mu.Lock()
	if m.closed || m.offlineTimers[id] != entry || m.offlineEmitted[id] {
		m.mu.Unlock()
		return
	}
	if b := m.bindings[id]; b != nil && b.online {
		delete(m.offlineTimers, id)
		m.mu.Unlock()
		return
	}
	delete(m.offlineTimers, id)
	m.offlineEmitted[id] = true
	m.wg.Add(1)
	eventsSvc := m.events
	store := m.store
	since := entry.since
	toolCtx := m.toolContext
	m.mu.Unlock()
	defer m.wg.Done()

	if eventsSvc == nil || toolCtx.Err() != nil {
		return
	}
	if m.isChannelDisabled(toolCtx, id) {
		m.mu.Lock()
		delete(m.offlineEmitted, id)
		m.mu.Unlock()
		return
	}
	if store != nil {
		ch, err := store.Channel(toolCtx, string(id))
		if err != nil || ch.ChannelType == "morning" {
			return
		}
	}
	payload, err := json.Marshal(struct {
		Since time.Time `json:"since"`
	}{Since: since.UTC()})
	if err != nil {
		return
	}
	ev := event.Event{
		ChannelID: string(id),
		Type:      event.ChannelOffline,
		Time:      time.Now(),
		Data:      jsontext.Value(payload),
	}
	if m.hasEventAdmission() {
		ref, refErr := model.ChannelEventReference(ev)
		if refErr != nil {
			return
		}
		if _, err := eventsSvc.PublishBatch(toolCtx, []model.EventBatchItem{{Event: ev, Reference: &ref}}); err != nil && toolCtx.Err() == nil {
			xlog.WithError(zerolog.Ctx(toolCtx).Warn().Str("channelID", string(id)), err).Msg("channel.offline publish failed")
		}
		return
	}
	if _, err := eventsSvc.Publish(toolCtx, ev); err != nil && toolCtx.Err() == nil {
		xlog.WithError(zerolog.Ctx(toolCtx).Warn().Str("channelID", string(id)), err).Msg("channel.offline publish failed")
	}
}

// publishStatus publishes the binding's online status under its Channel, using Channel event subscriptions and authorization.
// The caller holds the connection lock and has detected a state change: each state is published once, in connection transition order.
// Publishing is nonblocking; failures are logged without changing the connection or online status decision.
func (m *Service) publishStatus(b *binding, online bool) {
	m.notifyAdvertisements()
	if online {
		m.cancelOfflineLocked(b.info.ID, true)
	} else {
		m.scheduleOfflineLocked(b.info.ID, time.Now().UTC())
	}
	if m.events == nil {
		return
	}
	data := jsontext.Value(`{"online":false}`)
	if online {
		data = jsontext.Value(`{"online":true}`)
	}
	if _, err := m.events.Publish(context.Background(), event.Event{ChannelID: string(b.info.ID), Type: event.ChannelStatus, Time: time.Now(), Data: data}); err != nil {
		zerolog.Ctx(b.ctx).Warn().Str("channelID", string(b.info.ID)).Msg("Channel status notification failed")
	}
}

// GetClient returns an HTTP client pinned to the ChannelID's connection; failures or disconnects do not reroute automatically.
func (m *Service) GetClient(id base.ChannelID) (*channelclient.Client, error) {
	client, _, err := m.clientWithSelfID(id)
	return client, err
}

func (m *Service) clientWithSelfID(id base.ChannelID) (*channelclient.Client, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bindings[id]
	if !m.closed && b != nil && b.ready && b.alive() {
		return b.client, b.info.SelfID, nil
	}
	return nil, "", agenttool.PreDispatchError(model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Channel is offline or not ready."))
}

// IsOnline uses only the current connection, never database state.
func (m *Service) IsOnline(id base.ChannelID) bool {
	for _, row := range m.remoteCatalog() {
		if row.Channel.ID == id {
			return row.Online
		}
	}
	_, err := m.GetClient(id)
	return err == nil
}

// Close stops new connections, heartbeat cleanup, and readiness work, closes all connections, and waits for exit.
// It also waits for reverse HTTP handlers to finish cleanup; closing their server only cancels the requests.
func (m *Service) Close() error {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		for id, entry := range m.offlineTimers {
			entry.timer.Stop()
			delete(m.offlineTimers, id)
		}
		m.stopTools()
		close(m.stop)
	}
	children := make([]*localChild, 0, len(m.children))
	for _, child := range m.children {
		child.cancel()
		children = append(children, child)
	}
	m.mu.Unlock()
	for _, child := range children {
		<-child.done
	}
	var backupErr error
	if m.backups != nil {
		backupErr = m.backups.close()
	}
	m.mu.Lock()
	values := make(map[base.ChannelID]*binding, len(m.bindings))
	sessions := make([]liveSession, 0, len(m.bindings))
	for id, b := range m.bindings {
		b.cancel()
		if b.session != nil {
			sessions = append(sessions, b.session)
		}
		values[id] = b
	}
	m.mu.Unlock()
	for _, sess := range sessions {
		_ = sess.Close()
	}
	for id, b := range values {
		m.remove(id, b)
	}
	m.wg.Wait()
	return backupErr
}

// ApplyCurrent checks the pinned connection used for reading before committing a local transaction, rejecting stale connection results.
// fn only commits locally and does not call back into Service.
func (m *Service) ApplyCurrent(id base.ChannelID, client *channelclient.Client, fn func() error) error {
	m.mu.Lock()
	b := m.bindings[id]
	m.mu.Unlock()
	if b == nil {
		return errors.ErrConflict
	}
	b.commit.Lock()
	defer b.commit.Unlock()
	m.mu.Lock()
	valid := !m.closed && m.bindings[id] == b && b.client == client && b.ready && b.alive()
	m.mu.Unlock()
	if !valid {
		return errors.ErrConflict.New("Channel connection changed before sync commit.")
	}
	return fn()
}

type sessionKey struct{}

// ApplySession checks the committing session after acquiring the sync gate; trusted internal calls without a session execute directly.
// fn only commits local data or publishes nonblocking notifications and does not call back into Service.
func (m *Service) ApplySession(ctx context.Context, fn func() error) error {
	b, ok := ctx.Value(sessionKey{}).(*binding)
	if !ok {
		return fn()
	}
	b.commit.Lock()
	defer b.commit.Unlock()
	m.mu.Lock()
	valid := !m.closed && m.bindings[b.info.ID] == b && b.ctx.Err() == nil
	m.mu.Unlock()
	if !valid {
		return errors.ErrUnauthenticated
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn()
}
