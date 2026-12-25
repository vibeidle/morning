package model

import "time"

// Task is a Channel-owned snapshot of current work, never a persisted history record.
type Task struct {
	// ID is unique within this Channel's current list, at most 128 UTF-8 bytes.
	ID string `json:"id"`
	// Type is an uninterpreted identifier of at most 64 UTF-8 bytes.
	Type string `json:"type"`
	// Title is a human-readable label of at most 256 UTF-8 bytes.
	Title string `json:"title"`
	// State is pending, running, succeeded, failed, or cancelled.
	State string `json:"state"`
	// Progress is absent when the task has no measurable progress.
	Progress *TaskProgress `json:"progress,omitempty"`
	// Message is a source-supplied summary of at most 1024 UTF-8 bytes, without private diagnostics.
	Message string `json:"message,omitempty"`
	// StartedAt is when this task was declared, including queued time.
	StartedAt time.Time `json:"startedAt"`
	// UpdatedAt is the last change time reported by the Channel.
	UpdatedAt time.Time `json:"updatedAt"`
}

// TaskProgress describes nonnegative finite progress, with an optional known total.
type TaskProgress struct {
	// Current is the amount completed, including zero.
	Current float64 `json:"current"`
	// Total is omitted when unknown; zero is a known total.
	Total *float64 `json:"total,omitempty"`
	// Unit is an optional label of at most 32 UTF-8 bytes.
	Unit string `json:"unit,omitempty"`
}
