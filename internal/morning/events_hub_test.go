package morning_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	apikeyservice "github.com/vibeidle/morning/internal/morning/service/apikey"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	pipelineservice "github.com/vibeidle/morning/internal/morning/service/pipeline"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/xlog"
)

type stubHubAccounts struct{}

func (stubHubAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	return &auth.Principal{Subject: subject, Kind: auth.LocalAdmin, Admin: true, AllChannels: true}, nil
}

type adminPassAccounts struct{}

func (adminPassAccounts) Login(context.Context, string) (string, *auth.Principal, error) {
	return "", nil, nil
}
func (adminPassAccounts) RenewSession(auth.Session) (string, error) { return "", nil }

type stubJWT struct{}

func (stubJWT) Verify(string) (*auth.Claims, error)  { return nil, nil }
func (stubJWT) SetCookie(*gin.Context, string) error { return nil }
func (stubJWT) ClearCookie(*gin.Context) error       { return nil }

type adminPassAuth struct {
	nonAdmin bool
}

func (adminPassAuth) CookieName() string              { return "morning_session" }
func (adminPassAuth) CheckOrigin(*http.Request) error { return nil }
func (a adminPassAuth) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := &auth.Principal{
			Subject:     auth.LocalAdmin,
			Kind:        auth.LocalAdmin,
			Admin:       !a.nonAdmin,
			AllChannels: true,
		}
		if a.nonAdmin {
			p.Subject = "key_nonadmin"
			p.Kind = "api_key"
		}
		c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
		c.Next()
	}
}
func (a adminPassAuth) Revalidate(*http.Request) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: !a.nonAdmin, AllChannels: true}, nil
}
func (a adminPassAuth) VerifyBearer(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: !a.nonAdmin, AllChannels: true}, nil
}

func defaultTestHTTPConfig() baseconf.HTTPConfig {
	return baseconf.HTTPConfig{
		Addr:                     "127.0.0.1:0",
		ReadHeaderTimeoutSeconds: 5,
		ReadTimeoutSeconds:       15,
		WriteTimeoutSeconds:      15,
		IdleTimeoutSeconds:       30,
		ShutdownTimeoutSeconds:   5,
		MaxHeaderBytes:           1 << 20,
	}
}

func testLoggers() *xlog.Loggers {
	return &xlog.Loggers{Service: zerolog.Nop()}
}

func TestEventsHubEndpointsEndToEnd(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "slack", "hub-ch")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		pipe := pipelineservice.New(store, hub)
		tasks := taskservice.New(store, stubHubAccounts{}, nil, nil, nil, nil, 0)

		emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
		act, _ := sqltype.EncodeJSON(model.BoundAutomationAction{Kind: "script", Code: "export default () => ({})"})
		now := sqltype.NormalizeTime(time.Now().UTC())

		rule1 := &model.Automation{
			ID: base.NewTaskID(), Name: "Slack Watcher", Trigger: "event", Enabled: true, Subject: auth.LocalAdmin,
			Events: sqltype.StringList{"slack.*"}, SessionRules: emptyArr, MessageFilters: emptyArr, Action: act,
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		}
		rule2 := &model.Automation{
			ID: base.NewTaskID(), Name: "Disabled Rule", Trigger: "event", Enabled: false, Subject: auth.LocalAdmin,
			Events: sqltype.StringList{"slack.alert"}, SessionRules: emptyArr, MessageFilters: emptyArr, Action: act,
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(time.Hour),
		}
		if err := store.CreateAutomation(ctx, rule1); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAutomation(ctx, rule2); err != nil {
			t.Fatal(err)
		}
		whEvs := []string{"slack.*"}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("Slack Hook"),
			URL:    new("http://127.0.0.1:1/wh"),
			Events: &whEvs,
		})
		if err != nil {
			t.Fatal(err)
		}

		evData, _ := sqltype.ParseJSON([]byte(`{"sessionID":"s1","k":"v"}`))
		ev1 := &model.EventLog{ChannelID: ch.ID, Type: "slack.alert", SessionID: "s1", Data: evData, Time: now.Add(-2 * time.Minute)}
		ev2 := &model.EventLog{ChannelID: ch.ID, Type: "slack.alert", SessionID: "s1", Data: evData, Time: now.Add(-1 * time.Minute)}
		ev3 := &model.EventLog{ChannelID: ch.ID, Type: "slack.sync", SessionID: "s1", Data: evData, Time: now}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{ev1, ev2, ev3}); err != nil {
			t.Fatal(err)
		}
		hub.RecordEventType("slack.alert")
		hub.RecordEventType("slack.sync")

		runID := base.NewRunID()
		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Slack Run", Subject: auth.LocalAdmin, MaxParallel: 1})
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID: runID, AutomationID: rule1.ID, Subject: auth.LocalAdmin, Lane: "automation:" + string(rule1.ID),
			OriginKind: model.RunOriginEvent, Title: "Slack Run", Config: cfgJSON,
		}, nil); err != nil {
			t.Fatal(err)
		}

		attempts1, _ := sqltype.EncodeJSON([]model.EventAttempt{})
		attempts2, _ := sqltype.EncodeJSON([]model.EventAttempt{{RunID: runID, StartedAt: now, Outcome: "succeeded"}})
		emptyObj, _ := sqltype.ParseJSON([]byte(`{}`))
		if _, _, _, err := store.AssignEventsBatch(ctx, 0, ev3.Sequence, []model.EventExecution{
			{Sequence: ev1.Sequence, AutomationID: rule1.ID, EventID: ev1.EventID, ChannelID: ch.ID, SessionID: "s1", Type: ev1.Type, Coalesce: "latest", Status: "coalesced", CoalescedToSeq: ev2.Sequence, Input: emptyObj, Attempts: attempts1},
			{Sequence: ev2.Sequence, AutomationID: rule1.ID, EventID: ev2.EventID, ChannelID: ch.ID, SessionID: "s1", Type: ev2.Type, Coalesce: "latest", Status: "succeeded", Input: emptyObj, Attempts: attempts2},
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.SaveWebhookCall(ctx, &model.WebhookCall{
			ID: base.NewWebhookCallID(), AttemptNo: 1, WebhookID: wh.ID, EventID: ev2.EventID, EventType: ev2.Type,
			URL: wh.URL, Event: evData, Status: "succeeded", StatusCode: 200, DurationMs: 12, StartedAt: now, FinishedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordWebhookDrop(ctx, wh.ID, ev3.AdmittedAt, 7); err != nil {
			t.Fatal(err)
		}

		nonDurBody, _ := sqltype.ParseJSON([]byte(`{"id":"evt_nondurable_1","type":"run.finished","time":"2026-12-25T00:00:00Z","data":{"runID":"` + string(runID) + `","status":"succeeded"}}`))
		if err := store.SaveWebhookCall(ctx, &model.WebhookCall{
			ID: base.NewWebhookCallID(), AttemptNo: 1, WebhookID: wh.ID, EventID: "evt_nondurable_1", EventType: event.RunFinished,
			URL: wh.URL, Event: nonDurBody, Status: "succeeded", StatusCode: 200, DurationMs: 5, StartedAt: now, FinishedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		svc := morning.NewEventsHubService(store, hub, tasks, pipe, nil)

		types, err := svc.EventTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var foundAlert, foundSync bool
		for _, tp := range types {
			if tp.Type == "slack.alert" && !tp.Builtin && tp.Domain == event.DomainChannel {
				foundAlert = true
			}
			if tp.Type == "slack.sync" && !tp.Builtin && tp.Durable {
				foundSync = true
			}
		}
		if !foundAlert || !foundSync {
			t.Fatalf("EventTypes missing discovered types: %+v", types)
		}
		hub.RecordEventType("rpa.brand_new")
		typesAfter, err := svc.EventTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(typesAfter, func(x model.EventTypeInfo) bool { return x.Type == "rpa.brand_new" }) {
			t.Fatalf("newly recorded type rpa.brand_new not visible immediately before cache TTL")
		}

		actedPage, err := svc.ListEventLog(ctx, model.EventLogQuery{Types: []string{"slack.*"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(actedPage.Items) != 2 || actedPage.Items[0].EventID != ev2.EventID || actedPage.Items[1].EventID != ev1.EventID {
			t.Fatalf("actedPage = %+v", actedPage.Items)
		}
		if len(actedPage.Items[0].Automations) != 1 || actedPage.Items[0].Automations[0].Name != "Slack Watcher" || len(actedPage.Items[0].Webhooks) != 1 || actedPage.Items[0].Webhooks[0].StatusCode != 200 {
			t.Fatalf("ev2 enrichment = %+v", actedPage.Items[0])
		}
		emptyGlobPage, err := svc.ListEventLog(ctx, model.EventLogQuery{Types: []string{"nonexistent.*"}, Outcome: "any"})
		if err != nil || len(emptyGlobPage.Items) != 0 {
			t.Fatalf("nonexistent glob should short-circuit empty, got %+v (err=%v)", emptyGlobPage.Items, err)
		}

		anyPage, err := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any"})
		if err != nil || len(anyPage.Items) != 3 {
			t.Fatalf("anyPage = %d items (err=%v)", len(anyPage.Items), err)
		}
		if len(anyPage.Items[0].Webhooks) != 1 || !anyPage.Items[0].Webhooks[0].PossiblyDropped {
			t.Fatalf("ev3 should infer possiblyDropped webhook, got %+v", anyPage.Items[0].Webhooks)
		}

		d1, err := svc.GetEventDetail(ctx, ev1.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if d1.Evaluation != "recorded" || len(d1.Executions) != 1 || d1.Executions[0].FinalSequence != ev2.Sequence || d1.Executions[0].FinalRunID != runID {
			t.Fatalf("d1 detail = %+v", d1)
		}
		d3, err := svc.GetEventDetail(ctx, ev3.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if d3.Evaluation != "not_recorded" || len(d3.PossibleWebhookDrops) != 1 || d3.PossibleWebhookDrops[0].Dropped != 7 {
			t.Fatalf("d3 detail = %+v", d3)
		}
		dNonDur, err := svc.GetEventDetail(ctx, "evt_nondurable_1")
		if err != nil {
			t.Fatal(err)
		}
		if dNonDur.Evaluation != "non_durable" || dNonDur.SourceResource == nil || dNonDur.SourceResource.Kind != "run" || dNonDur.SourceResource.ID != string(runID) {
			t.Fatalf("non_durable detail = %+v", dNonDur)
		}

		var writes int
		cbName := "test:diagnose_zero_writes"
		countW := func(_ *gorm.DB) { writes++ }
		_ = h.Write().Callback().Create().Before("gorm:create").Register(cbName, countW)
		_ = h.Write().Callback().Update().Before("gorm:update").Register(cbName, countW)
		_ = h.Write().Callback().Delete().Before("gorm:delete").Register(cbName, countW)
		t.Cleanup(func() {
			_ = h.Write().Callback().Create().Remove(cbName)
			_ = h.Write().Callback().Update().Remove(cbName)
			_ = h.Write().Callback().Delete().Remove(cbName)
		})

		diag, err := svc.DiagnoseEvent(ctx, ev1.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if writes != 0 {
			t.Fatalf("DiagnoseEvent performed %d DB writes, want 0", writes)
		}
		if len(diag.Items) != 2 {
			t.Fatalf("DiagnoseEvent items = %+v, want 2", diag.Items)
		}
		var sawMatched, sawDisabledAfter bool
		for _, it := range diag.Items {
			if it.AutomationID == rule1.ID && it.Matched && it.Reason == "matched" && !it.RuleUpdatedAfterEvent {
				sawMatched = true
			}
			if it.AutomationID == rule2.ID && !it.Matched && it.Reason == "disabled" && it.RuleUpdatedAfterEvent {
				sawDisabledAfter = true
			}
		}
		if !sawMatched || !sawDisabledAfter {
			t.Fatalf("unexpected diagnose results: %+v", diag.Items)
		}

		health, err := svc.EventHealth(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if health.CoverageFrom == nil || health.Consumer.Lag != 0 || health.Drops.WebhookUnackedDrops != 7 || len(health.Channels) != 1 {
			t.Fatalf("unexpected health: %+v", health)
		}

		gin.SetMode(gin.TestMode)
		keys := apikeyservice.New(store)
		t.Cleanup(func() { _ = keys.Shutdown(context.Background()) })
		httpSvc, err := morninghttp.New(morninghttp.Deps{
			Config:    defaultTestHTTPConfig(),
			Logs:      testLoggers(),
			Auth:      adminPassAuth{},
			Accounts:  adminPassAccounts{},
			Keys:      keys,
			JWT:       stubJWT{},
			EventsHub: svc,
		})
		if err != nil {
			t.Fatal(err)
		}
		routes := []struct {
			method, path string
		}{
			{"GET", "/api/v1/events/types"},
			{"GET", "/api/v1/events/log?outcome=any&type=slack.*"},
			{"GET", "/api/v1/events/log/" + ev1.EventID},
			{"POST", "/api/v1/events/log/" + ev1.EventID + "/diagnose"},
			{"GET", "/api/v1/events/health"},
		}
		for _, tc := range routes {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			httpSvc.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s = %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"data"`) {
				t.Fatalf("%s %s missing data envelope: %s", tc.method, tc.path, rec.Body.String())
			}
		}

		nonAdminHTTP, err := morninghttp.New(morninghttp.Deps{
			Config:    defaultTestHTTPConfig(),
			Logs:      testLoggers(),
			Auth:      adminPassAuth{nonAdmin: true},
			Accounts:  adminPassAccounts{},
			Keys:      keys,
			JWT:       stubJWT{},
			EventsHub: svc,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range routes {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			nonAdminHTTP.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("non-admin %s %s = %d, want 403", tc.method, tc.path, rec.Code)
			}
		}
	})
}

// TestEventsHubMessagePrivacyAndListProjection verifies M1 and list column projection:
// - Echoing webhook receiver with unique synthetic content:
//   - GET /api/v1/events/log, GET /api/v1/events/log/:eventID (durable, pruned, and non-durable message.updated)
//     MUST NEVER contain the message content anywhere in the response (neither top-level data nor webhookCalls[].event/responseBody).
//   - Non-message events MUST retain data, webhookCalls[].event, and webhookCalls[].responseBody.
//   - GET /api/v1/webhooks/:webhookID/calls MUST still expose full event & responseBody.
//
// - Summary DB queries (EventExecutionSummariesBySequences, WebhookCallSummariesByEventIDs) MUST NOT load input/event/response_body.
func TestEventsHubMessagePrivacyAndListProjection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "mock", "m1-ch")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		echoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		}))
		defer echoSrv.Close()

		pipe := pipelineservice.New(store, hub)
		if err := pipe.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()

		evs := []string{"message.*", "rpa.*"}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("Echo Hook"),
			URL:    &echoSrv.URL,
			Events: &evs,
		})
		if err != nil {
			t.Fatal(err)
		}

		const secretDurable = "SYNTH_SECRET_DURABLE_MSG_9911"
		const secretPruned = "SYNTH_SECRET_PRUNED_MSG_9922"
		const secretUpdated = "SYNTH_SECRET_UPDATED_MSG_9933"
		const nonMsgPayload = "NON_MSG_PUBLIC_PAYLOAD_9944"
		now := sqltype.NormalizeTime(time.Now().UTC())

		evDur := &model.EventLog{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "room-1", MessageID: "m-dur", SenderID: "alice", Time: now}
		evPruned := &model.EventLog{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "room-1", MessageID: "m-pruned", SenderID: "alice", Time: now.Add(time.Second)}
		rpaData, _ := sqltype.ParseJSON([]byte(`{"sessionID":"room-1","note":"` + nonMsgPayload + `"}`))
		evRpa := &model.EventLog{ChannelID: ch.ID, Type: "rpa.tick", SessionID: "room-1", Data: rpaData, Time: now.Add(2 * time.Second)}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{evDur, evPruned, evRpa}); err != nil {
			t.Fatal(err)
		}

		saveEchoCall := func(eventID, evType string, durable bool, body string) {
			t.Helper()
			j, err := sqltype.ParseJSON([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SaveWebhookCall(ctx, &model.WebhookCall{
				ID:           base.NewWebhookCallID(),
				AttemptNo:    1,
				WebhookID:    wh.ID,
				EventID:      eventID,
				EventType:    evType,
				EventDurable: durable,
				URL:          wh.URL,
				Event:        j,
				Status:       "succeeded",
				StatusCode:   200,
				ResponseBody: body,
				DurationMs:   7,
				StartedAt:    now,
				FinishedAt:   now,
			}); err != nil {
				t.Fatal(err)
			}
		}
		saveEchoCall(evDur.EventID, model.MessageCreated, true, `{"id":"`+evDur.EventID+`","channelID":"`+string(ch.ID)+`","type":"message.created","data":{"sessionID":"room-1","content":"`+secretDurable+`"}}`)
		saveEchoCall(evPruned.EventID, model.MessageCreated, true, `{"id":"`+evPruned.EventID+`","channelID":"`+string(ch.ID)+`","type":"message.created","data":{"sessionID":"room-1","content":"`+secretPruned+`"}}`)
		const updatedEventID = "evt_msg_updated_m1"
		saveEchoCall(updatedEventID, "message.updated", false, `{"id":"`+updatedEventID+`","channelID":"`+string(ch.ID)+`","type":"message.updated","time":"2026-12-25T00:00:00Z","data":{"sessionID":"room-1","content":"`+secretUpdated+`"}}`)
		saveEchoCall(evRpa.EventID, "rpa.tick", true, `{"id":"`+evRpa.EventID+`","channelID":"`+string(ch.ID)+`","type":"rpa.tick","data":{"sessionID":"room-1","note":"`+nonMsgPayload+`"}}`)

		largeInput, _ := sqltype.ParseJSON([]byte(`{"blob":"` + strings.Repeat("X", 4096) + `"}`))
		emptyAttempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
		emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
		act, _ := sqltype.EncodeJSON(model.BoundAutomationAction{Kind: "script", Code: "export default () => ({})"})
		rule := &model.Automation{
			ID: base.NewTaskID(), Name: "M1 Rule", Trigger: "event", Enabled: true, Subject: auth.LocalAdmin,
			Events: sqltype.StringList{"rpa.*"}, SessionRules: emptyArr, MessageFilters: emptyArr, Action: act,
		}
		if err := store.CreateAutomation(ctx, rule); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.AssignEventsBatch(ctx, 0, evRpa.Sequence, []model.EventExecution{
			{Sequence: evRpa.Sequence, AutomationID: rule.ID, EventID: evRpa.EventID, ChannelID: ch.ID, SessionID: "room-1", Type: "rpa.tick", Coalesce: "latest", Status: "succeeded", Input: largeInput, Attempts: emptyAttempts},
		}); err != nil {
			t.Fatal(err)
		}

		execSums, err := store.EventExecutionSummariesBySequences(ctx, []int64{evRpa.Sequence})
		if err != nil || len(execSums) != 1 || len(execSums[0].Input.Bytes()) != 0 {
			t.Fatalf("EventExecutionSummariesBySequences loaded input blob: len=%d err=%v", len(execSums[0].Input.Bytes()), err)
		}
		callSums, err := store.WebhookCallSummariesByEventIDs(ctx, []string{evDur.EventID})
		if err != nil || len(callSums) != 1 || len(callSums[0].Event.Bytes()) != 0 || callSums[0].ResponseBody != "" {
			t.Fatalf("WebhookCallSummariesByEventIDs loaded event/response_body: %+v err=%v", callSums, err)
		}

		if err := h.Write().WithContext(ctx).Where("event_id = ?", evPruned.EventID).Delete(&model.EventLog{}).Error; err != nil {
			t.Fatal(err)
		}

		svc := morning.NewEventsHubService(store, hub, nil, pipe, nil)
		gin.SetMode(gin.TestMode)
		keys := apikeyservice.New(store)
		t.Cleanup(func() { _ = keys.Shutdown(context.Background()) })
		httpSvc, err := morninghttp.New(morninghttp.Deps{
			Config:    defaultTestHTTPConfig(),
			Logs:      testLoggers(),
			Auth:      adminPassAuth{},
			Accounts:  adminPassAccounts{},
			Keys:      keys,
			JWT:       stubJWT{},
			EventsHub: svc,
			Pipeline:  pipe,
		})
		if err != nil {
			t.Fatal(err)
		}

		getBody := func(path string) string {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			httpSvc.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
			}
			return rec.Body.String()
		}

		listBody := getBody("/api/v1/events/log?outcome=any")
		for _, secret := range []string{secretDurable, secretPruned, secretUpdated} {
			if strings.Contains(listBody, secret) {
				t.Fatalf("GET /events/log leaked message content %q: %s", secret, listBody)
			}
		}

		durBody := getBody("/api/v1/events/log/" + evDur.EventID)
		if strings.Contains(durBody, secretDurable) {
			t.Fatalf("durable message.created detail leaked content: %s", durBody)
		}
		var durResp struct {
			Data morninghttp.EventDetailResp `json:"data"`
		}
		if err := json.Unmarshal([]byte(durBody), &durResp); err != nil {
			t.Fatal(err)
		}
		if len(durResp.Data.Data) != 0 || len(durResp.Data.WebhookCalls) != 1 || len(durResp.Data.WebhookCalls[0].Event) != 0 || durResp.Data.WebhookCalls[0].ResponseBody != "" || durResp.Data.WebhookCalls[0].StatusCode != 200 || durResp.Data.WebhookCalls[0].DurationMs != 7 {
			t.Fatalf("unexpected durable message detail: %+v", durResp.Data)
		}

		prunedBody := getBody("/api/v1/events/log/" + evPruned.EventID)
		if strings.Contains(prunedBody, secretPruned) {
			t.Fatalf("pruned message.created detail leaked content: %s", prunedBody)
		}
		var prunedResp struct {
			Data morninghttp.EventDetailResp `json:"data"`
		}
		if err := json.Unmarshal([]byte(prunedBody), &prunedResp); err != nil {
			t.Fatal(err)
		}
		if prunedResp.Data.Evaluation != "pruned" || len(prunedResp.Data.Data) != 0 || len(prunedResp.Data.WebhookCalls) != 1 || len(prunedResp.Data.WebhookCalls[0].Event) != 0 || prunedResp.Data.WebhookCalls[0].ResponseBody != "" {
			t.Fatalf("unexpected pruned message detail: %+v", prunedResp.Data)
		}

		updBody := getBody("/api/v1/events/log/" + updatedEventID)
		if strings.Contains(updBody, secretUpdated) {
			t.Fatalf("message.updated detail leaked content: %s", updBody)
		}
		var updResp struct {
			Data morninghttp.EventDetailResp `json:"data"`
		}
		if err := json.Unmarshal([]byte(updBody), &updResp); err != nil {
			t.Fatal(err)
		}
		if updResp.Data.Evaluation != "non_durable" || len(updResp.Data.Data) != 0 || len(updResp.Data.WebhookCalls) != 1 || len(updResp.Data.WebhookCalls[0].Event) != 0 || updResp.Data.WebhookCalls[0].ResponseBody != "" {
			t.Fatalf("unexpected message.updated detail: %+v", updResp.Data)
		}

		rpaBody := getBody("/api/v1/events/log/" + evRpa.EventID)
		var rpaResp struct {
			Data morninghttp.EventDetailResp `json:"data"`
		}
		if err := json.Unmarshal([]byte(rpaBody), &rpaResp); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rpaResp.Data.Data), nonMsgPayload) || len(rpaResp.Data.WebhookCalls) != 1 || !strings.Contains(string(rpaResp.Data.WebhookCalls[0].Event), nonMsgPayload) || !strings.Contains(rpaResp.Data.WebhookCalls[0].ResponseBody, nonMsgPayload) {
			t.Fatalf("non-message event detail lost payload: %+v", rpaResp.Data)
		}

		whCallsBody := getBody("/api/v1/webhooks/" + string(wh.ID) + "/calls")
		if !strings.Contains(whCallsBody, secretDurable) {
			t.Fatalf("GET /webhooks/:id/calls should still expose full delivery payload")
		}
	})
}

// TestEventsHubHighCardinalityGlobPagination verifies M11 (>500 expanded types):
// Inserting >500 distinct rpa.<n> types (plus non-matching noise) and querying with "rpa.*" must
// paginate in exact descending sequence order using both after and before cursors without exceeding SQL bind limits.
func TestEventsHubHighCardinalityGlobPagination(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "m11-card")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		const rpaTotal = 550
		now := sqltype.NormalizeTime(time.Now().UTC())
		var wantSeqs []int64
		emptyObj, _ := sqltype.ParseJSON([]byte(`{}`))
		for baseIdx := 0; baseIdx < rpaTotal; baseIdx += 100 {
			var batch []*model.EventLog
			for j := 0; j < 100 && baseIdx+j < rpaTotal; j++ {
				n := baseIdx + j
				rpaType := fmt.Sprintf("rpa.t%04d", n)
				batch = append(batch, &model.EventLog{
					ChannelID: ch.ID,
					Type:      rpaType,
					Data:      emptyObj,
					Time:      now.Add(time.Duration(n) * time.Millisecond),
				})
				hub.RecordEventType(rpaType)
				if n%5 == 0 {
					batch = append(batch, &model.EventLog{
						ChannelID: ch.ID,
						Type:      fmt.Sprintf("other.o%04d", n),
						Data:      emptyObj,
						Time:      now.Add(time.Duration(n) * time.Millisecond),
					})
				}
			}
			if err := store.AppendEventBatch(ctx, batch); err != nil {
				t.Fatal(err)
			}
			for _, ev := range batch {
				if strings.HasPrefix(ev.Type, "rpa.") {
					wantSeqs = append(wantSeqs, ev.Sequence)
				}
			}
		}
		slices.Reverse(wantSeqs)

		svc := morning.NewEventsHubService(store, hub, nil, nil, nil)
		var gotSeqs []int64
		after := ""
		for {
			page, err := svc.ListEventLog(ctx, model.EventLogQuery{
				Types:   []string{"rpa.*"},
				Outcome: "any",
				After:   after,
				Limit:   50,
			})
			if err != nil {
				t.Fatalf("ListEventLog(after=%q) failed: %v", after, err)
			}
			for _, it := range page.Items {
				gotSeqs = append(gotSeqs, it.Sequence)
			}
			if !page.HasMore {
				break
			}
			if page.NextCursor == "" {
				t.Fatalf("HasMore=true with empty NextCursor")
			}
			after = page.NextCursor
		}
		if !slices.Equal(gotSeqs, wantSeqs) {
			t.Fatalf("after pagination got %d seqs, want %d (first mismatch or missing rows)", len(gotSeqs), len(wantSeqs))
		}

		beforePage, err := svc.ListEventLog(ctx, model.EventLogQuery{
			Types:   []string{"rpa.*"},
			Outcome: "any",
			Before:  fmt.Sprintf("%d", wantSeqs[100]),
			Limit:   50,
		})
		if err != nil {
			t.Fatalf("ListEventLog(before) failed: %v", err)
		}
		gotBefore := make([]int64, len(beforePage.Items))
		for i, it := range beforePage.Items {
			gotBefore[i] = it.Sequence
		}
		wantBefore := wantSeqs[50:100]
		if !slices.Equal(gotBefore, wantBefore) || !beforePage.HasMore {
			t.Fatalf("before pagination got %d items (hasMore=%v), want exact slice [50:100]", len(gotBefore), beforePage.HasMore)
		}
	})
}

// TestEventsHubLongCoalesceChainAndBrokenChain verifies M12:
// 1. A 66-hop coalescing chain 1 -> 2 -> ... -> 66 resolves to hop 66 and its real FinalRunID/FinalRunAt.
// 2. A broken chain (missing intermediate row) leaves FinalSequence/FinalEventID/FinalRunID empty without forging an intermediate row.
func TestEventsHubLongCoalesceChainAndBrokenChain(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "mock", "m12-ch")
		if err != nil {
			t.Fatal(err)
		}
		emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
		emptyObj, _ := sqltype.ParseJSON([]byte(`{}`))
		act, _ := sqltype.EncodeJSON(model.BoundAutomationAction{Kind: "script", Code: "export default () => ({})"})
		rule := &model.Automation{
			ID: base.NewTaskID(), Name: "M12 Rule", Trigger: "message", Enabled: true, Subject: auth.LocalAdmin,
			SessionRules: emptyArr, MessageFilters: emptyArr, Action: act,
		}
		if err := store.CreateAutomation(ctx, rule); err != nil {
			t.Fatal(err)
		}

		const chainLen = 66
		now := sqltype.NormalizeTime(time.Now().UTC())
		evs := make([]*model.EventLog, chainLen)
		for i := range chainLen {
			evs[i] = &model.EventLog{
				ChannelID: ch.ID,
				Type:      model.MessageCreated,
				SessionID: "room",
				MessageID: fmt.Sprintf("m-%02d", i+1),
				SenderID:  "alice",
				Time:      now.Add(time.Duration(i) * time.Second),
			}
		}
		if err := store.AppendEventBatch(ctx, evs); err != nil {
			t.Fatal(err)
		}

		finalRunID := base.NewRunID()
		runAt := sqltype.NormalizeTime(now.Add(2 * time.Minute))
		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Final Run", Subject: auth.LocalAdmin, MaxParallel: 1})
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID: finalRunID, AutomationID: rule.ID, Subject: auth.LocalAdmin, Lane: "automation:" + string(rule.ID),
			OriginKind: model.RunOriginMessage, Title: "Final Run", Config: cfgJSON,
		}, nil); err != nil {
			t.Fatal(err)
		}

		emptyAttempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
		finalAttempts, _ := sqltype.EncodeJSON([]model.EventAttempt{{RunID: finalRunID, StartedAt: runAt, Outcome: "succeeded"}})
		execs := make([]model.EventExecution, chainLen)
		for i := range chainLen {
			status := "coalesced"
			var toSeq int64
			attempts := emptyAttempts
			if i < chainLen-1 {
				toSeq = evs[i+1].Sequence
			} else {
				status = "succeeded"
				attempts = finalAttempts
			}
			execs[i] = model.EventExecution{
				Sequence:       evs[i].Sequence,
				AutomationID:   rule.ID,
				EventID:        evs[i].EventID,
				ChannelID:      ch.ID,
				SessionID:      "room",
				Type:           model.MessageCreated,
				MessageID:      evs[i].MessageID,
				Coalesce:       "latest",
				CoalescedToSeq: toSeq,
				Status:         status,
				Input:          emptyObj,
				Attempts:       attempts,
				UpdatedAt:      now,
			}
		}
		if err := h.Write().WithContext(ctx).CreateInBatches(&execs, 100).Error; err != nil {
			t.Fatal(err)
		}

		svc := morning.NewEventsHubService(store, nil, nil, nil, nil)
		d1, err := svc.GetEventDetail(ctx, evs[0].EventID)
		if err != nil {
			t.Fatal(err)
		}
		if len(d1.Executions) != 1 {
			t.Fatalf("expected 1 execution, got %+v", d1.Executions)
		}
		ex0 := d1.Executions[0]
		if ex0.FinalSequence != evs[chainLen-1].Sequence || ex0.FinalEventID != evs[chainLen-1].EventID || ex0.FinalRunID != finalRunID || ex0.FinalRunAt == nil {
			t.Fatalf("66-hop chain did not resolve to final hop %d/%s/%s: got %+v", evs[chainLen-1].Sequence, evs[chainLen-1].EventID, finalRunID, ex0)
		}

		if err := h.Write().WithContext(ctx).Where("sequence = ? AND automation_id = ?", evs[49].Sequence, rule.ID).Delete(&model.EventExecution{}).Error; err != nil {
			t.Fatal(err)
		}
		dBroken, err := svc.GetEventDetail(ctx, evs[0].EventID)
		if err != nil {
			t.Fatal(err)
		}
		if dBroken.Executions[0].FinalSequence != 0 || dBroken.Executions[0].FinalEventID != "" || dBroken.Executions[0].FinalRunID != "" {
			t.Fatalf("broken coalesce chain forged intermediate terminal row: %+v", dBroken.Executions[0])
		}
	})
}

// TestEventsHubExactDropWindowBoundaries verifies M14:
// Events 500ms before StartedAt and 500ms after EndedAt must NOT be marked possiblyDropped,
// only events strictly inside [StartedAt, EndedAt] with no recorded webhook call are marked
// (and remain marked even after the drop window is acknowledged).
func TestEventsHubExactDropWindowBoundaries(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "mock", "m14-ch")
		if err != nil {
			t.Fatal(err)
		}
		pipe := pipelineservice.New(store, nil)
		whEvs := []string{"rpa.*"}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("Drop Hook"),
			URL:    new("http://127.0.0.1:1/wh"),
			Events: &whEvs,
		})
		if err != nil {
			t.Fatal(err)
		}

		winStart := sqltype.NormalizeTime(time.Now().UTC().Add(-10 * time.Second))
		winEnd := sqltype.NormalizeTime(winStart.Add(2 * time.Second))
		if err := store.RecordWebhookDropWindow(ctx, wh.ID, winStart, winEnd, 15); err != nil {
			t.Fatal(err)
		}

		emptyObj, _ := sqltype.ParseJSON([]byte(`{}`))
		evBefore := &model.EventLog{ChannelID: ch.ID, Type: "rpa.tick", Data: emptyObj, Time: winStart.Add(-500 * time.Millisecond)}
		evInside := &model.EventLog{ChannelID: ch.ID, Type: "rpa.tick", Data: emptyObj, Time: winStart.Add(time.Second)}
		evInsideCalled := &model.EventLog{ChannelID: ch.ID, Type: "rpa.tick", Data: emptyObj, Time: winStart.Add(time.Second)}
		evAfter := &model.EventLog{ChannelID: ch.ID, Type: "rpa.tick", Data: emptyObj, Time: winEnd.Add(500 * time.Millisecond)}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{evBefore, evInside, evInsideCalled, evAfter}); err != nil {
			t.Fatal(err)
		}
		for _, pair := range []struct {
			id string
			at time.Time
		}{
			{evBefore.EventID, winStart.Add(-500 * time.Millisecond)},
			{evInside.EventID, winStart.Add(time.Second)},
			{evInsideCalled.EventID, winStart.Add(time.Second)},
			{evAfter.EventID, winEnd.Add(500 * time.Millisecond)},
		} {
			if err := h.Write().WithContext(ctx).Model(&model.EventLog{}).Where("event_id = ?", pair.id).Update("admitted_at", sqltype.NormalizeTime(pair.at)).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := store.SaveWebhookCall(ctx, &model.WebhookCall{
			ID: base.NewWebhookCallID(), AttemptNo: 1, WebhookID: wh.ID, EventID: evInsideCalled.EventID, EventType: "rpa.tick",
			EventDurable: true, URL: wh.URL, Event: emptyObj, Status: "succeeded", StatusCode: 200, StartedAt: winStart, FinishedAt: winStart,
		}); err != nil {
			t.Fatal(err)
		}

		svc := morning.NewEventsHubService(store, nil, nil, pipe, nil)
		checkAll := func(phase string) {
			t.Helper()
			page, err := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any"})
			if err != nil {
				t.Fatal(err)
			}
			byID := make(map[string]model.EventLogSummary, len(page.Items))
			for _, it := range page.Items {
				byID[it.EventID] = it
			}
			if len(byID[evBefore.EventID].Webhooks) != 0 {
				t.Fatalf("[%s] list marked event 500ms before window as possiblyDropped: %+v", phase, byID[evBefore.EventID].Webhooks)
			}
			if len(byID[evAfter.EventID].Webhooks) != 0 {
				t.Fatalf("[%s] list marked event 500ms after window as possiblyDropped: %+v", phase, byID[evAfter.EventID].Webhooks)
			}
			if len(byID[evInside.EventID].Webhooks) != 1 || !byID[evInside.EventID].Webhooks[0].PossiblyDropped {
				t.Fatalf("[%s] list missed inside event possiblyDropped: %+v", phase, byID[evInside.EventID].Webhooks)
			}
			if len(byID[evInsideCalled.EventID].Webhooks) != 1 || byID[evInsideCalled.EventID].Webhooks[0].PossiblyDropped {
				t.Fatalf("[%s] list marked already-called inside event as possiblyDropped: %+v", phase, byID[evInsideCalled.EventID].Webhooks)
			}

			for _, tc := range []struct {
				id       string
				wantDrop bool
			}{
				{evBefore.EventID, false},
				{evInside.EventID, true},
				{evInsideCalled.EventID, false},
				{evAfter.EventID, false},
			} {
				d, err := svc.GetEventDetail(ctx, tc.id)
				if err != nil {
					t.Fatal(err)
				}
				if got := len(d.PossibleWebhookDrops) > 0; got != tc.wantDrop {
					t.Fatalf("[%s] detail(%s) hasPossibleDrops=%v, want %v", phase, tc.id, got, tc.wantDrop)
				}
			}
		}

		checkAll("unacked")
		if _, err := pipe.AckDrops(ctx, wh.ID, winEnd); err != nil {
			t.Fatal(err)
		}
		checkAll("acked")
	})
}

// TestEventsHubNonDurableVsPrunedDistinction verifies M15 + M3:
//  1. TestWebhook (webhook.test, no channelID) -> non_durable + sourceResource{kind:"webhook", id:wh.ID}.
//  2. Link-forwarded custom event (PublishRemote rpa.tick) -> non_durable + sourceResource{kind:"channel", id:ch.ID},
//     and never emits event.outcome_updated.
//  3. Local durable custom event (rpa.tick) after event_log pruning -> pruned; channel-reported webhook.test is rejected.
func TestEventsHubNonDurableVsPrunedDistinction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		localCh, err := store.EnsureChannel(ctx, "mock", "m15-local")
		if err != nil {
			t.Fatal(err)
		}
		remoteCh, err := store.EnsureChannel(ctx, "mock", "m15-remote")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, nil)

		outcomeSub, err := hub.Subscribe(event.EventOutcomeUpdated, "m15-outcome")
		if err != nil {
			t.Fatal(err)
		}
		defer outcomeSub.Stop()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv.Close()

		pipe := pipelineservice.New(store, hub)
		if err := pipe.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()

		whEvs := []string{"rpa.*"}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("M15 Hook"),
			URL:    &srv.URL,
			Events: &whEvs,
		})
		if err != nil {
			t.Fatal(err)
		}
		if event.IsAllowedChannelEvent(event.WebhookTest) {
			t.Fatal("webhook.test must be rejected for channel admission")
		}

		svc := morning.NewEventsHubService(store, hub, nil, pipe, nil)

		testCall, err := pipe.TestWebhook(ctx, wh.ID)
		if err != nil {
			t.Fatal(err)
		}
		dTest, err := svc.GetEventDetail(ctx, testCall.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if dTest.Evaluation != "non_durable" || dTest.SourceResource == nil || dTest.SourceResource.Kind != "webhook" || dTest.SourceResource.ID != string(wh.ID) {
			t.Fatalf("TestWebhook detail = %+v, want non_durable with webhook sourceResource %s", dTest, wh.ID)
		}

		if _, err := hub.PublishRemote(ctx, event.Event{
			ChannelID: string(remoteCh.ID),
			Visited:   []base.MorningID{"morn_remote"},
			Type:      "rpa.tick",
			Time:      time.Now(),
			Data:      jsontext.Value(`{"from":"link"}`),
		}); err != nil {
			t.Fatal(err)
		}
		var linkCall model.WebhookCall
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			calls, cErr := pipe.Calls(ctx, wh.ID, "", "", "", 50)
			if cErr == nil {
				for _, c := range calls {
					if c.EventType == "rpa.tick" {
						linkCall = c
						break
					}
				}
			}
			if linkCall.ID != "" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if linkCall.ID == "" {
			t.Fatalf("Link-forwarded rpa.tick was not delivered to webhook")
		}
		select {
		case got := <-outcomeSub.Events():
			t.Fatalf("TestWebhook or Link non-durable custom event emitted event.outcome_updated: %s", got.Data)
		case <-time.After(150 * time.Millisecond):
		}

		dLink, err := svc.GetEventDetail(ctx, linkCall.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if dLink.Evaluation != "non_durable" || dLink.SourceResource == nil || dLink.SourceResource.Kind != "channel" || dLink.SourceResource.ID != string(remoteCh.ID) {
			t.Fatalf("Link rpa.tick detail = %+v, want non_durable with channel sourceResource %s", dLink, remoteCh.ID)
		}

		for _, evType := range []string{"rpa.tick"} {
			if _, err := hub.Publish(ctx, event.Event{
				ChannelID: string(localCh.ID),
				Type:      evType,
				Time:      time.Now(),
				Data:      jsontext.Value(`{"origin":"local"}`),
			}); err != nil {
				t.Fatal(err)
			}
			var gotOutcomeID string
			select {
			case outEv := <-outcomeSub.Events():
				var p struct {
					EventIDs []string `json:"eventIDs"`
				}
				_ = json.Unmarshal(outEv.Data, &p)
				if len(p.EventIDs) > 0 {
					gotOutcomeID = p.EventIDs[0]
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("local durable %q delivery did not emit event.outcome_updated", evType)
			}
			if gotOutcomeID == "" {
				t.Fatalf("empty eventID in outcome_updated for %q", evType)
			}
			if err := h.Write().WithContext(ctx).Where("event_id = ?", gotOutcomeID).Delete(&model.EventLog{}).Error; err != nil {
				t.Fatal(err)
			}
			dPruned, err := svc.GetEventDetail(ctx, gotOutcomeID)
			if err != nil {
				t.Fatal(err)
			}
			if dPruned.Evaluation != "pruned" {
				t.Fatalf("pruned local durable %q evaluation = %q, want pruned", evType, dPruned.Evaluation)
			}
		}
	})
}

// TestEventsHubSingleBatchOverflowClockAlignment verifies single-batch overflow clock alignment:
// When a slow receiver blocks 4 workers and the 1024-entry queue fills up, a final single batch
// of 20 durable events that overflows the queue MUST have webhook_drops.started_at/ended_at aligned
// to event_log.admitted_at so ListEventLog and GetEventDetail mark all 20 undelivered overflow events
// with possiblyDropped=true (both before and after ack), while delivered and out-of-window events are NOT marked.
func TestEventsHubSingleBatchOverflowClockAlignment(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "mock", "b3-overflow")
		if err != nil {
			t.Fatal(err)
		}

		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, nil)

		var inFlight atomic.Int32
		fourBlocked := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		unlock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unlock)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if inFlight.Add(1) == 4 {
				close(fourBlocked)
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		pipe := pipelineservice.New(store, hub)
		if err := pipe.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() {
			unlock()
			pipe.Close()
		}()

		whEvs := []string{"rpa.*"}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("Slow Overflow Hook"),
			URL:    &srv.URL,
			Events: &whEvs,
		})
		if err != nil {
			t.Fatal(err)
		}

		dataObj := jsontext.Value(`{"n":1}`)
		seed4 := make([]model.EventBatchItem, 4)
		for i := range 4 {
			ev := event.Event{ChannelID: string(ch.ID), Type: "rpa.seed", Time: time.Now(), Data: dataObj}
			ref, rErr := model.ChannelEventReference(ev)
			if rErr != nil {
				t.Fatal(rErr)
			}
			seed4[i] = model.EventBatchItem{Event: ev, Reference: &ref}
		}
		if _, err := hub.PublishBatch(ctx, seed4); err != nil {
			t.Fatal(err)
		}
		select {
		case <-fourBlocked:
		case <-time.After(5 * time.Second):
			t.Fatalf("expected 4 concurrent webhook requests to block on slow receiver")
		}

		time.Sleep(5 * time.Millisecond)

		for offset := 0; offset < 1024; offset += 256 {
			fill := make([]model.EventBatchItem, 256)
			for i := range fill {
				ev := event.Event{ChannelID: string(ch.ID), Type: "rpa.fill", Time: time.Now(), Data: dataObj}
				ref, rErr := model.ChannelEventReference(ev)
				if rErr != nil {
					t.Fatal(rErr)
				}
				fill[i] = model.EventBatchItem{Event: ev, Reference: &ref}
			}
			if _, err := hub.PublishBatch(ctx, fill); err != nil {
				t.Fatal(err)
			}
		}

		time.Sleep(5 * time.Millisecond)

		overflow := make([]model.EventBatchItem, 20)
		for i := range overflow {
			ev := event.Event{ChannelID: string(ch.ID), Type: "rpa.overflow", Time: time.Now(), Data: dataObj}
			ref, rErr := model.ChannelEventReference(ev)
			if rErr != nil {
				t.Fatal(rErr)
			}
			overflow[i] = model.EventBatchItem{Event: ev, Reference: &ref}
		}
		if _, err := hub.PublishBatch(ctx, overflow); err != nil {
			t.Fatal(err)
		}
		overflowIDs := make([]string, len(overflow))
		for i := range overflow {
			overflowIDs[i] = overflow[i].Reference.EventID
		}

		var drops []model.WebhookDrop
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			d, dErr := pipe.Drops(ctx, wh.ID)
			if dErr == nil {
				var total int64
				for _, row := range d {
					total += row.Dropped
				}
				if total == 20 {
					drops = d
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(drops) == 0 {
			t.Fatalf("expected 20 flushed drops for single overflow batch")
		}

		time.Sleep(5 * time.Millisecond)
		afterEv := event.Event{ChannelID: string(ch.ID), Type: "other.after", Time: time.Now(), Data: dataObj}
		afterRef, err := model.ChannelEventReference(afterEv)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hub.PublishBatch(ctx, []model.EventBatchItem{{Event: afterEv, Reference: &afterRef}}); err != nil {
			t.Fatal(err)
		}

		svc := morning.NewEventsHubService(store, hub, nil, pipe, nil)
		verify := func(phase string) {
			t.Helper()
			page, pErr := svc.ListEventLog(ctx, model.EventLogQuery{EventIDs: overflowIDs, Outcome: "any", Limit: 50})
			if pErr != nil {
				t.Fatal(pErr)
			}
			if len(page.Items) != 20 {
				t.Fatalf("[%s] ListEventLog returned %d overflow items, want 20", phase, len(page.Items))
			}
			for _, it := range page.Items {
				if len(it.Webhooks) != 1 || !it.Webhooks[0].PossiblyDropped || it.Webhooks[0].WebhookID != wh.ID {
					t.Fatalf("[%s] ListEventLog overflow event %s webhooks = %+v, want possiblyDropped=true for %s", phase, it.EventID, it.Webhooks, wh.ID)
				}
			}
			for _, id := range []string{overflowIDs[0], overflowIDs[19]} {
				detail, dErr := svc.GetEventDetail(ctx, id)
				if dErr != nil {
					t.Fatal(dErr)
				}
				if len(detail.PossibleWebhookDrops) != 1 || detail.PossibleWebhookDrops[0].WebhookID != wh.ID {
					t.Fatalf("[%s] GetEventDetail(%s) possibleDrops = %+v, want 1 drop for %s", phase, id, detail.PossibleWebhookDrops, wh.ID)
				}
			}
			seedDetail, dErr := svc.GetEventDetail(ctx, seed4[0].Reference.EventID)
			if dErr != nil {
				t.Fatal(dErr)
			}
			if len(seedDetail.PossibleWebhookDrops) != 0 {
				t.Fatalf("[%s] out-of-window seed event marked possiblyDropped: %+v", phase, seedDetail.PossibleWebhookDrops)
			}
			afterDetail, dErr := svc.GetEventDetail(ctx, afterRef.EventID)
			if dErr != nil {
				t.Fatal(dErr)
			}
			if len(afterDetail.PossibleWebhookDrops) != 0 {
				t.Fatalf("[%s] post-window event marked possiblyDropped: %+v", phase, afterDetail.PossibleWebhookDrops)
			}
		}

		verify("unacked")
		if _, err := pipe.AckDrops(ctx, wh.ID, drops[0].EndedAt); err != nil {
			t.Fatal(err)
		}
		verify("acked")
	})
}

// TestEventsHubConcurrentOutOfOrderRedeliveryLatestByAttemptNo verifies out-of-order redelivery ordering by attempt_no:
// When concurrent redelivery A starts first (smaller whc_ ID) and finishes later with 503 (attempt_no=3),
// while redelivery B starts second (larger whc_ ID) and finishes earlier with 200 (attempt_no=2),
// ListEventLog, GetEventDetail, and WebhookCallsByEventIDs MUST all agree on attempt #3 (failed / 503).
func TestEventsHubConcurrentOutOfOrderRedeliveryLatestByAttemptNo(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "mock", "b4-attempt")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, nil)

		var reqNum atomic.Int32
		aEntered := make(chan struct{})
		releaseA := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := reqNum.Add(1)
			switch n {
			case 1:
				w.WriteHeader(http.StatusInternalServerError)
			case 2:
				close(aEntered)
				select {
				case <-releaseA:
				case <-r.Context().Done():
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			case 3:
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer srv.Close()

		pipe := pipelineservice.New(store, hub)
		if err := pipe.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()

		whEvs := []string{"rpa.*"}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("Attempt Order Hook"),
			URL:    &srv.URL,
			Events: &whEvs,
		})
		if err != nil {
			t.Fatal(err)
		}

		ev := event.Event{ChannelID: string(ch.ID), Type: "rpa.order", Time: time.Now(), Data: jsontext.Value(`{"k":"v"}`)}
		ref, err := model.ChannelEventReference(ev)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hub.PublishBatch(ctx, []model.EventBatchItem{{Event: ev, Reference: &ref}}); err != nil {
			t.Fatal(err)
		}

		var firstCall model.WebhookCall
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			calls, cErr := store.WebhookCallsByEventIDs(ctx, []string{ref.EventID})
			if cErr == nil && len(calls) == 1 {
				firstCall = calls[0]
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if firstCall.ID == "" || firstCall.AttemptNo != 1 {
			t.Fatalf("initial call = %+v, want attempt_no=1", firstCall)
		}

		aDone := make(chan model.WebhookCall, 1)
		aErrCh := make(chan error, 1)
		go func() {
			c, rErr := pipe.RedeliverCall(ctx, wh.ID, firstCall.ID)
			if rErr != nil {
				aErrCh <- rErr
				return
			}
			aDone <- c
		}()
		select {
		case <-aEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("Redeliver A did not reach server")
		}

		callB, err := pipe.RedeliverCall(ctx, wh.ID, firstCall.ID)
		if err != nil {
			t.Fatalf("Redeliver B failed: %v", err)
		}
		if callB.AttemptNo != 2 || callB.Status != "succeeded" || callB.StatusCode != 200 {
			t.Fatalf("Redeliver B = %+v, want attempt_no=2 succeeded 200", callB)
		}

		close(releaseA)
		var callA model.WebhookCall
		select {
		case rErr := <-aErrCh:
			t.Fatalf("Redeliver A failed: %v", rErr)
		case callA = <-aDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("Redeliver A timed out")
		}
		if callA.AttemptNo != 3 || callA.Status != "failed" || callA.StatusCode != 503 {
			t.Fatalf("Redeliver A = %+v, want attempt_no=3 failed 503", callA)
		}
		if !(callA.ID < callB.ID) {
			t.Fatalf("expected callA.ID (%s) < callB.ID (%s) to test out-of-order ID vs attempt_no", callA.ID, callB.ID)
		}

		svc := morning.NewEventsHubService(store, hub, nil, pipe, nil)
		page, err := svc.ListEventLog(ctx, model.EventLogQuery{EventIDs: []string{ref.EventID}, Outcome: "any"})
		if err != nil || len(page.Items) != 1 || len(page.Items[0].Webhooks) != 1 {
			t.Fatalf("ListEventLog = %+v (err=%v)", page, err)
		}
		whSum := page.Items[0].Webhooks[0]
		if whSum.Status != "failed" || whSum.StatusCode != 503 {
			t.Fatalf("ListEventLog webhook summary = %+v, want failed / 503 (attempt #3)", whSum)
		}

		detail, err := svc.GetEventDetail(ctx, ref.EventID)
		if err != nil || len(detail.WebhookCalls) != 3 {
			t.Fatalf("GetEventDetail calls = %+v (err=%v), want 3", detail.WebhookCalls, err)
		}
		var maxAttemptCall model.WebhookCall
		for _, c := range detail.WebhookCalls {
			if c.AttemptNo > maxAttemptCall.AttemptNo {
				maxAttemptCall = c
			}
		}
		if maxAttemptCall.AttemptNo != 3 || maxAttemptCall.Status != "failed" || maxAttemptCall.StatusCode != 503 {
			t.Fatalf("GetEventDetail latest attempt = %+v, want #3 failed 503", maxAttemptCall)
		}
	})
}

// TestEventsHubServerSideSearchQuery verifies server-side event log search and pagination:
// GET /api/v1/events/log?q=... searches case-insensitively across event_id, session_id, message_id, and sender_id
// across all history (beyond the first 50 items), escapes LIKE wildcards (% / _ / !), and preserves cursor pagination.
func TestEventsHubServerSideSearchQuery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "mock", "b5-search")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Add(-time.Minute)
		batch := make([]*model.EventLog, 60)
		for i := range 60 {
			sess := fmt.Sprintf("room-%02d", i)
			msg := fmt.Sprintf("msg-%02d", i)
			sender := fmt.Sprintf("user-%02d", i)
			if i == 0 {
				sess = "VIP_Room%100!Old"
				msg = "Needle_Msg_51"
				sender = "Alice_Sender"
			}
			if i == 1 {
				sess = "Équipe-42"
				msg = "msg-equipe"
				sender = "user-equipe"
			}
			batch[i] = &model.EventLog{
				ChannelID: ch.ID,
				Type:      model.MessageCreated,
				SessionID: sess,
				MessageID: msg,
				SenderID:  sender,
				Time:      now.Add(time.Duration(i) * time.Second),
			}
		}
		if err := store.AppendEventBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}

		svc := morning.NewEventsHubService(store, nil, nil, nil, nil)

		defaultPage, err := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any", Limit: 50})
		if err != nil || len(defaultPage.Items) != 50 || !defaultPage.HasMore {
			t.Fatalf("default page = len %d hasMore=%v (err=%v)", len(defaultPage.Items), defaultPage.HasMore, err)
		}

		for _, q := range []string{"needle_msg_51", "vip_room%100!old", "alice_sender", strings.ToUpper(batch[0].EventID)} {
			p, qErr := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any", Query: q, Limit: 50})
			if qErr != nil {
				t.Fatalf("q=%q err=%v", q, qErr)
			}
			if len(p.Items) != 1 || p.Items[0].EventID != batch[0].EventID {
				t.Fatalf("q=%q got %d items (%+v), want only %s", q, len(p.Items), p.Items, batch[0].EventID)
			}
		}

		pctPage, err := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any", Query: "%", Limit: 50})
		if err != nil || len(pctPage.Items) != 1 || pctPage.Items[0].EventID != batch[0].EventID {
			t.Fatalf("q=%% got %d items (err=%v), want exactly 1 literal match", len(pctPage.Items), err)
		}

		for _, q := range []string{"Équipe-42", "équipe-42", "ÉQUIPE-42"} {
			p, qErr := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any", Query: q, Limit: 50})
			if qErr != nil {
				t.Fatalf("unicode q=%q err=%v", q, qErr)
			}
			if len(p.Items) != 1 || p.Items[0].EventID != batch[1].EventID {
				t.Fatalf("unicode q=%q got %d items (%+v), want only %s", q, len(p.Items), p.Items, batch[1].EventID)
			}
		}

		p1, err := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any", Query: "room-0", Limit: 4})
		if err != nil || len(p1.Items) != 4 || !p1.HasMore || p1.NextCursor == "" {
			t.Fatalf("paginated q page 1 = len %d hasMore=%v next=%q err=%v", len(p1.Items), p1.HasMore, p1.NextCursor, err)
		}
		p2, err := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any", Query: "room-0", After: p1.NextCursor, Limit: 4})
		if err != nil || len(p2.Items) != 4 || p2.HasMore {
			t.Fatalf("paginated q page 2 = len %d hasMore=%v err=%v", len(p2.Items), p2.HasMore, err)
		}
	})
}

// TestEventsHubDisplayNamesAndHostFallback verifies Final Gate MUST-1 & Cleanup #1:
// event_log snapshots session_name and sender_name at ingest time without storing message bodies,
// exposes them on list/detail and server-side q search (SQLite + PG18), and falls back unnamed webhooks to URL host.
func TestEventsHubDisplayNamesAndHostFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "discord", "fg-m1")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Add(-time.Minute)

		msgRef := model.MessageEventReference(model.Message{
			ID:          "msg_dc_101",
			ChannelID:   ch.ID,
			SessionID:   "room_team_alpha",
			SessionName: "2026 Q4 核心客户交付群",
			SenderID:    "user_k3j9x8q2m1n022",
			SenderName:  "王磊",
			Content:     "TOP_SECRET_MESSAGE_BODY_NEVER_STORE",
			Time:        now,
		})
		grpEv := event.Event{
			ID:        "evt_grp_upd_1",
			ChannelID: string(ch.ID),
			Type:      "slack.group_changed",
			Time:      now.Add(time.Second),
			Data:      jsontext.Value(`{"sessionID":"room_team_alpha","groupName":"2026 Q4 核心客户交付群","senderName":"林琳"}`),
		}
		grpRef, err := model.ChannelEventReference(grpEv)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{&msgRef, &grpRef}); err != nil {
			t.Fatal(err)
		}

		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		pipe := pipelineservice.New(store, hub)
		evs := []string{"message.created"}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			URL:    new("https://hooks.example.com:8443/v1/ingest"),
			Events: &evs,
		})
		if err != nil {
			t.Fatal(err)
		}
		callEventJSON, err := sqltype.ParseJSON([]byte(`{"type":"message.created","data":{"content":"TOP_SECRET_MESSAGE_BODY_NEVER_STORE"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveWebhookCall(ctx, &model.WebhookCall{
			ID:         base.NewWebhookCallID(),
			AttemptNo:  1,
			WebhookID:  wh.ID,
			EventID:    msgRef.EventID,
			EventType:  model.MessageCreated,
			URL:        wh.URL,
			Event:      callEventJSON,
			Status:     "succeeded",
			StatusCode: 200,
			StartedAt:  now,
			FinishedAt: now.Add(5 * time.Millisecond),
		}); err != nil {
			t.Fatal(err)
		}

		svc := morning.NewEventsHubService(store, hub, nil, pipe, nil)

		for _, q := range []string{"核心客户", "王磊", "room_team_alpha"} {
			page, qErr := svc.ListEventLog(ctx, model.EventLogQuery{Outcome: "any", Query: q, Limit: 20})
			if qErr != nil {
				t.Fatalf("ListEventLog(q=%q) err=%v", q, qErr)
			}
			var found bool
			for _, it := range page.Items {
				if it.EventID == msgRef.EventID {
					found = true
					if it.SessionName != "2026 Q4 核心客户交付群" || it.SenderName != "王磊" {
						t.Fatalf("summary names = (%q, %q), want group+sender names", it.SessionName, it.SenderName)
					}
					if len(it.Webhooks) != 1 || it.Webhooks[0].Name != "hooks.example.com:8443" {
						t.Fatalf("unnamed webhook summary name = %+v, want host hooks.example.com:8443", it.Webhooks)
					}
				}
			}
			if !found {
				t.Fatalf("ListEventLog(q=%q) did not find msg event, got %+v", q, page.Items)
			}
		}

		detail, err := svc.GetEventDetail(ctx, msgRef.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.SessionName != "2026 Q4 核心客户交付群" || detail.SenderName != "王磊" {
			t.Fatalf("detail names = (%q, %q)", detail.SessionName, detail.SenderName)
		}
		if len(detail.Data) != 0 {
			t.Fatalf("message.created detail.Data must be empty, got %s", detail.Data)
		}
		if len(detail.WebhookCalls) != 1 || len(detail.WebhookCalls[0].Event.Bytes()) != 0 || detail.WebhookCalls[0].ResponseBody != "" {
			t.Fatalf("message.created detail webhook call body must be stripped, got %+v", detail.WebhookCalls)
		}
		storedEv, err := store.EventLogByEventID(ctx, msgRef.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if len(storedEv.Data.Bytes()) != 0 || strings.Contains(fmt.Sprintf("%+v", storedEv), "TOP_SECRET_MESSAGE_BODY_NEVER_STORE") {
			t.Fatalf("message body leaked in stored EventLog: %+v", storedEv)
		}

		grpDetail, err := svc.GetEventDetail(ctx, grpRef.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if grpDetail.SessionName != "2026 Q4 核心客户交付群" || grpDetail.SenderName != "林琳" {
			t.Fatalf("group.updated detail names = (%q, %q)", grpDetail.SessionName, grpDetail.SenderName)
		}
	})
}

// TestSubsessionUpdatedDoesNotPolluteSessionName verifies Final R1:
// subsession.updated carrying thread "name" alongside parent "sessionID" must NOT populate event_log.session_name
// or overwrite ResolveSessionNames for the parent session.
func TestSubsessionUpdatedDoesNotPolluteSessionName(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "r1-subsession")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Add(-time.Minute)
		msgRef := model.MessageEventReference(model.Message{
			ID:          "msg_r1_1",
			ChannelID:   ch.ID,
			SessionID:   "room_team_alpha",
			SessionName: "紧急响应大群",
			SenderID:    "user_sender_1",
			SenderName:  "王磊",
			Time:        now,
		})
		subEv := event.Event{
			ID:        "evt_subsession_1",
			ChannelID: string(ch.ID),
			Type:      event.SubsessionUpdated,
			Time:      now.Add(time.Second),
			Data:      jsontext.Value(`{"sessionID":"room_team_alpha","id":"sub_1","name":"报价讨论串"}`),
		}
		subRef, err := model.ChannelEventReference(subEv)
		if err != nil {
			t.Fatal(err)
		}
		if subRef.SessionName != "" {
			t.Fatalf("subsession.updated SessionName = %q, want empty", subRef.SessionName)
		}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{&msgRef, &subRef}); err != nil {
			t.Fatal(err)
		}
		storedSub, err := store.EventLogByEventID(ctx, subRef.EventID)
		if err != nil {
			t.Fatal(err)
		}
		if storedSub.SessionName != "" {
			t.Fatalf("stored subsession.updated SessionName = %q, want empty", storedSub.SessionName)
		}
		names, err := store.ResolveSessionNames(ctx, []model.SessionRef{
			{ChannelID: ch.ID, SessionID: "room_team_alpha"},
		})
		if err != nil {
			t.Fatal(err)
		}
		key := string(ch.ID) + ":room_team_alpha"
		if names[key] != "紧急响应大群" {
			t.Fatalf("ResolveSessionNames[%q] = %q, want %q", key, names[key], "紧急响应大群")
		}
	})
}

// TestUnifiedSessionScopeAutomationAndWebhook verifies M6:
// Event Automation, Message Automation, and Webhook scoped to {channelID: ch_dc, sessionIDs: ["vip"]}
// agree on channel-level vs session-level matching semantics.
func TestUnifiedSessionScopeAutomationAndWebhook(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "m6-scope")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		pipe := pipelineservice.New(store, hub)
		tasks := taskservice.New(store, stubHubAccounts{}, nil, nil, nil, nil, 0)

		rules := []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"vip"}}}
		rulesJSON, err := sqltype.EncodeJSON(rules)
		if err != nil {
			t.Fatal(err)
		}
		scopeJSON, err := sqltype.EncodeJSON(model.WebhookScope{Channels: rules})
		if err != nil {
			t.Fatal(err)
		}

		evAuto := model.Automation{
			ID:           base.NewTaskID(),
			Name:         "VIP Event Rule",
			Enabled:      true,
			Trigger:      "event",
			Events:       sqltype.StringList{"discord.process.changed", "slack.alert"},
			SessionRules: rulesJSON,
		}
		emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
		emptyObj, _ := sqltype.ParseJSON([]byte(`{}`))
		msgAuto := model.Automation{
			ID:             base.NewTaskID(),
			Name:           "VIP Message Rule",
			Enabled:        true,
			Trigger:        "message",
			SessionRules:   rulesJSON,
			Senders:        emptyObj,
			MessageFilters: emptyArr,
		}
		wh := model.Webhook{
			ID:     base.NewWebhookID(),
			URL:    "https://example.invalid/hook",
			Events: sqltype.StringList{"discord.process.changed", "slack.alert", "message.created"},
			Scope:  scopeJSON,
			Status: "enabled",
		}

		procData, _ := sqltype.ParseJSON(jsontext.Value(`{"state":"stopped"}`))
		procLog := model.EventLog{ChannelID: ch.ID, Type: "discord.process.changed", Data: procData, Time: time.Now()}
		evRes, err := tasks.EvaluateRule(ctx, evAuto, procLog, nil, nil, nil)
		if err != nil || !evRes.Matched {
			t.Fatalf("event Automation on discord.process.changed = (%+v, %v), want matched", evRes, err)
		}
		if !pipe.MatchWebhookEvent(wh, procLog.Event()) {
			t.Fatal("webhook did not match channel-level discord.process.changed")
		}

		otherMsg := model.EventLog{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "other", MessageID: "m1", SenderID: "u1", Time: time.Now()}
		msgRes, err := tasks.EvaluateRule(ctx, msgAuto, otherMsg, nil, nil, nil)
		if err != nil || msgRes.Matched {
			t.Fatalf("message Automation on session other = (%+v, %v), want unmatched", msgRes, err)
		}
		if pipe.MatchWebhookEvent(wh, event.Event{ChannelID: string(ch.ID), Type: model.MessageCreated, Data: jsontext.Value(`{"id":"m1","sessionID":"other","type":"text"}`)}) {
			t.Fatal("webhook unexpectedly matched message.created in session other")
		}

		vipMsg := model.EventLog{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "vip", MessageID: "m2", SenderID: "u1", Time: time.Now()}
		msgRes, err = tasks.EvaluateRule(ctx, msgAuto, vipMsg, nil, nil, nil)
		if err != nil || !msgRes.Matched {
			t.Fatalf("message Automation on session vip = (%+v, %v), want matched", msgRes, err)
		}
		if !pipe.MatchWebhookEvent(wh, event.Event{ChannelID: string(ch.ID), Type: model.MessageCreated, Data: jsontext.Value(`{"id":"m2","sessionID":"vip","type":"text"}`)}) {
			t.Fatal("webhook did not match message.created in session vip")
		}
	})
}

// TestL1SubsessionPrivacyAndPluginChangedWebhookStrip verifies M9:
// (a) subsession.updated preview content never appears in event_log.data or Events Hub detail/webhook inspection.
// (b) plugin.changed delivered to a Webhook strips admin-only sourceSessionID.
func TestL1SubsessionPrivacyAndPluginChangedWebhookStrip(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "m9-priv")
		if err != nil {
			t.Fatal(err)
		}
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, nil)

		var mu sync.Mutex
		deliveredBodies := map[string]string{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var env struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(raw, &env)
			mu.Lock()
			deliveredBodies[env.Type] = string(raw)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ECHO_SECRET_RESPONSE"))
		}))
		defer srv.Close()

		pipe := pipelineservice.New(store, hub)
		if err := pipe.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()

		whEvs := []string{event.SubsessionUpdated, event.PluginChanged}
		wh, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("M9 Privacy Hook"),
			URL:    &srv.URL,
			Events: &whEvs,
		})
		if err != nil {
			t.Fatal(err)
		}

		subData := jsontext.Value(`{"id":"sub-1","sessionID":"room-1","anchorMessageID":"m1","name":"Ops Thread","replyCount":2,"content":"SECRET_PREVIEW","payload":{"secret":"INNER"}}`)
		if _, err := hub.Publish(ctx, event.Event{
			ChannelID: string(ch.ID),
			Type:      event.SubsessionUpdated,
			Time:      time.Now(),
			Data:      subData,
		}); err != nil {
			t.Fatal(err)
		}

		pluginData := jsontext.Value(`{"name":"board","enabled":true,"digest":"abc","sourceSessionID":"chat_internal_secret"}`)
		if _, err := hub.Publish(ctx, event.Event{
			Type: event.PluginChanged,
			Time: time.Now(),
			Data: pluginData,
		}); err != nil {
			t.Fatal(err)
		}

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			calls, _ := pipe.Calls(ctx, wh.ID, "", "", "", 10)
			if len(calls) >= 2 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}

		mu.Lock()
		pluginBody := deliveredBodies[event.PluginChanged]
		subHookBody := deliveredBodies[event.SubsessionUpdated]
		mu.Unlock()
		if pluginBody == "" {
			t.Fatal("plugin.changed was not delivered to webhook")
		}
		if strings.Contains(pluginBody, "sourceSessionID") || strings.Contains(pluginBody, "chat_internal_secret") {
			t.Fatalf("plugin.changed webhook leaked sourceSessionID: %s", pluginBody)
		}
		if !strings.Contains(pluginBody, `"board"`) {
			t.Fatalf("plugin.changed webhook missing plugin name: %s", pluginBody)
		}
		if !strings.Contains(subHookBody, "SECRET_PREVIEW") {
			t.Fatalf("subsession.updated webhook should still receive full preview for subscribed endpoint: %s", subHookBody)
		}

		rows, err := store.ListEventAdmissions(ctx, ch.ID, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("event_log rows = (%+v, %v)", rows, err)
		}
		if strings.Contains(string(rows[0].Data.Bytes()), "SECRET_PREVIEW") || strings.Contains(string(rows[0].Data.Bytes()), "INNER") {
			t.Fatalf("event_log leaked subsession.updated content/payload: %s", rows[0].Data.Bytes())
		}
		svc := morning.NewEventsHubService(store, hub, nil, pipe, nil)
		detail, err := svc.GetEventDetail(ctx, rows[0].EventID)
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Data) != 0 {
			t.Fatalf("Events Hub detail.Data for subsession.updated must be empty, got %s", detail.Data)
		}
		if len(detail.WebhookCalls) != 1 || len(detail.WebhookCalls[0].Event.Bytes()) != 0 || detail.WebhookCalls[0].ResponseBody != "" {
			t.Fatalf("Events Hub detail webhook call for subsession.updated leaked body: %+v", detail.WebhookCalls)
		}

		calls, err := pipe.Calls(ctx, wh.ID, "", "", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range calls {
			if c.EventType == event.PluginChanged && strings.Contains(string(c.Event.Bytes()), "sourceSessionID") {
				t.Fatalf("webhook_calls persisted sourceSessionID for plugin.changed: %s", c.Event.Bytes())
			}
		}
	})
}

// TestEventsHubPluginEmittedEventTypesDurable verifies M1:
// PublishPluginEvent persists plugin.<pkg>.<name> into event_log and EventTypes() reports Durable=true
// so Events Hub type filter and live refresh include it, while plugin lifecycle events stay Durable=false.
func TestEventsHubPluginEmittedEventTypesDurable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, nil)

		const pluginEventType = "plugin.cycle-guard.ping"
		seq, err := hub.PublishPluginEvent(ctx, event.Event{
			Type: pluginEventType,
			Time: time.Now().UTC(),
			Data: jsontext.Value(`{"step":0}`),
		}, 1)
		if err != nil || seq != 1 {
			t.Fatalf("PublishPluginEvent = (%d, %v), want (1, nil)", seq, err)
		}

		svc := morning.NewEventsHubService(store, hub, nil, nil, nil)
		page, err := svc.ListEventLog(ctx, model.EventLogQuery{
			Outcome: "any",
			Types:   []string{pluginEventType},
			Limit:   10,
		})
		if err != nil || len(page.Items) != 1 || page.Items[0].Type != pluginEventType || page.Items[0].ChannelID != "" {
			t.Fatalf("ListEventLog(%s) = (%+v, %v)", pluginEventType, page.Items, err)
		}

		types, err := svc.EventTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var foundCustom *model.EventTypeInfo
		for i := range types {
			item := &types[i]
			switch item.Type {
			case pluginEventType:
				foundCustom = item
			case event.PluginChanged, event.PluginConfigChanged, event.PluginViewEvent:
				if item.Durable {
					t.Fatalf("builtin plugin lifecycle event %q must remain Durable=false: %+v", item.Type, *item)
				}
			}
		}
		if foundCustom == nil {
			t.Fatalf("EventTypes() missing %q: %+v", pluginEventType, types)
		}
		if foundCustom.Builtin || !foundCustom.Durable || foundCustom.Domain != event.DomainSystem || !foundCustom.WebhookEligible || !foundCustom.AutomationEligible {
			t.Fatalf("EventTypes()[%s] = %+v, want Builtin=false Durable=true Domain=system WebhookEligible=true AutomationEligible=true", pluginEventType, *foundCustom)
		}
	})
}
