package db

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// CreateSession saves a session in the Channel backup store.
func (s *Store) CreateSession(ctx context.Context, row model.Session) error {
	return SaveBackupSession(ctx, s.handle, row, time.Time{})
}

// Session reads a saved session.
func (s *Store) Session(ctx context.Context, channelID base.ChannelID, id string) (model.Session, error) {
	row, err := gorm.G[model.Session](s.handle.Read()).Where("channel_id = ? AND id = ?", channelID, id).First(ctx)
	return row, lookupError(err)
}

// Sessions paginates by descending latest-message time and ascending session ID, decoding this resource's own bidirectional cursor.
func (s *Store) Sessions(ctx context.Context, channelID base.ChannelID, after, before string, limit int) (model.SessionPage, error) {
	query := s.handle.Read().WithContext(ctx).Where("channel_id = ?", channelID)
	decode := func(token string) (string, error) {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		var v []string
		if err != nil || json.Unmarshal(raw, &v) != nil || len(v) != 3 || v[0] != "1" || v[1] != string(channelID) || !model.ValidDirectoryPosition(v[2]) {
			return "", errors.ErrInvalidArgument
		}
		return v[2], nil
	}
	encode := func(id string) string {
		if id == "" {
			return ""
		}
		raw, _ := json.Marshal([3]string{"1", string(channelID), id})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	items, pagination, err := readSessionListPage(query, after, before, limit, decode, encode, func(row model.Session) timeIDCursor {
		return timeIDCursor{Time: row.LastMessageTime, ID: row.ID}
	})
	return model.SessionPage{Items: items, Pagination: pagination}, err
}

// Message reads an archived Channel message from its backup store.
func (s *Store) Message(ctx context.Context, channelID base.ChannelID, sessionID, id string) (model.Message, error) {
	row, err := gorm.G[model.Message](s.handle.Read()).Where("channel_id = ? AND session_id = ? AND id = ?", channelID, sessionID, id).First(ctx)
	return row, lookupError(err)
}
