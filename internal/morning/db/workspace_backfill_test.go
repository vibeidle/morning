package db_test

import (
	"context"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestBackfillWorkspaceTableUpdatedAtRunsOnceViaKVMarker(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := context.Background()

		entry, err := store.KVEntry(ctx, "internal:migration", "v6_table_updated_at_backfilled")
		if err != nil {
			t.Fatalf("expected migration marker after initial Migrate: %v", err)
		}
		if entry.Value != "1" {
			t.Fatalf("marker value = %q, want %q", entry.Value, "1")
		}

		var root model.WorkspaceNode
		if err := h.Read().WithContext(ctx).Where("parent_id = '' AND kind = 'directory'").First(&root).Error; err != nil {
			t.Fatalf("read workspace root: %v", err)
		}

		t0 := sqltype.NormalizeTime(time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC))
		t1 := sqltype.NormalizeTime(time.Date(2026, 2, 15, 12, 30, 0, 0, time.UTC))
		t2 := sqltype.NormalizeTime(time.Date(2026, 3, 20, 18, 45, 0, 0, time.UTC))
		emptyTags, _ := sqltype.ParseJSON([]byte("[]"))
		emptyValues, _ := sqltype.ParseJSON([]byte("{}"))

		tableID := base.NewWorkspaceNodeID()
		tableNode := model.WorkspaceNode{
			ID:         tableID,
			ParentID:   root.ID,
			Name:       "LegacyOrders",
			NameDigest: "legacyorders_backfill_test",
			Kind:       "table",
			Tags:       emptyTags,
			Revision:   3,
			CreatedAt:  t0,
			UpdatedAt:  t0,
		}
		if err := h.Write().WithContext(ctx).Create(&tableNode).Error; err != nil {
			t.Fatalf("create table node: %v", err)
		}

		row1 := model.WorkspaceRow{
			ID:        base.NewWorkspaceRowID(),
			TableID:   tableID,
			Position:  1,
			Values:    emptyValues,
			Revision:  1,
			CreatedAt: t1,
			UpdatedAt: t1,
		}
		if err := h.Write().WithContext(ctx).Create(&row1).Error; err != nil {
			t.Fatalf("create row1: %v", err)
		}

		if err := store.DeleteMigrationMarker(ctx, "v6_table_updated_at_backfilled"); err != nil {
			t.Fatalf("delete migration marker: %v", err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("first Migrate after clearing marker: %v", err)
		}

		var afterFirst model.WorkspaceNode
		if err := h.Read().WithContext(ctx).Where("id = ?", tableID).First(&afterFirst).Error; err != nil {
			t.Fatalf("read table after first Migrate: %v", err)
		}
		if !afterFirst.UpdatedAt.Equal(t1) {
			t.Fatalf("after first Migrate updated_at = %v, want %v", afterFirst.UpdatedAt, t1)
		}
		if afterFirst.Revision != 3 {
			t.Fatalf("after first Migrate revision = %d, want 3 (unchanged)", afterFirst.Revision)
		}

		row2 := model.WorkspaceRow{
			ID:        base.NewWorkspaceRowID(),
			TableID:   tableID,
			Position:  2,
			Values:    emptyValues,
			Revision:  1,
			CreatedAt: t2,
			UpdatedAt: t2,
		}
		if err := h.Write().WithContext(ctx).Create(&row2).Error; err != nil {
			t.Fatalf("create row2: %v", err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("second Migrate with marker present: %v", err)
		}

		var afterSecond model.WorkspaceNode
		if err := h.Read().WithContext(ctx).Where("id = ?", tableID).First(&afterSecond).Error; err != nil {
			t.Fatalf("read table after second Migrate: %v", err)
		}
		if !afterSecond.UpdatedAt.Equal(t1) {
			t.Fatalf("second Migrate must skip backfill; updated_at = %v, want %v", afterSecond.UpdatedAt, t1)
		}
	})
}
