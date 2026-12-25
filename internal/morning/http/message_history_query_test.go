package http

import (
	json "encoding/json/v2"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestMessageQueryDatesAndTotal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		start, end string
		valid      bool
	}{
		{"", "", true}, {"2026-09-01", "2026-09-02", true},
		{"2026-09-01T08:00:00+08:00", "2026-09-01T00:00:00.000000001Z", true},
		{"2026-02-30", "", false}, {"2026-09-01T00:00:00", "", false},
		{"2026-09-02", "2026-09-01", false}, {"2026-09-01", "2026-09-01", false},
	} {
		q, err := (MessageHistoryQuery{Start: tc.start, End: tc.end}).ToQuery("room")
		if (err == nil) != tc.valid {
			t.Fatalf("%+v: %v", tc, err)
		}
		if err == nil && tc.start == "2026-09-01" {
			start, err := time.Parse(time.RFC3339Nano, q.Start)
			if err != nil || !start.Equal(time.Date(2026, 9, 1, 0, 0, 0, 0, time.Local)) {
				t.Fatal(start, err)
			}
		}
	}
	if _, err := (MessageHistoryQuery{SessionID: "elsewhere"}).ToQuery("room"); err == nil {
		t.Fatal("conflicting session")
	}
	q, err := (MessageHistoryQuery{Start: "0001-01-01T00:00:00Z"}).ToQuery("room")
	if err != nil || q.Start != "0001-01-01T00:00:00Z" || q.End != "" {
		t.Fatal("explicit zero instant must remain distinct from an omitted bound", q, err)
	}
	for _, tc := range []struct {
		total *int64
		want  string
	}{{nil, `{"channelID":"","items":[],"pagination":{"has_more_before":false,"has_more_after":false}}`}, {new(int64(0)), `{"channelID":"","items":[],"pagination":{"has_more_before":false,"has_more_after":false},"total":0}`}} {
		raw, err := json.Marshal(MessagesResp{Items: []MessageResp{}, Total: tc.total})
		if err != nil || strings.TrimSpace(string(raw)) != tc.want {
			t.Fatal(string(raw), err)
		}
	}
}

// TestDateUsesMorningLocalTimezoneBeforeForwarding sets TZ in a child process to avoid racing HTTP workers on time.Local.
func TestDateUsesMorningLocalTimezoneBeforeForwarding(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	if os.Getenv("MORNING_DATE_TEST_CHILD") == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDateUsesMorningLocalTimezoneBeforeForwarding$")
		cmd.Env = append(os.Environ(), "TZ=Asia/Shanghai", "MORNING_DATE_TEST_CHILD=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("date subprocess: %v\n%s", err, output)
		}
		return
	}
	q, err := (MessageHistoryQuery{Start: "2026-09-01", End: "2026-09-02"}).ToQuery("room")
	if err != nil || q.Start != "2026-09-01T00:00:00+08:00" || q.End != "2026-09-02T00:00:00+08:00" {
		t.Fatal(q, err)
	}
}
