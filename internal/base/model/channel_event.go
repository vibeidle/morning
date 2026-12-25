package model

import (
	"encoding/json/jsontext"
	"time"
)

// ChannelEvent is reported proactively by the source; Data is the named data for Type, without the server's channelID.
type ChannelEvent struct {
	// ChannelType is the source platform type; together with AccountID it identifies the account.
	ChannelType string `json:"channelType"`

	// AccountID is the source account ID, not a morning resource ID.
	AccountID string `json:"accountID"`

	// Type is the event name and determines how Data is parsed and handled.
	Type string `json:"type" binding:"required"`

	// Time is when the event occurred at the source; omitted if unknown, never replaced with the receipt time.
	Time *time.Time `json:"time,omitzero"`

	// Data is the event payload for Type, parsed after routing by type.
	Data jsontext.Value `json:"data" swaggertype:"object"`
}
