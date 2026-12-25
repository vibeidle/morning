package table

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strconv"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type Edge struct {
	NodeID base.WorkspaceNodeID
	RowID  base.WorkspaceRowID
}

// CellIndex is a rebuildable projection, not a reconstruction of the stored list.
type CellIndex struct {
	Presence     string
	Empty        bool
	Ordered      jsontext.Value
	Members      []string
	Edges        []Edge
	IdentityRefs []string
	FullText     []string
}

// Indexes projects one row without target lookups, including real host audit columns.
func (s *Snapshot) Indexes(row model.WorkspaceRow) (map[base.WorkspaceFieldID]CellIndex, error) {
	cells, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
	if err != nil {
		return nil, err
	}
	out := make(map[base.WorkspaceFieldID]CellIndex, len(s.fields))
	meta := rowMeta(row)
	for _, f := range s.fields {
		raw, err := stored(f, cells, meta)
		if err != nil {
			return nil, err
		}
		index, err := f.index(raw)
		if err != nil {
			return nil, err
		}
		out[f.ID] = index
	}
	return out, nil
}

func isRefFieldKind(kind string) bool {
	return kind == "identity" || kind == "session" || kind == "message"
}

func (f field) index(raw jsontext.Value) (CellIndex, error) {
	if len(raw) == 0 {
		return CellIndex{Presence: "missing", Empty: true}, nil
	}
	if raw.Kind() == 'n' {
		return CellIndex{Presence: "null", Empty: true}, nil
	}
	out := CellIndex{Presence: "value", Empty: string(raw) == `""` || string(raw) == "[]"}
	if f.ordered() {
		out.Ordered = raw
	}
	if !f.multiple() && !f.rule.strong && !isRefFieldKind(f.Kind) && !f.rule.options && !f.fullText {
		return out, nil
	}
	var list []string
	if f.multiple() {
		if err := json.Unmarshal(raw, &list); err != nil {
			return CellIndex{}, err
		}
	} else {
		text, ok := stringOf(raw)
		if !ok {
			return CellIndex{}, errors.New("workspace table: invalid stored string")
		}
		list = []string{text}
	}
	seen := map[string]bool{}
	for _, member := range list {
		if seen[member] {
			continue
		}
		seen[member] = true
		if f.multiple() {
			out.Members = append(out.Members, member)
		}
		if f.rule.strong {
			edge := Edge{NodeID: base.WorkspaceNodeID(member)}
			if f.Kind == "relation" {
				edge = Edge{NodeID: f.Config.Table, RowID: base.WorkspaceRowID(member)}
			}
			out.Edges = append(out.Edges, edge)
		}
		if isRefFieldKind(f.Kind) {
			out.IdentityRefs = append(out.IdentityRefs, member)
		}
		text := member
		if f.rule.options {
			index, ok := f.options[member]
			if !ok {
				return CellIndex{}, errors.New("workspace table: option missing from dictionary")
			}
			if f.ordered() {
				out.Ordered = jsontext.Value(strconv.Itoa(index))
			}
			text = f.Config.Options[index].Name
		}
		if f.fullText {
			out.FullText = append(out.FullText, text)
		}
	}
	return out, nil
}
