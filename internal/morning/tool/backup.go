package tool

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// Backups provides the Channel backup operations actually used by management Chat.
type Backups interface {
	UpdateChannel(context.Context, base.ChannelID, model.ChannelChanges) (model.Channel, error)
	DeleteMessageBackup(context.Context, base.ChannelID) error
	MessageBackupProgress(context.Context, base.ChannelID) (model.MessageBackup, error)
}
