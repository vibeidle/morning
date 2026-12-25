package channelclient

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// EstimateMessages calls message.estimate without interpreting source-local dates in morning's timezone.
func (c *Client) EstimateMessages(ctx context.Context, request MessageEstimateQuery) (MessageEstimate, error) {
	if !base.ValidKey(request.SessionID) || request.SubsessionID != "" && !base.ValidKey(request.SubsessionID) {
		return MessageEstimate{}, errors.ErrInvalidArgument
	}
	if request.G != "" && request.G != "hour" && request.G != "day" {
		return MessageEstimate{}, errors.ErrInvalidArgument.New("g must be hour or day")
	}
	var absolute [2]time.Time
	for i, raw := range []string{request.Start, request.End} {
		if raw == "" {
			continue
		}
		value, err := time.Parse(time.RFC3339Nano, raw)
		if err == nil {
			absolute[i] = value
			continue
		}
		if _, err := time.Parse(time.DateOnly, raw); err != nil {
			return MessageEstimate{}, errors.ErrInvalidArgument.New("Invalid estimate time bound.")
		}
	}
	if !absolute[0].IsZero() && !absolute[1].IsZero() && !absolute[0].Before(absolute[1]) {
		return MessageEstimate{}, errors.ErrInvalidArgument.New("Estimate start must precede end.")
	}
	raw, err := c.standard[jsontext.Value](ctx, ToolMessageEstimate, request)
	if err != nil {
		return MessageEstimate{}, err
	}
	fields, err := estimateFields(raw, "g", "start", "end", "total", "items")
	if err != nil {
		return MessageEstimate{}, err
	}
	if _, err := estimateFields(fields["total"], "messages", "textBytes", "types"); err != nil {
		return MessageEstimate{}, err
	}
	var items []jsontext.Value
	if json.Unmarshal(fields["items"], &items) != nil {
		return MessageEstimate{}, errors.ErrUpstream.New("Invalid Channel estimate items.")
	}
	for _, item := range items {
		if _, err := estimateFields(item, "start", "end", "messages", "textBytes", "types"); err != nil {
			return MessageEstimate{}, err
		}
	}
	var result MessageEstimate
	if json.Unmarshal(raw, &result) != nil {
		return MessageEstimate{}, errors.ErrUpstream.New("Invalid Channel estimate result.")
	}
	return result, validateEstimate(result)
}

// estimateFields checks the wire object before typed decoding can turn omissions into valid zero counts.
func estimateFields(raw jsontext.Value, required ...string) (map[string]jsontext.Value, error) {
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil {
		return nil, errors.ErrUpstream.New("Invalid Channel estimate object.")
	}
	for _, name := range required {
		if value := fields[name]; len(value) == 0 || value.Kind() == 'n' {
			return nil, errors.ErrUpstream.New("Channel estimate is missing a required field.")
		}
	}
	return fields, nil
}

// validateEstimate compares buckets with the source's effective range, which may extend beyond the requested bounds.
func validateEstimate(result MessageEstimate) error {
	limit := 3660
	switch result.G {
	case "hour":
		limit = 366 * 24
	case "day":
	default:
		return errors.ErrUpstream.New("Channel returned an invalid estimate granularity.")
	}
	if result.Start.IsZero() || result.End.IsZero() || !result.Start.Before(result.End) || len(result.Items) > limit {
		return errors.ErrUpstream.New("Channel returned an invalid estimate range or item count.")
	}
	if err := validateEstimateCounts(result.Total); err != nil {
		return err
	}
	remaining := result.Total
	remaining.Types = maps.Clone(result.Total.Types)
	if remaining.Tokens != nil {
		remaining.Tokens = new(*remaining.Tokens)
	}
	for index, item := range result.Items {
		if item.Start.IsZero() || item.End.IsZero() || !item.Start.Before(item.End) || item.Start.Before(result.Start) || item.End.After(result.End) {
			return errors.ErrUpstream.New("Channel returned an estimate bucket outside its effective range.")
		}
		if index > 0 && item.Start.Before(result.Items[index-1].End) {
			return errors.ErrUpstream.New("Channel returned overlapping or unordered estimate buckets.")
		}
		if err := validateEstimateCounts(MessageEstimateCounts{Messages: item.Messages, TextBytes: item.TextBytes, Tokens: item.Tokens, Types: item.Types}); err != nil {
			return err
		}
		if item.Messages == 0 || item.Messages > remaining.Messages || item.TextBytes > remaining.TextBytes {
			return errors.ErrUpstream.New("Channel returned an empty bucket or inconsistent estimate total.")
		}
		remaining.Messages -= item.Messages
		remaining.TextBytes -= item.TextBytes
		for kind, count := range item.Types {
			if count > remaining.Types[kind] {
				return errors.ErrUpstream.New("Channel returned inconsistent estimate type totals.")
			}
			remaining.Types[kind] -= count
		}
		if remaining.Tokens != nil {
			if item.Tokens == nil || *item.Tokens > *remaining.Tokens {
				return errors.ErrUpstream.New("Channel returned inconsistent estimate token totals.")
			}
			*remaining.Tokens -= *item.Tokens
		}
	}
	if remaining.Messages != 0 || remaining.TextBytes != 0 || remaining.Tokens != nil && *remaining.Tokens != 0 {
		return errors.ErrUpstream.New("Channel returned an estimate total differing from its items.")
	}
	return nil
}

func validateEstimateCounts(counts MessageEstimateCounts) error {
	if counts.Messages < 0 || counts.TextBytes < 0 || counts.Tokens != nil && *counts.Tokens < 0 || counts.Types == nil {
		return errors.ErrUpstream.New("Channel returned invalid estimate counts.")
	}
	remaining := counts.Messages
	for kind, count := range counts.Types {
		if base.ValidateContent(kind, "", nil, nil) != nil || count <= 0 || count > remaining {
			return errors.ErrUpstream.New("Channel returned invalid estimate type counts.")
		}
		remaining -= count
	}
	if remaining != 0 {
		return errors.ErrUpstream.New("Channel returned estimate types that do not sum to messages.")
	}
	return nil
}
