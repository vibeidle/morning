package http

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

// MessageBackupResp is the read-only progress of a separate SQLite copy.
type MessageBackupResp struct {
	// Status is disabled, waiting, syncing, ready, or error; ready means the latest traversal completed.
	Status string `json:"status" enums:"disabled,waiting,syncing,ready,error"`
	// Sessions is the number of discovered sessions.
	Sessions int64 `json:"sessions"`
	// CompletedSessions is the number of sessions whose final history page has been traversed.
	CompletedSessions int64 `json:"completedSessions"`
	// MessageCount is the number of unique local messages, not the source total.
	MessageCount int64 `json:"messageCount"`
	// FileCount is the number of discovered attachment references.
	FileCount int64 `json:"fileCount"`
	// DownloadedFiles is the number of fully saved attachments.
	DownloadedFiles int64 `json:"downloadedFiles"`
	// FailedFiles is the number of attachments whose latest download failed.
	FailedFiles int64 `json:"failedFiles"`
	// UpdatedAt is the Local time of the latest successful message page save.
	UpdatedAt time.Time `json:"updatedAt,omitzero" format:"date-time"`
	// Error is the latest backup round's error.
	Error string `json:"error,omitempty"`
}

// SessionBackupResp describes a session's backup coverage progress; it does not promise coverage of unread source records.
type SessionBackupResp struct {
	// Total is the source's last reported message total for the entire session; omitted if unknown.
	Total *int64 `json:"total,omitempty"`
	// MessageCount is the number of unique saved messages.
	MessageCount int64 `json:"messageCount"`
	// HistoryThrough is the source time most recently scanned from newest to oldest; omitted if unknown.
	HistoryThrough time.Time `json:"historyThrough,omitzero" format:"date-time"`
	// HistoryComplete indicates whether the final source history page has been traversed, excluding attachment download status.
	HistoryComplete bool `json:"historyComplete"`
	// RecentThrough is the exclusive time upper bound through which recent history has been filled; individual real-time messages do not advance it.
	RecentThrough time.Time `json:"recentThrough,omitzero" format:"date-time"`
	// UpdatedAt is the Local time of the latest successful progress update.
	UpdatedAt time.Time `json:"updatedAt,omitzero" format:"date-time"`
}

func messageBackupResp(p model.MessageBackup) *MessageBackupResp {
	return &MessageBackupResp{Status: p.Status, Sessions: p.Sessions, CompletedSessions: p.CompletedSessions, MessageCount: p.MessageCount, FileCount: p.FileCount, DownloadedFiles: p.DownloadedFiles, FailedFiles: p.FailedFiles, UpdatedAt: p.UpdatedAt.Local(), Error: p.Error}
}
func sessionBackupResp(p *model.SessionBackup) *SessionBackupResp {
	if p == nil {
		return nil
	}
	return &SessionBackupResp{Total: p.Total, MessageCount: p.MessageCount, HistoryThrough: p.HistoryThrough.Local(), HistoryComplete: p.HistoryComplete, RecentThrough: p.RecentThrough.Local(), UpdatedAt: p.UpdatedAt.Local()}
}
