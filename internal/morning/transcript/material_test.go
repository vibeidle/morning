package transcript

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type timeline struct {
	messages []model.Message
	backup   bool
	failure  error
}

func (s timeline) ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
	return model.SubmessagePage{}, nil
}
func (s timeline) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if s.failure != nil {
		return model.MessagePage{}, s.failure
	}
	values := append([]model.Message{}, s.messages...)
	if q.Before == "END" && len(values) > q.Limit {
		values = values[len(values)-q.Limit:]
	}
	return model.MessagePage{Items: values, FromBackup: s.backup}, nil
}
func TestWindowBoundariesAndLast50(t *testing.T) {
	start := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	messages := []model.Message{}
	for i := range 60 {
		messages = append(messages, model.Message{ID: fmt.Sprintf("m-%02d", i), ChannelID: "ch", SessionID: "room", Time: start.Add(time.Duration(i) * time.Second), Content: fmt.Sprintf("message %d", i)})
	}
	got, err := Window(t.Context(), timeline{messages: messages}, "ch", model.MessageQuery{SessionID: "room", End: start.Add(time.Minute).Format(time.RFC3339Nano)}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 50 || got.Messages[0].ID != "m-10" || got.Messages[49].ID != "m-59" {
		t.Fatalf("last50 changed source order: %+v", got.Messages)
	}
	got, err = Window(t.Context(), timeline{messages: messages}, "ch", model.MessageQuery{SessionID: "room", Start: start.Add(10 * time.Second).Format(time.RFC3339Nano), End: start.Add(20 * time.Second).Format(time.RFC3339Nano)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 10 || got.Messages[0].ID != "m-10" || got.Messages[9].ID != "m-19" {
		t.Fatalf("half-open range: %+v", got.Messages)
	}
}
func TestUnreadableIsDifferentFromEmptyMaterial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := model.MessageQuery{SessionID: "room", Start: "2026-10-01T09:00:00Z", End: "2026-10-01T10:00:00Z"}
		empty, err := Window(t.Context(), timeline{}, "ch", q, 0)
		if err != nil || len(empty.Messages) != 0 {
			t.Fatal(empty, err)
		}
		for _, source := range []timeline{{backup: true}, {failure: errors.ErrUnavailable}} {
			if _, err := Window(t.Context(), source, "ch", q, 0); err == nil {
				t.Fatal("unreadable source reported as empty successful read")
			}
		}
	})
}

func TestWindowUsesMessagePrecision(t *testing.T) {
	boundary := time.Date(2026, 10, 1, 9, 0, 0, 123456000, time.UTC)
	source := timeline{messages: []model.Message{
		{ID: "before", ChannelID: "ch", SessionID: "room", Time: boundary.Add(-time.Microsecond)},
		{ID: "at", ChannelID: "ch", SessionID: "room", Time: boundary},
	}}
	for _, recent := range []int{0, 20} {
		q := model.MessageQuery{SessionID: "room", End: boundary.Add(900 * time.Nanosecond).Format(time.RFC3339Nano)}
		if recent == 0 {
			q.Start = boundary.Add(-time.Microsecond + 100*time.Nanosecond).Format(time.RFC3339Nano)
		}
		got, err := Window(t.Context(), source, "ch", q, recent)
		if err != nil || len(got.Messages) != 1 || got.Messages[0].ID != "before" {
			t.Fatalf("recent=%d: microsecond half-open boundary: %+v, %v", recent, got.Messages, err)
		}
	}
}

func TestWindowRejectsRecentWithStartClearError(t *testing.T) {
	q := model.MessageQuery{SessionID: "room", Start: "2026-10-01T09:00:00Z", End: "2026-10-01T10:00:00Z"}
	_, err := Window(t.Context(), timeline{}, "ch", q, 20)
	if err == nil || !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument when combining recent with start/end, got %v", err)
	}
	if !strings.Contains(err.Error(), "recent cannot be combined with start/end; use limit with start/end or recent alone") {
		t.Fatalf("unexpected error message: %v", err)
	}
}
