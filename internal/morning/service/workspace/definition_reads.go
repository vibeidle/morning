package workspace

import (
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func indexTableDescription(tx *db.WorkspaceTx, t *table.Snapshot) error {
	d := t.Definition()
	title := d.Name
	var description string
	var tags []string
	if node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: t.ID()}}); err == nil {
		if node.Name != "" {
			title = node.Name
		}
		description = node.Description
		tags = model.DecodeWorkspaceTags(node.Tags)
	}
	fields := map[string]string{"name": title}
	if description != "" {
		fields["description"] = description
	}
	if len(tags) > 0 {
		fields["tags"] = strings.Join(tags, " ")
	}
	for _, f := range d.Fields {
		fields[string(f.ID)] = strings.TrimSuffix(f.Name+"\n"+f.Description, "\n")
	}
	data, err := sqltype.EncodeJSON(fields)
	if err != nil {
		return err
	}
	return tx.PutSearchObject(model.SearchObject{Key: string(t.ID()), Kind: "table", NodeID: t.ID(), Title: title, Reference: "morning://files/" + string(t.ID()), Fields: data})
}

type ViewInsertion struct{ Field, Before, After base.WorkspaceFieldID }

func definitionViewOrder(original []base.WorkspaceFieldID, fields []model.TableField, insertions []ViewInsertion) []base.WorkspaceFieldID {
	order := slices.Clone(original)
	for _, pos := range insertions {
		if slices.Contains(order, pos.Field) {
			continue
		}
		dest := len(order)
		if index := slices.Index(order, pos.Before); index >= 0 {
			dest = index
		} else if index := slices.Index(order, pos.After); index >= 0 {
			dest = index + 1
		}
		order = slices.Insert(order, dest, pos.Field)
	}
	live := make(map[base.WorkspaceFieldID]bool, len(fields))
	for _, field := range fields {
		live[field.ID] = true
		if !slices.Contains(order, field.ID) {
			order = append(order, field.ID)
		}
	}
	return slices.DeleteFunc(order, func(id base.WorkspaceFieldID) bool { return !live[id] })
}

func primaryFieldID(fields []model.TableField) base.WorkspaceFieldID {
	for _, f := range fields {
		if f.Primary {
			return f.ID
		}
	}
	return ""
}

func sameFieldConfigForSearch(a, b model.TableFieldConfig) bool {
	if !sameNonOptionConfig(a, b) {
		return false
	}
	if len(b.Options) >= len(a.Options) && slices.Equal(a.Options, b.Options[:len(a.Options)]) {
		return true
	}
	return slices.Equal(a.Options, b.Options)
}

func needsRowSearchRefresh(before, after *table.Snapshot) bool {
	if after == nil {
		return false
	}
	afterDef := after.Definition()
	if len(afterDef.FullText) == 0 && (before == nil || len(before.Definition().FullText) == 0) {
		return false
	}
	if before == nil {
		return true
	}
	beforeDef := before.Definition()
	if primaryFieldID(beforeDef.Fields) != primaryFieldID(afterDef.Fields) {
		return true
	}
	beforeSet := make(map[base.WorkspaceFieldID]bool, len(beforeDef.FullText))
	for _, id := range beforeDef.FullText {
		beforeSet[id] = true
	}
	for _, id := range afterDef.FullText {
		if !beforeSet[id] {
			return true
		}
	}
	beforeFields := make(map[base.WorkspaceFieldID]model.TableField, len(beforeDef.Fields))
	for _, f := range beforeDef.Fields {
		beforeFields[f.ID] = f
	}
	afterFields := make(map[base.WorkspaceFieldID]model.TableField, len(afterDef.Fields))
	for _, f := range afterDef.Fields {
		afterFields[f.ID] = f
	}
	watched := slices.Clone(afterDef.FullText)
	if primary := primaryFieldID(afterDef.Fields); primary != "" && !slices.Contains(watched, primary) {
		watched = append(watched, primary)
	}
	for _, id := range watched {
		bf, okB := beforeFields[id]
		af, okA := afterFields[id]
		if !okB || !okA || bf.Kind != af.Kind || !sameFieldConfigForSearch(bf.Config, af.Config) {
			return true
		}
	}
	return false
}

func RefreshDefinitionReads(tx *db.WorkspaceTx, before, after *table.Snapshot, insertions []ViewInsertion) error {
	return refreshDefinitionReads(tx, before, after, insertions, false)
}

func refreshDefinitionReads(tx *db.WorkspaceTx, before, after *table.Snapshot, insertions []ViewInsertion, forceRowSearch bool) error {
	if err := rebuildOrdered(tx, before, after); err != nil {
		return err
	}
	if after == nil {
		return nil
	}
	if err := indexTableDescription(tx, after); err != nil {
		return err
	}
	u := transactionTables(tx)
	t, err := u.load(after.ID())
	if err != nil {
		return err
	}
	views, err := tx.TableViews(after.ID())
	if err != nil {
		return err
	}
	fields := after.Definition().Fields
	for _, stored := range views {
		read, err := storedView(stored)
		if err != nil {
			return err
		}
		view := read.View
		view.FieldOrder = definitionViewOrder(view.FieldOrder, fields, insertions)
		removed := func(id base.WorkspaceFieldID) bool { return !slices.Contains(view.FieldOrder, id) }
		view.Hidden = slices.DeleteFunc(view.Hidden, removed)
		for id := range view.Widths {
			if removed(id) {
				delete(view.Widths, id)
			}
		}
		if view.FrozenFieldID != "" && removed(view.FrozenFieldID) {
			view.FrozenFieldID = ""
		}
		cleanupViewOptionalFields(&view, fields)
		issues, err := viewDiagnostics(u, t, view, before)
		if err != nil {
			return err
		}
		for i := range issues {
			if issues[i].LastName != "" {
				continue
			}
			if idx := slices.IndexFunc(read.Issues, func(old model.ViewIssue) bool {
				return old.FieldPath == issues[i].FieldPath && old.FieldID == issues[i].FieldID
			}); idx >= 0 {
				issues[i].LastName = read.Issues[idx].LastName
			}
		}
		if _, err = persistView(u, &stored, view, issues); err != nil {
			return err
		}
	}
	if before != nil && before.ETag() != after.ETag() {
		if err := tx.TouchWorkspaceTable(after.ID()); err != nil {
			return err
		}
	}
	if len(after.Definition().FullText) == 0 {
		if before != nil && len(before.Definition().FullText) > 0 {
			return tx.DeleteSearchObjects("node_id = ? AND kind = 'row'", after.ID())
		}
		return nil
	}
	if before != nil {
		afterFT := make(map[base.WorkspaceFieldID]bool, len(after.Definition().FullText))
		for _, id := range after.Definition().FullText {
			afterFT[id] = true
		}
		for _, id := range before.Definition().FullText {
			if !afterFT[id] {
				if err := tx.DeleteSearchFieldFragments(after.ID(), id); err != nil {
					return err
				}
			}
		}
	}
	if !forceRowSearch && !needsRowSearchRefresh(before, after) {
		return nil
	}
	marker := ""
	proj := adminProjection(u)
	for {
		rows, err := tx.QueryWorkspaceRows("r.table_id=? AND r.id>?", []any{after.ID(), marker}, "r.id", 500)
		if err != nil {
			return err
		}
		var objects []model.SearchObject
		var deleteKeys []string
		for _, row := range rows {
			indexes, err := after.Indexes(row)
			if err != nil {
				return err
			}
			ftFields := map[string]string{}
			for fid, projection := range indexes {
				if len(projection.FullText) > 0 {
					ftFields[string(fid)] = strings.Join(projection.FullText, "\n")
				}
			}
			if len(ftFields) == 0 {
				deleteKeys = append(deleteKeys, string(row.ID))
			} else {
				text, err := sqltype.EncodeJSON(ftFields)
				if err != nil {
					return err
				}
				title, err := after.Title(row, proj)
				if err != nil {
					return err
				}
				objects = append(objects, model.SearchObject{
					Key:       string(row.ID),
					Kind:      "row",
					NodeID:    after.ID(),
					RowID:     row.ID,
					Reference: "morning://tables/" + string(after.ID()) + "/rows/" + string(row.ID),
					Fields:    text,
					Title:     title,
				})
			}
			marker = string(row.ID)
		}
		if err := tx.PutSearchObjectsBatch(objects, deleteKeys, false); err != nil {
			return err
		}
		if len(rows) < 500 {
			return nil
		}
	}
}
