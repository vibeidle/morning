package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPhase3BHTTPAuthoringForkUndoPinMountsAndBindingRequired(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, ws, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		adminPrincipal := &auth.Principal{Subject: "policy-admin", Kind: auth.APIKey, APIKeyID: "policy-admin", Admin: true}
		adminWsCtx := auth.WithPrincipal(t.Context(), adminPrincipal)

		tblRes, err := ws.CreateTable(adminWsCtx, jsontext.Value(`{
			"path": "/data/sales.data",
			"fields": [
				{"name": "Deal", "kind": "text", "primary": true},
				{"name": "Amount", "kind": "number"}
			]
		}`), "")
		if err != nil {
			t.Fatalf("create sales table: %v", err)
		}
		tableID := string(tblRes.Items[0].NodeID)

		chatCtx := morningtool.WithAccess(managerCtx, morningtool.Access{
			ChatSessionID: "chat_http_3b",
			ChatMessageID: "msg_http_1",
			Subject:       "policy-admin",
			Management:    true,
		})
		created, err := plugins.CreateLocal(chatCtx, pluginservice.PluginCreateInput{
			Name:              "sales-board",
			Title:             "Sales Board",
			Permissions:       []string{model.PluginPermLibraryRead},
			InitialReadTables: []string{tableID},
			UI: &model.PluginUI{
				Pages:   []model.PluginUIPage{{ID: "main", Title: "Main", Entry: "src/index.html"}},
				Panels:  []model.PluginUIPanel{{ID: "card", Slot: "entity.detail", Title: "Card", Entry: "src/index.html"}},
				Actions: []model.PluginUIAction{{ID: "act", Placement: "table.toolbar", Title: "Act", Open: "main"}},
			},
			Files: map[string]string{
				"src/index.html": `<!doctype html><html><body><h1>Sales v1</h1></body></html>`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal: %v", err)
		}

		do := func(method, path, body, viewHeader string) *httptest.ResponseRecorder {
			t.Helper()
			accounts.principal.Store(adminPrincipal)
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			if viewHeader != "" {
				req.Header.Set("X-Morning-View", viewHeader)
			}
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		wCfg := do(http.MethodGet, "/api/v1/plugins/sales-board/config", "", "")
		if wCfg.Code != http.StatusOK {
			t.Fatalf("GET config: %d %s", wCfg.Code, wCfg.Body.String())
		}
		var cfgResp struct {
			Data PluginConfigResp `json:"data"`
		}
		if err := json.Unmarshal(wCfg.Body.Bytes(), &cfgResp); err != nil {
			t.Fatal(err)
		}

		patchBody, _ := json.Marshal(map[string]any{
			"config":               cfgResp.Data.Config,
			"ifMatchConfigVersion": cfgResp.Data.ConfigVersion,
		})
		if w := do(http.MethodPatch, "/api/v1/plugins/sales-board/config", string(patchBody), ""); w.Code != http.StatusOK {
			t.Fatalf("PATCH config: %d %s", w.Code, w.Body.String())
		}

		if w := do(http.MethodPost, "/api/v1/workspace/tables/"+tableID+"/rows/query", `{"limit":10}`, "plugin:sales-board"); w.Code != http.StatusOK {
			t.Fatalf("expected 200 with library.read permission, got %d %s", w.Code, w.Body.String())
		}

		if w := do(http.MethodPut, "/api/v1/plugins/sales-board/pin", `{"pinnedPages":["main"]}`, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"main"`) {
			t.Fatalf("PUT pin: %d %s", w.Code, w.Body.String())
		}

		if w := do(http.MethodPut, "/api/v1/plugins/sales-board/mounts", `{"panels":[{"panelID":"card","slot":"entity.detail"}],"actions":[{"actionID":"act","placement":"table.toolbar"}]}`, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"card"`) || !strings.Contains(w.Body.String(), `"act"`) {
			t.Fatalf("PUT mounts: %d %s", w.Code, w.Body.String())
		}

		edited, err := plugins.EditLocal(chatCtx, pluginservice.PluginEditInput{
			Name:          "sales-board",
			IfMatchDigest: created.Digest,
			Summary:       "Bump heading to v2",
			Ops:           []pluginservice.PluginEditOp{{Op: "replace", Path: "src/index.html", OldText: "Sales v1", NewText: "Sales v2"}},
		})
		if err != nil {
			t.Fatalf("EditLocal: %v", err)
		}

		wUndo := do(http.MethodPost, "/api/v1/plugins/sales-board/undo", "", "")
		if wUndo.Code != http.StatusOK {
			t.Fatalf("POST undo: %d %s", wUndo.Code, wUndo.Body.String())
		}
		var undoResp struct {
			Data PluginUndoResp `json:"data"`
		}
		_ = json.Unmarshal(wUndo.Body.Bytes(), &undoResp)
		if undoResp.Data.Digest == edited.Digest || undoResp.Data.Digest != created.Digest {
			t.Fatalf("expected undo to restore initial digest %s, got %+v", created.Digest, undoResp.Data)
		}

		if w := do(http.MethodPost, "/api/v1/plugins/sales-board/fork", `{"newName":"sales-board-v2"}`, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sales-board-v2"`) {
			t.Fatalf("POST fork: %d %s", w.Code, w.Body.String())
		}

		for _, blockedPath := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/api/v1/plugins/sales-board/fork"},
			{http.MethodPost, "/api/v1/plugins/sales-board/undo"},
			{http.MethodPut, "/api/v1/plugins/sales-board/pin"},
			{http.MethodPut, "/api/v1/plugins/sales-board/mounts"},
		} {
			if w := do(blockedPath.method, blockedPath.path, `{}`, "plugin:sales-board"); w.Code != http.StatusForbidden {
				t.Fatalf("view request to %s %s must return 403, got %d", blockedPath.method, blockedPath.path, w.Code)
			}
		}
	})
}
