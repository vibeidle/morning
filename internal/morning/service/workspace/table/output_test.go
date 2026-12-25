package table_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
)

type proposalFile struct {
	table.Targets
	id     base.WorkspaceNodeID
	target *table.Snapshot
}

func (f proposalFile) Node(ref model.WorkspaceTarget) (model.WorkspaceNode, error) {
	if f.target != nil && ref.Ref != nil && ref.Ref.NodeID == f.target.ID() {
		return model.WorkspaceNode{ID: f.target.ID(), Kind: "table"}, nil
	}
	if ref.Ref != nil && ref.Ref.NodeID == f.id {
		return model.WorkspaceNode{ID: f.id, Kind: "document"}, nil
	}
	return model.WorkspaceNode{}, model.WorkspaceFailure("not_found", "No such node")
}

func TestNativeReferenceProposalsMatchCells(t *testing.T) {
	file := proposalFile{id: base.NewWorkspaceNodeID()}
	for _, test := range []struct{ kind, prefix, segment string }{
		{"file", "morning://files/", string(file.id)},
	} {
		t.Run(test.kind, func(t *testing.T) {
			s, err := table.Create("/data/Refs.data", jsontext.Value(fmt.Sprintf(`{"fields":[{"name":"Source","kind":%q}]}`, test.kind)), nil)
			if err != nil {
				t.Fatal(err)
			}
			validator, _ := schema(t, s, []string{"Source"}, false)
			for _, segment := range []string{test.segment, "%FF", test.segment + "?", test.segment + "#"} {
				raw, err := json.Marshal(test.prefix + segment)
				if err != nil {
					t.Fatal(err)
				}
				proposal, err := json.Marshal(map[string]jsontext.Value{"Source": raw})
				if err != nil {
					t.Fatal(err)
				}
				_, cellErr := s.Cell("Source", raw, file, "/values/Source")
				schemaErr := agenttool.ValidateJSON(validator, proposal)
				if segment == test.segment {
					if cellErr != nil || schemaErr != nil {
						t.Fatalf("valid URI: cell=%v proposal=%v", cellErr, schemaErr)
					}
					continue
				}
				d, ok := errors.AsType[*model.TableDiagnostic](cellErr)
				if !ok || d.Code != "invalid_reference" || d.FieldPath != "/values/Source" || schemaErr == nil {
					t.Errorf("malformed %q: cell=%v proposal=%v", segment, cellErr, schemaErr)
				}
			}
		})
	}
}

func schema(t *testing.T, s *table.Snapshot, refs []string, open bool) (*jsonschema.Schema, model.TableOutputSchema) {
	t.Helper()
	out, err := s.OutputSchema(refs, s.ETag(), open)
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := workspace.CompileValueSchema(out.Schema)
	if err != nil {
		t.Fatalf("derived schema does not compile: %s %v", out.Schema, err)
	}
	return compiled, out
}

func TestNativeReferenceSchemeCase(t *testing.T) {
	file := proposalFile{id: base.NewWorkspaceNodeID()}
	for _, tc := range []struct{ kind, suffix, canonical string }{
		{"file", "://files/" + string(file.id), string(file.id)},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			snapshot, err := table.Create("/data/Refs.data", jsontext.Value(fmt.Sprintf(`{"fields":[{"name":"Source","kind":%q}]}`, tc.kind)), nil)
			if err != nil {
				t.Fatal(err)
			}
			validator, _ := schema(t, snapshot, []string{"Source"}, false)
			for _, scheme := range []string{"morning", "MoRnInG"} {
				raw, err := json.Marshal(scheme + tc.suffix)
				if err != nil {
					t.Fatal(err)
				}
				proposal, err := json.Marshal(map[string]jsontext.Value{"Source": raw})
				if err != nil {
					t.Fatal(err)
				}
				cell, cellErr := snapshot.Cell("Source", raw, file, "/values/Source")
				if schemaErr := agenttool.ValidateJSON(validator, proposal); cellErr != nil || schemaErr != nil || string(cell) != fmt.Sprintf("%q", tc.canonical) {
					t.Errorf("%s: cell=%s want=%q, cell error=%v, proposal error=%v", scheme, cell, tc.canonical, cellErr, schemaErr)
				}
			}
		})
	}
}

func TestSparseOutputSchema(t *testing.T) {
	s, err := table.Create("/data/T.data", jsontext.Value(`{"fields":[{"name":"code","kind":"text"},{"name":"skills","kind":"multiSelect","description":"Candidate skills","config":{"options":[{"name":"SQL"}]}},{"name":"status","kind":"select","config":{"options":[{"name":"New"},{"name":"Following"},{"name":"Won"}]}},{"name":"empty","kind":"multiSelect"},{"name":"audit","kind":"createdAt"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	fields := s.Fields()
	skill, status := string(fields[1].ID), string(fields[2].ID)
	opened, out := schema(t, s, []string{"skills"}, true)
	if !slices.Equal(out.Fields, []model.TableOutputField{{Name: "skills", FieldID: fields[1].ID}}) || out.TableID != s.ID() || out.DefinitionETag != s.ETag() || !strings.Contains(string(out.Schema), "Candidate skills") || strings.Contains(string(out.Schema), "required") {
		t.Fatalf("selected sparse contract: %+v", out)
	}
	if err := opened.Validate(map[string]any{"skills": []any{"Go"}}); err != nil {
		t.Fatal(err)
	}
	if err := opened.Validate(map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if opened.Validate(map[string]any{skill: []any{"Go"}}) == nil || opened.Validate(map[string]any{"skills": []any{"Go", "Go"}}) == nil {
		t.Fatal("accepted an extra property or duplicate option")
	}
	closed, _ := schema(t, s, []string{status}, false)
	if closed.Validate(map[string]any{"status": "New"}) != nil || closed.Validate(map[string]any{"status": "qualifed"}) == nil {
		t.Fatal("open skills leaked into closed status")
	}
	raw, err := json.Marshal(map[string]any{skill: []string{"SQL"}})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.ValidateRow(raw, nil, "/values")
	if want := fmt.Sprintf(`{"%s":[%q]}`, skill, fields[1].Config.Options[0].ID); err != nil || string(stored.Bytes()) != want {
		t.Fatalf("sparse proposal should be stored without the omitted cells: %s %v", stored.Bytes(), err)
	}
	text, _ := schema(t, s, []string{"code"}, false)
	if err := text.Validate(map[string]any{"code": nil}); err != nil {
		t.Fatal(err)
	}
	_, err = s.Cell("status", jsontext.Value(`"qualifed"`), nil, "/updates/0/set/Status")
	d, ok := errors.AsType[*model.TableDiagnostic](err)
	if !ok || d.Code != "unknown_option" || d.FieldPath != "/updates/0/set/Status" || !slices.Equal(d.ValidOptions, []string{"New", "Following", "Won"}) || d.OptionsPage == nil || !d.OptionsPage.Complete || d.OptionsPage.Offset != 0 || d.OptionsPage.Total != 3 {
		t.Fatalf("unknown option diagnostic: %+v", d)
	}
	_, err = s.Cell("skills", jsontext.Value(`["Go"]`), nil, "/skills")
	if err == nil || len(s.Fields()[1].Config.Options) != 1 {
		t.Fatal("derivation created an option")
	}
	empty, out := schema(t, s, []string{"empty"}, false)
	if empty.Validate(map[string]any{"empty": []any{}}) != nil || empty.Validate(map[string]any{"empty": []any{"Go"}}) == nil || strings.Contains(string(out.Schema), `"enum":[]`) {
		t.Fatalf("empty dictionary: %s", out.Schema)
	}
	for _, sel := range [][]string{nil, {"audit"}, {"skills", skill}} {
		if _, err := s.OutputSchema(sel, s.ETag(), false); err == nil {
			t.Fatalf("invalid selection accepted: %v", sel)
		}
	}
	if _, err := s.OutputSchema([]string{"skills"}, "stale", false); err == nil {
		t.Fatal("stale derivation succeeded")
	}
}

func TestReferenceProposalsPermitRepetitions(t *testing.T) {
	targetTable, err := table.Create("/data/Target.data", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	file := proposalFile{id: base.NewWorkspaceNodeID(), target: targetTable}
	s, err := table.Create("/data/T.data", jsontext.Value(fmt.Sprintf(`{"fields":[{"name":"e","kind":"relation","config":{"table":%q,"multiple":true}},{"name":"m","kind":"text"},{"name":"url","kind":"url"}]}`, targetTable.ID())), file)
	if err != nil {
		t.Fatal(err)
	}
	definition := s.Definition()
	target := targetTable.ID()
	raw, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	relations, err := table.Open(s.ID(), "v2", raw)
	if err != nil {
		t.Fatal(err)
	}
	compiled, out := schema(t, relations, []string{"m", "e", "url"}, false)
	wantFields := []model.TableOutputField{{Name: "m", FieldID: definition.Fields[1].ID}, {Name: "e", FieldID: definition.Fields[0].ID}, {Name: "url", FieldID: definition.Fields[2].ID}}
	if !slices.Equal(out.Fields, wantFields) {
		t.Fatalf("proposal fields: got %v, want %v", out.Fields, wantFields)
	}
	channel := "morning://channels/" + string(base.NewChannelID()) + "/sessions/s/messages/m"
	id := string(base.NewWorkspaceRowID())
	uri := "morning://tables/" + string(target) + "/rows/" + id
	proposal := map[string]any{"m": channel, "e": []any{id, id, uri}, "url": "javascript:example"}
	if err := compiled.Validate(proposal); err != nil || strings.Contains(string(out.Schema), "uniqueItems") {
		t.Fatalf("reference proposals: %v %s", err, out.Schema)
	}
	proposal["e"] = []any{"morning://files/nope"}
	if compiled.Validate(proposal) == nil {
		t.Fatal("malformed relation proposal accepted")
	}
}

func TestOutputKindsAndNullability(t *testing.T) {
	s, err := table.Create("/data/T.data", jsontext.Value(`{"fields":[{"name":"number","kind":"number","config":{"format":"integer"}},{"name":"check","kind":"checkbox"},{"name":"day","kind":"date"},{"name":"instant","kind":"date","config":{"withTime":true}},{"name":"payload","kind":"text"},{"name":"e","kind":"text"},{"name":"file","kind":"file"},{"name":"s","kind":"text"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	refs := []string{"number", "check", "day", "instant", "payload", "e", "file", "s"}
	compiled, _ := schema(t, s, refs, false)
	file := string(base.NewWorkspaceNodeID())
	for i, pair := range [][2]any{{12.0, 3.5}, {true, "true"}, {"2026-11-21", "2026-02-29"}, {"2026-11-21T01:00:00.123456789Z", "2026-11-21T01:00:00"}, {"plain", 12}, {"plain", 12}, {"morning://files/" + file, "media://" + file}, {"plain", 12}} {
		name := refs[i]
		if err := compiled.Validate(map[string]any{name: pair[0]}); err != nil {
			t.Fatalf("%s rejected %v: %v", refs[i], pair[0], err)
		}
		if compiled.Validate(map[string]any{name: pair[1]}) == nil {
			t.Errorf("%s admitted %v", refs[i], pair[1])
		}
		nullErr := compiled.Validate(map[string]any{name: nil})
		if nullErr != nil {
			t.Errorf("%s nullability: %v", refs[i], nullErr)
		}
	}
}
