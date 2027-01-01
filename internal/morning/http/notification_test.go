package http

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/notify"
	"github.com/vibeidle/morning/pkg/database"
)

func TestNotificationHTTPAPI(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
		notifySvc := notify.New(store, nil, notify.Options{
			Clock:            func() time.Time { return t0 },
			DesktopSupported: true,
			DisableTimers:    true,
		})

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{notifications: notifySvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initNotificationRouter(api)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications/config", nil)
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET config status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var cfgResp struct {
			Data NotificationConfigResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
			t.Fatalf("unmarshal config: %v", err)
		}
		if !cfgResp.Data.Config.DesktopEnabled || cfgResp.Data.Config.IMEnabled || !cfgResp.Data.DesktopSupported {
			t.Fatalf("unexpected default config: %+v", cfgResp.Data)
		}

		badCfg := cfgResp.Data.Config
		badCfg.IMEnabled = true
		body, _ := json.Marshal(badCfg)
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/notifications/config", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT invalid IM config status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}

		testBody, _ := json.Marshal(NotificationTestReq{Channel: "webhook"})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test", bytes.NewReader(testBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST test status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var testResp struct {
			Data NotificationTestResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &testResp); err != nil || testResp.Data.Status != "dispatched" {
			t.Fatalf("unexpected test resp: %+v (err=%v)", testResp, err)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/notifications/deliveries?limit=10", nil)
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET deliveries status = %d", rec.Code)
		}
		var delivResp struct {
			Data NotificationDeliveriesResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &delivResp); err != nil || len(delivResp.Data.Items) != 1 || delivResp.Data.Items[0].Category != "test" {
			t.Fatalf("unexpected deliveries: %+v (err=%v)", delivResp, err)
		}

		m, _ := store.EnsureMorning(ctx)
		ch, _ := store.SaveInfo(ctx, model.Channel{ID: base.NewChannelID(), MorningID: m.ID, Name: "bot", ChannelType: "telegram", AccountID: "acct"})
		notifySvc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch.ID)})

		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/notifications/health", nil))
		var healthResp struct {
			Data NotificationHealthResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &healthResp); err != nil || healthResp.Data.ActiveCount != 1 {
			t.Fatalf("unexpected health: %+v (err=%v)", healthResp, err)
		}
		dedupKey := healthResp.Data.Items[0].DedupKey

		muteBody, _ := json.Marshal(map[string]any{"dedupKey": dedupKey, "durationHours": 24})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/states/mute", bytes.NewReader(muteBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST mute status = %d, body = %s", rec.Code, rec.Body.String())
		}

		dismissBody, _ := json.Marshal(map[string]any{"dedupKey": dedupKey})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/states/dismiss", bytes.NewReader(dismissBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST dismiss status = %d, body = %s", rec.Code, rec.Body.String())
		}
		snap, _ := notifySvc.Health(ctx)
		if snap.ActiveCount != 0 {
			t.Fatalf("activeCount after dismiss = %d, want 0", snap.ActiveCount)
		}
	})
}
