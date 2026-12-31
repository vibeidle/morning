package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/library/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type writeTable struct {
	*table.Snapshot
	definition model.LibraryDefinition
	start      string
}
type batchRow struct {
	table base.LibraryNodeID
	row   base.LibraryRowID
}
type cells = map[base.LibraryFieldID]jsontext.Value
type writeUnit struct {
	*db.LibraryTx
	actor         model.LibraryActor
	viewScope     *model.ViewScope
	tables        map[base.LibraryNodeID]*writeTable
	refs          map[string]batchRow
	projections   map[*model.LibraryWriteItem][]base.LibraryFieldID
	patchState    *patchExecState
	latestRows    map[base.LibraryNodeID]map[base.LibraryRowID]model.LibraryRow
	deletedRows   map[base.LibraryNodeID]map[base.LibraryRowID]bool
	hasBulkDelete map[base.LibraryNodeID]bool
	stagedExists  map[base.LibraryNodeID]map[base.LibraryRowID]bool
	idChanAllowed map[base.ChannelID]bool
	resolvedIDs   map[string]resolvedIdentityCache
	rowExists     map[batchRow]bool
	fileExists    map[base.FileID]bool
}

type resolvedIdentityCache struct {
	canonical string
	ok        bool
}

// Apply borrows a locked business transaction. The caller decides whether to commit its changes and owns the only receipt.
func (s *Service) Apply(ctx context.Context, tx *db.LibraryTx, plan *ApplyItems) ([]model.LibraryWriteItem, error) {
	actor, err := authorizeWrite(ctx)
	if err != nil {
		return nil, err
	}
	unit := writeUnit{
		LibraryTx:     tx,
		actor:         actor,
		tables:        map[base.LibraryNodeID]*writeTable{},
		refs:          map[string]batchRow{},
		projections:   map[*model.LibraryWriteItem][]base.LibraryFieldID{},
		patchState:    newPatchExecState(s.observer),
		latestRows:    map[base.LibraryNodeID]map[base.LibraryRowID]model.LibraryRow{},
		deletedRows:   map[base.LibraryNodeID]map[base.LibraryRowID]bool{},
		hasBulkDelete: map[base.LibraryNodeID]bool{},
		stagedExists:  map[base.LibraryNodeID]map[base.LibraryRowID]bool{},
		idChanAllowed: map[base.ChannelID]bool{},
		resolvedIDs:   map[string]resolvedIdentityCache{},
		rowExists:     map[batchRow]bool{},
		fileExists:    map[base.FileID]bool{},
	}
	vs := model.ViewScopeFromContext(ctx)
	items := slices.Clone(plan.statuses)
	for _, op := range plan.items {
		part := items[op.start:op.end]
		if vs != nil {
			if op.Kind == "patch" {
				if !vs.CanWriteLibrary() {
					return items, errors.ErrPermissionDenied.New("View scope does not permit library document patches")
				}
			} else {
				tid, tErr := table.ResolveTableRef(op.Table, tx, "/table")
				if tErr != nil {
					err = tErr
				} else if !vs.CanReadTable(tid) {
					return items, model.BindingRequiredError(tid)
				} else if !vs.CanWriteTable(tid) {
					return items, errors.ErrPermissionDenied.New("View slot scope does not permit table writes")
				}
			}
		}
		if err == nil {
			if op.Kind == "patch" {
				err = unit.patch(op, part)
			} else {
				err = unit.rows(op, part)
			}
		}
		if err != nil {
			pos := max(slices.IndexFunc(part, func(item model.LibraryWriteItem) bool { return item.Status == "failed" }), 0)
			part[pos].Status = "failed"
			failure := business(err)
			if failure == nil {
				failure = model.LibraryFault("storage_error", "Library changes could not be stored", err)
			}
			failure.OperationIndex = part[pos].OperationIndex
			part[pos].Error = failure
			return items, failure
		}
	}
	if err := unit.refresh(items); err != nil {
		return items, err
	}
	if err := unit.touchMutatedTables(items); err != nil {
		return items, err
	}
	return items, finalizeDocumentsWithState(tx, &model.LibraryWriteResult{Items: items}, unit.patchState)
}

func (u *writeUnit) touchMutatedTables(items []model.LibraryWriteItem) error {
	seen := make(map[base.LibraryNodeID]bool)
	var touched []base.LibraryNodeID
	for _, item := range items {
		if item.Status != "applied" || item.NodeID == "" {
			continue
		}
		if item.Action != "table_insert" && item.Action != "table_update" && item.Action != "table_delete" &&
			item.Action != "insert" && item.Action != "update" && item.Action != "delete" && item.Action != "deleteWhere" {
			continue
		}
		if item.RowID == "" && item.Count != nil && *item.Count == 0 {
			continue
		}
		if _, isTable := u.tables[item.NodeID]; !isTable {
			continue
		}
		if !seen[item.NodeID] {
			seen[item.NodeID] = true
			touched = append(touched, item.NodeID)
		}
	}
	if len(touched) == 0 {
		return nil
	}
	return u.TouchNodeUpdatedAt(touched, time.Now())
}

func (u *writeUnit) recordLatestRow(row model.LibraryRow) {
	if u.latestRows == nil {
		return
	}
	if u.latestRows[row.TableID] == nil {
		u.latestRows[row.TableID] = map[base.LibraryRowID]model.LibraryRow{}
	}
	u.latestRows[row.TableID][row.ID] = row
	if u.deletedRows[row.TableID] != nil {
		delete(u.deletedRows[row.TableID], row.ID)
	}
	if u.rowExists != nil {
		u.rowExists[batchRow{row.TableID, row.ID}] = true
	}
}

func (u *writeUnit) recordDeletedRows(tableID base.LibraryNodeID, rowIDs ...base.LibraryRowID) {
	if u.deletedRows == nil {
		return
	}
	if u.deletedRows[tableID] == nil {
		u.deletedRows[tableID] = map[base.LibraryRowID]bool{}
	}
	for _, rowID := range rowIDs {
		u.deletedRows[tableID][rowID] = true
		if u.latestRows[tableID] != nil {
			delete(u.latestRows[tableID], rowID)
		}
		if u.stagedExists[tableID] != nil {
			delete(u.stagedExists[tableID], rowID)
		}
		if u.rowExists != nil {
			delete(u.rowExists, batchRow{tableID, rowID})
		}
	}
}

func (u *writeUnit) patch(op mutation, items []model.LibraryWriteItem) error {
	patch := op.parsed
	tx := u.LibraryTx
	if op.Ref != nil {
		node, err := u.Node(model.LibraryTarget{Ref: op.Ref})
		if err != nil {
			return err
		}
		current, err := u.Path(node)
		if err != nil {
			return err
		}
		patch.Sections = slices.Clone(patch.Sections)
		patch.Sections[0].Path = current
		items[0].Path = current
	}
	if err := patchPreflight(tx, patch); err != nil {
		if failure := business(err); failure != nil {
			for index, section := range patch.Sections {
				if section.Line == failure.PatchLine {
					items[index].Status = "failed"
					break
				}
			}
		}
		return err
	}
	return applySections(tx, patch.Sections, items, u.patchState)
}

func (u *writeUnit) load(id base.LibraryNodeID) (*writeTable, error) {
	if current := u.tables[id]; current != nil {
		return current, nil
	}
	definition, err := u.Definition(id)
	if err != nil {
		return nil, err
	}
	snap, err := table.Open(id, definition.ETag(), definition.Definition.Bytes())
	if err != nil {
		return nil, err
	}
	current := &writeTable{snap, definition, definition.ETag()}
	u.tables[id] = current
	return current, nil
}
func (u *writeUnit) Table(id base.LibraryNodeID) (*table.Snapshot, error) {
	current, err := u.load(id)
	if err != nil {
		return nil, err
	}
	return current.Snapshot, nil
}
func (u *writeUnit) RowExists(id base.LibraryNodeID, rowID base.LibraryRowID) (bool, error) {
	if u.stagedExists != nil && u.stagedExists[id][rowID] {
		return true, nil
	}
	if u.deletedRows != nil && u.deletedRows[id][rowID] {
		return false, nil
	}
	if u.latestRows != nil {
		if _, ok := u.latestRows[id][rowID]; ok {
			return true, nil
		}
	}
	if u.rowExists != nil {
		if found, cached := u.rowExists[batchRow{id, rowID}]; cached {
			return found, nil
		}
	}
	foundMap, err := u.LibraryRowsExistByID(id, []base.LibraryRowID{rowID})
	found := foundMap[rowID]
	if err == nil && u.rowExists != nil && found {
		u.rowExists[batchRow{id, rowID}] = true
	}
	return found, err
}

func (u *writeUnit) FileExists(id base.FileID) (bool, error) {
	if u.fileExists != nil {
		if found, cached := u.fileExists[id]; cached {
			return found, nil
		}
	}
	loaded, err := u.LibraryFilesByID([]base.FileID{id})
	if err != nil {
		return false, err
	}
	_, found := loaded[id]
	if u.fileExists != nil {
		u.fileExists[id] = found
	}
	return found, nil
}

func (u *writeUnit) IdentityChannelAllowed(channelID base.ChannelID) (bool, error) {
	if u.idChanAllowed != nil {
		if ok, cached := u.idChanAllowed[channelID]; cached {
			return ok, nil
		}
	}
	ok, err := u.LibraryTx.IdentityChannelAllowed(channelID)
	if err == nil && u.idChanAllowed != nil {
		u.idChanAllowed[channelID] = ok
	}
	return ok, err
}

func (u *writeUnit) ResolveIdentityURI(rawURI string) (string, bool, error) {
	if u.resolvedIDs != nil {
		if cached, ok := u.resolvedIDs[rawURI]; ok {
			return cached.canonical, cached.ok, nil
		}
	}
	canonical, ok, err := u.LibraryTx.ResolveIdentityURI(rawURI)
	if err == nil && u.resolvedIDs != nil {
		u.resolvedIDs[rawURI] = resolvedIdentityCache{canonical: canonical, ok: ok}
	}
	return canonical, ok, err
}

func (u *writeUnit) batchRef(raw jsontext.Value, id base.LibraryNodeID) (batchRow, bool, error) {
	if raw.Kind() != '{' {
		return batchRow{}, false, nil
	}
	var values map[string]jsontext.Value
	if err := json.Unmarshal(raw, &values); err != nil {
		return batchRow{}, false, err
	}
	v, ok := values["batchRef"]
	if !ok {
		return batchRow{}, false, nil
	}
	var key string
	if len(values) != 1 || json.Unmarshal(v, &key) != nil || key == "" {
		return batchRow{}, true, invalid("Expected one named batchRef")
	}
	ref, ok := u.refs[key]
	if !ok || ref.table != id {
		return batchRow{}, true, model.LibraryFailure("not_found", "Batch ref is absent or belongs to another table")
	}
	return ref, true, nil
}

func (u *writeUnit) locate(t *writeTable, raw jsontext.Value) (model.LibraryRow, bool, error) {
	prior, bound, err := u.batchRef(raw, t.ID())
	var row model.LibraryRow
	if err != nil {
		return row, false, err
	}
	id := prior.row
	if !bound {
		id, err = table.RowID(raw, "/row")
		if err != nil {
			return row, false, err
		}
	}
	if u.deletedRows != nil && u.deletedRows[t.ID()][id] {
		return row, false, model.LibraryFailure("not_found", "Row is missing from this table")
	}
	if u.latestRows != nil && !u.hasBulkDelete[t.ID()] {
		if cached, ok := u.latestRows[t.ID()][id]; ok {
			return cached, bound, nil
		}
	}
	row, ok, err := u.Row(t.ID(), id)
	if err != nil {
		return row, false, err
	}
	if !ok {
		return row, false, model.LibraryFailure("not_found", "Row is missing from this table")
	}
	return row, bound, nil
}

func (t *writeTable) liveCells(raw cells) cells {
	fields := t.Definition().Fields
	live := make(map[base.LibraryFieldID]bool, len(fields))
	for _, f := range fields {
		live[f.ID] = true
	}
	out := make(cells, len(raw))
	for k, v := range raw {
		if live[k] {
			out[k] = v
		}
	}
	return out
}

func (t *writeTable) field(ref string) (model.TableFieldInfo, error) {
	f, err := t.Field(ref, "")
	if err != nil && base.LibraryFieldID(ref).Validate() == nil {
		return f, &model.LibraryError{Code: "schema_changed", Message: "Observed field no longer exists", FieldID: base.LibraryFieldID(ref), DefinitionETag: t.ETag()}
	}
	return f, err
}
func (t *writeTable) fields(refs []string) ([]base.LibraryFieldID, error) {
	out := make([]base.LibraryFieldID, 0, len(refs))
	seen := map[base.LibraryFieldID]bool{}
	for _, ref := range refs {
		f, err := t.field(ref)
		if err != nil {
			return nil, err
		}
		if seen[f.ID] {
			return nil, invalid("Duplicate field alias")
		}
		seen[f.ID] = true
		out = append(out, f.ID)
	}
	return out, nil
}

func visitValues(t *writeTable, raw jsontext.Value, at jsontext.Pointer, visit func(model.TableFieldInfo, jsontext.Value, jsontext.Pointer) error) error {
	if raw.Kind() != '{' || !raw.IsValid() {
		return invalid("Expected an object of field values")
	}
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	seen := map[base.LibraryFieldID]bool{}
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil {
			return err
		}
		inputPath := at.AppendToken(key.String())
		field, err := t.field(key.String())
		if err != nil {
			if f := business(err); f != nil {
				f.FieldPath = string(inputPath)
				return f
			}
			return err
		}
		if seen[field.ID] {
			return invalid("Duplicate field alias")
		}
		seen[field.ID] = true
		v, err := dec.ReadValue()
		if err != nil {
			return err
		}
		if err := visit(field, v, inputPath); err != nil {
			return err
		}
	}
	return nil
}

func (u *writeUnit) setCell(t *writeTable, f model.TableFieldInfo, raw jsontext.Value, create bool, created *[]model.LibraryCreatedOption, at jsontext.Pointer) (jsontext.Value, error) {
	if create && (f.Kind == "select" || f.Kind == "multiSelect") {
		next := t.definition
		next.OptionsRevision++
		snap, added, err := t.ExtendOptions(string(f.ID), raw, next.ETag(), at)
		if err != nil {
			return nil, err
		}
		if len(added) > 0 {
			t.Snapshot, t.definition = snap, next
			*created = append(*created, added...)
		}
	}
	if f.Kind == "relation" && raw.Kind() != 'n' {
		resolve := func(v jsontext.Value) (jsontext.Value, error) {
			prior, bound, err := u.batchRef(v, f.Config.Table)
			if err != nil || !bound {
				return v, err
			}
			return json.Marshal(prior.row)
		}
		var err error
		if f.Config.Multiple && raw.Kind() == '[' {
			var list []jsontext.Value
			if err = json.Unmarshal(raw, &list); err != nil {
				return nil, err
			}
			for index, v := range list {
				list[index], err = resolve(v)
				if err != nil {
					return nil, err
				}
			}
			raw, err = json.Marshal(list)
		} else {
			raw, err = resolve(raw)
		}
		if err != nil {
			return nil, err
		}
	}
	return t.Cell(string(f.ID), raw, u, at)
}

func (u *writeUnit) rows(op mutation, items []model.LibraryWriteItem) error {
	id, err := table.ResolveTableRef(op.Table, u, "/table")
	if err != nil {
		return err
	}
	t, err := u.load(id)
	if err != nil {
		return err
	}
	if op.IfDefinitionETag != "" && op.IfDefinitionETag != t.start {
		return &model.LibraryError{Code: "schema_changed", Message: "Starting definition has changed", DefinitionETag: t.start}
	}
	var returning []base.LibraryFieldID
	if op.Returning != nil {
		returning, err = t.fields(op.Returning.Fields)
		if err != nil {
			return err
		}
	}
	switch op.Kind {
	case "check":
		items[0].NodeID = id
		items[0].DefinitionETag = t.ETag()
		items[0].Status = "unchanged"
		return nil
	case "checkRow":
		items[0].NodeID = id
		items[0].Status = "failed"
		row, fresh, err := u.locate(t, op.Row)
		if err != nil {
			return err
		}
		if err := guardRow(row, op.ETag, fresh); err != nil {
			return err
		}
		items[0].RowID, items[0].ETag, items[0].Status = row.ID, row.ETag(), "unchanged"
		return nil
	case "table_insert":
		return u.batchInsert(t, op, items, returning)
	case "table_update":
		return u.batchUpdate(t, op, items, returning)
	case "table_delete":
		return u.batchDelete(t, op, items)
	default:
		return invalid("Unknown Apply item kind")
	}
}

type stagedRow struct {
	isInsert     bool
	dirty        bool
	origRow      model.LibraryRow
	origCells    cells
	currentRow   model.LibraryRow
	currentCells cells
}

type matchTuple struct {
	key    string
	values []any
}

func canonicalMatchKey(matchIDs []base.LibraryFieldID, rowCells cells) (string, bool) {
	if len(matchIDs) == 1 {
		raw, ok := rowCells[matchIDs[0]]
		if !ok || len(raw) == 0 || raw.Kind() == 'n' || string(raw) == `""` {
			return "", false
		}
		return string(raw), true
	}
	var sb strings.Builder
	for i, fid := range matchIDs {
		raw, ok := rowCells[fid]
		if !ok || len(raw) == 0 || raw.Kind() == 'n' || string(raw) == `""` {
			return "", false
		}
		if i > 0 {
			sb.WriteByte(0)
		}
		sb.Write(raw)
	}
	return sb.String(), true
}

func runePrefix64(s string) string {
	runes := []rune(s)
	if len(runes) <= 64 {
		return s
	}
	return string(runes[:64])
}

func (u *writeUnit) batchLookupMatchRows(t *writeTable, tableID base.LibraryNodeID, matchFields []model.TableFieldInfo, tuples []matchTuple) (map[string][]model.LibraryRow, error) {
	out := make(map[string][]model.LibraryRow, len(tuples))
	if len(tuples) == 0 {
		return out, nil
	}
	wsql := u.SQL()
	matchIDs := make([]base.LibraryFieldID, len(matchFields))
	cols := make([]db.FieldSQL, len(matchFields))
	for i, f := range matchFields {
		matchIDs[i] = f.ID
		cols[i] = wsql.FieldColumn(f)
	}
	if len(matchFields) == 1 {
		col := cols[0]
		for chunk := range slices.Chunk(tuples, 250) {
			vals := make([]any, len(chunk))
			var prefixes []any
			if col.Prefix {
				prefixes = make([]any, len(chunk))
			}
			for i, tup := range chunk {
				vals[i] = tup.values[0]
				if col.Prefix {
					if s, ok := tup.values[0].(string); ok {
						prefixes[i] = runePrefix64(s)
					} else {
						prefixes[i] = tup.values[0]
					}
				}
			}
			var where string
			var args []any
			if col.Prefix {
				where = "r.table_id=? AND " + col.State + "=2 AND " + col.Index + " IN ? AND " + col.Value + " IN ?"
				args = []any{tableID, prefixes, vals}
			} else {
				where = "r.table_id=? AND " + col.State + "=2 AND " + col.Value + " IN ?"
				args = []any{tableID, vals}
			}
			rows, err := u.QueryLibraryRows(where, args, "r.id", len(chunk)*2+2)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				decoded, err := row.Values.Decode[cells]()
				if err != nil {
					return nil, err
				}
				if key, ok := canonicalMatchKey(matchIDs, decoded); ok {
					out[key] = append(out[key], row)
				}
			}
		}
		return out, nil
	}
	for chunk := range slices.Chunk(tuples, 80) {
		var sb strings.Builder
		args := make([]any, 0, 1+len(chunk)*len(matchFields)*2)
		sb.WriteString("r.table_id=? AND (")
		args = append(args, tableID)
		for i, tup := range chunk {
			if i > 0 {
				sb.WriteString(" OR ")
			}
			sb.WriteByte('(')
			for j, col := range cols {
				if j > 0 {
					sb.WriteString(" AND ")
				}
				sb.WriteString(col.State)
				sb.WriteString("=2 AND ")
				if col.Prefix {
					sb.WriteString(col.Index)
					sb.WriteString("=substr(?,1,64) AND ")
					sb.WriteString(col.Value)
					sb.WriteString("=?")
					args = append(args, tup.values[j], tup.values[j])
				} else {
					sb.WriteString(col.Value)
					sb.WriteString("=?")
					args = append(args, tup.values[j])
				}
			}
			sb.WriteByte(')')
		}
		sb.WriteByte(')')
		rows, err := u.QueryLibraryRows(sb.String(), args, "r.id", len(chunk)*2+2)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			decoded, err := row.Values.Decode[cells]()
			if err != nil {
				return nil, err
			}
			if key, ok := canonicalMatchKey(matchIDs, decoded); ok {
				out[key] = append(out[key], row)
			}
		}
	}
	return out, nil
}

func (u *writeUnit) flushDefinition(t *writeTable, working *writeTable) error {
	if working.Snapshot == t.Snapshot {
		return nil
	}
	definition, err := sqltype.EncodeJSON(working.Definition())
	if err != nil {
		return err
	}
	working.definition.Definition = definition
	if err := u.UpdateLibraryDefinition(working.definition); err != nil {
		return err
	}
	if err := rebuildOrdered(u.LibraryTx, t.Snapshot, working.Snapshot); err != nil {
		return err
	}
	*t = *working
	return nil
}

func (u *writeUnit) batchInsert(t *writeTable, op mutation, items []model.LibraryWriteItem, returning []base.LibraryFieldID) error {
	id := t.ID()
	var matchIDs []base.LibraryFieldID
	var matchFields []model.TableFieldInfo
	if len(op.Match) > 0 {
		var err error
		matchIDs, err = t.fields(op.Match)
		if err != nil {
			return err
		}
		matchFields = make([]model.TableFieldInfo, len(matchIDs))
		for i, fid := range matchIDs {
			f, fErr := t.field(string(fid))
			if fErr != nil {
				return fErr
			}
			if !f.Writable || f.Kind == "multiSelect" || f.Kind == "attachment" || f.Config.Multiple {
				return invalid("Match field must be a single-value writable field: " + f.Name)
			}
			matchFields[i] = f
		}
	}
	var anchor base.LibraryRowID
	before := false
	if op.Position != nil {
		anchor = op.Position.After
		if op.Position.Before != "" {
			anchor, before = op.Position.Before, true
		}
		if _, ok, e := u.Row(id, anchor); e != nil {
			return e
		} else if !ok {
			return model.LibraryFailure("not_found", "Missing position anchor")
		}
	}

	liveByKey := map[string]*stagedRow{}
	ambiguousKeys := map[string]bool{}
	if len(matchFields) > 0 {
		matchSet := make(map[base.LibraryFieldID]bool, len(matchFields))
		for _, f := range matchFields {
			matchSet[f.ID] = true
		}
		seenTuple := map[string]bool{}
		var lookupTuples []matchTuple
		for index := range items {
			mCells := cells{}
			if err := visitValues(t, op.Rows[index], "/rows/"+pointerIndex(index), func(f model.TableFieldInfo, v jsontext.Value, at jsontext.Pointer) error {
				if !matchSet[f.ID] {
					return nil
				}
				if v.Kind() == 'n' || string(v) == `""` {
					return nil
				}
				canonical, err := t.Cell(string(f.ID), v, u, at)
				if err != nil {
					return nil
				}
				mCells[f.ID] = canonical
				return nil
			}); err != nil {
				continue
			}
			key, ok := canonicalMatchKey(matchIDs, mCells)
			if !ok || seenTuple[key] {
				continue
			}
			seenTuple[key] = true
			vals := make([]any, len(matchIDs))
			valid := true
			for j, fid := range matchIDs {
				if err := json.Unmarshal(mCells[fid], &vals[j]); err != nil {
					valid = false
					break
				}
			}
			if valid {
				lookupTuples = append(lookupTuples, matchTuple{key: key, values: vals})
			}
		}
		dbMatches, err := u.batchLookupMatchRows(t, id, matchFields, lookupTuples)
		if err != nil {
			return err
		}
		for key, matched := range dbMatches {
			if len(matched) > 1 {
				ambiguousKeys[key] = true
				continue
			}
			if len(matched) == 1 {
				row := matched[0]
				decoded, err := row.Values.Decode[cells]()
				if err != nil {
					return err
				}
				liveByKey[key] = &stagedRow{
					isInsert:     false,
					origRow:      row,
					origCells:    decoded,
					currentRow:   row,
					currentCells: maps.Clone(decoded),
				}
			}
		}
	}

	now := sqltype.NormalizeTime(time.Now())
	working := *t
	var stagedInserts []*stagedRow
	var stagedUpdateOrder []*stagedRow
	stagedUpdateSeen := map[base.LibraryRowID]bool{}
	updateOnly := op.MatchMode == "update_only"

	for index := range items {
		item := &items[index]
		item.NodeID = id
		item.Status = "failed"
		candidate := working
		var created []model.LibraryCreatedOption
		values := cells{}
		err := visitValues(&working, op.Rows[index], "/rows/"+pointerIndex(index), func(f model.TableFieldInfo, v jsontext.Value, at jsontext.Pointer) error {
			var e error
			values[f.ID], e = u.setCell(&candidate, f, v, op.CreateOptions, &created, at)
			return e
		})
		if err != nil {
			return err
		}
		var matchKey string
		if len(matchFields) > 0 {
			rowPtr := "/rows/" + pointerIndex(index)
			for _, f := range matchFields {
				raw, ok := values[f.ID]
				if !ok || len(raw) == 0 || raw.Kind() == 'n' || string(raw) == `""` {
					return &model.LibraryError{
						Code:      "invalid_field",
						Message:   "Match field value is required and cannot be empty or null: " + f.Name,
						FieldPath: string(rowPtr.AppendToken(f.Name)),
					}
				}
			}
			matchKey, _ = canonicalMatchKey(matchIDs, values)
			if ambiguousKeys[matchKey] {
				return &model.LibraryError{
					Code:      "ambiguous_match",
					Message:   "Multiple existing rows match the supplied match key",
					FieldPath: string(rowPtr),
				}
			}
			if target, found := liveByKey[matchKey]; found {
				merged := working.liveCells(target.currentCells)
				maps.Copy(merged, values)
				stored, e := table.FinalValues(merged, "/rows")
				if e != nil {
					return e
				}
				item.Action = "update"
				if !bytes.Equal(stored.Bytes(), target.currentRow.Values.Bytes()) {
					target.currentRow.Values = stored
					target.currentRow.Revision++
					target.currentRow.UpdatedBy = u.actor.Principal
					target.currentRow.UpdatedAt = now
					target.currentCells = merged
					target.dirty = true
					working = candidate
					if !target.isInsert && !stagedUpdateSeen[target.currentRow.ID] {
						stagedUpdateSeen[target.currentRow.ID] = true
						stagedUpdateOrder = append(stagedUpdateOrder, target)
					}
					item.Status = "applied"
					if len(created) > 0 {
						item.CreatedOptions, item.DefinitionETag = created, working.ETag()
					}
				} else {
					item.Status = "unchanged"
				}
				if len(op.Refs) > 0 && op.Refs[index] != nil {
					u.refs[*op.Refs[index]] = batchRow{id, target.currentRow.ID}
				}
				item.RowID, item.ETag = target.currentRow.ID, target.currentRow.ETag()
				u.projections[item] = returning
				continue
			}
			if updateOnly {
				item.Action = "update"
				item.Status = "unchanged"
				continue
			}
		}

		stored, e := table.FinalValues(values, "/rows")
		if e != nil {
			return e
		}
		rowID := base.NewLibraryRowID()
		row := model.LibraryRow{
			ID:        rowID,
			TableID:   id,
			Values:    stored,
			Revision:  1,
			CreatedBy: u.actor.Principal,
			CreatedAt: now,
			UpdatedBy: u.actor.Principal,
			UpdatedAt: now,
		}
		working = candidate
		sr := &stagedRow{
			isInsert:     true,
			dirty:        true,
			currentRow:   row,
			currentCells: values,
		}
		stagedInserts = append(stagedInserts, sr)
		if u.stagedExists[id] == nil {
			u.stagedExists[id] = map[base.LibraryRowID]bool{}
		}
		u.stagedExists[id][rowID] = true
		if matchKey != "" {
			liveByKey[matchKey] = sr
		}
		if len(op.Refs) > 0 && op.Refs[index] != nil {
			u.refs[*op.Refs[index]] = batchRow{id, rowID}
		}
		item.Status = "applied"
		item.RowID, item.ETag = rowID, row.ETag()
		u.projections[item] = returning
		if len(created) > 0 {
			item.CreatedOptions, item.DefinitionETag = created, working.ETag()
		}
	}

	if err := u.flushDefinition(t, &working); err != nil {
		return err
	}
	if len(stagedInserts) > 0 {
		positions, err := u.RowPositions(id, anchor, before, len(stagedInserts))
		if err != nil {
			return err
		}
		insertRows := make([]model.LibraryRow, len(stagedInserts))
		for i, sr := range stagedInserts {
			sr.currentRow.Position = positions[i]
			insertRows[i] = sr.currentRow
		}
		if err := u.InsertRowsBatch(insertRows); err != nil {
			return err
		}
		for _, row := range insertRows {
			u.recordLatestRow(row)
		}
		if err := u.flushInsertedSideTables(t, insertRows); err != nil {
			return err
		}
	}
	if len(stagedUpdateOrder) > 0 {
		updateRows := make([]model.LibraryRow, len(stagedUpdateOrder))
		for i, sr := range stagedUpdateOrder {
			updateRows[i] = sr.currentRow
		}
		if err := u.UpdateRowsBatch(id, updateRows); err != nil {
			return err
		}
		for _, row := range updateRows {
			u.recordLatestRow(row)
		}
		if err := u.flushUpdatedSideTables(t, stagedUpdateOrder); err != nil {
			return err
		}
	}
	return nil
}

func (u *writeUnit) batchUpdate(t *writeTable, op mutation, items []model.LibraryWriteItem, returning []base.LibraryFieldID) error {
	id := t.ID()
	prefetchIDs := make([]base.LibraryRowID, 0, len(items))
	prefetchSeen := make(map[base.LibraryRowID]bool, len(items))
	for index := range items {
		obj, err := closedObject(op.Updates[index], "row", "set unset expect expectMissing")
		if err != nil {
			continue
		}
		if _, bound, bErr := u.batchRef(obj["row"], id); bErr != nil || bound {
			continue
		}
		rowID, rErr := table.RowID(obj["row"], "/row")
		if rErr != nil || prefetchSeen[rowID] {
			continue
		}
		if u.latestRows[id] != nil && !u.hasBulkDelete[id] {
			if _, ok := u.latestRows[id][rowID]; ok {
				continue
			}
		}
		prefetchSeen[rowID] = true
		prefetchIDs = append(prefetchIDs, rowID)
	}
	prefetched := make(map[base.LibraryRowID]model.LibraryRow, len(prefetchIDs))
	if len(prefetchIDs) > 0 {
		for chunk := range slices.Chunk(prefetchIDs, 500) {
			foundRows, err := u.LibraryRowsByID(id, chunk)
			if err != nil {
				return err
			}
			for _, r := range foundRows {
				prefetched[r.ID] = r
			}
		}
	}

	now := sqltype.NormalizeTime(time.Now())
	working := *t
	seen := map[base.LibraryRowID]bool{}
	stagedByID := map[base.LibraryRowID]*stagedRow{}
	var stagedOrder []*stagedRow

	for index := range items {
		item := &items[index]
		item.NodeID = id
		item.Status = "failed"
		var update struct {
			Row, Set, Expect     jsontext.Value
			Unset, ExpectMissing []string
		}
		obj, e := closedObject(op.Updates[index], "row", "set unset expect expectMissing")
		if e != nil {
			return e
		}
		update.Row, update.Set, update.Expect = obj["row"], obj["set"], obj["expect"]
		for key, dst := range map[string]*[]string{"unset": &update.Unset, "expectMissing": &update.ExpectMissing} {
			if raw, ok := obj[key]; ok {
				if err := decode(raw, dst); err != nil {
					return err
				}
			}
		}
		prior, fresh, err := u.batchRef(update.Row, id)
		if err != nil {
			return err
		}
		rowID := prior.row
		if !fresh {
			rowID, err = table.RowID(update.Row, "/row")
			if err != nil {
				return err
			}
		}
		var row model.LibraryRow
		var old cells
		if existing := stagedByID[rowID]; existing != nil {
			row = existing.currentRow
			old = existing.currentCells
		} else {
			var found bool
			if u.deletedRows[id][rowID] {
				found = false
			} else if r, ok := u.latestRows[id][rowID]; ok && !u.hasBulkDelete[id] {
				row, found = r, true
			} else if r, ok := prefetched[rowID]; ok {
				row, found = r, true
			} else {
				row, found, err = u.Row(id, rowID)
				if err != nil {
					return err
				}
			}
			if !found {
				return model.LibraryFailure("not_found", "Row is missing from this table")
			}
			old, e = row.Values.Decode[cells]()
			if e != nil {
				return e
			}
			old = working.liveCells(old)
		}
		if seen[row.ID] && !fresh {
			return invalid("Duplicate ordinary row target")
		}
		seen[row.ID] = true

		unset, e := working.fields(update.Unset)
		if e != nil {
			return e
		}
		next := maps.Clone(old)
		touched := slices.Clone(unset)
		type assignment struct {
			field model.TableFieldInfo
			value jsontext.Value
			at    jsontext.Pointer
		}
		var assignments []assignment
		for _, fid := range unset {
			if e := working.CheckClear(string(fid), "/unset"); e != nil {
				return e
			}
			delete(next, fid)
		}
		if len(update.Set) > 0 {
			e = visitValues(&working, update.Set, "/updates/"+pointerIndex(index)+"/set", func(f model.TableFieldInfo, v jsontext.Value, at jsontext.Pointer) error {
				if slices.Contains(unset, f.ID) {
					return invalid("Set and unset overlap")
				}
				touched = append(touched, f.ID)
				assignments = append(assignments, assignment{f, v.Clone(), at})
				return nil
			})
			if e != nil {
				return e
			}
		}
		if len(touched) == 0 {
			return invalid("Supply at least one set or unset field")
		}
		if e = u.expect(&working, row, old, update.Expect, update.ExpectMissing, "/updates/"+pointerIndex(index)+"/expect"); e != nil {
			return e
		}
		candidate := working
		var created []model.LibraryCreatedOption
		for _, set := range assignments {
			next[set.field.ID], e = u.setCell(&candidate, set.field, set.value, op.CreateOptions, &created, set.at)
			if e != nil {
				return e
			}
		}
		values, e := table.FinalValues(next, "/values")
		if e != nil {
			return e
		}
		oldValues := cells{}
		for _, fid := range touched {
			if v, ok := old[fid]; ok {
				v, e = working.PublicCell(string(fid), v)
				if e != nil {
					return e
				}
				oldValues[fid] = v
			} else {
				item.OldMissing = append(item.OldMissing, fid)
			}
		}
		item.Old, e = json.Marshal(oldValues, json.Deterministic(true))
		if e != nil {
			return e
		}
		if !bytes.Equal(values.Bytes(), row.Values.Bytes()) {
			sr := stagedByID[row.ID]
			if sr == nil {
				sr = &stagedRow{
					isInsert:     false,
					origRow:      row,
					origCells:    old,
					currentRow:   row,
					currentCells: old,
				}
				stagedByID[row.ID] = sr
				stagedOrder = append(stagedOrder, sr)
			}
			sr.currentRow.Values = values
			sr.currentRow.Revision++
			sr.currentRow.UpdatedBy = u.actor.Principal
			sr.currentRow.UpdatedAt = now
			sr.currentCells = next
			sr.dirty = true
			row = sr.currentRow
			working = candidate
			item.Status = "applied"
			if len(created) > 0 {
				item.CreatedOptions, item.DefinitionETag = created, working.ETag()
			}
		} else {
			item.Status = "unchanged"
		}
		item.RowID, item.ETag = row.ID, row.ETag()
		u.projections[item] = append(touched, returning...)
	}

	if err := u.flushDefinition(t, &working); err != nil {
		return err
	}
	if len(stagedOrder) > 0 {
		updateRows := make([]model.LibraryRow, len(stagedOrder))
		for i, sr := range stagedOrder {
			updateRows[i] = sr.currentRow
		}
		if err := u.UpdateRowsBatch(id, updateRows); err != nil {
			return err
		}
		for _, row := range updateRows {
			u.recordLatestRow(row)
		}
		if err := u.flushUpdatedSideTables(t, stagedOrder); err != nil {
			return err
		}
	}
	return nil
}

func (u *writeUnit) batchDelete(t *writeTable, op mutation, items []model.LibraryWriteItem) error {
	id := t.ID()
	if op.Filter != nil {
		items[0].NodeID = id
		items[0].Status = "failed"
		if err := u.deleteWhere(t, op, &items[0]); err != nil {
			return err
		}
		u.hasBulkDelete[id] = true
		delete(u.latestRows, id)
		return nil
	}
	seen := map[base.LibraryRowID]bool{}
	deleteIDs := make([]base.LibraryRowID, 0, len(items))
	for index := range items {
		item := &items[index]
		item.NodeID = id
		item.Status = "failed"
		obj, e := closedObject(op.Rows[index], "row", "etag")
		if e != nil {
			return e
		}
		row, fresh, err := u.locate(t, obj["row"])
		if err != nil {
			return err
		}
		if seen[row.ID] && !fresh {
			return invalid("Duplicate ordinary row target")
		}
		seen[row.ID] = true
		var tag string
		if value, ok := obj["etag"]; ok {
			if err := decode(value, &tag); err != nil {
				return err
			}
		}
		if err := guardRow(row, tag, fresh); err != nil {
			return err
		}
		if err := u.DeleteRows(id, row.ID); err != nil {
			return err
		}
		u.recordDeletedRows(id, row.ID)
		deleteIDs = append(deleteIDs, row.ID)
		item.RowID, item.Status = row.ID, "applied"
	}
	_ = deleteIDs
	return nil
}

type tableSideGroups struct {
	hasMembers      bool
	hasRelations    bool
	hasIdentityRefs bool
	hasFullText     bool
	memberFields    []base.LibraryFieldID
	relationFields  []base.LibraryFieldID
	identityFields  []base.LibraryFieldID
	searchFields    []base.LibraryFieldID
	primaryAuditUpd bool
}

func inspectTableSideGroups(snap *table.Snapshot) tableSideGroups {
	def := snap.Definition()
	var g tableSideGroups
	fullTextSet := make(map[base.LibraryFieldID]bool, len(def.FullText))
	for _, fid := range def.FullText {
		fullTextSet[fid] = true
	}
	g.hasFullText = len(def.FullText) > 0
	for _, f := range def.Fields {
		if f.Kind == "multiSelect" || f.Kind == "attachment" || f.Config.Multiple {
			g.hasMembers = true
			g.memberFields = append(g.memberFields, f.ID)
		}
		if f.Kind == "relation" || f.Kind == "file" {
			g.hasRelations = true
			g.relationFields = append(g.relationFields, f.ID)
		}
		if isLibraryRefFieldKind(f.Kind) {
			g.hasIdentityRefs = true
			g.identityFields = append(g.identityFields, f.ID)
		}
		if g.hasFullText && (fullTextSet[f.ID] || f.Primary) {
			g.searchFields = append(g.searchFields, f.ID)
			if f.Primary && (f.Kind == "updatedAt" || f.Kind == "updatedBy") {
				g.primaryAuditUpd = true
			}
		}
	}
	return g
}

func anyFieldChanged(oldCells, newCells cells, fieldIDs []base.LibraryFieldID) bool {
	for _, fid := range fieldIDs {
		ov, okOld := oldCells[fid]
		nv, okNew := newCells[fid]
		if okOld != okNew || !bytes.Equal(ov, nv) {
			return true
		}
	}
	return false
}

func (u *writeUnit) flushInsertedSideTables(t *writeTable, rows []model.LibraryRow) error {
	groups := inspectTableSideGroups(t.Snapshot)
	if !groups.hasMembers && !groups.hasRelations && !groups.hasIdentityRefs && !groups.hasFullText {
		return nil
	}
	tableID := t.ID()
	var members []model.LibraryMember
	var edges []model.LibraryRelation
	var identityRefs []model.LibraryIdentityRef
	var searchObjects []model.SearchObject
	var proj *readProjection
	if groups.hasFullText {
		proj = adminProjection(u)
	}
	for _, row := range rows {
		indexes, err := t.Indexes(row)
		if err != nil {
			return err
		}
		var ftFields map[string]string
		for fid, projection := range indexes {
			if groups.hasMembers {
				for _, m := range projection.Members {
					members = append(members, model.LibraryMember{TableID: tableID, FieldID: fid, RowID: row.ID, ValueDigest: MemberDigest(m)})
				}
			}
			if groups.hasRelations {
				for _, edge := range projection.Edges {
					edges = append(edges, model.LibraryRelation{SourceID: string(row.ID), SourceTableID: tableID, FieldID: fid, NodeID: edge.NodeID, RowID: edge.RowID})
				}
			}
			if groups.hasIdentityRefs {
				for _, uri := range projection.IdentityRefs {
					identityRefs = append(identityRefs, model.LibraryIdentityRef{IdentityURI: uri, NodeID: tableID, FieldID: fid, RowID: row.ID})
				}
			}
			if groups.hasFullText && len(projection.FullText) > 0 {
				if ftFields == nil {
					ftFields = map[string]string{}
				}
				ftFields[string(fid)] = strings.Join(projection.FullText, "\n")
			}
		}
		if len(ftFields) > 0 {
			text, err := sqltype.EncodeJSON(ftFields)
			if err != nil {
				return err
			}
			title, err := t.Title(row, proj)
			if err != nil {
				return err
			}
			searchObjects = append(searchObjects, model.SearchObject{
				Key:       string(row.ID),
				Kind:      "row",
				NodeID:    tableID,
				RowID:     row.ID,
				Reference: "morning://tables/" + string(tableID) + "/rows/" + string(row.ID),
				Fields:    text,
				Title:     title,
			})
		}
	}
	if len(members) > 0 {
		if err := u.InsertLibraryMembersBatch(members); err != nil {
			return err
		}
	}
	if len(edges) > 0 {
		if err := u.ReplaceRelationsBatch(nil, edges, true); err != nil {
			return err
		}
	}
	if len(identityRefs) > 0 {
		if err := u.ReplaceLibraryRowIdentityRefsBatch(tableID, nil, identityRefs, true); err != nil {
			return err
		}
	}
	if len(searchObjects) > 0 {
		if err := u.PutSearchObjectsBatch(searchObjects, nil, true); err != nil {
			return err
		}
	}
	return nil
}

func (u *writeUnit) flushUpdatedSideTables(t *writeTable, updated []*stagedRow) error {
	groups := inspectTableSideGroups(t.Snapshot)
	if !groups.hasMembers && !groups.hasRelations && !groups.hasIdentityRefs && !groups.hasFullText {
		return nil
	}
	tableID := t.ID()
	var memberRowIDs []base.LibraryRowID
	var members []model.LibraryMember
	var relationSourceIDs []string
	var edges []model.LibraryRelation
	var identityRowIDs []base.LibraryRowID
	var identityRefs []model.LibraryIdentityRef
	var searchObjects []model.SearchObject
	var deleteSearchKeys []string
	var proj *readProjection

	for _, sr := range updated {
		mChanged := groups.hasMembers && anyFieldChanged(sr.origCells, sr.currentCells, groups.memberFields)
		rChanged := groups.hasRelations && anyFieldChanged(sr.origCells, sr.currentCells, groups.relationFields)
		iChanged := groups.hasIdentityRefs && anyFieldChanged(sr.origCells, sr.currentCells, groups.identityFields)
		sChanged := groups.hasFullText && (groups.primaryAuditUpd || anyFieldChanged(sr.origCells, sr.currentCells, groups.searchFields))
		if !mChanged && !rChanged && !iChanged && !sChanged {
			continue
		}
		indexes, err := t.Indexes(sr.currentRow)
		if err != nil {
			return err
		}
		rowID := sr.currentRow.ID
		if mChanged {
			memberRowIDs = append(memberRowIDs, rowID)
			for fid, projection := range indexes {
				for _, m := range projection.Members {
					members = append(members, model.LibraryMember{TableID: tableID, FieldID: fid, RowID: rowID, ValueDigest: MemberDigest(m)})
				}
			}
		}
		if rChanged {
			relationSourceIDs = append(relationSourceIDs, string(rowID))
			for fid, projection := range indexes {
				for _, edge := range projection.Edges {
					edges = append(edges, model.LibraryRelation{SourceID: string(rowID), SourceTableID: tableID, FieldID: fid, NodeID: edge.NodeID, RowID: edge.RowID})
				}
			}
		}
		if iChanged {
			identityRowIDs = append(identityRowIDs, rowID)
			for fid, projection := range indexes {
				for _, uri := range projection.IdentityRefs {
					identityRefs = append(identityRefs, model.LibraryIdentityRef{IdentityURI: uri, NodeID: tableID, FieldID: fid, RowID: rowID})
				}
			}
		}
		if sChanged {
			ftFields := map[string]string{}
			for fid, projection := range indexes {
				if len(projection.FullText) > 0 {
					ftFields[string(fid)] = strings.Join(projection.FullText, "\n")
				}
			}
			if len(ftFields) == 0 {
				deleteSearchKeys = append(deleteSearchKeys, string(rowID))
			} else {
				if proj == nil {
					proj = adminProjection(u)
				}
				text, err := sqltype.EncodeJSON(ftFields)
				if err != nil {
					return err
				}
				title, err := t.Title(sr.currentRow, proj)
				if err != nil {
					return err
				}
				searchObjects = append(searchObjects, model.SearchObject{
					Key:       string(rowID),
					Kind:      "row",
					NodeID:    tableID,
					RowID:     rowID,
					Reference: "morning://tables/" + string(tableID) + "/rows/" + string(rowID),
					Fields:    text,
					Title:     title,
				})
			}
		}
	}
	if len(memberRowIDs) > 0 {
		if err := u.ReplaceLibraryMembersBatch(memberRowIDs, members); err != nil {
			return err
		}
	}
	if len(relationSourceIDs) > 0 {
		if err := u.ReplaceRelationsBatch(relationSourceIDs, edges, false); err != nil {
			return err
		}
	}
	if len(identityRowIDs) > 0 {
		if err := u.ReplaceLibraryRowIdentityRefsBatch(tableID, identityRowIDs, identityRefs, false); err != nil {
			return err
		}
	}
	if len(searchObjects) > 0 || len(deleteSearchKeys) > 0 {
		if err := u.PutSearchObjectsBatch(searchObjects, deleteSearchKeys, false); err != nil {
			return err
		}
	}
	return nil
}

func guardRow(row model.LibraryRow, tag string, newlyLocked bool) error {
	if newlyLocked && tag == "" {
		return nil
	}
	if tag == "" || tag != row.ETag() {
		return &model.LibraryError{Code: "etag_conflict", Message: "Observed row ETag differs", RowID: row.ID, CurrentETag: row.ETag()}
	}
	return nil
}

func (u *writeUnit) expect(t *writeTable, row model.LibraryRow, old cells, expect jsontext.Value, missing []string, path jsontext.Pointer) error {
	ids, err := t.fields(missing)
	if err != nil {
		return err
	}
	conflicts := cells{}
	var absent []base.LibraryFieldID
	check := func(fid base.LibraryFieldID, want jsontext.Value) error {
		v, e := t.StoredCell(fid, old, row)
		if e != nil {
			return e
		}
		if bytes.Equal(want, v) {
			return nil
		}
		if v == nil {
			absent = append(absent, fid)
			return nil
		}
		conflicts[fid], e = t.PublicCell(string(fid), v)
		return e
	}
	for _, id := range ids {
		if err := check(id, nil); err != nil {
			return err
		}
	}
	if len(expect) > 0 {
		err = visitValues(t, expect, path, func(f model.TableFieldInfo, v jsontext.Value, at jsontext.Pointer) error {
			if slices.Contains(ids, f.ID) {
				return invalid("expect and expectMissing overlap")
			}
			want, e := t.ObservedCell(string(f.ID), v, u, at)
			if e != nil {
				return e
			}
			return check(f.ID, want)
		})
		if err != nil {
			return err
		}
	}
	if len(conflicts)+len(absent) == 0 {
		return nil
	}
	current, err := json.Marshal(conflicts)
	if err != nil {
		return err
	}
	return &model.LibraryError{Code: "cell_conflict", Message: "Observed cells differ", RowID: row.ID, DefinitionETag: t.ETag(), CurrentETag: row.ETag(), Current: current, CurrentMissing: absent}
}

func MemberDigest(member string) string {
	hash := sha256.Sum256([]byte(member))
	return hex.EncodeToString(hash[:])
}

func (u *writeUnit) refresh(items []model.LibraryWriteItem) error {
	needFetch := map[base.LibraryNodeID][]base.LibraryRowID{}
	needFetchSeen := map[batchRow]bool{}
	for index := range items {
		item := &items[index]
		if _, project := u.projections[item]; !project || item.RowID == "" {
			continue
		}
		if u.deletedRows[item.NodeID][item.RowID] {
			continue
		}
		if !u.hasBulkDelete[item.NodeID] {
			if _, ok := u.latestRows[item.NodeID][item.RowID]; ok {
				continue
			}
		}
		key := batchRow{item.NodeID, item.RowID}
		if !needFetchSeen[key] {
			needFetchSeen[key] = true
			needFetch[item.NodeID] = append(needFetch[item.NodeID], item.RowID)
		}
	}
	fetched := map[batchRow]model.LibraryRow{}
	for tableID, rowIDs := range needFetch {
		for chunk := range slices.Chunk(rowIDs, 500) {
			rows, err := u.LibraryRowsByID(tableID, chunk)
			if err != nil {
				return err
			}
			for _, r := range rows {
				fetched[batchRow{tableID, r.ID}] = r
			}
		}
	}
	for index := range items {
		item := &items[index]
		ids, project := u.projections[item]
		if !project {
			continue
		}
		var row model.LibraryRow
		var found bool
		if u.deletedRows[item.NodeID][item.RowID] {
			found = false
		} else if !u.hasBulkDelete[item.NodeID] {
			if r, ok := u.latestRows[item.NodeID][item.RowID]; ok {
				row, found = r, true
			} else if r, ok := fetched[batchRow{item.NodeID, item.RowID}]; ok {
				row, found = r, true
			}
		} else if r, ok := fetched[batchRow{item.NodeID, item.RowID}]; ok {
			row, found = r, true
		}
		if !found {
			item.ETag = ""
			item.Values = nil
			continue
		}
		item.ETag = row.ETag()
		t := u.tables[row.TableID]
		if len(item.CreatedOptions) > 0 {
			item.DefinitionETag = t.ETag()
		}
		if len(ids) == 0 {
			continue
		}
		stored, err := row.Values.Decode[cells]()
		if err != nil {
			return err
		}
		values := cells{}
		for _, fid := range ids {
			v, err := t.StoredCell(fid, stored, row)
			if err != nil {
				return err
			}
			if len(v) > 0 {
				values[fid], err = t.PublicCell(string(fid), v)
				if err != nil {
					return err
				}
			}
		}
		item.Values, err = json.Marshal(values, json.Deterministic(true))
		if err != nil {
			return err
		}
	}
	return nil
}
