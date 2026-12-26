package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func seedHTTPMCPServer(t *testing.T, store *db.Store, slug string) model.MCPServer {
	t.Helper()
	srv := model.MCPServer{
		ID:   base.NewMCPServerID(),
		Slug: slug,
		Name: "MCP " + slug,
		URL:  "http://127.0.0.1:9999/mcp/" + slug,
		Mode: model.MCPServerModeOnDemand,
	}
	if err := store.CreateMCPServer(t.Context(), &srv); err != nil {
		t.Fatalf("CreateMCPServer(%s): %v", slug, err)
	}
	return srv
}

func TestBotAndAutomationHTTPMCPBindings(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		bots := botservice.New(store, nil, nil, taskservice.ReconcileBotSchedule)
		bots.SetWorkspace(ws)
		tasks := taskservice.New(store, botTestAccounts{}, nil, nil, nil, nil, 0)
		t.Cleanup(tasks.Close)

		svc := &Service{bots: bots, automations: tasks, accounts: &stubAccountService{}, callTimeout: 5 * time.Second}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_mcp_bindings"}, "", auth.Verifiers{
			Bearer: func(context.Context, string) (*auth.Principal, error) {
				return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initBotRouter(api)
		svc.initAutomationRouter(api)

		srvA := seedHTTPMCPServer(t, store, "http-a")
		srvB := seedHTTPMCPServer(t, store, "http-b")

		code, env := callRunAPI(t, router, http.MethodPost, "/api/v1/bots", `{"name":"Plain Bot"}`)
		if code != http.StatusOK {
			t.Fatalf("create plain bot status=%d body=%v", code, env)
		}
		plainData := env["data"].(map[string]any)
		if rawBindings, ok := plainData["mcpBindings"].([]any); !ok || len(rawBindings) != 0 {
			t.Fatalf("plain bot mcpBindings = %#v, want non-null []", plainData["mcpBindings"])
		}

		createBotBody := fmt.Sprintf(`{"name":"MCP Bot","mcpBindings":[{"serverID":%q,"allTools":true},{"serverID":%q,"tools":["search","write"]}]}`, srvA.ID, srvB.ID)
		code, env = callRunAPI(t, router, http.MethodPost, "/api/v1/bots", createBotBody)
		if code != http.StatusOK {
			t.Fatalf("create bound bot status=%d body=%v", code, env)
		}
		botData := env["data"].(map[string]any)
		botID := botData["id"].(string)
		if got := botData["mcpBindings"].([]any); len(got) != 2 {
			t.Fatalf("created bot mcpBindings = %#v, want 2", got)
		}

		code, env = callRunAPI(t, router, http.MethodPatch, "/api/v1/bots/"+botID, `{"name":"MCP Bot v2"}`)
		if code != http.StatusOK {
			t.Fatalf("patch bot name status=%d body=%v", code, env)
		}
		if got := env["data"].(map[string]any)["mcpBindings"].([]any); len(got) != 2 {
			t.Fatalf("patch bot omit mcpBindings = %#v, want 2 preserved", got)
		}

		code, _ = callRunAPI(t, router, http.MethodPatch, "/api/v1/bots/"+botID, `{"mcpBindings":null}`)
		if code != http.StatusBadRequest {
			t.Fatalf("patch bot null mcpBindings status=%d want 400", code)
		}

		code, env = callRunAPI(t, router, http.MethodPatch, "/api/v1/bots/"+botID, `{"mcpBindings":[]}`)
		if code != http.StatusOK {
			t.Fatalf("patch bot clear mcpBindings status=%d body=%v", code, env)
		}
		if got, ok := env["data"].(map[string]any)["mcpBindings"].([]any); !ok || len(got) != 0 {
			t.Fatalf("cleared bot mcpBindings = %#v, want []", env["data"].(map[string]any)["mcpBindings"])
		}

		now := sqltype.NormalizeTime(time.Now())
		pluginBot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "http-plugin-bot",
			Name:        "HTTP Plugin Bot",
			Enabled:     true,
			OwnerPlugin: "demo-plugin",
			OwnerKey:    "main",
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := store.CreateBot(ctx, &pluginBot); err != nil {
			t.Fatal(err)
		}
		code, _ = callRunAPI(t, router, http.MethodPatch, "/api/v1/bots/"+string(pluginBot.ID), fmt.Sprintf(`{"mcpBindings":[{"serverID":%q,"allTools":true}]}`, srvA.ID))
		if code != http.StatusBadRequest {
			t.Fatalf("patch plugin bot mcpBindings status=%d want 400", code)
		}
		code, _ = callRunAPI(t, router, http.MethodPatch, "/api/v1/bots/"+string(pluginBot.ID), `{"mcpBindings":[]}`)
		if code != http.StatusBadRequest {
			t.Fatalf("patch plugin bot empty mcpBindings status=%d want 400", code)
		}
		code, env = callRunAPI(t, router, http.MethodPatch, "/api/v1/bots/"+string(pluginBot.ID), `{"model":"provider/model-1"}`)
		if code != http.StatusOK || env["data"].(map[string]any)["model"] != "provider/model-1" {
			t.Fatalf("patch plugin bot model status=%d body=%v", code, env)
		}

		code, env = callRunAPI(t, router, http.MethodPost, "/api/v1/automations", `{"name":"Plain Auto","action":{"kind":"script","code":"export default () => ({})"}}`)
		if code != http.StatusOK {
			t.Fatalf("create plain auto status=%d body=%v", code, env)
		}
		plainAutoData := env["data"].(map[string]any)
		if rawBindings, ok := plainAutoData["mcpBindings"].([]any); !ok || len(rawBindings) != 0 {
			t.Fatalf("plain auto mcpBindings = %#v, want non-null []", plainAutoData["mcpBindings"])
		}

		createAutoBody := fmt.Sprintf(`{"name":"MCP Auto","action":{"kind":"script","code":"export default () => ({})"},"mcpBindings":[{"serverID":%q,"tools":["query"]}]}`, srvA.ID)
		code, env = callRunAPI(t, router, http.MethodPost, "/api/v1/automations", createAutoBody)
		if code != http.StatusOK {
			t.Fatalf("create bound auto status=%d body=%v", code, env)
		}
		autoData := env["data"].(map[string]any)
		autoID := autoData["id"].(string)
		if got := autoData["mcpBindings"].([]any); len(got) != 1 {
			t.Fatalf("created auto mcpBindings = %#v, want 1", got)
		}

		code, env = callRunAPI(t, router, http.MethodPut, "/api/v1/automations/"+autoID, `{"name":"MCP Auto v2"}`)
		if code != http.StatusOK {
			t.Fatalf("put auto name status=%d body=%v", code, env)
		}
		if got := env["data"].(map[string]any)["mcpBindings"].([]any); len(got) != 1 {
			t.Fatalf("put auto omit mcpBindings = %#v, want 1 preserved", got)
		}

		code, env = callRunAPI(t, router, http.MethodPut, "/api/v1/automations/"+autoID, `{"mcpBindings":[]}`)
		if code != http.StatusOK {
			t.Fatalf("put auto clear mcpBindings status=%d body=%v", code, env)
		}
		if got, ok := env["data"].(map[string]any)["mcpBindings"].([]any); !ok || len(got) != 0 {
			t.Fatalf("cleared auto mcpBindings = %#v, want []", env["data"].(map[string]any)["mcpBindings"])
		}

		upsertBody := fmt.Sprintf(`{"dedupKey":"http-upsert-mcp","name":"Upsert Auto","action":{"kind":"script","code":"export default () => ({})"},"mcpBindings":[{"serverID":%q,"allTools":true}]}`, srvB.ID)
		code, env = callRunAPI(t, router, http.MethodPut, "/api/v1/automations", upsertBody)
		if code != http.StatusOK {
			t.Fatalf("upsert auto create status=%d body=%v", code, env)
		}
		if got := env["data"].(map[string]any)["mcpBindings"].([]any); len(got) != 1 {
			t.Fatalf("upsert create mcpBindings = %#v, want 1", got)
		}
		code, env = callRunAPI(t, router, http.MethodPut, "/api/v1/automations", `{"dedupKey":"http-upsert-mcp","name":"Upsert Auto v2"}`)
		if code != http.StatusOK {
			t.Fatalf("upsert auto preserve status=%d body=%v", code, env)
		}
		if got := env["data"].(map[string]any)["mcpBindings"].([]any); len(got) != 1 {
			t.Fatalf("upsert preserve mcpBindings = %#v, want 1", got)
		}
		code, env = callRunAPI(t, router, http.MethodPut, "/api/v1/automations", `{"dedupKey":"http-upsert-mcp","name":"Upsert Auto v3","mcpBindings":[]}`)
		if code != http.StatusOK {
			t.Fatalf("upsert auto clear status=%d body=%v", code, env)
		}
		if got, ok := env["data"].(map[string]any)["mcpBindings"].([]any); !ok || len(got) != 0 {
			t.Fatalf("upsert clear mcpBindings = %#v, want []", env["data"].(map[string]any)["mcpBindings"])
		}

		mustJ := func(v any) sqltype.JSON {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			j, err := sqltype.ParseJSON(b)
			if err != nil {
				t.Fatal(err)
			}
			return j
		}
		pluginAuto := model.Automation{
			ID:             base.NewTaskID(),
			OwnerPlugin:    "demo-plugin",
			DedupKey:       "plugin:demo-plugin:auto",
			Subject:        auth.LocalAdmin,
			Name:           "HTTP Plugin Auto",
			Trigger:        "manual",
			Events:         sqltype.StringList{},
			SessionRules:   mustJ([]model.SessionRules{}),
			MessageFilters: mustJ([]model.MessageFilter{}),
			Senders:        mustJ(model.SenderSelection{}),
			Action:         mustJ(model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			PermissionMode: model.ChatPermissionStandard,
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := store.CreateAutomation(ctx, &pluginAuto); err != nil {
			t.Fatal(err)
		}
		code, _ = callRunAPI(t, router, http.MethodPut, "/api/v1/automations/"+string(pluginAuto.ID), fmt.Sprintf(`{"mcpBindings":[{"serverID":%q,"allTools":true}]}`, srvA.ID))
		if code != http.StatusBadRequest {
			t.Fatalf("put plugin auto mcpBindings status=%d want 400", code)
		}
		code, _ = callRunAPI(t, router, http.MethodPut, "/api/v1/automations/"+string(pluginAuto.ID), `{"enabled":false,"mcpBindings":[]}`)
		if code != http.StatusBadRequest {
			t.Fatalf("put plugin auto enabled+mcpBindings status=%d want 400", code)
		}
	})
}
