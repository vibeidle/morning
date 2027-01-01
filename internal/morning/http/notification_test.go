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
		valid.IMEnabled = true
		valid.IMPrimary = &NotificationIMTargetDTO{ChannelID: string(onlineCh.ID), SessionID: "s_valid"}
		if rec := putCfg(valid); rec.Code != http.StatusOK {
			t.Fatalf("valid online session PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		tooLong := valid
		tooLong.IMPrimary = &NotificationIMTargetDTO{ChannelID: string(onlineCh.ID), SessionID: strings.Repeat("a", 513)}
		if rec := putCfg(tooLong); rec.Code != http.StatusBadRequest {
			t.Fatalf("513-char sessionID PUT = %d (%s), want 400", rec.Code, rec.Body.String())
		}

		unknownOnline := valid
		unknownOnline.IMPrimary = &NotificationIMTargetDTO{ChannelID: string(onlineCh.ID), SessionID: "s_unknown"}
		if rec := putCfg(unknownOnline); rec.Code != http.StatusBadRequest {
			t.Fatalf("online NotFound session PUT = %d (%s), want 400", rec.Code, rec.Body.String())
		}

		saved, err := notifySvc.Config(ctx)
		if err != nil || saved.IMPrimary == nil || saved.IMPrimary.SessionID != "s_valid" {
			t.Fatalf("rejected PUTs mutated previous config: %+v (%v)", saved, err)
		}

		offlineAllowed := valid
		offlineAllowed.IMPrimary = &NotificationIMTargetDTO{ChannelID: string(offlineCh.ID), SessionID: "s_cached"}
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
		initial.DesktopEnabled = false
		initial.WebhookEnabled = false
		initial.IMEnabled = true
		initial.IMPrimary = &NotificationIMTargetDTO{ChannelID: string(primaryCh.ID), SessionID: "s1"}
		initial.IMFallback = &NotificationIMTargetDTO{ChannelID: string(fallbackCh.ID), SessionID: "s52"}
		if rec := putCfg(initial); rec.Code != http.StatusOK {
			t.Fatalf("initial valid IM PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}

		delete(stubCh.sessions, string(primaryCh.ID)+":s1")

		disableReq := initial
		disableReq.IMEnabled = false
		if rec := putCfg(disableReq); rec.Code != http.StatusOK {
			t.Fatalf("disable IM with missing online session PUT = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		saved, err := notifySvc.Config(ctx)
		if err != nil || saved.IMEnabled || saved.IMPrimary == nil || saved.IMPrimary.SessionID != "s1" {
			t.Fatalf("saved config after disable = (%+v, %v), want imEnabled=false preserving target", saved, err)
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
