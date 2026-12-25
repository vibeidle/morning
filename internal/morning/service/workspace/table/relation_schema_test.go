package table_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
)

type relationTarget struct {
	table.Targets
	tableID base.WorkspaceNodeID
	rowID   base.WorkspaceRowID
}

func (target relationTarget) RowExists(tableID base.WorkspaceNodeID, rowID base.WorkspaceRowID) (bool, error) {
	return tableID == target.tableID && rowID == target.rowID, nil
}

func TestRelationURIProposalsMatchCells(t *testing.T) {
	target := relationTarget{tableID: base.NewWorkspaceNodeID(), rowID: base.NewWorkspaceRowID()}
	fieldID := base.NewWorkspaceFieldID()
	definition := fmt.Sprintf(`{"name":"Links","fields":[{"id":%q,"name":"Link","kind":"relation","config":{"table":%q}}]}`, fieldID, target.tableID)
	snapshot, err := table.Open(base.NewWorkspaceNodeID(), "v1", jsontext.Value(definition))
	if err != nil {
		t.Fatal(err)
	}
	validator, _ := schema(t, snapshot, []string{"Link"}, false)
	path := fmt.Sprintf("://tables/%s/rows/%s", target.tableID, target.rowID)
	mixed := "MoRnInG" + path
	for _, sample := range []struct {
		name, uri string
		valid     bool
	}{
		{"lower", "morning" + path, true},
		{"mixed", mixed, true},
		{"empty-query", mixed + "?", false},
		{"empty-fragment", mixed + "#", false},
		{"invalid-utf8", mixed + "%FF", false},
		{"wrong-table", fmt.Sprintf("MoRnInG://tables/%s/rows/%s", snapshot.ID(), target.rowID), false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			raw, err := json.Marshal(sample.uri)
			if err != nil {
				t.Fatal(err)
			}
			proposal, err := json.Marshal(map[string]jsontext.Value{"Link": raw})
			if err != nil {
				t.Fatal(err)
			}
			cell, cellErr := snapshot.Cell("Link", raw, target, "/set/Link")
			schemaErr := agenttool.ValidateJSON(validator, proposal)
			if sample.valid {
				if cellErr != nil || schemaErr != nil || string(cell) != fmt.Sprintf("%q", target.rowID) {
					t.Fatalf("want row %s: cell=%s error=%v, schema=%v", target.rowID, cell, cellErr, schemaErr)
				}
				return
			}
			diagnostic, ok := errors.AsType[*model.TableDiagnostic](cellErr)
			if !ok || diagnostic.Code != "invalid_reference" || diagnostic.FieldPath != "/set/Link" || schemaErr == nil {
				t.Fatalf("want both to reject %q: cell=%v, schema=%v", sample.uri, cellErr, schemaErr)
			}
		})
	}
}
