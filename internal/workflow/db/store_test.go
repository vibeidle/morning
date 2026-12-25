package db

import (
	"slices"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func newStore(t *testing.T, handle *database.Handle) *Store {
	t.Helper()
	store := New(handle)
	return store
}

func testRun(t *testing.T, automationID, originKind string) model.Run {
	t.Helper()
	config, err := sqltype.EncodeJSON(map[string]any{"name": "test"})
	if err != nil {
		t.Fatal(err)
	}
	return model.Run{
		ID: base.NewRunID(), Status: "running", AutomationID: automationID,
		OriginKind: originKind,
		Config:     config, StartedAt: sqltype.NormalizeTime(time.Now()),
	}
}

func TestRunsFilters(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		tables, schemaErr := handle.Read().Migrator().GetTables()
		slices.Sort(tables)
		wantTables := []string{"runs", "step_runs", "trace_contents"}
		if schemaErr != nil || !slices.Equal(tables, wantTables) {
			t.Fatalf("declared workflow schema = %v, want %v, err=%v", tables, wantTables, schemaErr)
		}
		ctx := t.Context()
		store := newStore(t, handle)
		first := testRun(t, "task-1", "api")
		first.Title = "Daily digest"
		second := testRun(t, "task-1", "chat")
		third := testRun(t, "", "schedule")
		third.Title = "Scheduled sweep"
		fourth := testRun(t, "", "api")
		fourth.Title = "Direct call"
		for _, run := range []model.Run{first, second, third, fourth} {
			if err := store.CreateRun(ctx, run); err != nil {
				t.Fatal(err)
			}
		}
		resContent := NewContent(third.ID, "json", `{"text":"## Daily summary\nSecond line ignored"}`)
		if err := store.FinishRun(ctx, third.ID, "succeeded", "", &resContent, WithInsertedRows(3)); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRun(ctx, fourth.ID, "failed", "Upstream timeout\nsecond line", nil); err != nil {
			t.Fatal(err)
		}
		rows, err := store.Runs(ctx, model.RunFilter{}, "", "", 100)
		if err != nil || len(rows) != 4 {
			t.Fatalf("all runs = %d %v", len(rows), err)
		}
		byID := map[base.RunID]model.Run{}
		for _, row := range rows {
			byID[row.ID] = row
		}
		if byID[first.ID].Title != "Daily digest" || byID[third.ID].Summary != "Daily summary" || byID[third.ID].InsertedRows != 3 {
			t.Fatalf("persisted summary/title/insertedRows mismatch: first=%+v third=%+v", byID[first.ID], byID[third.ID])
		}
		if byID[fourth.ID].Summary != "Upstream timeout" || byID[fourth.ID].InsertedRows != 0 {
			t.Fatalf("failed run summary mismatch: %+v", byID[fourth.ID])
		}
		rows, err = store.Runs(ctx, model.RunFilter{AutomationID: "task-1"}, "", "", 100)
		if err != nil || len(rows) != 2 {
			t.Fatalf("automation filter = %d %v", len(rows), err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{OriginKinds: []string{"chat"}}, "", "", 100)
		if err != nil || len(rows) != 1 || rows[0].ID != second.ID {
			t.Fatalf("origin filter = %+v %v", rows, err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{OriginKinds: []string{"chat", "schedule"}}, "", "", 100)
		if err != nil || len(rows) != 2 {
			t.Fatalf("multi-origin filter = %+v %v", rows, err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{Statuses: []string{"succeeded"}}, "", "", 100)
		if err != nil || len(rows) != 1 || rows[0].ID != third.ID {
			t.Fatalf("status filter = %+v %v", rows, err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{Statuses: []string{"succeeded", "failed"}}, "", "", 100)
		if err != nil || len(rows) != 2 {
			t.Fatalf("multi-status filter = %+v %v", rows, err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{Source: "automation"}, "", "", 100)
		if err != nil || len(rows) != 2 {
			t.Fatalf("source=automation = %+v %v", rows, err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{Source: "chat"}, "", "", 100)
		if err != nil || len(rows) != 1 || rows[0].ID != second.ID {
			t.Fatalf("source=chat = %+v %v", rows, err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{Source: "direct"}, "", "", 100)
		if err != nil || len(rows) != 1 || rows[0].ID != fourth.ID {
			t.Fatalf("source=direct = %+v %v", rows, err)
		}
		rows, err = store.Runs(ctx, model.RunFilter{AutomationID: "task-1", OriginKinds: []string{"api"}, Statuses: []string{"running"}}, "", "", 100)
		if err != nil || len(rows) != 1 || rows[0].ID != first.ID {
			t.Fatalf("combined filter = %+v %v", rows, err)
		}
		if _, err := store.Runs(ctx, model.RunFilter{}, "", "", 0); err == nil {
			t.Fatal("invalid limit accepted")
		}
	})
}

func TestHasRunningRun(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		tables, schemaErr := handle.Read().Migrator().GetTables()
		slices.Sort(tables)
		wantTables := []string{"runs", "step_runs", "trace_contents"}
		if schemaErr != nil || !slices.Equal(tables, wantTables) {
			t.Fatalf("declared workflow schema = %v, want %v, err=%v", tables, wantTables, schemaErr)
		}
		ctx := t.Context()
		store := newStore(t, handle)
		run := testRun(t, "task-1", "api")
		if running, err := store.HasRunningRun(ctx, "task-1"); err != nil || running {
			t.Fatalf("running before create = %v %v", running, err)
		}
		if err := store.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		if running, err := store.HasRunningRun(ctx, "task-1"); err != nil || !running {
			t.Fatalf("running after create = %v %v", running, err)
		}
		if running, err := store.HasRunningRun(ctx, "task-2"); err != nil || running {
			t.Fatalf("another automation = %v %v", running, err)
		}
		if err := store.FinishRun(ctx, run.ID, "failed", "boom", nil); err != nil {
			t.Fatal(err)
		}
		if running, err := store.HasRunningRun(ctx, "task-1"); err != nil || running {
			t.Fatalf("running after finish = %v %v", running, err)
		}
	})
}

// TestMigratePreservesRun verifies: Repeated initialization preserves the current Run's Automation and origin.
func TestMigratePreservesRun(t *testing.T) {
	t.Parallel()
	databasetest.RunEmpty(t, func(t *testing.T, handle *database.Handle) {
		tables, schemaErr := handle.Read().Migrator().GetTables()
		slices.Sort(tables)
		wantTables := []string{"runs", "step_runs", "trace_contents"}
		if schemaErr != nil || !slices.Equal(tables, wantTables) {
			t.Fatalf("declared workflow schema = %v, want %v, err=%v", tables, wantTables, schemaErr)
		}
		ctx := t.Context()
		store := newStore(t, handle)
		for _, col := range []string{"automation_id", "title", "summary", "inserted_rows"} {
			if !handle.Read().Migrator().HasColumn(&model.Run{}, col) {
				t.Fatalf("%s column missing", col)
			}
		}
		run := testRun(t, "automation", "api")
		if err := store.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("repeated migration failed: %v", err)
			}
			saved, err := store.Run(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.AutomationID != run.AutomationID || saved.OriginKind != run.OriginKind {
				t.Fatalf("current run changed after migration: %+v", saved)
			}
		}
	})
}
