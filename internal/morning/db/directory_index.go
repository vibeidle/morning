package db

import (
	"context"

	"github.com/vibeidle/morning/pkg/database"
)

// initDirectoryIndexes also runs on portable backup databases.
// PostgreSQL indexes a bounded prefix to avoid the btree tuple limit; queries still order full names within each prefix.
// SQLite can index the complete stable order without that limit.
func initDirectoryIndexes(ctx context.Context, h *database.Handle, chat bool) error {
	sortColumn := "sort_name COLLATE BINARY"
	idColumn := "id COLLATE BINARY"
	memberColumn := "contact_id COLLATE BINARY"
	if h.Backend() == database.PostgreSQL {
		sortColumn = "left(sort_name, 256) COLLATE \"C\""
		idColumn = "id COLLATE \"C\""
		memberColumn = "contact_id COLLATE \"C\""
	}
	statements := []string{
		"CREATE INDEX IF NOT EXISTS idx_contacts_order ON contacts(channel_id, " + sortColumn + ")",
		"CREATE INDEX IF NOT EXISTS idx_groups_order ON groups(channel_id, " + sortColumn + ")",
		"CREATE INDEX IF NOT EXISTS idx_group_members_order ON group_members(channel_id, group_id, " + sortColumn + ")",
		"CREATE INDEX IF NOT EXISTS idx_sessions_order ON sessions(channel_id, last_message_time DESC, " + idColumn + ")",
		"CREATE INDEX IF NOT EXISTS idx_message_timeline ON messages(channel_id, session_id, subsession_id, time, " + idColumn + ")",
		"CREATE INDEX IF NOT EXISTS idx_message_running ON messages(channel_id) WHERE status = 'running'",
	}
	if chat {
		statements[3] = "CREATE INDEX IF NOT EXISTS idx_chat_sessions_order ON chat_sessions(last_message_time DESC, " + idColumn + ")"
		statements[4] = "CREATE INDEX IF NOT EXISTS idx_chat_message_timeline ON chat_messages(session_id, subsession_id, time, " + idColumn + ")"
		statements[5] = "CREATE INDEX IF NOT EXISTS idx_chat_message_running ON chat_messages(status) WHERE status = 'running'"
	}
	if h.Backend() == database.SQLite {
		statements[0] = "CREATE INDEX IF NOT EXISTS idx_contacts_order ON contacts(channel_id, " + sortColumn + ", " + idColumn + ")"
		statements[1] = "CREATE INDEX IF NOT EXISTS idx_groups_order ON groups(channel_id, " + sortColumn + ", " + idColumn + ")"
		statements[2] = "CREATE INDEX IF NOT EXISTS idx_group_members_order ON group_members(channel_id, group_id, " + sortColumn + ", " + memberColumn + ")"
	}
	for _, statement := range statements {
		if err := h.Write().WithContext(ctx).Exec(statement).Error; err != nil {
			return err
		}
	}
	return nil
}
