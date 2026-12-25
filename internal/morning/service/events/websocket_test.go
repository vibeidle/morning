package events

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/errors"
)

func testHub(t *testing.T) *Hub {
	t.Helper()
	hub, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	return hub
}

// Observe the socket deadline without making the HTTP handshake race it.
type upgradeDeadlineConn struct {
	net.Conn
	deadline atomic.Pointer[time.Time]
	lifetime time.Time
}

func (c *upgradeDeadlineConn) SetDeadline(deadline time.Time) error {
	c.deadline.Store(new(deadline))
	if !deadline.IsZero() {
		deadline = c.lifetime
	}
	return c.Conn.SetDeadline(deadline)
}

type upgradeDeadlineWriter struct {
	http.ResponseWriter
	conn *upgradeDeadlineConn
}

func (w upgradeDeadlineWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	w.conn.Conn = conn
	return w.conn, rw, err
}

func TestUpgradeDeadlineAndOrigin(t *testing.T) {
	t.Parallel()
	ctx := testutil.Context(t)
	hub := testHub(t)
	observed := &upgradeDeadlineConn{}
	observed.lifetime, _ = ctx.Deadline()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.Serve(upgradeDeadlineWriter{ResponseWriter: w, conn: observed}, r, "selected", nil, nil, nil)
	}))
	defer server.Close()
	conn, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	_, err = hub.Publish(ctx, event.Event{ChannelID: "selected", Type: "channel.event", Data: jsontext.Value(`{"ok":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, body, err := conn.Read(ctx)
	if err != nil {
		t.Fatal("HTTP deadline leaked into WebSocket:", err)
	}
	if deadline := observed.deadline.Load(); deadline == nil || !deadline.IsZero() {
		t.Fatalf("upgraded connection retained handshake deadline: %v", deadline)
	}
	var got CloudEvent
	if err := json.Unmarshal(body, &got); err != nil || got.Source != "/channels/selected" {
		t.Fatalf("event: %s %v", body, err)
	}
	headers := http.Header{"Origin": {"https://untrusted.example"}}
	bad, response, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPHeader: headers})
	if bad != nil {
		bad.CloseNow()
	}
	if err == nil || response == nil || response.StatusCode != 403 || response.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("origin error contract: %v %+v", err, response)
	}
}

func TestSlowConsumerAndClose(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	hub.Serve(response, httptest.NewRequest("GET", "/events", nil), "", nil, nil, nil)
	if response.Code != 503 {
		t.Fatalf("closed hub accepted a connection: %d", response.Code)
	}
}

func TestEventTypeRoutesOnlyToItsSubscribers(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	contacts, err := hub.Subscribe("slack.database.changed", "contacts")
	if err != nil {
		t.Fatal(err)
	}
	custom, err := hub.Subscribe("custom.progress", "progress")
	if err != nil {
		t.Fatal(err)
	}
	payload := jsontext.Value(`{"progress":42,"futureField":true}`)
	result, err := hub.Publish(t.Context(), event.Event{ChannelID: "channel", Type: "custom.progress", Data: payload})
	if err != nil || result != event.Accepted {
		t.Fatal(result, err)
	}
	select {
	case got := <-custom.Events():
		var parsed struct {
			Progress int `json:"progress"`
		}
		if json.Unmarshal(got.Data, &parsed) != nil || parsed.Progress != 42 {
			t.Fatal(got)
		}
		if !strings.HasPrefix(got.ID, "evt_") {
			t.Fatalf("event ID = %q, want evt_ prefix", got.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("named subscriber received no event")
	}
	select {
	case <-contacts.Events():
		t.Fatal("unrelated business subscriber received event")
	default:
	}
	result, err = hub.Publish(t.Context(), event.Event{Type: "unobserved", Data: jsontext.Value(`{}`)})
	if err != nil || result != event.NoSubscribers {
		t.Fatal(result, err)
	}
}

func TestRevocationBeforeEventDelivery(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	var revoked atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.Serve(w, r, "", func(context.Context, bool) error {
			if revoked.Load() {
				return errors.ErrUnauthenticated
			}
			return nil
		}, nil, nil)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if _, err := hub.Publish(ctx, event.Event{ChannelID: "selected", Type: "changed", Data: jsontext.Value(`{"allowed":true}`)}); err != nil {
		t.Fatal(err)
	}
	_, body, err := conn.Read(ctx)
	if err != nil || !strings.Contains(string(body), `"allowed":true`) {
		t.Fatalf("authorized subscriber did not receive the control event: %s %v", body, err)
	}
	revoked.Store(true)
	if _, err := hub.Publish(ctx, event.Event{ChannelID: "selected", Type: "changed", Data: jsontext.Value(`{"secret":true}`)}); err != nil {
		t.Fatal(err)
	}
	_, body, err = conn.Read(ctx)
	if !errors.Is(err, io.EOF) || len(body) > 0 {
		t.Fatalf("revoked subscriber must observe connection EOF without data: %s %v", body, err)
	}
}

// TestCloudEventTimeUsesLocalOffset runs serially because it changes time.Local.
func TestCloudEventTimeUsesLocalOffset(t *testing.T) {
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	previous := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = previous })
	hub := testHub(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.Serve(w, r, "selected", nil, nil, nil)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	waitPeers(t, hub, 1)
	at := time.Date(2026, 10, 20, 15, 58, 15, 0, time.UTC)
	for _, value := range []time.Time{at, {}} {
		if _, err := hub.Publish(t.Context(), event.Event{ChannelID: "selected", Type: "channel.event", Time: value, Data: jsontext.Value(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	_, body, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]jsontext.Value
	if err := json.Unmarshal(body, &object); err != nil || string(object["time"]) != `"2026-10-20T23:58:15+08:00"` {
		t.Fatalf("time %s %v", object["time"], err)
	}
	_, body, err = conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	object = nil
	if err := json.Unmarshal(body, &object); err != nil || object["time"] != nil {
		t.Fatalf("zero time must stay omitted: %v %v", object, err)
	}
}

func TestEventSourceFollowsReferencedResource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value event.Event
		want  string
	}{
		{name: "channel", value: event.Event{ChannelID: "channel", Type: event.RunFinished, Data: jsontext.Value(`{"runID":"run_1"}`)}, want: "/channels/channel"},
		{name: "run", value: event.Event{Type: event.RunFinished, Data: jsontext.Value(`{"runID":"run_1"}`)}, want: "/runs/run_1"},
		{name: "outbox", value: event.Event{Type: "outbox.finished", Data: jsontext.Value(`{"outboxID":"outbox_1"}`)}, want: "/outbox/outbox_1"},
		{name: "bot", value: event.Event{Type: event.BotUpdated, Data: jsontext.Value(`{"botID":"bot_1"}`)}, want: "/bots/bot_1"},
		{name: "plugin", value: event.Event{Type: event.PluginChanged, Data: jsontext.Value(`{"name":"local-todo","enabled":false}`)}, want: "/plugins/local-todo"},
		{name: "plugin config", value: event.Event{Type: event.PluginConfigChanged, Data: jsontext.Value(`{"name":"local-todo"}`)}, want: "/plugins/local-todo"},
		{name: "plugin view event", value: event.Event{Type: event.PluginViewEvent, Data: jsontext.Value(`{"plugin":"local-todo","event":"status","data":{}}`)}, want: "/plugins/local-todo"},
		{name: "plugin kv", value: event.Event{Type: event.ViewKVChanged, Data: jsontext.Value(`{"scope":"plugin:local-todo","key":"k","revision":1}`)}, want: "/plugins/local-todo"},
		{name: "admin kv", value: event.Event{Type: event.ViewKVChanged, Data: jsontext.Value(`{"scope":"admin","key":"k","revision":1}`)}, want: "/views/kv"},
		{name: "channel kv", value: event.Event{ChannelID: "ch_1", Type: event.ViewKVChanged, Data: jsontext.Value(`{"scope":"channel:ch_1","key":"k","revision":1}`)}, want: "/channels/ch_1"},
		{name: "run without ID", value: event.Event{Type: event.RunFinished, Data: jsontext.Value(`{"status":"failed"}`)}, want: "/"},
		{name: "invalid data", value: event.Event{Type: event.RunFinished, Data: jsontext.Value(`not json`)}, want: "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := eventSource(tc.value); got != tc.want {
				t.Fatalf("source = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestGlobalPeerReceivesChannelLessEvent verifies this contract: Global connections receive Run events without sessions; Channel-filtered connections neither receive them nor disconnect because of them.
func TestGlobalPeerReceivesChannelLessEvent(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	readable := func(context.Context, event.Event) (bool, error) { return true, nil }
	global := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hub.Serve(w, r, "", nil, readable, nil) }))
	defer global.Close()
	scoped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hub.Serve(w, r, "selected", nil, readable, nil) }))
	defer scoped.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	globalConn, _, err := websocket.Dial(ctx, global.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer globalConn.CloseNow()
	scopedConn, _, err := websocket.Dial(ctx, scoped.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer scopedConn.CloseNow()
	waitPeers(t, hub, 2)
	if _, err := hub.Publish(ctx, event.Event{Type: event.RunFinished, Data: jsontext.Value(`{"runID":"run_1","taskID":"task_1","status":"succeeded","origin":{"kind":"manual"}}`)}); err != nil {
		t.Fatal(err)
	}
	_, body, err := globalConn.Read(ctx)
	if err != nil {
		t.Fatal("global connection dropped on a channel-less event:", err)
	}
	var got CloudEvent
	if err := json.Unmarshal(body, &got); err != nil || got.Type != event.RunFinished || got.Source != "/runs/run_1" {
		t.Fatalf("global event: %s %v", body, err)
	}
	if _, err := hub.Publish(ctx, event.Event{ChannelID: "selected", Type: "message.created", Data: jsontext.Value(`{}`)}); err != nil {
		t.Fatal(err)
	}
	_, body, err = scopedConn.Read(ctx)
	if err != nil {
		t.Fatal("channel peer did not receive its channel event:", err)
	}
	var channelEvent CloudEvent
	if err := json.Unmarshal(body, &channelEvent); err != nil || channelEvent.Type != "message.created" || channelEvent.Source != "/channels/selected" {
		t.Fatalf("channel-scoped peer received an unexpected first event: %s %v", body, err)
	}
	if _, body, err := globalConn.Read(ctx); err != nil {
		t.Fatalf("global peer did not receive the channel event: %s %v", body, err)
	}
}

// TestUnreadableEventIsSkipped verifies this contract: Unreadable events are skipped; the connection keeps receiving later readable events.
func TestUnreadableEventIsSkipped(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	readable := func(_ context.Context, ev event.Event) (bool, error) {
		return !strings.Contains(string(ev.Data), "run_1"), nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hub.Serve(w, r, "", nil, readable, nil) }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	waitPeers(t, hub, 1)
	if _, err := hub.Publish(ctx, event.Event{Type: event.RunFinished, Data: jsontext.Value(`{"runID":"run_1"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Publish(ctx, event.Event{Type: event.RunFinished, Data: jsontext.Value(`{"runID":"run_2"}`)}); err != nil {
		t.Fatal(err)
	}
	_, body, err := conn.Read(ctx)
	if err != nil {
		t.Fatal("connection dropped instead of skipping an unreadable event:", err)
	}
	var got CloudEvent
	if err := json.Unmarshal(body, &got); err != nil || got.Source != "/runs/run_2" {
		t.Fatalf("skipped event leaked or connection closed: %s %v", body, err)
	}
}

func waitPeers(t *testing.T, hub *Hub, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		hub.mu.Lock()
		count := len(hub.peers)
		hub.mu.Unlock()
		if count >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d peers, have %d", want, count)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLiveObservation(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	value := event.Event{ChannelID: "synthetic", Type: "custom.live", Data: jsontext.Value(`{"value":1}`)}
	if _, err := hub.Publish(t.Context(), value); err != nil {
		t.Fatal(err)
	}
	obs, err := hub.Observe()
	if err != nil {
		t.Fatal(err)
	}
	defer obs.Stop()
	select {
	case got := <-obs.Events():
		t.Fatalf("replayed event: %+v", got)
	default:
	}
	for range observerQueueSize {
		if result, err := hub.Publish(t.Context(), value); err != nil || result != event.Accepted {
			t.Fatalf("publish = %s %v", result, err)
		}
	}
	if result, err := hub.Publish(t.Context(), value); err != nil || result != event.Dropped {
		t.Fatalf("full queue = %s %v", result, err)
	}
	for range observerQueueSize {
		select {
		case got := <-obs.Events():
			if got.Type != value.Type || string(got.Data) != string(value.Data) {
				t.Fatalf("notice = %+v", got)
			}
		default:
			t.Fatal("missing admitted event")
		}
	}
	obs.Stop()
	select {
	case <-obs.Done():
	default:
		t.Fatal("observer Done() not closed after Stop()")
	}
	select {
	case _, ok := <-obs.Events():
		if !ok {
			t.Fatal("observer data channel must never be closed on Stop()")
		}
	default:
	}
	replacement, err := hub.Observe()
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Stop()
	select {
	case got := <-replacement.Events():
		t.Fatalf("new observer replayed event: %+v", got)
	default:
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-replacement.Done():
	default:
		t.Fatal("hub close did not close observer Done()")
	}
	select {
	case _, ok := <-replacement.Events():
		if !ok {
			t.Fatal("hub close must never close observer data channel")
		}
	default:
	}
	if _, err := hub.Observe(); !errors.Is(err, event.ErrClosed) {
		t.Fatalf("closed observation: %v", err)
	}
}

func TestHubConcurrentPublishAndUnsubscribeNoPanic(t *testing.T) {
	t.Parallel()
	hub := testHub(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var pubDone atomic.Bool
	go func() {
		defer pubDone.Store(true)
		for i := range 2000 {
			if ctx.Err() != nil {
				return
			}
			_, _ = hub.Publish(ctx, event.Event{
				ChannelID: "ch_1",
				Type:      "custom.race",
				Data:      jsontext.Value(`{"n":1}`),
			})
			if i%50 == 0 {
				time.Sleep(time.Microsecond)
			}
		}
	}()

	for range 200 {
		sub, err := hub.Subscribe("custom.race", "race-sub")
		if err != nil {
			t.Fatal(err)
		}
		obs, err := hub.Observe()
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-sub.Events():
		default:
		}
		sub.Stop()
		obs.Stop()
		select {
		case <-sub.Done():
		default:
			t.Fatal("sub.Done() not closed after Stop()")
		}
		select {
		case <-obs.Done():
		default:
			t.Fatal("obs.Done() not closed after Stop()")
		}
	}
	cancel()
	for !pubDone.Load() {
		time.Sleep(time.Millisecond)
	}
	stats := hub.Stats()
	if stats.Published == 0 {
		t.Fatalf("expected non-zero published count, got %+v", stats)
	}
}

func TestWebSocketDowngradeBetweenReadableAndWriteSkipsFrame(t *testing.T) {
	t.Parallel()
	hub := testHub(t)

	var isAdmin atomic.Bool
	isAdmin.Store(true)
	var revalidateCount atomic.Int32
	var readableCalls atomic.Int32

	enteredReadable := make(chan struct{})
	downgradeDone := make(chan struct{})
	changes := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cachedAdmin atomic.Bool
		cachedAdmin.Store(true)
		freshAdmin := func() bool {
			select {
			case <-changes:
				revalidateCount.Add(1)
				v := isAdmin.Load()
				cachedAdmin.Store(v)
				return v
			default:
				return cachedAdmin.Load()
			}
		}
		hub.Serve(w, r, "", func(_ context.Context, _ bool) error {
			if readableCalls.Load() == 1 {
				<-downgradeDone
			}
			_ = freshAdmin()
			return nil
		}, func(_ context.Context, ev event.Event) (bool, error) {
			n := readableCalls.Add(1)
			admin := freshAdmin()
			if n == 1 && ev.Type == event.EventOutcomeUpdated {
				close(enteredReadable)
			}
			if ev.Type == event.EventOutcomeUpdated {
				return admin, nil
			}
			return true, nil
		}, nil)
	}))
	defer server.Close()

	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		hub.mu.Lock()
		n := len(hub.peers)
		hub.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if _, err := hub.Publish(t.Context(), event.Event{
		Type: event.EventOutcomeUpdated,
		Data: jsontext.Value(`{"eventIDs":["evt_secret"]}`),
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-enteredReadable:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial readable check")
	}
	isAdmin.Store(false)
	close(changes)
	close(downgradeDone)

	if _, err := hub.Publish(t.Context(), event.Event{
		ChannelID: "ch_public",
		Type:      "custom.ok",
		Data:      jsontext.Value(`{"ok":true}`),
	}); err != nil {
		t.Fatal(err)
	}

	readCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, raw, err := conn.Read(readCtx)
	if err != nil {
		t.Fatal(err)
	}
	var got CloudEvent
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Type == event.EventOutcomeUpdated {
		t.Fatalf("downgraded connection leaked admin-only frame: %+v", got)
	}
	if got.Type != "custom.ok" {
		t.Fatalf("expected custom.ok after skipping admin frame, got %+v", got)
	}
	if revalidateCount.Load() == 0 {
		t.Fatal("expected revalidation after credential change signal")
	}
}
