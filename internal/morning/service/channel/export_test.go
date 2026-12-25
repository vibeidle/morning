package channel

import (
	"context"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

func (s *Service) SetSearchSourceTimeoutForTest(d time.Duration) {
	s.searchSourceTimeout = d
}

func (s *Service) SeedBackupEventForTest(ctx context.Context, chID base.ChannelID, row model.Message) error {
	e, release, err := s.backups.read(ctx, chID)
	if err != nil {
		return err
	}
	defer release()
	return db.SaveBackupEvent(ctx, e.handle, row, false)
}

func (s *Service) InvalidateIdentityStatsForTest(channelID base.ChannelID, sessionID, groupID, contactID, senderID string) {
	s.identityStats.Invalidate(channelID, sessionID, groupID, contactID, senderID)
}

func EncodeSearchCursorForTest(chID base.ChannelID, mode, dir, token string) string {
	return encodeSearchCursor(federatedSearchCursor{
		Version:   1,
		ChannelID: chID,
		Mode:      mode,
		Direction: dir,
		Token:     token,
	})
}
