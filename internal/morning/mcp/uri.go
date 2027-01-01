// Package mcp serves Morning's stateless Streamable HTTP MCP endpoint (/mcp and /mcp?tools=on-demand).
package mcp

import (
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/pkg/errors"
)

// MessageResourceTemplate is the RFC 6570 URI template for Morning message resources.
const MessageResourceTemplate = uri.MessageResourceTemplate

// MessageRef holds the decoded Channel, session, and message identifiers of a message resource URI.
type MessageRef = uri.MessageRef

// ErrInvalidURI indicates a malformed, relative, traversal, or unsupported MCP resource URI.
var ErrInvalidURI = errors.Define(
	"morningmcp.invalid_uri",
	errors.InvalidArgument,
	"Invalid Morning resource URI",
	"Use morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} with each opaque ID percent-encoded.",
)

// FormatMessageURI builds the canonical morning:// message URI with each component RFC 6570 percent-encoded.
func FormatMessageURI(channelID, sessionID, messageID string) string {
	return uri.FormatMessageURI(channelID, sessionID, messageID)
}

// ParseMessageURI strictly validates a morning://channels/<id>/sessions/<sid>/messages/<mid> URI.
func ParseMessageURI(raw string) (MessageRef, error) {
	ref, err := uri.ParseMessageURI(raw)
	if err != nil {
		return MessageRef{}, ErrInvalidURI.New(err.Error())
	}
	return ref, nil
}
