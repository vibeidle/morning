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

func TestPhase5HTTPBoardExportInUseAndCatalog(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, ws, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		adminPrincipal := &auth.Principal{Subject: "policy-admin", Kind: auth.APIKey, APIKeyID: "policy-admin", Admin: true}
		viewerPrincipal := &auth.Principal{Subject: "ws-viewer", Kind: auth.APIKey, APIKeyID: "ws-viewer", WorkspaceRead: true}
		adminWsCtx := auth.WithPrincipal(t.Context(), adminPrincipal)

		tblRes, err := ws.CreateTable(adminWsCtx, jsontext.Value(`{
			"path": "/data/kpi.data",
			"fields": [{"name": "Metric", "kind": "text", "primary": true}]
		}`), "")
		if err != nil {
			t.Fatalf("create kpi table: %v", err)
		}
		tableID := string(tblRes.Items[0].NodeID)

		chatCtx := morningtool.WithAccess(managerCtx, morningtool.Access{
			ChatSessionID: "chat_http_5",
			ChatMessageID: "msg_http_5",
			Subject:       "policy-admin",
			Management:    true,
		})
		created, err := plugins.CreateLocal(chatCtx, pluginservice.PluginCreateInput{
			Name:        "kpi-board",
			Title:       "KPI Board",
			Permissions: []string{model.PluginPermLibraryRead},
			Visibility:  model.PluginVisibilityWorkspace,
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Title: "KPIs", Board: "board.json"}},
			},
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"properties": {
					"kpiTable": {
						"type": "object",
						"title": "KPI Table",
						"format": "morning-table",
						"x-morning-access": "read",
						"x-morning-public": true
					}
				}
			}`),
			Files: map[string]string{
				"board.json": `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Total","span":6,"op":"count","tableID":{"$config":"kpiTable"}}]}`,
			},
		})
		if err != nil {
			t.Fatalf("CreateLocal kpi-board: %v", err)
		}

		doAs := func(p *auth.Principal, method, path, body, viewHeader string) *httptest.ResponseRecorder {
			t.Helper()
			accounts.principal.Store(p)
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

		wGet := doAs(viewerPrincipal, http.MethodGet, "/api/v1/plugins/kpi-board/board/main", "", "")
		if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), `"binding_required"`) {
			t.Fatalf("viewer GET board expected 200 binding_required, got %d %s", wGet.Code, wGet.Body.String())
		}

		if wView := doAs(adminPrincipal, http.MethodGet, "/api/v1/plugins/kpi-board/board/main", "", "plugin:kpi-board"); wView.Code != http.StatusForbidden {
			t.Fatalf("X-Morning-View GET board must return 403, got %d", wView.Code)
		}

		if wPutViewer := doAs(viewerPrincipal, http.MethodPut, "/api/v1/plugins/kpi-board/board/main", `{"ifMatchDigest":"x","board":{"version":1,"widgets":[]}}`, ""); wPutViewer.Code != http.StatusForbidden {
			t.Fatalf("viewer PUT board must return 403, got %d", wPutViewer.Code)
		}

		putBody, _ := json.Marshal(map[string]any{
			"ifMatchDigest": created.Digest,
			"board": map[string]any{
				"version": 1,
				"widgets": []map[string]any{
					{"id": "w1", "type": "kpi", "title": "Updated KPI", "span": 6, "op": "count", "tableID": tableID},
				},
			},
		})
		wPut := doAs(adminPrincipal, http.MethodPut, "/api/v1/plugins/kpi-board/board/main", string(putBody), "")
		if wPut.Code != http.StatusOK || !strings.Contains(wPut.Body.String(), "Updated KPI") {
			t.Fatalf("admin PUT board expected 200, got %d %s", wPut.Code, wPut.Body.String())
		}

		wExport := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/kpi-board/export", `{"format":"json"}`, "")
		if wExport.Code != http.StatusOK || !strings.Contains(wExport.Body.String(), `"warnings"`) {
			t.Fatalf("POST export expected 200 with warnings, got %d %s", wExport.Code, wExport.Body.String())
		}

		if wPin := doAs(adminPrincipal, http.MethodPut, "/api/v1/plugins/kpi-board/pin", `{"pinnedPages":["main"]}`, ""); wPin.Code != http.StatusOK {
			t.Fatalf("PUT pin: %d %s", wPin.Code, wPin.Body.String())
		}
		wInUse := doAs(adminPrincipal, http.MethodGet, "/api/v1/plugins/kpi-board/in-use", "", "")
		if wInUse.Code != http.StatusOK || !strings.Contains(wInUse.Body.String(), `"pinnedPages":1`) {
			t.Fatalf("GET in-use expected pinnedPages:1, got %d %s", wInUse.Code, wInUse.Body.String())
		}
		wMgmt := doAs(adminPrincipal, http.MethodGet, "/api/v1/plugins?management=true", "", "")
		if wMgmt.Code != http.StatusOK || !strings.Contains(wMgmt.Body.String(), `"inUse"`) || !strings.Contains(wMgmt.Body.String(), `"board":"board.json"`) {
			t.Fatalf("GET management list expected inUse and board field, got %d %s", wMgmt.Code, wMgmt.Body.String())
		}

		wConv := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/kpi-board/board/main/convert-to-code", "", "")
		if wConv.Code != http.StatusOK || !strings.Contains(wConv.Body.String(), `"sandboxed"`) && !strings.Contains(wConv.Body.String(), `"standard"`) {
			t.Fatalf("POST convert-to-code expected 200, got %d %s", wConv.Code, wConv.Body.String())
		}

		var legacyID string
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			n, cErr := tx.CreateNode("/Old Board", "dashboard", `{"version":1,"widgets":[]}`)
			if cErr != nil {
				return cErr
			}
			legacyID = string(n.ID)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		wMig := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/migrate-dashboard", `{"nodeID":"`+legacyID+`","name":"migrated-http-board"}`, "")
		if wMig.Code != http.StatusOK || !strings.Contains(wMig.Body.String(), `"migrated-http-board"`) {
			t.Fatalf("POST migrate-dashboard expected 200, got %d %s", wMig.Code, wMig.Body.String())
		}

		catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":1,"plugins":[{"name":"demo-pkg","spec":"github:acme/demo-pkg","version":"0.1.0","stars":5}]}`))
		}))
		defer catSrv.Close()
		plugins.SetCatalogSource(catSrv.URL)
		wCat := doAs(adminPrincipal, http.MethodGet, "/api/v1/plugins/catalog", "", "")
		if wCat.Code != http.StatusOK || !strings.Contains(wCat.Body.String(), `"demo-pkg"`) {
			t.Fatalf("GET catalog expected 200 demo-pkg, got %d %s", wCat.Code, wCat.Body.String())
		}
		plugins.SetCatalogSource("off")
		wCatOff := doAs(adminPrincipal, http.MethodGet, "/api/v1/plugins/catalog", "", "")
		if wCatOff.Code != http.StatusOK || !strings.Contains(wCatOff.Body.String(), `"disabled":true`) {
			t.Fatalf("GET catalog off expected disabled:true, got %d %s", wCatOff.Code, wCatOff.Body.String())
		}
	})
}
