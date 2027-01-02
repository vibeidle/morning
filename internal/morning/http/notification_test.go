package http

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type stubNotifyChannels struct {
	online   map[base.ChannelID]bool
	sessions map[string]model.Session
}

func (s *stubNotifyChannels) IsOnline(id base.ChannelID) bool { return s.online[id] }
func (s *stubNotifyChannels) GetSession(_ context.Context, id base.ChannelID, key string) (model.Session, error) {
	if sess, ok := s.sessions[string(id)+":"+key]; ok {
		return sess, nil
	}
	return model.Session{}, errors.ErrNotFound
}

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
		if !cfgResp.Data.Config.Desktop.Enabled || cfgResp.Data.Config.IM.Enabled || !cfgResp.Data.DesktopSupported {
			t.Fatalf("unexpected default config: %+v", cfgResp.Data)
		}

		badCfg := cfgResp.Data.Config
		badCfg.IM.Enabled = true
		body, _ := json.Marshal(badCfg)
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/notifications/config", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT invalid IM config status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}

		webhookTestBody, _ := json.Marshal(NotificationTestReq{Channel: "webhook"})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test", bytes.NewReader(webhookTestBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST test webhook status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}

		desktopTestBody, _ := json.Marshal(NotificationTestReq{Channel: "desktop"})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/test", bytes.NewReader(desktopTestBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST test desktop status = %d, body = %s", rec.Code, rec.Body.String())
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
		notifySvc.FlushAlertBurst(ctx)

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/notifications/deliveries?limit=10", nil)
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET deliveries after offline status = %d", rec.Code)
		}
		var offlineDelivResp struct {
			Data NotificationDeliveriesResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &offlineDelivResp); err != nil {
			t.Fatalf("unmarshal offline deliveries: %v", err)
		}
		var foundChannelDelivery, foundTestDelivery bool
		for _, item := range offlineDelivResp.Data.Items {
			if item.Kind == model.NotificationKindChannelOffline {
				foundChannelDelivery = true
				if item.ChannelType != "telegram" {
					t.Fatalf("channel_offline delivery channelType = %q, want telegram", item.ChannelType)
				}
			}
			if item.Category == model.NotificationCategoryTest {
				foundTestDelivery = true
				if item.ChannelType != "" {
					t.Fatalf("test delivery channelType = %q, want empty", item.ChannelType)
				}
			}
		}
		if !foundChannelDelivery || !foundTestDelivery {
			t.Fatalf("expected channel_offline and test deliveries, got %+v", offlineDelivResp.Data.Items)
		}

		emptyJSON, _ := sqltype.ParseJSON([]byte(`{}`))
		wh := model.Webhook{
			ID:       base.NewWebhookID(),
			Name:     "ops-relay",
			URL:      "https://example.test/hook",
			Secret:   "whsec_dGVzdA==",
			Scope:    emptyJSON,
			Events:   sqltype.StringList{event.SystemAlert},
			Status:   "enabled",
			Metadata: emptyJSON,
		}
		if err := store.SaveWebhook(ctx, &wh, true); err != nil {
			t.Fatalf("SaveWebhook: %v", err)
		}
		_ = store.RecordWebhookDropWindow(ctx, wh.ID, t0.Add(-time.Minute), t0, 4)
		notifySvc.OnWebhookDropRecorded(ctx, wh.ID)

		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/notifications/alerts", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET alerts status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var alertsResp struct {
			Data NotificationAlertsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &alertsResp); err != nil || alertsResp.Data.ActiveCount != 2 || alertsResp.Data.UnacknowledgedCount != 2 {
			t.Fatalf("unexpected alerts: %+v (err=%v)", alertsResp, err)
		}

		chKey := "ops:channel_offline:" + string(ch.ID)
		whKey := "ops:webhook_drop:" + string(wh.ID)

		ackedTrue := true
		staleSeen := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		staleAckBody, _ := json.Marshal(NotificationAckReq{DedupKey: whKey, Acknowledged: &ackedTrue, SeenOccurredAt: &staleSeen})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/alerts/ack", bytes.NewReader(staleAckBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST stale ack status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var staleAckResp struct {
			Data NotificationAlertResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &staleAckResp); err != nil || staleAckResp.Data.AcknowledgedAt != nil {
			t.Fatalf("stale seenOccurredAt ack must leave acknowledgedAt nil: %+v (err=%v)", staleAckResp, err)
		}

		ackBody, _ := json.Marshal(NotificationAckReq{DedupKey: chKey, Acknowledged: &ackedTrue})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/alerts/ack", bytes.NewReader(ackBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST ack status = %d, body = %s", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/alerts/ack-all", nil)
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST ack-all status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var ackAllResp struct {
			Data NotificationAckAllResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &ackAllResp); err != nil || ackAllResp.Data.AcknowledgedCount != 1 {
			t.Fatalf("unexpected ack-all resp: %+v (err=%v)", ackAllResp, err)
		}

		clearChBody, _ := json.Marshal(NotificationClearReq{DedupKey: chKey})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/alerts/clear", bytes.NewReader(clearChBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST clear channel_offline status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}

		clearWhBody, _ := json.Marshal(NotificationClearReq{DedupKey: whKey})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/notifications/alerts/clear", bytes.NewReader(clearWhBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST clear webhook_drop status = %d, body = %s", rec.Code, rec.Body.String())
		}

		snap, _ := notifySvc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.Items[0].DedupKey != chKey {
			t.Fatalf("alerts after clear = %+v, want only channel_offline", snap)
		}
	})
}

func TestNotificationHTTPConfigIMTargetValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		m, _ := store.EnsureMorning(ctx)
		onlineCh, _ := store.SaveInfo(ctx, model.Channel{ID: base.NewChannelID(), MorningID: m.ID, Name: "online-bot", ChannelType: "slack", AccountID: "a1"})
		offlineCh, _ := store.SaveInfo(ctx, model.Channel{ID: base.NewChannelID(), MorningID: m.ID, Name: "offline-bot", ChannelType: "telegram", AccountID: "a2"})

		stubCh := &stubNotifyChannels{
			online: map[base.ChannelID]bool{onlineCh.ID: true},
			sessions: map[string]model.Session{
				string(onlineCh.ID) + ":s_valid": {ID: "s_valid", Name: "Ops"},
			},
		}
		notifySvc := notify.New(store, nil, notify.Options{DisableTimers: true})
		notifySvc.SetChannels(stubCh)

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{notifications: notifySvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initNotificationRouter(api)

		putCfg := func(cfg NotificationConfigDTO) *httptest.ResponseRecorder {
			body, _ := json.Marshal(cfg)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/api/v1/notifications/config", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			return rec
		}

		valid := notificationConfigResp(model.NotificationConfigView{Config: model.DefaultNotificationConfig()}).Config
		valid.IM.Enabled = true
		valid.IM.Primary = &NotificationIMTargetDTO{ChannelID: string(onlineCh.ID), SessionID: "s_valid"}
		if rec := putCfg(valid); rec.Code != http.StatusOK {
			t.Fatalf("valid online session PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		tooLong := valid
		tooLong.IM.Primary = &NotificationIMTargetDTO{ChannelID: string(onlineCh.ID), SessionID: strings.Repeat("a", 513)}
		if rec := putCfg(tooLong); rec.Code != http.StatusBadRequest {
			t.Fatalf("513-char sessionID PUT = %d (%s), want 400", rec.Code, rec.Body.String())
		}

		unknownOnline := valid
		unknownOnline.IM.Primary = &NotificationIMTargetDTO{ChannelID: string(onlineCh.ID), SessionID: "s_unknown"}
		if rec := putCfg(unknownOnline); rec.Code != http.StatusBadRequest {
			t.Fatalf("online NotFound session PUT = %d (%s), want 400", rec.Code, rec.Body.String())
		}

		saved, err := notifySvc.Config(ctx)
		if err != nil || saved.IM.Primary == nil || saved.IM.Primary.SessionID != "s_valid" {
			t.Fatalf("rejected PUTs mutated previous config: %+v (%v)", saved, err)
		}

		offlineAllowed := valid
		offlineAllowed.IM.Primary = &NotificationIMTargetDTO{ChannelID: string(offlineCh.ID), SessionID: "s_cached"}
		if rec := putCfg(offlineAllowed); rec.Code != http.StatusOK {
			t.Fatalf("offline channel session PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}
	})
}

func TestNotificationHTTPDisableIMWithInvalidOrDeletedTargets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		m, _ := store.EnsureMorning(ctx)
		primaryCh, _ := store.SaveInfo(ctx, model.Channel{ID: base.NewChannelID(), MorningID: m.ID, Name: "primary-bot", ChannelType: "slack", AccountID: "p1"})
		fallbackCh, _ := store.SaveInfo(ctx, model.Channel{ID: base.NewChannelID(), MorningID: m.ID, Name: "fallback-bot", ChannelType: "feishu", AccountID: "f1"})

		stubCh := &stubNotifyChannels{
			online: map[base.ChannelID]bool{primaryCh.ID: true, fallbackCh.ID: true},
			sessions: map[string]model.Session{
				string(primaryCh.ID) + ":s1":   {ID: "s1", Name: "Primary"},
				string(fallbackCh.ID) + ":s52": {ID: "s52", Name: "Fallback"},
			},
		}
		notifySvc := notify.New(store, nil, notify.Options{DisableTimers: true})
		notifySvc.SetChannels(stubCh)

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{notifications: notifySvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initNotificationRouter(api)

		putCfg := func(cfg NotificationConfigDTO) *httptest.ResponseRecorder {
			body, _ := json.Marshal(cfg)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/api/v1/notifications/config", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			return rec
		}

		initial := notificationConfigResp(model.NotificationConfigView{Config: model.DefaultNotificationConfig()}).Config
		initial.Desktop.Enabled = false
		initial.IM.Enabled = true
		initial.IM.Primary = &NotificationIMTargetDTO{ChannelID: string(primaryCh.ID), SessionID: "s1"}
		initial.IM.Fallback = &NotificationIMTargetDTO{ChannelID: string(fallbackCh.ID), SessionID: "s52"}
		if rec := putCfg(initial); rec.Code != http.StatusOK {
			t.Fatalf("initial valid IM PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		delete(stubCh.sessions, string(primaryCh.ID)+":s1")

		disableReq := initial
		disableReq.IM.Enabled = false
		if rec := putCfg(disableReq); rec.Code != http.StatusOK {
			t.Fatalf("disable IM with missing online session PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		saved, err := notifySvc.Config(ctx)
		if err != nil || saved.IM.Enabled || saved.IM.Primary == nil || saved.IM.Primary.SessionID != "s1" {
			t.Fatalf("saved config after disable = (%+v, %v), want im.enabled=false preserving target", saved, err)
		}
		if res, err := notifySvc.SendCustom(ctx, "plugin.monitor", model.NotificationSendInput{Title: "Silent check"}); err != nil || res.Sent || res.Dispatched != 0 {
			t.Fatalf("SendCustom while IM disabled = (%+v, %v), want Sent=false Dispatched=0", res, err)
		}

		if rec := putCfg(initial); rec.Code != http.StatusBadRequest {
			t.Fatalf("re-enable IM with missing online session PUT = %d (%s), want 400", rec.Code, rec.Body.String())
		}

		stubCh.sessions[string(primaryCh.ID)+":s1"] = model.Session{ID: "s1", Name: "Primary"}
		if rec := putCfg(initial); rec.Code != http.StatusOK {
			t.Fatalf("re-enable IM with restored session PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		if err := handle.Write().WithContext(ctx).Delete(&model.Channel{}, "id = ?", primaryCh.ID).Error; err != nil {
			t.Fatalf("delete primary channel: %v", err)
		}
		if rec := putCfg(disableReq); rec.Code != http.StatusOK {
			t.Fatalf("disable IM after primary channel deleted PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		if rec := putCfg(initial); rec.Code != http.StatusBadRequest {
			t.Fatalf("re-enable IM after primary channel deleted PUT = %d (%s), want 400", rec.Code, rec.Body.String())
		}
	})
}

func TestNotificationHTTPDisableIMWithDuplicatePrimaryAndFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		m, _ := store.EnsureMorning(ctx)
		ch, _ := store.SaveInfo(ctx, model.Channel{ID: base.NewChannelID(), MorningID: m.ID, Name: "ops-slack", ChannelType: "slack", AccountID: "s1"})

		stubCh := &stubNotifyChannels{
			online: map[base.ChannelID]bool{ch.ID: true},
			sessions: map[string]model.Session{
				string(ch.ID) + ":s_ops": {ID: "s_ops", Name: "Ops"},
			},
		}
		notifySvc := notify.New(store, nil, notify.Options{DisableTimers: true})
		notifySvc.SetChannels(stubCh)

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{notifications: notifySvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initNotificationRouter(api)

		putCfg := func(cfg NotificationConfigDTO) *httptest.ResponseRecorder {
			body, _ := json.Marshal(cfg)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/api/v1/notifications/config", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			return rec
		}

		enabled := notificationConfigResp(model.NotificationConfigView{Config: model.DefaultNotificationConfig()}).Config
		enabled.IM.Enabled = true
		enabled.IM.Primary = &NotificationIMTargetDTO{ChannelID: string(ch.ID), SessionID: "s_ops"}
		if rec := putCfg(enabled); rec.Code != http.StatusOK {
			t.Fatalf("initial valid IM PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		dupDisable := enabled
		dupDisable.IM.Enabled = false
		dupDisable.IM.Fallback = &NotificationIMTargetDTO{ChannelID: string(ch.ID), SessionID: "s_ops"}
		if rec := putCfg(dupDisable); rec.Code != http.StatusOK {
			t.Fatalf("disable IM with duplicate primary/fallback PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		saved, err := notifySvc.Config(ctx)
		if err != nil || saved.IM.Enabled || saved.IM.Primary == nil || saved.IM.Fallback == nil || !saved.IM.Primary.Equal(saved.IM.Fallback) {
			t.Fatalf("saved config after disable = (%+v, %v), want im.enabled=false preserving targets", saved, err)
		}

		dupEnable := dupDisable
		dupEnable.IM.Enabled = true
		if rec := putCfg(dupEnable); rec.Code != http.StatusBadRequest {
			t.Fatalf("re-enable IM with duplicate primary/fallback PUT = %d (%s), want 400", rec.Code, rec.Body.String())
		}
	})
}

func TestNotificationHTTPAlertConfigValidationAndIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		notifySvc := notify.New(store, nil, notify.Options{DisableTimers: true})

		gin.SetMode(gin.TestMode)
		router := gin.New()
		svc := &Service{notifications: notifySvc, callTimeout: 5 * time.Second}
		api := router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			c.Next()
		})
		svc.initNotificationRouter(api)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/notifications/alerts/config", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET alerts/config status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var getResp struct {
			Data NotificationAlertConfigResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &getResp); err != nil {
			t.Fatalf("unmarshal alerts/config: %v", err)
		}
		if !getResp.Data.ChannelOffline.Enabled ||
			!getResp.Data.AutomationFailures.Enabled ||
			getResp.Data.AutomationFailures.Threshold != 3 ||
			!getResp.Data.OutboxFailed.Enabled ||
			!getResp.Data.WebhookDrop.Enabled ||
			!getResp.Data.RepeatReminders {
			t.Fatalf("unexpected default alerts/config: %+v", getResp.Data)
		}

		putRaw := func(raw string) *httptest.ResponseRecorder {
			r := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/api/v1/notifications/alerts/config", strings.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(r, req)
			return r
		}

		validFive := `{"channelOffline":{"enabled":true},"automationFailures":{"enabled":true,"threshold":5},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":false},"repeatReminders":false}`
		if rec = putRaw(validFive); rec.Code != http.StatusOK {
			t.Fatalf("PUT alerts/config valid = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		notifCfg := notificationConfigResp(model.NotificationConfigView{Config: model.DefaultNotificationConfig()}).Config
		notifCfg.Desktop.Silent = true
		notifBody, _ := json.Marshal(notifCfg)
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/notifications/config", bytes.NewReader(notifBody))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT /notifications/config = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		gotAlert, err := notifySvc.AlertConfig(ctx)
		if err != nil || gotAlert.AutomationFailures.Threshold != 5 || gotAlert.WebhookDrop.Enabled || gotAlert.RepeatReminders {
			t.Fatalf("alert config mutated after PUT /notifications/config: (%+v, %v)", gotAlert, err)
		}

		allFalse := `{"channelOffline":{"enabled":false},"automationFailures":{"enabled":false,"threshold":1},"outboxFailed":{"enabled":false},"webhookDrop":{"enabled":false},"repeatReminders":false}`
		if rec = putRaw(allFalse); rec.Code != http.StatusOK {
			t.Fatalf("PUT alerts/config all-false = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		gotNotif, err := notifySvc.Config(ctx)
		if err != nil || !gotNotif.Desktop.Silent {
			t.Fatalf("notifications.config mutated after PUT /notifications/alerts/config: (%+v, %v)", gotNotif, err)
		}

		invalidBodies := []struct {
			name string
			body string
		}{
			{"missing_webhookDrop", `{"channelOffline":{"enabled":true},"automationFailures":{"enabled":true,"threshold":3},"outboxFailed":{"enabled":true},"repeatReminders":true}`},
			{"missing_nested_enabled", `{"channelOffline":{},"automationFailures":{"enabled":true,"threshold":3},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":true},"repeatReminders":true}`},
			{"missing_threshold", `{"channelOffline":{"enabled":true},"automationFailures":{"enabled":true},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":true},"repeatReminders":true}`},
			{"missing_repeatReminders", `{"channelOffline":{"enabled":true},"automationFailures":{"enabled":true,"threshold":3},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":true}}`},
			{"null_nested_enabled", `{"channelOffline":{"enabled":null},"automationFailures":{"enabled":true,"threshold":3},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":true},"repeatReminders":true}`},
			{"threshold_0", `{"channelOffline":{"enabled":true},"automationFailures":{"enabled":true,"threshold":0},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":true},"repeatReminders":true}`},
			{"threshold_21", `{"channelOffline":{"enabled":true},"automationFailures":{"enabled":true,"threshold":21},"outboxFailed":{"enabled":true},"webhookDrop":{"enabled":true},"repeatReminders":true}`},
		}
		for _, tc := range invalidBodies {
			if rec = putRaw(tc.body); rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT alerts/config %s = %d (%s), want 400", tc.name, rec.Code, rec.Body.String())
			}
		}

		afterInvalid, err := notifySvc.AlertConfig(ctx)
		if err != nil || afterInvalid.AutomationFailures.Threshold != 1 || afterInvalid.ChannelOffline.Enabled || afterInvalid.RepeatReminders {
			t.Fatalf("invalid PUTs mutated saved alert config: (%+v, %v)", afterInvalid, err)
		}
	})
}
