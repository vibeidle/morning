package table

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestBareDefinitionStorageRoundTrip(t *testing.T) {
	created := create(t, "")
	stored, err := sqltype.EncodeJSON(created.Definition())
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(created.ID(), created.ETag(), stored.Bytes())
	if err != nil {
		t.Fatalf("bare table cannot reopen: %v; stored=%s", err, stored.Bytes())
	}
	if !bytes.Contains(stored.Bytes(), []byte(`"indexes":[]`)) || reopened.Fields()[0].ID != created.Fields()[0].ID {
		t.Fatalf("index list or field identity changed: %s", stored.Bytes())
	}
	row, err := reopened.ValidateRow(jsontext.Value(`{}`), nil, "")
	if err != nil || string(row.Bytes()) != "{}" {
		t.Fatalf("empty row after reopening: %s, %v", row.Bytes(), err)
	}
	_, err = Open(created.ID(), created.ETag(), bytes.Replace(stored.Bytes(), []byte(`"indexes":[]`), []byte(`"indexes":null`), 1))
	checkError(t, err, "invalid_config", "/indexes")
}

func TestFullTextDefaultOnlyOnCreate(t *testing.T) {
	snapshot := create(t, `{"fields":[{"name":"Website","kind":"url"},{"name":"Status","kind":"select"},{"name":"Tags","kind":"multiSelect"},{"name":"Notes","kind":"text"}]}`)
	definition := snapshot.Definition()
	if want := []base.WorkspaceFieldID{definition.Fields[3].ID}; !slices.Equal(definition.FullText, want) {
		t.Fatalf("default fullText = %v, want %v", definition.FullText, want)
	}
	stored := encode(t, map[string]any{"name": definition.Name, "fields": definition.Fields})
	existing, err := Open(snapshot.ID(), snapshot.ETag(), stored)
	if err != nil {
		t.Fatal(err)
	}
	if got := existing.Definition().FullText; len(got) != 0 {
		t.Errorf("opening an existing definition selected %v, want none", got)
	}
}

func create(t *testing.T, spec string) *Snapshot {
	t.Helper()
	table, err := Create("/data/Customers.data", jsontext.Value(spec), nil)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestNamesReferencesAndCopy(t *testing.T) {
	s := create(t, `{"fields":[{"name":"A/B","kind":"text"},{"name":"A%2FB","kind":"text"},{"name":"  Cafe\u0301\u2003","kind":"select","config":{"options":[{"name":"  New\u2002"}]}}],"indexes":[{"name":"By title","fields":["A/B"]}],"fullText":["Café"]}`)
	d := s.Definition()
	for segment, want := range map[string]string{"A%2FB": "A/B", "A%252FB": "A%2FB", "Cafe%CC%81": "Café"} {
		f, err := s.FieldSegment(segment, "")
		if err != nil || f.Name != want {
			t.Fatalf("segment %s: %s %v", segment, f.Name, err)
		}
	}
	_, err := s.ValidateRow(encode(t, map[string]any{"_missing": 0}), nil, "/updates/0/set")
	checkError(t, err, "unknown_field", "/updates/0/set/_missing")
	for _, input := range []string{`{"A/B":"first","A/B":"again"}`, fmt.Sprintf(`{"%s":"first","A/B":"again"}`, d.Fields[0].ID)} {
		_, err = s.ValidateRow(jsontext.Value(input), nil, "/set")
		checkError(t, err, "duplicate_field", "/set/A~1B")
	}
	copy, err := s.Copy()
	if err != nil {
		t.Fatal(err)
	}
	other := copy.Definition()
	if copy.ID() == s.ID() || other.Fields[0].ID == d.Fields[0].ID || other.Fields[2].ID == d.Fields[2].ID || other.Fields[2].Config.Options[0].ID == d.Fields[2].Config.Options[0].ID || other.Indexes[0].Fields[0] != other.Fields[0].ID || other.FullText[0] != other.Fields[2].ID {
		t.Fatalf("copied identities: %+v -> %+v", d, other)
	}
	if id := base.NewWorkspaceViewID(); id.Validate() != nil {
		t.Fatalf("invalid allocated view %s", id)
	} else {
		_, err := ViewName(string(id), "/name")
		checkError(t, err, "invalid_config", "/name")
	}
	if field, err := s.Field(" café ", ""); err == nil {
		t.Fatalf("case-insensitive lookup: %+v", field)
	}
	if !slices.Equal(s.Definition().Indexes[0].Fields, d.Indexes[0].Fields) {
		t.Fatal("copy mutated snapshot")
	}
}

func TestClosedDefinitions(t *testing.T) {
	fieldID := base.NewWorkspaceFieldID()
	optionID := base.NewWorkspaceOptionID()
	for _, bad := range []struct{ spec, code, at string }{
		{`{"fields":[]}`, "invalid_config", "/fields"}, {`{"fields":[{"name":"a","kind":"text","schema":{}}]}`, "invalid_config", "/fields/0/schema"},
		{fmt.Sprintf(`{"fields":[{"name":"a","kind":"text","id":"%s"}]}`, fieldID), "invalid_config", "/fields/0/id"}, {fmt.Sprintf(`{"fields":[{"name":"%s","kind":"text"}]}`, fieldID), "invalid_config", "/fields/0/name"},
		{`{"fields":[{"name":"a","kind":"select","config":{"options":[{"id":"","name":"A"}]}}]}`, "invalid_config", "/fields/0/config/options/0/id"},
		{fmt.Sprintf(`{"fields":[{"name":"a","kind":"select","config":{"options":[{"name":"%s"}]}}]}`, optionID), "invalid_config", "/fields/0/config/options/0/name"},
		{`{"fields":[{"name":"a","kind":"text","config":{"multiple":false}}]}`, "invalid_config", "/fields/0/config/multiple"},
		{`{"fields":[{"name":"a","kind":"updatedBy","required":true}]}`, "invalid_config", "/fields/0/required"}, {`{"fields":[{"name":"a","kind":"multiSelect","primary":true}]}`, "invalid_config", "/fields/0/primary"},
		{`{"fields":[{"name":"a","kind":"formula"}]}`, "invalid_config", "/fields/0/kind"}, {`{"fields":[{"name":"a","kind":"checkbox"}],"fullText":["a"]}`, "invalid_config", "/fullText/0"},
		{`{"fields":[{"name":"a","kind":"number","config":{"format":"integer","decimals":1}}]}`, "invalid_config", "/fields/0/config/decimals"}, {`{"fields":[{"name":"a","kind":"number","config":{"decimals":9007199254740993}}]}`, "invalid_config", "/fields/0/config/decimals"},
		{`{"fields":[{"name":"a","kind":"number","config":{"format":"currency","currency":"ZZZ"}}]}`, "invalid_config", "/fields/0/config/currency"}, {`{"fields":[{"name":"a","kind":"date","config":{"timezone":"Local"}}]}`, "invalid_config", "/fields/0/config/timezone"},
		{`{"fields":[{"name":"a","kind":"text","required":null}]}`, "invalid_config", "/fields/0/required"}, {`{"fields":[{"name":"a\tb","kind":"text"}]}`, "invalid_config", "/fields/0/name"},
		{`{"fields":[{"name":"Café","kind":"text"},{"name":"Cafe\u0301","kind":"text"}]}`, "duplicate_field", "/fields/1/name"},
	} {
		_, err := Create("/data/T.data", jsontext.Value(bad.spec), nil)
		checkError(t, err, bad.code, jsontext.Pointer(bad.at))
	}
}

func checkError(t *testing.T, err error, code string, at jsontext.Pointer) *model.TableDiagnostic {
	t.Helper()
	d, ok := errors.AsType[*model.TableDiagnostic](err)
	if !ok || d.Code != code || d.FieldPath != at {
		t.Fatalf("want %s at %q, got %v", code, at, err)
	}
	return d
}

func TestDefinitionIdentity(t *testing.T) {
	bare := create(t, "").Definition()
	if len(bare.Fields) != 1 || bare.Fields[0].Name != "Name" || bare.Fields[0].Kind != "text" || !bare.Fields[0].Primary {
		t.Fatalf("path-only definition: %+v", bare)
	}
	table := create(t, `{"fields":[{"name":" A/B ","kind":"text"},{"name":"A%2FB","kind":"number","primary":true},{"name":"_meta","kind":"text"}]}`)
	definition := table.Definition()
	for index, name := range []string{"A/B", "A%2FB", "_meta"} {
		field, err := table.Field(name, "")
		if err != nil || field.ID.Validate() != nil || field.ID != definition.Fields[index].ID {
			t.Fatalf("%q: %+v %v", name, field, err)
		}
	}
	definition.Fields[1].Primary = false
	definition.Fields[0].Name = "renamed"
	changed, err := Open(table.ID(), "v2", encode(t, definition))
	if err != nil || changed.Definition().Fields[0].ID != definition.Fields[0].ID || changed.Definition().Fields[1].Primary {
		t.Fatalf("rename or clearing primary did not preserve field identity: %v", err)
	}
	_, err = table.Field(string(base.NewWorkspaceFieldID()), "/fields/0")
	checkError(t, err, "unknown_field", "/fields/0")
	_, err = Create("/data/T.data", jsontext.Value(`{"fields":[{"name":"a","kind":"text","primary":true},{"name":"b","kind":"text","primary":true}]}`), nil)
	checkError(t, err, "invalid_config", "/fields/1/primary")
}

func TestIndexFieldLimitOriginProjectsIndexFieldsLayerAndUnit(t *testing.T) {
	t.Parallel()
	_, err := Create("/data/Review.data", jsontext.Value(`{
		"fields":[
			{"name":"f1","kind":"text","primary":true},
			{"name":"f2","kind":"text"},
			{"name":"f3","kind":"text"},
			{"name":"f4","kind":"text"},
			{"name":"f5","kind":"text"},
			{"name":"f6","kind":"text"},
			{"name":"f7","kind":"text"},
			{"name":"f8","kind":"text"},
			{"name":"f9","kind":"text"}
		],
		"indexes":[{"name":"too_wide","fields":["f1","f2","f3","f4","f5","f6","f7","f8","f9"]}]
	}`), nil)
	publicErr, ok := errors.AsType[*model.WorkspaceError](model.WorkspacePublicError(err))
	if !ok {
		t.Fatalf("expected *model.WorkspaceError, got %T (%v)", err, err)
	}
	if publicErr.Code != "limit_exceeded" || publicErr.FieldPath != "/indexes/0/fields" || publicErr.Layer != "index" || publicErr.Unit != "fields" {
		t.Fatalf("projected index limit error = %+v, want code=limit_exceeded path=/indexes/0/fields layer=index unit=fields", publicErr)
	}
	if publicErr.Limit == nil || *publicErr.Limit != 8 || publicErr.Actual == nil || *publicErr.Actual != 9 {
		t.Fatalf("projected index limit bounds = limit:%v actual:%v, want 8 and 9", publicErr.Limit, publicErr.Actual)
	}
}
