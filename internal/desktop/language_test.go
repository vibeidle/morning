package desktop

import (
	"encoding/json/v2"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/i18n"
)

// readCatalog returns a catalog's messages and the placeholders each
// declares.
func readCatalog(t *testing.T, name string) (map[string]string, map[string][]string) {
	t.Helper()
	data, err := os.ReadFile("locales/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	messages, placeholders := map[string]string{}, map[string][]string{}
	for key, v := range raw {
		switch {
		case strings.HasPrefix(key, "@@"):
		case strings.HasPrefix(key, "@"):
			meta, _ := v.(map[string]any)
			names, _ := meta["placeholders"].(map[string]any)
			placeholders[key[1:]] = slices.Sorted(maps.Keys(names))
		default:
			messages[key], _ = v.(string)
		}
	}
	return messages, placeholders
}

func TestLanguageCatalogs(t *testing.T) {
	t.Parallel()
	en, placeholders := readCatalog(t, "en.json")
	zh, _ := readCatalog(t, "zh-Hans.json")
	if !slices.Equal(slices.Sorted(maps.Keys(en)), slices.Sorted(maps.Keys(zh))) {
		t.Fatalf("catalog keys differ: en %d, zh-Hans %d", len(en), len(zh))
	}
	for key, text := range zh {
		if strings.TrimSpace(text) == "" {
			t.Errorf("zh-Hans %s is empty", key)
		}
		if strings.Contains(text, "资料库") {
			t.Errorf("zh-Hans %s uses 资料库 instead of 资料: %q", key, text)
		}
		for _, name := range placeholders[key] {
			if !strings.Contains(text, "{"+name) {
				t.Errorf("zh-Hans %s drops {%s}", key, name)
			}
		}
	}
	if got := i18n.Languages(); !slices.Equal(got, []string{"en", "zh-Hans"}) {
		t.Fatalf("languages %v", got)
	}
}
