package link

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"io"
	"mime"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
	"github.com/vibeidle/morning/pkg/xlog"
)

type verifiedKeyContextKey struct{}

func withVerifiedKey(ctx context.Context, key *model.APIKey) context.Context {
	return context.WithValue(ctx, verifiedKeyContextKey{}, key)
}

func verifiedKey(ctx context.Context) (*model.APIKey, bool) {
	key, ok := ctx.Value(verifiedKeyContextKey{}).(*model.APIKey)
	return key, ok && key != nil
}

func (s *Service) requestKey(ctx context.Context, c *connection) (*model.APIKey, error) {
	if key, ok := verifiedKey(ctx); ok {
		return key, nil
	}
	return s.keys.Verify(ctx, c.row.Key)
}

func isJSONContentType(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

func drainResponseBody(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 8192))
	_ = body.Close()
}

// requestGate fences in-flight tunnel HTTP handlers against connection teardown.
type requestGate struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func (g *requestGate) enter(ctx context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || ctx.Err() != nil {
		return false
	}
	g.wg.Add(1)
	return true
}

func (g *requestGate) leave() {
	g.wg.Done()
}

func (g *requestGate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

func (g *requestGate) wait() {
	g.wg.Wait()
}

func (s *Service) runOutbound(c *connection) {
	defer func() {
		s.mu.Lock()
		session := c.session
		s.mu.Unlock()
		if session != nil {
			_ = session.Close()
		}
	}()
	delay := s.config.RetryMin
	for c.ctx.Err() == nil {
		s.mu.Lock()
		session := c.session
		s.mu.Unlock()
		var failure error
		if session == nil {
			var remote Identity
			session, remote, failure = s.dial(c.ctx, c.row)
			if failure == nil {
				if err := s.store.SetRemoteName(c.ctx, c.row.ID, remote.Name); err != nil {
					_ = session.Close()
					s.logFailure(c.ctx, err)
					return
				}
				if err := s.store.SetRemoteState(c.ctx, c.row.ID, true, "", ""); err != nil {
					_ = session.Close()
					s.logFailure(c.ctx, err)
					return
				}
				s.mu.Lock()
				c.session = session
				c.transport = session.Transport()
				applyRemoteHandshakeLocked(c, remote)
				suppressed := s.deferEventWhileRemovingLocked(c, false, "outbound_connected")
				s.mu.Unlock()
				if !suppressed {
					s.publishRemoteUpdated(c.row.ID, "outbound_connected")
				}
			}
		}
		if failure == nil {
			delay = s.config.RetryMin
			failure = s.watch(c, false)
			s.mu.Lock()
			c.session = nil
			c.transport = nil
			c.channelsReady = false
			suppressed := s.deferEventWhileRemovingLocked(c, true, "outbound_disconnected")
			s.notifyAdvertisements()
			s.mu.Unlock()
			if !suppressed {
				s.syncStatuses()
				s.publishRemoteUpdated(c.row.ID, "outbound_disconnected")
			}
		}
		if c.ctx.Err() != nil {
			return
		}
		handshake, refused := errors.AsType[*tunnel.HandshakeError](failure)
		duplicate := refused && handshake.StatusCode == http.StatusConflict
		paused := errors.Is(failure, model.ErrLinkPaused)
		enabled := paused || (!errors.Is(failure, errors.ErrUnauthenticated) && !errors.Is(failure, errors.ErrPermissionDenied) && (!errors.Is(failure, errors.ErrConflict) || duplicate))
		report := errors.Describe(failure)
		if err := s.store.SetRemoteState(c.ctx, c.row.ID, enabled, report.Text(), report.Code); err != nil {
			s.logFailure(c.ctx, err)
			return
		}
		s.publishRemoteUpdated(c.row.ID, "state_changed")
		if !enabled {
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(delay*2, s.config.RetryMax)
	}
}

func (s *Service) logFailure(ctx context.Context, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	xlog.WithError(zerolog.Ctx(ctx).Error(), err).Msg("instance link state update failed")
}

// Offline snapshots outlive watch, so their opening keys still need permission scans.
func (s *Service) watchOfflineShares() {
	ticker := time.NewTicker(s.config.CheckInterval)
	defer ticker.Stop()
	for {
		keyChanges := s.keys.Changes()
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		case <-keyChanges:
		}
		s.mu.Lock()
		var retained []*connection
		for _, c := range s.inbound {
			if !c.connected() && len(c.advertised) > 0 {
				retained = append(retained, c)
			}
		}
		s.mu.Unlock()
		for _, c := range retained {
			ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
			key, err := s.keys.Verify(ctx, c.row.Key)
			cancel()
			if err != nil {
				if !errors.Is(err, errors.ErrUnauthenticated) && s.ctx.Err() == nil {
					s.logFailure(s.ctx, err)
				}
				continue
			}
			if key.Admin || key.MorningAccess {
				continue
			}
			c.opMu.Lock()
			s.mu.Lock()
			if s.inbound[c.row.ID] == c && !c.connected() && len(c.advertised) > 0 {
				c.advertised = nil
				c.channelsReady = false
				s.notifyAdvertisements()
			}
			s.mu.Unlock()
			c.opMu.Unlock()
		}
	}
}

// watch serves bound identity updates, advertisements and a separately restricted Channel read router.
// All in-flight tunnel HTTP handlers are drained before watch returns so teardown cannot race storage updates.
func (s *Service) watch(c *connection, inbound bool) error {
	s.mu.Lock()
	session := c.session
	if c.transport == nil {
		c.transport = session.Transport()
	}
	events := s.events
	s.mu.Unlock()
	defer session.Close()
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	gate := &requestGate{}
	server := &http.Server{
		Handler:           s.newTunnelHandler(ctx, c, inbound, gate),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = session.Serve(server) })
	stopAfter := context.AfterFunc(ctx, func() {
		gate.close()
		_ = server.Close()
		_ = session.Close()
	})
	var observeStop func()
	defer func() {
		cancel()
		gate.close()
		_ = server.Close()
		_ = session.Close()
		gate.wait()
		c.markHandlersDone()
		if observeStop != nil {
			observeStop()
		}
		wg.Wait()
		stopAfter()
	}()
	client := &http.Client{Transport: session.Transport(), Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	if events != nil {
		sub, err := events.Observe()
		if err != nil {
			return err
		}
		observeStop = sub.Stop
		wg.Go(func() { s.forwardEvents(ctx, c, inbound, client, sub) })
	}
	return s.syncLinkLoop(ctx, c, inbound, session, client)
}

func (s *Service) newTunnelHandler(ctx context.Context, c *connection, inbound bool, gate *requestGate) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		closed := s.closed
		handler := s.handler
		s.mu.Unlock()
		if closed || !gate.enter(ctx) {
			http.Error(w, "Link closed", http.StatusServiceUnavailable)
			return
		}
		defer gate.leave()
		if inbound {
			key, err := s.keys.Verify(r.Context(), c.row.Key)
			if err != nil {
				writeLinkAuthError(w, err)
				return
			}
			principal, err := linkPrincipal(key)
			if err != nil {
				http.Error(w, "Cannot read Channel permissions", http.StatusInternalServerError)
				return
			}
			r = r.WithContext(withVerifiedKey(auth.WithPrincipal(r.Context(), principal), key))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/events":
			s.receiveEvent(w, r, c, inbound)
		case (r.Method == http.MethodPut || r.Method == http.MethodPatch) && r.URL.Path == "/channels":
			s.receiveChannels(w, r, c, inbound)
		case (r.Method == http.MethodPut || r.Method == http.MethodPatch) && r.URL.Path == "/offers":
			s.receiveOffers(w, r, c, inbound)
		case r.Method == http.MethodPut && r.URL.Path == "/subscriptions":
			s.receiveSubscriptions(w, r, c)
		case r.Method == http.MethodPut && r.URL.Path == "/peer-state":
			s.receivePeerState(w, r, c)
		case r.Method == http.MethodPut && r.URL.Path == "/identity":
			s.receiveIdentity(w, r, c)
		default:
			s.forwardTunnelRequest(w, r, c, inbound, handler)
		}
	})
}

func writeLinkAuthError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	code := "common.unavailable"
	if errors.Is(err, errors.ErrUnauthenticated) {
		status = http.StatusUnauthorized
		code = errors.Describe(err).Code
	} else if errors.Is(err, errors.ErrPermissionDenied) {
		status = http.StatusForbidden
		code = errors.Describe(err).Code
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code, "Link credential verification failed."})
}

func (s *Service) receiveIdentity(w http.ResponseWriter, r *http.Request, c *connection) {
	var update struct {
		Name string `json:"name"`
	}
	if !isJSONContentType(r) || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 8192), &update, json.RejectUnknownMembers(true)) != nil || !model.ValidReferenceName(update.Name) {
		http.Error(w, "Invalid instance name", http.StatusBadRequest)
		return
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := s.store.SetRemoteName(r.Context(), c.row.ID, update.Name); err != nil {
		s.logFailure(r.Context(), err)
		http.Error(w, "Cannot update instance name", http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	s.notifyAdvertisements()
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) forwardTunnelRequest(w http.ResponseWriter, r *http.Request, c *connection, inbound bool, handler http.Handler) {
	if r.URL.Path != "/files/query" {
		transit, err := s.receiveVisited(r, c.row.ID)
		if err != nil {
			status := http.StatusBadRequest
			report := errors.Describe(err)
			if errors.Is(err, errors.ErrUnavailable) {
				status = http.StatusServiceUnavailable
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.MarshalWrite(w, struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}{report.Code, cmp.Or(report.Detail, report.Message)})
			return
		}
		r = r.WithContext(transit)
		r.Header.Del(visitedHeader)
	}
	if handler == nil {
		http.NotFound(w, r)
		return
	}
	if !inbound {
		principal, err := s.sharePrincipal(r.Context(), c)
		if err != nil {
			http.Error(w, "Cannot read share selection", http.StatusServiceUnavailable)
			return
		}
		r = r.WithContext(auth.WithPrincipal(r.Context(), principal))
	}
	handler.ServeHTTP(w, r)
}

// syncLinkLoop periodically verifies local credentials and pushes changed advertisements, catalog offers, subscriptions, peer state, and names.
func (s *Service) syncLinkLoop(ctx context.Context, c *connection, inbound bool, session *tunnel.Session, client *http.Client) error {
	ticker := time.NewTicker(s.config.CheckInterval)
	defer ticker.Stop()
	lastName := ""
	var lastAdvertisement []byte
	var lastOffers []byte
	var lastSubscriptions []byte
	var lastAcceptsShares *bool
	scan := true
	for {
		s.mu.Lock()
		remoteChanges := s.advertisementChanged
		subChanges := s.subscriptionChanged
		s.mu.Unlock()
		keyChanges := s.keys.Changes()
		var localChanges <-chan struct{}
		if channels := s.channelSource(); channels != nil {
			localChanges = channels.AdvertisementChanges()
		}
		var err error
		if inbound {
			lastAdvertisement, lastOffers, lastAcceptsShares, err = s.syncInboundAdvertisement(ctx, c, client, lastAdvertisement, lastOffers, lastAcceptsShares, scan)
		} else {
			lastAdvertisement, lastOffers, err = s.syncOutboundAdvertisement(ctx, c, client, lastAdvertisement, lastOffers, scan)
		}
		if err != nil {
			return err
		}
		if lastSubscriptions == nil || !scan {
			lastSubscriptions, err = s.syncSubscriptions(ctx, c, client, lastSubscriptions)
			if err != nil {
				s.logFailure(ctx, err)
			}
		}
		lastName, err = s.syncLocalIdentity(ctx, client, lastName)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-session.Done():
			return errors.ErrUnavailable.New("Instance link disconnected.")
		case <-ticker.C:
			scan = true
		case <-keyChanges:
			scan = false
		case <-localChanges:
			scan = false
		case <-remoteChanges:
			scan = false
		case <-subChanges:
			scan = false
		}
	}
}

func (s *Service) syncInboundAdvertisement(ctx context.Context, c *connection, client *http.Client, last, lastOffers []byte, lastAcceptsShares *bool, scan bool) ([]byte, []byte, *bool, error) {
	verify, done := context.WithTimeout(ctx, 10*time.Second)
	key, err := s.keys.Verify(verify, c.row.Key)
	done()
	if err != nil {
		return last, lastOffers, lastAcceptsShares, err
	}
	principal, err := linkPrincipal(key)
	if err != nil {
		return last, lastOffers, lastAcceptsShares, err
	}
	acceptsShares := key.Admin || key.MorningAccess
	if lastAcceptsShares == nil || *lastAcceptsShares != acceptsShares {
		if pushErr := pushPeerState(ctx, client, acceptsShares); pushErr == nil {
			v := acceptsShares
			lastAcceptsShares = &v
		}
	}
	if !acceptsShares {
		c.opMu.Lock()
		s.mu.Lock()
		if c.channelsReady || len(c.advertised) > 0 {
			s.notifyAdvertisements()
			c.advertised = nil
			c.channelsReady = false
		}
		s.mu.Unlock()
		c.opMu.Unlock()
	}
	s.syncStatuses()
	s.mu.Lock()
	includeIcon := c.peerSupportsChannelIcon
	s.mu.Unlock()
	readChannels, finishChannels := context.WithTimeout(ctx, 10*time.Second)
	localRows, err := s.fetchLocalAdvertisements(readChannels, principal)
	var data []byte
	if err == nil {
		data, err = s.advertisementWithLocalForPeer(readChannels, principal, c.row.ID, localRows, includeIcon)
	}
	var offersData []byte
	var offersErr error
	needOffers := err == nil && (lastOffers == nil || !scan || !bytes.Equal(data, last))
	if needOffers {
		offersData, offersErr = s.catalogOffersPayloadWithLocalForPeer(readChannels, principal, c.row.ID, localRows, includeIcon)
	}
	finishChannels()
	if err != nil {
		return last, lastOffers, lastAcceptsShares, err
	}
	if scan || !bytes.Equal(data, last) {
		if err := s.pushSnapshot(ctx, c, client, last, data, scan); err != nil {
			if scan && !errors.Is(err, errors.ErrConflict) {
				return last, lastOffers, lastAcceptsShares, err
			}
			s.logFailure(ctx, err)
		} else {
			last = data
		}
	}
	if needOffers && offersErr == nil && (lastOffers == nil || !bytes.Equal(offersData, lastOffers)) {
		if err := pushOffersSnapshot(ctx, client, lastOffers, offersData, lastOffers == nil); err != nil {
			s.logFailure(ctx, err)
		} else {
			lastOffers = offersData
		}
	}
	return last, lastOffers, lastAcceptsShares, nil
}

func (s *Service) syncOutboundAdvertisement(ctx context.Context, c *connection, client *http.Client, last, lastOffers []byte, scan bool) ([]byte, []byte, error) {
	s.mu.Lock()
	includeIcon := c.peerSupportsChannelIcon
	s.mu.Unlock()
	readShares, finishShares := context.WithTimeout(ctx, 10*time.Second)
	principal, err := s.sharePrincipal(readShares, c)
	if err != nil {
		finishShares()
		return last, lastOffers, err
	}
	localRows, err := s.fetchLocalAdvertisements(readShares, principal)
	var data []byte
	if err == nil {
		data, err = s.advertisementWithLocalForPeer(readShares, principal, c.row.ID, localRows, includeIcon)
	}
	var offersData []byte
	var offersErr error
	needOffers := err == nil && (lastOffers == nil || !scan || !bytes.Equal(data, last))
	if needOffers {
		offersData, offersErr = s.catalogOffersPayloadWithLocalForPeer(readShares, principal, c.row.ID, localRows, includeIcon)
	}
	finishShares()
	if err != nil {
		return last, lastOffers, err
	}
	if scan || !bytes.Equal(data, last) {
		err = s.pushSnapshot(ctx, c, client, last, data, scan)
		if err != nil {
			if scan && !errors.Is(err, errors.ErrPermissionDenied) && !errors.Is(err, errors.ErrConflict) {
				return last, lastOffers, err
			}
			s.logFailure(ctx, err)
		} else {
			last = data
		}
		c.opMu.Lock()
		s.mu.Lock()
		c.shareError = ""
		if err != nil && len(principal.ChannelPermissions) > 0 {
			c.shareError = errors.Describe(err).Text()
		}
		s.mu.Unlock()
		c.opMu.Unlock()
	}
	if needOffers && offersErr == nil && (lastOffers == nil || !bytes.Equal(offersData, lastOffers)) {
		if err := pushOffersSnapshot(ctx, client, lastOffers, offersData, lastOffers == nil); err != nil {
			if !errors.Is(err, errors.ErrPermissionDenied) {
				s.logFailure(ctx, err)
			}
		} else {
			lastOffers = offersData
		}
	}
	return last, lastOffers, nil
}

func (s *Service) syncLocalIdentity(ctx context.Context, client *http.Client, lastName string) (string, error) {
	read, finish := context.WithTimeout(ctx, 10*time.Second)
	local, err := s.identity(read)
	finish()
	if err != nil {
		return lastName, err
	}
	if local.Name == lastName {
		return lastName, nil
	}
	data, err := json.Marshal(struct {
		Name string `json:"name"`
	}{local.Name})
	if err != nil {
		return lastName, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://link/identity", bytes.NewReader(data))
	if err != nil {
		return lastName, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return lastName, errors.ErrUnavailable.New("Instance link disconnected.")
	}
	drainResponseBody(response.Body)
	if response.StatusCode == 401 {
		return lastName, errors.ErrUnauthenticated.New("Remote refused the link (HTTP 401); update its key.")
	}
	if response.StatusCode == 403 {
		return lastName, errors.ErrPermissionDenied.New("Remote refused the link (HTTP 403); update its key.")
	}
	if response.StatusCode != http.StatusNoContent {
		return lastName, errors.ErrUnavailable.New("Remote refused the instance name update.")
	}
	return local.Name, nil
}
