package link

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestReviewM3CatalogLongPathNoLoop(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, key := newTeardownService(t, h, nil)
		nodeO := base.NewMorningID()
		nodeA := base.NewMorningID()
		nodeB := base.NewMorningID()

		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: nodeB, Name: "Node-B", DirectLink: true, Enabled: true, URL: "http://node-b.local"}, true); err != nil {
			t.Fatal(err)
		}
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: nodeA, Name: "Node-A", DirectLink: true, Enabled: true, URL: "http://node-a.local"}, true); err != nil {
			t.Fatal(err)
		}

		chOffline := base.NewChannelID()
		chLive := base.NewChannelID()
		now := time.Now().UTC()

		if err := s.store.UpsertPeerChannelOffers(t.Context(), nodeB, []model.PeerChannelOffer{{
			PeerDeviceID:      nodeB,
			ChannelID:         chOffline,
			OriginMorningID:   nodeO,
			OriginMorningName: "Node-O",
			ChannelType:       "fixture",
			Name:              "offline-ch",
			Permission:        permissionRead,
			Online:            false,
			OwnerOffline:      true,
			Hops:              3,
			Visited:           sqltype.StringList{string(nodeO), string(nodeA), string(nodeB)},
			FirstSeenAt:       now,
			LastSeenAt:        now,
		}}, true, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.store.SetChannelEnablement(t.Context(), chOffline, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		if err := s.store.SetChannelEnablement(t.Context(), chLive, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}

		ownerB := Identity{ID: nodeB, Name: "Node-B", Version: Version}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(ownerB), key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(endpoint.Close)
		sess, err := tunnel.Dial(t.Context(), endpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		peerSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
		done := make(chan struct{})
		go func() { defer close(done); _ = sess.Serve(peerSrv) }()
		t.Cleanup(func() { _ = peerSrv.Close(); _ = sess.Close(); <-done })

		outConn := &connection{
			inbound: false,
			row:     model.Morning{ID: nodeB, Name: "Node-B", DirectLink: true},
			ctx:     t.Context(),
			session: sess,
		}
		s.mu.Lock()
		s.outbound[nodeB] = outConn
		s.mu.Unlock()

		advBody := wireSnapshot(t, advertisement{
			ID:             chLive,
			MorningID:      nodeO,
			MorningName:    "Node-O",
			Name:           "live-ch",
			AccountID:      "acct-live",
			Type:           "fixture",
			Permission:     permissionRead,
			Degree:         2,
			OwnerTimestamp: now,
			Online:         true,
			Visited:        []base.MorningID{nodeO, nodeA, nodeB},
		})
		req := httptest.NewRequest(http.MethodPut, "http://link/channels", bytes.NewReader(advBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.receiveChannels(rec, req, outConn, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("outbound PUT /channels status = %d: %s", rec.Code, rec.Body.String())
		}

		principal := &auth.Principal{Kind: auth.LocalAdmin, Admin: true}
		rawForA, err := s.catalogOffersPayloadWithLocal(t.Context(), principal, nodeA, nil)
		if err != nil {
			t.Fatal(err)
		}
		var outA struct {
			Items []channelOfferWire `json:"items"`
		}
		if err := json.Unmarshal(rawForA, &outA); err != nil {
			t.Fatal(err)
		}
		for _, item := range outA.Items {
			if item.ID == chOffline || item.ID == chLive {
				t.Fatalf("catalog for Node-A looped back channel %s with visited=%v", item.ID, item.Visited)
			}
		}

		nodeD := base.NewMorningID()
		rawForD, err := s.catalogOffersPayloadWithLocal(t.Context(), principal, nodeD, nil)
		if err != nil {
			t.Fatal(err)
		}
		var outD struct {
			Items []channelOfferWire `json:"items"`
		}
		if err := json.Unmarshal(rawForD, &outD); err != nil {
			t.Fatal(err)
		}
		foundOffline, foundLive := false, false
		for _, item := range outD.Items {
			if item.ID == chOffline {
				foundOffline = true
				if len(item.Visited) != 4 || item.Visited[0] != nodeO || item.Visited[1] != nodeA || item.Visited[2] != nodeB || item.Visited[3] != s.localID {
					t.Fatalf("offline offer visited for D = %v, want [O,A,B,C]", item.Visited)
				}
			}
			if item.ID == chLive {
				foundLive = true
				if len(item.Visited) != 4 || item.Visited[0] != nodeO || item.Visited[1] != nodeA || item.Visited[2] != nodeB || item.Visited[3] != s.localID {
					t.Fatalf("live offer visited for D = %v, want [O,A,B,C]", item.Visited)
				}
			}
		}
		if !foundOffline || !foundLive {
			t.Fatalf("expected both offers forwarded to fresh Node-D, foundOffline=%v foundLive=%v", foundOffline, foundLive)
		}
	})
}

func TestReviewM4DuplexConcurrentOffersRetainUnion(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, key := newTeardownService(t, h, nil)
		peerID := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: peerID, Name: "Duplex-Peer", DirectLink: true, Enabled: true, URL: "http://duplex.local"}, true); err != nil {
			t.Fatal(err)
		}

		peerIdent := Identity{ID: peerID, Name: "Duplex-Peer", Version: Version}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(peerIdent), key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(endpoint.Close)
		inSess, err := tunnel.Dial(t.Context(), endpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		inPeer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
		inDone := make(chan struct{})
		go func() { defer close(inDone); _ = inSess.Serve(inPeer) }()
		t.Cleanup(func() { _ = inPeer.Close(); _ = inSess.Close(); <-inDone })
		inClient := &http.Client{Transport: inSess.Transport(), Timeout: 3 * time.Second}
		defer inClient.CloseIdleConnections()

		outConn := &connection{
			inbound: false,
			row:     model.Morning{ID: peerID, Name: "Duplex-Peer", DirectLink: true},
			ctx:     t.Context(),
		}
		s.mu.Lock()
		s.outbound[peerID] = outConn
		s.mu.Unlock()

		chA := base.NewChannelID()
		chB := base.NewChannelID()
		makeBody := func(ch base.ChannelID, name string) []byte {
			raw, err := json.Marshal(struct {
				Items []channelOfferWire `json:"items"`
			}{Items: []channelOfferWire{{
				ID:          ch,
				Permission:  permissionRead,
				Hops:        0,
				MorningID:   peerID,
				MorningName: "Duplex-Peer",
				Type:        "fixture",
				Name:        name,
				Online:      true,
				Visited:     []base.MorningID{peerID},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}

		var wg sync.WaitGroup
		wg.Go(func() {
			if err := pushOffersState(t.Context(), inClient, http.MethodPut, makeBody(chA, "ch-a")); err != nil {
				t.Errorf("inbound PUT /offers failed: %v", err)
			}
		})
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodPut, "http://link/offers", bytes.NewReader(makeBody(chB, "ch-b")))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.receiveOffers(rec, req, outConn, false)
			if rec.Code != http.StatusNoContent {
				t.Errorf("outbound PUT /offers status = %d: %s", rec.Code, rec.Body.String())
			}
		})
		wg.Wait()

		active, err := s.store.PeerChannelOffers(t.Context(), peerID, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(active) != 2 {
			t.Fatalf("duplex concurrent offers lost channel: active=%d want=2 (%+v)", len(active), active)
		}
	})
}

func TestReviewM13AutoEnableOfflineOfferMaterializesChannel(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, key := newTeardownService(t, h, nil)
		hubID := base.NewMorningID()
		originID := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{
			ID:               hubID,
			Name:             "Hub-M13",
			DirectLink:       true,
			Enabled:          true,
			URL:              "http://hub-m13.local",
			NewChannelPolicy: model.NewChannelPolicyEnable,
		}, true); err != nil {
			t.Fatal(err)
		}

		hubIdent := Identity{ID: hubID, Name: "Hub-M13", Version: Version}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(hubIdent), key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(endpoint.Close)
		sess, err := tunnel.Dial(t.Context(), endpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		peerSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
		done := make(chan struct{})
		go func() { defer close(done); _ = sess.Serve(peerSrv) }()
		t.Cleanup(func() { _ = peerSrv.Close(); _ = sess.Close(); <-done })
		client := &http.Client{Transport: sess.Transport(), Timeout: 3 * time.Second}
		defer client.CloseIdleConnections()

		chOff := base.NewChannelID()
		body, err := json.Marshal(struct {
			Items []channelOfferWire `json:"items"`
		}{Items: []channelOfferWire{{
			ID:           chOff,
			Permission:   permissionRead,
			Hops:         1,
			MorningID:    originID,
			MorningName:  "Sleeping-Mac",
			Type:         "fixture",
			Name:         "sleeping-discord",
			DisplayName:  "Sleeping Discord",
			Online:       false,
			OwnerOffline: true,
			Visited:      []base.MorningID{originID, hubID},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := pushOffersState(t.Context(), client, http.MethodPut, body); err != nil {
			t.Fatalf("PUT /offers failed: %v", err)
		}

		ch, err := s.store.Channel(t.Context(), string(chOff))
		if err != nil {
			t.Fatalf("auto-enabled offline offer must materialize channels row, got err=%v", err)
		}
		if ch.MorningID != originID || ch.Name != "sleeping-discord" {
			t.Fatalf("materialized channel = %+v", ch)
		}
		state, err := s.store.ChannelEnablementState(t.Context(), chOff)
		if err != nil || state != model.ChannelEnablementEnabled {
			t.Fatalf("enablement state = %q (%v), want enabled", state, err)
		}
	})
}
