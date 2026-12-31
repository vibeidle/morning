package http

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPluginDevUnapprovedHidesPinnedPagesUntilApproved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, accounts, plugins, _, _, _ := newViewPolicyTestEnv(t, store, h)
		plugins.SetAutoApprove(false)
		adminPrincipal := &auth.Principal{Subject: "dev-pin-admin", Kind: auth.APIKey, APIKeyID: "dev-pin-admin", Admin: true}

		doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			accounts.principal.Store(adminPrincipal)
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			svc.engine.ServeHTTP(w, req)
			return w
		}

		devDir := filepath.Join(t.TempDir(), "dev-exec-pin")
		writeDiskPlugin(t, devDir, `{
			"name": "dev-exec-pin",
			"version": "1.0.0",
			"permissions": ["exec"],
			"description": "Unapproved dev plugin with standalone page",
			"ui": {
				"pages": [{"id": "main", "entry": "index.html", "title": "Dev Exec Board"}]
			}
		}`, map[string]string{
			"index.html": "<!doctype html><html><body><h1>Dev Exec</h1></body></html>",
		})

		installBody, err := json.Marshal(map[string]any{
			"source": devDir,
			"mode":   "dev",
		})
		if err != nil {
			t.Fatal(err)
		}
		if w := doAdmin(http.MethodPost, "/api/v1/plugins/install", string(installBody)); w.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/plugins/install (dev): %d %s", w.Code, w.Body.String())
		}

		wViewsBefore := doAdmin(http.MethodGet, "/api/v1/views/plugins", "")
		if wViewsBefore.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/views/plugins before approval: %d %s", wViewsBefore.Code, wViewsBefore.Body.String())
		}
		var viewsBefore struct {
			Data PluginViewCatalogResp `json:"data"`
		}
		if err := json.Unmarshal(wViewsBefore.Body.Bytes(), &viewsBefore); err != nil {
			t.Fatal(err)
		}
		for _, item := range viewsBefore.Data.Items {
			if item.Name == "dev-exec-pin" {
				t.Fatalf("unapproved dev plugin must not appear in /api/v1/views/plugins: %+v", item)
			}
		}

		wMgmtBefore := doAdmin(http.MethodGet, "/api/v1/plugins?management=true", "")
		if wMgmtBefore.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/plugins?management=true before approval: %d %s", wMgmtBefore.Code, wMgmtBefore.Body.String())
		}
		var mgmtBefore struct {
			Data struct {
				Items []PluginResp `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(wMgmtBefore.Body.Bytes(), &mgmtBefore); err != nil {
			t.Fatal(err)
		}
		var beforeItem *PluginResp
		for i := range mgmtBefore.Data.Items {
			if mgmtBefore.Data.Items[i].Name == "dev-exec-pin" {
				beforeItem = &mgmtBefore.Data.Items[i]
				break
			}
		}
		if beforeItem == nil {
			t.Fatalf("expected dev-exec-pin in management list")
		}
		if !beforeItem.ApprovalRequired {
			t.Fatalf("expected approvalRequired=true before approval, got %+v", beforeItem)
		}
		if len(beforeItem.PinnedPages) != 0 {
			t.Fatalf("unapproved dev plugin must not expose pinnedPages before approval, got %v", beforeItem.PinnedPages)
		}

		approveBody, err := json.Marshal(map[string]any{
			"expectedDigest": beforeItem.Digest,
			"enable":         true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if w := doAdmin(http.MethodPost, "/api/v1/plugins/dev-exec-pin/approve", string(approveBody)); w.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/plugins/dev-exec-pin/approve: %d %s", w.Code, w.Body.String())
		}

		wViewsAfter := doAdmin(http.MethodGet, "/api/v1/views/plugins", "")
		if wViewsAfter.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/views/plugins after approval: %d %s", wViewsAfter.Code, wViewsAfter.Body.String())
		}
		var viewsAfter struct {
			Data PluginViewCatalogResp `json:"data"`
		}
		if err := json.Unmarshal(wViewsAfter.Body.Bytes(), &viewsAfter); err != nil {
			t.Fatal(err)
		}
		var viewItem *PluginViewCatalogItemResp
		for i := range viewsAfter.Data.Items {
			if viewsAfter.Data.Items[i].Name == "dev-exec-pin" {
				viewItem = &viewsAfter.Data.Items[i]
				break
			}
		}
		if viewItem == nil || !slices.Equal(viewItem.PinnedPages, []string{"main"}) {
			t.Fatalf("expected approved dev plugin in /api/v1/views/plugins with pinnedPages [main], got %+v", viewItem)
		}

		wMgmtAfter := doAdmin(http.MethodGet, "/api/v1/plugins?management=true", "")
		if wMgmtAfter.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/plugins?management=true after approval: %d %s", wMgmtAfter.Code, wMgmtAfter.Body.String())
		}
		var mgmtAfter struct {
			Data struct {
				Items []PluginResp `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(wMgmtAfter.Body.Bytes(), &mgmtAfter); err != nil {
			t.Fatal(err)
		}
		var afterItem *PluginResp
		for i := range mgmtAfter.Data.Items {
			if mgmtAfter.Data.Items[i].Name == "dev-exec-pin" {
				afterItem = &mgmtAfter.Data.Items[i]
				break
			}
		}
		if afterItem == nil || afterItem.ApprovalRequired || !slices.Equal(afterItem.PinnedPages, []string{"main"}) {
			t.Fatalf("expected approved dev plugin in management list with approvalRequired=false and pinnedPages [main], got %+v", afterItem)
		}
	})
}
