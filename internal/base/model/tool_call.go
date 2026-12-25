package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// ToolCallID is a UUIDv7 identity for a downstream tool call.
type ToolCallID string

// NewToolCallID allocates a new call identity.
func NewToolCallID() ToolCallID { return ToolCallID(id.NewTypeID("call")) }

// Validate checks the call prefix and canonical UUIDv7 encoding.
func (value ToolCallID) Validate() error {
	if !id.ValidTypeID(string(value), "call") {
		return errors.ErrInvalidArgument.New("Invalid tool call ID.")
	}
	return nil
}

// ErrToolNotFound distinguishes an unknown tool name from a missing resource inside a tool.
var ErrToolNotFound = errors.Define("channel.tool_not_found", errors.NotFound, "Tool not found", "List the channel tools and use a declared name.")

// ErrChannelOffline indicates the target Channel is not currently connected.
var ErrChannelOffline = errors.Define("channel.offline", errors.Unavailable, "Channel is offline.", "Reconnect the Channel and retry.")
