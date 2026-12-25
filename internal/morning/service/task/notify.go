package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Publisher publishes only persisted facts; without injection, execution publishes no terminal events.
type Publisher interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// publishOutcomeUpdated emits admin-only in-memory event.outcome_updated notifications in chunks of at most 200 unique event IDs.
func (s *Service) publishOutcomeUpdated(ctx context.Context, eventIDs []string) {
	if s.publisher == nil || len(eventIDs) == 0 {
		return
	}
	unique := make([]string, 0, len(eventIDs))
	seen := make(map[string]struct{}, len(eventIDs))
	for _, eid := range eventIDs {
		if eid == "" {
			continue
		}
		if _, dup := seen[eid]; dup {
			continue
		}
		seen[eid] = struct{}{}
		unique = append(unique, eid)
	}
	if len(unique) == 0 {
		return
	}
	now := time.Now()
	for chunk := range slices.Chunk(unique, 200) {
		data, err := json.Marshal(struct {
			EventIDs []string `json:"eventIDs"`
		}{EventIDs: chunk})
		if err != nil {
			continue
		}
		if _, err := s.publisher.Publish(ctx, event.Event{
			Type: event.EventOutcomeUpdated,
			Time: now,
			Data: jsontext.Value(data),
		}); err != nil && ctx.Err() == nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("event.outcome_updated publish failed")
		}
	}
}

// publishFinished publishes run.finished after terminal state persists; publication failure only logs without changing that state.
func (s *Service) publishFinished(ctx context.Context, run execution.Run, cfg model.RunConfig) {
	if s.publisher == nil {
		return
	}
	payload := model.RunFinished{RunID: run.ID, AutomationID: run.AutomationID, BotID: cfg.BotID, Status: run.Status, Origin: cfg.Origin}
	if cfg.Origin.ChannelID != "" && cfg.Origin.SessionID != "" {
		payload.SessionRef = &model.SessionRef{ChannelID: cfg.Origin.ChannelID, SessionID: cfg.Origin.SessionID}
	}
	data, err := json.Marshal(payload, base.LocalTimes)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(run.ID)), err).Msg("Run completion event encoding failed")
		return
	}
	if _, err := s.publisher.Publish(ctx, event.Event{Type: event.RunFinished, Time: run.FinishedAt, Data: jsontext.Value(data)}); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(run.ID)), err).Msg("Run completion event publish failed")
	}
}

// notify publishes terminal events without rereading Automation or changing Run results or terminal state.
func (s *Service) notify(ctx context.Context, run execution.Run) error {
	cfg, err := run.Config.Decode[model.RunConfig]()
	if err != nil {
		return err
	}
	s.publishFinished(ctx, run, cfg)
	return nil
}
