package db

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/mediaref"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// InitBackup initializes only backup tables, without creating business or execution tables in the separate database.
// Backups contain local Channels only; names stay unique within their owning instance.
func InitBackup(ctx context.Context, h *database.Handle) error {
	if err := h.AutoMigrate(ctx, &model.Channel{}, &model.Contact{}, &model.Group{}, &model.GroupMember{}, &model.BackupSession{}, &model.Message{}, &model.BackupFile{}); err != nil {
		return err
	}
	if err := h.Write().WithContext(ctx).Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_channels_name ON channels(morning_id, name)").Error; err != nil {
		return err
	}
	idCol := "id COLLATE BINARY"
	sessionCol := "session_id COLLATE BINARY"
	if h.Backend() == database.PostgreSQL {
		idCol = `id COLLATE "C"`
		sessionCol = `session_id COLLATE "C"`
	}
	for _, stmt := range []string{
		"CREATE INDEX IF NOT EXISTS idx_backup_messages_time ON messages(channel_id, time DESC, " + idCol + " DESC)",
		"CREATE INDEX IF NOT EXISTS idx_backup_messages_sender_order ON messages(channel_id, sender_id, time DESC, " + idCol + " DESC, " + sessionCol + " DESC)",
		"CREATE INDEX IF NOT EXISTS idx_backup_messages_session_order ON messages(channel_id, session_id, time DESC, " + idCol + " DESC)",
		"CREATE INDEX IF NOT EXISTS idx_backup_sessions_contact ON sessions(channel_id, contact_id)",
		"CREATE INDEX IF NOT EXISTS idx_backup_sessions_group ON sessions(channel_id, group_id)",
	} {
		if err := h.Write().WithContext(ctx).Exec(stmt).Error; err != nil {
			return err
		}
	}
	if err := initBackupSubsessions(ctx, h); err != nil {
		return err
	}
	return initDirectoryIndexes(ctx, h, false)
}

// initBackupSubsessions creates tables only in the backup database; built-in sessions in the business database have no anchor-based subsessions.
func initBackupSubsessions(ctx context.Context, h *database.Handle) error {
	timeType, jsonType := "DATETIME", "TEXT"
	if h.Backend() == database.PostgreSQL {
		timeType, jsonType = "TIMESTAMPTZ", "JSONB"
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS subsessions (
			channel_id TEXT NOT NULL,
			session_id TEXT NOT NULL,
			id TEXT NOT NULL,
			anchor_message_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			reply_count BIGINT NOT NULL DEFAULT 0,
			last_reply_time ` + timeType + ` NOT NULL DEFAULT '0001-01-01 00:00:00',
			content TEXT NOT NULL DEFAULT '',
			payload ` + jsonType + `,
			PRIMARY KEY (channel_id, session_id, id)
		)`,
		"CREATE INDEX IF NOT EXISTS idx_subsession_anchor ON subsessions(channel_id, session_id, anchor_message_id)",
	}
	for _, statement := range statements {
		if err := h.Write().WithContext(ctx).Exec(statement).Error; err != nil {
			return err
		}
	}
	return nil
}

// SaveBackupSubsession replaces the complete source subsession snapshot, including zero values.
func SaveBackupSubsession(ctx context.Context, h *database.Handle, row model.Subsession) error {
	row.LastReplyTime = sqltype.NormalizeTime(row.LastReplyTime)
	return h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := validateSubsessionAnchor(tx, row); err != nil {
			return err
		}
		return tx.Clauses(fullSubsessionConflict()).Create(&row).Error
	})
}

// SaveBackupSubsessionSummary updates only the subsession summary carried by the anchor message, without clearing content/payload.
func SaveBackupSubsessionSummary(ctx context.Context, h *database.Handle, row model.Subsession) error {
	row.LastReplyTime = sqltype.NormalizeTime(row.LastReplyTime)
	return h.Write().WithContext(ctx).Clauses(summarySubsessionConflict()).Create(&row).Error
}

// fullSubsessionConflict replaces all columns; anchor links always follow the latest snapshot, and counts never decrease.
func fullSubsessionConflict() clause.OnConflict {
	return clause.OnConflict{
		Columns: []clause.Column{{Name: "channel_id"}, {Name: "session_id"}, {Name: "id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"anchor_message_id": gorm.Expr("excluded.anchor_message_id"),
			"name":              gorm.Expr("CASE WHEN excluded.last_reply_time >= subsessions.last_reply_time THEN excluded.name ELSE subsessions.name END"),
			"reply_count":       gorm.Expr("CASE WHEN excluded.last_reply_time >= subsessions.last_reply_time THEN excluded.reply_count ELSE subsessions.reply_count END"),
			"last_reply_time":   gorm.Expr("CASE WHEN excluded.last_reply_time >= subsessions.last_reply_time THEN excluded.last_reply_time ELSE subsessions.last_reply_time END"),
			"content":           gorm.Expr("excluded.content"),
			"payload":           gorm.Expr("excluded.payload"),
		}),
	}
}

// summarySubsessionConflict replaces only summary columns, inserting zero content/payload when the row is absent.
// Anchor links resist reordering independently of time: reassociation must take effect immediately or the old anchor would persist indefinitely.
func summarySubsessionConflict() clause.OnConflict {
	return clause.OnConflict{
		Columns: []clause.Column{{Name: "channel_id"}, {Name: "session_id"}, {Name: "id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"anchor_message_id": gorm.Expr("excluded.anchor_message_id"),
			"name":              gorm.Expr("CASE WHEN excluded.last_reply_time >= subsessions.last_reply_time THEN excluded.name ELSE subsessions.name END"),
			"reply_count":       gorm.Expr("CASE WHEN excluded.last_reply_time >= subsessions.last_reply_time THEN excluded.reply_count ELSE subsessions.reply_count END"),
			"last_reply_time":   gorm.Expr("CASE WHEN excluded.last_reply_time >= subsessions.last_reply_time THEN excluded.last_reply_time ELSE subsessions.last_reply_time END"),
		}),
	}
}

// ReadBackupSubsession reads a backup subsession snapshot.
func ReadBackupSubsession(ctx context.Context, h *database.Handle, channelID base.ChannelID, sessionID, subsessionID string) (model.Subsession, error) {
	var row model.Subsession
	err := h.Read().WithContext(ctx).Where("channel_id = ? AND session_id = ? AND id = ?", channelID, sessionID, subsessionID).First(&row).Error
	return row, lookupError(err)
}

// ReadBackupSubsessionFromAnchor falls back to the anchor message's subsessions array when no subsessions table row exists.
func ReadBackupSubsessionFromAnchor(ctx context.Context, h *database.Handle, channelID base.ChannelID, sessionID, subsessionID string) (model.Subsession, error) {
	query := h.Read().WithContext(ctx).Where("channel_id = ? AND session_id = ? AND subsessions IS NOT NULL", channelID, sessionID)
	if h.Backend() == database.PostgreSQL {
		query = query.Where("EXISTS (SELECT 1 FROM jsonb_array_elements(subsessions) AS item WHERE item->>'id' = ?)", subsessionID)
	} else {
		query = query.Where("EXISTS (SELECT 1 FROM json_each(subsessions) WHERE json_extract(value, '$.id') = ?)", subsessionID)
	}
	var message model.Message
	if err := query.First(&message).Error; err != nil {
		return model.Subsession{}, lookupError(err)
	}
	items, err := message.DecodeSubsessions()
	if err != nil {
		return model.Subsession{}, err
	}
	for _, summary := range items {
		if summary.ID != subsessionID {
			continue
		}
		return summary.Row(channelID, sessionID, message.ID), nil
	}
	return model.Subsession{}, errors.ErrNotFound
}

// CopyBackupDirectory reuses complete synced directory data; the backup database does not depend on main-database foreign keys.
// A portable backup excludes the installation's registration fingerprint.
func (s *Store) CopyBackupDirectory(ctx context.Context, destination *database.Handle, info model.Channel) error {
	// ponytail: directory snapshots fit in memory; stream batches if contact directories become very large.
	var contacts []model.Contact
	var groups []model.Group
	var members []model.GroupMember
	opts := &sql.TxOptions{}
	if s.handle.Backend() == database.PostgreSQL {
		opts.Isolation = sql.LevelRepeatableRead
		opts.ReadOnly = true
	}
	if err := s.handle.Read().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, rows := range []any{&contacts, &groups, &members} {
			if err := tx.Where("channel_id = ?", info.ID).Find(rows).Error; err != nil {
				return err
			}
		}
		return nil
	}, opts); err != nil {
		return err
	}

	info.Finger = ""
	return destination.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&info).Error; err != nil {
			return err
		}
		for _, row := range []any{&model.Contact{}, &model.Group{}, &model.GroupMember{}} {
			if err := tx.Where("channel_id = ?", info.ID).Delete(row).Error; err != nil {
				return err
			}
		}
		if len(contacts) > 0 {
			if err := tx.CreateInBatches(contacts, 100).Error; err != nil {
				return err
			}
		}
		if len(groups) > 0 {
			if err := tx.CreateInBatches(groups, 100).Error; err != nil {
				return err
			}
		}
		if len(members) > 0 {
			if err := tx.CreateInBatches(members, 100).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// SaveBackupSession replaces source data while preserving an existing sync position.
func SaveBackupSession(ctx context.Context, h *database.Handle, row model.Session, now time.Time) error {
	row.LastMessageTime = sqltype.NormalizeTime(row.LastMessageTime)
	v := model.BackupSession{Session: row, Progress: model.SessionBackup{RecentThrough: sqltype.NormalizeTime(now)}}
	return h.Write().WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "channel_id"}, {Name: "id"}}, DoUpdates: clause.AssignmentColumns([]string{"indexing_state", "name", "avatar_url", "contact_id", "group_id", "last_message_time", "content", "payload"})}).Create(&v).Error
}

// BackupSessions returns a small batch of sessions to avoid loading all historical messages into memory.
func BackupSessions(ctx context.Context, h *database.Handle, after string, limit int) ([]model.BackupSession, error) {
	var rows []model.BackupSession
	err := h.Read().WithContext(ctx).Where("id > ?", after).Order("id").Limit(limit).Find(&rows).Error
	return rows, err
}

// ReadBackupSession reads source data and sync progress.
func ReadBackupSession(ctx context.Context, h *database.Handle, id string) (model.BackupSession, error) {
	var row model.BackupSession
	err := h.Read().WithContext(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// SearchBackupSessions searches backed-up sessions for one Channel by case-insensitive literal substring on name, id, or content.
// When q is empty, returns the most recently active backed-up sessions.
func SearchBackupSessions(ctx context.Context, h *database.Handle, channelID base.ChannelID, q string, limit int) ([]model.Session, bool, error) {
	if limit <= 0 {
		limit = 50
	}
	query := h.Read().WithContext(ctx).Model(&model.BackupSession{}).Where("channel_id = ?", channelID)
	qLower := strings.ToLower(strings.TrimSpace(q))
	if qLower != "" {
		if h.Backend() == database.PostgreSQL {
			query = query.Where("(strpos(lower(name), ?) > 0 OR strpos(lower(id), ?) > 0 OR strpos(lower(content), ?) > 0)", qLower, qLower, qLower)
		} else {
			query = query.Where("(instr(lower(name), ?) > 0 OR instr(lower(id), ?) > 0 OR instr(lower(content), ?) > 0)", qLower, qLower, qLower)
		}
	}
	var rows []model.BackupSession
	if err := query.Order("last_message_time DESC, id ASC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	out := make([]model.Session, 0, len(rows))
	for _, r := range rows {
		s := r.Session
		s.Backup = &r.Progress
		s.FromBackup = true
		out = append(out, s)
	}
	return out, hasMore, nil
}

// SaveBackupPage atomically saves complete messages, the pending media download index, and the session checkpoint.
// It updates progress without overwriting session metadata refreshed by an event during the page request.
func SaveBackupPage(ctx context.Context, h *database.Handle, session model.BackupSession, rows []model.Message) error {
	return h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		added, err := saveBackupMessages(tx, rows)
		if err != nil {
			return err
		}

		session.Progress.UpdatedAt = sqltype.NormalizeTime(time.Now())
		if err := tx.Model(&model.BackupSession{}).Where("id = ?", session.Session.ID).UpdateColumn("backup_message_count", gorm.Expr("backup_message_count + ?", added)).Error; err != nil {
			return err
		}
		return tx.Model(&model.BackupSession{}).Where("id = ?", session.Session.ID).Select("backup_total", "backup_history_cursor", "backup_history_through", "backup_history_complete", "backup_recent_through", "backup_recent_end", "backup_recent_cursor", "backup_updated_at").Updates(&session).Error
	})
}

// saveBackupMessages keys public HTTP(S) media by the validated URL itself, rather than by a Channel file ID.
func saveBackupMessages(tx *gorm.DB, rows []model.Message) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	unique := make(map[string]model.Message, len(rows))
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		if _, ok := unique[row.ID]; !ok {
			keys = append(keys, row.ID)
		}
		row.Time = sqltype.NormalizeTime(row.Time)
		unique[row.ID] = row
	}
	batchRows := make([]model.Message, 0, len(unique))
	for _, row := range unique {
		batchRows = append(batchRows, row)
	}
	batch := newGraphBatch(batchRows)
	for _, row := range batchRows {
		if err := validateMessageGraph(tx, row, batch); err != nil {
			return 0, err
		}
	}
	var existing int64
	if err := tx.Model(&model.Message{}).Where("session_id = ? AND id IN ?", rows[0].SessionID, keys).Count(&existing).Error; err != nil {
		return 0, err
	}
	values := make([]model.Message, 0, len(unique))
	media := make(map[string]model.BackupFile)
	for _, key := range keys {
		row := unique[key]
		values = append(values, row)
		var attachments []base.Media
		if err := json.Unmarshal(row.Media.Bytes(), &attachments); err != nil {
			return 0, err
		}
		for _, m := range attachments {
			if !strings.HasPrefix(m.URL, "media://") {
				if err := base.ValidateMediaURL(m.URL); err != nil {
					return 0, err
				}
				media[m.URL] = model.BackupFile{URL: m.URL, Name: m.Name, MIMEType: m.MIMEType}
				continue
			}
			ref, err := mediaref.Parse(m.URL)
			if err != nil {
				return 0, err
			}
			media[ref.Key()] = model.BackupFile{URL: ref.Key(), SourceID: ref.FileID, Name: m.Name, MIMEType: m.MIMEType}
		}
	}
	if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(values, 100).Error; err != nil {
		return 0, err
	}
	for _, row := range values {
		if err := saveAnchorSubsessions(tx, row); err != nil {
			return 0, err
		}
	}
	attachments := make([]model.BackupFile, 0, len(media))
	for _, m := range media {
		attachments = append(attachments, m)
	}
	if len(attachments) > 0 {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(attachments, 100).Error; err != nil {
			return 0, err
		}
	}
	return int64(len(unique)) - existing, nil
}

// SaveBackupEvent updates or revokes the current message and adjusts counts by actual insertions and deletions.
// Subsession replies count as messages but do not advance the main timeline's time or preview.
func SaveBackupEvent(ctx context.Context, h *database.Handle, row model.Message, removed bool) error {
	return h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var added int64
		if removed {
			result := tx.Where("session_id = ? AND id = ?", row.SessionID, row.ID).Delete(&model.Message{})
			if result.Error != nil {
				return result.Error
			}
			added = -result.RowsAffected
		} else {
			session := model.BackupSession{Session: model.Session{ID: row.SessionID, ChannelID: row.ChannelID, Name: row.SessionName}, Progress: model.SessionBackup{RecentThrough: sqltype.NormalizeTime(time.Now())}}
			if row.SubsessionID == "" {
				session.Session.LastMessageTime, session.Session.Content = row.Time, row.Content
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&session).Error; err != nil {
				return err
			}
			var err error
			added, err = saveBackupMessages(tx, []model.Message{row})
			if err != nil {
				return err
			}
			if row.SubsessionID == "" {
				if err := tx.Model(&model.BackupSession{}).Where("id = ? AND last_message_time <= ?", row.SessionID, row.Time).Updates(map[string]any{"last_message_time": row.Time, "content": row.Content}).Error; err != nil {
					return err
				}
			}
		}

		return tx.Model(&model.BackupSession{}).Where("id = ?", row.SessionID).Updates(map[string]any{"backup_message_count": gorm.Expr("backup_message_count + ?", added), "backup_updated_at": sqltype.NormalizeTime(time.Now())}).Error
	})
}

// saveAnchorSubsessions syncs an anchor message's direct subsession summaries in the same transaction.
// Without subsessionsTruncated, replace the whole set and remove absent links; with it, update only supplied entries.
func saveAnchorSubsessions(tx *gorm.DB, message model.Message) error {
	if message.Subsessions.IsSQLNull() {
		return nil
	}
	summaries, err := message.DecodeSubsessions()
	if err != nil {
		return err
	}
	if err := model.ValidateSubsessions(summaries); err != nil {
		return err
	}
	truncated, err := message.SubsessionsTruncated()
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(summaries))
	for _, summary := range summaries {
		row := summary.Row(message.ChannelID, message.SessionID, message.ID)
		row.LastReplyTime = sqltype.NormalizeTime(row.LastReplyTime)
		if err := tx.Clauses(summarySubsessionConflict()).Create(&row).Error; err != nil {
			return err
		}
		ids = append(ids, summary.ID)
	}
	if truncated {
		return nil
	}
	query := tx.Model(&model.Subsession{}).Where("channel_id = ? AND session_id = ? AND anchor_message_id = ?", message.ChannelID, message.SessionID, message.ID)
	if len(ids) > 0 {
		query = query.Where("id NOT IN ?", ids)
	}
	return query.UpdateColumn("anchor_message_id", "").Error
}

// BackupSummary scans only sessions and the media index, not message content.
func BackupSummary(ctx context.Context, h *database.Handle) (model.MessageBackup, error) {
	var result model.MessageBackup
	var sessions []model.BackupSession
	if err := h.Read().WithContext(ctx).Select("backup_message_count", "backup_history_complete", "backup_updated_at").Find(&sessions).Error; err != nil {
		return result, err
	}
	for _, s := range sessions {
		result.Sessions++
		result.MessageCount += s.Progress.MessageCount
		if s.Progress.HistoryComplete {
			result.CompletedSessions++
		}
		if s.Progress.UpdatedAt.After(result.UpdatedAt) {
			result.UpdatedAt = s.Progress.UpdatedAt
		}
	}
	for _, c := range []struct {
		where  string
		target *int64
	}{{"1 = 1", &result.FileCount}, {"downloaded = true", &result.DownloadedFiles}, {"error <> ''", &result.FailedFiles}} {
		if err := h.Read().WithContext(ctx).Model(&model.BackupFile{}).Where(c.where).Count(c.target).Error; err != nil {
			return result, err
		}
	}
	return result, nil
}

// BackupAsOf returns the latest backup checkpoint timestamp across backed-up sessions.
func BackupAsOf(ctx context.Context, h *database.Handle) (time.Time, error) {
	var sessions []model.BackupSession
	if err := h.Read().WithContext(ctx).Select("backup_updated_at").Find(&sessions).Error; err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	for _, s := range sessions {
		if s.Progress.UpdatedAt.After(latest) {
			latest = s.Progress.UpdatedAt
		}
	}
	return latest, nil
}
