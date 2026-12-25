package transcript

import (
	"context"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type estimatedTimeline struct {
	timeline
	estimate model.MessageEstimate
	err      error
}

func (estimatedTimeline) DeclaresEstimate(context.Context, base.ChannelID) bool { return true }
func (s estimatedTimeline) EstimateMessages(context.Context, base.ChannelID, model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	return s.estimate, true, s.err
}
func TestEstimatedReadsPreserveCompleteMaterialAndFallback(t *testing.T) {
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(72 * time.Hour)
	messages := []model.Message{{ID: "first", ChannelID: "ch", SessionID: "room", Time: start, Content: "first"}, {ID: "later", ChannelID: "ch", SessionID: "room", Time: start.Add(48 * time.Hour), Content: "later"}}
	source := estimatedTimeline{messages: messages, estimate: model.MessageEstimate{Start: start, End: end, Items: []model.MessageEstimateItem{{Start: start, End: start.Add(24 * time.Hour), Tokens: new(int64(96000))}, {Start: start.Add(48 * time.Hour), End: end}}}}
	q := model.MessageQuery{SessionID: "room", Start: start.Format(time.RFC3339Nano), End: end.Format(time.RFC3339Nano)}
	planned, err := Window(t.Context(), source, "ch", q, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(planned.Messages) != 2 || planned.Messages[0].ID != "first" || planned.Messages[1].ID != "later" || len(planned.Limitations) != 0 {
		t.Fatalf("estimated material changed: %+v", planned)
	}
	source.err = errors.ErrUnavailable
	fallback, err := Window(t.Context(), source, "ch", q, 0)
	if err != nil || len(fallback.Messages) != 2 || len(fallback.Limitations) != 0 || len(fallback.PlanningLimitations) != 1 {
		t.Fatalf("estimate failure prevented complete serial read: %+v %v", fallback, err)
	}
}
