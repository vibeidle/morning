package link

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func admissionService(t *testing.T, h *database.Handle, elapsed *time.Duration) *Service {
	t.Helper()
	store := db.New(h)
	local, err := store.EnsureMorning(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	keys := apikey.New(store)
	s, err := New(store, keys, Config{Elapsed: func() time.Duration { return *elapsed }})
	if err != nil {
		t.Fatal(err)
	}
	s.localID = local.ID
	return s
}

func admitWire(t *testing.T, s *Service, c *connection, method string, raw []byte) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "http://link/channels", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.receiveChannels(w, req, c, false)
	if w.Code != http.StatusOK && w.Code != http.StatusNoContent {
		t.Fatalf("admission=%d: %s", w.Code, w.Body.String())
	}
}

func wireSnapshot(t *testing.T, items ...advertisement) []byte {
	t.Helper()
	raw, err := json.Marshal(struct {
		Items []advertisement `json:"items"`
	}{items})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDistanceRingReceiptExpiry(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		services := []*Service{admissionService(t, h, &elapsed)}
		for range 2 {
			services = append(services, admissionService(t, databasetest.Open(t, h.Backend()), &elapsed))
		}
		var calls atomic.Int64
		peers := make([]*connection, 3)
		for i, s := range services {
			neighbour := services[(i+2)%3].localID
			if err := s.store.SaveRemote(t.Context(), model.Morning{ID: neighbour, Name: "ring-peer"}, false); err != nil {
				t.Fatal(err)
			}
			peers[i] = routingPeer(t, s, neighbour, false, "ring", &calls)
		}
		owner, channel := base.NewMorningID(), base.NewChannelID()
		tool, ok := channelclient.StandardTool("message.send")
		if !ok {
			t.Fatal("missing message.send")
		}
		stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		initial := wireSnapshot(t, advertisement{ID: channel, MorningID: owner, MorningName: "owner-A", Name: "X", Type: "fixture", AccountID: "X", Online: true, Permission: permissionAll, Degree: 1, OwnerTimestamp: stamp, Tools: []channelclient.ToolSpec{tool}})
		principal := &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture", Admin: true}
		for i, s := range services {
			elapsed = time.Duration(i) * time.Second
			admitWire(t, s, peers[i], http.MethodPut, initial)
		}
		for _, second := range []int{20, 40, 59} {
			elapsed = time.Duration(second) * time.Second
			for i, s := range services {
				next := (i + 1) % 3
				raw, err := s.advertisement(t.Context(), principal, services[next].localID)
				if err != nil {
					t.Fatal(err)
				}
				admitWire(t, services[next], peers[next], http.MethodPut, raw)
			}
		}
		for i, s := range services {
			elapsed = time.Duration(60+i) * time.Second
			s.expire()
			if rows := s.RemoteCatalog(); len(rows) != 0 {
				t.Fatalf("relay %d still lists hung owner's declarations: %+v", i, rows)
			}
			admitWire(t, s, peers[i], http.MethodPut, initial)
			if rows := s.RemoteCatalog(); len(rows) != 0 {
				t.Fatalf("relay %d revived expired generation: %+v", i, rows)
			}
			raw, err := s.advertisement(t.Context(), principal, services[(i+1)%3].localID)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Items []advertisement `json:"items"`
			}
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.Items) != 0 {
				t.Fatalf("expired owner still forwarded: %s", raw)
			}
			if _, err := s.store.Channel(t.Context(), string(channel)); err != nil {
				t.Fatalf("offline row removed: %v", err)
			}
		}
		restarted := wireSnapshot(t, advertisement{ID: channel, MorningID: owner, MorningName: "owner-A", Name: "X", Type: "fixture", AccountID: "X", Online: true, Permission: permissionAll, Degree: 1, OwnerTimestamp: stamp.Add(time.Minute), Tools: []channelclient.ToolSpec{tool}})
		for i, s := range services {
			admitWire(t, s, peers[i], http.MethodPut, restarted)
			if rows := s.RemoteCatalog(); len(rows) != 1 || !rows[0].Online {
				t.Fatalf("restart failed: %+v", rows)
			}
		}
	})
}

func TestChannelDeltaReplacesOnlyListedChannels(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		s := admissionService(t, h, &elapsed)
		neighbour := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: neighbour, Name: "peer"}, false); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		c := routingPeer(t, s, neighbour, false, "peer", &calls)
		stamp := time.Now().UTC()
		x := advertisement{ID: base.NewChannelID(), MorningID: neighbour, MorningName: "peer", Name: "X", Type: "fixture", AccountID: "X", Online: true, Permission: permissionRead, OwnerTimestamp: stamp}
		y := x
		y.ID, y.Name, y.AccountID = base.NewChannelID(), "Y", "Y"
		admitWire(t, s, c, http.MethodPut, wireSnapshot(t, x, y))
		delta, err := json.Marshal(struct {
			Items    []advertisement  `json:"items"`
			Channels []base.ChannelID `json:"channels"`
		}{Items: []advertisement{}, Channels: []base.ChannelID{x.ID}})
		if err != nil {
			t.Fatal(err)
		}
		admitWire(t, s, c, http.MethodPatch, delta)
		rows := s.RemoteCatalog()
		if len(rows) != 1 || rows[0].Channel.ID != y.ID {
			t.Fatalf("delta withdrew an unlisted Channel: %+v", rows)
		}
		admitWire(t, s, c, http.MethodPut, wireSnapshot(t))
		if rows := s.RemoteCatalog(); len(rows) != 0 {
			t.Fatalf("full snapshot retained declarations: %+v", rows)
		}
	})
}

func TestGenerationAcrossConnectionsDoesNotRestartPeriod(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		s := admissionService(t, h, &elapsed)
		var calls atomic.Int64
		peers := make([]*connection, 2)
		for i := range peers {
			neighbour := base.NewMorningID()
			if err := s.store.SaveRemote(t.Context(), model.Morning{ID: neighbour, Name: "peer"}, false); err != nil {
				t.Fatal(err)
			}
			peers[i] = routingPeer(t, s, neighbour, false, "valid", &calls)
		}
		owner, channel := base.NewMorningID(), base.NewChannelID()
		write, ok := channelclient.StandardTool("message.send")
		if !ok {
			t.Fatal("missing message.send")
		}
		raw := wireSnapshot(t, advertisement{ID: channel, MorningID: owner, MorningName: "owner", Name: "X", AccountID: "X", Type: "fixture", Permission: permissionAll, Degree: 1, OwnerTimestamp: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Online: true, Tools: []channelclient.ToolSpec{write}})
		admitWire(t, s, peers[0], http.MethodPut, raw)
		routeRequest(t, s, t.Context(), channel, "", "valid")
		elapsed = 59 * time.Second
		admitWire(t, s, peers[1], http.MethodPut, raw)
		if err := peers[0].session.Close(); err != nil {
			t.Fatal(err)
		}
		routeRequest(t, s, t.Context(), channel, "", "valid")
		elapsed = 60 * time.Second
		response, err := s.RemoteRequest(t.Context(), channel, "", httptest.NewRequest(http.MethodGet, "http://link/read", nil))
		if response != nil {
			response.Body.Close()
		}
		if !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("late connection renewed the generation: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expired connection executed a read: %d", calls.Load())
		}
		s.expire()
		rows := s.RemoteCatalog()
		if len(rows) != 1 || rows[0].Online || len(rows[0].Tools) != 1 || rows[0].Tools[0].Name != "message.send" || rows[0].Tools[0].Online {
			t.Fatalf("direct disconnect lost its offline declaration cache: %+v", rows)
		}
		forwarded, err := s.advertisementEntries(t.Context(), &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture", Admin: true}, base.NewMorningID())
		if err != nil || len(forwarded) != 0 {
			t.Fatalf("offline cache re-advertised: %+v %v", forwarded, err)
		}

	})
}
