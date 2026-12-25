package tool

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// SubmessageChannels supplies the same source read authority as parent messages.
type SubmessageChannels interface {
	Channels
	ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error)
}
