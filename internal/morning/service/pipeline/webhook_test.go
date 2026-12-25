package pipeline

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWebhookDoesNotRedirectOrRetryAndBoundsResponse(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var requests, redirects atomic.Int32
		destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirects.Add(1) }))
		defer destination.Close()
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.URL.Path == "/redirect" {
				http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
				return
			}
			w.WriteHeader(503)
			_, _ = w.Write([]byte("\x00" + strings.Repeat("a", 64<<10)))
		}))
		defer receiver.Close()
		s := New(store, nil)
		row := model.Webhook{ID: base.NewWebhookID(), Secret: "whsec_" + base64.StdEncoding.EncodeToString([]byte("12345678901234567890123456789012"))}
		for _, path := range []string{"/redirect", "/failure"} {
			row.URL = receiver.URL + path
			if _, err := s.deliverOnce(t.Context(), row, event.Event{ID: "evt_test_" + strings.TrimPrefix(path, "/"), ChannelID: "source", Type: "custom.event"}, []byte(`{"channelID":"source","type":"custom.event","data":{}}`), 1); err != nil {
				t.Fatal(err)
			}
		}
		calls, err := s.Calls(t.Context(), row.ID, "", "", "", 100)
		if err != nil || len(calls) != 2 {
			t.Fatal(calls, err)
		}
		if requests.Load() != 2 || redirects.Load() != 0 {
			t.Fatal("redirect or retry occurred", requests.Load(), redirects.Load())
		}
		if calls[0].StatusCode != 307 || calls[0].Status != "failed" || calls[1].StatusCode != 503 || calls[1].Status != "failed" || !calls[1].ResponseTruncated || len(calls[1].ResponseBody) != 64<<10 || strings.ContainsRune(calls[1].ResponseBody, 0) {
			t.Fatal("incorrect recorded outcome", calls[0].Status, calls[1].Status)
		}
	})
}

// verifyStandardWebhook independently verifies signatures according to Standard Webhooks:
// HMAC-SHA256(base64-decoded whsec_ key, "id.timestamp.body"), with signature header "v1,<base64>".
func verifyStandardWebhook(secret, id, timestamp string, body []byte, header string) bool {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(body)
	want := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(header), []byte(want))
}

// TestWebhookSignatureVerifiesAtReceiver verifies Standard Webhooks signatures where webhook-id == event_id (evt_).
func TestWebhookSignatureVerifiesAtReceiver(t *testing.T) {
	t.Parallel()
	const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	if !verifyStandardWebhook(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`), "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=") {
		t.Fatal("receiver verifier rejects the Standard Webhooks reference vector")
	}
	if verifyStandardWebhook(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232315}`), "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=") {
		t.Fatal("receiver verifier accepts a tampered body")
	}
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		type delivery struct {
			id, timestamp, signature string
			body                     []byte
		}
		received := make(chan delivery, 1)
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			received <- delivery{id: r.Header.Get("webhook-id"), timestamp: r.Header.Get("webhook-timestamp"), signature: r.Header.Get("webhook-signature"), body: body}
		}))
		defer receiver.Close()
		s := New(store, nil)
		row := model.Webhook{ID: base.NewWebhookID(), URL: receiver.URL, Secret: secret}
		ev := event.Event{ID: "evt_01testeventid00000000000001", ChannelID: "source", Type: "custom.event", Data: jsontext.Value(`{"text":"签名正文"}`)}
		body, err := marshalWebhookBody(ev)
		if err != nil {
			t.Fatal(err)
		}
		before := time.Now().Unix()
		if _, err := s.deliverOnce(t.Context(), row, ev, body, 1); err != nil {
			t.Fatal(err)
		}
		after := time.Now().Unix()
		got := <-received
		calls, err := s.Calls(t.Context(), row.ID, "", "", "", 100)
		if err != nil || len(calls) != 1 || calls[0].Status != "succeeded" {
			t.Fatalf("delivery was not recorded as succeeded: %+v %v", calls, err)
		}
		if got.id != ev.ID || calls[0].EventID != ev.ID || calls[0].AttemptNo != 1 {
			t.Fatalf("webhook-id = %q, call.EventID=%q attempt=%d, want event_id %q", got.id, calls[0].EventID, calls[0].AttemptNo, ev.ID)
		}
		at, err := strconv.ParseInt(got.timestamp, 10, 64)
		if err != nil || at < before || at > after {
			t.Fatalf("webhook-timestamp = %q, want Unix seconds in [%d, %d]", got.timestamp, before, after)
		}
		if string(got.body) != string(body) || !strings.Contains(string(got.body), ev.ID) {
			t.Fatalf("delivered body = %s, want body containing %s", got.body, ev.ID)
		}
		if !verifyStandardWebhook(secret, got.id, got.timestamp, got.body, got.signature) {
			t.Fatalf("webhook-signature %q does not verify for id=%s timestamp=%s", got.signature, got.id, got.timestamp)
		}
		if verifyStandardWebhook("whsec_"+base64.StdEncoding.EncodeToString([]byte("12345678901234567890123456789012")), got.id, got.timestamp, got.body, got.signature) {
			t.Fatal("signature verifies under an unrelated secret")
		}
	})
}

func TestWebhookDomainScopedRoutingGlobDedupAndValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "wh-scope-ch")
		if err != nil {
			t.Fatal(err)
		}
		otherCh, err := store.EnsureChannel(ctx, "mock", "wh-scope-other")
		if err != nil {
			t.Fatal(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		botRow := &model.Bot{ID: base.NewBotID(), Slug: "wh-bot", Name: "WH Bot", Enabled: true, CreatedAt: now, UpdatedAt: now}
		if err := store.CreateBot(ctx, botRow); err != nil {
			t.Fatal(err)
		}
		autoID := base.NewTaskID()
		emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
		act, _ := sqltype.EncodeJSON(model.BoundAutomationAction{Kind: "script", Code: "export default () => ({})"})
		if err := store.CreateAutomation(ctx, &model.Automation{
			ID: autoID, Name: "Scheduled Rule", BotID: botRow.ID, Trigger: "manual", Enabled: true, Subject: "local",
			Action: act, SessionRules: emptyArr, MessageFilters: emptyArr, Events: sqltype.StringList{}, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		s := New(store, hub)
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		badCases := []struct {
			name   string
			events []string
			scope  *model.WebhookScope
		}{
			{"excluded outcome_updated", []string{event.EventOutcomeUpdated}, nil},
			{"excluded sync.delt[a]", []string{"sync.delt[a]"}, nil},
			{"excluded chat.*", []string{"chat.*"}, nil},
			{"empty scope.channels", []string{"message.*"}, &model.WebhookScope{Channels: []model.SessionRules{}}},
			{"empty scope.automations", []string{"run.*"}, &model.WebhookScope{Automations: &model.WebhookAutomationScope{}}},
			{"channel scope on run.*", []string{"run.*"}, &model.WebhookScope{Channels: []model.SessionRules{{ChannelID: ch.ID}}}},
			{"automation scope on message.*", []string{"message.*"}, &model.WebhookScope{Automations: &model.WebhookAutomationScope{AutomationIDs: []base.TaskID{autoID}}}},
			{"missing channel", []string{"message.*"}, &model.WebhookScope{Channels: []model.SessionRules{{ChannelID: base.NewChannelID()}}}},
			{"missing bot", []string{"run.*"}, &model.WebhookScope{Automations: &model.WebhookAutomationScope{BotIDs: []base.BotID{base.NewBotID()}}}},
			{"missing automation", []string{"run.*"}, &model.WebhookScope{Automations: &model.WebhookAutomationScope{AutomationIDs: []base.TaskID{base.NewTaskID()}}}},
		}
		dummyURL := "http://127.0.0.1:1/wh"
		for _, tc := range badCases {
			evs := tc.events
			if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &dummyURL, Events: &evs, Scope: tc.scope}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("validation %s: err = %v, want ErrInvalidArgument", tc.name, err)
			}
		}

		type rec struct {
			mu     sync.Mutex
			events []webhookEnvelope
		}
		makeReceiver := func() (*httptest.Server, *rec) {
			r := &rec{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				raw, _ := io.ReadAll(req.Body)
				var env webhookEnvelope
				if json.Unmarshal(raw, &env) == nil {
					r.mu.Lock()
					r.events = append(r.events, env)
					r.mu.Unlock()
				}
				w.WriteHeader(200)
			}))
			t.Cleanup(srv.Close)
			return srv, r
		}

		autoSrv, autoRec := makeReceiver()
		autoEvs := []string{"run.*", "outbox.*", "pending_action.*"}
		autoScope := model.WebhookScope{Automations: &model.WebhookAutomationScope{AutomationIDs: []base.TaskID{autoID}}}
		if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &autoSrv.URL, Events: &autoEvs, Scope: &autoScope}); err != nil {
			t.Fatal(err)
		}

		chSrv, chRec := makeReceiver()
		chEvs := []string{"message.created", "message.*", "channel.status"}
		chScope := model.WebhookScope{Channels: []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"room-1"}}}}
		if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &chSrv.URL, Events: &chEvs, Scope: &chScope}); err != nil {
			t.Fatal(err)
		}

		starSrv, starRec := makeReceiver()
		starEvs := []string{"*"}
		if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &starSrv.URL, Events: &starEvs}); err != nil {
			t.Fatal(err)
		}

		_, _ = hub.Publish(ctx, event.Event{Type: event.RunFinished, Data: jsontext.Value(`{"runID":"run_1","automationID":"` + string(autoID) + `","botID":"` + string(botRow.ID) + `","status":"succeeded"}`)})
		_, _ = hub.Publish(ctx, event.Event{Type: event.RunFinished, Data: jsontext.Value(`{"runID":"run_2","automationID":"task_other","status":"succeeded","sessionRef":{"channelID":"` + string(ch.ID) + `","sessionID":"room-1"}}`)})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: event.ChannelStatus, Data: jsontext.Value(`{"online":true}`)})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(otherCh.ID), Type: event.ChannelStatus, Data: jsontext.Value(`{"online":true}`)})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: "message.created", Data: jsontext.Value(`{"sessionID":"room-1","content":"hi"}`)})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: "message.created", Data: jsontext.Value(`{"content":"no-session"}`)})
		_, _ = hub.Publish(ctx, event.Event{Type: event.BotUpdated, Data: jsontext.Value(`{"botID":"` + string(botRow.ID) + `"}`)})
		_, _ = hub.Publish(ctx, event.Event{ChatSessionID: "chat_priv", Type: "message.created", Data: jsontext.Value(`{"sessionID":"chat_priv","content":"secret"}`)})
		_, _ = hub.Publish(ctx, event.Event{Type: event.PluginViewEvent, Data: jsontext.Value(`{"plugin":"p1"}`)})
		_, _ = hub.Publish(ctx, event.Event{Type: event.EventOutcomeUpdated, Data: jsontext.Value(`{"eventIDs":["evt_1"]}`)})

		waitCount := func(r *rec, want int, label string) []webhookEnvelope {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				r.mu.Lock()
				n := len(r.events)
				r.mu.Unlock()
				if n >= want {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond)
			r.mu.Lock()
			defer r.mu.Unlock()
			if len(r.events) != want {
				t.Fatalf("%s received %d events, want %d: %+v", label, len(r.events), want, r.events)
			}
			return slices.Clone(r.events)
		}

		gotAuto := waitCount(autoRec, 1, "autoWebhook")
		if gotAuto[0].Type != event.RunFinished || !strings.Contains(string(gotAuto[0].Data), `"run_1"`) {
			t.Fatalf("autoWebhook unexpected event: %+v", gotAuto[0])
		}

		gotCh := waitCount(chRec, 2, "channelWebhook")
		var msgCount, statusCount int
		for _, ev := range gotCh {
			if ev.Type == "message.created" {
				msgCount++
			}
			if ev.Type == event.ChannelStatus {
				statusCount++
			}
		}
		if msgCount != 1 || statusCount != 1 {
			t.Fatalf("channelWebhook counts msg=%d status=%d, want 1/1 (%+v)", msgCount, statusCount, gotCh)
		}

		gotStar := waitCount(starRec, 6, "starWebhook")
		for _, ev := range gotStar {
			if ev.Type == event.EventOutcomeUpdated || ev.Type == event.PluginViewEvent || strings.Contains(string(ev.Data), `"secret"`) || strings.Contains(string(ev.Data), `"no-session"`) {
				t.Fatalf("wildcard * webhook leaked excluded or sessionless message event: %+v", ev)
			}
		}
	})
}

func TestWebhookSlowTargetIsolationAndDropAck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "wh-iso-ch")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		var fastMu sync.Mutex
		fastIDs := make(map[string]struct{}, 1200)
		var fastCount atomic.Int64
		fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("webhook-id")
			fastMu.Lock()
			fastIDs[id] = struct{}{}
			fastMu.Unlock()
			fastCount.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer fastSrv.Close()

		unblockSlow := make(chan struct{})
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-unblockSlow:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer func() {
			close(unblockSlow)
			slowSrv.Close()
		}()

		s := New(store, hub)
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		evs := []string{"rpa.*"}
		fastWH, err := s.SaveWebhook(ctx, "", model.WebhookChanges{Name: new("Fast"), URL: &fastSrv.URL, Events: &evs})
		if err != nil {
			t.Fatal(err)
		}
		slowWH, err := s.SaveWebhook(ctx, "", model.WebhookChanges{Name: new("Slow"), URL: &slowSrv.URL, Events: &evs})
		if err != nil {
			t.Fatal(err)
		}

		burstStart := time.Now()
		for batch := range 3 {
			items := make([]model.EventBatchItem, 200)
			for i := range 200 {
				items[i] = model.EventBatchItem{
					Event: event.Event{
						ChannelID: string(ch.ID),
						Type:      "rpa.tick",
						Data:      jsontext.Value(`{"n":` + strconv.Itoa(batch*200+i) + `}`),
						Time:      time.Now(),
					},
				}
			}
			if _, err := hub.PublishBatch(ctx, items); err != nil {
				t.Fatal(err)
			}
		}
		burstElapsed := time.Since(burstStart)

		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && fastCount.Load() < 600 {
			time.Sleep(20 * time.Millisecond)
		}
		fastMu.Lock()
		distinct600 := len(fastIDs)
		fastMu.Unlock()
		if got := fastCount.Load(); got != 600 || distinct600 != 600 {
			t.Fatalf("unpaced 3x200 burst: fast target received %d (%d distinct) / 600 in burst=%v", got, distinct600, burstElapsed)
		}
		fastDrops, err := s.Drops(ctx, fastWH.ID)
		if err != nil || len(fastDrops) != 0 {
			t.Fatalf("fast target had unexpected drops after 3x200 burst: %+v (err=%v)", fastDrops, err)
		}

		for batch := range 3 {
			items := make([]model.EventBatchItem, 200)
			for i := range 200 {
				items[i] = model.EventBatchItem{
					Event: event.Event{
						ChannelID: string(ch.ID),
						Type:      "rpa.tick",
						Data:      jsontext.Value(`{"n":` + strconv.Itoa(600+batch*200+i) + `}`),
						Time:      time.Now(),
					},
				}
			}
			if _, err := hub.PublishBatch(ctx, items); err != nil {
				t.Fatal(err)
			}
		}
		deadline = time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && fastCount.Load() < 1200 {
			time.Sleep(20 * time.Millisecond)
		}
		fastMu.Lock()
		distinct1200 := len(fastIDs)
		fastMu.Unlock()
		if got := fastCount.Load(); got != 1200 || distinct1200 != 1200 {
			t.Fatalf("second unpaced 3x200 burst: fast target received %d (%d distinct) / 1200", got, distinct1200)
		}
		fastDrops, err = s.Drops(ctx, fastWH.ID)
		if err != nil || len(fastDrops) != 0 {
			t.Fatalf("fast target had unexpected drops after 1200 events: %+v (err=%v)", fastDrops, err)
		}

		// Slow target must have recorded exact drops (1200 - 4 in-flight - 1024 queued = 172) in webhook_drops.
		var slowDrops []model.WebhookDrop
		dropDeadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(dropDeadline) {
			slowDrops, err = s.Drops(ctx, slowWH.ID)
			if err == nil && len(slowDrops) > 0 && slowDrops[0].Dropped >= 172 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(slowDrops) == 0 || slowDrops[0].Dropped < 172 {
			t.Fatalf("expected slow target drops >= 172, got %+v (err=%v)", slowDrops, err)
		}
		t.Logf("unpaced 3x200 burst=%v, fast=%d/1200 distinct (0 drops), slowDrops=%d", burstElapsed, distinct1200, slowDrops[0].Dropped)
		firstDrop := slowDrops[0]

		ackedBefore, err := s.AckDrops(ctx, slowWH.ID, firstDrop.EndedAt.Add(-time.Second))
		if err != nil || ackedBefore != 0 {
			t.Fatalf("AckDrops(before endedAt) = %d, err=%v, want 0", ackedBefore, err)
		}

		acked, err := s.AckDrops(ctx, slowWH.ID, firstDrop.EndedAt)
		if err != nil || acked != 1 {
			t.Fatalf("AckDrops(endedAt) = %d, err=%v, want 1", acked, err)
		}
		ackedAgain, err := s.AckDrops(ctx, slowWH.ID, firstDrop.EndedAt)
		if err != nil || ackedAgain != 0 {
			t.Fatalf("AckDrops repeat = %d, err=%v, want 0", ackedAgain, err)
		}

		if err := store.RecordWebhookDrop(ctx, slowWH.ID, firstDrop.EndedAt.Add(time.Second), 5); err != nil {
			t.Fatal(err)
		}
		allDrops, err := s.Drops(ctx, slowWH.ID)
		if err != nil || len(allDrops) != 2 {
			t.Fatalf("expected 2 separate drop rows (1 acked + 1 new unacked), got %+v (err=%v)", allDrops, err)
		}
		if allDrops[0].AcknowledgedAt != nil || allDrops[0].Dropped != 5 {
			t.Fatalf("newest drop row should be unacked with dropped=5, got %+v", allDrops[0])
		}
		if allDrops[1].AcknowledgedAt == nil {
			t.Fatalf("older drop row should remain acknowledged, got %+v", allDrops[1])
		}
	})
}

func TestWebhookTestRedeliverAndDisableConflict(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var lastWebhookID atomic.Value
		var status atomic.Int32
		status.Store(500)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lastWebhookID.Store(r.Header.Get("webhook-id"))
			w.WriteHeader(int(status.Load()))
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		outcomeSub, err := hub.Subscribe(event.EventOutcomeUpdated, "test-outcome")
		if err != nil {
			t.Fatal(err)
		}
		defer outcomeSub.Stop()

		s := New(store, hub)
		evs := []string{"slack.*"}
		wh, err := s.SaveWebhook(ctx, "", model.WebhookChanges{Name: new("Test WH"), URL: &srv.URL, Events: &evs})
		if err != nil {
			t.Fatal(err)
		}

		testCall, err := s.TestWebhook(ctx, wh.ID)
		if err != nil {
			t.Fatal(err)
		}
		if testCall.Status != "failed" || testCall.StatusCode != 500 || testCall.EventType != "webhook.test" {
			t.Fatalf("TestWebhook call = %+v", testCall)
		}

		durEv := event.Event{ID: "evt_durable_01", Durable: true, ChannelID: "ch_1", Type: "slack.alert", Time: time.Now(), Data: jsontext.Value(`{"k":"v"}`)}
		body, _ := marshalWebhookBody(durEv)
		firstCall, err := s.deliverOnce(ctx, wh, durEv, body, 1)
		if err != nil {
			t.Fatal(err)
		}
		if !firstCall.EventDurable {
			t.Fatalf("expected EventDurable=true on durable delivery")
		}
		select {
		case got := <-outcomeSub.Events():
			if !strings.Contains(string(got.Data), durEv.ID) {
				t.Fatalf("unexpected outcome_updated payload: %s", got.Data)
			}
		case <-time.After(time.Second):
			t.Fatal("missing event.outcome_updated after durable webhook delivery")
		}

		linkEv := event.Event{ID: "evt_link_nondur_01", Durable: false, ChannelID: "ch_1", Type: "slack.alert", Time: time.Now(), Data: jsontext.Value(`{"k":"remote"}`)}
		linkBody, _ := marshalWebhookBody(linkEv)
		linkCall, err := s.deliverOnce(ctx, wh, linkEv, linkBody, 1)
		if err != nil {
			t.Fatal(err)
		}
		if linkCall.EventDurable {
			t.Fatalf("expected EventDurable=false on non-durable link delivery")
		}
		select {
		case got := <-outcomeSub.Events():
			t.Fatalf("non-durable delivery must not emit event.outcome_updated, got %s", got.Data)
		case <-time.After(100 * time.Millisecond):
		}

		status.Store(200)
		redeliv, err := s.RedeliverCall(ctx, wh.ID, firstCall.ID)
		if err != nil {
			t.Fatal(err)
		}
		if redeliv.Status != "succeeded" || redeliv.AttemptNo != 2 || redeliv.EventID != durEv.ID || redeliv.ID == firstCall.ID {
			t.Fatalf("unexpected redeliver call: %+v", redeliv)
		}
		if gotID, _ := lastWebhookID.Load().(string); gotID != durEv.ID {
			t.Fatalf("redeliver webhook-id = %q, want original %q", gotID, durEv.ID)
		}

		if _, err := s.SaveWebhook(ctx, wh.ID, model.WebhookChanges{Status: new("disabled")}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RedeliverCall(ctx, wh.ID, firstCall.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("RedeliverCall(disabled) = %v, want ErrConflict (409)", err)
		}

		if err := s.DeleteWebhook(ctx, wh.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RedeliverCall(ctx, wh.ID, firstCall.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("RedeliverCall(deleted) = %v, want ErrConflict (409)", err)
		}
	})
}

func TestWebhookExcludesMorningChat(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		received := make(chan string, 8)
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			received <- string(raw)
		}))
		defer receiver.Close()
		s := New(store, hub)
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		names := []string{"message.created"}
		if _, err := s.SaveWebhook(t.Context(), "", model.WebhookChanges{URL: &receiver.URL, Events: &names}); err != nil {
			t.Fatal(err)
		}
		publish := func(chat, content string) {
			t.Helper()
			ev := event.Event{Type: "message.created", ChatSessionID: chat, Data: jsontext.Value(`{"sessionID":"room","content":"` + content + `"}`)}
			if chat == "" {
				ev.ChannelID = string(base.NewChannelID())
			}
			if _, err := hub.Publish(t.Context(), ev); err != nil {
				t.Fatal(err)
			}
		}
		read := func() string {
			t.Helper()
			select {
			case raw := <-received:
				return raw
			case <-time.After(time.Second):
				t.Fatal("webhook did not receive positive control")
				return ""
			}
		}
		publish("", "before")
		if raw := read(); !strings.Contains(raw, `"before"`) {
			t.Fatal(raw)
		}
		publish("private-session", "private-chat")
		publish("", "after")
		if raw := read(); !strings.Contains(raw, `"after"`) {
			t.Fatalf("webhook received chat: %s", raw)
		}
		s.Close()
		select {
		case raw := <-received:
			t.Fatalf("extra webhook delivery: %s", raw)
		default:
		}
	})
}

func TestWebhookDoesNotReplayHTTP2Reset(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var mu sync.Mutex
		var ledger []string
		address, client := testutil.HTTP2RefusedAfterBody(t, func(body []byte) {
			mu.Lock()
			defer mu.Unlock()
			ledger = append(ledger, string(body))
		})
		s := New(store, nil)
		s.client = client
		row := model.Webhook{ID: base.NewWebhookID(), URL: address, Secret: "whsec_" + base64.StdEncoding.EncodeToString([]byte("12345678901234567890123456789012"))}
		const body = `{"id":"evt_h2_01","channelID":"source","type":"custom.event","data":{}}`
		if _, err := s.deliverOnce(t.Context(), row, event.Event{ID: "evt_h2_01", ChannelID: "source", Type: "custom.event"}, []byte(body), 1); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := slices.Clone(ledger)
		mu.Unlock()
		if !slices.Equal(got, []string{body}) {
			t.Fatalf("effect ledger = %q, want exactly one webhook", got)
		}
		calls, err := s.Calls(t.Context(), row.ID, "", "", "", 100)
		if err != nil || len(calls) != 1 || calls[0].Status != "failed" || calls[0].Error == "" {
			t.Fatalf("lost uncertain delivery record: %+v, %v", calls, err)
		}
	})
}

// TestWebhookConfigChangeAndDisableDiscardQueuedAndCapConcurrency verifies M3:
//  1. Updating URL + channel scope while 4 requests are blocked at X and a 5th (channel A) is queued
//     discards the queued A job so Y NEVER receives A.
//  2. Disabling and rapidly re-enabling (and deleting) never starts discarded queued items and never
//     exceeds targetWorkerConcurrency (4) in-flight requests for the same WebhookID.
func TestWebhookConfigChangeAndDisableDiscardQueuedAndCapConcurrency(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chA, err := store.EnsureChannel(ctx, "mock", "m3-ch-a")
		if err != nil {
			t.Fatal(err)
		}
		chB, err := store.EnsureChannel(ctx, "mock", "m3-ch-b")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		var (
			inFlight    atomic.Int32
			maxInFlight atomic.Int32
			xEntered    atomic.Int32
		)
		xBarrierReached := make(chan struct{})
		xRelease := make(chan struct{})
		trackConcurrency := func() func() {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			return func() { inFlight.Add(-1) }
		}

		srvX := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			done := trackConcurrency()
			defer done()
			if xEntered.Add(1) == 4 {
				close(xBarrierReached)
			}
			select {
			case <-xRelease:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srvX.Close()

		var yMu sync.Mutex
		var yReceived []webhookEnvelope
		srvY := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			done := trackConcurrency()
			defer done()
			body, _ := io.ReadAll(r.Body)
			var env webhookEnvelope
			_ = json.Unmarshal(body, &env)
			yMu.Lock()
			yReceived = append(yReceived, env)
			yMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srvY.Close()

		s := New(store, hub)
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		evs := []string{"rpa.*"}
		scopeA := model.WebhookScope{Channels: []model.SessionRules{{ChannelID: chA.ID}}}
		wh, err := s.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("M3 Target"),
			URL:    &srvX.URL,
			Events: &evs,
			Scope:  &scopeA,
		})
		if err != nil {
			t.Fatal(err)
		}

		for i := range 4 {
			_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chA.ID), Type: "rpa.a", Data: jsontext.Value(`{"n":` + strconv.Itoa(i) + `}`), Time: time.Now()})
		}
		select {
		case <-xBarrierReached:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for 4 in-flight requests on X (got %d)", xEntered.Load())
		}
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chA.ID), Type: "rpa.a", Data: jsontext.Value(`{"n":4,"queued":true}`), Time: time.Now()})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chA.ID), Type: "rpa.a", Data: jsontext.Value(`{"n":5,"queued":true}`), Time: time.Now()})
		time.Sleep(80 * time.Millisecond)

		scopeB := model.WebhookScope{Channels: []model.SessionRules{{ChannelID: chB.ID}}}
		if _, err := s.SaveWebhook(ctx, wh.ID, model.WebhookChanges{URL: &srvY.URL, Scope: &scopeB}); err != nil {
			t.Fatal(err)
		}

		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chB.ID), Type: "rpa.b", Data: jsontext.Value(`{"n":100}`), Time: time.Now()})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chB.ID), Type: "rpa.b", Data: jsontext.Value(`{"n":101}`), Time: time.Now()})
		time.Sleep(80 * time.Millisecond)
		if gotMax := maxInFlight.Load(); gotMax > 4 {
			t.Fatalf("concurrency exceeded 4 while X still blocked: maxInFlight=%d", gotMax)
		}

		close(xRelease)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			yMu.Lock()
			n := len(yReceived)
			yMu.Unlock()
			if n >= 2 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)

		yMu.Lock()
		gotY := slices.Clone(yReceived)
		yMu.Unlock()
		if len(gotY) != 2 {
			t.Fatalf("Y received %d events, want 2 (only chB): %+v", len(gotY), gotY)
		}
		for _, env := range gotY {
			if env.ChannelID != string(chB.ID) || env.Type != "rpa.b" {
				t.Fatalf("Y received stale chA event: %+v", env)
			}
		}
		if gotX := xEntered.Load(); gotX != 4 {
			t.Fatalf("X received %d requests, want exactly 4 (queued 5th/6th must be discarded)", gotX)
		}
		if gotMax := maxInFlight.Load(); gotMax > 4 {
			t.Fatalf("maxInFlight across URL/scope switch = %d, want <= 4", gotMax)
		}

		// Part 2: Disable -> rapid Re-enable while 4 requests are blocked at Z must discard queued jobs and keep concurrency <= 4.
		var (
			zInFlight    atomic.Int32
			zMaxInFlight atomic.Int32
			zCount       atomic.Int32
		)
		zBarrierReached := make(chan struct{})
		zRelease := make(chan struct{})
		srvZ := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cur := zInFlight.Add(1)
			for {
				prev := zMaxInFlight.Load()
				if cur <= prev || zMaxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer zInFlight.Add(-1)
			n := zCount.Add(1)
			if n == 4 {
				close(zBarrierReached)
			}
			if n <= 4 {
				select {
				case <-zRelease:
				case <-r.Context().Done():
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srvZ.Close()

		if _, err := s.SaveWebhook(ctx, wh.ID, model.WebhookChanges{URL: &srvZ.URL}); err != nil {
			t.Fatal(err)
		}
		for i := range 4 {
			_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chB.ID), Type: "rpa.z", Data: jsontext.Value(`{"phase":"pre","n":` + strconv.Itoa(i) + `}`), Time: time.Now()})
		}
		select {
		case <-zBarrierReached:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for 4 in-flight requests on Z")
		}
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chB.ID), Type: "rpa.z", Data: jsontext.Value(`{"phase":"dropped1"}`), Time: time.Now()})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chB.ID), Type: "rpa.z", Data: jsontext.Value(`{"phase":"dropped2"}`), Time: time.Now()})
		time.Sleep(80 * time.Millisecond)

		if _, err := s.SaveWebhook(ctx, wh.ID, model.WebhookChanges{Status: new("disabled")}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveWebhook(ctx, wh.ID, model.WebhookChanges{Status: new("enabled")}); err != nil {
			t.Fatal(err)
		}
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chB.ID), Type: "rpa.z", Data: jsontext.Value(`{"phase":"post1"}`), Time: time.Now()})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(chB.ID), Type: "rpa.z", Data: jsontext.Value(`{"phase":"post2"}`), Time: time.Now()})
		time.Sleep(80 * time.Millisecond)
		if gotMax := zMaxInFlight.Load(); gotMax > 4 {
			t.Fatalf("rapid disable/reenable broke concurrency cap: max=%d", gotMax)
		}
		close(zRelease)
		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && zCount.Load() < 6 {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		if got := zCount.Load(); got != 6 {
			t.Fatalf("Z received %d requests, want exactly 6 (4 initial + 2 post-reenable; 2 pre-disable queued must be discarded)", got)
		}
		if gotMax := zMaxInFlight.Load(); gotMax > 4 {
			t.Fatalf("Z maxInFlight = %d, want <= 4", gotMax)
		}
	})
}

// TestWebhookPostCommitRouteRefreshSurvivesCancelAndReloadFailure verifies M4:
// After DB commit, neither a canceled caller context nor a transient reload DB read error
// may allow a deleted or updated target to keep receiving stale events.
func TestWebhookPostCommitRouteRefreshSurvivesCancelAndReloadFailure(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "m4-ch")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		var oldHits, newHits atomic.Int32
		oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			oldHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer oldSrv.Close()
		newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			newHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer newSrv.Close()

		s := New(store, hub)
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		evs := []string{"rpa.*"}
		wh, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &oldSrv.URL, Events: &evs})
		if err != nil {
			t.Fatal(err)
		}

		s.mu.Lock()
		s.loadEnabledOverride = func(context.Context) ([]model.Webhook, error) {
			return nil, errors.ErrUnavailable.New("transient reload read failure")
		}
		s.mu.Unlock()

		if _, err := s.SaveWebhook(ctx, wh.ID, model.WebhookChanges{URL: &newSrv.URL}); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		dirtyAfterSave := s.routesDirty
		s.mu.Unlock()
		if !dirtyAfterSave {
			t.Fatalf("expected routesDirty=true after fallback apply")
		}

		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: "rpa.m4", Data: jsontext.Value(`{"step":1}`), Time: time.Now()})
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && newHits.Load() < 1 {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(80 * time.Millisecond)
		if newHits.Load() != 1 || oldHits.Load() != 0 {
			t.Fatalf("after fallback URL update: oldHits=%d newHits=%d, want 0/1", oldHits.Load(), newHits.Load())
		}

		reqCtx, reqCancel := context.WithCancel(ctx)
		s.mu.Lock()
		s.loadEnabledOverride = func(reloadCtx context.Context) ([]model.Webhook, error) {
			reqCancel()
			if reloadCtx.Err() != nil {
				t.Errorf("reloadCtx inherited caller cancellation: %v", reloadCtx.Err())
			}
			return nil, errors.ErrUnavailable.New("transient delete reload failure")
		}
		s.mu.Unlock()

		if err := s.DeleteWebhook(reqCtx, wh.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Webhook(ctx, wh.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected deleted webhook not found in DB, got %v", err)
		}

		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: "rpa.m4", Data: jsontext.Value(`{"step":2}`), Time: time.Now()})
		time.Sleep(150 * time.Millisecond)
		if newHits.Load() != 1 || oldHits.Load() != 0 {
			t.Fatalf("deleted webhook still received event: oldHits=%d newHits=%d, want 0/1", oldHits.Load(), newHits.Load())
		}

		s.mu.Lock()
		s.loadEnabledOverride = nil
		if err := s.reloadRoutesLocked(ctx); err != nil {
			s.mu.Unlock()
			t.Fatal(err)
		}
		stillDirty := s.routesDirty
		s.mu.Unlock()
		if stillDirty {
			t.Fatalf("expected routesDirty=false after healthy reload")
		}
	})
}

// TestWebhookChannelScopeMissingSessionAndMalformedSiblingFields verifies M5:
//   - message.* without sessionID is never delivered even when scope.channels is nil (wildcard *).
//   - Channel-domain routing parses ONLY sessionID so {"botID":17,"sessionID":"room-B"} is properly
//     constrained by sessionID="room-B" and never falls back to channel-level matching.
func TestWebhookChannelScopeMissingSessionAndMalformedSiblingFields(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "m5-ch")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		type rec struct {
			mu     sync.Mutex
			events []webhookEnvelope
		}
		makeRec := func() (*httptest.Server, *rec) {
			r := &rec{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				raw, _ := io.ReadAll(req.Body)
				var env webhookEnvelope
				_ = json.Unmarshal(raw, &env)
				r.mu.Lock()
				r.events = append(r.events, env)
				r.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(srv.Close)
			return srv, r
		}

		starSrv, starRec := makeRec()
		roomASrv, roomARec := makeRec()

		s := New(store, hub)
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		allEvs := []string{"*"}
		if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &starSrv.URL, Events: &allEvs}); err != nil {
			t.Fatal(err)
		}
		roomAScope := model.WebhookScope{Channels: []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"room-A"}}}}
		if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &roomASrv.URL, Events: &allEvs, Scope: &roomAScope}); err != nil {
			t.Fatal(err)
		}

		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: "message.updated", Data: jsontext.Value(`{"content":"edited"}`), Time: time.Now()})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: "rpa.custom", Data: jsontext.Value(`{"botID":17,"sessionID":"room-B"}`), Time: time.Now()})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: "rpa.custom", Data: jsontext.Value(`{"botID":17,"sessionID":"room-A"}`), Time: time.Now()})
		_, _ = hub.Publish(ctx, event.Event{ChannelID: string(ch.ID), Type: event.ChannelStatus, Data: jsontext.Value(`{"online":true}`), Time: time.Now()})

		waitN := func(r *rec, want int, label string) []webhookEnvelope {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				r.mu.Lock()
				n := len(r.events)
				r.mu.Unlock()
				if n >= want {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond)
			r.mu.Lock()
			defer r.mu.Unlock()
			if len(r.events) != want {
				t.Fatalf("%s received %d events, want %d: %+v", label, len(r.events), want, r.events)
			}
			return slices.Clone(r.events)
		}

		gotStar := waitN(starRec, 3, "starWebhook")
		for _, env := range gotStar {
			if env.Type == "message.updated" {
				t.Fatalf("starWebhook leaked sessionless message.updated: %+v", env)
			}
		}
		gotRoomA := waitN(roomARec, 2, "roomAWebhook")
		for _, env := range gotRoomA {
			if strings.Contains(string(env.Data), `"room-B"`) || env.Type == "message.updated" {
				t.Fatalf("roomAWebhook leaked wrong-session or sessionless event: %+v", env)
			}
		}
	})
}

// TestWebhookConcurrentRedeliverStrictAttemptNumbers verifies M10:
// Concurrent RedeliverCall invocations for the same (webhookID, eventID) must receive strictly
// distinct sequential attempt_no [1, 2, 3] and reuse the original webhook-id header.
func TestWebhookConcurrentRedeliverStrictAttemptNumbers(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var (
			reqCount  atomic.Int32
			seenIDsMu sync.Mutex
			seenIDs   []string
		)
		redeliverEntered := make(chan struct{})
		redeliverRelease := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenIDsMu.Lock()
			seenIDs = append(seenIDs, r.Header.Get("webhook-id"))
			seenIDsMu.Unlock()
			n := reqCount.Add(1)
			if n == 2 || n == 3 {
				if n == 3 {
					close(redeliverEntered)
				}
				select {
				case <-redeliverRelease:
				case <-r.Context().Done():
				}
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		s := New(store, nil)
		evs := []string{"rpa.*"}
		wh, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &srv.URL, Events: &evs})
		if err != nil {
			t.Fatal(err)
		}

		origEv := event.Event{ID: "evt_m10_orig", Durable: true, ChannelID: "ch_1", Type: "rpa.tick", Time: time.Now(), Data: jsontext.Value(`{"ok":true}`)}
		body, _ := marshalWebhookBody(origEv)
		first, err := s.deliverOnce(ctx, wh, origEv, body, 1)
		if err != nil || first.AttemptNo != 1 {
			t.Fatalf("initial delivery = %+v, err=%v", first, err)
		}

		type res struct {
			call model.WebhookCall
			err  error
		}
		ch := make(chan res, 2)
		for range 2 {
			go func() {
				c, rErr := s.RedeliverCall(ctx, wh.ID, first.ID)
				ch <- res{call: c, err: rErr}
			}()
		}
		select {
		case <-redeliverEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("both concurrent redeliveries did not reach receiver in parallel")
		}
		close(redeliverRelease)

		for range 2 {
			r := <-ch
			if r.err != nil {
				t.Fatalf("concurrent RedeliverCall failed: %v", r.err)
			}
		}

		calls, err := store.WebhookCallsByEventIDs(ctx, []string{origEv.ID})
		if err != nil || len(calls) != 3 {
			t.Fatalf("calls = %+v (err=%v), want 3", calls, err)
		}
		attempts := make([]int64, len(calls))
		for i, c := range calls {
			attempts[i] = c.AttemptNo
		}
		slices.Sort(attempts)
		if !slices.Equal(attempts, []int64{1, 2, 3}) {
			t.Fatalf("attempt_no = %v, want strictly [1, 2, 3]", attempts)
		}
		seenIDsMu.Lock()
		gotIDs := slices.Clone(seenIDs)
		seenIDsMu.Unlock()
		if len(gotIDs) != 3 || gotIDs[0] != origEv.ID || gotIDs[1] != origEv.ID || gotIDs[2] != origEv.ID {
			t.Fatalf("webhook-id headers = %v, want all %q", gotIDs, origEv.ID)
		}
	})
}

// TestRedeliverCallStripsLegacyPluginChangedSourceSessionID verifies M1:
// RedeliverCall strips internal sourceSessionID from historical plugin.changed rows before signing, sending, and persisting.
func TestRedeliverCallStripsLegacyPluginChangedSourceSessionID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var (
			gotBody []byte
			gotID   string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotID = r.Header.Get("webhook-id")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		s := New(store, nil)
		evs := []string{"plugin.*"}
		wh, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &srv.URL, Events: &evs})
		if err != nil {
			t.Fatal(err)
		}

		legacyJSON, err := sqltype.ParseJSON([]byte(`{"id":"evt_legacy_plugin_1","type":"plugin.changed","time":"2026-12-25T08:00:00Z","data":{"name":"demo","sourceSessionID":"chat_synthetic_secret"}}`))
		if err != nil {
			t.Fatal(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		legacyRow := model.WebhookCall{
			ID:         base.NewWebhookCallID(),
			WebhookID:  wh.ID,
			EventID:    "evt_legacy_plugin_1",
			EventType:  event.PluginChanged,
			AttemptNo:  1,
			URL:        srv.URL,
			Status:     "failed",
			StatusCode: 500,
			Event:      legacyJSON,
			StartedAt:  now,
			FinishedAt: now,
		}
		if err := store.SaveWebhookCall(ctx, &legacyRow); err != nil {
			t.Fatal(err)
		}

		redelivered, err := s.RedeliverCall(ctx, wh.ID, legacyRow.ID)
		if err != nil {
			t.Fatalf("RedeliverCall: %v", err)
		}
		if redelivered.EventID != legacyRow.EventID || redelivered.AttemptNo != 2 || redelivered.Status != "succeeded" {
			t.Fatalf("redelivered = %+v, want eventID=%s attempt=2 succeeded", redelivered, legacyRow.EventID)
		}
		if gotID != legacyRow.EventID {
			t.Fatalf("webhook-id = %q, want %q", gotID, legacyRow.EventID)
		}
		if strings.Contains(string(gotBody), "sourceSessionID") || strings.Contains(string(gotBody), "chat_synthetic_secret") {
			t.Fatalf("redelivered HTTP body leaked sourceSessionID: %s", gotBody)
		}
		if !strings.Contains(string(gotBody), `"demo"`) || !strings.Contains(string(gotBody), legacyRow.EventID) {
			t.Fatalf("redelivered HTTP body missing plugin name or event id: %s", gotBody)
		}
		savedBody := string(redelivered.Event.Bytes())
		if strings.Contains(savedBody, "sourceSessionID") || strings.Contains(savedBody, "chat_synthetic_secret") {
			t.Fatalf("persisted redelivered webhook_calls row leaked sourceSessionID: %s", savedBody)
		}
		if !strings.Contains(savedBody, `"demo"`) {
			t.Fatalf("persisted redelivered webhook_calls row missing plugin name: %s", savedBody)
		}
	})
}

// TestWebhookDotClassPatternsAndScopeValidation verifies Deliverable 0:
// [.] and \. patterns enforce closed-prefix rejection and domain-scoped validation identically to literal dots.
func TestWebhookDotClassPatternsAndScopeValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "dot-class-ch")
		if err != nil {
			t.Fatal(err)
		}
		s := New(store, nil)
		dummyURL := "http://127.0.0.1:1/wh"

		rejected := []struct {
			name   string
			events []string
			scope  *model.WebhookScope
		}{
			{"message[.]delet*", []string{"message[.]delet*"}, nil},
			{"subsession[.]create*", []string{"subsession[.]create*"}, nil},
			{"run[.]* with channel scope", []string{"run[.]*"}, &model.WebhookScope{Channels: []model.SessionRules{{ChannelID: ch.ID}}}},
		}
		for _, tc := range rejected {
			evs := tc.events
			if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &dummyURL, Events: &evs, Scope: tc.scope}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s: err = %v, want ErrInvalidArgument", tc.name, err)
			}
		}

		allowedEvents := []string{"message[.]*"}
		if _, err := s.SaveWebhook(ctx, "", model.WebhookChanges{URL: &dummyURL, Events: &allowedEvents}); err != nil {
			t.Fatalf("message[.]* should be accepted, got %v", err)
		}
	})
}
