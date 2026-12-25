package db_test

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestW1A5SQLiteWorkspaceRowsBinaryJSONBMigrationAndRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "jsonb-migration.db")
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = dbPath
	handle, err := database.Open(ctx, cfg, zerolog.Nop())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = handle.Close() })

	store := db.New(handle)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("init store: %v", err)
	}

	tableID := base.NewWorkspaceNodeID()
	fidText := base.NewWorkspaceFieldID()
	fidNum := base.NewWorkspaceFieldID()
	fidArr := base.NewWorkspaceFieldID()
	fidNull := base.NewWorkspaceFieldID()

	samples := []struct {
		id  base.WorkspaceRowID
		raw string
	}{
		{
			id:  base.NewWorkspaceRowID(),
			raw: fmt.Sprintf(`{%q:"你好世界 🚀",%q:42.5,%q:["标签A","emoji🎉"],%q:null}`, fidText, fidNum, fidArr, fidNull),
		},
		{
			id:  base.NewWorkspaceRowID(),
			raw: fmt.Sprintf(`{%q:"plain-ascii",%q:0,%q:[]}`, fidText, fidNum, fidArr),
		},
		{
			id:  base.NewWorkspaceRowID(),
			raw: `{}`,
		},
	}
	now := sqltype.NormalizeTime(time.Now())
	for i, s := range samples {
		if err := handle.Write().Exec(
			`INSERT INTO workspace_rows (id, table_id, position, "values", revision, created_at, updated_at, created_by, updated_by) VALUES (?, ?, ?, ?, 1, ?, ?, 'seed', 'seed')`,
			s.id, tableID, int64((i+1)*1000), s.raw, now, now,
		).Error; err != nil {
			t.Fatalf("seed legacy TEXT row %d: %v", i, err)
		}
	}
	var textCountBefore int64
	if err := handle.Read().Raw(`SELECT COUNT(*) FROM workspace_rows WHERE table_id = ? AND typeof("values") = 'text'`, tableID).Scan(&textCountBefore).Error; err != nil {
		t.Fatal(err)
	}
	if textCountBefore != int64(len(samples)) {
		t.Fatalf("seeded text rows = %d, want %d", textCountBefore, len(samples))
	}

	store = db.New(handle)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("re-init store for JSONB migration: %v", err)
	}

	// 1. All legacy TEXT rows must now be stored as binary JSONB (typeof == 'blob').
	var blobCount int64
	if err := handle.Read().Raw(`SELECT COUNT(*) FROM workspace_rows WHERE table_id = ? AND typeof("values") = 'blob'`, tableID).Scan(&blobCount).Error; err != nil {
		t.Fatal(err)
	}
	if blobCount != int64(len(samples)) {
		t.Fatalf("after migration blob rows = %d, want %d", blobCount, len(samples))
	}

	store = db.New(handle)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("idempotent re-init failed: %v", err)
	}

	if err := store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		ids := make([]base.WorkspaceRowID, len(samples))
		for i, s := range samples {
			ids[i] = s.id
			wantCanon, err := sqltype.CanonicalJSON([]byte(s.raw))
			if err != nil {
				return err
			}
			row, found, err := tx.Row(tableID, s.id)
			if err != nil || !found {
				return fmt.Errorf("Row(%s): found=%v err=%v", s.id, found, err)
			}
			if !bytes.Equal(row.Values.Bytes(), wantCanon) {
				return fmt.Errorf("Row(%s) mismatch: got %s want %s", s.id, row.Values.Bytes(), wantCanon)
			}
		}
		queried, err := tx.QueryWorkspaceRows("r.table_id = ?", []any{tableID}, "r.position ASC", 10)
		if err != nil || len(queried) != len(samples) {
			return fmt.Errorf("QueryWorkspaceRows: len=%d err=%v", len(queried), err)
		}
		byID, err := tx.WorkspaceRowsByID(tableID, ids)
		if err != nil || len(byID) != len(samples) {
			return fmt.Errorf("WorkspaceRowsByID: len=%d err=%v", len(byID), err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read after JSONB migration failed: %v", err)
	}

	newID1 := base.NewWorkspaceRowID()
	newID2 := base.NewWorkspaceRowID()
	jNew1, _ := sqltype.ParseJSON([]byte(fmt.Sprintf(`{%q:"写入测试",%q:99}`, fidText, fidNum)))
	jNew2, _ := sqltype.ParseJSON([]byte(fmt.Sprintf(`{%q:"批插测试",%q:100}`, fidText, fidNum)))
	jUpd2, _ := sqltype.ParseJSON([]byte(fmt.Sprintf(`{%q:"批改测试",%q:101}`, fidText, fidNum)))
	if err := store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		if err := tx.SaveRow(model.WorkspaceRow{ID: newID1, TableID: tableID, Position: 4000, Values: jNew1, Revision: 1, CreatedAt: now, UpdatedAt: now, CreatedBy: "u", UpdatedBy: "u"}, true); err != nil {
			return err
		}
		if err := tx.InsertRowsBatch([]model.WorkspaceRow{{ID: newID2, TableID: tableID, Position: 5000, Values: jNew2, Revision: 1, CreatedAt: now, UpdatedAt: now, CreatedBy: "u", UpdatedBy: "u"}}); err != nil {
			return err
		}
		return tx.UpdateRowsBatch(tableID, []model.WorkspaceRow{
			{ID: newID1, TableID: tableID, Position: 4000, Values: jNew1, Revision: 2, UpdatedAt: now, UpdatedBy: "u"},
			{ID: newID2, TableID: tableID, Position: 5000, Values: jUpd2, Revision: 2, UpdatedAt: now, UpdatedBy: "u"},
		})
	}); err != nil {
		t.Fatalf("JSONB write paths failed: %v", err)
	}
	var allBlobs int64
	if err := handle.Read().Raw(`SELECT COUNT(*) FROM workspace_rows WHERE table_id = ? AND typeof("values") = 'blob'`, tableID).Scan(&allBlobs).Error; err != nil {
		t.Fatal(err)
	}
	if allBlobs != int64(len(samples)+2) {
		t.Fatalf("expected all %d rows stored as blob, got %d", len(samples)+2, allBlobs)
	}

	wsql := db.NewWorkspaceSQL(database.SQLite)
	numField := model.TableFieldInfo{ID: fidNum, Kind: "number", Writable: true}
	idxName, createDDL, _ := wsql.AutoIndexDDL(tableID, numField)
	if err := store.ExecAutoIndexDDL(ctx, createDDL); err != nil {
		t.Fatalf("create expression index: %v", err)
	}
	col := wsql.FieldColumn(numField)
	var plans []struct {
		Detail string `gorm:"column:detail"`
	}
	eqpSQL := fmt.Sprintf(`EXPLAIN QUERY PLAN SELECT r.id FROM workspace_rows AS r WHERE r.table_id = '%s' AND %s = 2 AND %s >= 50 ORDER BY %s ASC, r.id COLLATE BINARY ASC`,
		tableID, col.State, col.Value, col.Ordered)
	if err := handle.Read().Raw(eqpSQL).Scan(&plans).Error; err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN over JSONB: %v", err)
	}
	var planLines []string
	for _, p := range plans {
		planLines = append(planLines, p.Detail)
	}
	planText := strings.Join(planLines, "\n")
	t.Logf("[sqlite JSONB] EXPLAIN QUERY PLAN:\n%s", planText)
	if !strings.Contains(planText, idxName) {
		t.Fatalf("expected JSONB query to hit %s, got:\n%s", idxName, planText)
	}

	if err := handle.Write().Exec(`UPDATE workspace_rows SET "values" = json("values") WHERE table_id = ?`, tableID).Error; err != nil {
		t.Fatalf("rollback SQL failed: %v", err)
	}
	var textAfterRollback int64
	if err := handle.Read().Raw(`SELECT COUNT(*) FROM workspace_rows WHERE table_id = ? AND typeof("values") = 'text'`, tableID).Scan(&textAfterRollback).Error; err != nil {
		t.Fatal(err)
	}
	if textAfterRollback != int64(len(samples)+2) {
		t.Fatalf("after rollback text rows = %d, want %d", textAfterRollback, len(samples)+2)
	}
	for _, s := range samples {
		wantCanon, _ := sqltype.CanonicalJSON([]byte(s.raw))
		var rawText string
		if err := handle.Read().Raw(`SELECT "values" FROM workspace_rows WHERE id = ?`, s.id).Scan(&rawText).Error; err != nil {
			t.Fatal(err)
		}
		gotCanon, err := sqltype.CanonicalJSON([]byte(rawText))
		if err != nil || !bytes.Equal(gotCanon, wantCanon) {
			t.Fatalf("rollback corrupted row %s: got %q want %q err=%v", s.id, gotCanon, wantCanon, err)
		}
	}
}
