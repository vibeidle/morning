package workspace

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave4PluginViewLayoutAndPersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		spec, ok := LookupEnabledViewType("plugin")
		if !ok || !spec.Enabled || !spec.ReservedForPlugin {
			t.Fatalf("expected plugin layout enabled in ViewTypeRegistry, got %+v ok=%v", spec, ok)
		}

		tableID, def := f.table("/data/w4-plugin-views.data", `{
			"name": "Projects",
			"fields": [
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Status", "kind": "select", "config": {"options": [{"name": "Active"}]}},
				{"name": "Due", "kind": "date"}
			]
		}`)
		target := wire(t, tableID)

		createRes, err := f.s.CreateView(f.ctx, target, jsontext.Value(`{
			"name": "Custom Board",
			"layout": "plugin",
			"pluginPackage": "acme-board",
			"pluginPanelID": "board-main"
		}`), "")
		if err != nil || createRes.Status != "committed" {
			t.Fatalf("create plugin view failed: err=%v res=%+v", err, createRes)
		}
		viewID := createRes.Items[0].ViewID
		read1, err := f.s.ReadView(f.ctx, target, viewID)
		if err != nil {
			t.Fatalf("read plugin view failed: %v", err)
		}
		if read1.View.Layout != "plugin" || read1.View.PluginPackage != "acme-board" || read1.View.PluginPanelID != "board-main" {
			t.Fatalf("unexpected plugin view read: %+v", read1.View)
		}

		updRes, err := f.s.UpdateView(f.ctx, target, viewID, jsontext.Value(`{
			"ifViewETag": "`+read1.ViewETag+`",
			"pluginPanelID": "board-v2"
		}`), "")
		if err != nil || updRes.Status != "committed" {
			t.Fatalf("update pluginPanelID failed: err=%v res=%+v", err, updRes)
		}
		read2, err := f.s.ReadView(f.ctx, target, viewID)
		if err != nil {
			t.Fatal(err)
		}
		if read2.View.PluginPanelID != "board-v2" {
			t.Fatalf("expected board-v2, got %q", read2.View.PluginPanelID)
		}
		if read2.ViewETag == read1.ViewETag {
			t.Fatalf("expected ViewETag (uiRev) to bump")
		}
		if read2.QueryRev != read1.QueryRev {
			t.Fatalf("expected QueryRev unchanged when updating pluginPanelID: %s vs %s", read1.QueryRev, read2.QueryRev)
		}

		statusID := string(def.Fields[1].ID)
		dueID := string(def.Fields[2].ID)
		badPayloads := []string{
			`{"name":"NoPkg","layout":"plugin","pluginPanelID":"p1"}`,
			`{"name":"NoPanel","layout":"plugin","pluginPackage":"acme-board"}`,
			`{"name":"BadPkg","layout":"plugin","pluginPackage":"BAD PKG","pluginPanelID":"p1"}`,
			`{"name":"BadPanel","layout":"plugin","pluginPackage":"acme-board","pluginPanelID":"BAD/ID"}`,
			`{"name":"WithGroup","layout":"plugin","pluginPackage":"acme-board","pluginPanelID":"p1","groupByFieldID":"` + statusID + `"}`,
			`{"name":"WithDate","layout":"plugin","pluginPackage":"acme-board","pluginPanelID":"p1","dateFieldID":"` + dueID + `"}`,
			`{"name":"TableWithPlugin","layout":"table","pluginPackage":"acme-board","pluginPanelID":"p1"}`,
		}
		for _, body := range badPayloads {
			if r, err := f.s.CreateView(f.ctx, target, jsontext.Value(body), ""); err == nil && r.Status == "committed" {
				t.Fatalf("expected rejection for %s, got committed", body)
			}
		}
	})
}
