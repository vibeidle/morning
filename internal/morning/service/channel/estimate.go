package channel

import (
	"context"
	"net/url"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// EstimateMessages reads source bucket estimates solely to help callers plan parallel reads.
// declared=false means the source does not declare message.estimate (including the built-in morning Channel and unknown declarations); callers keep serial reads.
// When declared but offline or failing, declared=true accompanies an error so callers can fall back and record the limitation.
func (s *Service) EstimateMessages(ctx context.Context, id base.ChannelID, q model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	if !s.declares(id, channelclient.ToolMessageEstimate) {
		return model.MessageEstimate{}, false, nil
	}
	client, err := s.source(ctx, id)
	if err != nil {
		return model.MessageEstimate{}, true, err
	}
	value, err := client.EstimateMessages(ctx, channelclient.MessageEstimateQuery{SessionID: q.SessionID, SubsessionID: q.SubsessionID, Start: q.Start, End: q.End, G: q.G})
	if err != nil {
		return model.MessageEstimate{}, true, err
	}
	items := make([]model.MessageEstimateItem, len(value.Items))
	for index, item := range value.Items {
		items[index] = model.MessageEstimateItem{Start: item.Start, End: item.End, Messages: item.Messages, TextBytes: item.TextBytes, Types: item.Types, Tokens: item.Tokens}
	}
	return model.MessageEstimate{G: value.G, Start: value.Start, End: value.End, Total: model.MessageEstimateCounts{Messages: value.Total.Messages, TextBytes: value.Total.TextBytes, Tokens: value.Total.Tokens, Types: value.Total.Types}, Items: items}, true, nil
}

// EstimateSessionMessages resolves bucket estimates for UI calendars, trying online message.estimate first, then local backup.db, and returning an undeclared empty result when neither exists.
func (s *Service) EstimateSessionMessages(ctx context.Context, id base.ChannelID, q model.MessageEstimateQuery) (model.MessageEstimateResult, error) {
	if err := validateEstimateQuery(q); err != nil {
		return model.MessageEstimateResult{}, err
	}
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.MessageEstimateResult{}, err
	} else if remote {
		return s.remoteEstimateMessages(ctx, id, q)
	}
	if value, declared, err := s.EstimateMessages(ctx, id, q); declared {
		if err == nil {
			return model.MessageEstimateResult{Declared: true, Estimate: value}, nil
		}
		if !offlineSourceError(err) {
			return model.MessageEstimateResult{}, err
		}
	}
	if s.backups != nil {
		e, release, err := s.backups.read(ctx, id)
		if err == nil {
			defer release()
			value, err := db.New(e.handle).StoredMessageEstimate(ctx, id, q)
			if err != nil {
				return model.MessageEstimateResult{}, err
			}
			return model.MessageEstimateResult{FromBackup: true, Estimate: value}, nil
		}
		if !errors.Is(err, errors.ErrNotFound) {
			return model.MessageEstimateResult{}, err
		}
	}
	return model.MessageEstimateResult{Estimate: model.MessageEstimate{Items: []model.MessageEstimateItem{}}}, nil
}

func validateEstimateQuery(q model.MessageEstimateQuery) error {
	if !base.ValidKey(q.SessionID) || q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) {
		return errors.ErrInvalidArgument
	}
	if q.G != "" && q.G != "hour" && q.G != "day" {
		return errors.ErrInvalidArgument.New("g must be hour or day.")
	}
	var parsed [2]time.Time
	var has [2]bool
	for i, raw := range []string{q.Start, q.End} {
		if raw == "" {
			continue
		}
		if v, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			parsed[i], has[i] = v, true
			continue
		}
		if v, err := time.ParseInLocation(time.DateOnly, raw, time.Local); err == nil {
			parsed[i], has[i] = v, true
			continue
		}
		return errors.ErrInvalidArgument.New("Invalid estimate time bound.")
	}
	if has[0] && has[1] && !parsed[0].Before(parsed[1]) {
		return errors.ErrInvalidArgument.New("Estimate start must precede end.")
	}
	return nil
}

func (s *Service) remoteEstimateMessages(ctx context.Context, id base.ChannelID, q model.MessageEstimateQuery) (model.MessageEstimateResult, error) {
	query := url.Values{}
	for k, v := range map[string]string{"subsessionID": q.SubsessionID, "start": q.Start, "end": q.End, "g": q.G} {
		if v != "" {
			query.Set(k, v)
		}
	}
	var payload struct {
		Declared   bool      `json:"declared"`
		FromBackup bool      `json:"fromBackup"`
		G          string    `json:"g"`
		Start      time.Time `json:"start"`
		End        time.Time `json:"end"`
		Total      *struct {
			Messages  int64            `json:"messages"`
			TextBytes int64            `json:"textBytes"`
			Tokens    *int64           `json:"tokens"`
			Types     map[string]int64 `json:"types"`
		} `json:"total"`
		Items []struct {
			Start     time.Time        `json:"start"`
			End       time.Time        `json:"end"`
			Messages  int64            `json:"messages"`
			TextBytes int64            `json:"textBytes"`
			Tokens    *int64           `json:"tokens"`
			Types     map[string]int64 `json:"types"`
		} `json:"items"`
	}
	var backup bool
	if err := s.remoteSourceJSON(ctx, id, remotePath(id, "sessions", q.SessionID, "messages", "estimate"), query, &payload, &backup); err != nil {
		if offlineSourceError(err) {
			return model.MessageEstimateResult{Estimate: model.MessageEstimate{Items: []model.MessageEstimateItem{}}}, nil
		}
		return model.MessageEstimateResult{}, err
	}
	items := make([]model.MessageEstimateItem, len(payload.Items))
	for i, item := range payload.Items {
		items[i] = model.MessageEstimateItem{Start: item.Start, End: item.End, Messages: item.Messages, TextBytes: item.TextBytes, Tokens: item.Tokens, Types: item.Types}
	}
	var total model.MessageEstimateCounts
	if payload.Total != nil {
		total = model.MessageEstimateCounts{Messages: payload.Total.Messages, TextBytes: payload.Total.TextBytes, Tokens: payload.Total.Tokens, Types: payload.Total.Types}
	}
	return model.MessageEstimateResult{
		Declared:   payload.Declared,
		FromBackup: payload.FromBackup || backup,
		Estimate: model.MessageEstimate{
			G:     payload.G,
			Start: payload.Start,
			End:   payload.End,
			Total: total,
			Items: items,
		},
	}, nil
}

// DeclaresEstimate reports whether the source declares message.estimate; unknown or invalid caches and built-in Channels return false.
func (s *Service) DeclaresEstimate(_ context.Context, id base.ChannelID) bool {
	return s.declares(id, channelclient.ToolMessageEstimate)
}
