package model

import "time"

// TimeRange is a half-open interval [Start, End), with times stored and compared in UTC.
// Callers use it for offset-bearing source ranges; operations run in Go without database access.
type TimeRange struct {
	// Start is the inclusive range start.
	Start time.Time `json:"start"`
	// End is the exclusive range end; the range is empty when End is no later than Start.
	End time.Time `json:"end"`
}

// MaterialWindow is a per-source incremental window frozen by the host for message, cron, and interval invocations.
// When AfterMsgID is non-empty, messages at Start up to and including AfterMsgID are excluded so incremental runs
// starting at LastProcessedAt never re-process the boundary message.
type MaterialWindow struct {
	// Start is the range start; when paired with AfterMsgID, it acts as a left-open boundary after AfterMsgID.
	Start time.Time `json:"start"`
	// End is the range end.
	End time.Time `json:"end"`
	// AfterMsgID excludes the already-processed boundary message at Start; omitted on initial windows.
	AfterMsgID string `json:"afterMsgID,omitempty"`
	// EndMsgID records the boundary end message ID when known for watermark advancement.
	EndMsgID string `json:"endMsgID,omitempty"`
}
