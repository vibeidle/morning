package db

import (
	"cmp"
	"context"
	"slices"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	idxBackupMessagesSenderOrder  = "idx_backup_messages_sender_order"
	idxBackupMessagesSessionOrder = "idx_backup_messages_session_order"
	idxBackupSessionsContact      = "idx_backup_sessions_contact"
	idxBackupSessionsGroup        = "idx_backup_sessions_group"
)

// BackupIndexState records which People & Groups read indexes exist on a backup database handle.
type BackupIndexState struct {
	SenderOrder     bool
	SessionOrder    bool
	SessionsContact bool
	SessionsGroup   bool
}

// BackupMessageCursorKey defines the descending 4-tuple keyset anchor (time DESC, channel_id DESC, id DESC, session_id DESC).
type BackupMessageCursorKey struct {
	Time      time.Time
	ChannelID base.ChannelID
	ID        string
	SessionID string
}

// BackupMessageRow bundles a backed-up message with its resolved session kind and session name.
type BackupMessageRow struct {
	Message     model.Message
	SessionKind string
	SessionName string
}

// ProbeBackupIndexes checks which People & Groups read indexes exist on h using pure read-only catalog queries.
func ProbeBackupIndexes(ctx context.Context, h *database.Handle) (BackupIndexState, error) {
	names := []string{
		idxBackupMessagesSenderOrder,
		idxBackupMessagesSessionOrder,
		idxBackupSessionsContact,
		idxBackupSessionsGroup,
	}
	var found []string
	var err error
	if h.Backend() == database.PostgreSQL {
		err = h.Read().WithContext(ctx).
			Raw("SELECT indexname FROM pg_indexes WHERE schemaname = current_schema() AND indexname IN ?", names).
			Pluck("indexname", &found).Error
	} else {
		err = h.Read().WithContext(ctx).
			Raw("SELECT name FROM sqlite_master WHERE type = 'index' AND name IN ?", names).
			Pluck("name", &found).Error
	}
	if err != nil {
		return BackupIndexState{}, err
	}
	var st BackupIndexState
	for _, n := range found {
		switch n {
		case idxBackupMessagesSenderOrder:
			st.SenderOrder = true
		case idxBackupMessagesSessionOrder:
			st.SessionOrder = true
		case idxBackupSessionsContact:
			st.SessionsContact = true
		case idxBackupSessionsGroup:
			st.SessionsGroup = true
		}
	}
	return st, nil
}

// BackupSessionsForIdentity returns backed-up sessions belonging to (kind, sourceID) using group-first classification.
// If the required session index is absent, it returns indexPending=true without scanning the sessions table.
func BackupSessionsForIdentity(ctx context.Context, h *database.Handle, idx BackupIndexState, channelID base.ChannelID, kind, sourceID string, limit int) ([]model.Session, bool, error) {
	if limit <= 0 {
		limit = 20
	}
	var rows []model.BackupSession
	if kind == model.IdentityKindGroup {
		if !idx.SessionsGroup {
			return nil, true, nil
		}
		err := h.Read().WithContext(ctx).
			Where("channel_id = ? AND group_id = ?", channelID, sourceID).
			Order("last_message_time DESC, id ASC").
			Limit(limit).
			Find(&rows).Error
		if err != nil {
			return nil, false, err
		}
	} else {
		if !idx.SessionsContact {
			return nil, true, nil
		}
		err := h.Read().WithContext(ctx).
			Where("channel_id = ? AND contact_id = ? AND COALESCE(group_id, '') = ''", channelID, sourceID).
			Order("last_message_time DESC, id ASC").
			Limit(limit).
			Find(&rows).Error
		if err != nil {
			return nil, false, err
		}
	}
	out := make([]model.Session, 0, len(rows))
	for _, r := range rows {
		s := r.Session
		s.Backup = &r.Progress
		s.FromBackup = true
		out = append(out, s)
	}
	return out, false, nil
}

// BackupSessionIDsForIdentity returns all backed-up session IDs belonging to (kind, sourceID)
// using group-first classification (dual-empty skeleton sessions are never guessed as DM).
// Returns indexPending=true without scanning when the required session index is absent.
func BackupSessionIDsForIdentity(ctx context.Context, h *database.Handle, idx BackupIndexState, channelID base.ChannelID, kind, sourceID string) ([]string, bool, error) {
	var ids []string
	if kind == model.IdentityKindGroup {
		if !idx.SessionsGroup {
			return nil, true, nil
		}
		err := h.Read().WithContext(ctx).
			Model(&model.BackupSession{}).
			Where("channel_id = ? AND group_id = ?", channelID, sourceID).
			Order("id ASC").
			Pluck("id", &ids).Error
		return ids, false, err
	}
	if !idx.SessionsContact {
		return nil, true, nil
	}
	err := h.Read().WithContext(ctx).
		Model(&model.BackupSession{}).
		Where("channel_id = ? AND contact_id = ? AND COALESCE(group_id, '') = ''", channelID, sourceID).
		Order("id ASC").
		Pluck("id", &ids).Error
	return ids, false, err
}

func backupMediaPredicate(h *database.Handle, alias string) string {
	col := "media"
	if alias != "" {
		col = alias + ".media"
	}
	if h.Backend() == database.PostgreSQL {
		return "CASE WHEN jsonb_typeof(" + col + ") = 'array' THEN jsonb_array_length(" + col + ") > 0 ELSE false END"
	}
	return col + " IS NOT NULL AND " + col + " NOT IN ('', '[]', 'null')"
}

// BackupIdentityFiles fetches backed-up messages carrying non-empty media arrays for (kind, sourceID)
// using dialect-safe media pre-filtering and only indexed access paths.
// Returns indexPending=true when any required index is absent, without scanning unindexed tables.
func BackupIdentityFiles(ctx context.Context, h *database.Handle, idx BackupIndexState, channelID base.ChannelID, kind, sourceID string) ([]BackupMessageRow, bool, error) {
	idCol := "m.id COLLATE BINARY"
	sessionCol := "m.session_id COLLATE BINARY"
	plainIDCol := "id COLLATE BINARY"
	if h.Backend() == database.PostgreSQL {
		idCol = `m.id COLLATE "C"`
		sessionCol = `m.session_id COLLATE "C"`
		plainIDCol = `id COLLATE "C"`
	}
	plainMediaCond := backupMediaPredicate(h, "")
	joinedMediaCond := backupMediaPredicate(h, "m")

	readSessionMedia := func(sessions []model.BackupSession, sKind string) ([]BackupMessageRow, error) {
		var collected []BackupMessageRow
		for _, sess := range sessions {
			var msgs []model.Message
			if err := h.Read().WithContext(ctx).
				Model(&model.Message{}).
				Where("channel_id = ? AND session_id = ? AND "+plainMediaCond, channelID, sess.Session.ID).
				Order("time DESC, " + plainIDCol + " DESC").
				Find(&msgs).Error; err != nil {
				return nil, err
			}
			for _, m := range msgs {
				m.FromBackup = true
				collected = append(collected, BackupMessageRow{
					Message:     m,
					SessionKind: sKind,
					SessionName: cmp.Or(m.SessionName, sess.Session.Name),
				})
			}
		}
		return collected, nil
	}

	if kind == model.IdentityKindGroup {
		if !idx.SessionsGroup || !idx.SessionOrder {
			return nil, true, nil
		}
		var sessions []model.BackupSession
		if err := h.Read().WithContext(ctx).
			Where("channel_id = ? AND group_id = ?", channelID, sourceID).
			Find(&sessions).Error; err != nil {
			return nil, false, err
		}
		rows, err := readSessionMedia(sessions, "group")
		return rows, false, err
	}

	dmReady := idx.SessionsContact && idx.SessionOrder
	groupReady := idx.SenderOrder
	pending := !dmReady || !groupReady

	var combined []BackupMessageRow
	if dmReady {
		var dmSessions []model.BackupSession
		if err := h.Read().WithContext(ctx).
			Where("channel_id = ? AND contact_id = ? AND COALESCE(group_id, '') = ''", channelID, sourceID).
			Find(&dmSessions).Error; err != nil {
			return nil, false, err
		}
		dmRows, err := readSessionMedia(dmSessions, "dm")
		if err != nil {
			return nil, false, err
		}
		combined = append(combined, dmRows...)
	}
	if groupReady {
		type joinedMsg struct {
			model.Message
			JoinedSessionName string `gorm:"column:joined_session_name"`
		}
		var rows []joinedMsg
		if err := h.Read().WithContext(ctx).
			Table("messages AS m").
			Select("m.*, s.name AS joined_session_name").
			Joins("JOIN sessions AS s ON s.channel_id = m.channel_id AND s.id = m.session_id").
			Where("m.channel_id = ? AND m.sender_id = ? AND COALESCE(s.group_id, '') <> '' AND "+joinedMediaCond, channelID, sourceID).
			Order("m.time DESC, " + idCol + " DESC, " + sessionCol + " DESC").
			Find(&rows).Error; err != nil {
			return nil, false, err
		}
		for _, r := range rows {
			m := r.Message
			m.FromBackup = true
			combined = append(combined, BackupMessageRow{
				Message:     m,
				SessionKind: "group",
				SessionName: cmp.Or(m.SessionName, r.JoinedSessionName),
			})
		}
	}
	return combined, pending, nil
}

// BackupMessageCount30d counts messages associated with (kind, sourceID) since cutoff using only indexed queries.
// Returns indexPending=true without scanning when any required index is absent.
func BackupMessageCount30d(ctx context.Context, h *database.Handle, idx BackupIndexState, channelID base.ChannelID, kind, sourceID string, since time.Time) (int64, bool, error) {
	cutoff := sqltype.NormalizeTime(since)
	if kind == model.IdentityKindGroup {
		if !idx.SessionsGroup || !idx.SessionOrder {
			return 0, true, nil
		}
		var sessionIDs []string
		if err := h.Read().WithContext(ctx).
			Model(&model.BackupSession{}).
			Where("channel_id = ? AND group_id = ?", channelID, sourceID).
			Pluck("id", &sessionIDs).Error; err != nil {
			return 0, false, err
		}
		var total int64
		for _, sid := range sessionIDs {
			var cnt int64
			if err := h.Read().WithContext(ctx).
				Model(&model.Message{}).
				Where("channel_id = ? AND session_id = ? AND time >= ?", channelID, sid, cutoff).
				Count(&cnt).Error; err != nil {
				return 0, false, err
			}
			total += cnt
		}
		return total, false, nil
	}

	if !idx.SessionsContact || !idx.SessionOrder || !idx.SenderOrder {
		return 0, true, nil
	}
	var dmSessionIDs []string
	if err := h.Read().WithContext(ctx).
		Model(&model.BackupSession{}).
		Where("channel_id = ? AND contact_id = ? AND COALESCE(group_id, '') = ''", channelID, sourceID).
		Pluck("id", &dmSessionIDs).Error; err != nil {
		return 0, false, err
	}
	var total int64
	for _, sid := range dmSessionIDs {
		var cnt int64
		if err := h.Read().WithContext(ctx).
			Model(&model.Message{}).
			Where("channel_id = ? AND session_id = ? AND time >= ?", channelID, sid, cutoff).
			Count(&cnt).Error; err != nil {
			return 0, false, err
		}
		total += cnt
	}
	var grpCnt int64
	if err := h.Read().WithContext(ctx).
		Table("messages AS m").
		Joins("JOIN sessions AS s ON s.channel_id = m.channel_id AND s.id = m.session_id").
		Where("m.channel_id = ? AND m.sender_id = ? AND m.time >= ? AND COALESCE(s.group_id, '') <> ''", channelID, sourceID, cutoff).
		Count(&grpCnt).Error; err != nil {
		return 0, false, err
	}
	return total + grpCnt, false, nil
}

// BackupIdentityMessages fetches up to limit messages for (kind, sourceID) strictly after the descending 4-tuple cursor
// using indexed group-first queries. Returns indexPending=true when a required index is absent.
func BackupIdentityMessages(ctx context.Context, h *database.Handle, idx BackupIndexState, channelID base.ChannelID, kind, sourceID, sessionKind string, after *BackupMessageCursorKey, limit int) ([]BackupMessageRow, bool, error) {
	if limit <= 0 {
		limit = 30
	}
	idCol := "m.id COLLATE BINARY"
	sessionCol := "m.session_id COLLATE BINARY"
	plainIDCol := "id COLLATE BINARY"
	if h.Backend() == database.PostgreSQL {
		idCol = `m.id COLLATE "C"`
		sessionCol = `m.session_id COLLATE "C"`
		plainIDCol = `id COLLATE "C"`
	}

	applyAfterForSession := func(q *gorm.DB, sid string) *gorm.DB {
		if after == nil {
			return q
		}
		anchorTime := sqltype.NormalizeTime(after.Time)
		switch cmp.Compare(string(channelID), string(after.ChannelID)) {
		case -1:
			return q.Where("time <= ?", anchorTime)
		case 1:
			return q.Where("time < ?", anchorTime)
		default:
			switch cmp.Compare(sid, after.SessionID) {
			case -1:
				return q.Where("(time < ? OR (time = ? AND "+plainIDCol+" <= ?))", anchorTime, anchorTime, after.ID)
			default:
				return q.Where("(time < ? OR (time = ? AND "+plainIDCol+" < ?))", anchorTime, anchorTime, after.ID)
			}
		}
	}

	readSessionStream := func(sessions []model.BackupSession, sKind string) ([]BackupMessageRow, error) {
		var collected []BackupMessageRow
		for _, sess := range sessions {
			q := h.Read().WithContext(ctx).Model(&model.Message{}).
				Where("channel_id = ? AND session_id = ?", channelID, sess.Session.ID)
			q = applyAfterForSession(q, sess.Session.ID)
			var msgs []model.Message
			if err := q.Order("time DESC, " + plainIDCol + " DESC").Limit(limit + 1).Find(&msgs).Error; err != nil {
				return nil, err
			}
			for _, m := range msgs {
				m.FromBackup = true
				name := cmp.Or(m.SessionName, sess.Session.Name)
				collected = append(collected, BackupMessageRow{
					Message:     m,
					SessionKind: sKind,
					SessionName: name,
				})
			}
		}
		return collected, nil
	}

	if kind == model.IdentityKindGroup {
		if sessionKind == "dm" {
			return nil, false, nil
		}
		if !idx.SessionsGroup || !idx.SessionOrder {
			return nil, true, nil
		}
		var sessions []model.BackupSession
		if err := h.Read().WithContext(ctx).
			Where("channel_id = ? AND group_id = ?", channelID, sourceID).
			Find(&sessions).Error; err != nil {
			return nil, false, err
		}
		rows, err := readSessionStream(sessions, "group")
		if err != nil {
			return nil, false, err
		}
		return trimSortedBackupMessages(rows, after, limit), false, nil
	}

	wantDM := sessionKind == "" || sessionKind == "all" || sessionKind == "dm"
	wantGroup := sessionKind == "" || sessionKind == "all" || sessionKind == "group"

	dmReady := idx.SessionsContact && idx.SessionOrder
	groupReady := idx.SenderOrder
	pending := (wantDM && !dmReady) || (wantGroup && !groupReady)

	var combined []BackupMessageRow
	if wantDM && dmReady {
		var dmSessions []model.BackupSession
		if err := h.Read().WithContext(ctx).
			Where("channel_id = ? AND contact_id = ? AND COALESCE(group_id, '') = ''", channelID, sourceID).
			Find(&dmSessions).Error; err != nil {
			return nil, false, err
		}
		dmRows, err := readSessionStream(dmSessions, "dm")
		if err != nil {
			return nil, false, err
		}
		combined = append(combined, dmRows...)
	}

	if wantGroup && groupReady {
		q := h.Read().WithContext(ctx).
			Table("messages AS m").
			Select("m.*, s.name AS joined_session_name").
			Joins("JOIN sessions AS s ON s.channel_id = m.channel_id AND s.id = m.session_id").
			Where("m.channel_id = ? AND m.sender_id = ? AND COALESCE(s.group_id, '') <> ''", channelID, sourceID)
		if after != nil {
			anchorTime := sqltype.NormalizeTime(after.Time)
			switch cmp.Compare(string(channelID), string(after.ChannelID)) {
			case -1:
				q = q.Where("m.time <= ?", anchorTime)
			case 1:
				q = q.Where("m.time < ?", anchorTime)
			default:
				q = q.Where("(m.time < ? OR (m.time = ? AND ("+idCol+" < ? OR ("+idCol+" = ? AND "+sessionCol+" < ?))))",
					anchorTime, anchorTime, after.ID, after.ID, after.SessionID)
			}
		}
		type joinedMsg struct {
			model.Message
			JoinedSessionName string `gorm:"column:joined_session_name"`
		}
		var rows []joinedMsg
		if err := q.Order("m.time DESC, " + idCol + " DESC, " + sessionCol + " DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return nil, false, err
		}
		for _, r := range rows {
			m := r.Message
			m.FromBackup = true
			combined = append(combined, BackupMessageRow{
				Message:     m,
				SessionKind: "group",
				SessionName: cmp.Or(m.SessionName, r.JoinedSessionName),
			})
		}
	}

	return trimSortedBackupMessages(combined, after, limit), pending, nil
}

func CompareBackupMessageRowDesc(a, b BackupMessageRow) int {
	aT, bT := a.Message.Time.UTC(), b.Message.Time.UTC()
	if !aT.Equal(bT) {
		if aT.After(bT) {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(string(b.Message.ChannelID), string(a.Message.ChannelID)); c != 0 {
		return c
	}
	if c := cmp.Compare(b.Message.ID, a.Message.ID); c != 0 {
		return c
	}
	return cmp.Compare(b.Message.SessionID, a.Message.SessionID)
}

// BackupMessageStrictlyAfterDesc reports whether m sorts strictly after the descending 4-tuple cursor key.
func BackupMessageStrictlyAfterDesc(m model.Message, after BackupMessageCursorKey) bool {
	mT, aT := m.Time.UTC(), after.Time.UTC()
	if !mT.Equal(aT) {
		return mT.Before(aT)
	}
	if c := cmp.Compare(string(m.ChannelID), string(after.ChannelID)); c != 0 {
		return c < 0
	}
	if c := cmp.Compare(m.ID, after.ID); c != 0 {
		return c < 0
	}
	return cmp.Compare(m.SessionID, after.SessionID) < 0
}

func trimSortedBackupMessages(rows []BackupMessageRow, after *BackupMessageCursorKey, limit int) []BackupMessageRow {
	if len(rows) == 0 {
		return nil
	}
	slices.SortFunc(rows, CompareBackupMessageRowDesc)
	type msgKey struct {
		ch  base.ChannelID
		sid string
		id  string
	}
	seen := make(map[msgKey]bool, len(rows))
	out := make([]BackupMessageRow, 0, min(len(rows), limit))
	for _, r := range rows {
		if after != nil && !BackupMessageStrictlyAfterDesc(r.Message, *after) {
			continue
		}
		k := msgKey{r.Message.ChannelID, r.Message.SessionID, r.Message.ID}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	return out
}
