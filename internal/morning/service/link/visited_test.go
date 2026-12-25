package link

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type visitedEvents struct {
	published     chan event.Event
	deviceUpdated chan event.Event
}

func (e *visitedEvents) Observe() (*event.Subscription, error) {
	return event.NewSubscription(16, nil), nil
}
func (e *visitedEvents) Publish(_ context.Context, v event.Event) (event.PublishResult, error) {
	if v.Type == event.RemoteUpdated && v.ChannelID == "" {
		select {
		case e.deviceUpdated <- v:
		default:
		}
		return event.Accepted, nil
	}
	if v.Type != "channel.status" {
		e.published <- v
	}
	return event.Accepted, nil
}
func (e *visitedEvents) PublishRemote(ctx context.Context, v event.Event) (event.PublishResult, error) {
	return e.Publish(ctx, v)
}

func TestLinkIngressVisitedBeforeAnyHandler(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		events := &visitedEvents{
			published:     make(chan event.Event, 4),
			deviceUpdated: make(chan event.Event, 8),
		}
		s, key := newTeardownService(t, h, events)
		var dispatched atomic.Int64
		s.SetChannels(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dispatched.Add(1)
			ids := linkcontext.Visited(r.Context())
			if len(ids) != 2 || ids[1] != s.localID || r.Header.Get(visitedHeader) != "" {
				t.Errorf("handler ancestry: %v header=%q", ids, r.Header.Get(visitedHeader))
			}
			w.WriteHeader(200)
		}))
		owner := Identity{ID: base.NewMorningID(), Name: "probe-peer", Version: Version}
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := s.Accept(r.Context(), EncodeIdentity(owner), key, func() (*tunnel.Session, error) { return tunnel.Upgrade(w, r) }); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(endpoint.Close)
		session, err := tunnel.Dial(t.Context(), endpoint.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		peer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}
		done := make(chan struct{})
		go func() { defer close(done); _ = session.Serve(peer) }()
		t.Cleanup(func() { _ = peer.Close(); _ = session.Close(); <-done })
		client := &http.Client{Transport: session.Transport(), Timeout: time.Second}
		defer client.CloseIdleConnections()
		channel := base.NewChannelID()
		if err := pushAdvertisement(t.Context(), client, wireSnapshot(t, advertisement{ID: channel, MorningID: owner.ID, MorningName: owner.Name, Name: "X", AccountID: "X", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true})); err != nil {
			t.Fatal(err)
		}
		send := func(method, path, body string, visited []base.MorningID, want int) {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, "http://link"+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(visited)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(visitedHeader, string(raw))
			req.Header.Set("Content-Type", "application/json")
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != want {
				t.Fatalf("%s %s = %d want %d: %s", method, path, response.StatusCode, want, raw)
			}
		}
		for _, operation := range []struct{ method, path, body string }{
			{"GET", "/api/v1/channels/" + string(channel) + "/contacts", ""},
			{"POST", "/api/v1/channels/" + string(channel) + "/call", `{"name":"message.send","arguments":{}}`},
			{"POST", "/api/v1/channels/" + string(channel) + "/call", `{"name":"message.send","arguments":{},"stream":true}`},
			{"GET", "/files/" + string(base.NewFileID()), ""},
			{"HEAD", "/channel-files/" + string(channel) + "/" + string(base.NewFileID()), ""},
			{"POST", "/channel-files/" + string(channel) + "?known=true", `{}`},
		} {
			send(operation.method, operation.path, operation.body, []base.MorningID{owner.ID}, 200)
			before := dispatched.Load()
			send(operation.method, operation.path, operation.body, []base.MorningID{s.localID, owner.ID}, 503)
			if dispatched.Load() != before {
				t.Fatal("visited request executed before refusal")
			}
		}
		select {
		case value := <-events.deviceUpdated:
			if value.Type != event.RemoteUpdated || value.ChannelID != "" {
				t.Fatalf("unexpected device notification: %+v", value)
			}
		case <-time.After(time.Second):
			t.Fatal("expected device-level remote.updated notification")
		}
		body := `{"channelID":"` + string(channel) + `","type":"message.created","data":{"id":"synthetic"}}`
		send("POST", "/events", body, []base.MorningID{owner.ID}, 204)
		select {
		case value := <-events.published:
			t.Fatalf("unenabled channel published event: %+v", value)
		default:
		}
		if err := s.store.SetChannelEnablement(t.Context(), channel, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		send("POST", "/events", body, []base.MorningID{owner.ID}, 204)
		select {
		case value := <-events.published:
			if len(value.Visited) != 2 || value.Visited[0] != owner.ID || value.Visited[1] != s.localID {
				t.Fatalf("live delivery lost ancestry: %+v", value)
			}
		default:
			t.Fatal("allowed event not published")
		}
		send("POST", "/events", body, []base.MorningID{s.localID, owner.ID}, 503)
		select {
		case <-events.published:
			t.Fatal("visited event published")
		default:
		}
	})
}
