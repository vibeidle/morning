package http

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// ChannelTasksReq replaces the entire current task list; no Channel identity is accepted in the body.
type ChannelTasksReq struct {
	// Items is the complete list, at most 64 entries with unique IDs; [] clears it.
	Items []ChannelTaskResp `json:"items" binding:"required,max=64,dive" maxItems:"64"`
}

// ChannelTasksResp contains transient work for a single readable Channel, in source order.
type ChannelTasksResp struct {
	// Items is the latest list, empty when disconnected or unreported; it is never persisted.
	Items []ChannelTaskResp `json:"items" binding:"required" maxItems:"64"`
}

// ChannelTaskResp describes source-reported work, accepted in snapshots and returned unchanged except time zone.
type ChannelTaskResp struct {
	// ID is unique within the Channel's current list, with 1 to 128 UTF-8 bytes.
	ID string `json:"id" binding:"required" minLength:"1" maxLength:"128"`
	// Type is an uninterpreted identifier with 1 to 64 UTF-8 bytes.
	Type string `json:"type" binding:"required" minLength:"1" maxLength:"64"`
	// Title is a display label with 1 to 256 UTF-8 bytes.
	Title string `json:"title" binding:"required" minLength:"1" maxLength:"256"`
	// State is the source state; finished tasks cannot change while retained in the list.
	State string `json:"state" binding:"required,oneof=pending running succeeded failed cancelled" enums:"pending,running,succeeded,failed,cancelled"`
	// Progress is optional; omission or null means no progress on input, and absent progress is omitted on output.
	Progress *ChannelTaskProgressResp `json:"progress,omitempty" extensions:"x-nullable"`
	// Message is a source-supplied status or error summary of at most 1024 UTF-8 bytes, without private diagnostics.
	Message string `json:"message,omitempty" maxLength:"1024"`
	// StartedAt is the source declaration time including queued time, RFC3339 with timezone and fractional seconds.
	StartedAt time.Time `json:"startedAt" binding:"required" format:"date-time"`
	// UpdatedAt is the source change time, RFC3339, no earlier than startedAt; reads use the server local timezone.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// ChannelTaskProgressResp carries nonnegative finite amounts; total may be unknown.
type ChannelTaskProgressResp struct {
	// Current is required, includes zero and may exceed a source's estimated total.
	Current *float64 `json:"current" binding:"required,gte=0" minimum:"0"`
	// Total is optional, including a known zero; omission or null on input means unknown and is omitted on output.
	Total *float64 `json:"total,omitempty" binding:"omitempty,gte=0" minimum:"0" extensions:"x-nullable"`
	// Unit is an optional label of at most 32 UTF-8 bytes.
	Unit string `json:"unit,omitempty" maxLength:"32"`
}

func channelTasksResp(items []model.ChannelTask) ChannelTasksResp {
	result := ChannelTasksResp{Items: make([]ChannelTaskResp, 0, len(items))}
	for _, v := range items {
		item := ChannelTaskResp{ID: v.ID, Type: v.Type, Title: v.Title, State: v.State, Message: v.Message, StartedAt: base.LocalTime(v.StartedAt), UpdatedAt: base.LocalTime(v.UpdatedAt)}
		if v.HasProgress {
			item.Progress = &ChannelTaskProgressResp{Current: new(v.Current), Unit: v.Unit}
			if v.HasTotal {
				item.Progress.Total = new(v.Total)
			}
		}
		result.Items = append(result.Items, item)
	}
	return result
}
