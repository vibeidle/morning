package table

import (
	"encoding/json/jsontext"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type library struct {
	target *Snapshot
	row    base.LibraryRowID
	file   base.LibraryNodeID
}

func (l library) Node(ref model.LibraryTarget) (model.LibraryNode, error) {
	if ref.Path == "/data/T.data" || ref.Ref != nil && ref.Ref.NodeID == l.target.ID() {
		return model.LibraryNode{ID: l.target.ID(), Kind: "table"}, nil
	}
	if ref.Path == "/data/note.md" || ref.Ref != nil && ref.Ref.NodeID == l.file {
		return model.LibraryNode{ID: l.file, Kind: "document"}, nil
	}
	return model.LibraryNode{}, model.LibraryFailure("not_found", "No such node")
}
func (l library) RowExists(id base.LibraryNodeID, rowID base.LibraryRowID) (bool, error) {
	return id == l.target.ID() && rowID == l.row, nil
}
func (library) FileExists(base.FileID) (bool, error) { return false, nil }
func (l library) FilePath(id base.LibraryNodeID) (string, bool, error) {
	return "/data/note.md", id == l.file, nil
}
func (l library) RowTitle(table base.LibraryNodeID, id base.LibraryRowID) (string, bool, error) {
	return "Customer 1", table == l.target.ID() && id == l.row, nil
}
func (library) ResolveIdentityURI(string) (string, bool, error)  { return "", false, nil }
func (library) IdentityInfo(string) (IdentityLabel, bool, error) { return IdentityLabel{}, false, nil }
func (library) SessionLabel(string, string) (string, string, bool, error) {
	return "", "", false, nil
}
func (library) RedactChannelURI(_, raw string) (string, bool) { return raw, false }
func (library) PrincipalName(string) (string, bool, error)    { return "", false, nil }

func TestPrimaryOptionalAndMissing(t *testing.T) {
	rowID := base.NewLibraryRowID()
	l := library{target: create(t, "")}
	s, err := Create("/data/M.data", jsontext.Value(`{"fields":[{"name":"anything","kind":"text"},{"name":"links","kind":"relation","config":{"multiple":true,"table":"/data/T.data"}}]}`), l)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []*Snapshot{l.target, s} {
		v, err := table.ValidateRow(jsontext.Value(`{}`), nil, "")
		if err != nil {
			t.Fatal(err)
		}
		row := model.LibraryRow{ID: rowID, Values: v}
		title, err := table.Title(row, nil)
		if err != nil || title != string(rowID) {
			t.Fatalf("empty title %q: %v", title, err)
		}
		got, fields, err := table.ProjectRow(row, nil, false, "id", nil)
		if err != nil || len(fields) != len(table.Fields()) || len(got.Values) != 0 {
			t.Fatalf("requested missing values: %+v, %v, %v", got, fields, err)
		}
	}
}
