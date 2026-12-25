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

// DeleteChatMessage revokes the current archived record; repeated source deletion has no side effects.
// On-demand blocks do not rely on foreign keys and are explicitly deleted in the same transaction.
func (s *Store) DeleteChatMessage(ctx context.Context, sessionID, id string) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		exists, err := lockChatSessionTx(tx, sessionID)
		if err != nil {
			return err
		}
		if !exists {
			return nil
		}
		if err := deleteChatMessageContentRefsTx(tx, sessionID, id); err != nil {
			return err
		}
		if err := deleteChatMessageSubmessages(tx, sessionID, id); err != nil {
			return err
		}
		return tx.Where("session_id = ? AND id = ?", sessionID, id).Delete(&model.ChatMessage{}).Error
	})
}

type chatMessageCursor struct {
	Version      int       `json:"v"`
	SessionID    string    `json:"s"`
	SubsessionID string    `json:"t,omitempty"`
	Time         time.Time `json:"time"`
	ID           string    `json:"id"`
}

// ChatMessages queries only locally stored messages with a time-and-ID cursor, without calling the source or silently filling gaps.
// The main timeline and subsessions share a cursor format; its version and subsessionID must match this query.
func (s *Store) ChatMessages(ctx context.Context, q model.MessageQuery) (model.ChatMessagePage, error) {
	query := s.handle.Read().WithContext(ctx).Where("session_id = ? AND subsession_id = ?", q.SessionID, q.SubsessionID)
	decode := func(token string) (timeIDCursor, error) {
		var anchor chatMessageCursor
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || json.Unmarshal(raw, &anchor) != nil || anchor.Version != 2 || anchor.SessionID != q.SessionID || anchor.SubsessionID != q.SubsessionID || !base.ValidKey(anchor.ID) {
			return timeIDCursor{}, errors.ErrInvalidArgument.New("Invalid message cursor")
		}
		return timeIDCursor{Time: anchor.Time, ID: anchor.ID}, nil
	}
	encode := func(c timeIDCursor) string {
		raw, _ := json.Marshal(chatMessageCursor{Version: 2, SessionID: q.SessionID, SubsessionID: q.SubsessionID, Time: c.Time, ID: c.ID})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	items, pagination, err := readMessageTimelinePage(query, s.handle.Backend(), q, decode, encode, func(row model.ChatMessage) timeIDCursor {
		return timeIDCursor{Time: row.Time, ID: row.ID}
	})
	return model.ChatMessagePage{Items: items, Pagination: pagination}, err
}
