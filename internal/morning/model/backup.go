package model

import "time"

// SessionBackup is the sync progress stored in the backup store's sessions table.
type SessionBackup struct {
	// Total is the exact count supplied by the source; nil means unknown.
	Total *int64 `json:"total,omitempty" gorm:"column:total;type:bigint"`
	// MessageCount counts unique local messages; collecting duplicates does not increase it.
	MessageCount int64 `json:"messageCount" gorm:"column:message_count;type:bigint;not null"`
	// HistoryCursor is the source continuation position from newest to oldest; it is not exposed publicly.
	HistoryCursor string `json:"-" gorm:"column:history_cursor;type:text"`
	// HistoryThrough is the time reached by the latest scanned history page; zero means unknown.
	HistoryThrough time.Time `json:"historyThrough,omitzero" gorm:"column:history_through;type:time"`
	// HistoryComplete means the last page of source history has been traversed; it does not mean all attachments are complete.
	HistoryComplete bool `json:"historyComplete" gorm:"column:history_complete;type:boolean;not null"`
	// RecentThrough is the exclusive upper time bound most recently filled in, distinct from the maximum real-time message time.
	RecentThrough time.Time `json:"recentThrough,omitzero" gorm:"column:recent_through;type:time"`
	// RecentEnd is the fixed exclusive upper bound of the current catch-up window; zero means not started.
	RecentEnd time.Time `json:"-" gorm:"column:recent_end;type:time"`
	// RecentCursor is the continuation position of the current catch-up window.
	RecentCursor string `json:"-" gorm:"column:recent_cursor;type:text"`
	// UpdatedAt is the time a message page was last saved successfully.
	UpdatedAt time.Time `json:"updatedAt,omitzero" gorm:"column:updated_at;type:time"`
}

// MessageBackup is a read-only summary of a Channel backup, not task configuration.
type MessageBackup struct {
	// Status is disabled, waiting, syncing, ready, or error; ready means only that the latest round finished.
	Status string `json:"status"`
	// Sessions counts sessions discovered and saved in the backup.
	Sessions int64 `json:"sessions"`
	// CompletedSessions counts sessions whose history has been fully traversed.
	CompletedSessions int64 `json:"completedSessions"`
	// MessageCount counts unique messages saved locally.
	MessageCount int64 `json:"messageCount"`
	// FileCount counts discovered source files.
	FileCount int64 `json:"fileCount"`
	// DownloadedFiles counts files whose complete bytes have been saved.
	DownloadedFiles int64 `json:"downloadedFiles"`
	// FailedFiles counts files whose latest download failed; these do not block text backup.
	FailedFiles int64 `json:"failedFiles"`
	// UpdatedAt is the time a message page was last saved successfully.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
	// Error describes the latest round's failure; work can resume after reenabling or reconnecting.
	Error string `json:"error,omitempty"`
}

// BackupSession stores source information and local progress in one row; information updates do not overwrite progress.
type BackupSession struct {
	// Session is the complete source session information, with the named field expanded into the same table.
	Session Session `json:"session" gorm:"embedded"`
	// Progress is local sync progress, not supplied by the Channel.
	Progress SessionBackup `json:"progress" gorm:"embedded;embeddedPrefix:backup_"`
}

// TableName corresponds to the sessions table in the separate backup store.
func (BackupSession) TableName() string { return "sessions" }

// BackupFile maps source references to portable files; it does not reference file paths in the main business database.
type BackupFile struct {
	// SourceID is the file TypeID; it is empty for public HTTP(S) URLs.
	SourceID string `json:"sourceID" gorm:"column:source_id;type:text;index"`
	// URL is the canonical resource key without a description, deduplicated by fileID; public HTTP(S) URLs are used as keys unchanged.
	URL string `json:"url" gorm:"column:url;type:text;primaryKey"`
	// Path is relative to the backup root directory.
	Path string `json:"path" gorm:"column:path;type:text"`
	// Name is the source filename.
	Name string `json:"name" gorm:"column:name;type:text"`
	// MIMEType is the type of the downloaded content.
	MIMEType string `json:"mimeType" gorm:"column:mime_type;type:text"`
	// Size is the number of bytes downloaded completely.
	Size int64 `json:"size" gorm:"column:size;type:bigint"`
	// Downloaded becomes true only after the complete file is written to disk.
	Downloaded bool `json:"downloaded" gorm:"column:downloaded;type:boolean;not null"`
	// Error is the most recent download error; it does not block message backup.
	Error string `json:"error" gorm:"column:error;type:text"`
}

// TableName fixes the file index table name in the separate backup store, distinct from files in the main database.
func (BackupFile) TableName() string { return "backup_files" }
