package morning

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	api "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestAssembledAppViewerCallablePrivilegedPlugin(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)

		doRequest := func(method, path string, body any, bearer string, viewHeader string) *httptest.ResponseRecorder {
			t.Helper()
			var reader *strings.Reader
			if body != nil {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				reader = strings.NewReader(string(raw))
			} else {
				reader = strings.NewReader("")
			}
			req := httptest.NewRequest(method, path, reader)
			req.Header.Set("Content-Type", "application/json")
			if bearer != "" {
				req.Header.Set("Authorization", "Bearer "+bearer)
			} else {
				req = req.WithContext(auth.LocalContext(req.Context()))
			}
			if viewHeader != "" {
				req.Header.Set("X-Morning-View", viewHeader)
			}
			rec := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(rec, req)
			return rec
		}

		adminCall := func(name string, args any) string {
			t.Helper()
			out := doRequest(http.MethodPost, "/api/v1/call", map[string]any{"name": name, "args": args}, "", "")
			if out.Code != http.StatusOK {
				t.Fatalf("admin call %s failed: %d %s", name, out.Code, out.Body.String())
			}
			var wire struct {
				Data api.CallFunctionResp `json:"data"`
			}
			if err := json.Unmarshal(out.Body.Bytes(), &wire); err != nil {
				t.Fatal(err)
			}
			return wire.Data.Output
		}

		keyRec := doRequest(http.MethodPost, "/api/v1/apikeys", map[string]any{
			"name":          "viewer-m5",
			"workspaceRead": true,
		}, "", "")
		if keyRec.Code != http.StatusCreated {
			t.Fatalf("create viewer api key: %d %s", keyRec.Code, keyRec.Body.String())
		}
		var createdKey struct {
			Data struct {
				Key string `json:"key"`
			} `json:"data"`
		}
		if err := json.Unmarshal(keyRec.Body.Bytes(), &createdKey); err != nil || createdKey.Data.Key == "" {
			t.Fatalf("decode viewer key: %v %s", err, keyRec.Body.String())
		}
		viewerKey := createdKey.Data.Key

		adminCall("table.create", map[string]any{
			"op":        "create",
			"table":     "/Secret/unbound.data",
			"requestID": uuid.NewV7().String(),
			"fields": []map[string]any{
				{"name": "Secret", "kind": "text", "primary": true},
			},
		})
		adminCall("table.upsert", map[string]any{
			"table":     "/Secret/unbound.data",
			"requestID": uuid.NewV7().String(),
			"rows":      []map[string]any{{"Secret": "top-secret"}},
		})

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m5-viewer",
				Version:     "1.0.0",
				Description: "M5 viewer security test",
				Visibility:  model.PluginVisibilityWorkspace,
				Templates:   []string{"items.data"},
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{
						{ID: "main", Title: "M5 Viewer", Entry: "view.html"},
					},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"echo":         {ReadOnly: true, ViewerCallable: true},
							"list_items":   {ReadOnly: true, ViewerCallable: true},
							"admin_only":   {ReadOnly: true, ViewerCallable: false},
							"read_unbound": {ReadOnly: true, ViewerCallable: true},
							"call_mgmt":    {ReadOnly: true, ViewerCallable: true},
							"write_own":    {ReadOnly: false, ViewerCallable: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"view.html":  []byte(`<!doctype html><html><body><h1>M5</h1></body></html>`),
				"items.data": []byte(`{"name":"M5 Items","fields":[{"name":"Title","kind":"text","primary":true}]}`),
				"server.js": []byte(`
export function echo(input) { return { echoed: input.label ?? "" }; }
export function list_items() { return morning.call("table.query", { table: "/Plugins/m5-viewer/items.data", fields: ["Title"], limit: 20 }); }
export function admin_only(input) { return { echoed: input.label ?? "" }; }
export function read_unbound() { return morning.call("table.query", { table: "/Secret/unbound.data", fields: ["Secret"], limit: 20 }); }
export function call_mgmt() { return morning.call("apikey.list", {}); }
export function write_own() { return morning.call("table.upsert", { table: "/Plugins/m5-viewer/items.data", requestID: morning.context.requestID, rows: [{ Title: "sneaky" }] }); }
`),
			},
		}

		adminCall("plugin.install", map[string]any{"op": "install", "bundle": bundle})
		adminCall("table.upsert", map[string]any{
			"table":     "/Plugins/m5-viewer/items.data",
			"requestID": uuid.NewV7().String(),
			"rows":      []map[string]any{{"Title": "visible-item"}},
		})

		for _, viewHdr := range []string{"plugin:m5-viewer", ""} {
			echoOut := doRequest(http.MethodPost, "/api/v1/views/plugin/m5-viewer/call", map[string]any{
				"name": "echo",
				"args": map[string]any{"label": "hello-viewer"},
			}, viewerKey, viewHdr)
			if echoOut.Code != http.StatusOK || !strings.Contains(echoOut.Body.String(), "hello-viewer") {
				t.Fatalf("approved viewerCallable echo (viewHdr=%q) expected 200, got %d %s", viewHdr, echoOut.Code, echoOut.Body.String())
			}

			listOut := doRequest(http.MethodPost, "/api/v1/views/plugin/m5-viewer/call", map[string]any{
				"name": "list_items",
				"args": map[string]any{},
			}, viewerKey, viewHdr)
			if listOut.Code != http.StatusOK || !strings.Contains(listOut.Body.String(), "visible-item") {
				t.Fatalf("approved viewerCallable list_items (viewHdr=%q) expected 200 with own table row, got %d %s", viewHdr, listOut.Code, listOut.Body.String())
			}

			nonViewerOut := doRequest(http.MethodPost, "/api/v1/views/plugin/m5-viewer/call", map[string]any{
				"name": "admin_only",
				"args": map[string]any{},
			}, viewerKey, viewHdr)
			if nonViewerOut.Code != http.StatusForbidden {
				t.Fatalf("non-viewerCallable function (viewHdr=%q) expected 403, got %d %s", viewHdr, nonViewerOut.Code, nonViewerOut.Body.String())
			}

			unboundOut := doRequest(http.MethodPost, "/api/v1/views/plugin/m5-viewer/call", map[string]any{
				"name": "read_unbound",
				"args": map[string]any{},
			}, viewerKey, viewHdr)
			if unboundOut.Code != http.StatusForbidden {
				t.Fatalf("viewerCallable reading unbound table (viewHdr=%q) expected 403, got %d %s", viewHdr, unboundOut.Code, unboundOut.Body.String())
			}

			mgmtOut := doRequest(http.MethodPost, "/api/v1/views/plugin/m5-viewer/call", map[string]any{
				"name": "call_mgmt",
				"args": map[string]any{},
			}, viewerKey, viewHdr)
			if mgmtOut.Code != http.StatusForbidden {
				t.Fatalf("viewerCallable calling management tool apikey.list (viewHdr=%q) expected 403, got %d %s", viewHdr, mgmtOut.Code, mgmtOut.Body.String())
			}

			writeOut := doRequest(http.MethodPost, "/api/v1/views/plugin/m5-viewer/call", map[string]any{
				"name": "write_own",
				"args": map[string]any{},
			}, viewerKey, viewHdr)
			if writeOut.Code != http.StatusForbidden {
				t.Fatalf("viewerCallable writing own table as non-admin (viewHdr=%q) expected 403, got %d %s", viewHdr, writeOut.Code, writeOut.Body.String())
			}
		}

		if err := app.database.Write().Exec(`UPDATE plugin_packages SET approved_by = '', approved_capabilities_json = NULL WHERE name = ?`, "m5-viewer").Error; err != nil {
			t.Fatalf("clear approval state: %v", err)
		}

		unapprovedEcho := doRequest(http.MethodPost, "/api/v1/views/plugin/m5-viewer/call", map[string]any{
			"name": "echo",
			"args": map[string]any{"label": "should-fail"},
		}, viewerKey, "plugin:m5-viewer")
		if unapprovedEcho.Code != http.StatusForbidden {
			t.Fatalf("unapproved privileged+workspace plugin expected 403, got %d %s", unapprovedEcho.Code, unapprovedEcho.Body.String())
		}
	})
}
