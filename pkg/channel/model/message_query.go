package model

import (
	"fmt"
	"time"
)

// MessageQuery uses a [start,end) time range; dates are interpreted as local midnight.
type MessageQuery struct {
	// SessionID is the original session ID, scoped to the current Channel.
	SessionID string `json:"sessionID"`

	// SubsessionID selects one thread; empty reads the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// Start is the inclusive lower time bound in RFC3339 or YYYY-MM-DD format; omission leaves it unbounded.
	Start string `json:"start,omitempty"`

	// End is the exclusive upper time bound in RFC3339 or YYYY-MM-DD format; omission leaves it unbounded.
	End string `json:"end,omitempty"`

	// After is the exclusive lower bound, mutually exclusive with Before.
	After string `json:"after,omitempty"`
	// Before is the exclusive upper bound; END selects the last page.
	Before string `json:"before,omitempty"`

	// Limit is the number of items per page; zero defaults to 100, with a maximum of 500.
	Limit int `json:"limit,omitzero"`

	// Type exactly matches the message category; omission leaves it unrestricted.
	Type string `json:"type,omitempty"`

	// SenderID exactly matches the source sender ID; omission leaves it unrestricted.
	SenderID string `json:"senderID,omitempty"`
}

// TimeRange parses time bounds; zero time means unspecified and is not filled with the current time.
func (q MessageQuery) TimeRange() (start, end time.Time, err error) {
	parse := func(raw string) (time.Time, error) {
		if raw == "" {
			return time.Time{}, nil
		}
		layout := time.RFC3339Nano
		if len(raw) == len(time.DateOnly) {
			layout = time.DateOnly
		}
		value, err := time.ParseInLocation(layout, raw, time.Local)
		if err != nil || value.Year() < 1 || value.Year() > 9999 {
			return time.Time{}, fmt.Errorf("time must be RFC3339 or YYYY-MM-DD, between years 1 and 9999")
		}
		return value, nil
	}
	if start, err = parse(q.Start); err != nil {
		return
	}
	if end, err = parse(q.End); err != nil {
		return
	}
	if q.Start != "" && q.End != "" && !start.Before(end) {
		err = fmt.Errorf("start must be before end")
	}
	return
}

// MessageSearchQuery searches messages within one session or across all sessions of a Channel by literal substring.
type MessageSearchQuery struct {
	// Keyword is the required literal substring (1..4096 characters).
	Keyword string `json:"keyword"`

	// SessionID optionally narrows the search to one source session.
	SessionID string `json:"sessionID,omitempty"`

	// SubsessionID optionally narrows the search to one thread within SessionID.
	SubsessionID string `json:"subsessionID,omitempty"`

	// SenderID optionally matches the source sender ID exactly.
	SenderID string `json:"senderID,omitempty"`

	// Start is the inclusive lower time bound in RFC3339 or YYYY-MM-DD format; omission leaves it unbounded.
	Start string `json:"start,omitempty"`

	// End is the exclusive upper time bound in RFC3339 or YYYY-MM-DD format; omission leaves it unbounded.
	End string `json:"end,omitempty"`

	// Type optionally matches the standard message category exactly.
	Type string `json:"type,omitempty"`

	// After is the opaque cursor for continuing forward; mutually exclusive with Before.
	After string `json:"after,omitempty"`

	// Before is the opaque cursor for continuing backward; mutually exclusive with After.
	Before string `json:"before,omitempty"`

	// Limit is the maximum number of items per page (1..500); zero uses the source default.
	Limit int `json:"limit,omitzero"`
}

// TimeRange parses time bounds using the same rules as MessageQuery.
func (q MessageSearchQuery) TimeRange() (start, end time.Time, err error) {
	return (MessageQuery{Start: q.Start, End: q.End}).TimeRange()
}
