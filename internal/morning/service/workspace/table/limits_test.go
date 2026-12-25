package table

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestDefinitionLimitUsesStoredBytes(t *testing.T) {
	const prefix = `{"fields":[{"name":"Name","kind":"text","description":"`
	const suffix = `"}],"indexes":[{"name":"By name","fields":["Name"]}]}`
	spec := func(description string) jsontext.Value { return jsontext.Value(prefix + description + suffix) }
	create := func(description string) (*Snapshot, error) {
		return Create("/data/Labels.data", spec(description), nil)
	}
	baseDefinition, err := create("")
	if err != nil {
		t.Fatal(err)
	}
	empty, err := sqltype.EncodeJSON(baseDefinition.Definition())
	if err != nil {
		t.Fatal(err)
	}
	overhead := len(empty.Bytes())
	room := MaxDefinitionBytes - overhead
	exact := strings.Repeat("&", room/6) + strings.Repeat("x", room%6)
	accepted, err := create(exact)
	if err != nil {
		t.Fatalf("rejected exact stored byte limit: %v", err)
	}
	stored, err := sqltype.EncodeJSON(accepted.Definition())
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Bytes()) != MaxDefinitionBytes {
		t.Fatalf("boundary fixture: %d stored bytes", len(stored.Bytes()))
	}
	reopened, err := Open(accepted.ID(), accepted.ETag(), stored.Bytes())
	if err != nil || reopened.Definition().Fields[0].Description != exact {
		t.Fatalf("accepted definition did not reopen unchanged: %v", err)
	}
	for _, description := range []string{exact + "x", strings.Repeat("&", 180000)} {
		snapshot, err := create(description)
		want := overhead + len(description) + 5*strings.Count(description, "&")
		if err == nil {
			t.Errorf("Create admitted %d submitted bytes with %d stored bytes (limit %d): %s", len(spec(description)), want, MaxDefinitionBytes, snapshot.ID())
			continue
		}
		d := checkError(t, err, "limit_exceeded", "")
		if d.Actual == nil || *d.Actual != want || d.Limit == nil || *d.Limit != MaxDefinitionBytes {
			t.Fatalf("stored byte diagnostic: %+v, want %d", d, want)
		}
	}
}

func TestDictionaryAndJSONNotTypedLists(t *testing.T) {
	options := make([]map[string]string, 4097)
	for i := range options {
		options[i] = map[string]string{"name": fmt.Sprintf("option-%d", i)}
	}
	s := create(t, string(encode(t, map[string]any{"fields": []any{map[string]any{"name": "choices", "kind": "select", "config": map[string]any{"options": options}}}})))
	if _, err := s.Cell("choices", jsontext.Value(`"option-4096"`), nil, ""); err != nil {
		t.Fatal(err)
	}
	_, err := s.Cell("choices", jsontext.Value(`"missing"`), nil, "/choices")
	d := checkError(t, err, "unknown_option", "/choices")
	if d.TableID != s.ID() || d.FieldID == "" || d.DefinitionETag != s.ETag() || d.OptionsPage.Total != 4097 || d.OptionsPage.Complete || d.OptionsPage.NextOffset == nil || *d.OptionsPage.NextOffset != len(d.ValidOptions) || d.ValidOptions[0] != "option-0" {
		t.Fatalf("dictionary page: %+v", d)
	}
	page, err := s.FieldOptions(string(d.FieldID), *d.OptionsPage.NextOffset, 4097, "/page")
	if err != nil || !page.OptionsPage.Complete || page.Config.Options[0].Name != fmt.Sprintf("option-%d", len(d.ValidOptions)) || page.Config.Options[len(page.Config.Options)-1].Name != "option-4096" {
		t.Fatalf("dictionary continuation: %+v, %v", page.OptionsPage, err)
	}
}

func TestCanonicalByteLimits(t *testing.T) {
	s := create(t, `{"fields":[{"name":"x","kind":"text"}]}`)
	f := s.Definition().Fields[0]
	overhead := len(f.ID) + 7
	for _, n := range []int{256 << 10, -1 + (256 << 10)} {
		text := strings.Repeat("v", n-overhead)
		v, err := s.ValidateRow(encode(t, map[string]string{"x": text}), nil, "/values")
		if err != nil || len(v.Bytes()) != n {
			t.Fatalf("%d byte row: %d %v", n, len(v.Bytes()), err)
		}
		read, _, err := s.ProjectRow(model.WorkspaceRow{Values: v}, nil, false, "id", nil)
		if err != nil || string(read.Values[string(f.ID)]) != string(encode(t, text)) {
			t.Fatalf("lost full-size cell: %v", err)
		}
	}
	_, err := s.ValidateRow(encode(t, map[string]string{"x": strings.Repeat("v", (256<<10)-overhead+1)}), nil, "/values")
	d := checkError(t, err, "limit_exceeded", "/values")
	if *d.Actual != 256<<10+1 || *d.Limit != 256<<10 {
		t.Fatalf("wrong row bytes: %+v", d)
	}
	_, err = s.Cell("x", encode(t, strings.Repeat("é", (128<<10)+1)), nil, "/x")
	d = checkError(t, err, "limit_exceeded", "/x")
	if *d.Actual != 256<<10+2 {
		t.Fatalf("not UTF-8 bytes: %+v", d)
	}
}

func TestDefinitionLimits(t *testing.T) {
	field := func(i int) string { return fmt.Sprintf(`{"name":"f%d","kind":"text"}`, i) }
	fields := make([]string, 257)
	for i := range fields {
		fields[i] = field(i)
	}
	create(t, `{"fields":[`+strings.Join(fields[:256], ",")+`]}`)
	_, err := Create("/data/T.data", jsontext.Value(`{"fields":[`+strings.Join(fields, ",")+`]}`), nil)
	checkError(t, err, "limit_exceeded", "/fields")
	_, err = Create("/data/T.data", jsontext.Value(strings.Repeat(" ", 1<<20)+`{}`), nil)
	d := checkError(t, err, "limit_exceeded", "")
	if *d.Actual != 1<<20+2 {
		t.Fatal(d)
	}
	spec := `{"fields":[{"name":"x","kind":"text","description":"` + strings.Repeat("a", (1<<20)-80) + `"}]}`
	if len(spec) > 1<<20 {
		t.Fatal("fixture exceeds submitted limit")
	}
	_, err = Create("/data/T.data", jsontext.Value(spec), nil)
	d = checkError(t, err, "limit_exceeded", "")
	if *d.Actual <= 1<<20 {
		t.Fatal(d)
	}
}
