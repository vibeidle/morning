package model

import (
	"time"
)

const (
	// ContentRefKindChat identifies a Chat session/message reference row in content_refs.
	ContentRefKindChat = "chat"
	// ContentRefKindRun identifies a Run reference row in content_refs.
	ContentRefKindRun = "run"
)

// ContentRef indexes canonical identity or session URIs referenced by built-in Chat messages and Runs.
// Primary key order is (kind, source_id, item_id, target_uri) for idempotent per-source replacement.
type ContentRef struct {
	Kind      string    `json:"kind" gorm:"column:kind;type:text;primaryKey;not null"`
	SourceID  string    `json:"sourceID" gorm:"column:source_id;type:text;primaryKey;not null"`
	ItemID    string    `json:"itemID" gorm:"column:item_id;type:text;primaryKey;not null;default:''"`
	TargetURI string    `json:"targetURI" gorm:"column:target_uri;type:text;primaryKey;not null"`
	At        time.Time `json:"at" gorm:"column:at;type:time;not null"`
}

// TableName fixes the content_refs table name.
func (ContentRef) TableName() string { return "content_refs" }
