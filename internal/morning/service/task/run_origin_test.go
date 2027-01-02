package task

import (
	"context"
	"encoding/json/v2"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// fixedResources supplies only model snapshots needed for freezing, without external providers.
type fixedResources struct{ model llm.ResolvedModel }

func (fixedResources) Models(context.Context) (llm.ModelsConfig, error) {
	return llm.ModelsConfig{}, nil
}

func (r fixedResources) SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error) {
	return r.model, nil
}

func (fixedResources) ResolveSkills(context.Context, []base.SkillID) (string, error) { return "", nil }

func (fixedResources) ResolveTool(context.Context, base.ToolID) (tool.ResolvedTool, error) {
	return tool.ResolvedTool{}, errors.ErrNotFound
}

// emptyChannels returns empty source pages so admission tests never contact real Channels.
type emptyChannels struct{}

func (emptyChannels) GetMessage(context.Context, base.ChannelID, string, string) (model.Message, error) {
	return model.Message{}, errors.ErrNotFound
}

func (emptyChannels) GetSessionReadOnly(context.Context, base.ChannelID, string) (model.Session, bool, error) {
	return model.Session{}, false, nil
}

func (emptyChannels) ListSessions(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error) {
	return model.SessionPage{}, nil
}

func (emptyChannels) ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

func (emptyChannels) Tools(context.Context, base.ChannelID) ([]model.ChannelTool, bool, string, error) {
	return nil, false, "", nil
}

// recordingPublisher records published events as an event Hub.
type recordingPublisher struct {
	mu       sync.Mutex
	events   []event.Event
	recorded chan event.Event
	fail     error
}

func (p *recordingPublisher) Publish(_ context.Context, value event.Event) (event.PublishResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return "", p.fail
	}
	p.events = append(p.events, value)
	select {
	case p.recorded <- value:
	default:
	}
	return event.Accepted, nil
}

func (p *recordingPublisher) published() []event.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]event.Event(nil), p.events...)
}

func TestStartOriginSource(t *testing.T) {
	t.Parallel()
	row := model.Automation{Subject: auth.LocalAdmin}
	chat := model.RunOrigin{Kind: model.RunOriginChat, ChannelID: base.NewChannelID(), SessionID: "chat-room"}
	for _, tc := range []struct {
		name      string
		ctx       context.Context
		scheduled bool
		want      model.RunOrigin
	}{
		{name: "declared chat origin", ctx: model.WithRunOrigin(t.Context(), chat), want: chat},
		{name: "api", ctx: t.Context(), want: model.RunOrigin{Kind: model.RunOriginAPI, Subject: row.Subject}},
		{name: "schedule", ctx: t.Context(), scheduled: true, want: model.RunOrigin{Kind: model.RunOriginSchedule, Subject: row.Subject}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := startOrigin(tc.ctx, row, tc.scheduled); got != tc.want {
				t.Fatalf("origin = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestNotifyPublishesFinished checks: Terminal events retain origin and resource ownership; publication failure does not alter the Run's terminal state.
func TestNotifyPublishesFinished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	publisher := &recordingPublisher{}
	service := &Service{publisher: publisher}
	origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: auth.LocalAdmin, ChannelID: base.NewChannelID(), SessionID: "chat-room", AgentSessionID: "agent-session"}
	for _, tc := range []struct {
		status     string
		wantEvents int
	}{
		{status: "succeeded", wantEvents: 1},
		{status: "failed", wantEvents: 2},
	} {
		cfg := model.RunConfig{Name: "origin", Subject: origin.Subject, Origin: origin}
		frozen, err := sqltype.EncodeJSON(cfg)
		if err != nil {
			t.Fatal(err)
		}
		run := execution.Run{ID: base.NewRunID(), AutomationID: "task", Status: tc.status, Error: "", Config: frozen, FinishedAt: time.Now().UTC()}
		if err := service.notify(ctx, run); err != nil {
			t.Fatalf("%s notify failed: %v", tc.status, err)
		}
		events := publisher.published()
		if len(events) != tc.wantEvents {
			t.Fatalf("%s published %d events, want %d", tc.status, len(events), tc.wantEvents)
		}
		latest := events[len(events)-1]
		var payload model.RunFinished
		if err := json.Unmarshal(latest.Data, &payload); err != nil {
			t.Fatal(err)
		}
		wantRef := model.SessionRef{ChannelID: origin.ChannelID, SessionID: origin.SessionID}
		if latest.Type != event.RunFinished || latest.ChannelID != "" || payload.RunID != run.ID || payload.AutomationID != run.AutomationID || payload.Status != run.Status || payload.Origin != origin || payload.SessionRef == nil || *payload.SessionRef != wantRef {
			t.Fatalf("%s terminal event = %+v %s", tc.status, latest, latest.Data)
		}
		if !latest.Time.Equal(run.FinishedAt) {
			t.Fatalf("%s terminal time = %v, want %v", tc.status, latest.Time, run.FinishedAt)
		}
	}

	failing := &Service{publisher: &recordingPublisher{fail: errors.ErrUnavailable}}
	cfg := model.RunConfig{Name: "origin", Origin: origin}
	frozen, err := sqltype.EncodeJSON(cfg)
	if err != nil {
		t.Fatal(err)
	}
	run := execution.Run{ID: base.NewRunID(), AutomationID: "task", Status: "succeeded", Config: frozen, FinishedAt: time.Now().UTC()}
	if err := failing.notify(ctx, run); err != nil {
		t.Fatalf("publish failure blocked notification: %v", err)
	}
}
