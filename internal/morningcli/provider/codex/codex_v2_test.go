package codex_test

import (
	"bytes"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/codex"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

const testPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAFgwJ/lK3VAAAAAElFTkSuQmCC"

func mustLine(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
}

type harness struct {
	home   string
	root   string
	store  *store.Store
	prov   *codex.Provider
	sched  *scan.Scheduler
	reader *query.Reader
	sink   *provider.Sink
}

func newHarness(t *testing.T, root string, online func() bool, onlineAt func() time.Time, pub provider.Publisher) *harness {
	t.Helper()
	ctx := t.Context()
	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "codex"})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	prov := codex.NewAt(root, st)
	sink := provider.NewSink(st, zerolog.Nop(), online, onlineAt, pub)
	provs := []scan.Provider{prov}
	sched := scan.NewScheduler(st, provs, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	reader, err := query.Open(ctx, st, query.SourceReaders(provs), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		_ = st.Close()
		t.Fatalf("query.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = st.Close()
	})
	return &harness{home: home, root: root, store: st, prov: prov, sched: sched, reader: reader, sink: sink}
}

func dumpOwnerState(t *testing.T, h *harness, ownerID string) string {
	t.Helper()
	ctx := t.Context()
	sess, err := h.reader.GetSession(ctx, ownerID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	msgs, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 100})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	subs := make(map[string][]channelmodel.Submessage)
	for _, m := range msgs.Items {
		if m.SubmessageCount > 0 {
			p, err := h.reader.ListSubmessages(ctx, ownerID, m.ID, query.PageOptions{Limit: 100})
			if err != nil {
				t.Fatalf("ListSubmessages(%s): %v", m.ID, err)
			}
			subs[m.ID] = p.Items
		}
	}
	db, err := sql.Open("sqlite", store.SessionsPath(h.home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	type dbMsg struct {
		ID             string
		ContentVersion []byte
		TurnInfo       []byte
		BlockRefs      []byte
	}
	rows, err := db.QueryContext(ctx, `SELECT m.id, m.content_version, m.turn_info, m.block_refs FROM messages m JOIN sessions s ON s.pk = m.session_pk WHERE s.id = ? ORDER BY m.id`, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var rawMsgs []dbMsg
	for rows.Next() {
		var dm dbMsg
		if err := rows.Scan(&dm.ID, &dm.ContentVersion, &dm.TurnInfo, &dm.BlockRefs); err != nil {
			t.Fatal(err)
		}
		rawMsgs = append(rawMsgs, dm)
	}
	snapshot := map[string]any{
		"session":  sess,
		"messages": msgs.Items,
		"subs":     subs,
		"raw":      rawMsgs,
	}
	out, err := json.Marshal(snapshot, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestC11ArbitrarySplitIncrementalEqualsFull verifies that splitting a multi-turn Codex rollout at ANY line
// boundary k (cold scan [0..k] + warm trailing append [k..N]) produces 100% byte-identical projections,
// ContentVersion, and block_refs compared to a single offset-0 full scan.
func TestC11ArbitrarySplitIncrementalEqualsFull(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	exitZero := int64(0)
	lines := []string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "ordinal": 0, "type": "session_meta", "payload": map[string]any{"id": "cx-split", "cwd": "/work/repo", "title": "Split Test"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "ordinal": 1, "type": "turn_context", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "model": "gpt-5.3-codex"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "ordinal": 2, "type": "event_msg", "turn_id": "t1", "payload": map[string]any{"type": "task_started", "turn_id": "t1"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "ordinal": 3, "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Check repo"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "ordinal": 4, "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "reasoning", "id": "r1", "summary": []any{map[string]any{"type": "summary_text", "text": "Inspect files"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "ordinal": 5, "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "function_call", "call_id": "c1", "name": "exec_command", "arguments": `{"cmd":"go test ./..."}`}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "ordinal": 6, "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "function_call_output", "call_id": "c1", "output": "PASS"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "ordinal": 7, "type": "event_msg", "turn_id": "t1", "payload": map[string]any{"type": "item_completed", "turn_id": "t1", "item": map[string]any{"type": "commandExecution", "id": "cmd1", "command": "ls -la", "cwd": "/work/repo", "status": "completed", "durationMs": 42, "exitCode": exitZero, "aggregatedOutput": "ok"}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "ordinal": 8, "type": "event_msg", "turn_id": "t1", "payload": map[string]any{"type": "token_count", "turn_id": "t1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 1000, "cached_input_tokens": 800, "cache_write_input_tokens": 100, "output_tokens": 50, "reasoning_output_tokens": 10}, "last_token_usage": map[string]any{"input_tokens": 1000, "cached_input_tokens": 800, "cache_write_input_tokens": 100, "output_tokens": 50, "reasoning_output_tokens": 10}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(7 * time.Second).Format(time.RFC3339), "ordinal": 9, "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Turn 1 done."}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(8 * time.Second).Format(time.RFC3339), "ordinal": 10, "type": "event_msg", "turn_id": "t1", "payload": map[string]any{"type": "task_complete", "turn_id": "t1"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "ordinal": 11, "type": "turn_context", "turn_id": "t2", "payload": map[string]any{"turn_id": "t2", "model": "gpt-5.3-codex"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "ordinal": 12, "type": "event_msg", "turn_id": "t2", "payload": map[string]any{"type": "task_started", "turn_id": "t2"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "ordinal": 13, "type": "response_item", "turn_id": "t2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Second step"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(22 * time.Second).Format(time.RFC3339), "ordinal": 14, "type": "token_usage_record", "turn_id": "t2", "payload": map[string]any{"turn_id": "t2", "total_token_usage": map[string]any{"input_tokens": 1400, "cached_input_tokens": 1000, "cache_write_input_tokens": 100, "output_tokens": 80, "reasoning_output_tokens": 15}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(23 * time.Second).Format(time.RFC3339), "ordinal": 15, "type": "compacted", "turn_id": "t2", "payload": map[string]any{"turn_id": "t2", "message": "Compacted turn 2"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(24 * time.Second).Format(time.RFC3339), "ordinal": 16, "type": "response_item", "turn_id": "t2", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Turn 2 done."}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(25 * time.Second).Format(time.RFC3339), "ordinal": 17, "type": "event_msg", "turn_id": "t2", "payload": map[string]any{"type": "task_complete", "turn_id": "t2"}}),
	}

	fullRoot := t.TempDir()
	fullPath := filepath.Join(fullRoot, "sessions", "2026", "01", "01", "rollout-2026-01-01T10-00-00-cx-split.jsonl")
	writeFile(t, fullPath, []byte(strings.Join(lines, "\n")+"\n"))
	fullH := newHarness(t, fullRoot, nil, nil, nil)
	if err := fullH.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatalf("full Poll: %v", err)
	}
	want := dumpOwnerState(t, fullH, "codex:cx-split")

	for k := 1; k < len(lines); k++ {
		t.Run(strconv.Itoa(k), func(t *testing.T) {
			t.Parallel()
			incRoot := t.TempDir()
			incPath := filepath.Join(incRoot, "sessions", "2026", "01", "01", "rollout-2026-01-01T10-00-00-cx-split.jsonl")
			writeFile(t, incPath, []byte(strings.Join(lines[:k], "\n")+"\n"))
			incH := newHarness(t, incRoot, nil, nil, nil)
			if err := incH.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
				t.Fatalf("k=%d initial Poll: %v", k, err)
			}
			appendFile(t, incPath, []byte(strings.Join(lines[k:], "\n")+"\n"))
			if err := incH.sched.PollHotFiles(t.Context(), "codex", []string{incPath}); err != nil {
				t.Fatalf("k=%d PollHotFiles: %v", k, err)
			}
			got := dumpOwnerState(t, incH, "codex:cx-split")
			if got != want {
				t.Fatalf("split k=%d mismatch!\nwant: %s\ngot:  %s", k, want, got)
			}
		})
	}
}

// TestM5ConnectedComponentAndLateParentAtomicReRooting verifies connected-component subagent assembly
// (root + child + grandchild -> 1 owner) AND late-arriving parent atomic same-transaction re-rooting.
func TestM5ConnectedComponentAndLateParentAtomicReRooting(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "01", "01")

	childPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-05-child-1.jsonl")
	writeFile(t, childPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "child-1", "cwd": "/work/repo", "title": "Child Worker"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child task"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(7 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child done"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(8 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "ct1", "payload": map[string]any{"type": "task_complete", "turn_id": "ct1"}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reader.GetSession(t.Context(), "codex:child-1"); err != nil {
		t.Fatalf("expected standalone codex:child-1 before parent arrives: %v", err)
	}

	parentPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-00-parent-1.jsonl")
	writeFile(t, parentPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "parent-1", "cwd": "/work/repo", "title": "Parent Root"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "task_started", "turn_id": "pt1"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Start parent"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "subAgentActivity", "id": "act1", "kind": "started", "agentThreadId": "child-1"}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(9 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Parent done"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "task_complete", "turn_id": "pt1"}}),
	}, "\n")+"\n"))
	grandPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-06-grand-1.jsonl")
	writeFile(t, grandPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "grand-1", "cwd": "/work/repo", "source": map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "child-1", "agent_nickname": "grand"}}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(7 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "gt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Grand task"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(8 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "gt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Grand done"}}}}),
	}, "\n")+"\n"))
	createStateDB(t, filepath.Join(root, "state.sqlite"), "DELETE", []stateRow{
		{id: "child-1", parent: "parent-1", title: "Child Worker", cwd: "/work/repo"},
	})

	if err := h.sched.PollHotFiles(t.Context(), "codex", []string{filepath.Join(root, "state.sqlite")}); err != nil {
		t.Fatalf("PollHotFiles re-root: %v", err)
	}

	sessions, err := h.reader.ListSessions(t.Context(), query.SessionOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions.Items) != 1 || sessions.Items[0].ID != "codex:parent-1" {
		t.Fatalf("sessions after re-root = %+v, want ONLY codex:parent-1 (codex:child-1 must be atomically removed)", sessions.Items)
	}
	if _, err := h.reader.GetSession(t.Context(), "codex:child-1"); err == nil {
		t.Fatal("old standalone owner codex:child-1 still exists after re-rooting")
	}
	sub, err := h.reader.GetSubsession(t.Context(), "codex:parent-1", "child-1")
	if err != nil || sub.Name != "Child Worker" || sub.ReplyCount != 2 {
		t.Fatalf("child subsession = %+v, err=%v", sub, err)
	}
}

// TestM6UnreadableSiblingAndFIFOPreservesProjection verifies group-level failure isolation (M6).
func TestM6UnreadableSiblingAndFIFOPreservesProjection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod/mkfifo required")
	}
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "01", "01")

	rootPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-00-r1.jsonl")
	childPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-02-c1.jsonl")
	writeFile(t, rootPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "r1", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Hello"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "t1", "payload": map[string]any{"type": "item_completed", "turn_id": "t1", "item": map[string]any{"type": "subAgentActivity", "id": "a1", "kind": "started", "agentThreadId": "c1"}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Root reply"}}}}),
	}, "\n")+"\n"))
	writeFile(t, childPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "c1", "cwd": "/work", "source": map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "r1", "agent_nickname": "sub"}}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Sub task"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Sub reply"}}}}),
	}, "\n")+"\n"))

	fifoPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-09-fifo-1.jsonl")
	_ = testutil.Mkfifo(t, fifoPath, 0o600)

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reader.GetSubsession(t.Context(), "codex:r1", "c1"); err != nil {
		t.Fatalf("initial subsession missing: %v", err)
	}

	if err := os.Chmod(childPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(childPath, 0o600) })

	appendFile(t, rootPath, []byte(
		mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Turn 2 while child blocked"}}}})+"\n",
	))
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	msgs, err := h.reader.ListMessages(t.Context(), "codex:r1", query.MessageOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages after blocked sibling: %v", err)
	}
	if len(msgs.Items) != 2 {
		t.Fatalf("expected preserved 2 messages while child unreadable, got %d", len(msgs.Items))
	}
	if len(msgs.Items[1].Subsessions) != 1 || msgs.Items[1].Subsessions[0].ID != "c1" {
		t.Fatalf("existing subsession summary was lost during blocked commit: %+v", msgs.Items[1].Subsessions)
	}

	if err := os.Chmod(childPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reader.GetSubsession(t.Context(), "codex:r1", "c1"); err != nil {
		t.Fatalf("subsession after recovery: %v", err)
	}
	msgs, err = h.reader.ListMessages(t.Context(), "codex:r1", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 4 {
		t.Fatalf("after recovery messages = %d (err=%v), want 4", len(msgs.Items), err)
	}
}

type recordedEvt struct {
	ownerID string
	kind    store.EventKind
	msgID   string
}

type capturePub struct {
	mu   sync.Mutex
	evts []recordedEvt
}

func (p *capturePub) Publish(_ context.Context, _, ownerID string, kind store.EventKind, snap []byte) error {
	var m channelmodel.Message
	_ = json.Unmarshal(snap, &m)
	p.mu.Lock()
	p.evts = append(p.evts, recordedEvt{ownerID: ownerID, kind: kind, msgID: m.ID})
	p.mu.Unlock()
	return nil
}

// TestM7TelemetryTokenCounterHistoryBaseAndForkDeduction verifies all M7 & M2 Codex telemetry invariants.
func TestM7TelemetryTokenCounterHistoryBaseAndForkDeduction(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "01", "01")

	writeFile(t, filepath.Join(dayDir, "rollout-2026-01-01T10-00-00-hist-base.jsonl"), []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "hist-base", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(time.Second).Format(time.RFC3339), "type": "history_base", "payload": map[string]any{"base_id": "base-0"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ht1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "should not appear"}}}}),
	}, "\n")+"\n"))

	exitFail := int64(2)
	parentPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-00-parent-tok.jsonl")
	writeFile(t, parentPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "parent-tok", "cwd": "/work", "model": "gpt-5.3-codex"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "event_msg", "payload": map[string]any{"type": "token_count", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 100, "cached_input_tokens": 40, "cache_write_input_tokens": 10, "output_tokens": 20, "reasoning_output_tokens": 5}, "last_token_usage": map[string]any{"input_tokens": 100, "cached_input_tokens": 40, "cache_write_input_tokens": 10, "output_tokens": 20, "reasoning_output_tokens": 5}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "task_started", "turn_id": "pt1"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Parent question"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "token_count", "turn_id": "pt1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 100, "cached_input_tokens": 40, "cache_write_input_tokens": 10, "output_tokens": 20, "reasoning_output_tokens": 5}, "last_token_usage": map[string]any{"input_tokens": 100, "cached_input_tokens": 40, "cache_write_input_tokens": 10, "output_tokens": 20, "reasoning_output_tokens": 5}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "token_count", "turn_id": "pt1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 1000, "cached_input_tokens": 800, "cache_write_input_tokens": 100, "output_tokens": 100, "reasoning_output_tokens": 20}, "last_token_usage": map[string]any{"input_tokens": 900, "cached_input_tokens": 760, "cache_write_input_tokens": 90, "output_tokens": 80, "reasoning_output_tokens": 15}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "token_count", "turn_id": "pt1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 990, "cached_input_tokens": 795, "cache_write_input_tokens": 100, "output_tokens": 98, "reasoning_output_tokens": 19}, "last_token_usage": map[string]any{"input_tokens": 50, "cached_input_tokens": 30, "output_tokens": 10}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "commandExecution", "id": "cmd-fail", "command": "false", "cwd": "/work", "status": "completed", "durationMs": 321, "exitCode": exitFail}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(7 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Parent answer"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(9500 * time.Millisecond).Format(time.RFC3339Nano), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "task_complete", "turn_id": "pt1"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt2", "payload": map[string]any{"type": "task_started", "turn_id": "pt2"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "After reset"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(21 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt2", "payload": map[string]any{"type": "token_count", "turn_id": "pt2", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 50, "cached_input_tokens": 10, "output_tokens": 5}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(22 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt2", "payload": map[string]any{"type": "token_count", "turn_id": "pt2", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 80, "cached_input_tokens": 20, "output_tokens": 15}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(23 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt2", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "After reset done"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(24 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt2", "payload": map[string]any{"type": "task_complete", "turn_id": "pt2"}}),
	}, "\n")+"\n"))

	writeFile(t, filepath.Join(dayDir, "rollout-2026-01-01T10-01-00-fork-missing.jsonl"), []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Add(time.Minute).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "fork-missing", "forked_from_id": "nonexistent-parent", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(61 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "mt1", "payload": map[string]any{"type": "task_started", "turn_id": "mt1"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(61 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "mt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Missing parent test"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(62 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "mt1", "payload": map[string]any{"type": "token_count", "turn_id": "mt1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 200, "cached_input_tokens": 50, "output_tokens": 30}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(63 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "mt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Fallback ok"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(64 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "mt1", "payload": map[string]any{"type": "task_complete", "turn_id": "mt1"}}),
	}, "\n")+"\n"))

	onlineAt := t0.Add(5 * time.Minute)
	isOnline := false
	pub := &capturePub{}
	h := newHarness(t, root, func() bool { return isOnline }, func() time.Time { return onlineAt }, pub)
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	if _, err := h.reader.GetSession(t.Context(), "codex:hist-base"); err == nil {
		t.Fatal("unsupported history_base rollout should have been rejected")
	}

	msgs, err := h.reader.ListMessages(t.Context(), "codex:parent-tok", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 4 {
		t.Fatalf("parent-tok messages = %d (err=%v)", len(msgs.Items), err)
	}
	var p1 struct {
		Turn struct {
			Model      string `json:"model"`
			DurationMS int64  `json:"durationMs"`
			Usage      struct {
				Input      int64 `json:"input"`
				Output     int64 `json:"output"`
				CacheRead  int64 `json:"cacheRead"`
				CacheWrite int64 `json:"cacheWrite"`
				Reasoning  int64 `json:"reasoning"`
				Total      int64 `json:"total"`
			} `json:"usage"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(msgs.Items[1].Payload, &p1); err != nil {
		t.Fatal(err)
	}
	if p1.Turn.Model != "gpt-5.3-codex" || msgs.Items[1].SenderName != "gpt-5.3-codex" || p1.Turn.DurationMS != 7500 ||
		p1.Turn.Usage.Input != 1000 || p1.Turn.Usage.CacheRead != 800 || p1.Turn.Usage.CacheWrite != 100 ||
		p1.Turn.Usage.Output != 100 || p1.Turn.Usage.Reasoning != 20 || p1.Turn.Usage.Total != 1100 {
		t.Fatalf("pt1 telemetry mismatch: %+v sender=%q", p1.Turn, msgs.Items[1].SenderName)
	}
	subPage, err := h.reader.ListSubmessages(t.Context(), "codex:parent-tok", msgs.Items[1].ID, query.PageOptions{Limit: 10})
	if err != nil || len(subPage.Items) < 1 {
		t.Fatalf("submessages = %+v err=%v", subPage, err)
	}
	var cmdData struct {
		DurationMS int64  `json:"durationMs"`
		ExitCode   *int64 `json:"exitCode"`
	}
	if err := json.Unmarshal(subPage.Items[0].Data, &cmdData); err != nil {
		t.Fatal(err)
	}
	if subPage.Items[0].Status != "failed" || cmdData.DurationMS != 321 || cmdData.ExitCode == nil || *cmdData.ExitCode != 2 {
		t.Fatalf("commandExecution block = %+v data=%s", subPage.Items[0], subPage.Items[0].Data)
	}
	// Verify pt2 reset-without-last delta = (80-50)=30 in, (20-10)=10 cached, (15-5)=10 out, total=40!
	var p2 struct {
		Turn struct {
			Usage struct {
				Input     int64 `json:"input"`
				Output    int64 `json:"output"`
				CacheRead int64 `json:"cacheRead"`
				Total     int64 `json:"total"`
			} `json:"usage"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(msgs.Items[3].Payload, &p2); err != nil {
		t.Fatal(err)
	}
	if p2.Turn.Usage.Input != 30 || p2.Turn.Usage.CacheRead != 10 || p2.Turn.Usage.Output != 10 || p2.Turn.Usage.Total != 40 {
		t.Fatalf("pt2 reset-without-last usage = %+v, want input=30 cacheRead=10 output=10 total=40", p2.Turn.Usage)
	}

	mMsgs, err := h.reader.ListMessages(t.Context(), "codex:fork-missing", query.MessageOptions{Limit: 10})
	if err != nil || len(mMsgs.Items) != 2 {
		t.Fatalf("fork-missing messages = %d (err=%v)", len(mMsgs.Items), err)
	}

	isOnline = true
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	forkTS := onlineAt.Add(10 * time.Second)
	forkPath := filepath.Join(dayDir, "rollout-2026-01-01T10-05-10-fork-real.jsonl")
	writeFile(t, forkPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": forkTS.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "fork-real", "forked_from_id": "parent-tok", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(1 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "task_started", "turn_id": "pt1"}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Copied parent user"}}}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "token_count", "turn_id": "pt1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 1000, "cached_input_tokens": 800, "cache_write_input_tokens": 100, "output_tokens": 100, "reasoning_output_tokens": 20}, "last_token_usage": map[string]any{"input_tokens": 900, "cached_input_tokens": 760, "cache_write_input_tokens": 90, "output_tokens": 80, "reasoning_output_tokens": 15}}}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Copied parent assistant"}}}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(4 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "rollout-1", "payload": map[string]any{"turn_id": "rollout-1", "model": "gpt-5.3-codex"}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(4 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "rollout-1", "payload": map[string]any{"type": "token_count", "turn_id": "rollout-1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 100, "cached_input_tokens": 40, "cache_write_input_tokens": 10, "output_tokens": 20, "reasoning_output_tokens": 5}, "last_token_usage": map[string]any{"input_tokens": 100, "cached_input_tokens": 40, "cache_write_input_tokens": 10, "output_tokens": 20, "reasoning_output_tokens": 5}}}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(10 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "fork-own-1", "payload": map[string]any{"turn_id": "fork-own-1", "model": "gpt-5.3-codex"}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(10 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "fork-own-1", "payload": map[string]any{"type": "task_started", "turn_id": "fork-own-1"}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(10 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "fork-own-1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Fork own prompt"}}}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(12 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "fork-own-1", "payload": map[string]any{"type": "token_count", "turn_id": "fork-own-1", "info": map[string]any{"total_token_usage": map[string]any{"input_tokens": 1300, "cached_input_tokens": 900, "cache_write_input_tokens": 100, "output_tokens": 140, "reasoning_output_tokens": 25}, "last_token_usage": map[string]any{"input_tokens": 300, "cached_input_tokens": 100, "output_tokens": 40, "reasoning_output_tokens": 5}}}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(13 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "fork-own-1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Fork own answer"}}}}),
		mustLine(t, map[string]any{"timestamp": forkTS.Add(14 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "fork-own-1", "payload": map[string]any{"type": "task_complete", "turn_id": "fork-own-1"}}),
	}, "\n")+"\n"))

	if err := h.sched.PollHotFiles(t.Context(), "codex", []string{forkPath}); err != nil {
		t.Fatal(err)
	}

	fMsgs, err := h.reader.ListMessages(t.Context(), "codex:fork-real", query.MessageOptions{Limit: 10})
	if err != nil || len(fMsgs.Items) < 4 {
		t.Fatalf("fork-real messages = %d (err=%v)", len(fMsgs.Items), err)
	}
	for _, m := range fMsgs.Items {
		if m.ID == "~t.Zm9yay1yZWFs.cHQx" && strings.Contains(string(m.Payload), `"usage"`) {
			t.Fatalf("copied parent turn pt1 should have 0 usage, got %s", m.Payload)
		}
		if m.ID == "~t.Zm9yay1yZWFs.Zm9yay1vd24tMQ" {
			var fp struct {
				Turn struct {
					Usage struct {
						Input  int64 `json:"input"`
						Output int64 `json:"output"`
						Total  int64 `json:"total"`
					} `json:"usage"`
				} `json:"turn"`
			}
			_ = json.Unmarshal(m.Payload, &fp)
			if fp.Turn.Usage.Input != 300 || fp.Turn.Usage.Output != 40 || fp.Turn.Usage.Total != 340 {
				t.Fatalf("fork-own-1 usage = %+v, want 300/40/340", fp.Turn.Usage)
			}
		}
	}
	pub.mu.Lock()
	evts := append([]recordedEvt(nil), pub.evts...)
	pub.mu.Unlock()
	if len(evts) != 2 {
		t.Fatalf("expected exactly 2 created events (fork-own-1 user + turn), got %d: %+v", len(evts), evts)
	}
	for _, e := range evts {
		if e.kind != store.EventCreated || e.ownerID != "codex:fork-real" || strings.Contains(e.msgID, "cHQx") {
			t.Fatalf("unexpected fork event (copied parent segment leaked!): %+v", e)
		}
	}
}

type stateRow struct {
	id, parent, title, cwd string
	archived               int
}

func createStateDB(t *testing.T, path, mode string, rows []stateRow) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=` + mode); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, parent_thread_id TEXT, title TEXT, cwd TEXT, archived INTEGER, source TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO threads(id, parent_thread_id, title, cwd, archived, source) VALUES(?,?,?,?,?,?)`, r.id, r.parent, r.title, r.cwd, r.archived, "cli"); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "WAL" {
		_, _ = db.Exec(`PRAGMA wal_autocheckpoint=0`)
		_, _ = db.Exec(`UPDATE threads SET title = title`)
	}
	if mode != "WAL_ACTIVE" {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	return db
}

// TestM4StateSQLiteZeroSourceDirWrites verifies state*.sqlite reading with ZERO mutations in the source dir
// across all 4 WAL modes: active WAL, exited-writer WAL, no-WAL, and orphan-WAL.
func TestM4StateSQLiteZeroSourceDirWrites(t *testing.T) {
	t.Parallel()
	type dirSnap map[string][2]int64
	snapDir := func(dir string) dirSnap {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		out := make(dirSnap, len(entries))
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			out[e.Name()] = [2]int64{info.Size(), info.ModTime().UnixNano()}
		}
		return out
	}

	for _, mode := range []string{"no-wal", "active-wal", "exited-wal", "orphan-wal"} {
		t.Run(mode, func(t *testing.T) {
			t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "sessions", "2026", "01", "01", "rollout-2026-01-01T10-00-00-db-thread.jsonl"), []byte(strings.Join([]string{
				mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "db-thread"}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Hi"}}}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Hello"}}}}),
			}, "\n")+"\n"))

			dbPath := filepath.Join(root, "state_1.sqlite")
			var activeWriter *sql.DB
			switch mode {
			case "no-wal":
				createStateDB(t, dbPath, "DELETE", []stateRow{{id: "db-thread", title: "DB Title no-wal", cwd: "/work/db", archived: 1}})
			case "active-wal":
				db, err := sql.Open("sqlite", dbPath)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				_, _ = db.Exec(`PRAGMA journal_mode=WAL`)
				_, _ = db.Exec(`PRAGMA wal_autocheckpoint=0`)
				_, _ = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, parent_thread_id TEXT, title TEXT, cwd TEXT, archived INTEGER, source TEXT)`)
				_, _ = db.Exec(`INSERT INTO threads VALUES('db-thread','','DB Title active-wal','/work/db',0,'cli')`)
				activeWriter = db
			case "exited-wal":
				db, err := sql.Open("sqlite", dbPath)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = db.Exec(`PRAGMA journal_mode=WAL`)
				_, _ = db.Exec(`PRAGMA wal_autocheckpoint=0`)
				_, _ = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, parent_thread_id TEXT, title TEXT, cwd TEXT, archived INTEGER, source TEXT)`)
				_, _ = db.Exec(`INSERT INTO threads VALUES('db-thread','','DB Title exited-wal','/work/db',0,'cli')`)
				walBytes, _ := os.ReadFile(dbPath + "-wal")
				shmBytes, _ := os.ReadFile(dbPath + "-shm")
				dbBytes, _ := os.ReadFile(dbPath)
				_ = db.Close()
				writeFile(t, dbPath, dbBytes)
				if len(walBytes) > 0 {
					writeFile(t, dbPath+"-wal", walBytes)
				}
				if len(shmBytes) > 0 {
					writeFile(t, dbPath+"-shm", shmBytes)
				}
			case "orphan-wal":
				db, err := sql.Open("sqlite", dbPath)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = db.Exec(`PRAGMA journal_mode=WAL`)
				_, _ = db.Exec(`PRAGMA wal_autocheckpoint=0`)
				_, _ = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, parent_thread_id TEXT, title TEXT, cwd TEXT, archived INTEGER, source TEXT)`)
				_, _ = db.Exec(`INSERT INTO threads VALUES('db-thread','','DB Title orphan-wal','/work/db',0,'cli')`)
				walBytes, _ := os.ReadFile(dbPath + "-wal")
				dbBytes, _ := os.ReadFile(dbPath)
				_ = db.Close()
				writeFile(t, dbPath, dbBytes)
				writeFile(t, dbPath+"-wal", walBytes)
				_ = os.Remove(dbPath + "-shm")
			}
			_ = activeWriter

			before := snapDir(root)
			h := newHarness(t, root, nil, nil, nil)
			if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
				t.Fatalf("Poll (%s): %v", mode, err)
			}
			after := snapDir(root)
			if len(before) != len(after) {
				t.Fatalf("%s mutated source dir files: before=%v after=%v", mode, before, after)
			}
			for name, b := range before {
				if after[name] != b {
					t.Fatalf("%s mutated source file %s: before=%v after=%v", mode, name, b, after[name])
				}
			}

			sess, err := h.reader.GetSession(t.Context(), "codex:db-thread")
			if err != nil {
				t.Fatalf("GetSession (%s): %v", mode, err)
			}
			wantTitle := "DB Title " + mode
			if sess.Name != wantTitle {
				t.Fatalf("%s title = %q, want %q", mode, sess.Name, wantTitle)
			}
			if !strings.Contains(string(sess.Payload), `"/work/db"`) {
				t.Fatalf("%s payload missing cwd: %s", mode, sess.Payload)
			}
		})
	}
}

// TestZstdColdBuildAppendReadbackAndTwinDedup verifies .jsonl.zst cold build, multi-frame incremental append,
// Body-From-Source readback, and .jsonl/.jsonl.zst twin deduplication.
func TestZstdColdBuildAppendReadbackAndTwinDedup(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "01", "01")

	encode := func(lines []string) []byte {
		enc, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer enc.Close()
		return enc.EncodeAll([]byte(strings.Join(lines, "\n")+"\n"), nil)
	}

	zstPath := filepath.Join(dayDir, "rollout-2026-01-01T10-00-00-zst-sess.jsonl.zst")
	part1 := []string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "zst-sess", "cwd": "/work/zst", "title": "Compressed"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "zt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "First compressed"}, map[string]any{"type": "input_image", "image_url": "data:image/png;base64," + testPNGBase64}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "zt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Reply 1 compressed"}}}}),
	}
	writeFile(t, zstPath, encode(part1))

	writeFile(t, filepath.Join(dayDir, "rollout-2026-01-01T10-00-00-twin-sess.jsonl"), []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "twin-sess", "cwd": "/work/twin"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "tw1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Plain twin wins"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "tw1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Plain reply"}}}}),
	}, "\n")+"\n"))
	writeFile(t, filepath.Join(dayDir, "rollout-2026-01-01T10-00-00-twin-sess.jsonl.zst"), encode([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "twin-sess", "cwd": "/work/twin"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "tw1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "ZST twin should be ignored"}}}}),
	}))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	msgs, err := h.reader.ListMessages(t.Context(), "codex:zst-sess", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 || msgs.Items[1].Content != "Reply 1 compressed" {
		t.Fatalf("zst cold messages = %+v err=%v", msgs.Items, err)
	}
	subs, err := h.reader.ListSubmessages(t.Context(), "codex:zst-sess", msgs.Items[1].ID, query.PageOptions{Limit: 10})
	if err != nil || len(subs.Items) != 1 || subs.Items[0].Content != "Reply 1 compressed" {
		t.Fatalf("zst cold submessages = %+v err=%v", subs.Items, err)
	}
	twinMsgs, err := h.reader.ListMessages(t.Context(), "codex:twin-sess", query.MessageOptions{Limit: 10})
	if err != nil || len(twinMsgs.Items) != 2 || twinMsgs.Items[0].Content != "Plain twin wins" {
		t.Fatalf("twin messages = %+v err=%v", twinMsgs.Items, err)
	}

	part2 := []string{
		mustLine(t, map[string]any{"timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "zt2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Second compressed"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "zt2", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Reply 2 compressed"}}}}),
	}
	appendFile(t, zstPath, encode(part2))
	if err := h.sched.PollHotFiles(t.Context(), "codex", []string{zstPath}); err != nil {
		t.Fatalf("zst hot append: %v", err)
	}
	msgs, err = h.reader.ListMessages(t.Context(), "codex:zst-sess", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 4 || msgs.Items[3].Content != "Reply 2 compressed" {
		t.Fatalf("zst appended messages = %+v err=%v", msgs.Items, err)
	}
}

// TestM14TolerantSkip64MiBAndMalformedJSON verifies skipped_records++, continuous ordinal, and active-turn break.
func TestM14TolerantSkip64MiBAndMalformedJSON(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	path := filepath.Join(root, "sessions", "2026", "01", "01", "rollout-2026-01-01T10-00-00-skip-sess.jsonl")

	var buf bytes.Buffer
	buf.WriteString(mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "skip-sess", "cwd": "/work"}}) + "\n")
	buf.WriteString(mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Before skip"}}}}) + "\n")
	buf.WriteString(mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Reply 1"}}}}) + "\n")
	buf.WriteString(`{"timestamp":"2026-01-01T10:00:03Z","type":"response_item","payload":{"type":"message","role":"user","text":"`)
	buf.Write(bytes.Repeat([]byte("A"), scan.MaxRecordBytes+1024))
	buf.WriteString(`"}}` + "\n")
	buf.WriteString("{broken json\n")
	buf.WriteString(mustLine(t, map[string]any{"timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Reply after skip"}}}}) + "\n")
	writeFile(t, path, buf.Bytes())

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(t.Context(), scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	diag, err := h.store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if diag.SkippedRecords != 2 {
		t.Fatalf("SkippedRecords = %d, want 2", diag.SkippedRecords)
	}
	msgs, err := h.reader.ListMessages(t.Context(), "codex:skip-sess", query.MessageOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs.Items) != 3 || msgs.Items[1].Content != "Reply 1" || msgs.Items[2].Content != "Reply after skip" {
		t.Fatalf("messages after skip = %+v, want 3 separate messages (active turn broken on skip)", msgs.Items)
	}
}
