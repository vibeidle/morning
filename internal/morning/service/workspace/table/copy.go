package table

import (
	"encoding/json/v2"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Copy copies the definition, not rows or views. Positions pair old/new field and option IDs for the caller.
func (s *Snapshot) Copy() (*Snapshot, error) {
	d := s.Definition()
	ids := map[base.WorkspaceFieldID]base.WorkspaceFieldID{}
	for i := range d.Fields {
		f := &d.Fields[i]
		id := base.NewWorkspaceFieldID()
		ids[f.ID], f.ID = id, id
		for i := range f.Config.Options {
			f.Config.Options[i].ID = base.NewWorkspaceOptionID()
		}
	}
	remap := func(fields []base.WorkspaceFieldID) {
		for i, id := range fields {
			fields[i] = ids[id]
		}
	}
	remap(d.FullText)
	for _, index := range d.Indexes {
		remap(index.Fields)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return compile(base.NewWorkspaceNodeID(), "", "", raw, false, nil)
}
