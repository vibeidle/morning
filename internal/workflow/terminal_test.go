package workflow

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestFinishRunFailureRollsBackAndSkipsCompletion joins the worker after Wait; closing the engine would suppress a wrongly invoked callback.
func TestFinishRunFailureRollsBackAndSkipsCompletion(t *testing.T) {
	t.Parallel()
	databasetest.RunEmpty(t, func(t *testing.T, h *database.Handle) {
		tables, schemaErr := h.Read().Migrator().GetTables()
		slices.Sort(tables)
		wantTables := []string{"runs", "step_runs", "trace_contents"}
		if schemaErr != nil || !slices.Equal(tables, wantTables) {
			t.Fatalf("declared workflow schema = %v, want %v, err=%v", tables, wantTables, schemaErr)
		}
		store := db.New(h)
		injected := errors.ErrInternal.New("terminal update failed")
		fail := true
		if err := h.Write().Callback().Update().Before("gorm:update").Register("test:terminal-update", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "runs" {
				tx.AddError(injected)
			}
		}); err != nil {
			t.Fatal(err)
		}
		var reported []error
		var completed []model.Run
		engine, err := New(t.Context(), store, 1, 1, func(err error) { reported = append(reported, err) })
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		config, err := sqltype.ParseJSON([]byte(`{"goal":"fixed result"}`))
		if err != nil {
			t.Fatal(err)
		}
		start := func() model.Run {
			t.Helper()
			run, err := engine.Start(t.Context(), model.Run{Config: config}, func(context.Context, model.Run, *Flow) (Outcome, error) {
				return Outcome{Status: "succeeded", Result: jsontext.Value(`{"answer":42}`)}, nil
			}, func(_ context.Context, run model.Run) error {
				completed = append(completed, run)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := engine.Wait(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			engine.wg.Wait()
			return run
		}
		failed := start()
		if len(reported) != 1 || !errors.Is(reported[0], injected) || len(completed) != 0 {
			t.Fatalf("failed terminal: errors=%v, completions=%v", reported, completed)
		}
		saved, err := store.Run(t.Context(), failed.ID)
		if err != nil || saved.Status != "running" || saved.ResultContentID != "" || !saved.FinishedAt.IsZero() {
			t.Fatalf("failed terminal changed run: %+v, %v", saved, err)
		}
		var contents []trace.Content
		if err := h.Read().Where("run_id = ?", failed.ID).Find(&contents).Error; err != nil || len(contents) != 0 {
			t.Fatalf("failed terminal left orphan result: %+v, %v", contents, err)
		}
		fail = false
		success := start()
		if len(reported) != 1 || len(completed) != 1 || completed[0].ID != success.ID || completed[0].Status != "succeeded" {
			t.Fatalf("successful terminal: errors=%v, completions=%v", reported, completed)
		}
		saved, err = store.Run(t.Context(), success.ID)
		if err != nil || saved.Status != "succeeded" || saved.ResultContentID == "" {
			t.Fatalf("successful run = %+v, %v", saved, err)
		}
		if err := h.Read().Where("run_id = ?", success.ID).Find(&contents).Error; err != nil || len(contents) != 1 || contents[0].ID != saved.ResultContentID || contents[0].Data != `{"answer":42}` {
			t.Fatalf("successful result = %+v, %v", contents, err)
		}
	})
}
