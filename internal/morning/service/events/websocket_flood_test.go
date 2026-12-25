package events

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/base/event"
)

// gatedReadable holds the consumer inside its first permission check, the way a slow revalidation would.
type gatedReadable struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func newGatedReadable() *gatedReadable {
	return &gatedReadable{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *gatedReadable) readable(ctx context.Context, ev event.Event) (bool, error) {
	g.once.Do(func() {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	})
	return ev.ChannelID == "ch_1", nil
}

func numbered(i int) jsontext.Value { return jsontext.Value(fmt.Sprintf(`{"n":%d}`, i)) }

// A connection limited to ch_1 neither queues nor is disconnected by a burst on a Channel it cannot read.
func TestUnreadableFloodDoesNotDisconnect(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	gate := newGatedReadable()
	admit := func(ev event.Event) bool { return ev.ChannelID == "ch_1" }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hub.Serve(w, r, "", nil, gate.readable, admit) }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	waitPeers(t, hub, 1)
	if _, err := hub.Publish(ctx, event.Event{ChannelID: "ch_1", Type: "custom", Data: numbered(0)}); err != nil {
		t.Fatal(err)
	}
	<-gate.entered
	for i := range 100 {
		if _, err := hub.Publish(ctx, event.Event{ChannelID: "ch_2", Type: "custom", Data: numbered(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := hub.Publish(ctx, event.Event{ChannelID: "ch_1", Type: "custom", Data: numbered(1)}); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	for want := range 2 {
		_, body, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("connection closed by an unreadable burst: %v", err)
		}
		var got CloudEvent
		if err := json.Unmarshal(body, &got); err != nil || got.Source != "/channels/ch_1" || string(got.Data) != string(numbered(want)) {
			t.Fatalf("frame %d = %s %v", want, body, err)
		}
	}
}

// A slow consumer loses its oldest queued events, is told how many with morning.events.gap, and stays connected.
func TestSlowConsumerReceivesGap(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	gate := newGatedReadable()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hub.Serve(w, r, "", nil, gate.readable, nil) }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	waitPeers(t, hub, 1)
	const total, capacity = peerQueueSize + 6, peerQueueSize
	if _, err := hub.Publish(ctx, event.Event{ChannelID: "ch_1", Type: "custom", Data: numbered(0)}); err != nil {
		t.Fatal(err)
	}
	<-gate.entered
	for i := 1; i < total; i++ {
		if _, err := hub.Publish(ctx, event.Event{ChannelID: "ch_1", Type: "custom", Data: numbered(i)}); err != nil {
			t.Fatal(err)
		}
	}
	close(gate.release)
	dropped := total - 1 - capacity
	want := []string{string(numbered(0)), fmt.Sprintf(`{"dropped":%d}`, dropped)}
	for i := 1 + dropped; i < total; i++ {
		want = append(want, string(numbered(i)))
	}
	for index, expected := range want {
		_, body, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("slow consumer disconnected at frame %d: %v", index, err)
		}
		var got CloudEvent
		if err := json.Unmarshal(body, &got); err != nil || string(got.Data) != expected {
			t.Fatalf("frame %d = %s, want data %s (%v)", index, body, expected, err)
		}
		if index == 1 && (got.Type != EventsGap || got.Source != "/") {
			t.Fatalf("gap frame = %s", body)
		}
	}
}
