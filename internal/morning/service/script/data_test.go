package script

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/service/library"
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

func TestInlineReportReferencesCoversReferenceFormsAndTitles(t *testing.T) {
	t.Parallel()
	const source = "[full][k1], [k2][], [k3], ![img][k4]\n\n[k1]: https://example.com/one \"Title &amp; \\\"Quote\\\"\"\n[k2]: <https://example.com/two>\n[k3]: https://example.com/three\n[k4]: https://example.com/pic.png\n"
	got := inlineReportReferences(source)
	for _, want := range []string{
		`[full](<https://example.com/one> "Title &amp; &#34;Quote&#34;")`,
		`[k2](<https://example.com/two>)`,
		`[k3](<https://example.com/three>)`,
		`![img](<https://example.com/pic.png>)`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("inlineReportReferences missing %q in:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"[k1]:", "[k2]:", "[k3]:", "[k4]:"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("inlineReportReferences left definition %q in:\n%s", unwanted, got)
		}
	}
}

func TestMarkdownLinksPreservesQueryAmpersands(t *testing.T) {
	t.Parallel()
	const source = "[搜索](https://example.org/?a=1&b=2) <https://example.org/?a=1&b=2> [参考][k]\n\n[k]: https://example.org/?a=1&b=2\n"
	invoke := func(text string, inline bool) []byte {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"text": text, "inlineReferences": inline})
		if err != nil {
			t.Fatal(err)
		}
		op, err := markdownLinks(raw)
		if err != nil || !op.ReadOnly {
			t.Fatalf("markdownLinks(inline=%v): err=%v", inline, err)
		}
		out, err := op.Invoke(t.Context(), nil, "")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	var links []string
	if err := json.Unmarshal(invoke(source, false), &links); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://example.org/?a=1&b=2",
		"https://example.org/?a=1&b=2",
		"https://example.org/?a=1&b=2",
	}
	if !slices.Equal(links, want) {
		t.Fatalf("markdownLinks(inline=false) = %v, want %v", links, want)
	}
	for i, rawURL := range links {
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Query().Get("a") != "1" || parsed.Query().Get("b") != "2" {
			t.Fatalf("link[%d] %q query = %v (err=%v), want a=1&b=2", i, rawURL, parsed.Query(), err)
		}
	}

	var inlined string
	if err := json.Unmarshal(invoke(source, true), &inlined); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inlined, "[参考](<https://example.org/?a=1&amp;b=2>)") || strings.Contains(inlined, "&amp;amp;") {
		t.Fatalf("markdownLinks(inline=true) = %q", inlined)
	}

	var reparsed []string
	if err := json.Unmarshal(invoke(inlined, false), &reparsed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reparsed, want) {
		t.Fatalf("re-parsed inlined links = %v, want %v", reparsed, want)
	}
	for i, rawURL := range reparsed {
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Query().Get("b") != "2" {
			t.Fatalf("re-parsed link[%d] %q query = %v (err=%v), want b=2", i, rawURL, parsed.Query(), err)
		}
	}
}

func TestMarkdownLinksPreservesIPv6AutoLinks(t *testing.T) {
	t.Parallel()
	const source = "<http://[::1]:8080/mcp> <http://[::1]:8080/mcp?a=1&b=2>"
	raw, err := json.Marshal(map[string]any{"text": source, "inlineReferences": false})
	if err != nil {
		t.Fatal(err)
	}
	op, err := markdownLinks(raw)
	if err != nil || !op.ReadOnly {
		t.Fatalf("markdownLinks(): err=%v", err)
	}
	out, err := op.Invoke(t.Context(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	var links []string
	if err := json.Unmarshal(out, &links); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"http://[::1]:8080/mcp",
		"http://[::1]:8080/mcp?a=1&b=2",
	}
	if !slices.Equal(links, want) {
		t.Fatalf("markdownLinks(ipv6 autolinks) = %v, want %v", links, want)
	}
	for i, rawURL := range links {
		parsed, err := url.Parse(rawURL)
		if err != nil {
			t.Fatalf("url.Parse(%q) failed: %v", rawURL, err)
		}
		if parsed.Host != "[::1]:8080" || parsed.Path != "/mcp" {
			t.Fatalf("link[%d] parsed host=%q path=%q, want [::1]:8080 /mcp", i, parsed.Host, parsed.Path)
		}
		if i == 1 && (parsed.Query().Get("a") != "1" || parsed.Query().Get("b") != "2") {
			t.Fatalf("link[1] query = %v, want a=1&b=2", parsed.Query())
		}
	}
}

func TestMethodDataValidationAndUnicode(t *testing.T) {
	s := &Service{tables: library.New(nil, nil)}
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
