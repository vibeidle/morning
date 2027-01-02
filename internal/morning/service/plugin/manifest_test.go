package plugin

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func todoBundle() model.PluginBundle {
	return model.PluginBundle{Manifest: model.PluginManifest{Name: "local-todo", Version: "1.0.0", Description: "Todo methods", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, Tools: map[string]model.PluginTool{"add": {Description: "Add a todo", Script: "add.js", InputSchema: jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}}}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"add.js": []byte(`export default input => ({text:input.text})`)}}
}

func TestInstallRejectsAnalysisManifestMember(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		directory := t.TempDir()
		const valid = `{"name":"local-legacy","version":"1.0.0","description":"Legacy plugin","ui":{"pages":[{"id":"main","entry":"index.html","title":"Legacy"}]}}`
		manifest := filepath.Join(directory, "plugin.json")
		if err := os.WriteFile(manifest, []byte(strings.TrimSuffix(valid, "}")+`,"analysis":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "index.html"), []byte("<p>Legacy candidate</p>"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, directory); err == nil || !strings.Contains(err.Error(), "analysis") {
			t.Fatalf("legacy analysis manifest: %v", err)
		}
		if err := os.WriteFile(manifest, []byte(valid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatalf("same package without analysis: %v", err)
		}
	})
}

func TestValidateRejectsDottedPackageName(t *testing.T) {
	t.Parallel()
	dotted := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name: "a.b", Description: "Test fixture",
			Version: "1.0.0",
			Tools: map[string]model.PluginTool{
				"c": {
					Script:       "c.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
		},
		Files: map[string][]byte{"c.js": []byte(`export default () => ({ok:true})`)},
	}
	if err := Validate(dotted); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("Validate(dotted package a.b) = %v, want ErrInvalidArgument", err)
	}
	valid := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name: "alpha", Description: "Test fixture",
			Version: "1.0.0",
			Tools: map[string]model.PluginTool{
				"sub.action": {
					Script:       "action.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
		},
		Files: map[string][]byte{"action.js": []byte(`export default () => ({ok:true})`)},
	}
	if err := Validate(valid); err != nil {
		t.Fatalf("Validate(alpha with sub.action) = %v, want nil", err)
	}
}

func TestInstallRejectsDottedPackageAndSplitsOnFirstDot(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		dotted := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "a.b", Description: "Test fixture",
				Version: "1.0.0",
				Tools: map[string]model.PluginTool{
					"c": {
						Script:       "c.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
						ReadOnly:     true,
					},
				},
			},
			Files: map[string][]byte{"c.js": []byte(`export default () => ({ok:true})`)},
		}
		if _, err := f.service.Install(f.ctx, dotted, ""); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Install(a.b) = %v, want ErrInvalidArgument", err)
		}
		alpha := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "alpha", Description: "Test fixture",
				Version: "1.0.0",
				Tools: map[string]model.PluginTool{
					"sub.action": {
						Script:       "action.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
						ReadOnly:     true,
					},
				},
			},
			Files: map[string][]byte{"action.js": []byte(`export default () => ({pkg:"alpha",fn:"sub.action"})`)},
		}
		if _, err := f.service.Install(f.ctx, alpha, ""); err != nil {
			t.Fatalf("Install(alpha): %v", err)
		}
		pkg, fn, err := f.service.functionOwner(f.ctx, functionEntry{name: "alpha.sub.action", surface: catalogSurface})
		if err != nil || pkg != "alpha" || fn != "sub.action" {
			t.Fatalf("functionOwner(alpha.sub.action) = (%q, %q, %v), want (alpha, sub.action, nil)", pkg, fn, err)
		}
		out, err := f.catalog.Call(f.ctx, "alpha.sub.action", "", jsontext.Value(`{}`))
		if err != nil || out != `{"pkg":"alpha","fn":"sub.action"}` {
			t.Fatalf("Call(alpha.sub.action) = %s, %v", out, err)
		}
	})
}

func TestValidatePackage(t *testing.T) {
	t.Parallel()
	var manifest model.PluginManifest
	for _, member := range []string{"analysis", "capabilities", "unrecognised", "builtin", "execution"} {
		if err := decodeManifest([]byte(`{"`+member+`":true}`), &manifest); err == nil || !strings.Contains(err.Error(), member) {
			t.Fatalf("unknown member %s: %v", member, err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*model.PluginBundle)
		valid  bool
	}{
		{"valid", func(*model.PluginBundle) {}, true},
		{"host namespace", func(b *model.PluginBundle) { b.Manifest.Name = "agent.internal" }, false},
		{"table host namespace", func(b *model.PluginBundle) { b.Manifest.Name = "table.custom" }, false},
		{"channel namespace", func(b *model.PluginBundle) { b.Manifest.Name = "channel" }, false},
		{"dotted and hyphenated", func(b *model.PluginBundle) {
			b.Manifest.Name = "agent-tools-local"
			b.Manifest.Tools["read.todo-list"] = b.Manifest.Tools["add"]
		}, true},
		{"empty package", func(b *model.PluginBundle) { b.Manifest.Tools = nil }, false},
		{"slash in name", func(b *model.PluginBundle) { b.Manifest.Name = "a/b" }, false},
		{"long name", func(b *model.PluginBundle) { b.Manifest.Name = strings.Repeat("a", 65) }, false},
		{"slash in function", func(b *model.PluginBundle) { b.Manifest.Tools["a/b"] = b.Manifest.Tools["add"] }, false},
		{"long function", func(b *model.PluginBundle) {
			b.Manifest.Tools[strings.Repeat("a", 65)] = b.Manifest.Tools["add"]
		}, false},
		{"missing code", func(b *model.PluginBundle) { delete(b.Files, "add.js") }, false},
		{"escaping path", func(b *model.PluginBundle) { b.Files["../secret"] = []byte("x") }, false},
		{"invalid schema", func(b *model.PluginBundle) {
			f := b.Manifest.Tools["add"]
			f.InputSchema = jsontext.Value(`{"type":"unknown"}`)
			b.Manifest.Tools["add"] = f
		}, false},
		{"duplicate id across page and panel", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{
				Pages:  []model.PluginUIPage{{ID: "shared", Entry: "index.html", Title: "Page"}},
				Panels: []model.PluginUIPanel{{ID: "shared", Slot: "channel.aside", Entry: "index.html", Title: "Panel"}},
			}
		}, false},
		{"action open missing target", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{
				Pages:   []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Page"}},
				Actions: []model.PluginUIAction{{ID: "act", Placement: "channel.header", Title: "Act", Open: "missing"}},
			}
		}, false},
		{"action open valid panel", func(b *model.PluginBundle) {
			b.Files["aside.html"] = []byte("aside")
			b.Manifest.UI = &model.PluginUI{
				Panels:  []model.PluginUIPanel{{ID: "copilot", Slot: "channel.aside", Entry: "aside.html", Title: "Copilot", Icon: &model.PluginIcon{Name: "sparkles"}}},
				Actions: []model.PluginUIAction{{ID: "open-copilot", Placement: "channel.header", Title: "Copilot", Open: "copilot", Icon: &model.PluginIcon{Path: "M4 12h16M12 4v16", ViewBox: "0 0 24 24", Mode: "stroke"}}},
			}
		}, true},
		{"valid extended lucide icon", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Icon: &model.PluginIcon{Name: "trending-up"}}}}
		}, true},
		{"invalid lucide icon format", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Icon: &model.PluginIcon{Name: "Bad_Icon!"}}}}
		}, false},
		{"leading dash lucide icon", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Icon: &model.PluginIcon{Name: "-bad-icon"}}}}
		}, false},
		{"too long lucide icon", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Icon: &model.PluginIcon{Name: strings.Repeat("a", 50)}}}}
		}, false},
		{"malicious svg path", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Icon: &model.PluginIcon{Path: `M0 0"><script>alert(1)</script>`}}}}
		}, false},
		{"invalid svg viewBox", func(b *model.PluginBundle) {
			b.Files["index.html"] = []byte("view")
			b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Icon: &model.PluginIcon{Path: "M0 0L10 10", ViewBox: "0 0 24"}}}}
		}, false},
		{"non-html page entry", func(b *model.PluginBundle) {
			b.Files["app.js"] = []byte("console.log(1)")
			b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "app.js", Title: "Main"}}}
		}, false},
		{"invalid engines morning", func(b *model.PluginBundle) {
			b.Manifest.Engines = &model.PluginEngines{Morning: "1.2.3"}
		}, false},
		{"valid engines morning", func(b *model.PluginBundle) {
			b.Manifest.Engines = &model.PluginEngines{Morning: ">=0.1.0"}
		}, true},
		{"valid agentVisible false", func(b *model.PluginBundle) {
			f := b.Manifest.Tools["add"]
			f.AgentVisible = new(false)
			b.Manifest.Tools["add"] = f
		}, true},
		{"missing doc", func(b *model.PluginBundle) { b.Manifest.Docs = []string{"README.md"} }, false},
		{"invalid queue policy", func(b *model.PluginBundle) {
			f := b.Manifest.Tools["add"]
			f.Coalesce = "all"
			b.Manifest.Tools["add"] = f
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := todoBundle()
			tc.change(&b)
			err := Validate(b)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
		})
	}
}

func TestValidateHookDeclarations(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		point string
		hook  model.PluginHook
		valid bool
	}{
		{"hook only", model.HookPrepare, model.PluginHook{Script: "add.js"}, true},
		{"exact tool ID", model.HookBefore, model.PluginHook{Script: "add.js", Tools: []string{"local-todo.add"}, TimeoutMs: new(15000), OnError: "allow"}, true},
		{"tool.before explicit deny", model.HookBefore, model.PluginHook{Script: "add.js", Order: 10, OnError: "deny"}, true},
		{"tool.before missing onError", model.HookBefore, model.PluginHook{Script: "add.js"}, false},
		{"message.before_send explicit deny", model.HookBeforeSend, model.PluginHook{Script: "add.js", Order: -5, OnError: "deny"}, true},
		{"message.before_send explicit allow", model.HookBeforeSend, model.PluginHook{Script: "add.js", OnError: "allow"}, true},
		{"message.before_send missing onError", model.HookBeforeSend, model.PluginHook{Script: "add.js"}, false},
		{"message.before_send rejects tools", model.HookBeforeSend, model.PluginHook{Script: "add.js", OnError: "deny", Tools: []string{"message.send"}}, false},
		{"unknown point", "turn.stopping", model.PluginHook{Script: "add.js"}, false},
		{"filter on prepare", model.HookPrepare, model.PluginHook{Script: "add.js", Tools: []string{"doc.write"}}, false},
		{"policy on after", model.HookAfter, model.PluginHook{Script: "add.js", OnError: "allow"}, false},
		{"zero timeout", model.HookBefore, model.PluginHook{Script: "add.js", TimeoutMs: new(0), OnError: "deny"}, false},
		{"negative timeout", model.HookBefore, model.PluginHook{Script: "add.js", TimeoutMs: new(-1), OnError: "deny"}, false},
		{"missing entry", model.HookBefore, model.PluginHook{Script: "missing.js", OnError: "deny"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			bundle := todoBundle()
			bundle.Manifest.Tools = nil
			bundle.Manifest.Hooks = map[string]model.PluginHook{test.point: test.hook}
			if err := Validate(bundle); (err == nil) != test.valid {
				t.Fatalf("valid=%v, error=%v", test.valid, err)
			}
		})
	}
	var manifest model.PluginManifest
	if err := decodeManifest([]byte(`{"hooks":{"tool.before":{"script":"a.js"},"tool.before":{"script":"b.js"}}}`), &manifest); err == nil {
		t.Fatal("duplicate point passed manifest decoding")
	}
}

func TestValidateViewTitleAndLegacyViewRejected(t *testing.T) {
	t.Parallel()
	var legacy model.PluginManifest
	if err := decodeManifest([]byte(`{"name":"local-old","version": "1.0.0","execution":"privileged","view":{"entry":"index.html"}}`), &legacy); err == nil {
		t.Fatal("legacy view key must be rejected under target-schema policy")
	}
	bundle := todoBundle()
	bundle.Files["index.html"] = []byte("view")
	bundle.Manifest.UI = &model.PluginUI{
		Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: strings.Repeat("文", 64), Icon: &model.PluginIcon{Name: "terminal"}}},
	}
	if err := Validate(bundle); err != nil {
		t.Fatalf("64 characters and allowlisted icon must be accepted: %v", err)
	}
	bundle.Manifest.UI.Pages[0].Title += "文"
	if err := Validate(bundle); err != nil {
		t.Fatalf("long title rejected: %v", err)
	}
}

func TestInstallInlineOptionalFieldsAndLongEntries(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		entry := strings.Repeat(strings.Repeat("x", 90)+"/", 3) + "run.js"
		function := map[string]any{"script": entry, "readOnly": false, "inputSchema": true, "outputSchema": true}
		functions := map[string]any{}
		for index := range 65 {
			functions[fmt.Sprintf("run%d", index)] = function
		}
		version, title := "1.0.0-"+strings.Repeat("a", 120), strings.Repeat("文", 65)
		manifest := map[string]any{"name": "local-large", "version": version, "description": "Large manifest fixture", "tools": functions, "ui": map[string]any{"pages": []map[string]any{{"id": "main", "title": title, "entry": "index.html"}}}}
		args := map[string]any{"bundle": map[string]any{"manifest": manifest, "files": map[string][]byte{"index.html": []byte("<p>large</p>"), entry: []byte(`export default input => ({value:input.value})`)}}}
		args["op"] = "install"
		if _, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, args)); err != nil {
			t.Fatal(err)
		}
		result, err := f.catalog.Call(f.ctx, "local-large.run64", "", jsontext.Value(`{"value":"last function"}`))
		if err != nil || result != `{"value":"last function"}` {
			t.Fatalf("long script path: %s %v", result, err)
		}
		delete(function, "script")
		args["op"] = "validate"
		if _, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, args)); err == nil {
			t.Fatal("missing script accepted")
		}
		function["script"] = entry
		manifest["unknown"] = true
		if _, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, args)); err == nil {
			t.Fatal("unknown field accepted")
		}
	})
}

// TestBuiltinDomainsArePackageReserved keeps every built-in domain unavailable as a package name, so an
// installed <package>.<function> can never shadow a built-in <domain>.<action>.
func TestBuiltinDomainsArePackageReserved(t *testing.T) {
	t.Parallel()
	if len(model.BuiltinDomains) != 28 {
		t.Fatalf("built-in domains = %v, want 28", model.BuiltinDomains)
	}
	for _, domain := range model.BuiltinDomains {
		if !model.ReservedPackageNamespace(domain) || !model.ReservedPackageNamespace(domain+".fixture") || model.PluginToolName(domain+".fixture") {
			t.Errorf("%s is not reserved against package names", domain)
		}
		bundle := todoBundle()
		bundle.Manifest.Name = domain
		if err := Validate(bundle); !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(err.Error(), "Reserved package namespace") {
			t.Errorf("package named %s: got %v, want a reserved namespace rejection", domain, err)
		}
	}
	if bundle := todoBundle(); Validate(bundle) != nil {
		t.Fatal("the unreserved fixture package must stay valid")
	}
}

func TestValidateEnginesMorningCompatibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		require string
		running string
		valid   bool
	}{
		{"empty", "", "v1.0.0", true},
		{"dev skipped", ">=9.9.9", "(dev)", true},
		{"zero skipped", ">=1.0.0", "0.0.0", true},
		{"vzero skipped", ">=1.0.0", "v0.0.0", true},
		{"pseudo-version skipped", ">=0.1.0", "v0.0.4-0.20261204214126-c157f96d31ab", true},
		{"pseudo-version dirty skipped", ">=0.1.0", "v0.0.4-0.20261204214126-c157f96d31ab+dirty", true},
		{"zero pseudo-version skipped", ">=0.1.0", "v0.0.0-20261204214126-c157f96d31ab", true},
		{"prerelease pseudo-version skipped", ">=0.1.0", "v0.0.4-rc.1.0.20261204214126-c157f96d31ab", true},
		{"dirty build skipped", ">=0.1.0", "v0.0.4+dirty", true},
		{"dirty prerelease skipped", ">=0.1.0", "v0.0.4-dirty", true},
		{"tagged older release rejected", ">=0.1.0", "v0.0.4", false},
		{"unprefixed older release rejected", ">=0.1.0", "0.0.4", false},
		{"tagged rc older release rejected", ">=0.1.0", "v0.0.4-rc.1", false},
		{"tagged rc meeting floor accepted", ">=1.2.3", "v1.2.3-rc.1", true},
		{"tagged rc below floor rejected", ">=1.2.4", "v1.2.3-rc.1", false},
		{"equal release", ">=1.2.3", "v1.2.3", true},
		{"newer release", ">=1.2.3", "v1.3.0", true},
		{"older patch", ">=1.2.3", "v1.2.2", false},
		{"older minor", ">=1.2.0", "1.1.9", false},
		{"older major", ">=2.0.0", "v1.9.9", false},
		{"invalid format", "1.2.3", "v2.0.0", false},
		{"invalid operator", ">1.0.0", "v2.0.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var engines *model.PluginEngines
			if tc.require != "" {
				engines = &model.PluginEngines{Morning: tc.require}
			}
			err := validateEngines(engines, tc.running)
			if (err == nil) != tc.valid {
				t.Fatalf("validateEngines(%q, %q): err=%v, want valid=%v", tc.require, tc.running, err, tc.valid)
			}
		})
	}
}

func TestManifestCapabilitiesDerivation(t *testing.T) {
	t.Parallel()
	m := model.PluginManifest{
		Name: "local-caps", Description: "Test fixture",
		Version:     "1.0.0",
		Permissions: []string{model.PluginPermExec},
		Hooks:       map[string]model.PluginHook{model.HookPrepare: {Script: "h.js"}},
		Templates:   []string{"items.data"},
		UI:          &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}}},
	}
	want := []string{"exec", "hooks", "templates", "view"}
	if got := m.Capabilities(); !slices.Equal(got, want) {
		t.Fatalf("Capabilities() = %v, want %v", got, want)
	}
	panelOnly := model.PluginManifest{
		Name: "local-panel", Description: "Test fixture",
		Version: "1.0.0",
		UI:      &model.PluginUI{Panels: []model.PluginUIPanel{{ID: "side", Slot: "channel.aside", Entry: "aside.html", Title: "Side"}}},
	}
	if got := panelOnly.Capabilities(); !slices.Equal(got, []string{"view"}) {
		t.Fatalf("panel-only Capabilities() = %v, want [view]", got)
	}
	empty := model.PluginManifest{Name: "local-plain", Description: "Test fixture", Version: "1.0.0"}
	if got := empty.Capabilities(); len(got) != 0 {
		t.Fatalf("plain Capabilities() = %v, want empty", got)
	}
	replacer := model.PluginManifest{
		Name: "local-replace", Description: "Test fixture",
		Version: "1.0.0",
		UI: &model.PluginUI{
			Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "channel:discord"}},
		},
	}
	if got := replacer.Capabilities(); !slices.Equal(got, []string{"replaces", "view"}) {
		t.Fatalf("replacer Capabilities() = %v, want [replaces view]", got)
	}
}

func TestValidatePhase2UIAndReplaces(t *testing.T) {
	t.Parallel()
	baseBundle := func() model.PluginBundle {
		b := todoBundle()
		b.Files["index.html"] = []byte("<main>ok</main>")
		b.Files["panel.html"] = []byte("<main>panel</main>")
		return b
	}

	for _, tc := range []struct {
		name  string
		ui    *model.PluginUI
		valid bool
	}{
		{
			name: "entity.detail panel and session/message menus",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}},
				Panels: []model.PluginUIPanel{
					{ID: "aside", Slot: "channel.aside", Entry: "panel.html", Title: "Aside"},
					{ID: "card", Slot: "entity.detail", Entry: "panel.html", Title: "Entity Card", ChannelTypes: []string{"discord"}},
				},
				Actions: []model.PluginUIAction{
					{ID: "hdr", Placement: "channel.header", Title: "Header", Open: "aside"},
					{ID: "sess", Placement: "session.menu", Title: "Summarize", Open: "aside"},
					{ID: "msg", Placement: "message.menu", Title: "Translate", Open: "main"},
				},
			},
			valid: true,
		},
		{
			name: "invalid panel slot",
			ui: &model.PluginUI{
				Panels: []model.PluginUIPanel{{ID: "bad", Slot: "channel.detail", Entry: "panel.html", Title: "Bad"}},
			},
			valid: false,
		},
		{
			name: "invalid action placement",
			ui: &model.PluginUI{
				Pages:   []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}},
				Actions: []model.PluginUIAction{{ID: "bad", Placement: "global.nav", Title: "Bad", Open: "main"}},
			},
			valid: false,
		},
		{
			name: "valid replaces channel:discord",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "channel:discord"}},
			},
			valid: true,
		},
		{
			name: "valid replaces entities",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "entities"}},
			},
			valid: true,
		},
		{
			name: "valid replaces library",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "library"}},
			},
			valid: true,
		},
		{
			name: "reject replaces workspace",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "workspace"}},
			},
			valid: false,
		},
		{
			name: "reject replaces /assistant",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "/assistant"}},
			},
			valid: false,
		},
		{
			name: "reject replaces /plugins",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "/plugins"}},
			},
			valid: false,
		},
		{
			name: "reject replaces settings",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "settings"}},
			},
			valid: false,
		},
		{
			name: "reject replaces channels/info",
			ui: &model.PluginUI{
				Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main", Replaces: "channels/info"}},
			},
			valid: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := baseBundle()
			b.Manifest.UI = tc.ui
			if err := Validate(b); (err == nil) != tc.valid {
				t.Fatalf("Validate(%s): err=%v, want valid=%v", tc.name, err, tc.valid)
			}
		})
	}
}

func TestManifestRejectsLegacyBaseStylesWithRemediation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		manifest string
	}{
		{
			name:     "page baseStyles full",
			manifest: `{"name":"legacy-page","version":"1.0.0","execution":"privileged","ui":{"pages":[{"id":"main","entry":"index.html","title":"Main","baseStyles":"full"}]}}`,
		},
		{
			name:     "page baseStyles minimal",
			manifest: `{"name":"legacy-page","version":"1.0.0","execution":"privileged","ui":{"pages":[{"id":"main","entry":"index.html","title":"Main","baseStyles":"minimal"}]}}`,
		},
		{
			name:     "panel baseStyles full",
			manifest: `{"name":"legacy-panel","version":"1.0.0","execution":"privileged","ui":{"panels":[{"id":"aside","slot":"channel.aside","entry":"panel.html","title":"Aside","baseStyles":"full"}]}}`,
		},
	}

	assertRemediation := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected legacy baseStyles manifest to be rejected")
		}
		msg := err.Error()
		for _, want := range []string{"baseStyles", "remove baseStyles", "reinstall", ".mk-*"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error %q missing remediation fragment %q", msg, want)
			}
		}
	}

	for _, tc := range cases {
		t.Run("decode/"+tc.name, func(t *testing.T) {
			var m model.PluginManifest
			assertRemediation(t, decodeManifest([]byte(tc.manifest), &m))
			assertRemediation(t, validateManifestShape([]byte(tc.manifest)))
		})
	}

	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		for _, tc := range cases {
			for _, op := range []string{"validate", "install"} {
				payload := map[string]any{
					"op": op,
					"bundle": map[string]any{
						"manifest": jsontext.Value(tc.manifest),
						"files": map[string]string{
							"index.html": "PHA+aGk8L3A+",
							"panel.html": "PHA+aGk8L3A+",
						},
					},
				}
				_, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, payload))
				assertRemediation(t, err)
			}
		}
	})
}

func TestManifestAndExecSecurityContract(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		manifest string
	}{
		{
			name:     "rejects permissions",
			manifest: `{"name":"local-perm","version":"1.0.0","execution":"privileged","permissions":["network"],"functions":{"run":{"script":"run.js","readOnly":true,"description":"run","inputSchema":{"type":"object"}}}}`,
		},
		{
			name:     "rejects baseStyles",
			manifest: `{"name":"local-bs","version":"1.0.0","execution":"privileged","ui":{"pages":[{"id":"main","entry":"index.html","title":"Main","baseStyles":"full"}]}}`,
		},
		{
			name:     "rejects view.functions",
			manifest: `{"name":"local-vf","version":"1.0.0","execution":"privileged","view":{"functions":["run"]},"functions":{"run":{"script":"run.js","readOnly":true,"description":"run","inputSchema":{"type":"object"}}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m model.PluginManifest
			if err := decodeManifest([]byte(tc.manifest), &m); err == nil {
				t.Fatalf("decodeManifest accepted %s", tc.name)
			}
			if err := validateManifestShape([]byte(tc.manifest)); err == nil {
				t.Fatalf("validateManifestShape accepted %s", tc.name)
			}
		})
	}

	var defaultFn model.PluginTool
	if !defaultFn.IsAgentVisible() {
		t.Fatalf("default IsAgentVisible() = false, want true")
	}

	for _, hookPoint := range []string{model.HookBefore, model.HookBeforeSend} {
		missing := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "local-hook-req", Description: "Test fixture",
				Version: "1.0.0",
				Hooks:   map[string]model.PluginHook{hookPoint: {Script: "hook.js"}},
			},
			Files: map[string][]byte{"hook.js": []byte("export default () => ({});")},
		}
		if err := Validate(missing); err == nil {
			t.Errorf("%s without onError unexpectedly validated", hookPoint)
		}
		withOnError := missing
		withOnError.Manifest.Hooks = map[string]model.PluginHook{hookPoint: {Script: "hook.js", OnError: "deny"}}
		if err := Validate(withOnError); err != nil {
			t.Errorf("%s with onError=deny failed: %v", hookPoint, err)
		}
	}
	for _, hookPoint := range []string{model.HookPrepare, model.HookAfter} {
		withOnError := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "local-hook-forbid", Description: "Test fixture",
				Version: "1.0.0",
				Hooks:   map[string]model.PluginHook{hookPoint: {Script: "hook.js", OnError: "allow"}},
			},
			Files: map[string][]byte{"hook.js": []byte("export default () => ({});")},
		}
		if err := Validate(withOnError); err == nil {
			t.Errorf("%s with onError unexpectedly validated", hookPoint)
		}
		withoutOnError := withOnError
		withoutOnError.Manifest.Hooks = map[string]model.PluginHook{hookPoint: {Script: "hook.js"}}
		if err := Validate(withoutOnError); err != nil {
			t.Errorf("%s without onError failed: %v", hookPoint, err)
		}
	}

	svc := &Service{}
	deniedCtx := context.WithValue(t.Context(), execKey{}, execScope{name: "local-noexec", execAllowed: false})
	for _, opName := range []string{"exec.start", "exec.kill"} {
		if _, err := svc.ResolveExec(deniedCtx, opName, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Errorf("ResolveExec(%s) with exec:false = %v, want ErrPermissionDenied", opName, err)
		}
	}
}

func TestManifestChannelHeaderBackwardCompat(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"name": "legacy-header-plugin",
		"version": "1.0.0",
		"description": "Legacy v1 plugin declaring deprecated channel.header action",
		"ui": {
			"pages": [{"id": "main", "entry": "index.html", "title": "Main"}],
			"actions": [
				{
					"id": "open-main",
					"placement": "channel.header",
					"title": "Manage",
					"channelTypes": ["telegram"],
					"open": "main"
				}
			]
		}
	}`)
	var manifest model.PluginManifest
	if err := decodeManifest(raw, &manifest); err != nil {
		t.Fatalf("decodeManifest rejected deprecated v1 channel.header placement: %v", err)
	}
	bundle := model.PluginBundle{
		Manifest: manifest,
		Files:    map[string][]byte{"index.html": []byte("<h1>main</h1>")},
	}
	if err := Validate(bundle); err != nil {
		t.Fatalf("Validate rejected deprecated v1 channel.header placement: %v", err)
	}
	if len(manifest.UI.Actions) != 1 || manifest.UI.Actions[0].Placement != "channel.header" {
		t.Fatalf("parsed actions = %+v, want single channel.header action", manifest.UI.Actions)
	}
}

func TestManifestVisibilityValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		visibility string
		wantValid  bool
	}{
		{name: "omitted", visibility: "", wantValid: true},
		{name: "admin", visibility: "admin", wantValid: true},
		{name: "all", visibility: "all", wantValid: true},
		{name: "reject legacy workspace", visibility: "workspace", wantValid: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bundle := model.PluginBundle{
				Manifest: model.PluginManifest{
					Name:        "vis-check",
					Version:     "1.0.0",
					Description: "Visibility check",
					Visibility:  tc.visibility,
					UI: &model.PluginUI{
						Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}},
					},
				},
				Files: map[string][]byte{"index.html": []byte("<h1>ok</h1>")},
			}
			err := Validate(bundle)
			if tc.wantValid && err != nil {
				t.Fatalf("Validate(%q) unexpected error: %v", tc.visibility, err)
			}
			if !tc.wantValid && err == nil {
				t.Fatalf("Validate(%q) succeeded, want rejection", tc.visibility)
			}
		})
	}
}

func TestInstallAndCallNotifyNamedPlugin(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		bundle := todoBundle()
		bundle.Manifest.Name = "notify"
		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("Install plugin named notify failed: %v", err)
		}
		out, err := f.catalog.Call(f.ctx, "notify.add", "", jsontext.Value(`{"text":"example"}`))
		if err != nil {
			t.Fatalf("catalog.Call(notify.add) failed: %v", err)
		}
		if out != `{"text":"example"}` {
			t.Fatalf("notify.add output = %s, want {\"text\":\"example\"}", out)
		}
	})
}
