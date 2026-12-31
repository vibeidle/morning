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

func TestPluginDevUnapprovedPreservesManagementPinsWhileHiddenFromViews(t *testing.T) {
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
			"description": "Unapproved dev plugin with two standalone pages",
			"ui": {
				"pages": [
					{"id": "main", "entry": "index.html", "title": "Dev Main"},
					{"id": "reports", "entry": "index.html", "title": "Dev Reports"}
				]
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

		wDetailBefore := doAdmin(http.MethodGet, "/api/v1/plugins/dev-exec-pin", "")
		if wDetailBefore.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/plugins/dev-exec-pin before approval: %d %s", wDetailBefore.Code, wDetailBefore.Body.String())
		}
		var detailBefore struct {
			Data PluginDetailResp `json:"data"`
		}
		if err := json.Unmarshal(wDetailBefore.Body.Bytes(), &detailBefore); err != nil {
			t.Fatal(err)
		}
		if !detailBefore.Data.ApprovalRequired {
			t.Fatalf("expected approvalRequired=true before approval, got %+v", detailBefore.Data)
		}
		if !slices.Equal(detailBefore.Data.PinnedPages, []string{"main", "reports"}) {
			t.Fatalf("management detail must preserve saved pinnedPages [main reports] while unapproved, got %v", detailBefore.Data.PinnedPages)
		}

		nextAfterToggleOff := slices.DeleteFunc(slices.Clone(detailBefore.Data.PinnedPages), func(id string) bool { return id == "reports" })
		putOffBody, err := json.Marshal(map[string]any{"pinnedPages": nextAfterToggleOff})
		if err != nil {
			t.Fatal(err)
		}
		if w := doAdmin(http.MethodPut, "/api/v1/plugins/dev-exec-pin/pin", string(putOffBody)); w.Code != http.StatusOK {
			t.Fatalf("PUT pin toggle off reports: %d %s", w.Code, w.Body.String())
		}

		wDetailMid := doAdmin(http.MethodGet, "/api/v1/plugins/dev-exec-pin", "")
		if wDetailMid.Code != http.StatusOK {
			t.Fatalf("GET detail after toggling off reports: %d %s", wDetailMid.Code, wDetailMid.Body.String())
		}
		var detailMid struct {
			Data PluginDetailResp `json:"data"`
		}
		if err := json.Unmarshal(wDetailMid.Body.Bytes(), &detailMid); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(detailMid.Data.PinnedPages, []string{"main"}) {
			t.Fatalf("expected main preserved after toggling off reports, got %v", detailMid.Data.PinnedPages)
		}

		nextAfterToggleOn := append(slices.Clone(detailMid.Data.PinnedPages), "reports")
		putOnBody, err := json.Marshal(map[string]any{"pinnedPages": nextAfterToggleOn})
		if err != nil {
			t.Fatal(err)
		}
		if w := doAdmin(http.MethodPut, "/api/v1/plugins/dev-exec-pin/pin", string(putOnBody)); w.Code != http.StatusOK {
			t.Fatalf("PUT pin toggle on reports: %d %s", w.Code, w.Body.String())
		}

		approveBody, err := json.Marshal(map[string]any{
			"expectedDigest": detailBefore.Data.Digest,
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
		if viewItem == nil || !slices.Equal(viewItem.PinnedPages, []string{"main", "reports"}) {
			t.Fatalf("expected approved dev plugin in /api/v1/views/plugins with pinnedPages [main reports], got %+v", viewItem)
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
		if afterItem == nil || afterItem.ApprovalRequired || !slices.Equal(afterItem.PinnedPages, []string{"main", "reports"}) {
			t.Fatalf("expected approved dev plugin in management list with approvalRequired=false and pinnedPages [main reports], got %+v", afterItem)
		}
	})
}
