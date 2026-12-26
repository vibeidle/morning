package http

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/service/link"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func linkTriple(t *testing.T, h *database.Handle) (*linkInstance, *linkInstance, *linkInstance) {
	t.Helper()
	a, b := linkPair(t, h)
	c := newLinkInstance(t, databasetest.Open(t, h.Backend()))
	for i, f := range []*linkInstance{a, b, c} {
		if _, err := f.store.RenameMorning(t.Context(), []string{"owner-A", "relay-B", "reader-C"}[i]); err != nil {
			t.Fatal(err)
		}
	}
	return a, b, c
}

func addHop(t *testing.T, from, to *linkInstance, key string) string {
	t.Helper()
	raw, err := json.Marshal(AddRemoteReq{URL: to.server.URL, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Data RemoteResp `json:"data"`
	}
	if err := json.Unmarshal(from.request(t, "POST", "/api/v1/remotes", from.admin, string(raw), 200), &response); err != nil {
		t.Fatal(err)
	}
	awaitInbound(t, from, to)
	policy := model.NewChannelPolicyEnable
	_, _ = from.links.PatchPeerChannels(t.Context(), response.Data.ID, model.RemoteChannelsPatchRequest{NewChannelPolicy: &policy})
	if localFrom, err := from.store.Morning(t.Context()); err == nil {
		_, _ = to.links.PatchPeerChannels(t.Context(), string(localFrom.ID), model.RemoteChannelsPatchRequest{NewChannelPolicy: &policy})
	}
	return response.Data.ID
}

func allReadKey(t *testing.T, f *linkInstance) *model.APIKey {
	t.Helper()
	k, err := f.keys.Create(t.Context(), &model.APIKey{Name: "all read", AllChannels: true, AllChannelsReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func assertHopReadDenied(t *testing.T, f *linkInstance, id base.ChannelID) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", f.server.URL+remotePathForTest(id, "sessions"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.admin)
	response, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 403 && response.StatusCode != 503 {
		t.Fatalf("revoked read = %d: %s", response.StatusCode, body)
	}
}

func TestMultihopChain(t *testing.T) {
	t.Parallel()
	for _, revoke := range []string{"downstream", "upstream"} {
		t.Run(revoke, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a, b, c := linkTriple(t, h)
				x := attachLinkedSource(t, a, "visible")
				y := attachLinkedSource(t, a, "hidden")
				if err := a.store.SaveContact(t.Context(), model.Contact{ChannelID: x.ID, ID: "c1", Name: "Synthetic contact", DisplayName: "Synthetic contact", SortName: "c1"}); err != nil {
					t.Fatal(err)
				}
				if err := a.store.SaveGroup(t.Context(), model.Group{ChannelID: x.ID, ID: "g1", Name: "Synthetic group", DisplayName: "Synthetic group", SortName: "g1"}, nil); err != nil {
					t.Fatal(err)
				}
				ka, kb := fixtureReadKey(t, a, x.ID), allReadKey(t, b)
				addHop(t, b, a, ka.Key)
				awaitRemoteChannel(t, b, x.ID, true)
				addHop(t, c, b, kb.Key)
				awaitRemoteChannel(t, c, x.ID, true)
				rows := listedChannels(t, c, c.admin)
				if len(rows) != 1 || rows[0].ID != string(x.ID) || rows[0].MorningID != string(x.MorningID) || rows[0].MorningName != "owner-A" || !rows[0].Remote {
					t.Fatalf("chain listing: %+v (hidden %s)", rows, y.ID)
				}
				tools := c.request(t, "GET", remotePathForTest(x.ID, "tools"), c.admin, "", 200)
				if strings.Contains(string(tools), "message.send") || !strings.Contains(string(tools), "message.list") {
					t.Fatalf("read tools: %s", tools)
				}
				for _, query := range []struct{ method, path, body string }{
					{"POST", "call", `{"name":"message.list","arguments":{"sessionID":"s1"}}`},
					{"GET", "sessions", ""}, {"GET", "sessions/s1/messages", ""}, {"GET", "contacts", ""}, {"GET", "groups", ""},
				} {
					want := a.request(t, query.method, remotePathForTest(x.ID, query.path), ka.Key, query.body, 200)
					got := c.request(t, query.method, remotePathForTest(x.ID, query.path), c.admin, query.body, 200)
					var w, g any
					if err := json.Unmarshal(want, &w); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(got, &g); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(w, g) {
						t.Fatalf("%s: A=%s C=%s", query.path, want, got)
					}
				}
				resolved, err := c.channels.ResolveChannel(t.Context(), "owner-A/visible", nil)
				if err != nil || resolved.ID != x.ID {
					t.Fatalf("owner reference: %+v %v", resolved, err)
				}
				owner, key := b, kb
				if revoke == "upstream" {
					owner, key = a, ka
				}
				owner.request(t, "PUT", "/api/v1/apikeys/"+string(key.ID), owner.admin, `{"allChannels":false,"allChannelsReadOnly":false,"channelPermissions":[]}`, 200)
				assertHopReadDenied(t, c, x.ID)
				awaitRemoteChannel(t, c, x.ID, false)
				c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 503)
			})
		})
	}
}

func TestMultihopSharedChannelAndDirectLink(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x := attachLinkedSource(t, a, "shared")
		shareKey, err := b.keys.Create(t.Context(), &model.APIKey{Name: "sharing", MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		remote := addHop(t, a, b, shareKey.Key)
		shareChannels(t, a, remote, x.ID)
		awaitRemoteChannel(t, b, x.ID, true)
		addHop(t, c, b, allReadKey(t, b).Key)
		awaitRemoteChannel(t, c, x.ID, true)
		c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 200)
		ordinary, err := c.keys.Create(t.Context(), &model.APIKey{Name: "ordinary link"})
		if err != nil {
			t.Fatal(err)
		}
		addHop(t, a, c, ordinary.Key)
		rows := listedChannels(t, c, c.admin)
		if len(rows) != 1 || rows[0].ID != string(x.ID) || !rows[0].Online {
			t.Fatalf("direct handshake lost learned Channel: %+v", rows)
		}
		c.request(t, "DELETE", "/api/v1/remotes/"+string(x.MorningID), c.admin, "", 200)
		rows = listedChannels(t, c, c.admin)
		if len(rows) != 1 || rows[0].ID != string(x.ID) || !rows[0].Online {
			t.Fatalf("multi-path Channel lost after removing one peer: %+v", rows)
		}
	})
}

func TestMultihopRingSettles(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		instances := []*linkInstance{a, b, c}
		channels := []model.Channel{attachLinkedSource(t, a, "alice"), attachLinkedSource(t, b, "bob"), attachLinkedSource(t, c, "carol")}
		addHop(t, a, b, allReadKey(t, b).Key)
		addHop(t, b, c, allReadKey(t, c).Key)
		addHop(t, c, a, allReadKey(t, a).Key)
		for _, f := range instances {
			for _, ch := range channels {
				awaitRemoteChannel(t, f, ch.ID, true)
			}
		}
		snapshot := func() [][]ChannelResp {
			result := make([][]ChannelResp, len(instances))
			for i, f := range instances {
				rows := listedChannels(t, f, f.admin)
				if len(rows) != 3 {
					t.Fatalf("ring listing: %+v", rows)
				}
				seen := map[string]bool{}
				for _, row := range rows {
					if seen[row.ID] || row.Remote == (row.ID == string(channels[i].ID)) || !row.Online {
						t.Fatalf("duplicate/local/online: %+v", rows)
					}
					seen[row.ID] = true
				}
				result[i] = rows
			}
			return result
		}
		previous := snapshot()
		stable := 0
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(linkScan)
		defer ticker.Stop()
		for stable < 5 {
			select {
			case <-deadline.C:
				t.Fatal("ring listings did not settle across five scans")
			case <-ticker.C:
				current := snapshot()
				if reflect.DeepEqual(previous, current) {
					stable++
				} else {
					stable = 0
				}
				previous = current
			}
		}
	})
}

// TestMultihopWithdrawalAndRecovery freezes the longer route's advertisement so a successful read proves the shorter route still works.
func TestMultihopWithdrawalAndRecovery(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x := attachLinkedSource(t, a, "visible")
		gate := &gatedAdvertisements{Channels: b.channels}
		b.links.SetChannels(gate, b.api.LinkHandler())
		ka := fixtureReadKey(t, a, x.ID)
		ba := addHop(t, b, a, ka.Key)
		awaitRemoteChannel(t, b, x.ID, true)
		kb := allReadKey(t, b)
		addHop(t, c, b, kb.Key)
		awaitRemoteChannel(t, c, x.ID, true)
		c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 200)
		call := `{"name":"message.list","arguments":{"sessionID":"s1"}}`
		c.request(t, "POST", remotePathForTest(x.ID, "call"), c.admin, call, 200)
		ca := func() string {
			gate.mu.Lock()
			defer gate.mu.Unlock()
			ca := addHop(t, c, a, ka.Key)
			c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 200)
			if _, err := a.store.RenameMorning(t.Context(), "direct-ready"); err != nil {
				t.Fatal(err)
			}
			awaitLink(t, func() bool {
				rows := listedChannels(t, c, c.admin)
				return len(rows) == 1 && rows[0].MorningName == "direct-ready"
			})
			b.request(t, "PUT", "/api/v1/apikeys/"+string(kb.ID), b.admin, `{"allChannels":false,"allChannelsReadOnly":false,"channelPermissions":[]}`, 200)
			c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 200)
			c.request(t, "POST", remotePathForTest(x.ID, "call"), c.admin, call, 200)
			b.request(t, "PUT", "/api/v1/apikeys/"+string(kb.ID), b.admin, `{"allChannels":true,"allChannelsReadOnly":true}`, 200)
			return ca
		}()
		c.request(t, "DELETE", "/api/v1/remotes/"+ca, c.admin, "", 200)
		awaitRemoteChannel(t, c, x.ID, true)
		c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 200)
		b.request(t, "POST", "/api/v1/remotes/"+ba+"/disconnect", b.admin, "", 200)
		awaitRemoteChannel(t, c, x.ID, false)
		c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 503)
		addHop(t, c, a, ka.Key)
		awaitRemoteChannel(t, c, x.ID, true)
		c.request(t, "GET", remotePathForTest(x.ID, "sessions"), c.admin, "", 200)
	})
}

// observedAdvertisements leaves snapshots intact; the next scan follows the previous push's response.
type observedAdvertisements struct {
	link.Channels
	scans atomic.Uint64
}

func (a *observedAdvertisements) Advertisements(ctx context.Context) ([]model.RemoteChannel, error) {
	if p := auth.FromContext(ctx); p.IsAdmin() || p.AllChannels {
		a.scans.Add(1)
	}
	return a.Channels.Advertisements(ctx)
}

// TestMultihopLoopWithdrawsOwnerRoute waits for pushes in both directions, not for the offline state it needs to assert.
func TestMultihopLoopWithdrawsOwnerRoute(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x := attachLinkedSource(t, a, "visible")
		bScans := &observedAdvertisements{Channels: b.channels}
		cScans := &observedAdvertisements{Channels: c.channels}
		b.links.SetChannels(bScans, b.api.LinkHandler())
		c.links.SetChannels(cScans, c.api.LinkHandler())
		ba := addHop(t, b, a, allReadKey(t, a).Key)
		awaitRemoteChannel(t, b, x.ID, true)
		addHop(t, c, b, allReadKey(t, b).Key)
		awaitRemoteChannel(t, c, x.ID, true)
		for _, f := range []*linkInstance{b, c} {
			f.request(t, "GET", remotePathForTest(x.ID, "sessions"), f.admin, "", 200)
		}
		addHop(t, b, c, c.admin)
		awaitLink(t, func() bool { return cScans.scans.Load() >= 2 })
		for _, f := range []*linkInstance{b, c} {
			rows := listedChannels(t, f, f.admin)
			if len(rows) != 1 || rows[0].ID != string(x.ID) || rows[0].MorningID != string(x.MorningID) || !rows[0].Remote || !rows[0].Online {
				t.Fatalf("bidirectional loop listing: %+v", rows)
			}
			f.request(t, "GET", remotePathForTest(x.ID, "sessions"), f.admin, "", 200)
		}

		b.request(t, "POST", "/api/v1/remotes/"+ba+"/disconnect", b.admin, "", 200)
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(linkScan)
		defer ticker.Stop()
		for _, observer := range []*observedAdvertisements{bScans, cScans} {
			next := observer.scans.Load() + 2
			for observer.scans.Load() < next {
				select {
				case <-deadline.C:
					t.Fatal("advertisement scans did not finish after removing the owner's route")
				case <-ticker.C:
				}
			}
		}
		snapshot := make([][]ChannelResp, 2)
		for i, f := range []*linkInstance{b, c} {
			rows := listedChannels(t, f, f.admin)
			if len(rows) != 1 || rows[0].ID != string(x.ID) || rows[0].Online {
				t.Errorf("%s after removing B->A: want X retained offline, got %+v", []string{"B", "C"}[i], rows)
			}
			snapshot[i] = rows
		}
		if t.Failed() {
			t.FailNow()
		}
		for range 5 {
			for i, f := range []*linkInstance{b, c} {
				if rows := listedChannels(t, f, f.admin); !reflect.DeepEqual(rows, snapshot[i]) {
					t.Fatalf("%s listing changed after withdrawal: before=%+v after=%+v", []string{"B", "C"}[i], snapshot[i], rows)
				}
				f.request(t, "GET", remotePathForTest(x.ID, "sessions"), f.admin, "", 503)
			}
			select {
			case <-deadline.C:
				t.Fatal("withdrawn listings did not stay stable across five scans")
			case <-ticker.C:
			}
		}
	})
}
