package script

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/service/workspace"
)

func TestMarkdownLinksOnlyUsesSuppliedText(t *testing.T) {
	const source = "[local][key] and [remote](https://example.invalid/missing)\n\n[key]: <morning://files/node_example>"
	for _, inline := range []bool{false, true} {
		raw, err := json.Marshal(map[string]any{"text": source, "inlineReferences": inline})
		if err != nil {
			t.Fatal(err)
		}
		op, err := markdownLinks(raw)
		if err != nil || !op.ReadOnly {
			t.Fatal(err)
		}
		out, err := op.Invoke(t.Context(), nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if inline {
			var text string
			if json.Unmarshal(out, &text) != nil || !strings.Contains(text, "[local](<morning://files/node_example>)") || strings.Contains(text, "[key]:") {
				t.Fatal(text)
			}
		} else {
			var links []string
			if json.Unmarshal(out, &links) != nil || !slices.Equal(links, []string{"morning://files/node_example", "https://example.invalid/missing"}) {
				t.Fatal(string(out))
			}
		}
	}
}

func TestMethodDataValidationAndUnicode(t *testing.T) {
	s := &Service{tables: workspace.New(nil, nil)}
	op, err := s.dataOperation("schema.validate", jsontext.Value(`{"schema":{"type":"array","maxItems":2,"items":{"type":"string","minLength":1}},"values":[["Go","SQL"],["Go",3],["a","b","c"]]}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := op.Invoke(t.Context(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// Validation diagnostics vary; the caller-visible validity does not.
	var values []struct {
		Valid bool `json:"valid"`
	}
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if len(values) != 3 || !values[0].Valid || values[1].Valid || values[2].Valid {
		t.Fatalf("field constraints not enforced: %s", raw)
	}
	op, err = s.dataOperation("text.fold", jsontext.Value(`{"values":["ＳＱＬ","Straße","C++","C#"]}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err = op.Invoke(t.Context(), nil, "")
	if err != nil || string(raw) != `["sql","strasse","c++","c#"]` {
		t.Fatalf("Unicode fold: %s %v", raw, err)
	}
}
