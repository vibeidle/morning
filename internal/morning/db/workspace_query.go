package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ApplyQueryGuard sets SET LOCAL statement_timeout on PostgreSQL read transactions to match ctx deadline (capped at 5s).
func (w *WorkspaceTx) ApplyQueryGuard(ctx context.Context) error {
	if !w.SQL().postgres() {
		return nil
	}
	ms := 5000
	if deadline, ok := ctx.Deadline(); ok {
		rem := int(time.Until(deadline).Milliseconds())
		if rem <= 0 {
			return context.DeadlineExceeded
		}
		if rem < ms {
			ms = rem
		}
	}
	return w.tx.Exec(fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", ms)).Error
}

// QueryWorkspaceRows executes compiler-owned SQL, never public SQL input.
func (w *WorkspaceTx) QueryWorkspaceRows(where string, args []any, order string, limit int) ([]model.WorkspaceRow, error) {
	return w.QueryWorkspaceRowsExtended("", where, args, order, limit, 0)
}

// QueryWorkspaceRowsExtended executes compiler-owned row selection with optional JOINs and OFFSET.
func (w *WorkspaceTx) QueryWorkspaceRowsExtended(joins, where string, args []any, order string, limit, offset int) ([]model.WorkspaceRow, error) {
	rows := []model.WorkspaceRow{}
	q := w.tx.Table("workspace_rows AS r").Select(w.workspaceRowSelect("r"))
	if joins != "" {
		q = q.Joins(joins)
	}
	q = q.Where(where, args...)
	if order != "" {
		q = q.Order(order)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	if offset > 0 {
		q = q.Offset(offset)
	}
	err := q.Find(&rows).Error
	return rows, err
}

// QueryWorkspaceRowsDeduplicated executes a joined row query deduplicated to at most one row per main r.id before outer ordering and pagination.
func (w *WorkspaceTx) QueryWorkspaceRowsDeduplicated(
	joins string,
	where string,
	args []any,
	orderSelects string,
	innerOrder string,
	outerOrder string,
	limit int,
	offset int,
) ([]model.WorkspaceRow, error) {
	var sb strings.Builder
	sb.WriteString(`SELECT id, table_id, "values", position, revision, created_at, updated_at, created_by, updated_by FROM (SELECT `)
	sb.WriteString(w.workspaceRowSelect("r"))
	if orderSelects != "" {
		sb.WriteString(", ")
		sb.WriteString(orderSelects)
	}
	sb.WriteString(", ROW_NUMBER() OVER (PARTITION BY r.id ORDER BY ")
	sb.WriteString(innerOrder)
	sb.WriteString(") AS __rn FROM workspace_rows AS r")
	if joins != "" {
		sb.WriteByte(' ')
		sb.WriteString(joins)
	}
	if where != "" {
		sb.WriteString(" WHERE ")
		sb.WriteString(where)
	}
	sb.WriteString(") AS __dedup WHERE __rn = 1")
	if outerOrder != "" {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(outerOrder)
	}
	if limit > 0 {
		fmt.Fprintf(&sb, " LIMIT %d", limit)
	}
	if offset > 0 {
		fmt.Fprintf(&sb, " OFFSET %d", offset)
	}
	rows := []model.WorkspaceRow{}
	err := w.tx.Raw(sb.String(), args...).Scan(&rows).Error
	return rows, err
}

// QueryWorkspaceGroupsDeduplicated executes a joined aggregate query with per-grain window rankings before outer GROUP BY, HAVING, and pagination.
func (w *WorkspaceTx) QueryWorkspaceGroupsDeduplicated(
	baseSelect string,
	baseSelectArgs []any,
	joins string,
	where string,
	whereArgs []any,
	rankExprs string,
	outerSelect string,
	outerGroup string,
	having string,
	havingArgs []any,
	order string,
	orderArgs []any,
	limit int,
	offset int,
) ([]map[string]any, error) {
	var sb strings.Builder
	allArgs := make([]any, 0, len(baseSelectArgs)+len(whereArgs)+len(havingArgs)+len(orderArgs))
	sb.WriteString("WITH __base AS (SELECT ")
	sb.WriteString(baseSelect)
	sb.WriteString(" FROM workspace_rows AS r")
	allArgs = append(allArgs, baseSelectArgs...)
	if joins != "" {
		sb.WriteByte(' ')
		sb.WriteString(joins)
	}
	if where != "" {
		sb.WriteString(" WHERE ")
		sb.WriteString(where)
		allArgs = append(allArgs, whereArgs...)
	}
	sb.WriteString("), __ranked AS (SELECT *, ")
	sb.WriteString(rankExprs)
	sb.WriteString(" FROM __base) SELECT ")
	sb.WriteString(outerSelect)
	sb.WriteString(" FROM __ranked")
	if outerGroup != "" {
		sb.WriteString(" GROUP BY ")
		sb.WriteString(outerGroup)
	}
	if having != "" {
		sb.WriteString(" HAVING ")
		sb.WriteString(having)
		allArgs = append(allArgs, havingArgs...)
	}
	if order != "" {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(order)
		allArgs = append(allArgs, orderArgs...)
	}
	if limit > 0 {
		fmt.Fprintf(&sb, " LIMIT %d", limit)
	}
	if offset > 0 {
		fmt.Fprintf(&sb, " OFFSET %d", offset)
	}
	rows := []map[string]any{}
	err := w.tx.Raw(sb.String(), allArgs...).Scan(&rows).Error
	return rows, err
}

// QueryWorkspaceGroups executes a compiler-owned bounded aggregate projection.
func (w *WorkspaceTx) QueryWorkspaceGroups(projection, where string, args []any, group, order string, limit int) ([]map[string]any, error) {
	return w.QueryWorkspaceGroupsExtended(projection, nil, "", where, args, group, nil, "", nil, order, nil, limit, 0)
}

// QueryWorkspaceGroupsExtended executes a compiler-owned aggregate query with optional JOINs, GROUP BY, HAVING, ORDER BY, LIMIT, and OFFSET.
func (w *WorkspaceTx) QueryWorkspaceGroupsExtended(
	projection string,
	selectArgs []any,
	joins string,
	where string,
	whereArgs []any,
	group string,
	groupArgs []any,
	having string,
	havingArgs []any,
	order string,
	orderArgs []any,
	limit int,
	offset int,
) ([]map[string]any, error) {
	var sb strings.Builder
	allArgs := make([]any, 0, len(selectArgs)+len(whereArgs)+len(groupArgs)+len(havingArgs)+len(orderArgs)+2)
	sb.WriteString("SELECT ")
	sb.WriteString(projection)
	sb.WriteString(" FROM workspace_rows AS r")
	allArgs = append(allArgs, selectArgs...)
	if joins != "" {
		sb.WriteByte(' ')
		sb.WriteString(joins)
	}
	if where != "" {
		sb.WriteString(" WHERE ")
		sb.WriteString(where)
		allArgs = append(allArgs, whereArgs...)
	}
	if group != "" {
		sb.WriteString(" GROUP BY ")
		sb.WriteString(group)
		allArgs = append(allArgs, groupArgs...)
	}
	if having != "" {
		sb.WriteString(" HAVING ")
		sb.WriteString(having)
		allArgs = append(allArgs, havingArgs...)
	}
	if order != "" {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(order)
		allArgs = append(allArgs, orderArgs...)
	}
	if limit > 0 {
		fmt.Fprintf(&sb, " LIMIT %d", limit)
	}
	if offset > 0 {
		fmt.Fprintf(&sb, " OFFSET %d", offset)
	}
	rows := []map[string]any{}
	err := w.tx.Raw(sb.String(), allArgs...).Scan(&rows).Error
	return rows, err
}

// WorkspaceGroupExists probes whether at least one aggregate group matches the grouped query.
func (w *WorkspaceTx) WorkspaceGroupExists(
	joins string,
	where string,
	whereArgs []any,
	group string,
	groupArgs []any,
	having string,
	havingArgs []any,
) (bool, error) {
	var sb strings.Builder
	allArgs := make([]any, 0, len(whereArgs)+len(groupArgs)+len(havingArgs))
	sb.WriteString("SELECT 1 FROM workspace_rows AS r")
	if joins != "" {
		sb.WriteByte(' ')
		sb.WriteString(joins)
	}
	if where != "" {
		sb.WriteString(" WHERE ")
		sb.WriteString(where)
		allArgs = append(allArgs, whereArgs...)
	}
	if group != "" {
		sb.WriteString(" GROUP BY ")
		sb.WriteString(group)
		allArgs = append(allArgs, groupArgs...)
	}
	if having != "" {
		sb.WriteString(" HAVING ")
		sb.WriteString(having)
		allArgs = append(allArgs, havingArgs...)
	}
	sb.WriteString(" LIMIT 1")
	var found []int
	err := w.tx.Raw(sb.String(), allArgs...).Scan(&found).Error
	return len(found) > 0, err
}

// DateYearMonth identifies a calendar year and month (1-12) observed in a timestamp column.
type DateYearMonth struct {
	Year  int
	Month int
}

// WorkspaceDistinctDateMonths returns sorted distinct year-month pairs present in a filtered date/timestamp expression for SQLite DST transition expansion.
func (w *WorkspaceTx) WorkspaceDistinctDateMonths(joins, where string, whereArgs []any, validCond, valExpr string) ([]DateYearMonth, error) {
	var sb strings.Builder
	sb.WriteString("SELECT DISTINCT substr(CAST(")
	sb.WriteString(valExpr)
	sb.WriteString(" AS TEXT), 1, 7) AS ym FROM workspace_rows AS r")
	if joins != "" {
		sb.WriteByte(' ')
		sb.WriteString(joins)
	}
	sb.WriteString(" WHERE ")
	if where != "" {
		sb.WriteString("(")
		sb.WriteString(where)
		sb.WriteString(") AND ")
	}
	sb.WriteString("(")
	sb.WriteString(validCond)
	sb.WriteString(") ORDER BY ym ASC")
	var rawMonths []string
	if err := w.tx.Raw(sb.String(), whereArgs...).Pluck("ym", &rawMonths).Error; err != nil {
		return nil, err
	}
	months := make([]DateYearMonth, 0, len(rawMonths))
	for _, s := range rawMonths {
		s = strings.TrimSpace(s)
		if len(s) != 7 || s[4] != '-' {
			continue
		}
		y, yErr := strconv.Atoi(s[:4])
		m, mErr := strconv.Atoi(s[5:7])
		if yErr == nil && mErr == nil && y >= 1 && y <= 9999 && m >= 1 && m <= 12 {
			months = append(months, DateYearMonth{Year: y, Month: m})
		}
	}
	return months, nil
}

// ReplaceWorkspaceMembers replaces rebuildable membership after validated values change.
func (w *WorkspaceTx) ReplaceWorkspaceMembers(row base.WorkspaceRowID, members []model.WorkspaceMember) error {
	if err := w.tx.Delete(&model.WorkspaceMember{}, "row_id = ?", row).Error; err != nil {
		return err
	}
	if len(members) == 0 {
		return nil
	}
	return w.tx.CreateInBatches(members, 500).Error
}

// InsertWorkspaceMembersBatch inserts membership rows for newly inserted table rows in chunks of 500.
func (w *WorkspaceTx) InsertWorkspaceMembersBatch(members []model.WorkspaceMember) error {
	if len(members) == 0 {
		return nil
	}
	return w.tx.CreateInBatches(members, 500).Error
}

// ReplaceWorkspaceMembersBatch replaces membership rows for a batch of updated/deleted row IDs.
func (w *WorkspaceTx) ReplaceWorkspaceMembersBatch(rowIDs []base.WorkspaceRowID, members []model.WorkspaceMember) error {
	if len(rowIDs) == 0 && len(members) == 0 {
		return nil
	}
	for chunk := range slices.Chunk(rowIDs, 500) {
		if err := w.tx.Delete(&model.WorkspaceMember{}, "row_id IN ?", chunk).Error; err != nil {
			return err
		}
	}
	if len(members) == 0 {
		return nil
	}
	return w.tx.CreateInBatches(members, 500).Error
}

// UpdateWorkspaceDefinition publishes metadata only inside the transaction containing its row rewrite and indexes.
func (w *WorkspaceTx) UpdateWorkspaceDefinition(d model.WorkspaceDefinition) error {
	if err := w.tx.Model(&model.WorkspaceDefinition{}).Where("node_id = ?", d.NodeID).Select("definition", "revision", "options_revision").Updates(&d).Error; err != nil {
		return err
	}
	return w.definitionRelations(d)
}

// TouchWorkspaceTable invalidates drop guards for membership or value changes.
func (w *WorkspaceTx) TouchWorkspaceTable(id base.WorkspaceNodeID) error { return w.touch(id) }

type FieldRewriteRow struct {
	RowID        base.WorkspaceRowID `gorm:"column:row_id"`
	Values       string              `gorm:"column:cells"`
	ValueChanged bool                `gorm:"column:value_changed"`
}

func (w *WorkspaceTx) BeginFieldRewrite() error {
	return w.tx.Exec("CREATE TEMP TABLE workspace_field_rewrite (row_id TEXT PRIMARY KEY, cells TEXT NOT NULL, value_changed BOOLEAN NOT NULL)").Error
}

func (w *WorkspaceTx) StageFieldRow(row FieldRewriteRow) error {
	return w.tx.Table("workspace_field_rewrite").Create(&row).Error
}
func (w *WorkspaceTx) FieldRewriteRows(marker base.WorkspaceRowID) ([]FieldRewriteRow, error) {
	var rows []FieldRewriteRow
	err := w.tx.Table("workspace_field_rewrite").Where("row_id > ?", marker).Order("row_id").Limit(100).Find(&rows).Error
	return rows, err
}
func (w *WorkspaceTx) ApplyFieldRow(id base.WorkspaceNodeID, row FieldRewriteRow, actor model.WorkspaceActor) error {
	if !row.ValueChanged {
		return nil
	}
	value, err := sqltype.ParseJSON([]byte(row.Values))
	if err != nil {
		return err
	}
	var valuesExpr any = value
	if !w.SQL().postgres() {
		valuesExpr = gorm.Expr("jsonb(?)", value)
	}
	fields := map[string]any{
		"values": valuesExpr, "revision": gorm.Expr("revision+1"), "updated_at": sqltype.NormalizeTime(time.Now()),
		"updated_by": actor.Principal,
	}
	return w.tx.Model(&model.WorkspaceRow{}).Where("table_id=? AND id=?", id, row.RowID).UpdateColumns(fields).Error
}
func (w *WorkspaceTx) EndFieldRewrite() error {
	return w.tx.Exec("DROP TABLE workspace_field_rewrite").Error
}
func (w *WorkspaceTx) IncomingTableEdges(id base.WorkspaceNodeID) ([]model.WorkspaceRelation, error) {
	var edges []model.WorkspaceRelation
	err := w.tx.Where("node_id=? AND source_table_id<>?", id, id).Order("source_table_id,field_id,source_id,row_id").Find(&edges).Error
	return edges, err
}

// IncomingRowRelations loads row-level strong references targeting a node (rowID == "") or specific row (rowID != ""), excluding schema-level relation definitions.
func (w *WorkspaceTx) IncomingRowRelations(targetNodeID base.WorkspaceNodeID, targetRowID base.WorkspaceRowID) ([]model.WorkspaceRelation, error) {
	var edges []model.WorkspaceRelation
	err := w.tx.Where("node_id = ? AND row_id = ? AND source_id <> source_table_id", targetNodeID, targetRowID).
		Order("source_table_id, source_id, field_id").
		Find(&edges).Error
	return edges, err
}

// IncomingFileMembers loads workspace_members rows matching a normalized value digest.
func (w *WorkspaceTx) IncomingFileMembers(valueDigest string) ([]model.WorkspaceMember, error) {
	var members []model.WorkspaceMember
	err := w.tx.Where("value_digest = ?", valueDigest).
		Order("table_id, row_id, field_id").
		Find(&members).Error
	return members, err
}

// DropWorkspaceTable removes rows and their outgoing references, retaining incoming restrictions.
func (w *WorkspaceTx) DropWorkspaceTable(node model.WorkspaceNode) error {
	var count int64
	if err := w.tx.Model(&model.WorkspaceRelation{}).Where("node_id = ? AND source_table_id <> ?", node.ID, node.ID).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return model.WorkspaceFailure("reference_in_use", "Unlink incoming references before dropping the table")
	}
	if err := w.deleteWorkspaceTableData(" = ?", node.ID); err != nil {
		return err
	}
	return w.DeleteNode(node)
}

func (w *WorkspaceTx) deleteWorkspaceTableData(condition string, id base.WorkspaceNodeID) error {
	if err := w.tx.Delete(&model.WorkspaceRelation{}, "source_table_id"+condition, id).Error; err != nil {
		return err
	}
	if err := w.deleteWorkspaceNodeIdentityRefs(condition, id); err != nil {
		return err
	}
	if err := w.tx.Delete(&model.WorkspaceTableView{}, "table_id"+condition, id).Error; err != nil {
		return err
	}
	if err := w.tx.Delete(&model.WorkspaceMember{}, "table_id"+condition, id).Error; err != nil {
		return err
	}
	if err := w.tx.Delete(&model.WorkspaceRow{}, "table_id"+condition, id).Error; err != nil {
		return err
	}
	return w.tx.Delete(&model.WorkspaceDefinition{}, "node_id"+condition, id).Error
}

// WorkspaceRowsByID fetches exact targets in one parameter-bound query.
func (w *WorkspaceTx) WorkspaceRowsByID(table base.WorkspaceNodeID, ids []base.WorkspaceRowID) ([]model.WorkspaceRow, error) {
	rows := []model.WorkspaceRow{}
	err := w.tx.Select(w.workspaceRowSelect("")).Where("table_id = ? AND id IN ?", table, ids).Find(&rows).Error
	return rows, err
}

// WorkspaceRowsExist probes one strict side of a page without computing totals.
func (w *WorkspaceTx) WorkspaceRowsExist(where string, args []any) (bool, error) {
	return w.WorkspaceRowsExistExtended("", where, args)
}

// WorkspaceRowsExistExtended probes row existence with optional JOINs.
func (w *WorkspaceTx) WorkspaceRowsExistExtended(joins, where string, args []any) (bool, error) {
	var found []int
	q := w.tx.Table("workspace_rows AS r").Select("1")
	if joins != "" {
		q = q.Joins(joins)
	}
	err := q.Where(where, args...).Limit(1).Scan(&found).Error
	return len(found) > 0, err
}

func (w *WorkspaceTx) WorkspaceRowCount(where string, args []any) (int64, error) {
	return w.WorkspaceRowCountExtended("", where, args)
}

// WorkspaceRowCountExtended counts distinct matching main rows with optional JOINs.
func (w *WorkspaceTx) WorkspaceRowCountExtended(joins, where string, args []any) (int64, error) {
	if joins == "" {
		var count int64
		err := w.tx.Table("workspace_rows AS r").Where(where, args...).Count(&count).Error
		return count, err
	}
	var count int64
	err := w.tx.Table("workspace_rows AS r").Joins(joins).Where(where, args...).Distinct("r.id").Count(&count).Error
	return count, err
}

// WorkspaceTableRowsSignature computes a lightweight per-table row mutation signature for filtered search cursors.
func (w *WorkspaceTx) WorkspaceTableRowsSignature(id base.WorkspaceNodeID) (string, error) {
	var sig struct {
		Count    int64  `gorm:"column:cnt"`
		SumRev   int64  `gorm:"column:sum_rev"`
		MaxRowID string `gorm:"column:max_id"`
	}
	err := w.tx.Table("workspace_rows").
		Select("COUNT(*) AS cnt, CAST(COALESCE(SUM(revision), 0) AS BIGINT) AS sum_rev, COALESCE(MAX(id), '') AS max_id").
		Where("table_id = ?", id).
		Scan(&sig).Error
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d:%s", sig.Count, sig.SumRev, sig.MaxRowID), nil
}

func (w *WorkspaceTx) TableViews(id base.WorkspaceNodeID) ([]model.WorkspaceTableView, error) {
	var views []model.WorkspaceTableView
	order := "is_default DESC, name" + w.SQL().BinaryCollation() + ", id"
	err := w.tx.Where("table_id = ?", id).Order(order).Find(&views).Error
	return views, err
}

func (w *WorkspaceTx) TableView(tableID base.WorkspaceNodeID, id base.WorkspaceViewID) (model.WorkspaceTableView, error) {
	var view model.WorkspaceTableView
	err := w.tx.Where("table_id=? AND id=?", tableID, id).Take(&view).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = model.WorkspaceFailure("not_found", "View does not exist in this table")
	}
	return view, err
}

func (w *WorkspaceTx) SaveTableView(view model.WorkspaceTableView, creating bool) error {
	view.NameDigest = workspaceNameDigest(view.Name)
	if creating {
		return w.tx.Create(&view).Error
	}
	return w.tx.Model(&view).Select("name", "name_digest", "layout_state", "issues", "is_default", "revision", "query_revision").Updates(&view).Error
}

func (w *WorkspaceTx) DeleteTableView(view model.WorkspaceTableView) error {
	return w.tx.Delete(&view).Error
}

func (w *WorkspaceTx) PrincipalName(id string) (string, bool, error) {
	var names []string
	err := w.tx.Model(&model.APIKey{}).Where("id=?", id).Limit(1).Pluck("name", &names).Error
	if len(names) == 0 {
		return "", false, err
	}
	return names[0], true, err
}

// WorkspacePrincipalNames resolves API key display names in one batch query.
func (w *WorkspaceTx) WorkspacePrincipalNames(ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []struct {
		ID   string `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	if err := w.tx.Model(&model.APIKey{}).Select("id, name").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Name != "" {
			out[r.ID] = r.Name
		}
	}
	return out, nil
}

// WorkspaceFilesByID batch-loads file metadata from the shared files table inside the current transaction.
func (w *WorkspaceTx) WorkspaceFilesByID(ids []base.FileID) (map[base.FileID]model.File, error) {
	out := make(map[base.FileID]model.File, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	for chunk := range slices.Chunk(sorted, 500) {
		var rows []model.File
		if err := w.tx.Model(&model.File{}).
			Select("id", "role", "name", "ext", "mime_type", "size", "status").
			Where("id IN ?", chunk).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, f := range rows {
			out[f.ID] = f
		}
	}
	return out, nil
}

// WorkspaceNodeSummary holds a resolved node's current virtual path and kind.
type WorkspaceNodeSummary struct {
	ID   base.WorkspaceNodeID `gorm:"column:id"`
	Kind string               `gorm:"column:kind"`
	Path string               `gorm:"column:path"`
}

// WorkspaceNodesWithPaths resolves node kinds and full paths for ids in one recursive CTE query.
// Missing or deleted node IDs are absent from the returned map.
func (w *WorkspaceTx) WorkspaceNodesWithPaths(ids []base.WorkspaceNodeID) (map[base.WorkspaceNodeID]WorkspaceNodeSummary, error) {
	out := make(map[base.WorkspaceNodeID]WorkspaceNodeSummary, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const query = `WITH RECURSIVE tree(root_id, id, parent_id, name, kind, rel_path, visited) AS (
	SELECT id, id, parent_id, name, kind, name, ',' || id || ','
	FROM workspace_nodes
	WHERE id IN ?
	UNION ALL
	SELECT t.root_id, p.id, p.parent_id, p.name, t.kind,
		CASE WHEN p.parent_id = '' THEN t.rel_path ELSE p.name || '/' || t.rel_path END,
		t.visited || p.id || ','
	FROM tree t
	JOIN workspace_nodes p ON p.id = t.parent_id
	WHERE t.parent_id <> '' AND t.visited NOT LIKE '%,' || p.id || ',%'
)
SELECT root_id AS id, kind, CASE WHEN rel_path = '' THEN '/' ELSE '/' || rel_path END AS path
FROM tree
WHERE parent_id = ''`
	for chunk := range slices.Chunk(ids, 500) {
		var rows []WorkspaceNodeSummary
		if err := w.tx.Raw(query, chunk).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r
		}
	}
	return out, nil
}

// WorkspaceRowsExistByID reports which requested row IDs exist in table in one batch query,
// acquiring deterministic FOR KEY SHARE row locks on PostgreSQL to prevent cross-table deletion races.
func (w *WorkspaceTx) WorkspaceRowsExistByID(table base.WorkspaceNodeID, ids []base.WorkspaceRowID) (map[base.WorkspaceRowID]bool, error) {
	out := make(map[base.WorkspaceRowID]bool, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	lockShare := w.SQL().postgres() && !w.readOnly
	for chunk := range slices.Chunk(sorted, 500) {
		var found []base.WorkspaceRowID
		var err error
		if lockShare {
			err = w.tx.Raw(`SELECT id FROM workspace_rows WHERE table_id = ? AND id IN ? ORDER BY id FOR KEY SHARE`, table, chunk).Scan(&found).Error
		} else {
			err = w.tx.Model(&model.WorkspaceRow{}).Where("table_id = ? AND id IN ?", table, chunk).Pluck("id", &found).Error
		}
		if err != nil {
			return nil, err
		}
		for _, id := range found {
			out[id] = true
		}
	}
	return out, nil
}

// WorkspaceChannelNames returns human-readable channel labels for channelIDs in one batch query.
func (w *WorkspaceTx) WorkspaceChannelNames(channelIDs []base.ChannelID) (map[base.ChannelID]string, error) {
	out := make(map[base.ChannelID]string, len(channelIDs))
	if len(channelIDs) == 0 {
		return out, nil
	}
	var channels []model.Channel
	if err := w.tx.Select("id", "alias", "display_name", "name", "type").Where("id IN ?", channelIDs).Find(&channels).Error; err != nil {
		return nil, err
	}
	for _, ch := range channels {
		out[ch.ID] = firstNonEmpty(ch.Alias, ch.DisplayName, ch.Name, ch.ChannelType)
	}
	return out, nil
}

// WorkspaceDocumentIdentityRefURIs returns persisted direct identity URIs indexed for one document node,
// excluding derived session search keys so document display refs never gain synthetic session entries.
func (w *WorkspaceTx) WorkspaceDocumentIdentityRefURIs(nodeID base.WorkspaceNodeID) ([]string, error) {
	var uris []string
	if err := w.tx.Model(&model.WorkspaceIdentityRef{}).
		Where("node_id = ? AND row_id = ''", nodeID).
		Pluck("identity_uri", &uris).Error; err != nil {
		return nil, err
	}
	out := make([]string, 0, len(uris))
	for _, u := range uris {
		if isDirectIdentityURI(u) {
			out = append(out, u)
		}
	}
	return out, nil
}

// ResolveIdentityURIs batch-validates and canonicalizes identity URIs against registered non-agent Channels,
// frozen identities rows, and live directory kinds inside the current transaction.
func (w *WorkspaceTx) ResolveIdentityURIs(rawURIs []string) (map[string]string, error) {
	out := make(map[string]string, len(rawURIs))
	if len(rawURIs) == 0 {
		return out, nil
	}
	type parsed struct {
		canonical string
		chID      base.ChannelID
		kind      string
		sourceID  string
	}
	type chSrc struct {
		chID     base.ChannelID
		sourceID string
	}
	items := make([]parsed, 0, len(rawURIs))
	seen := make(map[string]bool, len(rawURIs))
	chSet := make(map[base.ChannelID]bool)
	for _, raw := range rawURIs {
		canonical, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil || seen[canonical] {
			continue
		}
		chID := base.ChannelID(ref.ChannelID)
		if chID.Validate() != nil {
			continue
		}
		seen[canonical] = true
		items = append(items, parsed{canonical: canonical, chID: chID, kind: ref.Kind, sourceID: ref.SourceID})
		chSet[chID] = true
	}
	if len(items) == 0 {
		return out, nil
	}
	chIDs := make([]base.ChannelID, 0, len(chSet))
	for id := range chSet {
		chIDs = append(chIDs, id)
	}
	var channels []model.Channel
	if err := w.tx.Select("id", "type").Where("id IN ?", chIDs).Find(&channels).Error; err != nil {
		return nil, err
	}
	allowedCh := make(map[base.ChannelID]bool, len(channels))
	for _, ch := range channels {
		if !base.IsLocalAgentChannelType(ch.ChannelType) {
			allowedCh[ch.ID] = true
		}
	}
	allowedItems := make([]parsed, 0, len(items))
	validChSet := make(map[base.ChannelID]bool)
	srcSet := make(map[string]bool)
	for _, it := range items {
		if !allowedCh[it.chID] {
			continue
		}
		allowedItems = append(allowedItems, it)
		validChSet[it.chID] = true
		srcSet[it.sourceID] = true
	}
	if len(allowedItems) == 0 {
		return out, nil
	}
	validChIDs := make([]base.ChannelID, 0, len(validChSet))
	for id := range validChSet {
		validChIDs = append(validChIDs, id)
	}
	srcIDs := make([]string, 0, len(srcSet))
	for id := range srcSet {
		srcIDs = append(srcIDs, id)
	}
	var existingRows []struct {
		ChannelID   base.ChannelID `gorm:"column:channel_id"`
		SourceID    string         `gorm:"column:source_id"`
		IdentityURI string         `gorm:"column:identity_uri"`
		Kind        string         `gorm:"column:kind"`
	}
	if err := w.tx.Model(&model.Identity{}).
		Select("channel_id, source_id, identity_uri, kind").
		Where("channel_id IN ? AND source_id IN ?", validChIDs, srcIDs).
		Find(&existingRows).Error; err != nil {
		return nil, err
	}
	type frozenEntry struct {
		uri  string
		kind string
	}
	frozen := make(map[chSrc]frozenEntry, len(existingRows))
	for _, r := range existingRows {
		frozen[chSrc{r.ChannelID, r.SourceID}] = frozenEntry{uri: r.IdentityURI, kind: r.Kind}
	}
	missingChSet := make(map[base.ChannelID]bool)
	missingSrcSet := make(map[string]bool)
	for _, it := range allowedItems {
		if _, ok := frozen[chSrc{it.chID, it.sourceID}]; !ok {
			missingChSet[it.chID] = true
			missingSrcSet[it.sourceID] = true
		}
	}
	dirKind := map[chSrc]string{}
	if len(missingSrcSet) > 0 {
		mChIDs := make([]base.ChannelID, 0, len(missingChSet))
		for id := range missingChSet {
			mChIDs = append(mChIDs, id)
		}
		mSrcIDs := make([]string, 0, len(missingSrcSet))
		for id := range missingSrcSet {
			mSrcIDs = append(mSrcIDs, id)
		}
		var contactKeys []struct {
			ChannelID base.ChannelID `gorm:"column:channel_id"`
			ID        string         `gorm:"column:id"`
		}
		if err := w.tx.Table("contacts").Select("channel_id, id").Where("channel_id IN ? AND id IN ?", mChIDs, mSrcIDs).Find(&contactKeys).Error; err != nil {
			return nil, err
		}
		for _, c := range contactKeys {
			dirKind[chSrc{c.ChannelID, c.ID}] = model.IdentityKindContact
		}
		var groupKeys []struct {
			ChannelID base.ChannelID `gorm:"column:channel_id"`
			ID        string         `gorm:"column:id"`
		}
		if err := w.tx.Table("groups").Select("channel_id, id").Where("channel_id IN ? AND id IN ?", mChIDs, mSrcIDs).Find(&groupKeys).Error; err != nil {
			return nil, err
		}
		for _, g := range groupKeys {
			key := chSrc{g.ChannelID, g.ID}
			if _, exists := dirKind[key]; !exists {
				dirKind[key] = model.IdentityKindGroup
			}
		}
		var memberKeys []struct {
			ChannelID base.ChannelID `gorm:"column:channel_id"`
			ContactID string         `gorm:"column:contact_id"`
		}
		if err := w.tx.Table("group_members").Select("channel_id, contact_id").Where("channel_id IN ? AND contact_id IN ?", mChIDs, mSrcIDs).Find(&memberKeys).Error; err != nil {
			return nil, err
		}
		for _, m := range memberKeys {
			key := chSrc{m.ChannelID, m.ContactID}
			if _, exists := dirKind[key]; !exists {
				dirKind[key] = model.IdentityKindContact
			}
		}
	}
	for _, it := range allowedItems {
		key := chSrc{it.chID, it.sourceID}
		if f, ok := frozen[key]; ok {
			out[it.canonical] = f.uri
			continue
		}
		if dk, ok := dirKind[key]; ok && dk != it.kind {
			out[it.canonical] = uri.FormatIdentityURI(string(it.chID), dk, it.sourceID)
			continue
		}
		out[it.canonical] = it.canonical
	}
	return out, nil
}

// IdentityChannelAllowed reports whether channelID belongs to a registered non-agent Channel in this instance.
func (w *WorkspaceTx) IdentityChannelAllowed(channelID base.ChannelID) (bool, error) {
	return identityChannelAllowedTx(w.tx, channelID)
}

// ResolveIdentityURI validates that rawURI targets a registered non-agent Channel and canonicalizes
// (channel_id, source_id) to any existing frozen identities.identity_uri or live directory kind inside the current transaction.
func (w *WorkspaceTx) ResolveIdentityURI(rawURI string) (string, bool, error) {
	canonical, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return "", false, nil
	}
	chID := base.ChannelID(ref.ChannelID)
	allowed, err := w.IdentityChannelAllowed(chID)
	if err != nil || !allowed {
		return "", false, err
	}
	var existing struct {
		IdentityURI string `gorm:"column:identity_uri"`
		Kind        string `gorm:"column:kind"`
	}
	err = w.tx.Model(&model.Identity{}).
		Select("identity_uri, kind").
		Where("channel_id = ? AND source_id = ?", chID, ref.SourceID).
		Take(&existing).Error
	if err == nil {
		if existing.Kind != ref.Kind {
			zerolog.Ctx(w.tx.Statement.Context).Warn().
				Str("channelID", string(chID)).
				Str("sourceID", ref.SourceID).
				Str("frozenKind", existing.Kind).
				Str("incomingKind", ref.Kind).
				Msg("Identity kind mismatch; preserving frozen kind")
		}
		return existing.IdentityURI, true, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, err
	}
	if dirKind, found, dirErr := lookupDirectoryKindTx(w.tx, chID, ref.SourceID); dirErr != nil {
		return "", false, dirErr
	} else if found && dirKind != ref.Kind {
		zerolog.Ctx(w.tx.Statement.Context).Warn().
			Str("channelID", string(chID)).
			Str("sourceID", ref.SourceID).
			Str("directoryKind", dirKind).
			Str("incomingKind", ref.Kind).
			Msg("Identity kind mismatch against directory; using directory kind")
		return uri.FormatIdentityURI(string(chID), dirKind, ref.SourceID), true, nil
	}
	return canonical, true, nil
}

// WorkspaceIdentitiesByURI loads local identity details in bulk inside the current workspace snapshot transaction.
func (w *WorkspaceTx) WorkspaceIdentitiesByURI(uris []string) (map[string]model.IdentityDetails, error) {
	if len(uris) == 0 {
		return map[string]model.IdentityDetails{}, nil
	}
	return identityDetailsIn(w.tx.Statement.Context, w.tx, uris)
}

// SessionDisplayLabel carries local human-readable labels for a (channelID, sessionID) pair.
type SessionDisplayLabel struct {
	Name        string
	ChannelName string
}

// WorkspaceSessionLabels resolves human-readable group, contact, or identity names and channel labels in bulk.
func (w *WorkspaceTx) WorkspaceSessionLabels(refs []model.SessionRef) (map[model.SessionRef]SessionDisplayLabel, error) {
	out := make(map[model.SessionRef]SessionDisplayLabel, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	byChannel := map[base.ChannelID][]string{}
	channelIDs := make([]base.ChannelID, 0, len(refs))
	seenCh := map[base.ChannelID]bool{}
	for _, ref := range refs {
		if ref.ChannelID == "" || ref.SessionID == "" {
			continue
		}
		if !seenCh[ref.ChannelID] {
			seenCh[ref.ChannelID] = true
			channelIDs = append(channelIDs, ref.ChannelID)
		}
		byChannel[ref.ChannelID] = append(byChannel[ref.ChannelID], ref.SessionID)
	}
	if len(channelIDs) == 0 {
		return out, nil
	}

	channelNames, err := w.WorkspaceChannelNames(channelIDs)
	if err != nil {
		return nil, err
	}

	for chID, sessionIDs := range byChannel {
		chName := channelNames[chID]
		var groups []model.Group
		if err := w.tx.Select("id", "name", "display_name", "remark").Where("channel_id = ? AND id IN ?", chID, sessionIDs).Find(&groups).Error; err != nil {
			return nil, err
		}
		for _, g := range groups {
			name := firstNonEmpty(g.Remark, g.DisplayName, g.Name)
			if name != "" {
				out[model.SessionRef{ChannelID: chID, SessionID: g.ID}] = SessionDisplayLabel{Name: name, ChannelName: chName}
			}
		}

		var contacts []model.Contact
		if err := w.tx.Select("id", "name", "display_name", "remark").Where("channel_id = ? AND id IN ?", chID, sessionIDs).Find(&contacts).Error; err != nil {
			return nil, err
		}
		for _, c := range contacts {
			key := model.SessionRef{ChannelID: chID, SessionID: c.ID}
			if _, ok := out[key]; ok {
				continue
			}
			name := firstNonEmpty(c.Remark, c.DisplayName, c.Name)
			if name != "" {
				out[key] = SessionDisplayLabel{Name: name, ChannelName: chName}
			}
		}

		var identities []model.Identity
		if err := w.tx.Select("source_id", "last_name").Where("channel_id = ? AND source_id IN ?", chID, sessionIDs).Find(&identities).Error; err != nil {
			return nil, err
		}
		for _, ident := range identities {
			key := model.SessionRef{ChannelID: chID, SessionID: ident.SourceID}
			if _, ok := out[key]; ok {
				continue
			}
			if name := strings.TrimSpace(ident.LastName); name != "" {
				out[key] = SessionDisplayLabel{Name: name, ChannelName: chName}
			}
		}

		if chName != "" {
			for _, sid := range sessionIDs {
				key := model.SessionRef{ChannelID: chID, SessionID: sid}
				if _, ok := out[key]; !ok {
					out[key] = SessionDisplayLabel{ChannelName: chName}
				}
			}
		}
	}
	return out, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
