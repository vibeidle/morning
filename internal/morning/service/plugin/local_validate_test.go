package plugin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestValidateLocalPackageFullSuccess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeLocalFixture(t, dir, map[string]string{
		"plugin.json": `{
  "name": "sample-dx",
  "version": "0.1.0",
  "description": "Sample DX package",
  "engines": {"morning": ">=0.1.0"},
  "docs": ["README.md"],
  "tools": {
    "notify": {
      "description": "Notify open views",
      "script": "functions/notify.ts",
      "readOnly": true,
      "inputSchema": {"type": "object", "properties": {"text": {"type": "string"}}, "additionalProperties": false},
      "outputSchema": {"type": "object", "required": ["ok"], "properties": {"ok": {"type": "boolean"}}, "additionalProperties": false}
    }
  },
  "hooks": {
    "message.before_send": {
      "script": "hooks/before-send.js",
      "order": 100,
      "onError": "allow"
    }
  },
  "ui": {
    "pages": [
      {"id": "main", "entry": "view/index.html", "title": "Main", "icon": "puzzle", "keepAlive": true}
    ],
    "panels": [
      {"id": "assistant", "slot": "channel.aside", "entry": "view/panel.html", "title": "Assistant", "icon": "sparkles"}
    ],
    "actions": [
      {"id": "open-assistant", "placement": "channel.header", "title": "Open Assistant", "icon": "sparkles", "open": "assistant"}
    ]
  }
}`,
		"README.md":            "# sample-dx\n",
		"functions/notify.ts":  "export default (input: { text?: string }) => { morning.views.post('updated', { text: input.text ?? '' }); return { ok: true }; };\n",
		"hooks/before-send.js": "export default () => null;\n",
		"view/index.html":      "<!doctype html><html><head><link rel=\"stylesheet\" href=\"./style.css\"></head><body><div id=\"app\"></div><script type=\"module\" src=\"./app.ts\"></script></body></html>\n",
		"view/panel.html":      "<!doctype html><html><head><link rel=\"stylesheet\" href=\"./style.css\"></head><body><div id=\"panel\"></div><script type=\"module\" src=\"./panel.ts\"></script></body></html>\n",
		"view/app.ts":          "import { label } from './shared';\nconst el = document.getElementById('app');\nif (el) el.textContent = label;\n",
		"view/panel.ts":        "import { label } from './shared';\nconst el = document.getElementById('panel');\nif (el) el.textContent = label;\n",
		"view/shared.ts":       "export const label: string = 'hello';\n",
		"view/style.css":       "body { color: var(--morning-foreground); }\n",
	})

	result, err := ValidateLocalPackage(t.Context(), dir)
	if err != nil {
		t.Fatalf("ValidateLocalPackage failed: %v", err)
	}
	if !result.Valid || result.Name != "sample-dx" || result.Version != "0.1.0" {
		t.Fatalf("unexpected header: %+v", result)
	}
	if len(result.UIDigest) != 64 {
		t.Fatalf("expected 64-hex uiDigest, got %q", result.UIDigest)
	}
	if !slices.Equal(result.Capabilities, []string{"hooks", "tools", "view"}) {
		t.Fatalf("unexpected capabilities: %v", result.Capabilities)
	}
	if !slices.Equal(result.Tools, []string{"notify"}) {
		t.Fatalf("unexpected tools: %v", result.Tools)
	}
	if !slices.Equal(result.Hooks, []string{"message.before_send"}) {
		t.Fatalf("unexpected hooks: %v", result.Hooks)
	}
	if !slices.Equal(result.Pages, []string{"main"}) || !slices.Equal(result.Panels, []string{"assistant"}) || !slices.Equal(result.Actions, []string{"open-assistant"}) {
		t.Fatalf("unexpected UI declarations: pages=%v panels=%v actions=%v", result.Pages, result.Panels, result.Actions)
	}
	if len(result.UIEntries) != 2 {
		t.Fatalf("expected 2 UI entries, got %+v", result.UIEntries)
	}
	if result.UIEntries[0].ID != "main" || result.UIEntries[0].Kind != "page" || result.UIEntries[0].BundleBytes <= 0 {
		t.Fatalf("unexpected page validation entry: %+v", result.UIEntries[0])
	}
	if result.UIEntries[1].ID != "assistant" || result.UIEntries[1].Kind != "panel" || result.UIEntries[1].Slot != "channel.aside" || result.UIEntries[1].BundleBytes <= 0 {
		t.Fatalf("unexpected panel validation entry: %+v", result.UIEntries[1])
	}
}

func TestValidateLocalPackageHookOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeLocalFixture(t, dir, map[string]string{
		"plugin.json": `{
  "name": "hook-only",
  "version": "0.1.0",
  "description": "Hook only",
  "hooks": {
    "message.before_send": {"script": "hooks/before-send.js", "order": 100, "onError": "allow"}
  }
}`,
		"hooks/before-send.js": "export default () => null;\n",
	})

	result, err := ValidateLocalPackage(t.Context(), dir)
	if err != nil {
		t.Fatalf("ValidateLocalPackage hook-only failed: %v", err)
	}
	if !result.Valid || result.UIDigest != "" || len(result.UIEntries) != 0 {
		t.Fatalf("unexpected hook-only result: %+v", result)
	}
	if !slices.Equal(result.Capabilities, []string{"hooks"}) || !slices.Equal(result.Hooks, []string{"message.before_send"}) {
		t.Fatalf("unexpected hook-only summary: %+v", result)
	}
}

func TestValidateLocalPackageRejectsErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		files   map[string]string
		wantErr string
	}{
		{
			name: "missing UI import",
			files: map[string]string{
				"plugin.json":     `{"name":"bad-ui","version":"0.1.0","description":"Bad UI","ui":{"pages":[{"id":"main","entry":"view/index.html","title":"Main"}]}}`,
				"view/index.html": `<!doctype html><html><head></head><body><script type="module" src="./app.ts"></script></body></html>`,
				"view/app.ts":     `import { nope } from "./does-not-exist"; console.log(nope);`,
			},
			wantErr: "ui.pages/main",
		},
		{
			name: "missing panel stylesheet",
			files: map[string]string{
				"plugin.json":     `{"name":"bad-panel","version":"0.1.0","description":"Bad panel","ui":{"panels":[{"id":"aside","slot":"channel.aside","entry":"view/panel.html","title":"Aside"}]}}`,
				"view/panel.html": `<!doctype html><html><head><link rel="stylesheet" href="./missing.css"></head><body></body></html>`,
			},
			wantErr: "ui.panels/aside",
		},
		{
			name: "missing onError on message.before_send",
			files: map[string]string{
				"plugin.json":          `{"name":"bad-hook","version":"0.1.0","description":"Bad hook","hooks":{"message.before_send":{"script":"hooks/before-send.js"}}}`,
				"hooks/before-send.js": `export default () => null;`,
			},
			wantErr: "onError",
		},
		{
			name: "bare npm import in backend function",
			files: map[string]string{
				"plugin.json":      `{"name":"bad-fn","version":"0.1.0","description":"Bad fn","tools":{"run":{"description":"Run","script":"functions/run.ts","readOnly":true,"inputSchema":{"type":"object"},"outputSchema":{"type":"object"}}}}`,
				"functions/run.ts": `import x from "lodash"; export default () => ({ x });`,
			},
			wantErr: "bare import",
		},
		{
			name: "legacy baseStyles on page",
			files: map[string]string{
				"plugin.json":     `{"name":"legacy-page","version":"0.1.0","description":"Legacy page","ui":{"pages":[{"id":"main","entry":"view/index.html","title":"Main","baseStyles":"full"}]}}`,
				"view/index.html": `<!doctype html><html><head></head><body></body></html>`,
			},
			wantErr: "remove baseStyles",
		},
		{
			name: "legacy baseStyles on panel",
			files: map[string]string{
				"plugin.json":     `{"name":"legacy-panel","version":"0.1.0","description":"Legacy panel","ui":{"panels":[{"id":"aside","slot":"channel.aside","entry":"view/panel.html","title":"Aside","baseStyles":"minimal"}]}}`,
				"view/panel.html": `<!doctype html><html><head></head><body></body></html>`,
			},
			wantErr: "reinstall",
		},
		{
			name: "unknown manifest field",
			files: map[string]string{
				"plugin.json":          `{"name":"bad-field","version":"0.1.0","description":"Bad field","unknownField":true,"hooks":{"message.before_send":{"script":"hooks/before-send.js","onError":"allow"}}}`,
				"hooks/before-send.js": `export default () => null;`,
			},
			wantErr: "plugin.json",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeLocalFixture(t, dir, tc.files)
			_, err := ValidateLocalPackage(t.Context(), dir)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
				t.Fatalf("error %q does not mention %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestValidateLocalPackageRejectsSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeLocalFixture(t, dir, map[string]string{
		"plugin.json":          `{"name":"sym-pkg","version":"0.1.0","description":"Symlink test","hooks":{"message.before_send":{"script":"hooks/before-send.js","onError":"allow"}}}`,
		"hooks/before-send.js": `export default () => null;`,
	})
	if err := os.Symlink(filepath.Join(dir, "plugin.json"), filepath.Join(dir, "link.json")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ValidateLocalPackage(t.Context(), dir); err == nil {
		t.Fatal("expected symlink rejection")
	}
}

func writeLocalFixture(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
