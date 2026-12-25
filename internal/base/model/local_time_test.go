package model

import (
	json "encoding/json/v2"
	"testing"
	"time"
)

// useShanghai fixes time.Local; callers must not run in parallel.
func useShanghai(t *testing.T) {
	t.Helper()
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	previous := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = previous })
}

// TestLocalTimesEmitsLocalOffset runs serially because it changes time.Local.
func TestLocalTimesEmitsLocalOffset(t *testing.T) {
	useShanghai(t)
	at := time.Date(2026, 10, 20, 15, 58, 15, 0, time.UTC)
	type value struct {
		At      time.Time  `json:"at"`
		Ptr     *time.Time `json:"ptr,omitzero"`
		Nil     *time.Time `json:"nil,omitzero"`
		Omitted time.Time  `json:"omitted,omitzero"`
		Zero    time.Time  `json:"zero"`
		Any     any        `json:"any"`
	}
	raw, err := json.Marshal(value{At: at, Ptr: &at, Any: map[string]any{"t": at}}, LocalTimes)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"at":"2026-10-20T23:58:15+08:00","ptr":"2026-10-20T23:58:15+08:00","zero":"0001-01-01T00:00:00Z","any":{"t":"2026-10-20T23:58:15+08:00"}}`
	if string(raw) != want {
		t.Fatalf("got %s\nwant %s", raw, want)
	}
	if got := LocalTime(time.Time{}); !got.IsZero() || got.Location() != time.UTC {
		t.Fatalf("zero changed: %v", got)
	}
}
