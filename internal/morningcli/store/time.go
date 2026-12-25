package store

import "time"

// TimeToUnixNano converts a time.Time to UTC Unix nanoseconds, mapping zero time explicitly to 0.
// Go's time.Time{}.UnixNano() is undefined and never equals 0, so all SQLite reads/writes and cursors must use this helper.
func TimeToUnixNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixNano()
}

// UnixNanoToTime converts UTC Unix nanoseconds back to UTC time.Time, mapping 0 explicitly to time.Time{}.
func UnixNanoToTime(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}
