// Package trace stores large execution content for workflow and Agent to use separately by owner.
package trace

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Content stores immutable large execution content, read by reference in the same database as execution records.
type Content struct {
	// ID is the local content TypeID.
	ID base.TraceContentID `json:"id" gorm:"column:id;type:text;primaryKey"`

	// RunID owns program step content; empty for Agent content.
	RunID base.RunID `json:"runID" gorm:"column:run_id;type:text;index"`

	// AgentSessionID owns Agent content and is mutually exclusive with RunID.
	AgentSessionID base.AgentSessionID `json:"agentSessionID" gorm:"column:agent_session_id;type:text;index"`

	// Format is json, text, or media_refs, describing content encoding.
	Format string `json:"format" gorm:"column:format;type:text;not null"`

	// Data is complete content or serialized protocol items; raw multimodal media uses File/source references without duplicating inline binary data.
	Data string `json:"data" gorm:"column:data;type:text;not null"`

	// Bytes is the UTF-8 byte count of Data for list size estimates, not a version or fingerprint.
	Bytes int64 `json:"bytes" gorm:"column:bytes;type:bigint;not null"`

	// CreatedAt is the local creation time in UTC.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName returns the fixed table name.
func (Content) TableName() string { return "trace_contents" }
