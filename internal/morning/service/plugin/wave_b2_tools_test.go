package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestWaveB2AgentAuthoringToolsV6Alignment(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		for _, entry := range f.service.Entries() {
			def := entry.Definition
			combined := def.Description + " " + string(def.InputSchema)
			for _, banned := range []string{"acceptedBindings", "accepted bindings", "surfaces", `"execution"`, `"functions"`} {
				if strings.Contains(combined, banned) {
					t.Errorf("tool %s still references retired v1 term %q", def.ID, banned)
				}
			}
		}

		inspectOut, err := f.catalog.Call(f.ctx, "plugin.inspect", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("plugin.inspect: %v", err)
		}
		var inspectRes model.PluginInspectResult
		if err := json.Unmarshal([]byte(inspectOut), &inspectRes); err != nil {
			t.Fatalf("unmarshal inspect: %v", err)
		}
		for _, prim := range []string{"morning.http.fetch", "morning.kv.set", "morning.events.emit", "morning.events.list"} {
			if !slices.Contains(inspectRes.BackendPrimitives, prim) {
				t.Fatalf("plugin.inspect missing backend primitive %q: %v", prim, inspectRes.BackendPrimitives)
			}
		}
		if len(inspectRes.AvailablePermissions) != len(model.AllPluginPermissions) {
			t.Fatalf("plugin.inspect availablePermissions = %v, want %v", inspectRes.AvailablePermissions, model.AllPluginPermissions)
		}

		createArgs := raw(t, map[string]any{
			"name":        "v6-authored",
			"title":       "V6 Authored",
			"description": "Created via v6 plugin.create",
			"permissions": []string{model.PluginPermEventsWrite},
			"tools": map[string]any{
				"ping": map[string]any{
					"description": "Ping tool",
					"script":      "tools/ping.js",
					"readOnly":    true,
					"inputSchema": map[string]any{"type": "object"},
				},
			},
			"skills": []map[string]any{
				{"id": "guide", "name": "Guide", "description": "How to use", "file": "skills/guide.md"},
			},
			"hooks": map[string]any{
				"tool.after": map[string]any{"script": "hooks/after.js"},
			},
			"automation": map[string]any{
				"bots": []map[string]any{{"key": "helper", "name": "Helper", "soul": "bots/helper.md"}},
				"rules": []map[string]any{{
					"key":     "on_manual",
					"name":    "Manual Ping",
					"bot":     "helper",
					"trigger": "manual",
					"action":  map[string]any{"kind": "tool", "tool": "ping"},
				}},
			},
			"ui": map[string]any{
				"pages":  []map[string]any{{"id": "main", "title": "Main", "entry": "ui/index.html"}},
				"server": "ui/server.js",
			},
			"files": map[string]string{
				"tools/ping.js":   `export default () => ({ ok: true })`,
				"skills/guide.md": "# Guide\nUse ping.\n",
				"hooks/after.js":  `export default () => ({})`,
				"bots/helper.md":  "# Helper Bot\n",
				"ui/index.html":   `<h1>V6</h1>`,
				"ui/server.js":    `export function status() { return { ok: true }; }`,
			},
		})
		createOut, err := f.catalog.Call(f.ctx, "plugin.create", "", createArgs)
		if err != nil {
			t.Fatalf("plugin.create v6: %v", err)
		}
		var created PluginCreateResult
		if err := json.Unmarshal([]byte(createOut), &created); err != nil {
			t.Fatalf("unmarshal create: %v", err)
		}
		row, err := f.store.PluginPackage(f.ctx, "v6-authored")
		if err != nil {
			t.Fatalf("PluginPackage: %v", err)
		}
		manifest, err := row.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			t.Fatalf("decode manifest: %v", err)
		}
		if manifest.Version != "" {
			t.Fatalf("omitted local version should stay empty, got %q", manifest.Version)
		}
		if len(manifest.Tools) != 1 || len(manifest.Skills) != 1 || len(manifest.Hooks) != 1 || manifest.Automation == nil || len(manifest.Automation.Bots) != 1 || len(manifest.Automation.Rules) != 1 || !manifest.HasServer() {
			t.Fatalf("unexpected v6 manifest: %+v", manifest)
		}

		editArgs := raw(t, map[string]any{
			"name":          "v6-authored",
			"ifMatchDigest": created.Digest,
			"ops": []map[string]any{
				{"op": "patchManifest", "patch": map[string]any{"version": "0.2.0", "permissions": []string{model.PluginPermEventsWrite, model.PluginPermNet}}},
			},
		})
		if _, err := f.catalog.Call(f.ctx, "plugin.edit", "", editArgs); err != nil {
			t.Fatalf("plugin.edit v6: %v", err)
		}

		listOut, err := f.catalog.Call(f.ctx, "plugin.list", "", raw(t, map[string]any{"kind": "plugins", "name": "v6-authored"}))
		if err != nil {
			t.Fatalf("plugin.list: %v", err)
		}
		if !strings.Contains(listOut, `"version":"0.2.0"`) || !strings.Contains(listOut, `"origin":"local"`) || !strings.Contains(listOut, `"net"`) {
			t.Fatalf("unexpected plugin.list output: %s", listOut)
		}
	})
}
