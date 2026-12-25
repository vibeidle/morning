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
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	execsvc "github.com/vibeidle/morning/internal/morning/service/execution"
	tasksvc "github.com/vibeidle/morning/internal/morning/service/task"
	scriptrt "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestDefaultAdvancedScriptTemplateSavesAndRuns verifies M12:
// the exact default script code from automation-form's advanced_script template passes HTTP validation and executes.
func TestDefaultAdvancedScriptTemplateSavesAndRuns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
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

		const defaultTemplateCode = "// 受控脚本示例：可在右侧配置触发条件、外发锁与工具边界\nexport default async function (input: unknown) {\n  morning.log(\"automation triggered\", input);\n  return { ok: true };\n}\n"

		payload := map[string]any{
			"name":    "默认脚本模板验证",
			"trigger": "manual",
			"action": map[string]any{
				"kind":     "script",
				"code":     defaultTemplateCode,
				"coalesce": "latest",
			},
			"permissionMode": "standard",
			"recentMessages": 0,
			"sessionRules":   []any{},
			"messageFilters": []any{},
			"senders":        map[string]any{"allow": []any{}, "deny": []any{}},
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/automations", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/automations status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		var env struct {
			Data AutomationResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Data.ID == "" || env.Data.Action.Kind != "script" {
			t.Fatalf("unexpected automation resp: %+v", env.Data)
		}
		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		rt := scriptrt.New()
		res, runErr := rt.Run(ctx, scriptrt.Request{
			Filename: "script.ts",
			Code:     env.Data.Action.Code,
			Input:    []byte(`{"trigger":{"kind":"manual"}}`),
		}, "", nil, scriptStore, scriptrt.DefaultLimits())
		if runErr != nil {
			t.Fatalf("default template script failed to run: %v", runErr)
		}
		var out map[string]any
		if err := json.Unmarshal(res.Output, &out); err != nil || out["ok"] != true {
			t.Fatalf("default template script output = %s (err=%v), want {ok:true}", string(res.Output), err)
		}
	})
}

// TestRunsFilteredByBotID verifies M19:
// GET /api/v1/runs?botID=A returns only runs belonging to Bot A's automations, never Bot B's or standalone runs.
func TestRunsFilteredByBotID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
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
		executions := execsvc.New(store, wfStore, eng, nil)

		botA := model.Bot{ID: base.NewBotID(), Slug: "bot-a-m19", Name: "Bot A", Enabled: true}
		botB := model.Bot{ID: base.NewBotID(), Slug: "bot-b-m19", Name: "Bot B", Enabled: true}
		botEmpty := model.Bot{ID: base.NewBotID(), Slug: "bot-empty-m19", Name: "Bot Empty", Enabled: true}
		for _, b := range []*model.Bot{&botA, &botB, &botEmpty} {
			if err := store.CreateBot(ctx, b); err != nil {
				t.Fatal(err)
			}
		}

		ruleA, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Rule A"),
			BotID:   &botA.ID,
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		ruleB, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Rule B"),
			BotID:   &botB.ID,
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		ruleStandalone, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Rule Standalone"),
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}

		now := sqltype.NormalizeTime(time.Now())
		emptyCfg, _ := sqltype.EncodeJSON(map[string]any{"name": "fixture"})
		runA := executionmodel.Run{ID: base.NewRunID(), AutomationID: string(ruleA.ID), BotID: string(botA.ID), OriginKind: model.RunOriginAPI, Status: "running", Stage: "processing", Title: "Run A", Config: emptyCfg, StartedAt: now}
		runB := executionmodel.Run{ID: base.NewRunID(), AutomationID: string(ruleB.ID), BotID: string(botB.ID), OriginKind: model.RunOriginAPI, Status: "running", Stage: "processing", Title: "Run B", Config: emptyCfg, StartedAt: now}
		runC := executionmodel.Run{ID: base.NewRunID(), AutomationID: string(ruleStandalone.ID), OriginKind: model.RunOriginAPI, Status: "running", Stage: "processing", Title: "Run C", Config: emptyCfg, StartedAt: now}
		for _, r := range []executionmodel.Run{runA, runB, runC} {
			if err := wfStore.CreateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
		}

		svc := &Service{executions: executions, accounts: &stubAccountService{}}
		router := runTestRouter(t, svc)

		code, envA := callRunAPI(t, router, http.MethodGet, "/runs?botID="+string(botA.ID), "")
		if code != http.StatusOK {
			t.Fatalf("GET /runs?botID=A status=%d body=%v", code, envA)
		}
		itemsA := envA["data"].(map[string]any)["items"].([]any)
		if len(itemsA) != 1 || itemsA[0].(map[string]any)["id"] != string(runA.ID) {
			t.Fatalf("GET /runs?botID=A items=%v, want only [%s]", itemsA, runA.ID)
		}

		code, envEmpty := callRunAPI(t, router, http.MethodGet, "/runs?botID="+string(botEmpty.ID), "")
		if code != http.StatusOK {
			t.Fatalf("GET /runs?botID=empty status=%d body=%v", code, envEmpty)
		}
		itemsEmpty := envEmpty["data"].(map[string]any)["items"].([]any)
		if len(itemsEmpty) != 0 {
			t.Fatalf("GET /runs?botID=empty items=%v, want []", itemsEmpty)
		}

		if code, body := callRunAPI(t, router, http.MethodGet, "/runs?botID=not-a-bot-id", ""); code != http.StatusBadRequest {
			t.Fatalf("GET /runs?botID=invalid status=%d body=%v, want 400", code, body)
		}
	})
}

type noopScriptRunner struct{}

func (noopScriptRunner) Run(_ context.Context, _ scriptrt.Request) (scriptrt.Result, error) {
	return scriptrt.Result{Output: []byte(`{"ok":true}`)}, nil
}

// TestRunsFrozenBotIDSurvivesRebindAndBotOnlyExcludesStandalone verifies M19 R2:
// 1. A completed Run keeps its admission-frozen bot_id even after its Automation is rebound to another Bot.
// 2. GET /api/v1/runs?botOnly=true returns only Runs with a frozen bot_id, never standalone rules.
func TestRunsFrozenBotIDSurvivesRebindAndBotOnlyExcludesStandalone(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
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
		tasks.SetScriptRunner(noopScriptRunner{})
		executions := execsvc.New(store, wfStore, eng, nil)

		botA := model.Bot{ID: base.NewBotID(), Slug: "bot-a-m19-r2", Name: "Bot A", Enabled: true}
		botB := model.Bot{ID: base.NewBotID(), Slug: "bot-b-m19-r2", Name: "Bot B", Enabled: true}
		for _, b := range []*model.Bot{&botA, &botB} {
			if err := store.CreateBot(ctx, b); err != nil {
				t.Fatal(err)
			}
		}

		ruleA, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Rule Bound A"),
			BotID:   &botA.ID,
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		ruleB, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Rule Bound B"),
			BotID:   &botB.ID,
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		ruleStandalone, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Rule Standalone R2"),
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}

		runA, err := tasks.Start(ctx, auth.LocalAdmin, ruleA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Wait(ctx, runA.ID); err != nil {
			t.Fatal(err)
		}
		runB, err := tasks.Start(ctx, auth.LocalAdmin, ruleB.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Wait(ctx, runB.ID); err != nil {
			t.Fatal(err)
		}
		runStandalone, err := tasks.Start(ctx, auth.LocalAdmin, ruleStandalone.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Wait(ctx, runStandalone.ID); err != nil {
			t.Fatal(err)
		}

		if _, err := tasks.Update(ctx, auth.LocalAdmin, ruleA.ID, model.AutomationChanges{BotID: &botB.ID}); err != nil {
			t.Fatalf("rebind ruleA to botB err = %v", err)
		}

		svc := &Service{executions: executions, accounts: &stubAccountService{}}
		router := runTestRouter(t, svc)

		extractIDs := func(env map[string]any) []string {
			items := env["data"].(map[string]any)["items"].([]any)
			ids := make([]string, 0, len(items))
			for _, raw := range items {
				ids = append(ids, raw.(map[string]any)["id"].(string))
			}
			return ids
		}

		codeA, envA := callRunAPI(t, router, http.MethodGet, "/runs?botID="+string(botA.ID), "")
		if codeA != http.StatusOK {
			t.Fatalf("GET /runs?botID=A status=%d body=%v", codeA, envA)
		}
		idsA := extractIDs(envA)
		if len(idsA) != 1 || idsA[0] != string(runA.ID) {
			t.Fatalf("GET /runs?botID=A after rebind = %v, want [%s]", idsA, runA.ID)
		}

		codeB, envB := callRunAPI(t, router, http.MethodGet, "/runs?botID="+string(botB.ID), "")
		if codeB != http.StatusOK {
			t.Fatalf("GET /runs?botID=B status=%d body=%v", codeB, envB)
		}
		idsB := extractIDs(envB)
		if len(idsB) != 1 || idsB[0] != string(runB.ID) {
			t.Fatalf("GET /runs?botID=B after rebind = %v, want only [%s] (must not adopt runA)", idsB, runB.ID)
		}

		codeBotOnly, envBotOnly := callRunAPI(t, router, http.MethodGet, "/runs?botOnly=true", "")
		if codeBotOnly != http.StatusOK {
			t.Fatalf("GET /runs?botOnly=true status=%d body=%v", codeBotOnly, envBotOnly)
		}
		idsBotOnly := extractIDs(envBotOnly)
		if len(idsBotOnly) != 2 || idsBotOnly[0] != string(runA.ID) || idsBotOnly[1] != string(runB.ID) {
			t.Fatalf("GET /runs?botOnly=true = %v, want [%s %s] (must exclude standalone %s)", idsBotOnly, runA.ID, runB.ID, runStandalone.ID)
		}
	})
}
