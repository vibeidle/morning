package http

import (
	"context"
	"encoding/json/v2"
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
	chatservice "github.com/vibeidle/morning/internal/morning/service/chat"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type botTestAccounts struct{}

func (botTestAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

func TestBotHTTPCrudLifecycleAndDisabledChatReject(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		bots := botservice.New(store, nil, nil, taskservice.ReconcileBotSchedule)
		bots.SetWorkspace(ws)
		chats := chatservice.New(store, nil, botTestAccounts{}, nil, nil, nil, nil, nil, nil)
		svc := &Service{bots: bots, chat: chats, accounts: &stubAccountService{}, callTimeout: 5 * time.Second}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initBotRouter(api)
		svc.initChatRouter(api.Group("/chat", svc.requireChat))

		code, env := callRunAPI(t, router, "POST", "/api/v1/bots", `{"slug":"ops-bot","name":"Ops Bot"}`)
		if code != 400 {
			t.Fatalf("create bot with client slug status=%d want 400 body=%v", code, env)
		}

		code, env = callRunAPI(t, router, "POST", "/api/v1/bots", `{"name":"Ops Bot","avatar":"bot:indigo","soul":"# Ops Bot\nHandles daily operations.\nMore details."}`)
		if code != 200 {
			t.Fatalf("create bot status=%d body=%v", code, env)
		}
		data := env["data"].(map[string]any)
		botID := data["id"].(string)
		if data["slug"] != "Ops-Bot" || data["soulPath"] != "/bots/Ops-Bot/SOUL" || data["enabled"] != true || data["description"] != "Handles daily operations." || data["automationCount"] != float64(0) {
			t.Fatalf("unexpected bot create response: %v", data)
		}
		if _, hasStopEpoch := data["stopEpoch"]; hasStopEpoch {
			t.Fatalf("bot response must not expose stopEpoch: %v", data)
		}
		for _, removed := range []string{"allowedTools", "defaultOutboundMode", "budgetTokensPerHour", "maxTokensPerRun", "maxConcurrentRuns", "currentHourTokensUsed", "budgetExceeded", "usageUnavailable"} {
			if _, exists := data[removed]; exists {
				t.Fatalf("bot response must not expose removed field %q: %v", removed, data)
			}
		}

		code, env = callRunAPI(t, router, "POST", "/api/v1/bots", `{"name":"Ops Bot"}`)
		if code != 200 || env["data"].(map[string]any)["slug"] != "Ops-Bot-2" {
			t.Fatalf("duplicate name slug status=%d body=%v", code, env)
		}
		code, env = callRunAPI(t, router, "POST", "/api/v1/bots", `{"name":"客户支持"}`)
		if code != 200 {
			t.Fatalf("chinese name bot status=%d body=%v", code, env)
		}
		zhData := env["data"].(map[string]any)
		if zhData["slug"] != "客户支持" || zhData["soulPath"] != "/bots/客户支持/SOUL" {
			t.Fatalf("chinese name bot = %v, want slug=客户支持 soulPath=/bots/客户支持/SOUL", zhData)
		}

		mustJ := func(s string) sqltype.JSON {
			j, _ := sqltype.ParseJSON([]byte(s))
			return j
		}
		now := sqltype.NormalizeTime(time.Now())
		autoRow := model.Automation{
			ID: base.NewTaskID(), BotID: base.BotID(botID), Subject: auth.LocalAdmin, Name: "Ops Rule",
			Enabled: true, Trigger: "manual", Events: sqltype.StringList{}, PermissionMode: model.ChatPermissionStandard,
			Action: mustJ(`{"kind":"agent","prompt":"hi"}`), SessionRules: mustJ(`[]`), Senders: mustJ(`{}`), MessageFilters: mustJ(`[]`),
			CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateAutomation(ctx, &autoRow); err != nil {
			t.Fatal(err)
		}

		code, env = callRunAPI(t, router, "GET", "/api/v1/bots?enabled=true", "")
		if code != 200 || len(env["data"].(map[string]any)["items"].([]any)) != 3 {
			t.Fatalf("list bots status=%d body=%v", code, env)
		}
		var foundCount float64 = -1
		for _, raw := range env["data"].(map[string]any)["items"].([]any) {
			it := raw.(map[string]any)
			if it["id"] == botID {
				foundCount = it["automationCount"].(float64)
			}
		}
		if foundCount != 1 {
			t.Fatalf("list bots automationCount for %s = %v, want 1", botID, foundCount)
		}
		code, env = callRunAPI(t, router, "GET", "/api/v1/bots/"+botID, "")
		if code != 200 || env["data"].(map[string]any)["slug"] != "Ops-Bot" || env["data"].(map[string]any)["automationCount"] != float64(1) {
			t.Fatalf("get bot status=%d body=%v", code, env)
		}

		code, _ = callRunAPI(t, router, "PATCH", "/api/v1/bots/"+botID, `{"slug":"other"}`)
		if code != 400 {
			t.Fatalf("patch bot with slug status=%d want 400", code)
		}

		code, env = callRunAPI(t, router, "PATCH", "/api/v1/bots/"+botID, `{"name":"Ops Bot v2","description":"Updated ops"}`)
		if code != 200 {
			t.Fatalf("patch bot status=%d body=%v", code, env)
		}
		patched := env["data"].(map[string]any)
		if patched["name"] != "Ops Bot v2" || patched["description"] != "Updated ops" || patched["automationCount"] != float64(1) || patched["slug"] != "Ops-Bot" || patched["soulPath"] != "/bots/Ops-Bot/SOUL" {
			t.Fatalf("unexpected patched bot: %v", patched)
		}

		if err := store.DeleteAutomation(ctx, autoRow.ID); err != nil {
			t.Fatal(err)
		}

		body, _ := json.Marshal(map[string]any{"name": "Bot Thread", "botID": botID})
		code, env = callRunAPI(t, router, "POST", "/api/v1/chat/sessions", string(body))
		if code != 200 {
			t.Fatalf("create bot chat session status=%d body=%v", code, env)
		}
		sessData := env["data"].(map[string]any)
		sessID := sessData["id"].(string)
		if sessData["botID"] != botID {
			t.Fatalf("expected botID %s in chat session resp, got %v", botID, sessData)
		}

		code, env = callRunAPI(t, router, "DELETE", "/api/v1/bots/"+botID, "")
		if code != 409 {
			t.Fatalf("delete referenced bot status=%d want 409 body=%v", code, env)
		}
		conflictData := env["data"].(map[string]any)
		sessRefs := conflictData["chatSessionIDs"].([]any)
		if len(sessRefs) != 1 || sessRefs[0] != sessID {
			t.Fatalf("unexpected conflict references: %v", conflictData)
		}

		code, env = callRunAPI(t, router, "POST", "/api/v1/bots/"+botID+"/disable", "")
		if code != 200 {
			t.Fatalf("disable bot status=%d body=%v", code, env)
		}
		disableData := env["data"].(map[string]any)
		if _, hasEpoch := disableData["stopEpoch"]; hasEpoch {
			t.Fatalf("disable response must not expose stopEpoch: %v", disableData)
		}
		if disableData["bot"].(map[string]any)["enabled"] != false {
			t.Fatalf("unexpected disable resp: %v", disableData)
		}

		sendBody, _ := json.Marshal(map[string]any{"sessionID": sessID, "contents": []map[string]any{{"type": "text", "content": "hello"}}})
		code, env = callRunAPI(t, router, "POST", "/api/v1/chat/messages", string(sendBody))
		if code != 409 {
			t.Fatalf("send to disabled bot chat status=%d want 409 body=%v", code, env)
		}

		code, env = callRunAPI(t, router, "POST", "/api/v1/bots/"+botID+"/enable", "")
		if code != 200 || env["data"].(map[string]any)["bot"].(map[string]any)["enabled"] != true {
			t.Fatalf("enable bot status=%d body=%v", code, env)
		}

		if err := store.DeleteChatSession(ctx, sessID); err != nil {
			t.Fatal(err)
		}
		code, env = callRunAPI(t, router, "DELETE", "/api/v1/bots/"+botID, "")
		if code != 200 {
			t.Fatalf("delete unreferenced bot status=%d body=%v", code, env)
		}
	})
}
