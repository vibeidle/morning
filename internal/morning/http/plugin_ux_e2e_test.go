package http

import (
	"bytes"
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
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func writeDiskPlugin(t *testing.T, dir, manifestJSON string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPluginInstallUXAutoManagedDevGuardAndApprovedDigest(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, _, _, managerCtx := newViewPolicyTestEnv(t, store, h)
		plugins.SetAutoApprove(false)
		adminPrincipal := &auth.Principal{Subject: "ux-admin", Kind: auth.APIKey, APIKeyID: "ux-admin", Admin: true}
		viewerPrincipal := &auth.Principal{Subject: "ux-viewer", Kind: auth.APIKey, APIKeyID: "ux-viewer", WorkspaceRead: true}

		doAs := func(p *auth.Principal, method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			accounts.principal.Store(p)
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		accounts.principal.Store(adminPrincipal)
		chatCtx := morningtool.WithAccess(managerCtx, morningtool.Access{
			ChatSessionID: "chat_ux_1",
			ChatMessageID: "msg_ux_1",
			Subject:       "ux-admin",
			Management:    true,
		})
		created, err := plugins.CreateLocal(chatCtx, pluginservice.PluginCreateInput{
			Name:  "local-keep-or-del",
			Title: "Local Keep Or Del",
			UI:    &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
			Files: map[string]string{"index.html": "<h1>Local</h1>"},
		})
		if err != nil {
			t.Fatalf("CreateLocal: %v", err)
		}
		pluginsDir := filepath.Dir(created.DirPath)

		leftoverDir := filepath.Join(pluginsDir, "leftover-app")
		writeDiskPlugin(t, leftoverDir, `{
			"name": "leftover-app",
			"version": "0.2.0",
			"description": "Leftover app",
			"ui": {"pages": [{"id": "main", "entry": "index.html", "title": "Leftover"}]}
		}`, map[string]string{"index.html": "<h1>Old</h1>"})
		if err := os.MkdirAll(filepath.Join(leftoverDir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}

		invalidNameDir := filepath.Join(pluginsDir, "sample.old")
		writeDiskPlugin(t, invalidNameDir, `{"name":"sample-connector","version":"1.0.0","description":"bad"}`, nil)

		devDir := filepath.Join(t.TempDir(), "dev-inside")
		writeDiskPlugin(t, devDir, `{
			"name": "dev-inside",
			"version": "1.0.0",
			"permissions": ["exec"],
			"description": "Dev plugin with exec",
			"ui": {
				"pages": [{"id": "main", "entry": "index.html", "title": "Dev Inside"}],
				"server": {
					"entry": "server.js",
					"handlers": {"ping": {"readOnly": true, "viewerCallable": true}}
				}
			}
		}`, map[string]string{
			"server.js":  `export function ping() { return { ok: true }; }`,
			"index.html": `<h1>Dev Inside</h1>`,
		})

		wPreviewDev := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/validate", `{"source":`+jsonQuote(devDir)+`}`)
		if wPreviewDev.Code != http.StatusOK {
			t.Fatalf("validate devDir = %d %s", wPreviewDev.Code, wPreviewDev.Body.String())
		}
		var devPrev struct {
			Data PluginPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(wPreviewDev.Body.Bytes(), &devPrev); err != nil {
			t.Fatal(err)
		}
		if devPrev.Data.Digest == "" || devPrev.Data.ApprovedCapabilities == nil || !slices.Contains(devPrev.Data.ApprovedCapabilities.Permissions, model.PluginPermExec) {
			t.Fatalf("expected full approvedCapabilities + digest in preview, got %+v", devPrev.Data)
		}
		if len(devPrev.Data.ApprovedCapabilities.ServerHandlers) != 1 || !devPrev.Data.ApprovedCapabilities.ServerHandlers[0].ViewerCallable {
			t.Fatalf("expected viewerCallable server handler in preview approvedCapabilities, got %+v", devPrev.Data.ApprovedCapabilities.ServerHandlers)
		}

		wDevBadSource := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/install", `{"source":"npm:demo-pkg","mode":"dev"}`)
		if wDevBadSource.Code != http.StatusBadRequest {
			t.Fatalf("dev mode on non-local source expected 400, got %d %s", wDevBadSource.Code, wDevBadSource.Body.String())
		}

		wDevInstall := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/install", `{"source":`+jsonQuote(devDir)+`,"mode":"dev","approvedDigest":`+jsonQuote(devPrev.Data.Digest)+`}`)
		if wDevInstall.Code != http.StatusOK {
			t.Fatalf("dev mode install with approvedDigest = %d %s", wDevInstall.Code, wDevInstall.Body.String())
		}

		wMgmt := doAs(adminPrincipal, http.MethodGet, "/api/v1/plugins?management=true", "")
		if wMgmt.Code != http.StatusOK {
			t.Fatalf("GET /plugins?management=true = %d %s", wMgmt.Code, wMgmt.Body.String())
		}
		var mgmtResp struct {
			Data PluginListResp `json:"data"`
		}
		if err := json.Unmarshal(wMgmt.Body.Bytes(), &mgmtResp); err != nil {
			t.Fatal(err)
		}
		byName := map[string]PluginResp{}
		for _, item := range mgmtResp.Data.Items {
			byName[item.Name] = item
		}
		foundDev := byName["dev-inside"]
		if foundDev.Name != "dev-inside" || !foundDev.Enabled || foundDev.ApprovalRequired || foundDev.Origin != "dev" || foundDev.DevDirectory != devDir || foundDev.Digest == "" {
			t.Fatalf("unexpected dev-inside management entry: %+v", foundDev)
		}
		foundLeftover, ok := byName["leftover-app"]
		if !ok || foundLeftover.Origin != model.PluginOriginLocal || foundLeftover.Enabled || !foundLeftover.HasGit {
			t.Fatalf("expected auto-discovered local leftover-app (enabled=false, hasGit=true), got %+v", foundLeftover)
		}
		if _, bad := byName["sample.old"]; bad {
			t.Fatalf("invalid package name dir must not be discovered: %+v", byName["sample.old"])
		}

		wViews := doAs(viewerPrincipal, http.MethodGet, "/api/v1/views/plugins", "")
		if wViews.Code != http.StatusOK || strings.Contains(wViews.Body.String(), devDir) {
			t.Fatalf("views/plugins must not expose devDirectory: %d %s", wViews.Code, wViews.Body.String())
		}

		srcV2 := t.TempDir()
		writeDiskPlugin(t, srcV2, `{
			"name": "leftover-app",
			"version": "1.0.0",
			"permissions": ["exec"],
			"description": "Fresh v2",
			"ui": {"pages": [{"id": "main", "entry": "index.html", "title": "Fresh"}]}
		}`, map[string]string{"index.html": "<h1>Fresh v2</h1>"})

		wConflict := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/install", `{"source":`+jsonQuote(srcV2)+`}`)
		if wConflict.Code != http.StatusConflict {
			t.Fatalf("expected 409 conflict against local plugin, got %d %s", wConflict.Code, wConflict.Body.String())
		}

		wDel := doAs(adminPrincipal, http.MethodDelete, "/api/v1/plugins/local-keep-or-del", "")
		if wDel.Code != http.StatusOK {
			t.Fatalf("DELETE local plugin = %d %s", wDel.Code, wDel.Body.String())
		}
		if _, err := os.Stat(created.DirPath); !os.IsNotExist(err) {
			t.Fatalf("managed local dir must be removed on uninstall, err=%v", err)
		}

		wDelDev := doAs(adminPrincipal, http.MethodDelete, "/api/v1/plugins/dev-inside", "")
		if wDelDev.Code != http.StatusOK {
			t.Fatalf("DELETE dev plugin = %d %s", wDelDev.Code, wDelDev.Body.String())
		}
		if _, err := os.Stat(devDir); err != nil {
			t.Fatalf("dev uninstall must NOT delete external dev directory: %v", err)
		}

		srcFresh := t.TempDir()
		writeDiskPlugin(t, srcFresh, `{
			"name": "fresh-exec-app",
			"version": "1.0.0",
			"permissions": ["exec"],
			"description": "Fresh exec app",
			"ui": {"pages": [{"id": "main", "entry": "index.html", "title": "Fresh"}]}
		}`, map[string]string{"index.html": "<h1>Fresh</h1>"})
		wPrevFresh := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/validate", `{"source":`+jsonQuote(srcFresh)+`}`)
		var prevFresh struct {
			Data PluginPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(wPrevFresh.Body.Bytes(), &prevFresh); err != nil {
			t.Fatal(err)
		}
		wMismatch := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/install", `{"source":`+jsonQuote(srcFresh)+`,"approvedDigest":"0000000000000000000000000000000000000000000000000000000000000000"}`)
		if wMismatch.Code != http.StatusConflict || !strings.Contains(wMismatch.Body.String(), "digest_mismatch") {
			t.Fatalf("expected 409 digest_mismatch, got %d %s", wMismatch.Code, wMismatch.Body.String())
		}
		wInstDisabled := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/install", `{"source":`+jsonQuote(srcFresh)+`}`)
		if wInstDisabled.Code != http.StatusOK {
			t.Fatalf("install without approvedDigest = %d %s", wInstDisabled.Code, wInstDisabled.Body.String())
		}
		rowBefore, err := store.PluginPackage(t.Context(), "fresh-exec-app")
		if err != nil || rowBefore.Enabled {
			t.Fatalf("exec plugin without approvedDigest must start disabled: %+v err=%v", rowBefore, err)
		}
		wReinstallApproved := doAs(adminPrincipal, http.MethodPost, "/api/v1/plugins/install", `{"source":`+jsonQuote(srcFresh)+`,"approvedDigest":`+jsonQuote(prevFresh.Data.Digest)+`}`)
		if wReinstallApproved.Code != http.StatusOK {
			t.Fatalf("reinstall with approvedDigest = %d %s", wReinstallApproved.Code, wReinstallApproved.Body.String())
		}
		rowAfter, err := store.PluginPackage(t.Context(), "fresh-exec-app")
		if err != nil || !rowAfter.Enabled || rowAfter.ApprovedBy == "" {
			t.Fatalf("expected enabled+approved after approvedDigest reinstall: %+v err=%v", rowAfter, err)
		}

		wToolApproved := doAs(adminPrincipal, http.MethodPost, "/api/v1/call", `{"name":"plugin.install","args":{"op":"install","source":`+jsonQuote(srcFresh)+`,"approvedDigest":`+jsonQuote(prevFresh.Data.Digest)+`}}`)
		if wToolApproved.Code == http.StatusOK && !bytes.Contains(wToolApproved.Body.Bytes(), []byte("Invalid plugin request")) {
			t.Fatalf("plugin.install tool must reject approvedDigest, got %d %s", wToolApproved.Code, wToolApproved.Body.String())
		}
	})
}
