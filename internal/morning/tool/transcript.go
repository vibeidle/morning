package tool

import (
	"context"
	"encoding/json/v2"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/pkg/errors"
)

type transcriptSource struct {
	accounts Accounts
	channels SubmessageChannels
}

func (s transcriptSource) selected(ctx context.Context, channel base.ChannelID, session string, ids []string) (transcript.Material, error) {
	var material transcript.Material
	if err := s.check(ctx, channel, session); err != nil {
		return material, err
	}
	total := 0
	for _, id := range ids {
		message, err := s.channels.GetMessage(ctx, channel, session, id)
		if err != nil {
			return material, err
		}
		if message.ID != id || message.ChannelID != channel || message.SessionID != session || message.FromBackup {
			return material, errors.ErrUnavailable.New("Frozen message is unavailable from the selected source")
		}
		projected, limitations, err := transcript.Read(ctx, s, message, false)
		if err != nil {
			return material, err
		}
		encoded, err := json.Marshal(projected)
		if err != nil {
			return material, err
		}
		total += len(encoded)
		if total > 4<<20 {
			return material, errors.ErrResourceExhausted.New("Transcript exceeds the material budget")
		}
		material.Messages = append(material.Messages, projected)
		for _, limitation := range limitations {
			if !slices.Contains(material.Limitations, limitation) {
				material.Limitations = append(material.Limitations, limitation)
			}
		}
	}
	return material, nil
}

func (s transcriptSource) check(ctx context.Context, channel base.ChannelID, session string) error {
	a, err := authorize(ctx, s.accounts, false)
	if err != nil {
		return err
	}
	return a.readSession(ctx, s.channels, model.SessionRef{ChannelID: channel, SessionID: session})
}
func (s transcriptSource) ListMessages(ctx context.Context, channel base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if err := s.check(ctx, channel, q.SessionID); err != nil {
		return model.MessagePage{}, err
	}
	return s.channels.ListMessages(ctx, channel, q)
}
func (s transcriptSource) ListSubmessages(ctx context.Context, channel base.ChannelID, q model.SubmessageQuery) (model.SubmessagePage, error) {
	if err := s.check(ctx, channel, q.SessionID); err != nil {
		return model.SubmessagePage{}, err
	}
	return s.channels.ListSubmessages(ctx, channel, q)
}

func (s transcriptSource) DeclaresEstimate(ctx context.Context, channel base.ChannelID) bool {
	source, ok := s.channels.(transcript.EstimateSource)
	return ok && source.DeclaresEstimate(ctx, channel)
}
func (s transcriptSource) EstimateMessages(ctx context.Context, channel base.ChannelID, q model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	if err := s.check(ctx, channel, q.SessionID); err != nil {
		return model.MessageEstimate{}, false, err
	}
	source, ok := s.channels.(transcript.EstimateSource)
	if !ok {
		return model.MessageEstimate{}, false, nil
	}
	return source.EstimateMessages(ctx, channel, q)
}

// probeTranscript reports freshness without turning an unavailable source into a failure to read stored workspace data.
func probeTranscript(ctx context.Context, source transcriptSource, channel base.ChannelID, session string) (any, error) {
	type latest struct {
		ID   string    `json:"id"`
		Time time.Time `json:"time"`
	}
	out := struct {
		Status      string   `json:"status"`
		Latest      *latest  `json:"latest,omitempty"`
		Limitations []string `json:"limitations"`
	}{Status: "unreadable", Limitations: []string{}}
	page, err := source.ListMessages(ctx, channel, model.MessageQuery{SessionID: session, Before: "END", Limit: 1})
	if err != nil {
		if ctx.Err() != nil || errors.Describe(err).Kind == errors.Unauthenticated || errors.Describe(err).Kind == errors.InvalidArgument {
			return nil, err
		}
		out.Limitations = append(out.Limitations, "Latest source state is unknown or unavailable")
		return out, nil
	}
	if page.FromBackup {
		out.Limitations = append(out.Limitations, "Latest source state is unknown from an offline backup")
		return out, nil
	}
	for _, message := range page.Items {
		if message.ChannelID != channel || message.SessionID != session || message.Time.IsZero() {
			out.Limitations = append(out.Limitations, "Latest source identity or time is unknown")
			return out, nil
		}
		out.Latest = &latest{ID: message.ID, Time: message.Time}
	}
	out.Status = "read"
	return out, nil
}
