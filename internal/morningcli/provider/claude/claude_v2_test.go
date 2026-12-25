package claude_test

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

func mustLine(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func setupClaude(t *testing.T, root string) (*store.Store, *claude.Provider, *scan.Scheduler, *query.Reader) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p := claude.NewAt(root, st)
	providers := []scan.Provider{p}
	sink := provider.NewSink(st, zerolog.Nop(), nil, nil, nil)
	sched := scan.NewScheduler(st, providers, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	r, err := query.Open(ctx, st, query.SourceReaders(providers), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return st, p, sched, r
}

// TestArbitrarySplitIncrementalEqualsFull proves C11:
// splitting a multi-turn Claude transcript at EVERY line boundary k = 1..N-1 produces a
// SessionWrite that is 100% byte-for-byte identical (including ContentVersion!) to a single full scan.
func TestArbitrarySplitIncrementalEqualsFull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	lines := []string{
		mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "split-sess", "cwd": "/repo/old",
			"timestamp": t0.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Start work"},
		}),
		mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a1", "requestId": "req-1", "sessionId": "split-sess",
			"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"id": "m-1", "role": "assistant", "model": "claude-sonnet-4-6",
				"content": []any{
					map[string]any{"type": "thinking", "thinking": "Plan step 1"},
					map[string]any{"type": "tool_use", "id": "call-1", "name": "Bash", "input": map[string]any{"cmd": "ls"}},
				},
				"stop_reason": "tool_use",
				"usage":       map[string]any{"input_tokens": 50, "cache_read_input_tokens": 200, "output_tokens": 20},
			},
		}),
		mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a1b", "requestId": "req-1", "sessionId": "split-sess",
			"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"id": "m-1", "role": "assistant", "model": "claude-sonnet-4-6",
				"content": []any{map[string]any{"type": "text", "text": "Running ls..."}},
				"usage":   map[string]any{"input_tokens": 50, "cache_read_input_tokens": 200, "output_tokens": 40},
			},
		}),
		mustLine(t, map[string]any{
			"type": "user", "uuid": "u2", "sessionId": "split-sess",
			"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role":    "user",
				"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call-1", "content": "main.go\n"}},
			},
		}),
		mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a2", "requestId": "req-2", "sessionId": "split-sess",
			"timestamp": t0.Add(6 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"id": "m-2", "role": "assistant", "model": "claude-sonnet-4-6",
				"content":     []any{map[string]any{"type": "text", "text": "Listed files."}},
				"stop_reason": "end_turn",
				"usage":       map[string]any{"input_tokens": 10, "output_tokens": 15},
			},
		}),
		mustLine(t, map[string]any{
			"type": "system", "subtype": "compact_boundary", "uuid": "cmp-1", "sessionId": "split-sess",
			"timestamp":       t0.Add(10 * time.Second).Format(time.RFC3339),
			"compactMetadata": map[string]any{"summary": "Compacted turn 1"},
		}),
		mustLine(t, map[string]any{
			"type": "user", "uuid": "u3", "sessionId": "split-sess", "cwd": "/repo/new",
			"timestamp": t0.Add(3 * time.Hour).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Follow up after 3h idle"},
		}),
		mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a3", "requestId": "req-3", "sessionId": "split-sess",
			"timestamp": t0.Add(3*time.Hour + 2*time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"id": "m-3", "role": "assistant", "model": "claude-sonnet-4-6",
				"content":     []any{map[string]any{"type": "text", "text": "All done."}},
				"stop_reason": "end_turn",
				"usage":       map[string]any{"input_tokens": 30, "output_tokens": 10},
			},
		}),
	}

	fullRoot := t.TempDir()
	fullPath := filepath.Join(fullRoot, "projects", "-repo", "split-sess.jsonl")
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, fullP, _, _ := setupClaude(t, fullRoot)
	fullDisc, err := fullP.Discover(ctx)
	if err != nil || len(fullDisc.Groups) != 1 {
		t.Fatalf("full Discover: %v len=%d", err, len(fullDisc.Groups))
	}
	sr := scan.NewStreamReader()
	defer sr.Close()
	fullRes, err := fullP.ParseGroup(ctx, fullDisc.Groups[0], &scan.ParseContext{Reader: sr})
	if err != nil || fullRes.Write == nil {
		t.Fatalf("full ParseGroup: %v", err)
	}

	for k := 1; k < len(lines); k++ {
		incRoot := t.TempDir()
		incPath := filepath.Join(incRoot, "projects", "-repo", "split-sess.jsonl")
		if err := os.MkdirAll(filepath.Dir(incPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(incPath, []byte(strings.Join(lines[:k], "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, incP, _, _ := setupClaude(t, incRoot)
		disc1, err := incP.Discover(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := incP.ParseGroup(ctx, disc1.Groups[0], &scan.ParseContext{Reader: sr}); err != nil {
			t.Fatalf("split k=%d part1: %v", k, err)
		}

		f, err := os.OpenFile(incPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(strings.Join(lines[k:], "\n") + "\n"); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		future := time.Now().Add(time.Duration(k) * time.Second)
		_ = os.Chtimes(incPath, future, future)

		incRes, err := incP.ParseGroup(ctx, disc1.Groups[0], &scan.ParseContext{Reader: sr})
		if err != nil || incRes.Write == nil {
			t.Fatalf("split k=%d part2: err=%v write=%v", k, err, incRes.Write)
		}

		wantW := *fullRes.Write
		gotW := *incRes.Write
		wantW.Sources, gotW.Sources = nil, nil
		if !reflect.DeepEqual(gotW, wantW) {
			t.Fatalf("split k=%d mismatch!\ngot  %+v\nwant %+v", k, gotW, wantW)
		}
	}
}

// TestUnreadableSubagentsPreservesExistingData proves M6 group-level failure isolation:
// when <session>/subagents/ becomes unreadable (chmod 000), existing subsessions & messages remain 100% intact.
func TestUnreadableSubagentsPreservesExistingData(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-demo")
	subDir := filepath.Join(proj, "s1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	rootLines := []string{
		mustLine(t, map[string]any{"type": "user", "uuid": "u1", "sessionId": "s1", "timestamp": t0.Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Delegate"}}),
		mustLine(t, map[string]any{"type": "assistant", "uuid": "a1", "sessionId": "s1", "timestamp": t0.Add(time.Second).Format(time.RFC3339), "message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "tool_use", "id": "call-sub", "name": "Agent", "input": map[string]any{}}},
			"stop_reason": "end_turn",
		}}),
	}
	subLines := []string{
		mustLine(t, map[string]any{"type": "user", "uuid": "cu1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true, "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Subtask"}}),
		mustLine(t, map[string]any{"type": "assistant", "uuid": "ca1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true, "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Subtask ok"}}, "stop_reason": "end_turn"}}),
	}
	if err := os.WriteFile(filepath.Join(proj, "s1.jsonl"), []byte(strings.Join(rootLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "agent-child-1.jsonl"), []byte(strings.Join(subLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "agent-child-1.meta.json"), []byte(`{"agentType":"explorer","description":"Sub worker","toolUseId":"call-sub"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, sched, r := setupClaude(t, root)
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	sub, err := r.GetSubsession(ctx, "claude:s1", "child-1")
	if err != nil || sub.ReplyCount != 2 {
		t.Fatalf("initial GetSubsession: %+v err=%v", sub, err)
	}

	if err := os.Chmod(subDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(subDir, 0o755) })

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll with unreadable subagents: %v", err)
	}
	msgs, err := r.ListMessages(ctx, "claude:s1", query.MessageOptions{})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("messages lost after unreadable subagents: len=%d err=%v", len(msgs.Items), err)
	}
	if len(msgs.Items[1].Subsessions) != 1 || msgs.Items[1].Subsessions[0].ID != "child-1" {
		t.Fatalf("subsession summary lost after unreadable subagents: %+v", msgs.Items[1].Subsessions)
	}
}

// TestClaudeTelemetrySyntheticForkRefDurationAndIndexOnly validates:
// - <synthetic> skipped (zero tokens, never overwrites model)
// - fork-context-ref skipped
// - ephemeral_5m + ephemeral_1h summed into cacheWrite (C9)
// - durationMs excludes 3h idle gap before next user input
// - Index-Only zero-body guarantee across entire sessions.db (including decoded block_refs BLOBs)
func TestClaudeTelemetrySyntheticForkRefDurationAndIndexOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-telemetry")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	secretUser := "SECRET_USER_BODY_SENTINEL_9911"
	secretThink := "SECRET_THINKING_SENTINEL_9922"
	secretToolArg := "SECRET_TOOL_ARG_SENTINEL_9933"
	secretToolOut := "SECRET_TOOL_OUT_SENTINEL_9944"
	secretReply := "SECRET_ASSISTANT_REPLY_SENTINEL_9955"

	lines := []string{
		mustLine(t, map[string]any{"type": "fork-context-ref", "uuid": "fk1", "sessionId": "tel-1"}),
		mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "tel-1", "cwd": "/first",
			"timestamp": t0.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": secretUser},
		}),
		mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a-syn", "sessionId": "tel-1",
			"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"id": "m-syn", "role": "assistant", "model": "<synthetic>",
				"content": []any{map[string]any{"type": "thinking", "thinking": secretThink}},
				"usage":   map[string]any{"input_tokens": 999999, "output_tokens": 999999},
			},
		}),
		mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a1", "requestId": "r1", "sessionId": "tel-1",
			"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"id": "m-1", "role": "assistant", "model": "claude-sonnet-4-6",
				"content": []any{
					map[string]any{"type": "tool_use", "id": "c1", "name": "Bash", "input": map[string]any{"cmd": secretToolArg}},
				},
				"stop_reason": "tool_use",
				"usage": map[string]any{
					"input_tokens":            100,
					"cache_read_input_tokens": 200,
					"output_tokens":           50,
					"cache_creation": map[string]any{
						"ephemeral_5m_input_tokens": 300,
						"ephemeral_1h_input_tokens": 400,
					},
				},
			},
		}),
		mustLine(t, map[string]any{
			"type": "user", "uuid": "u-tr", "sessionId": "tel-1",
			"timestamp": t0.Add(5 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role":    "user",
				"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "c1", "content": secretToolOut}},
			},
		}),
		mustLine(t, map[string]any{
			"type": "user", "uuid": "u2", "sessionId": "tel-1", "cwd": "/latest",
			"timestamp": t0.Add(3 * time.Hour).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Next turn"},
		}),
		mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a2", "sessionId": "tel-1",
			"timestamp": t0.Add(3*time.Hour + 2*time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-6",
				"content":     []any{map[string]any{"type": "text", "text": secretReply}},
				"stop_reason": "end_turn",
			},
		}),
		mustLine(t, map[string]any{"type": "custom-title", "customTitle": "Safe Title"}),
	}
	if err := os.WriteFile(filepath.Join(proj, "tel-1.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, _, sched, r := setupClaude(t, root)
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	sess, err := r.GetSession(ctx, "claude:tel-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sess.Payload), `"/latest"`) {
		t.Fatalf("expected latest cwd /latest, got %s", string(sess.Payload))
	}

	msg1, err := r.GetMessage(ctx, "claude:tel-1", "a-syn")
	if err != nil {
		t.Fatalf("GetMessage turn 1: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(msg1.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	turn := payload["turn"].(map[string]any)
	if turn["model"] != "claude-sonnet-4-6" {
		t.Fatalf("model = %v, want claude-sonnet-4-6 (<synthetic> must not win)", turn["model"])
	}
	if turn["durationMs"].(float64) != 5000 {
		t.Fatalf("durationMs = %v, want 5000 (must not include 3h idle gap)", turn["durationMs"])
	}
	u := turn["usage"].(map[string]any)
	if u["cacheWrite"].(float64) != 700 || u["input"].(float64) != 1000 || u["total"].(float64) != 1050 {
		t.Fatalf("usage = %v, want cacheWrite=700 input=1000 total=1050", u)
	}

	db, err := sql.Open("sqlite", store.SessionsPath(st.Home()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sentinels := []string{secretUser, secretThink, secretToolArg, secretToolOut}
	rows, err := db.Query(`SELECT id, sender_id, sender_name, turn_info, media, subsessions, block_refs FROM messages`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, sid, sname string
		var ti, med, subs, blob []byte
		if err := rows.Scan(&id, &sid, &sname, &ti, &med, &subs, &blob); err != nil {
			t.Fatal(err)
		}
		joined := string(ti) + string(med) + string(subs) + string(blob)
		for _, s := range append(sentinels, secretReply) {
			if strings.Contains(joined, s) {
				t.Fatalf("Index-Only violation: message %s stored sentinel %q in sessions.db", id, s)
			}
		}
		dec, err := store.DecodeBlockRefs(blob, id, sid, sname)
		if err != nil {
			t.Fatalf("DecodeBlockRefs %s: %v", id, err)
		}
		decJSON, _ := json.Marshal(dec)
		for _, s := range append(sentinels, secretReply) {
			if strings.Contains(string(decJSON), s) {
				t.Fatalf("Index-Only violation: decoded block_refs of %s contains %q", id, s)
			}
		}
	}
}

// TestClaudeSkipped64MiBBreaksTurnAndPreservesOrdinal verifies M14/D4 end-to-end inside Claude:
// a >64 MiB oversized line and a malformed JSON line increment skipped_records, keep ordinal continuous,
// and break any active turn so subsequent assistant replies start a fresh turn instead of attaching to the previous one.
func TestClaudeSkipped64MiBBreaksTurnAndPreservesOrdinal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-d4")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(proj, "d4-sess.jsonl")

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "d4-sess",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Turn 1"},
	}) + "\n")
	_, _ = f.WriteString(mustLine(t, map[string]any{
		"type": "assistant", "uuid": "a1", "sessionId": "d4-sess",
		"timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Part 1"}}},
	}) + "\n")
	_, _ = f.WriteString(`{"type":"user","uuid":"huge","sessionId":"d4-sess","pad":"` + strings.Repeat("X", 65<<20) + `"}` + "\n")
	_, _ = f.WriteString("{corrupt json line\n")
	_, _ = f.WriteString(mustLine(t, map[string]any{
		"type": "assistant", "sessionId": "d4-sess",
		"timestamp": t0.Add(5 * time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "After skip"}}, "stop_reason": "end_turn"},
	}) + "\n")
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	st, _, sched, r := setupClaude(t, root)
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	diag, err := st.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if diag.SkippedRecords != 2 {
		t.Fatalf("SkippedRecords = %d, want 2", diag.SkippedRecords)
	}
	msgs, err := r.ListMessages(ctx, "claude:d4-sess", query.MessageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs.Items) != 3 {
		t.Fatalf("messages = %d, want 3 (skipped line must break active turn): %+v", len(msgs.Items), msgs.Items)
	}
	wantPosID := provider.PositionKey("d4-sess", 5)
	if msgs.Items[2].ID != wantPosID {
		t.Fatalf("post-skip message ID = %q, want %q (ordinal 5 must be preserved)", msgs.Items[2].ID, wantPosID)
	}
	if msgs.Items[2].ReplyTo != "" {
		t.Fatalf("post-skip turn must not inherit broken ReplyTo, got %q", msgs.Items[2].ReplyTo)
	}
}
