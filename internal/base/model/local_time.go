package model

import (
	json "encoding/json/v2"
	"time"
)

// LocalTimes defines time output for public JSON: nonzero time.Time values (including pointers) use the process time.Local
// and RFC3339Nano with an offset; zero values use 0001-01-01T00:00:00Z, and omitzero still omits values according to IsZero.
// It is only for outbound output, not storage, cursors, or inbound parsing.
var LocalTimes = json.WithMarshalers(json.MarshalFunc(func(t time.Time) ([]byte, error) {
	if t.IsZero() {
		return json.Marshal(time.Time{})
	}
	return json.Marshal(t.Local())
}))

// LocalTime converts nonzero times to time.Local and preserves the canonical zero time for output not encoded through LocalTimes.
func LocalTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.Local()
}
