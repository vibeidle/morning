package db

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"time"
	"unicode/utf8"

	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// SaveMessage replaces the complete current message, including all zero values, without maintaining edit history.
func (s *Store) SaveMessage(ctx context.Context, row model.Message) error {
	row.Time = sqltype.NormalizeTime(row.Time)
	return s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "channel_id"}, {Name: "session_id"}, {Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"session_name", "sender_id", "sender_name", "is_self", "is_mention_self", "time", "type", "content", "reply_to", "status", "subsession_id", "subsessions", "submessage_count", "submessages", "media", "mentions", "payload"}),
	}).Create(&row).Error
}

// DeleteMessage removes an archived Channel record; external on-demand blocks are never persisted.
func (s *Store) DeleteMessage(ctx context.Context, channelID base.ChannelID, sessionID, id string) error {
	return s.handle.Write().WithContext(ctx).Where("channel_id = ? AND session_id = ? AND id = ?", channelID, sessionID, id).Delete(&model.Message{}).Error
}

type messageCursor struct {
	Version      int            `json:"v"`
	ChannelID    base.ChannelID `json:"c"`
	SessionID    string         `json:"s"`
	SubsessionID string         `json:"t,omitempty"`
	Time         time.Time      `json:"time"`
	ID           string         `json:"id"`
}

// StoredMessages queries only locally stored messages with a time-and-ID cursor, without calling the source or silently filling gaps.
// The main timeline and subsessions share a cursor format; its version and subsessionID must match this query.
func (s *Store) StoredMessages(ctx context.Context, channelID base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	query := s.handle.Read().WithContext(ctx).Where("channel_id = ? AND session_id = ? AND subsession_id = ?", channelID, q.SessionID, q.SubsessionID)
	decode := func(token string) (timeIDCursor, error) {
		var anchor messageCursor
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || json.Unmarshal(raw, &anchor) != nil || anchor.Version != 2 || anchor.ChannelID != channelID || anchor.SessionID != q.SessionID || anchor.SubsessionID != q.SubsessionID || !base.ValidKey(anchor.ID) {
			return timeIDCursor{}, errors.ErrInvalidArgument.New("Invalid message cursor")
		}
		return timeIDCursor{Time: anchor.Time, ID: anchor.ID}, nil
	}
	encode := func(c timeIDCursor) string {
		raw, _ := json.Marshal(messageCursor{Version: 2, ChannelID: channelID, SessionID: q.SessionID, SubsessionID: q.SubsessionID, Time: c.Time, ID: c.ID})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	items, pagination, err := readMessageTimelinePage(query, s.handle.Backend(), q, decode, encode, func(row model.Message) timeIDCursor {
		return timeIDCursor{Time: row.Time, ID: row.ID}
	})
	return model.MessagePage{Items: items, Pagination: pagination}, err
}

type backupSearchCursor struct {
	Version      int            `json:"v"`
	ChannelID    base.ChannelID `json:"c"`
	SessionID    string         `json:"s,omitempty"`
	SubsessionID string         `json:"t,omitempty"`
	Time         time.Time      `json:"time"`
	ID           string         `json:"id"`
	RowSessionID string         `json:"rs"`
}

// SearchBackupMessages scans backup.db messages in reverse chronological order across all sessions or a scoped session/subsession.
func (s *Store) SearchBackupMessages(ctx context.Context, channelID base.ChannelID, q model.BackupMessageSearchQuery) (model.BackupMessageSearchPage, error) {
	result := model.BackupMessageSearchPage{Items: []model.Message{}}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := channelID.Validate(); err != nil {
		return result, err
	}
	if q.Keyword == "" || utf8.RuneCountInString(q.Keyword) > 4096 || q.Limit < 0 || q.Limit > 100 || len(q.After) > 8192 || q.After == "END" {
		return result, errors.ErrInvalidArgument
	}
	if q.SessionID != "" && !base.ValidKey(q.SessionID) {
		return result, errors.ErrInvalidArgument
	}
	if q.SubsessionID != "" && (q.SessionID == "" || !base.ValidKey(q.SubsessionID)) {
		return result, errors.ErrInvalidArgument
	}
	if q.SenderID != "" && !base.ValidKey(q.SenderID) || q.Type != "" && !base.ValidKey(q.Type) {
		return result, errors.ErrInvalidArgument
	}
	for _, sid := range q.SessionIDs {
		if !base.ValidKey(sid) {
			return result, errors.ErrInvalidArgument
		}
	}
	limit := cmp.Or(q.Limit, 20)

	var startTime, endTime time.Time
	for _, bound := range []struct {
		raw string
		out *time.Time
	}{{q.Start, &startTime}, {q.End, &endTime}} {
		if bound.raw == "" {
			continue
		}
		parsed, err := parseBackupSearchTime(bound.raw)
		if err != nil {
			return result, errors.ErrInvalidArgument
		}
		*bound.out = parsed
	}
	if q.Start != "" && q.End != "" && !startTime.Before(endTime) {
		return result, errors.ErrInvalidArgument
	}

	var anchor backupSearchCursor
	hasAnchor := false
	if q.After != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.After)
		if err != nil || json.Unmarshal(raw, &anchor) != nil || anchor.Version != 1 || anchor.ChannelID != channelID || anchor.SessionID != q.SessionID || anchor.SubsessionID != q.SubsessionID || !base.ValidKey(anchor.ID) || !base.ValidKey(anchor.RowSessionID) {
			return result, errors.ErrInvalidArgument.New("Invalid backup search cursor")
		}
		hasAnchor = true
	}

	query := s.handle.Read().WithContext(ctx).Model(&model.Message{}).Where("channel_id = ?", channelID)
	if q.SessionID != "" {
		query = query.Where("session_id = ?", q.SessionID)
	} else if len(q.SessionIDs) > 0 {
		query = query.Where("session_id IN ?", q.SessionIDs)
	}
	if q.SubsessionID != "" {
		query = query.Where("subsession_id = ?", q.SubsessionID)
	}
	if q.SenderID != "" {
		query = query.Where("sender_id = ?", q.SenderID)
	}
	if q.Type != "" {
		query = query.Where("type = ?", q.Type)
	}
	if q.Start != "" {
		query = query.Where("time >= ? AND time <> ?", sqltype.NormalizeTime(startTime), time.Time{})
	}
	if q.End != "" {
		query = query.Where("time < ? AND time <> ?", sqltype.NormalizeTime(endTime), time.Time{})
	}
	if s.handle.Backend() == database.PostgreSQL {
		query = query.Where("strpos(content, ?) > 0", q.Keyword)
	} else {
		query = query.Where("instr(content, ?) > 0", q.Keyword)
	}

	collation := " COLLATE BINARY"
	if s.handle.Backend() == database.PostgreSQL {
		collation = ` COLLATE "C"`
	}
	idCol := "id" + collation
	sessionCol := "session_id" + collation
	if hasAnchor {
		at := sqltype.NormalizeTime(anchor.Time)
		query = query.Where("(time < ? OR (time = ? AND "+idCol+" < ?) OR (time = ? AND "+idCol+" = ? AND "+sessionCol+" < ?))", at, at, anchor.ID, at, anchor.ID, anchor.RowSessionID)
	}

	var rows []model.Message
	if err := query.Order("time DESC, " + idCol + " DESC, " + sessionCol + " DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	if fit := model.MessagePageFit(rows); fit < len(rows) {
		rows = rows[:fit]
		hasMore = true
	}
	for i := range rows {
		rows[i].FromBackup = true
	}
	result.Items = rows
	result.HasMore = hasMore
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		raw, _ := json.Marshal(backupSearchCursor{
			Version:      1,
			ChannelID:    channelID,
			SessionID:    q.SessionID,
			SubsessionID: q.SubsessionID,
			Time:         last.Time,
			ID:           last.ID,
			RowSessionID: last.SessionID,
		})
		result.AfterCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return result, nil
}

func parseBackupSearchTime(raw string) (time.Time, error) {
	layout := time.RFC3339Nano
	if len(raw) == len(time.DateOnly) {
		layout = time.DateOnly
	}
	parsed, err := time.ParseInLocation(layout, raw, time.Local)
	if err != nil || parsed.Year() < 1 || parsed.Year() > 9999 {
		return time.Time{}, errors.ErrInvalidArgument
	}
	return parsed, nil
}
