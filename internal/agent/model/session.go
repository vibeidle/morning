package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Session stores context identity, not execution configuration or message content.
type Session struct {
	// ID is the Agent session TypeID.
	ID base.AgentSessionID `json:"id" gorm:"column:id;type:text;primaryKey"`
	// Scope is the host scope for the reuse key; it is NULL without a reuse key.
	Scope *string `json:"scope,omitempty" gorm:"column:scope;type:text;uniqueIndex:idx_agent_session_key,priority:1"`
	// Key is the reuse key within the scope; it is NULL without a reuse key.
	Key *string `json:"key,omitempty" gorm:"column:session_key;type:text;uniqueIndex:idx_agent_session_key,priority:2"`
	// LastSeq is the highest committed entry sequence number.
	LastSeq int64 `json:"lastSeq" gorm:"column:last_seq;type:bigint;not null"`
	// CompactionID identifies the latest successful compaction; when empty, original messages are used.
	CompactionID base.AgentEntryID `json:"compactionID" gorm:"column:compaction_id;type:text"`
	// CreatedAt is the creation time in UTC.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	// UpdatedAt is the latest entry update time in UTC.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName returns the fixed table name.
func (Session) TableName() string { return "agent_sessions" }
