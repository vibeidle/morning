package workspace

import (
	"encoding/json/jsontext"
	"strconv"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
)

func pointerIndex(index int) jsontext.Pointer { return jsontext.Pointer(strconv.Itoa(index)) }

func orderedIndexes(snap *table.Snapshot) ([]db.WorkspaceIndex, error) {
	if snap == nil {
		return nil, nil
	}
	indexes := snap.Definition().Indexes
	out := make([]db.WorkspaceIndex, 0, len(indexes))
	for _, index := range indexes {
		fields := make([]model.TableFieldInfo, 0, len(index.Fields))
		for _, id := range index.Fields {
			field, err := snap.Field(string(id), "/indexes")
			if err != nil {
				return nil, err
			}
			fields = append(fields, field)
		}
		out = append(out, db.WorkspaceIndex{Name: index.Name, Fields: fields})
	}
	return out, nil
}

func orderedIndexMap(snap *table.Snapshot) (map[string]db.WorkspaceIndex, error) {
	list, err := orderedIndexes(snap)
	if err != nil {
		return nil, err
	}
	out := make(map[string]db.WorkspaceIndex, len(list))
	for _, idx := range list {
		out[idx.Name] = idx
	}
	return out, nil
}

func rebuildOrdered(tx *db.WorkspaceTx, before, after *table.Snapshot) error {
	var tableID base.WorkspaceNodeID
	if after != nil {
		tableID = after.ID()
	} else if before != nil {
		tableID = before.ID()
	} else {
		return nil
	}
	old, err := orderedIndexes(before)
	if err != nil {
		return err
	}
	next, err := orderedIndexes(after)
	if err != nil {
		return err
	}
	return tx.SyncOrderedIndexes(tableID, old, next)
}

func boundOrder(snap *table.Snapshot, sorts []model.TableSort, path jsontext.Pointer) ([]model.TableSort, error) {
	if len(sorts) > 8 {
		return nil, model.WorkspaceLimit("query", "sort", len(sorts), 8)
	}
	out := make([]model.TableSort, len(sorts))
	seen := map[base.WorkspaceFieldID]bool{}
	for index, sort := range sorts {
		at := path + "/" + pointerIndex(index)
		if path == "/sort" {
			at += "/field"
		}
		f, err := snap.Field(sort.Field, at)
		if err != nil {
			return nil, err
		}
		if !f.Sortable || seen[f.ID] {
			return nil, invalid("Sort requires distinct sortable fields")
		}
		seen[f.ID] = true
		out[index] = model.TableSort{Field: string(f.ID), Desc: sort.Desc}
	}
	return out, nil
}
