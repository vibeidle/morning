package http

import (
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	chatservice "github.com/vibeidle/morning/internal/morning/service/chat"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
)

// TestChatConfigHasNoToolSelection pins AC-1 at the API: the first-turn tools are fixed, so the configuration neither
// returns a legacy saved selection nor accepts a new one.
func TestChatConfigHasNoToolSelection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		if err := store.SetSetting(t.Context(), "chat", `{"toolIDs":["current_time","search_channel_tools"]}`, ""); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{}))
		if err != nil {
			t.Fatal(err)
		}
		principal := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}
		accounts := &catalogAccounts{}
		accounts.principal.Store(principal)
		chat := chatservice.New(store, setting.New(store), accounts, aiservice.New(store, nil, registry, nil), nil, nil, registry, nil, nil)
		service := &Service{chat: chat, callTimeout: time.Second}
		router := gin.New()
		service.initChatRouter(router.Group("/api/v1/chat", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), principal))
		}))
		for _, step := range []struct {
			method, body string
			status       int
		}{
			{"GET", "", 200},
			{"PUT", `{"toolIDs":["current_time"]}`, 400},
			{"PUT", `{"toolIDs":[]}`, 400},
			{"PUT", `{"maxSteps":12}`, 200},
			{"PUT", `{"maxSteps":200}`, 200},
			{"PUT", `{"maxSteps":257}`, 400},
			{"GET", "", 200},
		} {
			status, envelope := callRunAPI(t, router, step.method, "/api/v1/chat/config", step.body)
			if status != step.status {
				t.Fatalf("%s %s: got %d %v, want %d", step.method, step.body, status, envelope, step.status)
			}
			if step.status == 200 {
				data, _ := envelope["data"].(map[string]any)
				if _, legacy := data["toolIDs"]; legacy {
					t.Errorf("%s %s: configuration still exposes toolIDs: %v", step.method, step.body, envelope)
				}
			}
		}
	})
}

func TestChatConfigReasoningContract(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		registry, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{}))
		if err != nil {
			t.Fatal(err)
		}
		principal := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}
		accounts := &catalogAccounts{}
		accounts.principal.Store(principal)
		chat := chatservice.New(store, setting.New(store), accounts, aiservice.New(store, nil, registry, nil), nil, nil, registry, nil, nil)
		service := &Service{chat: chat, callTimeout: time.Second}
		router := gin.New()
		service.initChatRouter(router.Group("/api/v1/chat", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), principal))
		}))

		steps := []struct {
			method, body  string
			status        int
			wantReasoning string
			wantFast      bool
		}{
			{"GET", "", 200, "", false},
			{"PUT", `{"reasoning":"minimal","fastMode":true}`, 200, "minimal", true},
			{"PUT", `{"reasoning":"xhigh"}`, 200, "xhigh", true},
			{"PUT", `{"reasoning":"max"}`, 200, "max", true},
			{"PUT", `{"reasoning":"high"}`, 200, "high", true},
			{"PUT", `{"maxSteps":10}`, 200, "high", true},
			{"PUT", `{"reasoning":null}`, 400, "", false},
			{"PUT", `{"fastMode":null}`, 400, "", false},
			{"PUT", `{"reasoning":"ultra"}`, 400, "", false},
			{"PUT", `{"reasoning":"persistent"}`, 400, "", false},
			{"PUT", `{"reasoning":"extreme"}`, 400, "", false},
			{"GET", "", 200, "high", true},
			{"PUT", `{"reasoning":"","fastMode":false}`, 200, "", false},
			{"PUT", `{"reasoning":"off"}`, 200, "off", false},
			{"GET", "", 200, "off", false},
		}
		for _, step := range steps {
			status, envelope := callRunAPI(t, router, step.method, "/api/v1/chat/config", step.body)
			if status != step.status {
				t.Fatalf("%s %s: got %d %v, want %d", step.method, step.body, status, envelope, step.status)
			}
			if step.status == 200 {
				data, _ := envelope["data"].(map[string]any)
				got, ok := data["reasoning"].(string)
				if !ok || got != step.wantReasoning {
					t.Fatalf("%s %s: reasoning = %#v (present=%v), want %q", step.method, step.body, data["reasoning"], ok, step.wantReasoning)
				}
				gotFast, okFast := data["fastMode"].(bool)
				if !okFast || gotFast != step.wantFast {
					t.Fatalf("%s %s: fastMode = %#v (present=%v), want %v", step.method, step.body, data["fastMode"], okFast, step.wantFast)
				}
			}
		}
	})
}

func TestChatConfigPermissionModeContract(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		registry, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{}))
		if err != nil {
			t.Fatal(err)
		}
		adminPrincipal := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}
		nonAdminPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_01j9nonadmin000000000001", Admin: false})
		accounts := &catalogAccounts{}
		accounts.principal.Store(adminPrincipal)
		chat := chatservice.New(store, setting.New(store), accounts, aiservice.New(store, nil, registry, nil), nil, nil, registry, nil, nil)
		service := &Service{chat: chat, callTimeout: time.Second}
		router := gin.New()
		service.initChatRouter(router.Group("/api/v1/chat", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), accounts.principal.Load()))
		}))

		steps := []struct {
			method, body string
			status       int
			wantMode     string
		}{
			{"GET", "", 200, "standard"},
			{"PUT", `{"permissionMode":"read_only"}`, 200, "read_only"},
			{"PUT", `{"maxSteps":12}`, 200, "read_only"},
			{"PUT", `{"permissionMode":"full_access"}`, 200, "full_access"},
			{"PUT", `{"permissionMode":"invalid"}`, 400, ""},
			{"PUT", `{"permissionMode":null}`, 400, ""},
			{"GET", "", 200, "full_access"},
			{"PUT", `{"permissionMode":""}`, 200, "standard"},
			{"GET", "", 200, "standard"},
		}
		for _, step := range steps {
			status, envelope := callRunAPI(t, router, step.method, "/api/v1/chat/config", step.body)
			if status != step.status {
				t.Fatalf("%s %s: got %d %v, want %d", step.method, step.body, status, envelope, step.status)
			}
			if step.status == 200 {
				data, _ := envelope["data"].(map[string]any)
				got, ok := data["permissionMode"].(string)
				if !ok || got != step.wantMode {
					t.Fatalf("%s %s: permissionMode = %#v (present=%v), want %q", step.method, step.body, data["permissionMode"], ok, step.wantMode)
				}
			}
		}

		accounts.principal.Store(nonAdminPrincipal)
		status, envelope := callRunAPI(t, router, "PUT", "/api/v1/chat/config", `{"permissionMode":"full_access"}`)
		if status != 403 {
			t.Fatalf("non-admin PUT permissionMode: got %d %v, want 403", status, envelope)
		}
	})
}
