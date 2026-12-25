package http

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/pipeline"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

// TestChannelEventIngestPerItemRejectionUnknownFieldsAndTimeFill verifies M1, M2, and M11 over real HTTP, WebSocket, and Webhook paths.
func TestChannelEventIngestPerItemRejectionUnknownFieldsAndTimeFill(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		hub.SetAdmission(store, channelservice.MessageValue)

		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		webhookCh := make(chan struct {
			Type string    `json:"type"`
			Time time.Time `json:"time"`
		}, 4)
		hookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Type string    `json:"type"`
				Time time.Time `json:"time"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err == nil {
				webhookCh <- body
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(hookServer.Close)

		pipe := pipeline.New(store, hub)
		if err := pipe.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pipe.Close)

		var chID base.ChannelID
		service := &Service{channels: channels, events: hub}
		router := gin.New()
		router.POST("/api/channel/events", service.channelSession, service.handleReportEvent)
		router.GET("/api/v1/events", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: "admin", Admin: true}))
			service.handleEvents(c)
		})
		channels.SetHandler(router)
		wsServer := httptest.NewServer(router)
		t.Cleanup(wsServer.Close)

		wire := channeltest.Connect(t, channels, rateSource{account: "ingest-1"}, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			chID = ch.ID
			return ch, nil
		})
		hookName := "m11-hook"
		hookURL := hookServer.URL
		hookEvents := []string{"message.created"}
		if _, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   &hookName,
			URL:    &hookURL,
			Events: &hookEvents,
		}); err != nil {
			t.Fatal(err)
		}

		post := func(body string) (int, EventsResp) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, "POST", "http://morning.internal/api/channel/events", bytes.NewReader([]byte(body)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := (&http.Client{Transport: wire.Transport(), Timeout: 2 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var envelope struct {
				Code string     `json:"code"`
				Data EventsResp `json:"data"`
			}
			if err := json.UnmarshalRead(resp.Body, &envelope); err != nil {
				t.Fatal(err)
			}
			return resp.StatusCode, envelope.Data
		}

		status, data := post(`{"events":[` +
			`{"type":"rpa.first","data":{"n":1}},` +
			`{"type":"invalid name","data":{"n":2}},` +
			`{"type":"rpa.third","data":{"n":3}}` +
			`]}`)
		if status != http.StatusOK || len(data.Events) != 3 {
			t.Fatalf("M1 batch = %d %+v", status, data)
		}
		if data.Events[0].Notification != string(event.Accepted) || data.Events[1].Notification != string(event.Rejected) || data.Events[1].Reason == "" || data.Events[2].Notification != string(event.Accepted) {
			t.Fatalf("M1 results = %+v", data.Events)
		}

		status, data = post(`{"futureBatchField":"v2","events":[{"type":"rpa.future_ok","futureField":123,"data":{"ok":true}}]}`)
		if status != http.StatusOK || len(data.Events) != 1 || data.Events[0].Notification != string(event.Accepted) {
			t.Fatalf("M2 unknown field = %d %+v", status, data)
		}

		conn, wsResp, err := websocket.Dial(ctx, wsServer.URL+"/api/v1/events", &websocket.DialOptions{
			HTTPHeader: http.Header{"Origin": {wsServer.URL}},
		})
		if err != nil || wsResp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("ws dial = %v %v", wsResp, err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })

		wantTime := time.Date(2026, 12, 25, 8, 30, 0, 0, time.UTC)
		status, data = post(`{"events":[{"type":"message.created","data":{"id":"m-11","sessionID":"room-1","type":"text","content":"hello","time":"2026-12-25T08:30:00Z"}}]}`)
		if status != http.StatusOK || len(data.Events) != 1 || data.Events[0].Notification != string(event.Accepted) {
			t.Fatalf("M11 post = %d %+v", status, data)
		}

		wsReadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var gotWS eventservice.CloudEvent
		for {
			_, raw, err := conn.Read(wsReadCtx)
			if err != nil {
				t.Fatalf("ws read: %v", err)
			}
			if err := json.Unmarshal(raw, &gotWS); err != nil {
				t.Fatalf("ws unmarshal: %v", err)
			}
			if gotWS.Type == "message.created" {
				break
			}
		}
		if !gotWS.Time.Equal(wantTime) {
			t.Fatalf("WS CloudEvent.Time = %v, want %v", gotWS.Time, wantTime)
		}

		select {
		case gotHook := <-webhookCh:
			if gotHook.Type != "message.created" || !gotHook.Time.Equal(wantTime) {
				t.Fatalf("Webhook = %+v, want message.created @ %v", gotHook, wantTime)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for webhook delivery")
		}

		rows, err := store.ListEventAdmissions(ctx, chID, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 4 {
			t.Fatalf("event_log rows = %d, want 4 (%+v)", len(rows), rows)
		}
		if !rows[3].Time.Equal(wantTime) {
			t.Fatalf("event_log message.created Time = %v, want %v", rows[3].Time, wantTime)
		}
	})
}

// TestChannelEventIngestRejectsMalformedAndUnstorableItemsIndividually verifies M2 and M3 over HTTP:
// malformed item envelopes, unstorable JSON payloads, and invalid channel.updated fields reject only that item
// without mutating channel info or aborting sibling events, while identity mismatches still fail with 403.
func TestChannelEventIngestRejectsMalformedAndUnstorableItemsIndividually(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		hub.SetAdmission(store, channelservice.MessageValue)

		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		var chID base.ChannelID
		service := &Service{channels: channels, events: hub}
		router := gin.New()
		router.POST("/api/channel/events", service.channelSession, service.handleReportEvent)
		channels.SetHandler(router)

		wire := channeltest.Connect(t, channels, rateSource{account: "ingest-m23"}, func(_ context.Context, ch model.Channel) (model.Channel, error) {
			ch.DisplayName = "orig_display"
			ch.SelfID = "orig_self"
			saved, saveErr := store.SaveInfo(ctx, ch)
			if saveErr != nil {
				return ch, saveErr
			}
			chID = saved.ID
			return saved, nil
		})

		postRaw := func(body string) (int, EventsResp) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, "POST", "http://morning.internal/api/channel/events", bytes.NewReader([]byte(body)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := (&http.Client{Transport: wire.Transport(), Timeout: 2 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var envelope struct {
				Code string     `json:"code"`
				Data EventsResp `json:"data"`
			}
			if err := json.UnmarshalRead(resp.Body, &envelope); err != nil {
				t.Fatal(err)
			}
			return resp.StatusCode, envelope.Data
		}

		cases := []struct {
			name   string
			middle string
		}{
			{"bad_time_field", `{"type":"rpa.bad_time","time":"yesterday","data":{}}`},
			{"bad_type_field", `{"type":77,"data":{}}`},
			{"nul_in_data", `{"type":"rpa.nul","data":{"note":"a\u0000b"}}`},
			{"overflow_number", `{"type":"rpa.big","data":{"n":1e200000}}`},
			{"channel_updated_nul_note", `{"type":"channel.updated","data":{"displayName":"probe_changed","note":"a\u0000b"}}`},
			{"channel_updated_nul_self", `{"type":"channel.updated","data":{"displayName":"probe_changed","selfID":"bad\u0000id"}}`},
		}
		for _, tc := range cases {
			body := `{"events":[` +
				`{"type":"custom.first","data":{"case":"` + tc.name + `"}},` +
				tc.middle + `,` +
				`{"type":"custom.last","data":{"case":"` + tc.name + `"}}` +
				`]}`
			status, data := postRaw(body)
			if status != http.StatusOK || len(data.Events) != 3 {
				t.Fatalf("%s: status=%d data=%+v, want 200 with 3 results", tc.name, status, data)
			}
			if data.Events[0].Notification != string(event.Accepted) || data.Events[1].Notification != string(event.Rejected) || data.Events[1].Reason == "" || data.Events[2].Notification != string(event.Accepted) {
				t.Fatalf("%s: results=%+v, want [accepted, rejected+reason, accepted]", tc.name, data.Events)
			}
		}

		chRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatal(err)
		}
		if chRow.DisplayName != "orig_display" || chRow.SelfID != "orig_self" {
			t.Fatalf("channel info mutated after rejected channel.updated: %+v", chRow)
		}

		status, data := postRaw(`{"events":[` +
			`{"type":"custom.before_mismatch","data":{}},` +
			`{"channelType":"other","type":77,"data":{}},` +
			`{"type":"custom.after_mismatch","data":{}}` +
			`]}`)
		if status != http.StatusForbidden {
			t.Fatalf("identity mismatch on malformed item: status=%d data=%+v, want 403", status, data)
		}
		if len(data.Events) != 1 || data.Events[0].Notification != string(event.Accepted) {
			t.Fatalf("identity mismatch processed prefix = %+v, want 1 accepted prefix", data.Events)
		}

		rows, err := store.ListEventAdmissions(ctx, chID, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		wantRows := len(cases)*2 + 1
		if len(rows) != wantRows {
			t.Fatalf("event_log rows = %d, want %d", len(rows), wantRows)
		}
	})
}
