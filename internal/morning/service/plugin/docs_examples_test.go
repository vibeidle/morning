package plugin

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
)

var fencedJSONBlockPattern = regexp.MustCompile("(?m)^[ \t]*```json\\r?\\n((?s:.*?))\\r?\\n[ \t]*```$")

func extractFencedJSONBlocks(t *testing.T, mdPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read %s: %v", mdPath, err)
	}
	matches := fencedJSONBlockPattern.FindAllStringSubmatch(string(raw), -1)
	if len(matches) == 0 {
		t.Fatalf("expected at least one fenced json block in %s", mdPath)
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

func syntheticBundleForManifest(m model.PluginManifest) model.PluginBundle {
	files := map[string][]byte{}
	for _, t := range m.Tools {
		files[t.Script] = []byte(`export default () => ({ ok: true, status: 200 });`)
	}
	for _, s := range m.Skills {
		files[s.File] = []byte("# " + s.Name + "\nFollow the checklist.\n")
	}
	for _, h := range m.Hooks {
		files[h.Script] = []byte(`export default () => ({});`)
	}
	if m.Automation != nil {
		for _, b := range m.Automation.Bots {
			if b.Soul != "" {
				files[b.Soul] = []byte("# " + b.Name + "\nBe concise.\n")
			}
		}
		for _, r := range m.Automation.Rules {
			if r.Action.Kind == "script" && r.Action.Script != "" {
				files[r.Action.Script] = []byte(`export default () => ({ ok: true });`)
			}
		}
	}
	for _, tpl := range m.Templates {
		files[tpl] = []byte(`{"name":"Digest","fields":[{"name":"Title","kind":"text","primary":true}]}`)
	}
	for _, doc := range m.Docs {
		files[doc] = []byte("# Documentation\n")
	}
	if m.UI != nil {
		for _, p := range m.UI.Pages {
			if p.Entry != "" {
				files[p.Entry] = []byte(`<!doctype html><html><body><h1>` + p.Title + `</h1></body></html>`)
			}
			if p.Board != "" {
				files[p.Board] = []byte(`{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Count","op":"count"}]}`)
			}
			for _, a := range p.Assets {
				files[a] = []byte(`/* asset */`)
			}
		}
		for _, p := range m.UI.Panels {
			files[p.Entry] = []byte(`<!doctype html><html><body><h1>` + p.Title + `</h1></body></html>`)
			for _, a := range p.Assets {
				files[a] = []byte(`/* asset */`)
			}
		}
		if m.UI.Server != nil {
			var sb strings.Builder
			if len(m.UI.Server.Handlers) == 0 {
				sb.WriteString(`export function ping() { return { ok: true }; }` + "\n")
			} else {
				i := 0
				for name := range m.UI.Server.Handlers {
					fn := "handler_" + string(rune('a'+i))
					i++
					sb.WriteString("function " + fn + "() { return { ok: true }; }\n")
					if strings.Contains(name, "-") {
						sb.WriteString(`export { ` + fn + ` as "` + name + `" };` + "\n")
					} else {
						sb.WriteString(`export { ` + fn + ` as ` + name + ` };` + "\n")
					}
				}
			}
			files[m.UI.Server.Entry] = []byte(sb.String())
		}
	}
	return model.PluginBundle{Manifest: m, Files: files}
}

// TestDocsPluginsExamplesStrictValidation verifies that every JSON example embedded in
// docs/plugins/authoring.md and docs/plugins/publishing.md decodes strictly against live
// v6 decoders, that manifest examples pass offline bundle validation, and that no removed
// legacy manifest fields appear in docs/plugins/.
func TestDocsPluginsExamplesStrictValidation(t *testing.T) {
	t.Parallel()
	docsDir := filepath.Join("..", "..", "..", "..", "docs", "plugins")

	authoringPath := filepath.Join(docsDir, "authoring.md")
	authoringRaw, err := os.ReadFile(authoringPath)
	if err != nil {
		t.Fatalf("read authoring.md: %v", err)
	}
	publishingPath := filepath.Join(docsDir, "publishing.md")
	publishingRaw, err := os.ReadFile(publishingPath)
	if err != nil {
		t.Fatalf("read publishing.md: %v", err)
	}

	for name, content := range map[string]string{
		"authoring.md":  string(authoringRaw),
		"publishing.md": string(publishingRaw),
	} {
		for _, legacy := range []string{`"execution":`, `"functions":`, `"surfaces":`, `"baseStyles":`, `"channel.message.action"`} {
			if strings.Contains(content, legacy) {
				t.Fatalf("%s contains removed or invalid legacy token %s", name, legacy)
			}
		}
	}

	authoringBlocks := extractFencedJSONBlocks(t, authoringPath)
	manifestCount := 0
	for i, block := range authoringBlocks {
		var probe map[string]any
		if err := json.Unmarshal([]byte(block), &probe); err != nil {
			t.Fatalf("authoring.md json block #%d invalid JSON: %v\n%s", i+1, err, block)
		}
		if _, isManifest := probe["name"]; !isManifest {
			continue
		}
		manifestCount++
		var manifest model.PluginManifest
		if err := decodeManifest([]byte(block), &manifest); err != nil {
			t.Fatalf("authoring.md manifest block #%d failed strict decodeManifest: %v\n%s", i+1, err, block)
		}
		bundle := syntheticBundleForManifest(manifest)
		res, err := ValidateLocalBundle(t.Context(), bundle)
		if err != nil || !res.Valid {
			t.Fatalf("authoring.md manifest block #%d (%s) failed ValidateLocalBundle: res=%+v err=%v", i+1, manifest.Name, res, err)
		}
	}
	if manifestCount < 4 {
		t.Fatalf("expected at least 4 validated plugin.json examples in authoring.md, got %d", manifestCount)
	}

	publishingBlocks := extractFencedJSONBlocks(t, publishingPath)
	releaseManifestCount := 0
	catalogCount := 0
	for i, block := range publishingBlocks {
		var probe map[string]any
		if err := json.Unmarshal([]byte(block), &probe); err != nil {
			t.Fatalf("publishing.md json block #%d invalid JSON: %v\n%s", i+1, err, block)
		}
		if _, hasSchemaVer := probe["schemaVersion"]; hasSchemaVer {
			releaseManifestCount++
			parsed, err := ParseReleaseManifestV1([]byte(block), "https://cdn.example.com/morning-plugins/sample-connector/manifest.json")
			if err != nil {
				t.Fatalf("publishing.md release manifest block #%d failed ParseReleaseManifestV1: %v\n%s", i+1, err, block)
			}
			if parsed.Name == "" || len(parsed.Versions) == 0 {
				t.Fatalf("publishing.md release manifest block #%d empty parsed result: %+v", i+1, parsed)
			}
			continue
		}
		if _, hasPlugins := probe["plugins"]; hasPlugins {
			catalogCount++
			cat, err := ParsePluginCatalog([]byte(block))
			if err != nil {
				t.Fatalf("publishing.md catalog block #%d failed ParsePluginCatalog: %v\n%s", i+1, err, block)
			}
			if len(cat.Plugins) == 0 {
				t.Fatalf("publishing.md catalog block #%d parsed 0 valid entries", i+1)
			}
		}
	}
	if releaseManifestCount < 1 || catalogCount < 1 {
		t.Fatalf("expected >=1 release manifest and >=1 catalog example in publishing.md, got manifest=%d catalog=%d", releaseManifestCount, catalogCount)
	}
}
