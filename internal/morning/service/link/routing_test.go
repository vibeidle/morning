package link

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// routingPeer uses a real transport so the assertion observes the dispatched operation.
func routingPeer(t *testing.T, s *Service, neighbour base.MorningID, inbound bool, label string, calls *atomic.Int64) *connection {
	t.Helper()
	accepted := make(chan *tunnel.Session, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := tunnel.Upgrade(w, r)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		accepted <- session
	}))
	t.Cleanup(server.Close)
	session, err := tunnel.Dial(t.Context(), server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	peer := <-accepted
	handler := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/peer-state" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		calls.Add(1)
		var visited []base.MorningID
		if err := json.Unmarshal([]byte(r.Header.Get(visitedHeader)), &visited); err != nil || !slices.Contains(visited, s.localID) {
			t.Errorf("missing request ancestry: %v %v", visited, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, label)
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = peer.Serve(handler) }()
	t.Cleanup(func() { _ = handler.Close(); _ = peer.Close(); _ = session.Close(); <-done })
	c := &connection{row: model.Morning{ID: neighbour}, inbound: inbound, ctx: t.Context(), session: session, channelsReady: true, transport: session.Transport()}
	if inbound {
		s.inbound[neighbour] = c
	} else {
		s.outbound[neighbour] = c
	}
	return c
}

func routingService(t *testing.T, elapsed *time.Duration) *Service {
	t.Helper()
	return &Service{localID: base.NewMorningID(), advertisementChanged: make(chan struct{}), outbound: make(map[base.MorningID]*connection), inbound: make(map[base.MorningID]*connection), generations: make(map[base.MorningID]*ownerGenerations), config: Config{Elapsed: func() time.Duration { return *elapsed }}}
}

func routeRequest(t *testing.T, s *Service, ctx context.Context, id base.ChannelID, tool, want string) {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://link/read", nil)
	response, err := s.RemoteRequest(ctx, id, tool, req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || string(data) != want {
		t.Fatalf("route returned %q, want %q (%v)", data, want, err)
	}
}

func TestDistanceRoutesAndGrantIntersection(t *testing.T) {
	t.Parallel()
	var elapsed time.Duration
	s := routingService(t, &elapsed)
	owner, channel := base.NewMorningID(), base.NewChannelID()
	stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	var calls atomic.Int64
	short := routingPeer(t, s, base.NewMorningID(), false, "F", &calls)
	long := routingPeer(t, s, base.NewMorningID(), false, "D", &calls)
	entry := model.RemoteChannel{Channel: model.Channel{ID: channel, MorningID: owner}, MorningName: "owner-A", Permission: permissionAll, Degree: 4, OwnerTimestamp: stamp, Online: true, Tools: []model.ChannelTool{{Name: "read", ReadOnly: true}, {Name: "write"}}}
	s.admitGeneration(owner, stamp)
	long.advertised = []model.RemoteChannel{entry}
	entry.Degree = 2
	short.advertised = []model.RemoteChannel{entry}
	routeRequest(t, s, t.Context(), channel, "read", "F")
	routeRequest(t, s, t.Context(), channel, "write", "F")
	short.advertised[0].Permission = permissionRead
	short.advertised[0].Tools = entry.Tools[:1]
	routeRequest(t, s, t.Context(), channel, "read", "F")
	routeRequest(t, s, t.Context(), channel, "write", "D")
	principal := &auth.Principal{Kind: auth.APIKey, APIKeyID: "test", AllChannels: true, AllChannelsReadOnly: true}
	rows, err := s.advertisementEntries(t.Context(), principal, base.NewMorningID())
	if err != nil || len(rows) != 1 || rows[0].Permission != permissionRead || len(rows[0].Tools) != 1 || !rows[0].Tools[0].ReadOnly {
		t.Fatalf("read-only downstream offered write: %+v %v", rows, err)
	}
	principal.AllChannelsReadOnly = false
	rows, err = s.advertisementEntries(t.Context(), principal, short.row.ID)
	if err != nil || len(rows) != 1 || rows[0].Degree != 4 || rows[0].Permission != permissionAll {
		t.Fatalf("split horizon suppressed independent write route: %+v %v", rows, err)
	}
	short.advertised = nil
	routeRequest(t, s, t.Context(), channel, "read", "D")
	fresh := entry
	fresh.Degree, fresh.Permission, fresh.Tools, fresh.OwnerTimestamp = 8, permissionRead, entry.Tools[:1], stamp.Add(time.Second)
	s.admitGeneration(owner, fresh.OwnerTimestamp)
	short.advertised = []model.RemoteChannel{fresh}
	routeRequest(t, s, t.Context(), channel, "read", "F")
	routeRequest(t, s, t.Context(), channel, "write", "D")
}

func TestVisitedRefusesBeforeDispatch(t *testing.T) {
	t.Parallel()
	var elapsed time.Duration
	s := routingService(t, &elapsed)
	var calls atomic.Int64
	next := base.NewMorningID()
	c := routingPeer(t, s, next, false, "executed", &calls)
	owner, channel := base.NewMorningID(), base.NewChannelID()
	stamp := time.Now().UTC()
	s.admitGeneration(owner, stamp)
	c.advertised = []model.RemoteChannel{{Channel: model.Channel{ID: channel, MorningID: owner}, Permission: permissionAll, OwnerTimestamp: stamp, Online: true, Tools: []model.ChannelTool{{Name: "write"}}}}
	routeRequest(t, s, t.Context(), channel, "write", "executed")
	ctx := linkcontext.WithVisited(t.Context(), []base.MorningID{next, s.localID})
	for _, tool := range []string{"", "write"} {
		response, err := s.RemoteRequest(ctx, channel, tool, httptest.NewRequest(http.MethodPost, "http://link/call", strings.NewReader(`{}`)))
		if response != nil {
			response.Body.Close()
		}
		if err != nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("visited next hop refusal = %v, %v; want HTTP 503", response, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("loop executed %d extra operations", calls.Load()-1)
	}
	req := httptest.NewRequest(http.MethodGet, "http://link/read", nil)
	raw, err := json.Marshal([]base.MorningID{s.localID, next})
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(visitedHeader, string(raw))
	if _, err := s.receiveVisited(req, next); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("revisited receiver accepted: %v", err)
	}
	req.Header.Set(visitedHeader, string(raw))
	response, err := s.RemoteRequest(t.Context(), channel, "", req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if calls.Load() != 2 {
		t.Fatal("untrusted header changed routing")
	}
}

func TestSameNeighbourConnectionsAndOfflineSource(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "key-first", true: "share-first"}[reverse], func(t *testing.T) {
			var elapsed time.Duration
			s := routingService(t, &elapsed)
			var calls atomic.Int64
			neighbour, owner, channel := base.NewMorningID(), base.NewMorningID(), base.NewChannelID()
			key := routingPeer(t, s, neighbour, false, "key", &calls)
			share := routingPeer(t, s, neighbour, true, "share", &calls)
			stamp := time.Now().UTC()
			s.admitGeneration(owner, stamp)
			read := model.RemoteChannel{Channel: model.Channel{ID: channel, MorningID: owner}, OwnerTimestamp: stamp, Degree: 1, Permission: permissionRead, Online: true, Tools: []model.ChannelTool{{Name: "read", ReadOnly: true}}}
			write := read
			write.Permission, write.Tools = permissionAll, []model.ChannelTool{{Name: "read", ReadOnly: true}, {Name: "write"}}
			if reverse {
				share.advertised = []model.RemoteChannel{write}
				key.advertised = []model.RemoteChannel{read}
			} else {
				key.advertised = []model.RemoteChannel{read}
				share.advertised = []model.RemoteChannel{write}
			}
			routeRequest(t, s, t.Context(), channel, "read", "key")
			routeRequest(t, s, t.Context(), channel, "write", "share")
			key.advertised = nil
			routeRequest(t, s, t.Context(), channel, "read", "share")
			share.advertised[0].Online = false
			routeRequest(t, s, t.Context(), channel, "", "share")
			rows := s.RemoteCatalog()
			if len(rows) != 1 || rows[0].Online || slices.ContainsFunc(rows[0].Tools, func(tool model.ChannelTool) bool { return tool.Online }) {
				t.Fatalf("offline source has callable tools: %+v", rows)
			}
			response, err := s.RemoteRequest(t.Context(), channel, "write", httptest.NewRequest(http.MethodPost, "http://link/call", nil))
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 503 {
				t.Fatalf("offline source call=%d", response.StatusCode)
			}
		})
	}
}
