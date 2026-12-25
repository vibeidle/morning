package tool

import (
	"context"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/trace"
	execution "github.com/vibeidle/morning/internal/workflow/model"
)

type progressExecution struct{ steps []execution.StepRun }

func (e progressExecution) Run(context.Context, base.RunID) (execution.Run, error) {
	return execution.Run{}, nil
}
func (e progressExecution) Cancel(context.Context, base.RunID) error { return nil }
func (e progressExecution) Content(context.Context, base.RunID, base.TraceContentID) (trace.Content, error) {
	return trace.Content{Data: `{"messages":2815,"pages":["not-exposed"]}`}, nil
}
func (e progressExecution) Steps(_ context.Context, _ base.RunID, after base.StepRunID, before string, limit int) ([]execution.StepRun, error) {
	start := 0
	for start < len(e.steps) && e.steps[start].ID <= after {
		start++
	}
	return e.steps[start:min(start+limit, len(e.steps))], nil
}
func TestRunProgressSeparatesReadingAndFailedMerge(t *testing.T) {
	t.Parallel()
	steps := []execution.StepRun{{ID: base.NewStepRunID(), Name: "read_messages", Status: "succeeded", OutputContentID: base.NewTraceContentID()}}
	for range 205 {
		steps = append(steps, execution.StepRun{ID: base.NewStepRunID(), Name: "analyzing_1", Status: "succeeded"})
	}
	steps = append(steps, execution.StepRun{ID: base.NewStepRunID(), Name: "merging_1_1", Status: "failed"})
	steps = append(steps, execution.StepRun{ID: base.NewStepRunID(), Name: "match_topic_1_1", Status: "succeeded"})
	steps = append(steps, execution.StepRun{ID: base.NewStepRunID(), Name: "match_topic_2_1", Status: "succeeded"})
	result := runOutput{ID: base.NewRunID(), Status: "failed"}
	if err := result.loadStages(t.Context(), progressExecution{steps}); err != nil {
		t.Fatal(err)
	}
	if result.ReadMessages == nil || *result.ReadMessages != 2815 || len(result.Stages) != 4 || result.Stages[1].Succeeded != 205 || result.Stages[2].Name != "merging" || result.Stages[2].Failed != 1 || result.Stages[3].Name != "match_topic" || result.Stages[3].Succeeded != 2 {
		t.Fatal("stage failure erased earlier successes or pagination", result)
	}
}
