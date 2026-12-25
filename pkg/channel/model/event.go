package model

import (
	"encoding/json/jsontext"
	"time"
)

// Event is the transport specification for source reports, maintained separately from server events and database messages.
type Event struct {
	// ChannelType identifies the source adapter type.
	ChannelType string `json:"channelType"`
	// AccountID is the adapter account instance key, matching the registered identity.
	AccountID string `json:"accountID"`
	// Type determines the source event format of Data.
	Type string `json:"type"`
	// Time is the known source timestamp, omitted when unknown.
	Time *time.Time `json:"time,omitzero"`
	// Data is the event's JSON object without server ownership fields.
	Data jsontext.Value `json:"data"`
}

// EventsReq submits related source facts in one batch.
type EventsReq struct {
	// Events contains 1 to 200 source facts in this submission.
	Events []Event `json:"events"`
}

// EventResult reports delivery (ordinary events) or commit (sync.delta).
type EventResult struct {
	// Notification is accepted/no_subscribers/dropped, or duplicate/conflict/rejected.
	Notification string `json:"notification"`
	// Reason explains why an individual event was rejected; omitted for other outcomes.
	Reason string `json:"reason,omitempty"`
}

// MessageRemoved identifies one removed message, without a full snapshot.
type MessageRemoved struct {
	// SessionID is the parent session.
	SessionID string `json:"sessionID"`
	// ID is the removed message key within that session.
	ID string `json:"id"`
}
