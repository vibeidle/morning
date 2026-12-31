package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestPluginFreshInstallDefaultPinnedPages(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "pin-default-demo",
				Version:     "1.0.0",
				Description: "Default pin demo",
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{
						{ID: "main", Title: "Main", Entry: "index.html"},
						{ID: "reports", Title: "Reports", Entry: "index.html"},
						{ID: "override-entities", Title: "Override", Entry: "index.html", Replaces: "entities"},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte(`<!doctype html><html><body>v1</body></html>`),
			},
		}

		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("Install: %v", err)
		}

		summary, err := f.service.GetPluginDetail(f.ctx, "pin-default-demo")
		if err != nil {
			t.Fatalf("GetPluginDetail: %v", err)
		}
		if !slices.Equal(summary.Summary.PinnedPages, []string{"main", "reports"}) {
			t.Fatalf("expected fresh install standalone pages [main reports], got %v", summary.Summary.PinnedPages)
		}

		catalog, err := f.service.ListViewCatalog(f.ctx)
		if err != nil {
			t.Fatalf("ListViewCatalog: %v", err)
		}
		var foundCatalog *model.PluginViewCatalogItem
		for i := range catalog {
			if catalog[i].Name == "pin-default-demo" {
				foundCatalog = &catalog[i]
				break
			}
		}
		if foundCatalog == nil || !slices.Equal(foundCatalog.PinnedPages, []string{"main", "reports"}) {
			t.Fatalf("expected ListViewCatalog PinnedPages [main reports], got %+v", foundCatalog)
		}

		pinRes, err := f.service.SetPinnedPages(f.ctx, "pin-default-demo", []string{})
		if err != nil {
			t.Fatalf("SetPinnedPages([]): %v", err)
		}
		if len(pinRes.PinnedPages) != 0 {
			t.Fatalf("expected empty PinnedPages after unpinning all, got %v", pinRes.PinnedPages)
		}

		rowAfterClear, err := f.store.PluginPackage(f.ctx, "pin-default-demo")
		if err != nil {
			t.Fatalf("PluginPackage after clear: %v", err)
		}
		if rowAfterClear.PinnedPagesJSON.IsSQLNull() || string(rowAfterClear.PinnedPagesJSON.Bytes()) != "[]" {
			t.Fatalf("expected explicit empty JSON array [] in pinned_pages_json, got sqlNull=%v bytes=%q", rowAfterClear.PinnedPagesJSON.IsSQLNull(), string(rowAfterClear.PinnedPagesJSON.Bytes()))
		}

		bundleV2 := bundle
		bundleV2.Manifest.Version = "1.1.0"
		bundleV2.Files = map[string][]byte{
			"index.html": []byte(`<!doctype html><html><body>v2</body></html>`),
		}
		if _, err := f.service.Install(f.ctx, bundleV2, ""); err != nil {
			t.Fatalf("Install update v2: %v", err)
		}

		detailAfterUpdate, err := f.service.GetPluginDetail(f.ctx, "pin-default-demo")
		if err != nil {
			t.Fatalf("GetPluginDetail after update: %v", err)
		}
		if len(detailAfterUpdate.Summary.PinnedPages) != 0 {
			t.Fatalf("expected update to preserve explicit unpinned state [], got %v", detailAfterUpdate.Summary.PinnedPages)
		}
		rowAfterUpdate, err := f.store.PluginPackage(f.ctx, "pin-default-demo")
		if err != nil {
			t.Fatalf("PluginPackage after update: %v", err)
		}
		if string(rowAfterUpdate.PinnedPagesJSON.Bytes()) != "[]" {
			t.Fatalf("expected update to preserve [] in pinned_pages_json, got %q", string(rowAfterUpdate.PinnedPagesJSON.Bytes()))
		}
	})
}

func TestPluginFreshInstallUnapprovedKeepsGateAndDefaultPinsOnApproval(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(false)

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "exec-pin-demo",
				Version:     "1.0.0",
				Description: "Privileged plugin with standalone page",
				Permissions: []string{model.PluginPermExec},
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{
						{ID: "main", Title: "Exec Board", Entry: "index.html"},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte(`<!doctype html><html><body>exec</body></html>`),
			},
		}

		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("Install unapproved: %v", err)
		}

		row, err := f.store.PluginPackage(f.ctx, "exec-pin-demo")
		if err != nil {
			t.Fatalf("PluginPackage: %v", err)
		}
		if row.Enabled {
			t.Fatalf("expected unapproved privileged plugin to install disabled")
		}

		catalogBefore, err := f.service.ListViewCatalog(f.ctx)
		if err != nil {
			t.Fatalf("ListViewCatalog before approval: %v", err)
		}
		for _, entry := range catalogBefore {
			if entry.Name == "exec-pin-demo" {
				t.Fatalf("disabled unapproved plugin must not appear in ListViewCatalog before approval: %+v", entry)
			}
		}

		digest := bundleDigest(bundle)
		caps := ExtractCapabilities(bundle, digest, scanBundle(bundle), nil)
		capsBytes, err := json.Marshal(caps, json.Deterministic(true))
		if err != nil {
			t.Fatalf("marshal caps: %v", err)
		}
		approvedCtx := morningtool.WithHostApprovedPluginTargets(f.ctx, auth.LocalAdmin, []model.ApprovedPluginTarget{{
			Name:         "exec-pin-demo",
			Digest:       digest,
			Capabilities: jsontext.Value(capsBytes),
		}})
		if err := f.service.SetEnabled(approvedCtx, "exec-pin-demo", true); err != nil {
			t.Fatalf("SetEnabled with approval: %v", err)
		}

		catalogAfter, err := f.service.ListViewCatalog(f.ctx)
		if err != nil {
			t.Fatalf("ListViewCatalog after approval: %v", err)
		}
		var found *model.PluginViewCatalogItem
		for i := range catalogAfter {
			if catalogAfter[i].Name == "exec-pin-demo" {
				found = &catalogAfter[i]
				break
			}
		}
		if found == nil || !slices.Equal(found.PinnedPages, []string{"main"}) {
			t.Fatalf("expected approved & enabled plugin to show PinnedPages [main] out of the box, got %+v", found)
		}
	})
}

func TestPluginFreshInstallSourceDevAndAdoptDefaultPinAndRespectGlobalSetting(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		writeDirPlugin := func(dir, name string) {
			t.Helper()
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			manifestJSON := `{"name":"` + name + `","version":"1.0.0","description":"Demo","ui":{"pages":[{"id":"main","title":"Main","entry":"index.html"},{"id":"alt","title":"Alt","entry":"index.html","replaces":"entities"}]}}`
			if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifestJSON), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<!doctype html><html><body>ok</body></html>`), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		srcDir := filepath.Join(t.TempDir(), "src-pin-demo")
		writeDirPlugin(srcDir, "src-pin-demo")
		if _, err := f.service.InstallSourceWithOptions(f.ctx, srcDir, model.PluginInstallSourceOptions{Mode: "install"}); err != nil {
			t.Fatalf("InstallSourceWithOptions install: %v", err)
		}
		srcDetail, err := f.service.GetPluginDetail(f.ctx, "src-pin-demo")
		if err != nil {
			t.Fatalf("GetPluginDetail src-pin-demo: %v", err)
		}
		if !slices.Equal(srcDetail.Summary.PinnedPages, []string{"main"}) {
			t.Fatalf("expected InstallSourceWithOptions install to default-pin [main], got %v", srcDetail.Summary.PinnedPages)
		}

		devDir := filepath.Join(t.TempDir(), "dev-pin-demo")
		writeDirPlugin(devDir, "dev-pin-demo")
		if _, err := f.service.InstallSourceWithOptions(f.ctx, devDir, model.PluginInstallSourceOptions{Mode: "dev"}); err != nil {
			t.Fatalf("InstallSourceWithOptions dev: %v", err)
		}
		devDetail, err := f.service.GetPluginDetail(f.ctx, "dev-pin-demo")
		if err != nil {
			t.Fatalf("GetPluginDetail dev-pin-demo: %v", err)
		}
		if !slices.Equal(devDetail.Summary.PinnedPages, []string{"main"}) {
			t.Fatalf("expected InstallSourceWithOptions dev to default-pin [main], got %v", devDetail.Summary.PinnedPages)
		}

		adoptDir := filepath.Join(f.service.directory, "adopt-pin-demo")
		writeDirPlugin(adoptDir, "adopt-pin-demo")
		if err := f.service.ReconcileDiskPackages(f.ctx); err != nil {
			t.Fatalf("ReconcileDiskPackages: %v", err)
		}
		if err := f.service.SetEnabled(f.ctx, "adopt-pin-demo", true); err != nil {
			t.Fatalf("SetEnabled adopt-pin-demo: %v", err)
		}
		adoptDetail, err := f.service.GetPluginDetail(f.ctx, "adopt-pin-demo")
		if err != nil {
			t.Fatalf("GetPluginDetail adopt-pin-demo: %v", err)
		}
		if !slices.Equal(adoptDetail.Summary.PinnedPages, []string{"main"}) {
			t.Fatalf("expected adopted local plugin to default-pin [main] once enabled, got %v", adoptDetail.Summary.PinnedPages)
		}

		if _, err := f.service.PatchPluginSettings(f.ctx, jsontext.Value(`{"pinNewPagesDefault":false}`)); err != nil {
			t.Fatalf("PatchPluginSettings(false): %v", err)
		}
		optOutDir := filepath.Join(t.TempDir(), "opt-out-pin-demo")
		writeDirPlugin(optOutDir, "opt-out-pin-demo")
		if _, err := f.service.InstallSourceWithOptions(f.ctx, optOutDir, model.PluginInstallSourceOptions{Mode: "install"}); err != nil {
			t.Fatalf("InstallSourceWithOptions opt-out: %v", err)
		}
		optOutDetail, err := f.service.GetPluginDetail(f.ctx, "opt-out-pin-demo")
		if err != nil {
			t.Fatalf("GetPluginDetail opt-out: %v", err)
		}
		if len(optOutDetail.Summary.PinnedPages) != 0 {
			t.Fatalf("expected pinNewPagesDefault=false to skip auto-pinning, got %v", optOutDetail.Summary.PinnedPages)
		}
	})
}
