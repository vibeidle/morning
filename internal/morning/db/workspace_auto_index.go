package db

import (
	"context"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// WorkspaceAutoIndexName returns the deterministic physical index name for an auto-managed partial index.
func WorkspaceAutoIndexName(tableID base.WorkspaceNodeID, fieldID base.WorkspaceFieldID) string {
	return "wsai_" + workspaceNameDigest(string(tableID) + "\x00" + string(fieldID))[:32]
}

// AutoIndexDDL returns the physical index name, CREATE DDL, and DROP DDL for a single scalar field.
// On PostgreSQL, both CREATE and DROP use CONCURRENTLY and must execute outside any transaction block.
func (s WorkspaceSQL) AutoIndexDDL(tableID base.WorkspaceNodeID, field model.TableFieldInfo) (name, createDDL, dropDDL string) {
	col := s.FieldColumn(field)
	name = WorkspaceAutoIndexName(tableID, field.ID)
	parts := []string{
		"(" + stringsReplaceR(col.State) + ")",
		"(" + stringsReplaceR(col.Index) + ")",
		"id" + s.BinaryCollation(),
	}
	if s.postgres() {
		createDDL = "CREATE INDEX CONCURRENTLY IF NOT EXISTS " + name + " ON workspace_rows (" + joinComma(parts) + ") WHERE table_id = '" + string(tableID) + "'"
		dropDDL = "DROP INDEX CONCURRENTLY IF EXISTS " + name
	} else {
		createDDL = "CREATE INDEX IF NOT EXISTS " + name + " ON workspace_rows (" + joinComma(parts) + ") WHERE table_id = '" + string(tableID) + "'"
		dropDDL = "DROP INDEX IF EXISTS " + name
	}
	return name, createDDL, dropDDL
}

// AutoIndexDropDDL returns the DROP INDEX DDL for an auto-managed index name.
func (s WorkspaceSQL) AutoIndexDropDDL(name string) string {
	if s.postgres() {
		return "DROP INDEX CONCURRENTLY IF EXISTS " + name
	}
	return "DROP INDEX IF EXISTS " + name
}

func stringsReplaceR(expr string) string {
	out := make([]byte, 0, len(expr))
	for i := 0; i < len(expr); i++ {
		if i+1 < len(expr) && expr[i] == 'r' && expr[i+1] == '.' && (i == 0 || !isIdentByte(expr[i-1])) {
			i++
			continue
		}
		out = append(out, expr[i])
	}
	return string(out)
}

func isIdentByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

func joinComma(parts []string) string {
	n := 0
	for _, p := range parts {
		n += len(p) + 1
	}
	out := make([]byte, 0, n)
	for i, p := range parts {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, p...)
	}
	return string(out)
}

// Backend returns the store's database dialect.
func (s *Store) Backend() database.Backend {
	return s.handle.Backend()
}

// WorkspaceTableHasAtLeastRows checks in O(minRows) whether tableID has at least minRows rows.
func (s *Store) WorkspaceTableHasAtLeastRows(ctx context.Context, tableID base.WorkspaceNodeID, minRows int) (bool, error) {
	if minRows <= 0 {
		return true, nil
	}
	var cnt int64
	err := s.handle.Read().WithContext(ctx).Raw(
		`SELECT COUNT(*) FROM (SELECT 1 FROM workspace_rows WHERE table_id = ? LIMIT ?) sub`,
		tableID, minRows,
	).Scan(&cnt).Error
	return cnt >= int64(minRows), err
}

// ExecAutoIndexDDL executes an auto-index CREATE/DROP DDL statement outside any transaction block
// using a non-cancelable bounded context so client disconnects cannot leave half-finished PG CONCURRENTLY DDL.
func (s *Store) ExecAutoIndexDDL(ctx context.Context, ddl string) error {
	ddlCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if s.handle.Backend() != database.PostgreSQL {
		select {
		case s.workspaceWrites <- struct{}{}:
			defer func() { <-s.workspaceWrites }()
		case <-ddlCtx.Done():
			return ddlCtx.Err()
		}
	}
	return s.handle.Write().WithContext(ddlCtx).Session(&gorm.Session{SkipDefaultTransaction: true}).Exec(ddl).Error
}

// CreateAutoIndexDDL creates an auto-index outside any transaction block, cleaning up any prior or failed INVALID PostgreSQL CONCURRENTLY index.
func (s *Store) CreateAutoIndexDDL(ctx context.Context, name, createDDL, dropDDL string) error {
	if s.handle.Backend() == database.PostgreSQL {
		checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		var states []bool
		err := s.handle.Read().WithContext(checkCtx).Raw(
			`SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = current_schema() AND c.relname = ?`,
			name,
		).Scan(&states).Error
		cancel()
		if err == nil && len(states) > 0 && !states[0] {
			_ = s.ExecAutoIndexDDL(ctx, dropDDL)
		}
	}
	if err := s.ExecAutoIndexDDL(ctx, createDDL); err != nil {
		if s.handle.Backend() == database.PostgreSQL && dropDDL != "" {
			_ = s.ExecAutoIndexDDL(ctx, dropDDL)
		}
		return err
	}
	return nil
}

// ListWorkspaceAutoIndexes returns all tracked auto-managed partial indexes ordered by last_used_at ascending (coldest first).
func (s *Store) ListWorkspaceAutoIndexes(ctx context.Context) ([]model.WorkspaceAutoIndex, error) {
	var rows []model.WorkspaceAutoIndex
	err := s.handle.Read().WithContext(ctx).Order("last_used_at ASC, priority ASC, name ASC").Find(&rows).Error
	return rows, err
}

// UpsertWorkspaceAutoIndex inserts or updates one auto-index metadata record.
func (s *Store) UpsertWorkspaceAutoIndex(ctx context.Context, meta model.WorkspaceAutoIndex) error {
	if s.handle.Backend() != database.PostgreSQL {
		select {
		case s.workspaceWrites <- struct{}{}:
			defer func() { <-s.workspaceWrites }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	meta.LastUsedAt = sqltype.NormalizeTime(meta.LastUsedAt)
	meta.CreatedAt = sqltype.NormalizeTime(meta.CreatedAt)
	return s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"priority", "last_used_at"}),
	}).Create(&meta).Error
}

// TouchWorkspaceAutoIndexes updates last_used_at for the specified auto-index names.
func (s *Store) TouchWorkspaceAutoIndexes(ctx context.Context, names []string, now time.Time) error {
	if len(names) == 0 {
		return nil
	}
	if s.handle.Backend() != database.PostgreSQL {
		select {
		case s.workspaceWrites <- struct{}{}:
			defer func() { <-s.workspaceWrites }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	stamp := sqltype.NormalizeTime(now)
	for chunk := range slices.Chunk(names, 200) {
		if err := s.handle.Write().WithContext(ctx).Model(&model.WorkspaceAutoIndex{}).Where("name IN ?", chunk).Update("last_used_at", stamp).Error; err != nil {
			return err
		}
	}
	return nil
}

// DeleteWorkspaceAutoIndexes removes metadata entries for dropped auto indexes.
func (s *Store) DeleteWorkspaceAutoIndexes(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	if s.handle.Backend() != database.PostgreSQL {
		select {
		case s.workspaceWrites <- struct{}{}:
			defer func() { <-s.workspaceWrites }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for chunk := range slices.Chunk(names, 200) {
		if err := s.handle.Write().WithContext(ctx).Delete(&model.WorkspaceAutoIndex{}, "name IN ?", chunk).Error; err != nil {
			return err
		}
	}
	return nil
}
