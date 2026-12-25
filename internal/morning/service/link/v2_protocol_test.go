package link

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type recordingEvents struct {
	mu        sync.Mutex
	published []event.Event
}

func (*recordingEvents) Observe() (*event.Subscription, error) {
	return event.NewSubscription(16, nil), nil
}

func (r *recordingEvents) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	r.mu.Lock()
	r.published = append(r.published, ev)
	r.mu.Unlock()
	return event.Accepted, nil
}

func (r *recordingEvents) PublishRemote(ctx context.Context, ev event.Event) (event.PublishResult, error) {
	return r.Publish(ctx, ev)
}

func (r *recordingEvents) events() []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]event.Event, len(r.published))
	copy(out, r.published)
	return out
}

func TestProtocolVersionAndAcceptsShares(t *testing.T) {
	t.Parallel()
	if Version != "morning-link/1" {
		t.Fatalf("Version = %q, want morning-link/1", Version)
	}
	accepts := true
	raw := EncodeIdentity(Identity{
		ID:            base.NewMorningID(),
		Name:          "Hub",
		Version:       Version,
		AcceptsShares: &accepts,
	})
	got, err := DecodeIdentity(raw)
	if err != nil {
		t.Fatalf("DecodeIdentity: %v", err)
	}
	if got.AcceptsShares == nil || !*got.AcceptsShares {
		t.Fatalf("AcceptsShares = %v, want true", got.AcceptsShares)
	}
}

func TestPayloadAndHasOwnerBackupPassthroughAndUpdatedEvent(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		s := admissionService(t, h, &elapsed)
		ev := &recordingEvents{}
		s.SetEvents(ev)

		peerID := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: peerID, Name: "Mac"}, false); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		c := routingPeer(t, s, peerID, false, "mac", &calls)

		chID := base.NewChannelID()
		stamp := time.Now().UTC()
		admitWire(t, s, c, http.MethodPut, wireSnapshot(t, advertisement{
			ID:             chID,
			MorningID:      peerID,
			MorningName:    "Mac",
			Name:           "Discord",
			Type:           "discord",
			AccountID:      "dc_1",
			SelfID:         "uid_1",
			Payload:        jsontext.Value(`{"privileged":true}`),
			HasOwnerBackup: true,
			Online:         true,
			Permission:     permissionAll,
			OwnerTimestamp: stamp,
		}))

		saved, err := s.store.Channel(t.Context(), string(chID))
		if err != nil {
			t.Fatal(err)
		}
		if !saved.HasOwnerBackup || !strings.Contains(string(saved.Payload.Bytes()), `"privileged":true`) {
			t.Fatalf("payload/backup lost: backup=%v payload=%s", saved.HasOwnerBackup, string(saved.Payload.Bytes()))
		}

		admitWire(t, s, c, http.MethodPut, wireSnapshot(t, advertisement{
			ID:             chID,
			MorningID:      peerID,
			MorningName:    "Mac",
			Name:           "Discord",
			Type:           "discord",
			AccountID:      "dc_1",
			SelfID:         "uid_1",
			Payload:        jsontext.Value(`{"privileged":true,"corp":"Acme"}`),
			HasOwnerBackup: false,
			Online:         true,
			Permission:     permissionAll,
			OwnerTimestamp: stamp.Add(time.Second),
		}))

		saved2, err := s.store.Channel(t.Context(), string(chID))
		if err != nil {
			t.Fatal(err)
		}
		if saved2.HasOwnerBackup || !strings.Contains(string(saved2.Payload.Bytes()), `"corp":"Acme"`) {
			t.Fatalf("updated payload/backup = backup:%v payload:%s", saved2.HasOwnerBackup, string(saved2.Payload.Bytes()))
		}
		foundUpdated := false
		for _, item := range ev.events() {
			if item.Type == event.ChannelUpdated && item.ChannelID == string(chID) && strings.Contains(string(item.Data), `"corp":"Acme"`) {
				foundUpdated = true
			}
		}
		if !foundUpdated {
			t.Fatalf("expected channel.updated event on payload change, got %+v", ev.events())
		}
	})
}

func TestPerChannelConflictIsolationAndR2RouteFilter(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		s := admissionService(t, h, &elapsed)
		ownerA := base.NewMorningID()
		ownerB := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: ownerA, Name: "MacOld"}, false); err != nil {
			t.Fatal(err)
		}
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: ownerB, Name: "MacNew"}, false); err != nil {
			t.Fatal(err)
		}
		var callsA, callsB atomic.Int64
		cA := routingPeer(t, s, ownerA, false, "fromA", &callsA)
		cB := routingPeer(t, s, ownerB, false, "fromB", &callsB)

		sharedID := base.NewChannelID()
		goodID := base.NewChannelID()
		stamp := time.Now().UTC()

		admitWire(t, s, cA, http.MethodPut, wireSnapshot(t, advertisement{
			ID: sharedID, MorningID: ownerA, MorningName: "MacOld", Name: "Sales", Type: "discord",
			AccountID: "dc_a", SelfID: "uid_sales", Online: true, Permission: permissionAll, OwnerTimestamp: stamp,
		}))

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "http://link/channels", bytes.NewReader(wireSnapshot(t,
			advertisement{ID: goodID, MorningID: ownerB, MorningName: "MacNew", Name: "Good", Type: "discord", AccountID: "dc_good", SelfID: "uid_good", Online: true, Permission: permissionAll, OwnerTimestamp: stamp.Add(time.Second)},
			advertisement{ID: sharedID, MorningID: ownerB, MorningName: "MacNew", Name: "SalesNew", Type: "discord", AccountID: "dc_b", SelfID: "uid_sales", Online: true, Permission: permissionAll, OwnerTimestamp: stamp.Add(5 * time.Second)},
		)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.receiveChannels(w, req, cB, false)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", w.Code, w.Body.String())
		}
		var body struct {
			Statuses map[base.ChannelID]string `json:"statuses"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Statuses[goodID] != model.LinkChannelStatusAccepted || body.Statuses[sharedID] != model.LinkChannelStatusPending {
			t.Fatalf("statuses = %+v", body.Statuses)
		}

		routeRequest(t, s, t.Context(), goodID, "", "fromB")
		routeRequest(t, s, t.Context(), sharedID, "", "fromA")

		claims, err := s.ListClaims(t.Context(), model.ClaimStatusPending)
		if err != nil || len(claims) != 1 {
			t.Fatalf("claims = %+v, %v", claims, err)
		}
		if _, err := s.ResolveClaim(t.Context(), claims[0].Claim.ID, model.ClaimActionTakeOver, claims[0].Claim.Revision); err != nil {
			t.Fatalf("ResolveClaim: %v", err)
		}
		if src := s.route(routeKey{channel: sharedID}); src == cA {
			t.Fatal("displaced owner A still routable after take_over")
		}
		admitWire(t, s, cB, http.MethodPut, wireSnapshot(t,
			advertisement{ID: sharedID, MorningID: ownerB, MorningName: "MacNew", Name: "SalesNew", Type: "discord", AccountID: "dc_b", SelfID: "uid_sales", Online: true, Permission: permissionAll, OwnerTimestamp: stamp.Add(6 * time.Second)},
		))
		routeRequest(t, s, t.Context(), sharedID, "", "fromB")
	})
}

func TestCatalogOffersLoopRejectionAndHubForwardingPolicy(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		s := admissionService(t, h, &elapsed)
		peerID := base.NewMorningID()
		originID := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: peerID, Name: "HubPeer"}, false); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		c := routingPeer(t, s, peerID, false, "hub", &calls)

		chNormal := base.NewChannelID()
		chLoop := base.NewChannelID()
		rawOffers, err := json.Marshal(struct {
			Items []channelOfferWire `json:"items"`
		}{Items: []channelOfferWire{
			{ID: chNormal, Permission: permissionAll, Hops: 1, MorningID: originID, MorningName: "Mac", Type: "discord", AccountID: "a1", Name: "Normal", Online: false, OwnerOffline: true, Visited: []base.MorningID{originID, peerID}},
			{ID: chLoop, Permission: permissionAll, Hops: 1, MorningID: originID, MorningName: "Mac", Type: "discord", AccountID: "a2", Name: "Looped", Online: true, Visited: []base.MorningID{originID, s.localID, peerID}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "http://link/offers", bytes.NewReader(rawOffers))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.receiveOffers(w, req, c, false)
		if w.Code != http.StatusNoContent {
			t.Fatalf("receiveOffers = %d: %s", w.Code, w.Body.String())
		}

		offers, err := s.store.PeerChannelOffers(t.Context(), peerID, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(offers) != 1 || offers[0].ChannelID != chNormal || !offers[0].OwnerOffline {
			t.Fatalf("offers = %+v, want only chNormal(ownerOffline)", offers)
		}

		downstream := base.NewMorningID()
		adminPrincipal := &auth.Principal{Kind: auth.APIKey, APIKeyID: "k1", Admin: true}
		payloadBefore, err := s.catalogOffersPayload(t.Context(), adminPrincipal, downstream)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(payloadBefore), string(chNormal)) {
			t.Fatalf("unenabled channel leaked in Hub offers: %s", payloadBefore)
		}
		if err := s.store.SetChannelEnablement(t.Context(), chNormal, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		payloadAfter, err := s.catalogOffersPayload(t.Context(), adminPrincipal, downstream)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(payloadAfter), string(chNormal)) || !strings.Contains(string(payloadAfter), `"ownerOffline":true`) {
			t.Fatalf("enabled ownerOffline channel missing from Hub offers: %s", payloadAfter)
		}
	})
}

func TestInboundPauseRejectsWithPeerPausedReason(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		b, key := newTeardownService(t, h, nil)
		peerID := base.NewMorningID()
		if err := b.store.SaveRemote(t.Context(), model.Morning{ID: peerID, Name: "PausedPeer"}, false); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Disconnect(t.Context(), string(peerID), "inbound"); err != nil {
			t.Fatalf("Disconnect inbound: %v", err)
		}
		err := b.Accept(t.Context(), EncodeIdentity(Identity{ID: peerID, Name: "PausedPeer", Version: Version}), key, func() (*tunnel.Session, error) {
			t.Fatal("upgrade should not run while inbound is paused")
			return nil, nil
		})
		if !errors.Is(err, model.ErrLinkPaused) {
			t.Fatalf("Accept while paused = %v, want ErrLinkPaused", err)
		}
		if _, err := b.Connect(t.Context(), string(peerID), "inbound"); err != nil {
			t.Fatalf("Connect inbound: %v", err)
		}
		upgraded := false
		_ = b.Accept(t.Context(), EncodeIdentity(Identity{ID: peerID, Name: "PausedPeer", Version: Version}), key, func() (*tunnel.Session, error) {
			upgraded = true
			return nil, errors.ErrUnavailable
		})
		if !upgraded {
			t.Fatal("Accept did not reach upgrade after Connect(inbound)")
		}
	})
}
