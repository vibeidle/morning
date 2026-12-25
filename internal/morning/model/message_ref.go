package model

import base "github.com/vibeidle/morning/internal/base/model"

// MessageRef retains the three-part Channel, session, and message identity of a source message in report material.
type MessageRef struct {
	// ChannelID identifies the source account.
	ChannelID base.ChannelID `json:"channelID"`
	// SessionID identifies the original source session.
	SessionID string `json:"sessionID"`
	// MessageID identifies the original source message.
	MessageID string `json:"messageID"`
}
