package http

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/pipeline"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestWebhookCRUDAndOperations(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var receiverStatus atomic.Int32
		receiverStatus.Store(200)
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(int(receiverStatus.Load()))
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer receiver.Close()

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		forwarding := pipeline.New(store, hub)
		if err := forwarding.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer forwarding.Close()
		s := &Service{pipeline: forwarding}
		router := gin.New()
		s.initPipelineRouter(router.Group("/api/v1"))
		call := func(method, path, body string, status int, target any) {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != status {
				t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, status, w.Body)
			}
			if target != nil {
				if err := json.Unmarshal(w.Body.Bytes(), target); err != nil {
					t.Fatal(err)
				}
			}
		}

		const root = "/api/v1/webhooks"
		call("POST", root, `{"url":"`+receiver.URL+`","events":["event.outcome_updated"]}`, 400, nil)
		call("POST", root, `{"url":"`+receiver.URL+`","events":["message.*"],"scope":{"channels":[]}}`, 400, nil)

		var result struct {
			Data WebhookResp `json:"data"`
		}
		call("POST", root, `{"name":"Alerts","url":"`+receiver.URL+`","events":["message.*"]}`, 200, &result)
		path := root + "/" + result.Data.ID
		call("GET", path, "", 200, &result)
		if result.Data.Name != "Alerts" || result.Data.URL != receiver.URL || !slices.Equal(result.Data.Events, []string{"message.*"}) {
			t.Fatalf("created rule: %+v", result.Data)
		}

		// Test endpoint sends synchronous webhook.test and increments delivered24h.
		var testResult struct {
			Data WebhookTestResp `json:"data"`
		}
		call("POST", path+"/test", "", 200, &testResult)
		if testResult.Data.Status != "succeeded" || testResult.Data.StatusCode != 200 || testResult.Data.CallID == "" {
			t.Fatalf("test webhook = %+v", testResult.Data)
		}

		// Redeliver call increments attemptNo and keeps original eventID.
		var redelivResult struct {
			Data WebhookCallResp `json:"data"`
		}
		call("POST", path+"/calls/"+testResult.Data.CallID+"/redeliver", "", 200, &redelivResult)
		if redelivResult.Data.AttemptNo != 2 || redelivResult.Data.EventID != testResult.Data.EventID {
			t.Fatalf("redeliver = %+v", redelivResult.Data)
		}

		dropAt := time.Now().UTC().Truncate(time.Second)
		if err := store.RecordWebhookDrop(t.Context(), base.WebhookID(result.Data.ID), dropAt, 42); err != nil {
			t.Fatal(err)
		}
		call("GET", path, "", 200, &result)
		if result.Data.Delivered24h != 2 || result.Data.UnackedDrops != 42 || len(result.Data.Drops) != 1 || result.Data.UnackedDropsUntil == nil {
			t.Fatalf("summary with drop = %+v", result.Data)
		}
		var ackResp struct {
			Data AckWebhookDropsResp `json:"data"`
		}
		call("POST", path+"/drops/ack", `{"until":"`+dropAt.Format(time.RFC3339)+`"}`, 200, &ackResp)
		if ackResp.Data.Acknowledged != 1 {
			t.Fatalf("ack = %+v, want 1", ackResp.Data)
		}
		call("GET", path, "", 200, &result)
		if result.Data.UnackedDrops != 0 || len(result.Data.Drops) != 0 {
			t.Fatalf("after ack, expected 0 unacked drops, got %+v", result.Data)
		}
		var allDrops struct {
			Data WebhookDropsResp `json:"data"`
		}
		call("GET", path+"/drops", "", 200, &allDrops)
		if len(allDrops.Data.Items) != 1 || allDrops.Data.Items[0].AcknowledgedAt == nil {
			t.Fatalf("GET /drops should still retain acked window: %+v", allDrops.Data)
		}

		call("PUT", path, `{"status":"disabled"}`, 200, nil)
		call("POST", path+"/calls/"+testResult.Data.CallID+"/redeliver", "", 409, nil)

		var listed struct {
			Data WebhooksResp `json:"data"`
		}
		call("GET", root, "", 200, &listed)
		if len(listed.Data.Items) != 1 || listed.Data.Items[0].ID != result.Data.ID {
			t.Fatalf("list lost rule: %+v", listed.Data)
		}
		call("DELETE", path, "", 200, nil)
		call("GET", path, "", 404, nil)
		call("POST", path+"/calls/"+testResult.Data.CallID+"/redeliver", "", 409, nil)
		call("GET", root, "", 200, &listed)
		if len(listed.Data.Items) != 0 {
			t.Fatalf("deleted rule still listed: %+v", listed.Data)
		}
	})
}

// TestProbeWebhookURL verifies webhook test probing without persisting delivery history:
// POST /api/v1/webhooks/test signs and sends a webhook.test probe to an unsaved or modified URL
// without persisting any webhook_calls row, reusing a saved webhook's secret when webhookID is provided.
func TestProbeWebhookURL(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var (
			lastSig       string
			lastWebhookID string
			lastTimestamp string
			lastBody      []byte
		)
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lastSig = r.Header.Get("webhook-signature")
			lastWebhookID = r.Header.Get("webhook-id")
			lastTimestamp = r.Header.Get("webhook-timestamp")
			lastBody, _ = io.ReadAll(r.Body)
			if r.URL.Path == "/fail" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer receiver.Close()

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		forwarding := pipeline.New(store, hub)
		if err := forwarding.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer forwarding.Close()

		gin.SetMode(gin.TestMode)
		router := gin.New()
		s := &Service{pipeline: forwarding}
		s.initPipelineRouter(router.Group("/api/v1"))

		postProbe := func(body string, wantCode int) WebhookProbeResp {
			t.Helper()
			req := httptest.NewRequest("POST", "/api/v1/webhooks/test", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != wantCode {
				t.Fatalf("POST /api/v1/webhooks/test -> %d, want %d: %s", rec.Code, wantCode, rec.Body.String())
			}
			if wantCode != 200 {
				return WebhookProbeResp{}
			}
			var resp struct {
				Data WebhookProbeResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			return resp.Data
		}

		probe1 := postProbe(`{"url":"`+receiver.URL+`/new"}`, 200)
		if !probe1.OK || probe1.StatusCode != 200 || probe1.Error != "" {
			t.Fatalf("probe1 = %+v, want ok=true statusCode=200", probe1)
		}
		if !strings.HasPrefix(lastSig, "v1,") || lastWebhookID == "" || lastTimestamp == "" || !strings.Contains(string(lastBody), `"webhook.test"`) {
			t.Fatalf("probe1 headers/body invalid: sig=%q id=%q ts=%q body=%s", lastSig, lastWebhookID, lastTimestamp, lastBody)
		}

		evs := []string{"message.created"}
		saved, err := forwarding.SaveWebhook(t.Context(), "", model.WebhookChanges{
			Name:   new("Saved"),
			URL:    new(receiver.URL + "/orig"),
			Events: &evs,
		})
		if err != nil {
			t.Fatal(err)
		}
		probe2 := postProbe(`{"url":"`+receiver.URL+`/edited","webhookID":"`+string(saved.ID)+`"}`, 200)
		if !probe2.OK || probe2.StatusCode != 200 {
			t.Fatalf("probe2 = %+v, want ok=true 200", probe2)
		}
		key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(saved.Secret, "whsec_"))
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(lastWebhookID + "." + lastTimestamp + "."))
		mac.Write(lastBody)
		wantSig := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
		if lastSig != wantSig {
			t.Fatalf("probe2 signature = %q, want %q (must reuse saved webhook secret)", lastSig, wantSig)
		}
		calls, err := forwarding.Calls(t.Context(), saved.ID, "", "", "", 50)
		if err != nil || len(calls) != 0 {
			t.Fatalf("probe must NOT persist webhook_calls, got %d calls (err=%v)", len(calls), err)
		}

		probe3 := postProbe(`{"url":"`+receiver.URL+`/fail"}`, 200)
		if probe3.OK || probe3.StatusCode != 502 || probe3.Error == "" {
			t.Fatalf("probe3 = %+v, want ok=false statusCode=502", probe3)
		}

		postProbe(`{"url":"ftp://invalid.example/hook"}`, 400)
	})
}

// TestWebhookCallsStatusFilterAndScopeSessionNames verifies Final Gate MUST-1 (cold-open scope sessionNames)
// and MUST-3 (server-side status filter with cursor pagination on GET /api/v1/webhooks/:id/calls) on SQLite and PG18.
func TestWebhookCallsStatusFilterAndScopeSessionNames(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "fg-wh-scope")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.Group{
			ChannelID:   ch.ID,
			ID:          "room_team_alpha",
			Name:        "2026 Q4 核心客户交付群",
			DisplayName: "2026 Q4 核心客户交付群",
		}).Error; err != nil {
			t.Fatal(err)
		}

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		forwarding := pipeline.New(store, hub)
		if err := forwarding.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer forwarding.Close()

		evs := []string{"message.created"}
		scope := model.WebhookScope{
			Channels: []model.SessionRules{
				{ChannelID: ch.ID, SessionIDs: []string{"room_team_alpha"}},
			},
		}
		wh, err := forwarding.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("客户交付群同步"),
			URL:    new("http://127.0.0.1:9/hook"),
			Events: &evs,
			Scope:  &scope,
		})
		if err != nil {
			t.Fatal(err)
		}

		baseTime := time.Now().UTC().Add(-time.Hour)
		callBody, err := sqltype.ParseJSON([]byte(`{"type":"message.created","data":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		saveCall := func(status string, code int, offset time.Duration) base.WebhookCallID {
			cid := base.NewWebhookCallID()
			if err := store.SaveWebhookCall(ctx, &model.WebhookCall{
				ID:         cid,
				AttemptNo:  1,
				WebhookID:  wh.ID,
				EventID:    "evt_" + string(cid),
				EventType:  model.MessageCreated,
				URL:        wh.URL,
				Event:      callBody,
				Status:     status,
				StatusCode: code,
				Error:      map[bool]string{true: "HTTP 503"}[status == "failed"],
				StartedAt:  baseTime.Add(offset),
				FinishedAt: baseTime.Add(offset + time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}
			return cid
		}

		firstFailedID := saveCall("failed", 503, 0)
		for i := 1; i <= 60; i++ {
			saveCall("succeeded", 200, time.Duration(i)*time.Second)
		}

		gin.SetMode(gin.TestMode)
		router := gin.New()
		srv := &Service{pipeline: forwarding}
		srv.initPipelineRouter(router.Group("/api/v1"))

		getJSON := func(path string, wantCode int) []byte {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != wantCode {
				t.Fatalf("GET %s -> %d (%s), want %d", path, rec.Code, rec.Body.String(), wantCode)
			}
			return rec.Body.Bytes()
		}

		wantKey := string(ch.ID) + ":room_team_alpha"
		var singleResp struct {
			Data WebhookResp `json:"data"`
		}
		if err := json.Unmarshal(getJSON("/api/v1/webhooks/"+string(wh.ID), 200), &singleResp); err != nil {
			t.Fatal(err)
		}
		if singleResp.Data.SessionNames[wantKey] != "2026 Q4 核心客户交付群" {
			t.Fatalf("GET /webhooks/:id sessionNames = %+v, want %q -> group name", singleResp.Data.SessionNames, wantKey)
		}

		var listResp struct {
			Data WebhooksResp `json:"data"`
		}
		if err := json.Unmarshal(getJSON("/api/v1/webhooks", 200), &listResp); err != nil {
			t.Fatal(err)
		}
		if len(listResp.Data.Items) != 1 || listResp.Data.Items[0].SessionNames[wantKey] != "2026 Q4 核心客户交付群" {
			t.Fatalf("GET /webhooks sessionNames = %+v", listResp.Data.Items)
		}

		var failedResp struct {
			Data WebhookCallsResp `json:"data"`
		}
		if err := json.Unmarshal(getJSON("/api/v1/webhooks/"+string(wh.ID)+"/calls?status=failed&before=END&limit=50", 200), &failedResp); err != nil {
			t.Fatal(err)
		}
		if len(failedResp.Data.Items) != 1 || failedResp.Data.Items[0].ID != string(firstFailedID) {
			t.Fatalf("status=failed returned %d items (%+v), want single failed call %s", len(failedResp.Data.Items), failedResp.Data.Items, firstFailedID)
		}

		getJSON("/api/v1/webhooks/"+string(wh.ID)+"/calls?status=bogus", 400)

		for i := range 55 {
			saveCall("failed", 502, time.Duration(100+i)*time.Second)
		}
		var p1, p2 struct {
			Data WebhookCallsResp `json:"data"`
		}
		if err := json.Unmarshal(getJSON("/api/v1/webhooks/"+string(wh.ID)+"/calls?status=failed&before=END&limit=50", 200), &p1); err != nil {
			t.Fatal(err)
		}
		if len(p1.Data.Items) != 50 || !p1.Data.Pagination.HasMoreBefore || p1.Data.Pagination.BeforeCursor == nil || *p1.Data.Pagination.BeforeCursor == "" {
			t.Fatalf("status=failed page 1 = len %d pagination %+v", len(p1.Data.Items), p1.Data.Pagination)
		}
		if err := json.Unmarshal(getJSON("/api/v1/webhooks/"+string(wh.ID)+"/calls?status=failed&before="+*p1.Data.Pagination.BeforeCursor+"&limit=50", 200), &p2); err != nil {
			t.Fatal(err)
		}
		if len(p2.Data.Items) != 6 || p2.Data.Pagination.HasMoreBefore {
			t.Fatalf("status=failed page 2 = len %d pagination %+v, want 6", len(p2.Data.Items), p2.Data.Pagination)
		}
	})
}
