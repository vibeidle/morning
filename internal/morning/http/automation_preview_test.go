package http

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	tasksvc "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
)

func TestAutomationHTTPPreviewHistoryEndpoint(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "test", "http-preview")
		if err != nil {
			t.Fatal(err)
		}
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		tasks := tasksvc.New(store, botTestAccounts{}, nil, eng, wfStore, nil, 30)

		now := time.Now().UTC().Truncate(time.Second)
		ev := &model.EventLog{
			ChannelID:     ch.ID,
			Type:          model.MessageCreated,
			SessionID:     "room-1",
			SessionName:   "Room 1",
			MessageID:     "m1",
			SenderID:      "u1",
			SenderName:    "Alice",
			IsMentionSelf: true,
			Time:          now.Add(-time.Minute),
			AdmittedAt:    now.Add(-time.Minute),
		}
		if err := store.AppendEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}

		svc := &Service{automations: tasks, accounts: &stubAccountService{}, callTimeout: 5 * time.Second}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initAutomationRouter(api)

		body, _ := json.Marshal(PreviewAutomationHistoryReq{
			Trigger:      "message",
			SessionRules: []SessionRule{{ChannelID: string(ch.ID), SessionIDs: []string{"room-1"}}},
			MessageFilters: []MessageFilterReq{
				{MentionSelf: true, Contains: []string{"refund"}},
			},
			LookbackHours: 24,
			ScanLimit:     500,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/automations/preview-history", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /preview-history status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		var env struct {
			Data PreviewAutomationHistoryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Data.ScannedCount != 1 || env.Data.Counts.Proposed != 1 || env.Data.Counts.Added != 1 || !env.Data.HasContentFilters {
			t.Fatalf("unexpected preview response: %+v", env.Data)
		}
		if len(env.Data.Samples.Added) != 1 || env.Data.Samples.Added[0].EventID != ev.EventID || !env.Data.Samples.Added[0].IsMentionSelf {
			t.Fatalf("unexpected samples: %+v", env.Data.Samples)
		}
	})
}
