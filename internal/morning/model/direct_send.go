package model

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
)

// DirectSend contains arguments for a message.send call that bypasses the outbox.
type DirectSend struct {
	// CancelWithCaller keeps runtime host calls within their outer cancellation boundary.
	CancelWithCaller bool

	// CallID is the call log primary key; the Channel service generates it when empty.
	CallID base.ToolCallID
	// ChannelID is the trusted source identity.
	ChannelID base.ChannelID
	// SessionID is the source session ID.
	SessionID string
	// SubsessionID replies in an existing subsession; it is mutually exclusive with AnchorMessageID.
	SubsessionID string
	// AnchorMessageID starts a subsession anchored to this message or replies in its subsession.
	AnchorMessageID string
	// Contents contains content blocks to send in order.
	Contents []OutboxContentItem
	// Options is a JSON object of source send options.
	Options jsontext.Value
	// Stream requests frame-by-frame forwarding of the message.send SSE result.
	Stream bool
	// CallerKind is the category used to attribute the call log.
	CallerKind string
	// CallerID is the caller identity without credentials.
	CallerID string
}
