package mcp

import "github.com/vibeidle/morning/internal/base/uri"

// MessageResourceTemplate is the RFC 6570 URI template for Morning message resources.
const MessageResourceTemplate = uri.MessageResourceTemplate

// MessageRef holds the decoded Channel, session, and message identifiers of a message resource URI.
type MessageRef = uri.MessageRef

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
