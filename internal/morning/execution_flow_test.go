package morning

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestExecutionFlow verifies: One Run dynamically expands and joins windows; SQLite and PostgreSQL both preserve dependencies, window artifacts, and the final result.
func TestExecutionFlow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, handle *database.Handle) {
		store := workflowdb.New(handle)
		engine, err := workflow.New(t.Context(), store, 2, 10, func(err error) { t.Error(err) })
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		config, err := sqltype.ParseJSON([]byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		run, err := engine.StartBackground(t.Context(), execution.Run{Config: config}, func(ctx context.Context, run execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
			count, err := flow.Call(ctx, workflow.StepSpec{Name: "plan"}, func(ctx context.Context, step *workflow.Step) (int, error) {
				output := workflowdb.NewContent(run.ID, "json", `{"windows":3}`)
				return 3, step.Result(nil, &output)
			})
			if err != nil {
				return workflow.Outcome{}, err
			}
			state := 0
			for i := range count {
				err := flow.Do(ctx, workflow.StepSpec{Name: fmt.Sprintf("window_%d", i)}, func(ctx context.Context, step *workflow.Step) error {
					if state != i {
						return fmt.Errorf("window %d read stale state %d", i, state)
					}
					state++
					output := workflowdb.NewContent(run.ID, "json", fmt.Sprint(state))
					return step.Result(nil, &output)
				})
				if err != nil {
					return workflow.Outcome{}, err
				}
			}
			values := make([]int, count)
			for _, err := range flow.Parallel(ctx, count, func(ctx context.Context, branch *workflow.Flow, i int) error {
				return branch.Do(ctx, workflow.StepSpec{Name: fmt.Sprintf("map_%d", i)}, func(ctx context.Context, step *workflow.Step) error {
					values[i] = state + i
					return nil
				})
			}) {
				if err != nil {
					return workflow.Outcome{}, err
				}
			}
			err = flow.Do(ctx, workflow.StepSpec{Name: "summary"}, func(ctx context.Context, step *workflow.Step) error {
				if !slices.Equal(values, []int{3, 4, 5}) {
					return fmt.Errorf("incomplete join: %v", values)
				}
				output := workflowdb.NewContent(run.ID, "json", `{"total":12}`)
				return step.Result(nil, &output)
			})
			return workflow.Outcome{Status: "succeeded", Result: jsontext.Value(`{"total":12}`)}, err
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.Wait(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}
		saved, err := store.Run(t.Context(), run.ID)
		if err != nil || saved.Status != "succeeded" || !saved.DeadlineAt.IsZero() {
			t.Fatal(saved, err)
		}
		content, err := store.Content(t.Context(), saved.ResultContentID)
		if err != nil || content.Data != `{"total":12}` {
			t.Fatal(content, err)
		}
		rows, err := store.Steps(t.Context(), run.ID, "", "", 100)
		if err != nil || len(rows) != 8 {
			t.Fatal(rows, err)
		}
		byID := map[string]execution.StepRun{}
		for _, row := range rows {
			byID[string(row.ID)] = row
		}
		for _, row := range rows {
			if row.Status != "succeeded" || row.CreatedAt.IsZero() || row.StartedAt.Before(row.CreatedAt) || row.FinishedAt.Before(row.StartedAt) {
				t.Fatal("invalid step lifecycle", row)
			}
			for _, id := range row.Needs {
				parent, ok := byID[id]
				if !ok || parent.FinishedAt.After(row.StartedAt) {
					t.Fatal("step started before dependency finished", row, parent)
				}
			}
			if row.Name == "summary" && len(row.Needs) != 3 {
				t.Fatal("missing join dependency", row)
			}
		}
	})
}
