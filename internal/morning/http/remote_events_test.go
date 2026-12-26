package http

import (
	"context"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type eventStream struct {
	frames   chan events.CloudEvent
	failures chan error
}

func subscribeLinkEvents(t *testing.T, f *linkInstance, key string) *eventStream {
	t.Helper()
	conn, response, err := websocket.Dial(t.Context(), f.server.URL+"/api/v1/events", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 101 {
		t.Fatalf("subscribe = %d", response.StatusCode)
	}
	stream := &eventStream{make(chan events.CloudEvent, 128), make(chan error, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, raw, err := conn.Read(t.Context())
			if err != nil {
				stream.failures <- err
				return
			}
			var frame events.CloudEvent
			if err := json.Unmarshal(raw, &frame); err != nil {
				stream.failures <- err
				return
			}
			select {
			case stream.frames <- frame:
			case <-t.Context().Done():
				return
			}
		}
	}()
	t.Cleanup(func() { _ = conn.CloseNow(); <-done })
	return stream
}

func (s *eventStream) expect(t *testing.T, channel base.ChannelID, name, data string, allowOneBefore ...string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-s.frames:
			if (frame.Type == "channel.status" || frame.Type == "channel.directory.updated" || frame.Type == "remote.updated") && name != frame.Type {
				continue
			}
			if frame.Type == name && frame.Source == "/channels/"+string(channel) {
				got := string(frame.Data)
				if got == data {
					return
				}
				if slices.Contains(allowOneBefore, got) {
					allowOneBefore = nil
					continue
				}
			}
			t.Fatalf("event = %+v, want %s %s %s", frame, channel, name, data)
		case err := <-s.failures:
			t.Fatal(err)
		case <-timer.C:
			t.Fatalf("missing %s %s", channel, name)
		}
	}
}

// A live stream stays open during the observation window, so duplicates arriving on another hop are visible.
func quietLinkEvents(t *testing.T, streams ...*eventStream) {
	t.Helper()
	timer := time.NewTimer(6 * linkScan)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, s := range streams {
			select {
			case frame := <-s.frames:
				if frame.Type != "channel.status" && frame.Type != "channel.directory.updated" && frame.Type != "remote.updated" {
					t.Fatalf("unexpected event: %+v", frame)
				}
			case err := <-s.failures:
				t.Fatal(err)
			default:
			}
		}
		select {
		case <-timer.C:
			return
		case <-ticker.C:
		}
	}
}

func reportLinkEvent(t *testing.T, f *linkInstance, id base.ChannelID, name, data string) {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(f.home, "run", "channel.sock"))
	}}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), "POST", "http://channel/api/channel/events", strings.NewReader(`{"events":[{"type":"`+name+`","data":`+data+`}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Channel-ID", string(id))
	req.Header.Set("X-Finger", "fixture")
	response, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 {
		t.Fatalf("report event = %d: %s", response.StatusCode, raw)
	}
}

func awaitPeerSubscribed(t *testing.T, sender, receiver *linkInstance, id base.ChannelID) {
	t.Helper()
	peer, err := receiver.store.Morning(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if sender.links.PeerSubscribed(peer.ID, id) {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("peer %s did not acknowledge subscription for Channel %s; sender links=%+v", peer.ID, id, sender.list(t))
		case <-ticker.C:
		}
	}
}

func TestRemoteEventsChainAndRevocation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x, y := attachLinkedSource(t, a, "visible"), attachLinkedSource(t, a, "hidden")
		ka, kb := fixtureReadKey(t, a, x.ID), allReadKey(t, b)
		addHop(t, b, a, ka.Key)
		awaitRemoteChannel(t, b, x.ID, true)
		awaitPeerSubscribed(t, a, b, x.ID)
		addHop(t, c, b, kb.Key)
		awaitRemoteChannel(t, c, x.ID, true)
		awaitPeerSubscribed(t, b, c, x.ID)
		sa, sb, sc := subscribeLinkEvents(t, a, a.admin), subscribeLinkEvents(t, b, b.admin), subscribeLinkEvents(t, c, c.admin)
		z := attachLinkedSource(t, c, "control")
		controlKey := fixtureReadKey(t, c, z.ID)
		restricted := subscribeLinkEvents(t, c, controlKey.Key)
		const control = `{"sessionID":"s1","id":"control","type":"text"}`
		reportLinkEvent(t, c, z.ID, "message.created", control)
		restricted.expect(t, z.ID, "message.created", control)
		sc.expect(t, z.ID, "message.created", control)
		const data = `{"sessionID":"s1","id":"x1","type":"text","content":"synthetic"}`
		reportLinkEvent(t, a, x.ID, "message.created", data)
		sa.expect(t, x.ID, "message.created", data)
		sb.expect(t, x.ID, "message.created", data)
		sc.expect(t, x.ID, "message.created", data)
		const hidden = `{"sessionID":"s1","id":"hidden","type":"text"}`
		reportLinkEvent(t, a, y.ID, "message.created", hidden)
		sa.expect(t, y.ID, "message.created", hidden)
		quietLinkEvents(t, sb, sc, restricted)
		b.request(t, "PUT", "/api/v1/apikeys/"+string(kb.ID), b.admin, `{"allChannels":false,"allChannelsReadOnly":false,"channelPermissions":[]}`, 200)
		const revoked = `{"sessionID":"s1","id":"revoked","type":"text"}`
		reportLinkEvent(t, a, x.ID, "message.created", revoked)
		sa.expect(t, x.ID, "message.created", revoked)
		sb.expect(t, x.ID, "message.created", revoked)
		quietLinkEvents(t, sc, restricted)
	})
}

// TestRemoteEventsRouteSwitch uses a relay-local marker to drain its serial event queue,
// then holds the relay's visibility check across withdrawal to exercise an in-flight copy.
func TestRemoteEventsRouteSwitch(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x := attachLinkedSource(t, a, "visible")
		marker := attachLinkedSource(t, b, "relay-marker")
		gate := &gatedAdvertisements{Channels: b.channels}
		b.links.SetChannels(gate, b.api.LinkHandler())
		ka := fixtureReadKey(t, a, x.ID)
		addHop(t, b, a, ka.Key)
		awaitRemoteChannel(t, b, x.ID, true)
		awaitPeerSubscribed(t, a, b, x.ID)
		kb := allReadKey(t, b)
		cb := addHop(t, c, b, kb.Key)
		awaitRemoteChannel(t, c, x.ID, true)
		awaitPeerSubscribed(t, b, c, x.ID)
		awaitRemoteChannel(t, c, marker.ID, true)
		awaitPeerSubscribed(t, b, c, marker.ID)
		stream := subscribeLinkEvents(t, c, c.admin)
		relay := subscribeLinkEvents(t, b, b.admin)
		const name = "message.created"
		report := func(source *linkInstance, id base.ChannelID, data string) {
			t.Helper()
			reportLinkEvent(t, source, id, name, data)
			relay.expect(t, id, name, data)
		}
		report(a, x.ID, `{"sessionID":"s1","id":"chain","type":"text"}`)
		stream.expect(t, x.ID, name, `{"sessionID":"s1","id":"chain","type":"text"}`)
		ca := addHop(t, c, a, ka.Key)
		awaitLink(t, func() bool {
			return slices.ContainsFunc(c.links.RemoteCatalog(), func(row model.RemoteChannel) bool {
				return row.Channel.ID == x.ID && row.Degree == 1
			})
		})
		awaitPeerSubscribed(t, a, c, x.ID)
		report(a, x.ID, `{"sessionID":"s1","id":"stable","type":"text"}`)
		stream.expect(t, x.ID, name, `{"sessionID":"s1","id":"stable","type":"text"}`)
		report(b, marker.ID, `{"sessionID":"s1","id":"stable-drained","type":"text"}`)
		stream.expect(t, marker.ID, name, `{"sessionID":"s1","id":"stable-drained","type":"text"}`)

		const inFlight = `{"sessionID":"s1","id":"two-routes","type":"text"}`
		func() {
			gate.mu.Lock()
			defer gate.mu.Unlock()
			report(a, x.ID, inFlight)
			stream.expect(t, x.ID, name, inFlight)
			c.request(t, "DELETE", "/api/v1/remotes/"+ca, c.admin, "", 200)
		}()
		const switched = `{"sessionID":"s1","id":"switched","type":"text"}`
		report(a, x.ID, switched)
		stream.expect(t, x.ID, name, switched, inFlight)

		c.request(t, "POST", "/api/v1/remotes/"+cb+"/disconnect", c.admin, "", 200)
		awaitRemoteChannel(t, c, x.ID, false)
		awaitLink(t, func() bool {
			return !slices.ContainsFunc(b.list(t), func(row RemoteResp) bool { return row.InboundConnected })
		})
		report(a, x.ID, `{"sessionID":"s1","id":"disconnected","type":"text"}`)
		c.request(t, "POST", "/api/v1/remotes/"+cb+"/connect", c.admin, "", 200)
		awaitRemoteChannel(t, c, x.ID, true)
		awaitPeerSubscribed(t, b, c, x.ID)
		awaitRemoteChannel(t, c, marker.ID, true)
		awaitPeerSubscribed(t, b, c, marker.ID)
		report(a, x.ID, `{"sessionID":"s1","id":"reconnected","type":"text"}`)
		stream.expect(t, x.ID, name, `{"sessionID":"s1","id":"reconnected","type":"text"}`)
		report(b, marker.ID, `{"sessionID":"s1","id":"reconnected-drained","type":"text"}`)
		stream.expect(t, marker.ID, name, `{"sessionID":"s1","id":"reconnected-drained","type":"text"}`)
	})
}

func quietStatusEvents(t *testing.T, stream *eventStream) {
	t.Helper()
	timer := time.NewTimer(6 * linkScan)
	defer timer.Stop()
	for {
		select {
		case frame := <-stream.frames:
			if frame.Type == "channel.directory.updated" || frame.Type == "remote.updated" {
				continue
			}
			t.Fatalf("duplicate or unexpected event: %+v", frame)
		case err := <-stream.failures:
			t.Fatal(err)
		case <-timer.C:
			return
		}
	}
}

func TestRemoteEventsStatus(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		var x model.Channel
		source := channeltest.Connect(t, a.channels, linkedSource{account: "status"}, func(_ context.Context, row model.Channel) (model.Channel, error) { x = row; return row, nil })
		addHop(t, b, a, fixtureReadKey(t, a, x.ID).Key)
		awaitRemoteChannel(t, b, x.ID, true)
		stream := subscribeLinkEvents(t, c, c.admin)
		cb := addHop(t, c, b, allReadKey(t, b).Key)
		stream.expect(t, x.ID, "channel.status", `{"online":true}`)
		quietStatusEvents(t, stream)
		if err := source.Close(); err != nil {
			t.Fatal(err)
		}
		stream.expect(t, x.ID, "channel.status", `{"online":false}`)
		quietStatusEvents(t, stream)
		reconnected := attachLinkedSource(t, a, "status")
		if reconnected.ID != x.ID {
			t.Fatalf("reconnected ID = %s", reconnected.ID)
		}
		stream.expect(t, x.ID, "channel.status", `{"online":true}`)
		quietStatusEvents(t, stream)
		c.request(t, "POST", "/api/v1/remotes/"+cb+"/disconnect", c.admin, "", 200)
		stream.expect(t, x.ID, "channel.status", `{"online":false}`)
		quietStatusEvents(t, stream)
	})
}

func TestRemoteEventsSharesAndReservedNames(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x := attachLinkedSource(t, a, "shared")
		key, err := b.keys.Create(t.Context(), &model.APIKey{Name: "share", MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		ab := addHop(t, a, b, key.Key)
		shareChannels(t, a, ab, x.ID)
		awaitRemoteChannel(t, b, x.ID, true)
		awaitPeerSubscribed(t, a, b, x.ID)
		addHop(t, c, b, allReadKey(t, b).Key)
		awaitRemoteChannel(t, c, x.ID, true)
		awaitPeerSubscribed(t, b, c, x.ID)
		sb, sc := subscribeLinkEvents(t, b, b.admin), subscribeLinkEvents(t, c, c.admin)
		const shared = `{"sessionID":"s1","id":"shared","type":"text"}`
		reportLinkEvent(t, a, x.ID, "message.created", shared)
		sb.expect(t, x.ID, "message.created", shared)
		sc.expect(t, x.ID, "message.created", shared)
		quietLinkEvents(t, sb, sc)
		a.request(t, "DELETE", "/api/v1/remotes/"+ab, a.admin, "", 200)
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool { return !remoteRow(b.list(t), string(local.ID)).InboundConnected })
		awaitRemoteChannel(t, c, x.ID, false)
		session, err := tunnel.Dial(t.Context(), b.server.URL+link.Path, http.Header{"Authorization": {"Bearer " + key.Key}, link.IdentityHeader: {link.EncodeIdentity(link.Identity{ID: local.ID, Name: local.Name, Version: link.Version})}})
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}
		done := make(chan struct{})
		go func() { defer close(done); _ = session.Serve(server) }()
		t.Cleanup(func() { _ = server.Close(); _ = session.Close(); <-done })
		client := &http.Client{Transport: session.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		send := func(method, path, body string, want int) {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, "http://link"+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			ancestry, err := json.Marshal([]base.MorningID{local.ID})
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Morning-Visited", string(ancestry))
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != want {
				t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, want, raw)
			}
		}
		spec, ok := channelclient.StandardTool("message.list")
		if !ok {
			t.Fatal("missing read tool")
		}
		raw, err := json.Marshal(map[string]any{"items": []any{map[string]any{"id": x.ID, "morningID": local.ID, "morningName": local.Name, "degree": 0, "permission": 1, "ownerTimestamp": time.Now().UTC(), "type": x.ChannelType, "accountID": x.AccountID, "name": x.Name, "displayName": x.DisplayName, "avatarURL": "", "online": true, "tools": []channelclient.ToolSpec{spec}}}})
		if err != nil {
			t.Fatal(err)
		}
		send("PUT", "/channels", string(raw), 200)
		awaitRemoteChannel(t, b, x.ID, true)
		awaitRemoteChannel(t, c, x.ID, true)
		awaitPeerSubscribed(t, b, c, x.ID)
		send("POST", "/events", `{"channelID":"`+string(x.ID)+`","type":"custom.notice","data":{"id":"crafted-control"}}`, 204)
		sb.expect(t, x.ID, "custom.notice", `{"id":"crafted-control"}`)
		sc.expect(t, x.ID, "custom.notice", `{"id":"crafted-control"}`)
		quietLinkEvents(t, sb, sc)
		for _, name := range []string{"run.finished", "outbox.drafted", "outbox.finished", "outbox.custom", "channel.status", "sync.delta"} {
			send("POST", "/events", `{"channelID":"`+string(x.ID)+`","type":"`+name+`","data":{"online":false}}`, 400)
		}
		quietStatusEvents(t, sb)
		quietStatusEvents(t, sc)
	})
}
