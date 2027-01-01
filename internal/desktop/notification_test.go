package desktop

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestDesktopNotificationRunnerAsyncAndNonBlocking(t *testing.T) {
	t.Parallel()

	sentCount := atomic.Int32{}
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	allDelivered := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()

		frames := []desktopEventEnvelope{
			{Type: event.SystemNotificationDesktop, Data: model.NotificationEventPayload{ID: "ntf_1", Title: "Alert 1", Summary: "S1", Link: "/channels/ch_1/info"}},
			{Type: event.SystemNotificationHealth, Data: model.NotificationEventPayload{ID: "ignored", Title: "Ignored"}},
			{Type: event.SystemNotificationDesktop, Data: model.NotificationEventPayload{ID: "ntf_2", Title: "Alert 2", Summary: "S2", Link: "/attention", Silent: true}},
		}
		for _, f := range frames {
			raw, _ := json.Marshal(f)
			if err := conn.Write(r.Context(), websocket.MessageText, raw); err != nil {
				return
			}
		}
		<-r.Context().Done()
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var received []model.NotificationEventPayload
	runner := &desktopNotificationRunner{
		dial: func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
			return websocket.Dial(ctx, wsURL, nil)
		},
		show: func(_ context.Context, payload model.NotificationEventPayload, _ func(string)) error {
			received = append(received, payload)
			if n := sentCount.Add(1); n == 1 {
				close(firstStarted)
				<-releaseFirst
			} else if n == 2 {
				close(allDelivered)
			}
			return nil
		},
		logger:    zerolog.Nop(),
		minWait:   50 * time.Millisecond,
		maxWait:   100 * time.Millisecond,
		queueSize: 8,
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.run(ctx)
	}()

	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first desktop notification")
	}
	close(releaseFirst)

	select {
	case <-allDelivered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second desktop notification")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop after cancel")
	}

	if len(received) != 2 || received[0].ID != "ntf_1" || received[1].ID != "ntf_2" || !received[1].Silent {
		t.Fatalf("unexpected received notifications: %+v", received)
	}
}

func TestNavigateFromNotificationClickChecksLeaveGuardAndSanitizesLink(t *testing.T) {
	t.Parallel()

	shown := 0
	var navigated string
	navigateFromNotificationClick(
		t.Context(),
		"/outbox?status=failed",
		func() { shown++ },
		func(context.Context) bool { return true },
		func(link string) { navigated = link },
	)
	if shown != 1 || navigated != "/outbox?status=failed" {
		t.Fatalf("allowed click = (shown=%d, navigated=%q)", shown, navigated)
	}

	shown = 0
	navigated = ""
	navigateFromNotificationClick(
		t.Context(),
		"/attention",
		func() { shown++ },
		func(context.Context) bool { return false },
		func(link string) { navigated = link },
	)
	if shown != 1 || navigated != "" {
		t.Fatalf("blocked leave = (shown=%d, navigated=%q), want shown=1 navigated empty", shown, navigated)
	}

	shown = 0
	leaveCalled := false
	navigated = ""
	navigateFromNotificationClick(
		t.Context(),
		"https://evil.example/phish",
		func() { shown++ },
		func(context.Context) bool { leaveCalled = true; return true },
		func(link string) { navigated = link },
	)
	if shown != 1 || leaveCalled || navigated != "" {
		t.Fatalf("malicious link = (shown=%d, leaveCalled=%v, navigated=%q)", shown, leaveCalled, navigated)
	}
}

func TestClassifyDesktopNotificationError(t *testing.T) {
	t.Parallel()
	if got := classifyDesktopNotificationError(nil); got.Status != "sent" {
		t.Fatalf("nil err -> %+v, want sent", got)
	}
	if got := classifyDesktopNotificationError(mygo.ErrNotificationsDenied); got.Status != "denied" || got.Error != "notifications_denied" {
		t.Fatalf("ErrNotificationsDenied -> %+v, want denied", got)
	}
	if got := classifyDesktopNotificationError(errors.New("boom")); got.Status != "failed" || got.Error != "boom" {
		t.Fatalf("other err -> %+v, want failed", got)
	}
}
