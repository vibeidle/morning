package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"time"
)

// MessageEstimateQuery selects a source-local range, aligned outward to the effective granularity.
type MessageEstimateQuery struct {
	// SessionID is the original session ID, scoped to the current Channel.
	SessionID string `json:"sessionID"`
	// SubsessionID selects a timeline; unsupported subsessions return not_found.
	SubsessionID string `json:"subsessionID,omitempty"`
	// Start accepts RFC3339 or a date at source-local midnight; omission starts at the earliest message.
	Start string `json:"start,omitempty"`
	// End is exclusive, accepts the same formats as Start, and defaults or clamps to now.
	End string `json:"end,omitempty"`
	// G is hour or day. If omitted, an hour-aligned range shorter than 24 hours uses hour; otherwise day. Omitted Start uses day.
	G string `json:"g,omitempty"`
}

// MessageEstimateCounts counts top-level messages with known times, without quoted or forwarded children.
type MessageEstimateCounts struct {
	// Messages counts each top-level message once.
	Messages int64 `json:"messages"`
	// TextBytes counts UTF-8 bytes of top-level text messages' own text, excluding quotes, media and transcripts.
	TextBytes int64 `json:"textBytes"`
	// Tokens estimates the same text as TextBytes; nil means unavailable, while zero is a known estimate.
	Tokens *int64 `json:"tokens,omitempty"`
	// Types maps standard top-level message types to positive counts summing to Messages.
	Types map[string]int64 `json:"types"`
}

// MessageEstimateItem contains a nonempty half-open bucket within the effective range.
type MessageEstimateItem struct {
	// Start is the inclusive bucket bound with the source-local offset.
	Start time.Time `json:"start"`
	// End is the exclusive bucket bound with the source-local offset.
	End time.Time `json:"end"`
	// Messages counts each top-level message once.
	Messages int64 `json:"messages"`
	// TextBytes counts UTF-8 bytes of top-level text messages' own text, excluding quotes, media and transcripts.
	TextBytes int64 `json:"textBytes"`
	// Tokens estimates the same text as TextBytes; nil means unavailable, while zero is a known estimate.
	Tokens *int64 `json:"tokens,omitempty"`
	// Types maps standard top-level message types to positive counts summing to Messages.
	Types map[string]int64 `json:"types"`
}

// MessageEstimate contains complete counts; unfinished statistics return a retryable unavailable error.
type MessageEstimate struct {
	// G is the effective granularity: hour (up to 366 days) or day (up to 3660 days).
	G string `json:"g"`
	// Start is the effective inclusive bound after defaulting and outward alignment.
	Start time.Time `json:"start"`
	// End is the effective exclusive bound after alignment and clamping, at most the end of the current hour.
	End time.Time `json:"end"`
	// Total is the sum of Items; tokens are optional when the source cannot estimate them.
	Total MessageEstimateCounts `json:"total"`
	// Items contains nonempty, nonoverlapping buckets in ascending Start order; empty buckets are omitted.
	Items []MessageEstimateItem `json:"items"`
}

func estimateOutputSchema() jsontext.Value {
	counts := map[string]any{
		"messages":  map[string]any{"type": "integer", "minimum": 0},
		"textBytes": map[string]any{"type": "integer", "minimum": 0},
		"tokens":    map[string]any{"type": "integer", "minimum": 0},
		"types":     map[string]any{"type": "object", "propertyNames": map[string]any{"enum": []string{"text", "image", "voice", "video", "file", "sticker", "link", "location", "contact", "forward", "mixed", "system", "recall", "other"}}, "additionalProperties": map[string]any{"type": "integer", "minimum": 1}},
	}
	boundary := map[string]any{"type": "string", "format": "date-time"}
	item := maps.Clone(counts)
	item["start"], item["end"] = boundary, boundary
	raw, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"g", "start", "end", "total", "items"},
		"properties": map[string]any{
			"g": map[string]any{"type": "string", "enum": []string{"hour", "day"}}, "start": boundary, "end": boundary,
			"total": map[string]any{"type": "object", "additionalProperties": false, "properties": counts, "required": []string{"messages", "textBytes", "types"}},
			"items": map[string]any{"type": "array", "maxItems": 366 * 24, "items": map[string]any{"type": "object", "additionalProperties": false, "properties": item, "required": []string{"start", "end", "messages", "textBytes", "types"}}},
		},
	})
	return raw
}
