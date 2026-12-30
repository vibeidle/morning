package http

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// AnalyzeSummarizeReq starts a one-off agent-backed analysis summary Run for one session.
type AnalyzeSummarizeReq struct {
	// ChannelID identifies the target Channel.
	ChannelID string `json:"channelID" binding:"required"`
	// SessionID identifies the target session within the Channel.
	SessionID string `json:"sessionID" binding:"required"`
	// Start is the optional inclusive ISO start timestamp or YYYY-MM-DD date; defaults to end minus 7 days.
	Start string `json:"start,omitempty"`
	// End is the optional inclusive ISO end timestamp or YYYY-MM-DD date; defaults to now.
	End string `json:"end,omitempty"`
	// Focus supplies optional additional instructions or areas to emphasize.
	Focus string `json:"focus,omitempty"`
	// Model selects an optional logical model ID; empty uses the instance default.
	Model string `json:"model,omitempty"`
	// Language selects an optional BCP-47 locale or output language (e.g. zh-Hans, en); defaults to app/request language.
	Language string `json:"language,omitempty"`
}

func (r AnalyzeSummarizeReq) input() model.AnalyzeSummarizeInput {
	return model.AnalyzeSummarizeInput{
		ChannelID: base.ChannelID(r.ChannelID),
		SessionID: r.SessionID,
		Start:     r.Start,
		End:       r.End,
		Focus:     r.Focus,
		Model:     r.Model,
		Language:  r.Language,
	}
}
