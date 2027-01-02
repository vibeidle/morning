package plugin

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPluginManifestMessageFiltersValidationAndCompat(t *testing.T) {
	t.Parallel()

	writeBundle := func(t *testing.T, filtersJSON string) (model.PluginBundle, error) {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "rules", "run.ts"), []byte("export default () => ({ ok: true });\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		manifest := `{
			"name": "filter-demo",
			"version": "0.1.0-local",
			"description": "Demo message filters",
			"permissions": ["channels.read"],
			"automation": {
				"rules": [{
					"key": "triage",
					"name": "Triage",
					"trigger": "message",
					"sessionRules": [{ "channelID": "ch_01h455vb4pex5vsknk084sn02q" }],
					"messageFilters": ` + filtersJSON + `,
					"action": { "kind": "script", "script": "rules/run.ts" }
				}]
			}
		}`
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		return ReadDirectory(dir)
	}

	t.Run("accepts extended two-stage messageFilters and normalizes", func(t *testing.T) {
		b, err := writeBundle(t, `[{"directOnly": true, "contains": [" 报价 ", "quote"], "prefixes": ["  /ask "], "ignorePrefixes": ["#"]}]`)
		if err != nil {
			t.Fatalf("ReadDirectory failed: %v", err)
		}
		if err := Validate(b); err != nil {
			t.Fatalf("Validate failed: %v", err)
		}
		norm, err := model.NormalizeMessageFilters(b.Manifest.Automation.Rules[0].MessageFilters)
		if err != nil {
			t.Fatalf("NormalizeMessageFilters: %v", err)
		}
		if len(norm) != 1 || !norm[0].DirectOnly || !slices.Equal(norm[0].Contains, []string{"报价", "quote"}) || !slices.Equal(norm[0].Prefixes, []string{"/ask "}) || !slices.Equal(norm[0].IgnorePrefixes, []string{"#"}) {
			t.Fatalf("unexpected normalized plugin filters: %+v", norm)
		}
	})

	t.Run("rejects blank contains term", func(t *testing.T) {
		b, err := writeBundle(t, `[{"contains": ["   "]}]`)
		if err == nil {
			err = Validate(b)
		}
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Validate(blank contains) = %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("backward compatible with legacy [{}] and [{mentionSelf:true}]", func(t *testing.T) {
		for _, raw := range []string{`[{}]`, `[{"mentionSelf": true}]`, `[]`} {
			b, err := writeBundle(t, raw)
			if err != nil {
				t.Fatalf("ReadDirectory(%s) failed: %v", raw, err)
			}
			if err := Validate(b); err != nil {
				t.Fatalf("Validate(%s) failed: %v", raw, err)
			}
		}
	})
}
