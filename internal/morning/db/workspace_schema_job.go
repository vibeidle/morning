package db

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const SchemaJobChunkSize = 5000

// WorkspaceFieldHasStoredValues checks in O(1) (LIMIT 1) whether any row in tableID stores a key for fieldID.
func (w *WorkspaceTx) WorkspaceFieldHasStoredValues(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID) (bool, error) {
	if fieldID.Validate() != nil {
		return false, model.WorkspaceFailure("invalid_field", "Invalid field ID")
	}
	fid := string(fieldID)
	var found []int
	var err error
	if w.SQL().postgres() {
		err = w.tx.Raw(`SELECT 1 FROM workspace_rows WHERE table_id = ? AND jsonb_exists("values", ?) LIMIT 1`, tableID, fid).Scan(&found).Error
	} else {
		err = w.tx.Raw(`SELECT 1 FROM workspace_rows WHERE table_id = ? AND json_type("values", '$.`+fid+`') IS NOT NULL LIMIT 1`, tableID).Scan(&found).Error
	}
	return len(found) > 0, err
}

// DeleteWorkspaceFieldSideTables executes 4 set-based DELETE statements in the current transaction
// to purge all side-table projections owned by a removed field without rewriting workspace_rows.values.
func (w *WorkspaceTx) DeleteWorkspaceFieldSideTables(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID) error {
	if err := w.tx.Delete(&model.WorkspaceRelation{}, "source_table_id = ? AND field_id = ?", tableID, fieldID).Error; err != nil {
		return err
	}
	if err := w.DeleteWorkspaceFieldIdentityRefs(tableID, fieldID); err != nil {
		return err
	}
	if err := w.tx.Delete(&model.WorkspaceMember{}, "table_id = ? AND field_id = ?", tableID, fieldID).Error; err != nil {
		return err
	}
	return w.DeleteSearchFieldFragments(tableID, fieldID)
}

// ChunkTableRowIDRanges iterates over tableID's rows in ascending ID chunks of chunkSize.
func (w *WorkspaceTx) ChunkTableRowIDRanges(tableID base.WorkspaceNodeID, chunkSize int, visit func(minID, maxID base.WorkspaceRowID) error) error {
	if chunkSize <= 0 {
		chunkSize = SchemaJobChunkSize
	}
	var marker base.WorkspaceRowID
	for {
		var bounds struct {
			MinID string `gorm:"column:min_id"`
			MaxID string `gorm:"column:max_id"`
			Count int64  `gorm:"column:cnt"`
		}
		err := w.tx.Raw(
			`SELECT COALESCE(MIN(id), '') AS min_id, COALESCE(MAX(id), '') AS max_id, COUNT(*) AS cnt FROM (SELECT id FROM workspace_rows WHERE table_id = ? AND id > ? ORDER BY id LIMIT ?) sub`,
			tableID, marker, chunkSize,
		).Scan(&bounds).Error
		if err != nil {
			return err
		}
		if bounds.Count == 0 {
			return nil
		}
		if err := visit(base.WorkspaceRowID(bounds.MinID), base.WorkspaceRowID(bounds.MaxID)); err != nil {
			return err
		}
		marker = base.WorkspaceRowID(bounds.MaxID)
		if bounds.Count < int64(chunkSize) {
			return nil
		}
	}
}

const pgSafeNumberRegex = `^-?(0|[1-9][0-9]{0,14})(\.[0-9]{1,14})?$`

func pgValidNumberCase(expr string, integer bool) string {
	cast := `CAST((` + expr + `) AS DOUBLE PRECISION)`
	digits := `length(replace(replace((` + expr + `), '-', ''), '.', '')) <= 15`
	numCheck := digits + ` AND ` + cast + ` NOT IN ('NaN'::double precision, 'Infinity'::double precision, '-Infinity'::double precision) AND ABS(` + cast + `) <= 9007199254740991`
	if integer {
		numCheck += ` AND ` + cast + ` = floor(` + cast + `)`
	}
	return `CASE WHEN (` + expr + `) ~ ? THEN (` + numCheck + `) ELSE FALSE END`
}

func sqliteValidNumberPredicate(expr string, integer bool) string {
	cast := `CAST((` + expr + `) AS REAL)`
	digits := `length(replace(replace((` + expr + `), '-', ''), '.', '')) <= 15`
	pred := `(` + expr + `) = trim(` + expr + `) AND (` + expr + `) NOT LIKE '% %' AND (` + expr + `) NOT LIKE '%' || char(9) || '%' AND (` + expr + `) NOT LIKE '%' || char(10) || '%' AND (` + expr + `) NOT LIKE '%' || char(13) || '%' AND (` + expr + `) NOT LIKE '%e%' AND (` + expr + `) NOT LIKE '%E%' AND ` + digits + ` AND json_valid(` + expr + `) AND json_type(` + expr + `) IN ('integer', 'real') AND ABS(` + cast + `) <= 9007199254740991`
	if integer {
		pred += ` AND ` + cast + ` = CAST(` + cast + ` AS INTEGER)`
	}
	return pred
}

// HasComplexTextToNumber detects stored strings that may use scientific notation or >15 digits and must use exact Go table.number() semantics.
func (w *WorkspaceTx) HasComplexTextToNumber(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID) (bool, error) {
	fid := string(fieldID)
	var found []int
	var err error
	if w.SQL().postgres() {
		expr := `"values" ->> '` + fid + `'`
		q := `SELECT 1 FROM workspace_rows WHERE table_id = ? AND jsonb_typeof("values" -> '` + fid + `') = 'string' AND ((` + expr + `) ~ '^-?[0-9]' AND (length(` + expr + `) > 15 OR (` + expr + `) LIKE '%e%' OR (` + expr + `) LIKE '%E%')) LIMIT 1`
		err = w.tx.Raw(q, tableID).Scan(&found).Error
	} else {
		expr := `json_extract("values", '$.` + fid + `')`
		q := `SELECT 1 FROM workspace_rows WHERE table_id = ? AND json_type("values", '$.` + fid + `') = 'text' AND ((substr(` + expr + `, 1, 1) IN ('-','0','1','2','3','4','5','6','7','8','9')) AND (length(` + expr + `) > 15 OR (` + expr + `) LIKE '%e%' OR (` + expr + `) LIKE '%E%')) LIMIT 1`
		err = w.tx.Raw(q, tableID).Scan(&found).Error
	}
	return len(found) > 0, err
}

// HasScientificRiskNumber detects numeric values whose SQLite CAST(REAL AS TEXT) or PG text spelling could diverge from Go formatNumberSnapshot.
func (w *WorkspaceTx) HasScientificRiskNumber(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID) (bool, error) {
	fid := string(fieldID)
	var found []int
	var err error
	if w.SQL().postgres() {
		expr := `"values" ->> '` + fid + `'`
		q := `SELECT 1 FROM workspace_rows WHERE table_id = ? AND jsonb_typeof("values" -> '` + fid + `') = 'number' AND ((` + expr + `) LIKE '%e%' OR (` + expr + `) LIKE '%E%') LIMIT 1`
		err = w.tx.Raw(q, tableID).Scan(&found).Error
	} else {
		expr := `json_extract("values", '$.` + fid + `')`
		cast := `CAST(` + expr + ` AS REAL)`
		q := `SELECT 1 FROM workspace_rows WHERE table_id = ? AND json_type("values", '$.` + fid + `') IN ('integer', 'real') AND ((ABS(` + cast + `) > 0 AND (ABS(` + cast + `) < 1e-4 OR ABS(` + cast + `) >= 1e15)) OR CAST(` + expr + ` AS TEXT) LIKE '%e%' OR CAST(` + expr + ` AS TEXT) LIKE '%E%' OR (json_type("values", '$.` + fid + `') = 'real' AND ` + cast + ` = CAST(` + cast + ` AS INTEGER))) LIMIT 1`
		err = w.tx.Raw(q, tableID).Scan(&found).Error
	}
	return len(found) > 0, err
}

// HasUnconvertibleTextToNumber checks in O(1) (LIMIT 1) whether any stored text value cannot convert to number.
func (w *WorkspaceTx) HasUnconvertibleTextToNumber(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID, integer bool) (bool, error) {
	fid := string(fieldID)
	var found []int
	var err error
	if w.SQL().postgres() {
		expr := `"values" ->> '` + fid + `'`
		q := `SELECT 1 FROM workspace_rows WHERE table_id = ? AND jsonb_typeof("values" -> '` + fid + `') = 'string' AND NOT (` + pgValidNumberCase(expr, integer) + `) LIMIT 1`
		err = w.tx.Raw(q, tableID, pgSafeNumberRegex).Scan(&found).Error
	} else {
		expr := `json_extract("values", '$.` + fid + `')`
		q := `SELECT 1 FROM workspace_rows WHERE table_id = ? AND json_type("values", '$.` + fid + `') = 'text' AND NOT (` + sqliteValidNumberPredicate(expr, integer) + `) LIMIT 1`
		err = w.tx.Raw(q, tableID).Scan(&found).Error
	}
	return len(found) > 0, err
}

// ConvertTextToNumberChunked converts a text column to number in 5,000-row set-based SQL UPDATE chunks.
// Preserves missing vs JSON null strictly on both SQLite and PG 18 (zero bare NULL passed to PG jsonb_set).
func (w *WorkspaceTx) ConvertTextToNumberChunked(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID, integer bool, actor string) (bool, error) {
	fid := string(fieldID)
	now := sqltype.NormalizeTime(time.Now())
	wsql := w.SQL()
	changed := false
	err := w.ChunkTableRowIDRanges(tableID, SchemaJobChunkSize, func(minID, maxID base.WorkspaceRowID) error {
		var query string
		var args []any
		if wsql.postgres() {
			expr := `"values" ->> '` + fid + `'`
			cast := `CAST((` + expr + `) AS DOUBLE PRECISION)`
			valid := pgValidNumberCase(expr, integer)
			normNum := `CASE WHEN ` + cast + ` = 0 THEN 0::double precision ELSE ` + cast + ` END`
			query = `UPDATE workspace_rows SET "values" = CASE WHEN (` + valid + `) THEN jsonb_set_lax("values", ARRAY['` + fid + `'], to_jsonb(` + normNum + `), true, 'use_json_null') ELSE "values" - '` + fid + `' END, revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND jsonb_typeof("values" -> '` + fid + `') = 'string'`
			args = []any{pgSafeNumberRegex, now, actor, tableID, minID, maxID}
		} else {
			expr := `json_extract("values", '$.` + fid + `')`
			cast := `CAST((` + expr + `) AS REAL)`
			valid := sqliteValidNumberPredicate(expr, integer)
			normNum := `CASE WHEN ` + cast + ` = 0 THEN 0 WHEN ` + cast + ` = CAST(` + cast + ` AS INTEGER) AND ABS(` + cast + `) <= 9007199254740991 THEN CAST(` + cast + ` AS INTEGER) ELSE ` + cast + ` END`
			query = `UPDATE workspace_rows SET "values" = CASE WHEN ` + valid + ` THEN ` + wsql.SQLiteJSONSetFunc() + `("values", '$.` + fid + `', ` + normNum + `) ELSE ` + wsql.SQLiteJSONRemoveFunc() + `("values", '$.` + fid + `') END, revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND json_type("values", '$.` + fid + `') = 'text'`
			args = []any{now, actor, tableID, minID, maxID}
		}
		res := w.tx.Exec(query, args...)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			changed = true
		}
		return nil
	})
	return changed, err
}

// HasRemovedSelectOptionRows checks in O(1) (LIMIT 1) whether any row holds a removed single-select option ID.
func (w *WorkspaceTx) HasRemovedSelectOptionRows(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID, removed []base.WorkspaceOptionID) (bool, error) {
	if len(removed) == 0 {
		return false, nil
	}
	fid := string(fieldID)
	vals := make([]string, len(removed))
	for i, id := range removed {
		vals[i] = string(id)
	}
	var found []int
	var err error
	if w.SQL().postgres() {
		err = w.tx.Raw(`SELECT 1 FROM workspace_rows WHERE table_id = ? AND jsonb_typeof("values" -> '`+fid+`') = 'string' AND ("values" ->> '`+fid+`') IN ? LIMIT 1`, tableID, vals).Scan(&found).Error
	} else {
		err = w.tx.Raw(`SELECT 1 FROM workspace_rows WHERE table_id = ? AND json_type("values", '$.`+fid+`') = 'text' AND json_extract("values", '$.`+fid+`') IN ? LIMIT 1`, tableID, vals).Scan(&found).Error
	}
	return len(found) > 0, err
}

// RewriteSelectOptionsChunked applies single-select option merges and removals in 5,000-row set-based SQL UPDATE chunks.
func (w *WorkspaceTx) RewriteSelectOptionsChunked(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID, merges map[base.WorkspaceOptionID]base.WorkspaceOptionID, removed []base.WorkspaceOptionID, actor string) (bool, error) {
	if len(merges) == 0 && len(removed) == 0 {
		return false, nil
	}
	fid := string(fieldID)
	now := sqltype.NormalizeTime(time.Now())
	wsql := w.SQL()
	affected := make([]string, 0, len(merges)+len(removed))
	removedStrings := make([]string, 0, len(removed))
	for _, r := range removed {
		s := string(r)
		removedStrings = append(removedStrings, s)
		affected = append(affected, s)
	}
	mergeKeys := slices.Sorted(maps.Keys(merges))
	for _, k := range mergeKeys {
		affected = append(affected, string(k))
	}
	changed := false
	err := w.ChunkTableRowIDRanges(tableID, SchemaJobChunkSize, func(minID, maxID base.WorkspaceRowID) error {
		var sb strings.Builder
		args := make([]any, 0, 8+len(mergeKeys)*2+len(removedStrings)+len(affected))
		if wsql.postgres() {
			expr := `"values" ->> '` + fid + `'`
			sb.WriteString(`UPDATE workspace_rows SET "values" = `)
			switch {
			case len(removedStrings) > 0 && len(mergeKeys) > 0:
				sb.WriteString(`CASE WHEN (` + expr + `) IN ? THEN "values" - '` + fid + `' ELSE jsonb_set_lax("values", ARRAY['` + fid + `'], to_jsonb((CASE ` + expr)
				args = append(args, removedStrings)
				for _, fromID := range mergeKeys {
					sb.WriteString(` WHEN ? THEN ?`)
					args = append(args, string(fromID), string(merges[fromID]))
				}
				sb.WriteString(` ELSE ` + expr + ` END)::text), true, 'use_json_null') END`)
			case len(removedStrings) > 0:
				sb.WriteString(`"values" - '` + fid + `'`)
			default:
				sb.WriteString(`jsonb_set_lax("values", ARRAY['` + fid + `'], to_jsonb((CASE ` + expr)
				for _, fromID := range mergeKeys {
					sb.WriteString(` WHEN ? THEN ?`)
					args = append(args, string(fromID), string(merges[fromID]))
				}
				sb.WriteString(` ELSE ` + expr + ` END)::text), true, 'use_json_null')`)
			}
			sb.WriteString(`, revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND jsonb_typeof("values" -> '` + fid + `') = 'string' AND (` + expr + `) IN ?`)
			args = append(args, now, actor, tableID, minID, maxID, affected)
		} else {
			expr := `json_extract("values", '$.` + fid + `')`
			sb.WriteString(`UPDATE workspace_rows SET "values" = `)
			switch {
			case len(removedStrings) > 0 && len(mergeKeys) > 0:
				sb.WriteString(`CASE WHEN ` + expr + ` IN ? THEN ` + wsql.SQLiteJSONRemoveFunc() + `("values", '$.` + fid + `') ELSE ` + wsql.SQLiteJSONSetFunc() + `("values", '$.` + fid + `', CASE ` + expr)
				args = append(args, removedStrings)
				for _, fromID := range mergeKeys {
					sb.WriteString(` WHEN ? THEN ?`)
					args = append(args, string(fromID), string(merges[fromID]))
				}
				sb.WriteString(` ELSE ` + expr + ` END) END`)
			case len(removedStrings) > 0:
				sb.WriteString(wsql.SQLiteJSONRemoveFunc() + `("values", '$.` + fid + `')`)
			default:
				sb.WriteString(wsql.SQLiteJSONSetFunc() + `("values", '$.` + fid + `', CASE ` + expr)
				for _, fromID := range mergeKeys {
					sb.WriteString(` WHEN ? THEN ?`)
					args = append(args, string(fromID), string(merges[fromID]))
				}
				sb.WriteString(` ELSE ` + expr + ` END)`)
			}
			sb.WriteString(`, revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND json_type("values", '$.` + fid + `') = 'text' AND ` + expr + ` IN ?`)
			args = append(args, now, actor, tableID, minID, maxID, affected)
		}
		res := w.tx.Exec(sb.String(), args...)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			changed = true
		}
		return nil
	})
	return changed, err
}

// ConvertSelectToTextChunked converts a single-select column to its option display text in 5,000-row chunks.
func (w *WorkspaceTx) ConvertSelectToTextChunked(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID, options []model.TableOption, actor string) (bool, error) {
	if len(options) == 0 {
		return false, nil
	}
	fid := string(fieldID)
	now := sqltype.NormalizeTime(time.Now())
	wsql := w.SQL()
	changed := false
	err := w.ChunkTableRowIDRanges(tableID, SchemaJobChunkSize, func(minID, maxID base.WorkspaceRowID) error {
		var sb strings.Builder
		args := make([]any, 0, len(options)*2+5)
		if wsql.postgres() {
			expr := `"values" ->> '` + fid + `'`
			sb.WriteString(`UPDATE workspace_rows SET "values" = jsonb_set_lax("values", ARRAY['` + fid + `'], to_jsonb((CASE ` + expr)
			for _, opt := range options {
				sb.WriteString(` WHEN ? THEN ?`)
				args = append(args, string(opt.ID), opt.Name)
			}
			sb.WriteString(` ELSE ` + expr + ` END)::text), true, 'use_json_null'), revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND jsonb_typeof("values" -> '` + fid + `') = 'string'`)
		} else {
			expr := `json_extract("values", '$.` + fid + `')`
			sb.WriteString(`UPDATE workspace_rows SET "values" = ` + wsql.SQLiteJSONSetFunc() + `("values", '$.` + fid + `', CASE ` + expr)
			for _, opt := range options {
				sb.WriteString(` WHEN ? THEN ?`)
				args = append(args, string(opt.ID), opt.Name)
			}
			sb.WriteString(` ELSE ` + expr + ` END), revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND json_type("values", '$.` + fid + `') = 'text'`)
		}
		args = append(args, now, actor, tableID, minID, maxID)
		res := w.tx.Exec(sb.String(), args...)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			changed = true
		}
		return nil
	})
	return changed, err
}

// ConvertPlainNumberToTextChunked converts an unformatted number column to text in 5,000-row chunks.
func (w *WorkspaceTx) ConvertPlainNumberToTextChunked(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID, actor string) (bool, error) {
	fid := string(fieldID)
	now := sqltype.NormalizeTime(time.Now())
	wsql := w.SQL()
	changed := false
	err := w.ChunkTableRowIDRanges(tableID, SchemaJobChunkSize, func(minID, maxID base.WorkspaceRowID) error {
		var query string
		if wsql.postgres() {
			query = fmt.Sprintf(
				`UPDATE workspace_rows SET "values" = jsonb_set_lax("values", ARRAY['%s'], to_jsonb(("values" ->> '%s')::text), true, 'use_json_null'), revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND jsonb_typeof("values" -> '%s') = 'number'`,
				fid, fid, fid,
			)
		} else {
			expr := `json_extract("values", '$.` + fid + `')`
			query = fmt.Sprintf(
				`UPDATE workspace_rows SET "values" = %s("values", '$.%s', CAST(%s AS TEXT)), revision = revision + 1, updated_at = ?, updated_by = ? WHERE table_id = ? AND id >= ? AND id <= ? AND json_type("values", '$.%s') IN ('integer', 'real')`,
				wsql.SQLiteJSONSetFunc(), fid, expr, fid,
			)
		}
		res := w.tx.Exec(query, now, actor, tableID, minID, maxID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			changed = true
		}
		return nil
	})
	return changed, err
}
