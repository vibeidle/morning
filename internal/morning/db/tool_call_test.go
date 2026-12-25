package db_test

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestToolCallLifecycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		row := model.ToolCall{ID: base.NewToolCallID(), ChannelID: base.NewChannelID(), Name: "custom.run", CallerKind: "apikey", CallerID: "key-id", Arguments: `{"secret":"private"}`, Status: "running", StartedAt: time.Now()}
		if err := store.InsertToolCall(ctx, &row); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertToolCall(ctx, &row); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("duplicate not classified", err)
		}
		if err := store.InterruptToolCalls(ctx); err != nil {
			t.Fatal(err)
		}
		repaired, err := store.ToolCall(ctx, row.ID)
		if err != nil || repaired.Status != "failed" || repaired.FinishedAt.IsZero() || repaired.ErrorCode != errors.Describe(errors.ErrUpstream).Code {
			t.Fatal(repaired, err)
		}
		row.Status, row.Result, row.FinishedAt = "succeeded", `{}`, time.Now()
		if err := store.FinishToolCall(ctx, row); err != nil {
			t.Fatal(err)
		}
		rows, err := store.ToolCalls(ctx, model.ToolCallFilter{CallerKind: "apikey", CallerID: "key-id", Start: row.StartedAt.Add(-time.Second), End: time.Now().Add(time.Second)}, model.Page{})
		if err != nil || len(rows) != 1 || rows[0].Status != "succeeded" || rows[0].Error != "" {
			t.Fatal(rows, err)
		}
		for _, index := range []string{"idx_tool_call_channel", "idx_tool_call_name", "idx_tool_call_caller"} {
			if !handle.Write().Migrator().HasIndex(&model.ToolCall{}, index) {
				t.Fatal("missing index", index)
			}
		}
		old := row
		old.ID, old.Status = base.ToolCallID(db.ToolCallBoundary(time.Now().AddDate(0, 0, -8))), "succeeded"
		if err := store.InsertToolCall(ctx, &old); err != nil {
			t.Fatal(err)
		}
		running := old
		running.ID, running.Status = base.ToolCallID(db.ToolCallBoundary(time.Now().AddDate(0, 0, -9))), "running"
		if err := store.InsertToolCall(ctx, &running); err != nil {
			t.Fatal(err)
		}
		if err := store.CleanToolCalls(ctx, time.Now(), 7, 1000); err != nil {
			t.Fatal(err)
		}
		if _, err := store.ToolCall(ctx, old.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("age cleanup retained old row", err)
		}
		if _, err := store.ToolCall(ctx, running.ID); err != nil {
			t.Fatal("age cleanup deleted running row", err)
		}
		older := row
		older.ID = base.ToolCallID(db.ToolCallBoundary(time.Now().Add(-time.Hour)))
		if err := store.InsertToolCall(ctx, &older); err != nil {
			t.Fatal(err)
		}
		if err := store.CleanToolCalls(ctx, time.Now(), 365, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := store.ToolCall(ctx, older.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("count cleanup retained excess finished row", err)
		}
		if _, err := store.ToolCall(ctx, row.ID); err != nil {
			t.Fatal("count cleanup deleted newest row", err)
		}
		if _, err := store.ToolCall(ctx, running.ID); err != nil {
			t.Fatal("count cleanup deleted running row", err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatal("repeated migration", err)
		}
		if handle.Write().Dialector.Name() == "postgres" {
			var collation string
			if err := handle.Read().WithContext(ctx).Raw(`SELECT c.collname FROM pg_attribute a JOIN pg_collation c ON c.oid = a.attcollation WHERE a.attrelid = 'tool_calls'::regclass AND a.attname = 'id'`).Scan(&collation).Error; err != nil || collation != "C" {
				t.Fatal("tool call primary key lost byte ordering after repeated migration", collation, err)
			}
		}
	})
}
