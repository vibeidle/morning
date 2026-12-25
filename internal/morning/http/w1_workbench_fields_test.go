package http

import (
	"context"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	execservice "github.com/vibeidle/morning/internal/morning/service/execution"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestW1AutomationsLastRunAndRunsTotal(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		tasks := taskservice.New(store, botTestAccounts{}, nil, nil, wfStore, nil, 0)
		execs := execservice.New(store, wfStore, nil, nil)

		svc := &Service{
			automations: tasks,
			executions:  execs,
			accounts:    &stubAccountService{},
			callTimeout: 5 * time.Second,
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		gin.SetMode(gin.TestMode)
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initAutomationRouter(api)
		svc.initExecutionRouter(api)

		ruleA, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Rule With Runs"),
			Trigger:        new("manual"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		})
		if err != nil {
			t.Fatal(err)
		}
		ruleB, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Rule Without Runs"),
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		})
		if err != nil {
			t.Fatal(err)
		}

		now := sqltype.NormalizeTime(time.Now())
		emptyCfg, _ := sqltype.ParseJSON([]byte(`{}`))

		rQuiet := workflowmodel.Run{
			ID: base.NewRunID(), AutomationID: string(ruleA.ID), OriginKind: model.RunOriginAPI,
			RunKind: model.RunKindAutomation, Status: "succeeded", Config: emptyCfg,
			StartedAt: now.Add(-3 * time.Minute), FinishedAt: now.Add(-3 * time.Minute),
		}
		rFail := workflowmodel.Run{
			ID: base.NewRunID(), AutomationID: string(ruleA.ID), OriginKind: model.RunOriginAPI,
			RunKind: model.RunKindAutomation, Status: "failed", Summary: "boom", Config: emptyCfg,
			StartedAt: now.Add(-2 * time.Minute), FinishedAt: now.Add(-2 * time.Minute),
		}
		rLatestReal := workflowmodel.Run{
			ID: base.NewRunID(), AutomationID: string(ruleA.ID), OriginKind: model.RunOriginAPI,
			RunKind: model.RunKindAutomation, Status: "succeeded", Summary: "latest real", Config: emptyCfg,
			StartedAt: now.Add(-1 * time.Minute), FinishedAt: now.Add(-1 * time.Minute),
		}
		rTrialNewer := workflowmodel.Run{
			ID: base.NewRunID(), AutomationID: string(ruleA.ID), OriginKind: model.RunOriginAPI,
			RunKind: model.RunKindTrial, Status: "failed", Summary: "trial must be excluded", Config: emptyCfg,
			StartedAt: now, FinishedAt: now,
		}
		for _, r := range []workflowmodel.Run{rQuiet, rFail, rLatestReal, rTrialNewer} {
			if err := h.Write().WithContext(ctx).Table("runs").Create(&r).Error; err != nil {
				t.Fatal(err)
			}
		}

		code, env := callRunAPI(t, router, "GET", "/api/v1/automations", "")
		if code != 200 {
			t.Fatalf("GET /api/v1/automations status=%d body=%v", code, env)
		}
		items := env["data"].(map[string]any)["items"].([]any)
		byID := map[string]map[string]any{}
		for _, raw := range items {
			m := raw.(map[string]any)
			byID[m["id"].(string)] = m
		}
		aResp := byID[string(ruleA.ID)]
		if aResp["permissionMode"] != model.ChatPermissionReadOnly {
			t.Fatalf("ruleA permissionMode = %v, want read_only", aResp["permissionMode"])
		}
		lastRun, ok := aResp["lastRun"].(map[string]any)
		if !ok || lastRun["id"] != string(rLatestReal.ID) || lastRun["status"] != "succeeded" || lastRun["startedAt"] == "" {
			t.Fatalf("ruleA lastRun = %v, want latest non-trial %s", aResp["lastRun"], rLatestReal.ID)
		}
		bResp := byID[string(ruleB.ID)]
		if bResp["permissionMode"] != model.ChatPermissionStandard {
			t.Fatalf("ruleB default permissionMode = %v, want standard", bResp["permissionMode"])
		}
		if _, hasLast := bResp["lastRun"]; hasLast {
			t.Fatalf("ruleB should not have lastRun, got %v", bResp["lastRun"])
		}

		code, env = callRunAPI(t, router, "GET", "/api/v1/runs?limit=1&hideQuiet=true", "")
		if code != 200 {
			t.Fatalf("GET /api/v1/runs page 1 status=%d body=%v", code, env)
		}
		p1 := env["data"].(map[string]any)
		if p1["runsTotal"] != float64(3) {
			t.Fatalf("page 1 runsTotal = %v, want 3 (ignores limit=1 and hideQuiet=true, excludes trial)", p1["runsTotal"])
		}
		nextCursor := p1["nextCursor"].(string)
		if nextCursor == "" {
			t.Fatalf("expected non-empty nextCursor on page 1: %v", p1)
		}
		code, env = callRunAPI(t, router, "GET", "/api/v1/runs?limit=1&hideQuiet=true&cursor="+nextCursor, "")
		if code != 200 {
			t.Fatalf("GET /api/v1/runs page 2 status=%d body=%v", code, env)
		}
		p2 := env["data"].(map[string]any)
		if p2["runsTotal"] != float64(3) {
			t.Fatalf("page 2 runsTotal = %v, want 3 (ignores cursor)", p2["runsTotal"])
		}
	})
}
