package http

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
)

// EventsResp reports individual source event admissions.
type EventsResp struct {
	// Events contains events or processing results in request order.
	Events []EventResp `json:"events"`
}

// EventResp describes the admission result for a source event.
type EventResp struct {
	// Notification means admission for best-effort delivery for ordinary events; accepted for message.created means its reference committed, accepted for sync.delta means data and Seq committed, and rejected means the individual event failed validation.
	Notification string `json:"notification" enums:"accepted,no_subscribers,dropped,duplicate,conflict,rejected"`
	// Reason explains why an individual event was rejected; omitted for other outcomes.
	Reason string `json:"reason,omitempty"`
}

// EventsReq is the authenticated Channel event batch.
type EventsReq struct {
	// Events contains events or processing results in request order.
	Events []base.ChannelEvent `json:"events"`
}

type rawEventsReq struct {
	Events []jsontext.Value `json:"events"`
}

// EventsQuery optionally filters by one Channel; omission subscribes to global events.
type EventsQuery struct {
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `form:"channelID"`
}
