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

func TestAutomationHTTPStartBlockedAndTrialEndpoint(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "test", "http-trial")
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

		msgRule, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("HTTP message rule"),
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"room-1"}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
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

		req := httptest.NewRequest(http.MethodPost, "/api/v1/automations/"+string(msgRule.ID)+"/runs", nil)
		req.Header.Set("Authorization", "Bearer test")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /runs on message rule status=%d body=%s, want 400", rec.Code, rec.Body.String())
		}

		body, _ := json.Marshal(AutomationTrialReq{
			Message: &AutomationTrialMessageReq{
				ChannelID: string(ch.ID),
				SessionID: "room-1",
				SenderID:  "user-1",
				Content:   "hello",
			},
		})
		trialReq := httptest.NewRequest(http.MethodPost, "/api/v1/automations/"+string(msgRule.ID)+"/trial", bytes.NewReader(body))
		trialReq.Header.Set("Authorization", "Bearer test")
		trialReq.Header.Set("Content-Type", "application/json")
		trialRec := httptest.NewRecorder()
		router.ServeHTTP(trialRec, trialReq)
		if trialRec.Code != http.StatusOK {
			t.Fatalf("POST /trial status=%d body=%s, want 200", trialRec.Code, trialRec.Body.String())
		}
		var env struct {
			Data AutomationTrialResp `json:"data"`
		}
		if err := json.Unmarshal(trialRec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if !env.Data.Matched || env.Data.Executed || len(env.Data.Steps) < 3 {
			t.Fatalf("unexpected trial response: %+v", env.Data)
		}
	})
}
