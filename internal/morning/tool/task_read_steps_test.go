package tool

import (
	"context"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/trace"
	execution "github.com/vibeidle/morning/internal/workflow/model"
)

// readStepExecution returns different material list lengths by step output ID to distinguish each read step's volume.
type readStepExecution struct{ steps []execution.StepRun }

func (e readStepExecution) Run(context.Context, base.RunID) (execution.Run, error) {
	return execution.Run{}, nil
}
func (e readStepExecution) Cancel(context.Context, base.RunID) error { return nil }
func (e readStepExecution) Content(_ context.Context, _ base.RunID, id base.TraceContentID) (trace.Content, error) {
	switch id {
	case "cnt_3":
		return trace.Content{Data: `{"messages":3,"pages":["page"]}`}, nil
	case "cnt_4":
		return trace.Content{Data: `{"messages":4,"pages":["page"]}`}, nil
	case "cnt_9":
		return trace.Content{Data: `{"messages":9,"pages":["page"]}`}, nil
	default:
		return trace.Content{Data: `{"messages":2,"pages":["page"]}`}, nil
	}
}
func (e readStepExecution) Steps(_ context.Context, _ base.RunID, after base.StepRunID, before string, limit int) ([]execution.StepRun, error) {
	start := 0
	for start < len(e.steps) && e.steps[start].ID <= after {
		start++
	}
	return e.steps[start:min(start+limit, len(e.steps))], nil
}

// TestRunReadMessagesSumsReadingSteps verifies this contract: A two-wave Run's readMessages sums both waves; segmented summary steps are not added again alongside individual segments.
func TestRunReadMessagesSumsReadingSteps(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		steps []execution.StepRun
		want  int64
	}{
		{
			name: "waves",
			steps: []execution.StepRun{
				{ID: base.NewStepRunID(), Name: "read_wave_1", Status: "succeeded", OutputContentID: "cnt_3"},
				{ID: base.NewStepRunID(), Name: "read_wave_2", Status: "succeeded", OutputContentID: "cnt_4"},
			},
			want: 7,
		},
		{
			name: "waves with recent",
			steps: []execution.StepRun{
				{ID: base.NewStepRunID(), Name: "read_recent", Status: "succeeded", OutputContentID: "cnt_9"},
				{ID: base.NewStepRunID(), Name: "read_wave_1", Status: "succeeded", OutputContentID: "cnt_3"},
			},
			want: 12,
		},
		{
			name: "segments and aggregate",
			steps: []execution.StepRun{
				{ID: base.NewStepRunID(), Name: "read_messages_1", Status: "succeeded", OutputContentID: "cnt_3"},
				{ID: base.NewStepRunID(), Name: "read_messages_2", Status: "succeeded", OutputContentID: "cnt_4"},
				{ID: base.NewStepRunID(), Name: "read_messages", Status: "succeeded", OutputContentID: "cnt_9"},
			},
			want: 7,
		},
		{
			name: "single read",
			steps: []execution.StepRun{
				{ID: base.NewStepRunID(), Name: "read_messages", Status: "succeeded", OutputContentID: "cnt_9"},
			},
			want: 9,
		},
		{
			name: "failed wave",
			steps: []execution.StepRun{
				{ID: base.NewStepRunID(), Name: "read_wave_1", Status: "succeeded", OutputContentID: "cnt_3"},
				{ID: base.NewStepRunID(), Name: "read_wave_2", Status: "failed"},
			},
			want: 3,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := runOutput{ID: base.NewRunID(), Status: "succeeded"}
			if err := result.loadStages(t.Context(), readStepExecution{steps: test.steps}); err != nil {
				t.Fatal(err)
			}
			if result.ReadMessages == nil || *result.ReadMessages != test.want {
				t.Fatalf("readMessages = %v, want %d", result.ReadMessages, test.want)
			}
		})
	}
}
