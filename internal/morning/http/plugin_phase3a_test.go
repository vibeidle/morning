package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPhase3ALayer2FullBindingFormulaAndPatchConfig(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, ws, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		plugins.SetAutoApprove(false)

		adminPrincipal := &auth.Principal{Subject: "policy-admin", Kind: auth.APIKey, APIKeyID: "policy-admin", Admin: true}
		adminWsCtx := auth.WithPrincipal(t.Context(), adminPrincipal)

		tbl1Res, err := ws.CreateTable(adminWsCtx, jsontext.Value(`{
			"path": "/data/projects.data",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Status", "kind": "select", "config": {"options": [{"name": "Open"}, {"name": "Done"}]}}
			]
		}`), "")
		if err != nil {
			t.Fatalf("create projects table: %v", err)
		}
		tbl1ID := tbl1Res.Items[0].NodeID
		tbl1Def, err := ws.ReadTable(adminWsCtx, jsontext.Value(`"/data/projects.data"`))
		if err != nil {
			t.Fatalf("read projects table: %v", err)
		}
		var statusFieldID string
		for _, f := range tbl1Def.Fields {
			if f.Name == "Status" {
				statusFieldID = string(f.ID)
			}
		}
		if statusFieldID == "" {
			t.Fatalf("missing Status field ID: %+v", tbl1Def.Fields)
		}

		ch1, err := store.EnsureChannel(t.Context(), "mock", "bound-ch1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(t.Context(), "mock", "unbound-ch2")
		if err != nil {
			t.Fatal(err)
		}

		dir := t.TempDir()
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-bindings",
				Version:     "1.0.0",
				Description: "Bindings and permission test plugin",
				UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Bindings"}}},
				Config:      jsontext.Value(`{"projectsTable":{"table":` + jsonQuote(string(tbl1ID)) + `,"fields":{"status":` + jsonQuote(statusFieldID) + `}}}`),
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"required": ["projectsTable"],
					"properties": {
						"projectsTable": {
							"type": "object",
							"format": "morning-table",
							"x-morning-access": "read",
							"x-morning-public": true,
							"x-morning-fields": [
								{"alias": "status", "kind": "select", "required": true}
							]
						},
						"workChannels": {
							"type": "array",
							"items": {"type": "string", "format": "morning-channel"},
							"x-morning-access": "read"
						},
						"weeklyGoal": {"type": "number", "default": 20}
					}
				}`),
			},
			Files: map[string][]byte{"index.html": []byte("<h1>Bindings</h1>")},
		}
		manifestBytes, err := json.Marshal(bundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeTestFile(dir, "plugin.json", manifestBytes); err != nil {
			t.Fatal(err)
		}
		if err := writeTestFile(dir, "index.html", bundle.Files["index.html"]); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.Install(managerCtx, model.PluginBundle{}, dir); err != nil {
			t.Fatalf("install dev sandboxed-ui plugin: %v", err)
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

		if w := do(http.MethodPost, "/api/v1/workspace/tables/"+string(tbl1ID)+"/rows/query", `{}`, "plugin:local-bindings"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "binding_required") {
			t.Fatalf("manifest default config must NOT grant table access: got %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodGet, "/api/v1/channels/"+string(ch1.ID), "", "plugin:local-bindings"); w.Code != http.StatusForbidden {
			t.Fatalf("unbound channel read must return 403 even for admin plugin view: got %d %s", w.Code, w.Body.String())
		}

		wCfg := do(http.MethodGet, "/api/v1/plugins/local-bindings/config", "", "")
		if wCfg.Code != http.StatusOK {
			t.Fatalf("GET config = %d %s", wCfg.Code, wCfg.Body.String())
		}
		var cfgEnvelope struct {
			Data PluginConfigResp `json:"data"`
		}
		if err := json.Unmarshal(wCfg.Body.Bytes(), &cfgEnvelope); err != nil {
			t.Fatal(err)
		}
		ver := cfgEnvelope.Data.ConfigVersion
		if ver == "" {
			t.Fatal("missing configVersion")
		}

		unconfirmedPatch := `{"config":{"projectsTable":{"table":` + jsonQuote(string(tbl1ID)) + `,"fields":{"status":` + jsonQuote(statusFieldID) + `}},"workChannels":[` + jsonQuote(string(ch1.ID)) + `]},"ifMatchConfigVersion":` + jsonQuote(ver) + `}`
		if w := do(http.MethodPatch, "/api/v1/plugins/local-bindings/config", unconfirmedPatch, ""); w.Code != http.StatusOK {
			t.Fatalf("PATCH config = %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodPost, "/api/v1/workspace/tables/"+string(tbl1ID)+"/rows/query", `{}`, "plugin:local-bindings"); w.Code != http.StatusForbidden {
			t.Fatalf("plugin without library.read must return 403: got %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodPatch, "/api/v1/plugins/local-bindings/config", unconfirmedPatch, ""); w.Code != http.StatusConflict {
			t.Fatalf("stale ifMatchConfigVersion must return 409 Conflict, got %d %s", w.Code, w.Body.String())
		}

		bundle.Manifest.Permissions = []string{model.PluginPermLibraryRead, model.PluginPermChannelsRead}
		readPermBytes, err := json.Marshal(bundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeTestFile(dir, "plugin.json", readPermBytes); err != nil {
			t.Fatal(err)
		}
		if w := do(http.MethodPost, "/api/v1/workspace/tables/"+string(tbl1ID)+"/rows/query", `{}`, "plugin:local-bindings"); w.Code != http.StatusForbidden {
			t.Fatalf("unapproved library.read upgrade must return 403 approval_required: got %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodPost, "/api/v1/plugins/local-bindings/approve", `{}`, ""); w.Code != http.StatusOK {
			t.Fatalf("approve library.read upgrade = %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodPost, "/api/v1/workspace/tables/"+string(tbl1ID)+"/rows/query", `{}`, "plugin:local-bindings"); w.Code != http.StatusOK {
			t.Fatalf("library.read plugin table query must succeed: got %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodPost, "/api/v1/workspace/tables/"+string(tbl1ID)+"/rows", `{"rows":[{"Title":"Blocked Write"}]}`, "plugin:local-bindings"); w.Code != http.StatusForbidden {
			t.Fatalf("read-only library.read plugin must reject writes: got %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodGet, "/api/v1/channels/"+string(ch1.ID), "", "plugin:local-bindings"); w.Code != http.StatusOK {
			t.Fatalf("channels.read plugin channel read must succeed: got %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodGet, "/api/v1/channels/"+string(ch2.ID), "", "plugin:local-bindings"); w.Code != http.StatusOK {
			t.Fatalf("channels.read plugin admin ch2 read must succeed: got %d %s", w.Code, w.Body.String())
		}

		bundle.Manifest.Permissions = []string{model.PluginPermLibraryWrite, model.PluginPermChannelsRead}
		escalatedBytes, err := json.Marshal(bundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeTestFile(dir, "plugin.json", escalatedBytes); err != nil {
			t.Fatal(err)
		}
		if w := do(http.MethodPost, "/api/v1/plugins/local-bindings/approve", `{}`, ""); w.Code != http.StatusOK {
			t.Fatalf("approve library.write upgrade = %d %s", w.Code, w.Body.String())
		}
		if w := do(http.MethodPost, "/api/v1/workspace/tables/"+string(tbl1ID)+"/rows", `{"rows":[{"Title":"Allowed Write"}]}`, "plugin:local-bindings"); w.Code != http.StatusOK {
			t.Fatalf("library.write plugin must allow table insert: got %d %s", w.Code, w.Body.String())
		}

		if w := do(http.MethodPatch, "/api/v1/plugins/local-bindings/config", `{"config":{"weeklyGoal":10}}`, "plugin:local-bindings"); w.Code != http.StatusForbidden {
			t.Fatalf("views must never reach PATCH /plugins/:name/config: got %d", w.Code)
		}
		if w := do(http.MethodPost, "/api/v1/plugins/local-bindings/approve", `{}`, "plugin:local-bindings"); w.Code != http.StatusForbidden {
			t.Fatalf("views must never reach POST /plugins/:name/approve: got %d", w.Code)
		}
	})
}

func TestPhase3AHTTPApproveEndpointForPrivilegedInstalledPlugin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		plugins.SetAutoApprove(false)
		adminPrincipal := &auth.Principal{Subject: "policy-admin", Kind: auth.APIKey, APIKeyID: "policy-admin", Admin: true}
		accounts.principal.Store(adminPrincipal)

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-priv-http",
				Version:     "1.0.0",
				Description: "Privileged exec plugin",
				Permissions: []string{model.PluginPermExec},
				Tools: map[string]model.PluginTool{
					"ping": {
						Description:  "Ping",
						Script:       "ping.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				UI: &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Priv"}}},
			},
			Files: map[string][]byte{
				"ping.js":    []byte(`export default () => ({pong: true})`),
				"index.html": []byte("<h1>Priv</h1>"),
			},
		}
		if _, err := plugins.Install(managerCtx, bundle, ""); err != nil {
			t.Fatalf("Install privileged package: %v", err)
		}
		row, err := store.PluginPackage(t.Context(), "local-priv-http")
		if err != nil || row.Enabled {
			t.Fatalf("newly installed privileged package must start disabled: row=%+v err=%v", row, err)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/v1/plugins/local-priv-http/approve", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer synthetic")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		svc.engine.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /approve = %d %s", w.Code, w.Body.String())
		}
		var resp struct {
			Data PluginApprovalResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.Data.Enabled || resp.Data.ApprovedBy == "" || resp.Data.ExecWarning != model.PluginExecWarningMessage {
			t.Fatalf("unexpected approval response: %+v", resp.Data)
		}
	})
}

func TestPhase3AM9ApproveEscalatedSourceUpdate(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		adminPrincipal := &auth.Principal{Subject: "policy-admin", Kind: auth.APIKey, APIKeyID: "policy-admin", Admin: true}
		accounts.principal.Store(adminPrincipal)

		srcDir := t.TempDir()
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-m9-src",
				Version:     "1.0.0",
				Description: "M9 source update test",
				Tools: map[string]model.PluginTool{
					"ping": {
						Description:  "Ping",
						Script:       "ping.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{"ping.js": []byte(`export default () => ({v:1})`)},
		}
		writeSource := func(b model.PluginBundle) {
			t.Helper()
			rawM, err := json.Marshal(b.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeTestFile(srcDir, "plugin.json", rawM); err != nil {
				t.Fatal(err)
			}
			for rel, data := range b.Files {
				if err := writeTestFile(srcDir, rel, data); err != nil {
					t.Fatal(err)
				}
			}
		}
		writeSource(bundle)
		if _, err := plugins.InstallSource(managerCtx, srcDir); err != nil {
			t.Fatal(err)
		}
		plugins.SetAutoApprove(false)

		bundle.Manifest.Version = "2.0.0"
		bundle.Manifest.Permissions = []string{model.PluginPermExec}
		bundle.Files["ping.js"] = []byte(`export default () => ({v:2})`)
		writeSource(bundle)

		do := func(method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		wCheck := do(http.MethodPost, "/api/v1/plugins/check-updates", `{}`)
		if wCheck.Code != http.StatusOK {
			t.Fatalf("check-updates = %d %s", wCheck.Code, wCheck.Body.String())
		}
		var checkEnv struct {
			Data PluginUpdatesResp `json:"data"`
		}
		if err := json.Unmarshal(wCheck.Body.Bytes(), &checkEnv); err != nil {
			t.Fatal(err)
		}
		upd := checkEnv.Data.Items["local-m9-src"]
		if upd.State != "available" || !upd.ApprovalRequired || upd.CandidateDigest == "" {
			t.Fatalf("expected escalated update metadata, got %+v", upd)
		}

		wBlocked := do(http.MethodPost, "/api/v1/plugins/update", `{"names":["local-m9-src"]}`)
		if wBlocked.Code != http.StatusForbidden || !strings.Contains(wBlocked.Body.String(), "plugin.approval_required") {
			t.Fatalf("unapproved escalated update = %d %s, want 403 plugin.approval_required", wBlocked.Code, wBlocked.Body.String())
		}

		wMismatch := do(http.MethodPost, "/api/v1/plugins/local-m9-src/approve", `{"expectedDigest":"0000000000000000000000000000000000000000000000000000000000000000","applySourceUpdate":true}`)
		if wMismatch.Code != http.StatusConflict {
			t.Fatalf("wrong expectedDigest = %d %s, want 409", wMismatch.Code, wMismatch.Body.String())
		}

		wApprove := do(http.MethodPost, "/api/v1/plugins/local-m9-src/approve", `{"expectedDigest":`+jsonQuote(upd.CandidateDigest)+`,"applySourceUpdate":true}`)
		if wApprove.Code != http.StatusOK {
			t.Fatalf("POST /approve source update = %d %s", wApprove.Code, wApprove.Body.String())
		}
		var approveEnv struct {
			Data PluginApprovalResp `json:"data"`
		}
		if err := json.Unmarshal(wApprove.Body.Bytes(), &approveEnv); err != nil {
			t.Fatal(err)
		}
		if approveEnv.Data.Digest != upd.CandidateDigest || !slices.Contains(approveEnv.Data.Capabilities.Permissions, model.PluginPermExec) || approveEnv.Data.ExecWarning != model.PluginExecWarningMessage {
			t.Fatalf("unexpected source update approval result: %+v", approveEnv.Data)
		}
	})
}

func writeTestFile(dir, name string, data []byte) error {
	return os.WriteFile(filepath.Join(dir, name), data, 0o600)
}
