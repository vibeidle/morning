package link

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// KeyVerifier always reads current validity, including expiration and rotation.
type KeyVerifier interface {
	Verify(context.Context, string) (*model.APIKey, error)
	Changes() <-chan struct{}
}

// Config bounds live credential verification and network reconnect backoff.
type Config struct {
	// Now stamps local owner generations; Elapsed measures expiry independently of wall time.
	Now     func() time.Time
	Elapsed func() time.Duration
	// CheckInterval defaults to 30 seconds and cannot exceed 30 seconds.
	CheckInterval time.Duration
	// RetryMin defaults to one second.
	RetryMin time.Duration
	// RetryMax defaults to 30 seconds.
	RetryMax time.Duration
}

// Service owns both link directions and their cancellation; Close precedes closing the store.
// Channels supplies local identities and declarations for advertisement.
type Channels interface {
	Advertisements(context.Context) ([]model.RemoteChannel, error)
	AdvertisementChanges() <-chan struct{}
}

// Events provides bounded live observation and local publication without source ingestion.
type Events interface {
	Observe() (*event.Subscription, error)
	Publish(context.Context, event.Event) (event.PublishResult, error)
	PublishRemote(context.Context, event.Event) (event.PublishResult, error)
}

type Service struct {
	advertisementChanged      chan struct{}
	subscriptionChanged       chan struct{}
	subGen                    uint64
	events                    Events
	directorySyncTrigger      func(base.ChannelID, bool)
	directoryWatermarkTrigger func(base.ChannelID, base.MorningID, int64, int64)
	online                    map[base.ChannelID]bool
	confirmedOwners           map[base.ChannelID]base.MorningID
	channels                  Channels
	handler                   http.Handler
	store                     *db.Store
	keys                      KeyVerifier
	config                    Config
	// manage serializes configuration changes through their handshake and durable commit.
	manage sync.Mutex
	// admitMu serializes remote Channel persistence with offline Channel deletion outside mu.
	admitMu sync.Mutex
	// statusMu serializes aggregate channel.status transitions outside mu.
	statusMu        sync.Mutex
	mu              sync.Mutex
	peerOfferMu     map[base.MorningID]*sync.Mutex
	removing        map[base.MorningID]chan struct{}
	removingPending map[base.MorningID]*removingPendingEvents
	generations     map[base.MorningID]*ownerGenerations
	ownerTimestamp  time.Time
	// lastStamp is the newest owner generation issued, restored from settings at Start.
	lastStamp time.Time
	localID   base.MorningID
	outbound  map[base.MorningID]*connection
	inbound   map[base.MorningID]*connection
	ctx       context.Context
	cancel    context.CancelFunc
	closed    bool
	wg        sync.WaitGroup
}

type removingPendingEvents struct {
	syncStatuses bool
	reasons      []string
}

type connection struct {
	inbound                  bool
	row                      model.Morning
	opMu                     sync.Mutex
	session                  *tunnel.Session
	ctx                      context.Context
	cancel                   context.CancelFunc
	done                     chan struct{}
	handlersDone             chan struct{}
	handlersOnce             sync.Once
	advertised               []model.RemoteChannel
	offers                   []model.PeerChannelOffer
	peerSubscribed           map[base.ChannelID]bool
	peerSubscribedKnown      bool
	peerSubscribedGen        uint64
	peerShareStatuses        map[base.ChannelID]string
	peerAcceptsShares        *bool
	peerSupportsChannelIcon  bool
	directGeneration         time.Time
	directChannelGenerations map[base.ChannelID]time.Time
	channelsReady            bool
	removed                  bool
	transport                http.RoundTripper
	shareError               string
}

func (c *connection) markHandlersDone() {
	if c == nil || c.handlersDone == nil {
		return
	}
	c.handlersOnce.Do(func() { close(c.handlersDone) })
}

func (c *connection) connected() bool {
	return c != nil && c.ctx.Err() == nil && c.session != nil && !c.session.IsClosed()
}

func (c *connection) exited() bool {
	if c == nil || c.ctx.Err() != nil {
		return true
	}
	if c.done == nil {
		return false
	}
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *connection) isDirect(e model.RemoteChannel) bool {
	return e.Degree == 1 && e.Channel.MorningID == c.row.ID
}

// blocksInbound includes a reserved direction whose upgrade has not yet produced a session.
func (c *connection) blocksInbound() bool {
	return c != nil && (c.session == nil || c.connected())
}

// New constructs an idle link owner. Start must finish before requests are accepted.
func New(store *db.Store, keys KeyVerifier, cfg Config) (*Service, error) {
	if store == nil || keys == nil {
		return nil, errors.ErrInvalidArgument
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Elapsed == nil {
		start := time.Now()
		cfg.Elapsed = func() time.Duration { return time.Since(start) }
	}
	if cfg.CheckInterval == 0 {
		cfg.CheckInterval = 30 * time.Second
	}
	if cfg.RetryMin == 0 {
		cfg.RetryMin = time.Second
	}
	if cfg.RetryMax == 0 {
		cfg.RetryMax = 30 * time.Second
	}
	if cfg.CheckInterval <= 0 || cfg.CheckInterval > 30*time.Second || cfg.RetryMin <= 0 || cfg.RetryMax < cfg.RetryMin {
		return nil, errors.ErrInvalidArgument
	}
	return &Service{advertisementChanged: make(chan struct{}), subscriptionChanged: make(chan struct{}), confirmedOwners: make(map[base.ChannelID]base.MorningID), store: store, keys: keys, config: cfg, removing: make(map[base.MorningID]chan struct{}), removingPending: make(map[base.MorningID]*removingPendingEvents), generations: make(map[base.MorningID]*ownerGenerations), ownerTimestamp: cfg.Now().UTC(), outbound: make(map[base.MorningID]*connection), inbound: make(map[base.MorningID]*connection)}, nil
}

func (s *Service) deferEventWhileRemovingLocked(c *connection, syncStatus bool, reason string) bool {
	if c != nil && c.removed {
		return true
	}
	if c == nil {
		return false
	}
	pending := s.removingPending[c.row.ID]
	if pending == nil {
		return false
	}
	if syncStatus {
		pending.syncStatuses = true
	}
	if reason != "" {
		pending.reasons = append(pending.reasons, reason)
	}
	return true
}

// SetChannels binds advertisement and the restricted read router before Start.
func (s *Service) SetChannels(channels Channels, handler http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.channels, s.handler = channels, handler
}

func (s *Service) channelSource() Channels {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.channels
}

// SetEvents binds live event delivery before Start.
func (s *Service) SetEvents(events Events) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = events
	s.online = make(map[base.ChannelID]bool)
}

// Start reconnects enabled outbound configurations; inbound records never cause a dial.
func (s *Service) Start(ctx context.Context) error {
	s.manage.Lock()
	defer s.manage.Unlock()
	local, err := s.store.EnsureMorning(ctx)
	if err != nil {
		return err
	}
	rows, err := s.store.Mornings(ctx)
	if err != nil {
		return err
	}
	allChannels, err := s.store.AllChannels(ctx)
	if err != nil {
		return err
	}
	if err := s.loadOwnerStamp(ctx); err != nil {
		return err
	}
	s.stampOwner(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx != nil || s.closed {
		return errors.ErrConflict
	}
	s.localID = local.ID
	s.confirmedOwners = make(map[base.ChannelID]base.MorningID, len(allChannels))
	for _, ch := range allChannels {
		s.confirmedOwners[ch.ID] = ch.MorningID
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.wg.Go(s.watchState)
	s.wg.Go(s.watchOfflineShares)
	for _, row := range rows {
		if !row.Local && row.URL != "" && row.Enabled && !row.OutboundPaused {
			s.startOutbound(row, nil)
		}
	}
	return nil
}

func (s *Service) identity(ctx context.Context) (Identity, error) {
	row, err := s.store.Morning(ctx)
	return Identity{ID: row.ID, Name: row.Name, Version: Version}, err
}

// IdentityHeader returns the local protocol header without credentials.
func (s *Service) IdentityHeader(ctx context.Context) (string, error) {
	value, err := s.identity(ctx)
	return EncodeIdentity(value), err
}

// IdentityHeaderForKey returns the local protocol header enriched with acceptsShares when the incoming key is valid.
func (s *Service) IdentityHeaderForKey(ctx context.Context, rawKey string) (string, error) {
	header, _, err := s.IdentityHeadersForKey(ctx, rawKey)
	return header, err
}

// IdentityHeadersForKey returns the wire-compatible X-Morning-Link header plus an optional keyRestricted flag
// carried in a separate HTTP response header when rawKey verifies cleanly.
func (s *Service) IdentityHeadersForKey(ctx context.Context, rawKey string) (string, *bool, error) {
	value, err := s.identity(ctx)
	if err != nil {
		return "", nil, err
	}
	var keyRestricted *bool
	if rawKey != "" {
		if key, verifyErr := s.keys.Verify(ctx, rawKey); verifyErr == nil && key != nil {
			accepts := key.Admin || key.MorningAccess
			value.AcceptsShares = &accepts
			restricted := !key.Admin
			keyRestricted = &restricted
		}
	}
	return EncodeIdentity(value), keyRestricted, nil
}

// Add handshakes before persisting. Re-adding a disconnected URL updates its key; live duplicates return conflict.
// A different URL cannot replace the configured outbound direction for the same identity.
func (s *Service) Add(ctx context.Context, address, key string, alias *string) (model.InstanceLink, error) {
	return s.add(ctx, "", address, key, alias, false)
}

// UpdateKey smoothly rotates the API key on an existing (even live) outbound link, rolling back if the new key fails.
// It never recreates a device that has already been removed or replaced.
func (s *Service) UpdateKey(ctx context.Context, targetRef, address, key string, alias *string) (model.InstanceLink, error) {
	return s.add(ctx, targetRef, address, key, alias, true)
}

func (s *Service) add(ctx context.Context, targetRef, address, key string, alias *string, updateKey bool) (model.InstanceLink, error) {
	address, err := normalizeURL(address)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if err := model.ValidateAPIKey(key); err != nil || alias != nil && !model.ValidAlias(*alias) {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Invalid key or instance alias.")
	}
	s.manage.Lock()
	defer s.manage.Unlock()
	rows, err := s.store.Mornings(ctx)
	if err != nil {
		return model.InstanceLink{}, err
	}
	row := model.Morning{URL: address, Key: key, Enabled: true}
	var original model.Morning
	foundOriginal := false
	for _, current := range rows {
		if updateKey && targetRef != "" {
			if !current.Local && current.DirectLink && string(current.ID) == targetRef {
				original = current
				foundOriginal = true
				break
			}
		} else if current.URL == address && (!updateKey || (!current.Local && current.DirectLink)) {
			original = current
			foundOriginal = true
		}
	}
	if updateKey {
		if !foundOriginal || original.URL == "" {
			return model.InstanceLink{}, errors.ErrNotFound.New("Remote device no longer has an outbound link; refresh and try again.")
		}
		if original.URL != address {
			return model.InstanceLink{}, errors.ErrConflict.New("Remote device address changed; refresh and try again.")
		}
	}
	if foundOriginal {
		row.ID, row.Name, row.Alias = original.ID, original.Name, original.Alias
		row.SharedChannelPermissions = original.SharedChannelPermissions
	}
	if alias != nil {
		row.Alias = *alias
	}

	s.mu.Lock()
	if s.closed || s.ctx == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return model.InstanceLink{}, errors.ErrUnavailable
	}
	previous := s.outbound[row.ID]
	if previous != nil && previous.session != nil && !previous.session.IsClosed() && !updateKey {
		s.mu.Unlock()
		return model.InstanceLink{}, &model.LinkDuplicateError{
			RemoteID:   original.ID,
			RemoteName: original.Name,
			Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "An outbound link already exists."),
		}
	}
	if previous != nil {
		previous.cancel()
	}
	lifetime := s.ctx
	s.mu.Unlock()
	if previous != nil {
		<-previous.done
	}
	committed := false
	defer func() {
		if !committed && previous != nil && original.Enabled {
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.closed && lifetime.Err() == nil {
				s.startOutbound(original, nil)
			}
		}
	}()

	attempt, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()
	var session *tunnel.Session
	var remote Identity
	maxAttempts := 1
	if updateKey && previous != nil {
		maxAttempts = 6
	}
	for i := range maxAttempts {
		session, remote, err = s.dial(attempt, row)
		if err == nil {
			break
		}
		if i+1 < maxAttempts {
			if _, isIDChanged := errors.AsType[*model.LinkIdentityChangedError](err); !isIDChanged {
				if _, isProto := errors.AsType[*model.LinkProtocolMismatchError](err); !isProto && !errors.Is(err, model.ErrLinkSelf) {
					if hs, ok := errors.AsType[*tunnel.HandshakeError](err); ok && hs.StatusCode == http.StatusConflict {
						timer := time.NewTimer(time.Duration(i+1) * 50 * time.Millisecond)
						select {
						case <-attempt.Done():
							timer.Stop()
							return model.InstanceLink{}, attempt.Err()
						case <-timer.C:
						}
						continue
					}
				}
			}
		}
		if idErr, ok := errors.AsType[*model.LinkIdentityChangedError](err); ok && original.ID != "" {
			if cand, candErr := s.buildIdentityCandidate(ctx, original, address, key, remote, false); candErr == nil {
				idErr.Candidate = cand
			} else {
				idErr.Candidate.PreviousMorningName = original.Name
				idErr.Candidate.KeyValid = remote.AcceptsShares != nil
				idErr.Candidate.KeyRestricted = remote.KeyRestricted != nil && *remote.KeyRestricted
				idErr.Candidate.ProbeStatus = model.ReplaceProbeStatusUnreachable
				idErr.Candidate.MatchedChannels = []model.RemoteIdentityMatchedChannel{}
				idErr.Candidate.CleanableChannels = []model.RemoteIdentityCleanableChannel{}
			}
		}
		return model.InstanceLink{}, err
	}
	row.ID, row.Name = remote.ID, remote.Name
	for _, current := range rows {
		if current.ID == row.ID && current.URL != "" && current.URL != row.URL {
			_ = session.Close()
			return model.InstanceLink{}, &model.LinkDuplicateError{
				RemoteID:   current.ID,
				RemoteName: current.Name,
				Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "This instance already has an outbound URL."),
			}
		}
		if current.ID == row.ID && alias == nil {
			row.Alias = current.Alias
		}
	}
	if err := s.store.SaveRemote(attempt, row, true); err != nil {
		_ = session.Close()
		return model.InstanceLink{}, err
	}
	s.mu.Lock()
	if s.closed || lifetime.Err() != nil {
		s.mu.Unlock()
		_ = session.Close()
		return model.InstanceLink{}, errors.ErrUnavailable
	}
	s.startOutbound(row, session)
	applyRemoteHandshakeLocked(s.outbound[row.ID], remote)
	committed = true
	s.mu.Unlock()
	s.publishRemoteUpdated(row.ID, "connected")
	return s.get(ctx, row.ID)
}

// startOutbound runs under mu, which fences WaitGroup additions against Close.
func (s *Service) startOutbound(row model.Morning, session *tunnel.Session) {
	ctx, cancel := context.WithCancel(s.ctx)
	c := &connection{row: row, session: session, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	if session != nil {
		c.transport = session.Transport()
	}
	s.outbound[row.ID] = c
	s.wg.Go(func() { defer close(c.done); s.runOutbound(c) })
}

func applyRemoteHandshakeLocked(c *connection, remote Identity) {
	if c == nil {
		return
	}
	if remote.AcceptsShares != nil {
		v := *remote.AcceptsShares
		c.peerAcceptsShares = &v
	}
	c.peerSupportsChannelIcon = remote.SupportsChannelIcon
}

// Accept reserves one inbound direction, binds the inbound peer against an active API key
// before upgrading the WebSocket tunnel, and rolls back the row (or deletes a brand-new row) if upgrade fails.
// The previous snapshot remains offline until the replacement connection advertises its own.
func (s *Service) Accept(ctx context.Context, header, key string, upgrade func() (*tunnel.Session, error)) error {
	return s.AcceptWithCapabilities(ctx, header, "", key, upgrade)
}

// AcceptWithCapabilities accepts an inbound link handshake and records optional peer capabilities from CapabilitiesHeader.
func (s *Service) AcceptWithCapabilities(ctx context.Context, header, capabilitiesHeader, key string, upgrade func() (*tunnel.Session, error)) error {
	remote, err := DecodeIdentity(header)
	if err != nil {
		return err
	}
	remote.SupportsChannelIcon = hasCapabilityHeader(capabilitiesHeader, CapabilityChannelIcon)
	local, err := s.identity(ctx)
	if err != nil {
		return err
	}
	if err := checkIdentity(local, remote); err != nil {
		return err
	}
	credential, err := s.keys.Verify(ctx, key)
	if err != nil {
		return err
	}
	if existing, existErr := s.store.MorningByID(ctx, remote.ID); existErr == nil && existing.InboundPaused {
		return model.ErrLinkPaused.Wrap(errors.ErrUnavailable, "Connection is paused by the remote device.")
	}
	if upgrade == nil {
		return nil
	}
	for {
		s.mu.Lock()
		if s.closed || s.ctx == nil || s.ctx.Err() != nil {
			s.mu.Unlock()
			return errors.ErrUnavailable
		}
		wait := s.removing[remote.ID]
		if wait == nil {
			break
		}
		s.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	previous := s.inbound[remote.ID]
	if previous.blocksInbound() {
		s.mu.Unlock()
		return errors.ErrConflict.New(inboundConflictMessage(remote.ID))
	}
	lifetime, cancel := context.WithCancel(s.ctx)
	c := &connection{inbound: true, row: model.Morning{ID: remote.ID, Name: remote.Name, Key: key, Accessor: credential.ID}, peerSupportsChannelIcon: remote.SupportsChannelIcon, ctx: lifetime, cancel: cancel, done: make(chan struct{}), handlersDone: make(chan struct{})}
	if previous != nil {
		c.advertised = slices.Clone(previous.advertised)
	}
	s.inbound[remote.ID] = c
	s.wg.Add(1)
	s.mu.Unlock()
	success := false
	defer func() {
		if !success {
			cancel()
			s.mu.Lock()
			delete(s.inbound, remote.ID)
			if previous != nil {
				previous.advertised = c.advertised
				s.inbound[remote.ID] = previous
			}
			s.mu.Unlock()
			c.markHandlersDone()
			close(c.done)
			s.wg.Done()
		}
	}()
	prevRow, prevErr := s.store.MorningByID(ctx, remote.ID)
	hadRow := prevErr == nil
	if err := s.store.SaveRemote(ctx, c.row, false); err != nil {
		return err
	}
	session, err := upgrade()
	if err != nil {
		if hadRow {
			_ = s.store.RollbackInboundRemote(context.WithoutCancel(ctx), prevRow, c.row.Accessor)
		} else {
			_ = s.store.DeleteRemote(context.WithoutCancel(ctx), remote.ID)
		}
		return err
	}
	stop := context.AfterFunc(lifetime, func() { _ = session.Close() })
	defer stop()
	s.mu.Lock()
	c.session = session
	c.transport = session.Transport()
	s.mu.Unlock()
	success = true
	s.publishRemoteUpdated(remote.ID, "inbound_connected")
	go func() {
		defer s.wg.Done()
		defer close(c.done)
		defer c.markHandlersDone()
		defer cancel()
		_ = s.watch(c, true)
		s.mu.Lock()
		suppressed := s.deferEventWhileRemovingLocked(c, true, "inbound_disconnected")
		s.notifyAdvertisements()
		s.mu.Unlock()
		if !suppressed {
			s.syncStatuses()
			s.publishRemoteUpdated(remote.ID, "inbound_disconnected")
		}
	}()
	return nil
}

// List returns only directly linked remote devices, excluding the local instance and indirect multi-hop owners.
func (s *Service) List(ctx context.Context) ([]model.InstanceLink, error) {
	rows, err := s.store.DirectLinkMornings(ctx)
	if err != nil {
		return nil, err
	}
	allOffers, err := s.store.AllActivePeerChannelOffers(ctx)
	if err != nil {
		return nil, err
	}
	enablements, err := s.store.AllChannelEnablements(ctx)
	if err != nil {
		return nil, err
	}
	pendingClaims, err := s.store.ListOwnershipClaims(ctx, model.ClaimStatusPending)
	if err != nil {
		return nil, err
	}
	keyInfoByID := s.loadKeyModes(ctx, rows)

	offersByPeer := make(map[base.MorningID][]model.PeerChannelOffer)
	for _, o := range allOffers {
		offersByPeer[o.PeerDeviceID] = append(offersByPeer[o.PeerDeviceID], o)
	}
	claimsByPeer := make(map[base.MorningID]int)
	for _, cl := range pendingClaims {
		if cl.IncomingPeerDeviceID != "" {
			claimsByPeer[cl.IncomingPeerDeviceID]++
		} else if cl.IncomingMorningID != "" {
			claimsByPeer[cl.IncomingMorningID]++
		}
	}

	result := make([]model.InstanceLink, 0, len(rows))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range rows {
		received := []string{}
		if c := s.inbound[row.ID]; s.live(c) {
			for _, item := range c.advertised {
				if s.valid(item) {
					received = append(received, string(item.Channel.ID))
				}
			}
			slices.Sort(received)
			received = slices.Compact(received)
		}
		shareError := ""
		var peerAccepts *bool
		var shareStatuses map[string]string
		mergeShareStatuses := func(c *connection) {
			if c == nil || len(c.peerShareStatuses) == 0 {
				return
			}
			if shareStatuses == nil {
				shareStatuses = make(map[string]string, len(c.peerShareStatuses))
			}
			for chID, st := range c.peerShareStatuses {
				shareStatuses[string(chID)] = st
			}
		}
		mergeShareStatuses(s.inbound[row.ID])
		if c := s.outbound[row.ID]; c != nil {
			shareError = c.shareError
			if c.peerAcceptsShares != nil {
				v := *c.peerAcceptsShares
				peerAccepts = &v
			}
			mergeShareStatuses(c)
		}
		var pendingShare *model.PendingShareRequest
		if !row.PendingShareRequest.IsSQLNull() && len(row.PendingShareRequest.Bytes()) > 0 {
			if decoded, decErr := row.PendingShareRequest.Decode[model.PendingShareRequest](); decErr == nil && !decoded.Dismissed && decoded.Count > 0 {
				pendingShare = &decoded
			}
		}
		offered := offersByPeer[row.ID]
		enabledCount, unseenCount := 0, 0
		for _, o := range offered {
			state := enablements[o.ChannelID]
			if state == model.ChannelEnablementEnabled {
				enabledCount++
			}
			if !o.Seen && (state == "" || state == model.ChannelEnablementUndecided) {
				unseenCount++
			}
		}
		km := keyInfoByID[row.ID]
		result = append(result, model.InstanceLink{
			ReceivedChannelIDs:    received,
			ShareError:            shareError,
			Instance:              row,
			OutboundConnected:     s.outbound[row.ID].connected(),
			InboundConnected:      s.inbound[row.ID].connected(),
			PeerAcceptsShares:     peerAccepts,
			OfferedCount:          len(offered),
			EnabledCount:          enabledCount,
			UnseenCount:           unseenCount,
			PendingClaimsCount:    claimsByPeer[row.ID],
			KeyMode:               km.mode,
			KeySharedDevices:      km.otherDevices,
			SharedChannelStatuses: shareStatuses,
			PendingShareRequest:   pendingShare,
		})
	}
	return result, nil
}
func (s *Service) get(ctx context.Context, id base.MorningID) (model.InstanceLink, error) {
	rows, err := s.List(ctx)
	if err != nil {
		return model.InstanceLink{}, err
	}
	for _, row := range rows {
		if row.Instance.ID == id {
			return row, nil
		}
	}
	return model.InstanceLink{}, errors.ErrNotFound
}
func (s *Service) resolve(ctx context.Context, ref string) (model.Morning, error) {
	rows, err := s.store.Mornings(ctx)
	if err != nil {
		return model.Morning{}, err
	}
	if ref == "" {
		return model.Morning{}, errors.ErrInvalidArgument
	}
	for _, value := range []func(model.Morning) string{func(v model.Morning) string { return string(v.ID) }, func(v model.Morning) string { return v.Alias }, func(v model.Morning) string { return v.Name }} {
		var matches []model.Morning
		for _, row := range rows {
			if value(row) == ref {
				matches = append(matches, row)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			ids := make([]string, len(matches))
			for i, row := range matches {
				ids[i] = string(row.ID)
			}
			slices.Sort(ids)
			return model.Morning{}, errors.ErrConflict.New("Ambiguous instance reference: " + strings.Join(ids, ", "))
		}
	}
	return model.Morning{}, errors.ErrNotFound
}

// SetAlias edits a local reference, including the local instance's alias.
func (s *Service) SetAlias(ctx context.Context, ref, alias string) (model.InstanceLink, error) {
	if !model.ValidAlias(alias) {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Invalid instance alias.")
	}
	s.manage.Lock()
	defer s.manage.Unlock()
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if err := s.store.SetMorningAlias(ctx, row.ID, alias); err != nil {
		return model.InstanceLink{}, err
	}
	return s.get(ctx, row.ID)
}

// Remove performs one-step standard removal of a direct remote device.
func (s *Service) Remove(ctx context.Context, ref string) error {
	return s.RemoveWithOptions(ctx, ref, model.RemoteRemovalOptions{Mode: model.RemoveModeStandard})
}

// Close cancels links and waits for every owner before the database is closed.
func (s *Service) Close() error {
	s.mu.Lock()
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.manage.Lock()
	defer s.manage.Unlock()
	s.wg.Wait()
	return nil
}

// SetShares accepts only local Channel IDs and requires an existing outbound configuration.
func (s *Service) SetShares(ctx context.Context, ref string, grants []base.ChannelPermission) (model.InstanceLink, error) {
	s.manage.Lock()
	defer s.manage.Unlock()
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if row.Local || row.URL == "" {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Sharing requires an outbound link.")
	}
	local, err := s.store.Morning(ctx)
	if err != nil {
		return model.InstanceLink{}, err
	}
	seen := map[string]bool{}
	for _, grant := range grants {
		id := grant.ChannelID
		if seen[id] {
			return model.InstanceLink{}, errors.ErrInvalidArgument.New("Duplicate Channel permission.")
		}
		seen[id] = true
		if err := base.ChannelID(id).Validate(); err != nil {
			return model.InstanceLink{}, err
		}
		channel, err := s.store.Channel(ctx, id)
		if err != nil {
			return model.InstanceLink{}, err
		}
		if channel.MorningID != local.ID {
			return model.InstanceLink{}, errors.ErrInvalidArgument.New("Only local Channels can be shared.")
		}
	}
	if err := s.store.SetRemoteShares(ctx, row.ID, grants); err != nil {
		return model.InstanceLink{}, err
	}
	s.mu.Lock()
	s.notifyAdvertisements()
	s.mu.Unlock()
	s.publishRemoteUpdated(row.ID, "shares_updated")
	return s.get(ctx, row.ID)
}

func (s *Service) sharePrincipal(ctx context.Context, c *connection) (*auth.Principal, error) {
	row, err := s.resolve(ctx, string(c.row.ID))
	if err != nil {
		return nil, err
	}
	grants, err := row.SharedChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return nil, err
	}
	return &auth.Principal{Kind: auth.InstanceLink, Subject: string(row.ID), ChannelPermissions: grants}, nil
}
