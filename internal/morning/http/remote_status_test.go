package http

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func statusTriple(t *testing.T, h *database.Handle, scan time.Duration) []*linkInstance {
	t.Helper()
	return []*linkInstance{newLinkInstanceWithScan(t, h, scan), newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), scan), newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), scan)}
}

// One deadline covers every listing and WebSocket frame, starting before the action.
func awaitTriggeredStatus(t *testing.T, deadline time.Time, instances []*linkInstance, streams []*eventStream, id base.ChannelID, online bool) {
	t.Helper()
	seen := make([]bool, len(streams))
	for {
		ready := true
		for i, f := range instances {
			rows := listedChannels(t, f, f.admin)
			found := false
			for _, row := range rows {
				if row.ID == string(id) {
					found = row.Online == online
				}
			}
			ready = ready && found
			for drained := false; !drained; {
				select {
				case frame := <-streams[i].frames:
					if frame.Type == "channel.directory.updated" || (frame.Type == "remote.updated" && strings.HasPrefix(frame.Source, "/remotes/")) {
						continue
					}
					if frame.Type != "channel.status" || frame.Source != "/channels/"+string(id) || string(frame.Data) != fmt.Sprintf(`{"online":%t}`, online) {
						t.Fatalf("unexpected status: %+v", frame)
					}
					seen[i] = true
					drained = true
				case err := <-streams[i].failures:
					t.Fatal(err)
				default:
					drained = true
				}
			}
			ready = ready && seen[i]
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %t did not reach all listings and subscribers within 5 seconds; frames=%v", online, seen)
		}
		if ready {
			return
		}
		<-time.After(10 * time.Millisecond)
	}
}

// TestTriggeredChannelAdvertisements sets the periodic scan interval beyond the propagation deadline to distinguish a push from a scan.
func TestTriggeredChannelAdvertisements(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		instances := statusTriple(t, h, 30*time.Second)
		a, b, c := instances[0], instances[1], instances[2]
		streams := []*eventStream{subscribeLinkEvents(t, b, b.admin), subscribeLinkEvents(t, c, c.admin)}
		var x model.Channel
		var narrowed atomic.Bool
		source := channeltest.Connect(t, a.channels, linkedSource{account: "triggered", narrowed: &narrowed}, func(_ context.Context, row model.Channel) (model.Channel, error) { x = row; return row, nil })
		deadline := time.Now().Add(5 * time.Second)
		ba := addHop(t, b, a, fixtureReadKey(t, a, x.ID).Key)
		addHop(t, c, b, allReadKey(t, b).Key)
		awaitTriggeredStatus(t, deadline, instances[1:], streams, x.ID, true)
		deadline = time.Now().Add(5 * time.Second)
		if err := source.Close(); err != nil {
			t.Fatal(err)
		}
		awaitTriggeredStatus(t, deadline, instances[1:], streams, x.ID, false)
		deadline = time.Now().Add(5 * time.Second)
		channeltest.Connect(t, a.channels, linkedSource{account: "triggered", narrowed: &narrowed}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })
		awaitTriggeredStatus(t, deadline, instances[1:], streams, x.ID, true)
		deadline = time.Now().Add(5 * time.Second)
		a.request(t, "PUT", "/api/v1/channels/"+string(x.ID), a.admin, `{"name":"renamed"}`, 200)
		for {
			rows := listedChannels(t, c, c.admin)
			if time.Now().After(deadline) {
				t.Fatal("rename did not reach C within 5 seconds")
			}
			if len(rows) == 1 && rows[0].Name == "renamed" {
				break
			}
			<-time.After(10 * time.Millisecond)
		}
		deadline = time.Now().Add(5 * time.Second)
		reportLinkEvent(t, a, x.ID, "channel.updated", `{"displayName":"Updated synthetic source"}`)
		for {
			rows := listedChannels(t, c, c.admin)
			if time.Now().After(deadline) {
				t.Fatal("source metadata did not reach C within 5 seconds")
			}
			if len(rows) == 1 && rows[0].DisplayName == "Updated synthetic source" {
				break
			}
			<-time.After(10 * time.Millisecond)
		}
		deadline = time.Now().Add(5 * time.Second)
		a.request(t, "PUT", "/api/v1/morning", a.admin, `{"name":"renamed-owner"}`, 200)
		for {
			rows := listedChannels(t, c, c.admin)
			if time.Now().After(deadline) {
				t.Fatal("owner name did not reach C within 5 seconds")
			}
			if len(rows) == 1 && rows[0].MorningName == "renamed-owner" {
				break
			}
			<-time.After(10 * time.Millisecond)
		}
		narrowed.Store(true)
		deadline = time.Now().Add(5 * time.Second)
		reportLinkEvent(t, a, x.ID, "tools.changed", `{}`)
		for {
			raw := c.request(t, "GET", remotePathForTest(x.ID, "tools"), c.admin, "", 200)
			if time.Now().After(deadline) {
				t.Fatal("tool change did not reach C within 5 seconds")
			}
			if strings.Contains(string(raw), "message.list") && !strings.Contains(string(raw), "message.get") {
				break
			}
			<-time.After(10 * time.Millisecond)
		}
		streams = []*eventStream{subscribeLinkEvents(t, b, b.admin), subscribeLinkEvents(t, c, c.admin)}
		deadline = time.Now().Add(5 * time.Second)
		b.request(t, "POST", "/api/v1/remotes/"+ba+"/disconnect", b.admin, "", 200)
		awaitTriggeredStatus(t, deadline, instances[1:], streams, x.ID, false)
	})
}

func TestTriggeredRingSettles(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const scan = 60 * time.Millisecond
		instances := statusTriple(t, h, scan)
		ids := make([]base.ChannelID, 3)
		sources := make([]interface{ Close() error }, 3)
		for i, f := range instances {
			sources[i] = channeltest.Connect(t, f.channels, linkedSource{account: fmt.Sprintf("ring-%d", i)}, func(_ context.Context, row model.Channel) (model.Channel, error) { ids[i] = row.ID; return row, nil })
		}
		for i, f := range instances {
			next := instances[(i+1)%3]
			addHop(t, f, next, allReadKey(t, next).Key)
		}
		for _, f := range instances {
			for _, id := range ids {
				awaitRemoteChannel(t, f, id, true)
			}
		}
		for range 3 {
			if err := sources[0].Close(); err != nil {
				t.Fatal(err)
			}
			for _, f := range instances {
				awaitRemoteChannel(t, f, ids[0], false)
			}
			sources[0] = channeltest.Connect(t, instances[0].channels, linkedSource{account: "ring-0"}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })
			for _, f := range instances {
				awaitRemoteChannel(t, f, ids[0], true)
			}
		}
		for i := range 12 {
			instances[0].request(t, "PUT", "/api/v1/channels/"+string(ids[0]), instances[0].admin, fmt.Sprintf(`{"name":"burst-%d"}`, i), 200)
		}
		for _, f := range instances {
			awaitLink(t, func() bool {
				for _, row := range listedChannels(t, f, f.admin) {
					if row.ID == string(ids[0]) {
						return row.Name == "burst-11" && row.Online
					}
				}
				return false
			})
		}
		snapshot := func(f *linkInstance) map[string]string {
			t.Helper()
			rows := listedChannels(t, f, f.admin)
			if len(rows) != 3 {
				t.Fatalf("ring listing has %d Channels, want 3: %+v", len(rows), rows)
			}
			result := map[string]string{}
			for _, row := range rows {
				if !row.Online {
					t.Fatalf("final Channel offline: %+v", row)
				}
				raw, err := json.Marshal([]string{row.Name, row.DisplayName, row.MorningID, row.MorningName})
				if err != nil {
					t.Fatal(err)
				}
				result[row.ID] = string(raw)
			}
			for _, id := range ids {
				if _, ok := result[string(id)]; !ok {
					t.Fatalf("missing Channel %s", id)
				}
			}
			return result
		}
		baseline := make([]map[string]string, 3)
		for i, f := range instances {
			baseline[i] = snapshot(f)
		}
		until := time.Now().Add(5 * scan)
		for time.Now().Before(until) {
			for i, f := range instances {
				if got := snapshot(f); !reflect.DeepEqual(got, baseline[i]) {
					t.Fatalf("ring did not settle: got %v, want %v", got, baseline[i])
				}
			}
			<-time.After(5 * time.Millisecond)
		}
	})
}

// A crafted transport peer refuses one advertisement but otherwise relays the real link protocol.
// Both sides still use real link services, so repair is observed through C's public listing.
// Cleanup must remove the managed connection before waiting for the relay handler to exit.
func TestTriggeredAdvertisementReconciliation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		instances := statusTriple(t, h, 250*time.Millisecond)
		a, b, c := instances[0], instances[1], instances[2]
		x := attachLinkedSource(t, a, "reconciled")
		addHop(t, b, a, fixtureReadKey(t, a, x.ID).Key)
		awaitRemoteChannel(t, b, x.ID, true)
		identity, err := b.links.IdentityHeader(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		refused := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		var reject atomic.Bool
		reject.Store(true)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstream, err := tunnel.Dial(t.Context(), b.server.URL+link.Path, r.Header)
			if err != nil {
				t.Errorf("dial relay: %v", err)
				http.Error(w, "Cannot connect", http.StatusServiceUnavailable)
				return
			}
			defer upstream.Close()
			w.Header().Set(link.IdentityHeader, identity)
			downstream, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Errorf("upgrade relay: %v", err)
				return
			}
			defer downstream.Close()
			relay := func(target *tunnel.Session, refuse bool) *http.Server {
				client := &http.Client{Transport: target.Transport(), Timeout: 5 * time.Second}
				return &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					data, err := io.ReadAll(r.Body)
					if err != nil {
						t.Errorf("read relay request: %v", err)
						http.Error(w, "Cannot read", http.StatusServiceUnavailable)
						return
					}
					if refuse && r.URL.Path == "/channels" && bytes.Contains(data, []byte(`"name":"repaired"`)) && reject.CompareAndSwap(true, false) {
						close(refused)
						select {
						case <-release:
						case <-t.Context().Done():
							return
						}
						http.Error(w, "Synthetic advertisement refusal", http.StatusServiceUnavailable)
						return
					}
					req := r.Clone(r.Context())
					req.RequestURI = ""
					req.URL = req.URL.Clone()
					req.URL.Scheme, req.URL.Host = "http", "link"
					req.Body = io.NopCloser(bytes.NewReader(data))
					response, err := client.Do(req)
					if err != nil {
						http.Error(w, "Relay unavailable", http.StatusServiceUnavailable)
						return
					}
					defer response.Body.Close()
					maps.Copy(w.Header(), response.Header)
					w.WriteHeader(response.StatusCode)
					if _, err := io.Copy(w, response.Body); err != nil && r.Context().Err() == nil {
						t.Errorf("relay response: %v", err)
					}
				})}
			}
			toC, toB := relay(downstream, true), relay(upstream, false)
			var wg sync.WaitGroup
			wg.Go(func() { _ = upstream.Serve(toC) })
			wg.Go(func() { _ = downstream.Serve(toB) })
			select {
			case <-upstream.Done():
			case <-downstream.Done():
			case <-t.Context().Done():
			}
			_ = toC.Close()
			_ = toB.Close()
			_ = upstream.Close()
			_ = downstream.Close()
			wg.Wait()
		}))
		t.Cleanup(proxy.Close)
		t.Cleanup(unblock)
		key := allReadKey(t, b)
		row, err := c.links.Add(t.Context(), proxy.URL, key.Key, nil)
		if err != nil {
			t.Fatal(err)
		}
		policy := model.NewChannelPolicyEnable
		_, _ = c.links.PatchPeerChannels(t.Context(), string(row.Instance.ID), model.RemoteChannelsPatchRequest{NewChannelPolicy: &policy})
		t.Cleanup(func() {
			unblock()
			if err := c.links.Remove(context.Background(), string(row.Instance.ID)); err != nil {
				t.Error(err)
			}
		})
		awaitRemoteChannel(t, c, x.ID, true)
		a.request(t, "PUT", "/api/v1/channels/"+string(x.ID), a.admin, `{"name":"repaired"}`, 200)
		select {
		case <-refused:
		case <-time.After(5 * time.Second):
			t.Fatal("peer did not receive the changed snapshot")
		}
		rows := listedChannels(t, c, c.admin)
		if len(rows) != 1 || rows[0].Name != "reconciled" || !rows[0].Online {
			t.Fatalf("refused snapshot changed C: %+v", rows)
		}
		t.Log("Peer refused the changed /channels push with HTTP 503; C still lists reconciled online")
		unblock()
		awaitLink(t, func() bool {
			rows := listedChannels(t, c, c.admin)
			return len(rows) == 1 && rows[0].Name == "repaired" && rows[0].Online
		})
		t.Log("C lists repaired online after the next reconciliation snapshot")
	})
}
