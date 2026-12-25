package model

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// MaxChannelTaskBodyBytes is the maximum byte length for a Channel task snapshot JSON payload.
	MaxChannelTaskBodyBytes = 1 << 20
	// MaxChannelTasks is the maximum number of tasks in one Channel task snapshot.
	MaxChannelTasks = 64
)

// ChannelTask is transient work on one Channel connection; it has no persistence mapping.
type ChannelTask struct {
	// ID identifies work within the current list.
	ID string
	// Type is the uninterpreted source identifier.
	Type string
	// Title is the source display label.
	Title string
	// State is pending, running, succeeded, failed, or cancelled.
	State string
	// HasProgress distinguishes absent progress from zero progress.
	HasProgress bool
	// Current is the completed amount when HasProgress is true.
	Current float64
	// HasTotal distinguishes an unknown total from a known zero total.
	HasTotal bool
	// Total is the expected amount when HasTotal is true.
	Total float64
	// Unit labels progress amounts.
	Unit string
	// Message is the source status or error summary.
	Message string
	// StartedAt is the source declaration time, including queued time.
	StartedAt time.Time
	// UpdatedAt is the source's latest change time.
	UpdatedAt time.Time
}

type channelTaskProgressWire struct {
	Current *float64 `json:"current"`
	Total   *float64 `json:"total,omitempty"`
	Unit    string   `json:"unit,omitempty"`
}

type channelTaskWire struct {
	ID        string                   `json:"id"`
	Type      string                   `json:"type"`
	Title     string                   `json:"title"`
	State     string                   `json:"state"`
	Progress  *channelTaskProgressWire `json:"progress,omitempty"`
	Message   string                   `json:"message,omitempty"`
	StartedAt time.Time                `json:"startedAt"`
	UpdatedAt time.Time                `json:"updatedAt"`
}

type channelTasksWire struct {
	Items *[]*channelTaskWire `json:"items"`
}

// ParseChannelTasksJSON decodes and validates one Channel task snapshot JSON object.
// It is the single shared admission decoder for both HTTP and stdio task reports.
func ParseChannelTasksJSON(raw []byte) ([]ChannelTask, error) {
	if len(raw) > MaxChannelTaskBodyBytes {
		return nil, errors.ErrInvalidArgument.New("Task report exceeds 1 MiB.")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.ErrInvalidArgument.New("Invalid task list.")
	}
	var req channelTasksWire
	if err := json.Unmarshal(trimmed, &req, json.RejectUnknownMembers(true), jsontext.AllowDuplicateNames(false)); err != nil || req.Items == nil || len(*req.Items) > MaxChannelTasks {
		return nil, errors.ErrInvalidArgument.New("Invalid task list.")
	}
	items := make([]ChannelTask, 0, len(*req.Items))
	seen := make(map[string]bool, len(*req.Items))
	for _, v := range *req.Items {
		if v == nil {
			return nil, errors.ErrInvalidArgument.New("Invalid task list.")
		}
		switch v.State {
		case "pending", "running", "succeeded", "failed", "cancelled":
		default:
			return nil, errors.ErrInvalidArgument.New("Invalid task state.")
		}
		for _, f := range []struct {
			value    string
			limit    int
			required bool
		}{{v.ID, 128, true}, {v.Type, 64, true}, {v.Title, 256, true}, {v.Message, 1024, false}} {
			if !validChannelTaskField(f.value, f.limit, f.required) {
				return nil, errors.ErrInvalidArgument.New("Invalid task text or byte length.")
			}
		}
		if seen[v.ID] || v.StartedAt.IsZero() || v.UpdatedAt.IsZero() || v.UpdatedAt.Before(v.StartedAt) {
			return nil, errors.ErrInvalidArgument.New("Task IDs must be unique and timestamps ordered.")
		}
		seen[v.ID] = true
		item := ChannelTask{
			ID:        v.ID,
			Type:      v.Type,
			Title:     v.Title,
			State:     v.State,
			Message:   v.Message,
			StartedAt: v.StartedAt.UTC(),
			UpdatedAt: v.UpdatedAt.UTC(),
		}
		if p := v.Progress; p != nil {
			if p.Current == nil || *p.Current < 0 || math.IsNaN(*p.Current) || math.IsInf(*p.Current, 0) ||
				!validChannelTaskField(p.Unit, 32, false) ||
				p.Total != nil && (*p.Total < 0 || math.IsNaN(*p.Total) || math.IsInf(*p.Total, 0)) {
				return nil, errors.ErrInvalidArgument.New("Invalid task progress.")
			}
			item.HasProgress, item.Current, item.Unit = true, *p.Current, p.Unit
			if p.Total != nil {
				item.HasTotal, item.Total = true, *p.Total
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func validChannelTaskField(v string, limit int, required bool) bool {
	return len(v) <= limit && utf8.ValidString(v) && !strings.ContainsRune(v, 0) && (!required || strings.TrimSpace(v) != "")
}
