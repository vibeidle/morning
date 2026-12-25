package codex_test

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/codex"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
)

type recordedEvent struct {
	owner string
	kind  store.EventKind
	id    string
	text  string
}

type r2EventCollector struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (c *r2EventCollector) Publish(_ context.Context, _, owner string, kind store.EventKind, raw []byte) error {
	var m struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	_ = json.Unmarshal(raw, &m)
	c.mu.Lock()
	c.events = append(c.events, recordedEvent{owner: owner, kind: kind, id: m.ID, text: m.Content})
	c.mu.Unlock()
	return nil
}

func (c *r2EventCollector) count(kind store.EventKind) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, ev := range c.events {
		if ev.kind == kind {
			n++
		}
	}
	return n
}

func (c *r2EventCollector) all() []recordedEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]recordedEvent, len(c.events))
	copy(out, c.events)
	return out
}

type turnPayloadView struct {
	Turn struct {
		Model      string `json:"model"`
		DurationMS int64  `json:"durationMs"`
		Usage      struct {
			Input  int64 `json:"input"`
			Output int64 `json:"output"`
			Total  int64 `json:"total"`
		} `json:"usage"`
	} `json:"turn"`
}

func decodeTurnPayload(t *testing.T, raw []byte) turnPayloadView {
	t.Helper()
	var v turnPayloadView
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("unmarshal payload %s: %v", string(raw), err)
		}
	}
	return v
}

func queryInt(t *testing.T, home, q string) int {
	t.Helper()
	db, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(t.Context(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func execSessionsSQL(t *testing.T, home, stmt string) {
	t.Helper()
	db, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), stmt); err != nil {
		t.Fatal(err)
	}
}

type pausingDiscoverProvider struct {
	scan.Provider
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (p *pausingDiscoverProvider) Discover(ctx context.Context) (scan.DiscoveryResult, error) {
	res, err := p.Provider.Discover(ctx)
	p.once.Do(func() {
		close(p.entered)
		<-p.release
	})
	return res, err
}

// TestR2M1ColdRerootWriteRollbackPreservesOldChild verifies M1:
// when a cold rerooting CommitBatch fails and rolls back, the old standalone child owner and its messages
// MUST remain intact and no orphaned parent 'indexing' placeholder may remain.
func TestR2M1ColdRerootWriteRollbackPreservesOldChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

	childPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-02-child-m1.jsonl")
	writeFile(t, childPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "child-m1", "cwd": "/work", "parent_thread_id": "parent-m1"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child ask"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child answer"}}}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	msgs, err := h.reader.ListMessages(ctx, "codex:child-m1", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("initial standalone child msgs = %d err=%v, want 2", len(msgs.Items), err)
	}

	parentPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-parent-m1.jsonl")
	writeFile(t, parentPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "parent-m1", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Parent ask"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "subAgentActivity", "id": "act1", "kind": "started", "agentThreadId": "child-m1"}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Parent answer"}}}}),
	}, "\n")+"\n"))

	execSessionsSQL(t, h.home, `CREATE TRIGGER fail_msg_insert BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT, 'injected write failure'); END;`)

	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err == nil {
		t.Fatal("expected Poll to return error under RAISE(ABORT) trigger")
	}

	if idxCount := queryInt(t, h.home, `SELECT COUNT(*) FROM sessions WHERE indexing_state = 'indexing'`); idxCount != 0 {
		t.Fatalf("orphaned indexing placeholders after rollback = %d, want 0", idxCount)
	}
	if sessCount := queryInt(t, h.home, `SELECT COUNT(*) FROM sessions`); sessCount != 1 {
		t.Fatalf("sessions after rollback = %d, want 1 (only codex:child-m1)", sessCount)
	}
	msgs, err = h.reader.ListMessages(ctx, "codex:child-m1", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("child messages after rollback = %d err=%v, want 2", len(msgs.Items), err)
	}

	execSessionsSQL(t, h.home, `DROP TRIGGER fail_msg_insert;`)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("retry Poll after dropping trigger: %v", err)
	}
	if sessCount := queryInt(t, h.home, `SELECT COUNT(*) FROM sessions`); sessCount != 1 {
		t.Fatalf("sessions after recovery = %d, want 1", sessCount)
	}
	if msgCount := queryInt(t, h.home, `SELECT COUNT(*) FROM messages`); msgCount != 4 {
		t.Fatalf("messages after recovery = %d, want 4", msgCount)
	}
	if _, err := h.reader.GetSubsession(ctx, "codex:parent-m1", "child-m1"); err != nil {
		t.Fatalf("child subsession missing after recovery: %v", err)
	}
}

// TestR2M2StaleColdSweepDoesNotReinsertOldChildAfterHotReroot verifies M2:
// pausing Discover on standalone child while PollHotFiles merges parent+child must NOT leave a stale
// old-child 'indexing' placeholder when Discover resumes.
func TestR2M2StaleColdSweepDoesNotReinsertOldChildAfterHotReroot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		preIndexed bool
	}{
		{name: "after_indexed", preIndexed: true},
		{name: "fresh_cold", preIndexed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
			root := t.TempDir()
			dayDir := filepath.Join(root, "sessions", "2026", "02", "01")
			childPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-02-child-m2.jsonl")
			parentPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-parent-m2.jsonl")

			writeFile(t, childPath, []byte(strings.Join([]string{
				mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "child-m2", "cwd": "/work", "parent_thread_id": "parent-m2"}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child turn 1"}}}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child reply 1"}}}}),
			}, "\n")+"\n"))

			home := t.TempDir()
			st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			rawProv := codex.NewAt(root, st)
			if tc.preIndexed {
				preSched := scan.NewScheduler(st, []scan.Provider{rawProv}, nil, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
				if err := preSched.Poll(ctx, scan.ModeDiscovery); err != nil {
					t.Fatalf("pre-index Poll: %v", err)
				}
			}

			paused := &pausingDiscoverProvider{
				Provider: rawProv,
				entered:  make(chan struct{}),
				release:  make(chan struct{}),
			}
			sched := scan.NewScheduler(st, []scan.Provider{paused}, nil, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

			coldErrCh := make(chan error, 1)
			go func() {
				coldErrCh <- sched.Poll(ctx, scan.ModeDiscovery)
			}()

			<-paused.entered

			writeFile(t, parentPath, []byte(strings.Join([]string{
				mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "parent-m2", "cwd": "/work"}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Parent ask"}}}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "subAgentActivity", "id": "act1", "kind": "started", "agentThreadId": "child-m2"}}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Parent reply"}}}}),
			}, "\n")+"\n"))
			appendFile(t, childPath, []byte(strings.Join([]string{
				mustLine(t, map[string]any{"timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child turn 2"}}}}),
				mustLine(t, map[string]any{"timestamp": t0.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct2", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child reply 2"}}}}),
			}, "\n")+"\n"))

			if err := sched.PollHotFiles(ctx, "codex", []string{parentPath, childPath}); err != nil {
				t.Fatalf("PollHotFiles: %v", err)
			}

			close(paused.release)
			if err := <-coldErrCh; err != nil {
				t.Fatalf("cold Poll: %v", err)
			}

			if sessCount := queryInt(t, home, `SELECT COUNT(*) FROM sessions`); sessCount != 1 {
				t.Fatalf("sessions = %d, want ONLY 1 (codex:parent-m2)", sessCount)
			}
			if idxCount := queryInt(t, home, `SELECT COUNT(*) FROM sessions WHERE indexing_state = 'indexing'`); idxCount != 0 {
				t.Fatalf("indexing placeholders = %d, want 0", idxCount)
			}
			if msgCount := queryInt(t, home, `SELECT COUNT(*) FROM messages`); msgCount != 6 {
				t.Fatalf("messages = %d, want 6", msgCount)
			}
			if subCount := queryInt(t, home, `SELECT COUNT(*) FROM subsessions`); subCount != 1 {
				t.Fatalf("subsessions = %d, want 1", subCount)
			}
		})
	}
}

// TestR2M3RerootDoesNotReemitChildMessagesAsCreated verifies M3:
// rerooting an already-published standalone child under a newly arriving parent must NOT re-emit
// the child's existing message IDs as message.created, while genuine new messages still emit created.
func TestR2M3RerootDoesNotReemitChildMessagesAsCreated(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	onlineAt := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

	pub := &r2EventCollector{}
	h := newHarness(t, root, func() bool { return true }, func() time.Time { return onlineAt }, pub)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	childPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-10-child-m3.jsonl")
	writeFile(t, childPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(10 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "child-m3", "cwd": "/work", "parent_thread_id": "parent-m3"}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "id": "cu1", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child prompt"}}}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(12 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "id": "ca1", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child answer"}}}}),
	}, "\n")+"\n"))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if got := pub.count(store.EventCreated); got != 2 {
		t.Fatalf("created after standalone child = %d, want 2 (events=%+v)", got, pub.all())
	}

	parentPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-20-parent-m3.jsonl")
	writeFile(t, parentPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(20 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "parent-m3", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(21 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "id": "pu1", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Parent prompt"}}}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(22 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "subAgentActivity", "id": "act1", "kind": "started", "agentThreadId": "child-m3"}}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(23 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "id": "pa1", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Parent answer"}}}}),
	}, "\n")+"\n"))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if got := pub.count(store.EventCreated); got != 4 {
		t.Fatalf("total created after reroot = %d, want 4 (no duplicate child created; events=%+v)", got, pub.all())
	}

	appendFile(t, childPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(30 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct2", "payload": map[string]any{"type": "message", "id": "cu2", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Follow up"}}}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(31 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct2", "payload": map[string]any{"type": "message", "id": "ca2", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Follow up reply"}}}}),
	}, "\n")+"\n"))
	if err := h.sched.PollHotFiles(ctx, "codex", []string{childPath}); err != nil {
		t.Fatal(err)
	}
	if got := pub.count(store.EventCreated); got != 6 {
		t.Fatalf("total created after genuine append = %d, want 6 (events=%+v)", got, pub.all())
	}
}

// TestR2M4UnchangedFastPathVerifiesMembersAndOwnership verifies both M4 directions:
// ColdMemberDeleted (evict root LRU + delete child -> drops to 2 msgs / 0 subsessions)
// and RestoreParent (standalone child -> merge with parent -> delete parent -> cleanly restores standalone child with 2 msgs).
func TestR2M4UnchangedFastPathVerifiesMembersAndOwnership(t *testing.T) {
	t.Parallel()
	t.Run("ColdMemberDeleted", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
		root := t.TempDir()
		dayDir := filepath.Join(root, "sessions", "2026", "02", "01")
		parentPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-p4a.jsonl")
		childPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-02-c4a.jsonl")

		writeFile(t, parentPath, []byte(strings.Join([]string{
			mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "p4a", "cwd": "/work"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Root ask"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "subAgentActivity", "id": "act1", "kind": "started", "agentThreadId": "c4a"}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Root reply"}}}}),
		}, "\n")+"\n"))
		writeFile(t, childPath, []byte(strings.Join([]string{
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "c4a", "cwd": "/work", "parent_thread_id": "p4a"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child ask"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child reply"}}}}),
		}, "\n")+"\n"))

		h := newHarness(t, root, nil, nil, nil)
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if msgCount, subCount := queryInt(t, h.home, `SELECT COUNT(*) FROM messages`), queryInt(t, h.home, `SELECT COUNT(*) FROM subsessions`); msgCount != 4 || subCount != 1 {
			t.Fatalf("initial merged = %d msgs / %d subs, want 4/1", msgCount, subCount)
		}

		h.prov.EvictGroup("p4a")
		if err := os.Remove(childPath); err != nil {
			t.Fatal(err)
		}
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if msgCount, subCount := queryInt(t, h.home, `SELECT COUNT(*) FROM messages`), queryInt(t, h.home, `SELECT COUNT(*) FROM subsessions`); msgCount != 2 || subCount != 0 {
			t.Fatalf("after ColdMemberDeleted = %d msgs / %d subs, want 2/0", msgCount, subCount)
		}
	})

	t.Run("RestoreParent", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
		root := t.TempDir()
		dayDir := filepath.Join(root, "sessions", "2026", "02", "01")
		parentPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-p4b.jsonl")
		childPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-02-c4b.jsonl")

		writeFile(t, childPath, []byte(strings.Join([]string{
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "c4b", "cwd": "/work", "parent_thread_id": "p4b"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child ask"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child reply"}}}}),
		}, "\n")+"\n"))

		h := newHarness(t, root, nil, nil, nil)
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		writeFile(t, parentPath, []byte(strings.Join([]string{
			mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "p4b", "cwd": "/work"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Root ask"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "subAgentActivity", "id": "act1", "kind": "started", "agentThreadId": "c4b"}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Root reply"}}}}),
		}, "\n")+"\n"))
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if msgCount := queryInt(t, h.home, `SELECT COUNT(*) FROM messages`); msgCount != 4 {
			t.Fatalf("merged messages = %d, want 4", msgCount)
		}

		if err := os.Remove(parentPath); err != nil {
			t.Fatal(err)
		}
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if idxCount := queryInt(t, h.home, `SELECT COUNT(*) FROM sessions WHERE indexing_state = 'indexing'`); idxCount != 0 {
			t.Fatalf("indexing placeholders after RestoreParent = %d, want 0", idxCount)
		}
		msgs, err := h.reader.ListMessages(ctx, "codex:c4b", query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 {
			t.Fatalf("restored standalone child messages = %d err=%v, want 2", len(msgs.Items), err)
		}
	})
}

// TestR2M5ForkMissingParentOldArchiveAndLateParentRecalc verifies M5:
// ForkMissing: copied prefix turns on a fork remain OldArchive=true even if the parent file is missing.
// ForkLate: late appearance of the parent rollout invalidates unchanged fast-paths and deducts parent checkpoints.
func TestR2M5ForkMissingParentOldArchiveAndLateParentRecalc(t *testing.T) {
	t.Parallel()
	t.Run("ForkMissing", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		onlineAt := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
		root := t.TempDir()
		dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

		pub := &r2EventCollector{}
		h := newHarness(t, root, func() bool { return true }, func() time.Time { return onlineAt }, pub)
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}

		forkPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-10-fork-missing.jsonl")
		writeFile(t, forkPath, []byte(strings.Join([]string{
			mustLine(t, map[string]any{"timestamp": onlineAt.Add(10 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "fork-missing", "forked_from_id": "missing-parent", "cwd": "/work"}}),
			mustLine(t, map[string]any{"timestamp": onlineAt.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "rollout-1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Retimed copied question"}}}}),
			mustLine(t, map[string]any{"timestamp": onlineAt.Add(12 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "rollout-1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Retimed copied answer"}}}}),
			mustLine(t, map[string]any{"timestamp": onlineAt.Add(20 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "new-uuid-1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Own fork question"}}}}),
			mustLine(t, map[string]any{"timestamp": onlineAt.Add(21 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "new-uuid-1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Own fork answer"}}}}),
		}, "\n")+"\n"))

		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if got := pub.count(store.EventCreated); got != 2 {
			t.Fatalf("ForkMissing created events = %d, want 2 (only fork's own turn; events=%+v)", got, pub.all())
		}
	})

	t.Run("ForkLate", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
		root := t.TempDir()
		dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

		forkPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-10-fork-late.jsonl")
		writeFile(t, forkPath, []byte(strings.Join([]string{
			mustLine(t, map[string]any{"timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "fork-late", "forked_from_id": "late-parent", "cwd": "/work"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "rollout-1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Copied ask"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(12 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "rollout-1", "payload": map[string]any{"turn_id": "rollout-1", "total_token_usage": map[string]any{"input_tokens": 100}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(13 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "rollout-1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Copied reply"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "new-uuid-2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Own ask"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(21 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "new-uuid-2", "payload": map[string]any{"turn_id": "new-uuid-2", "total_token_usage": map[string]any{"input_tokens": 130}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(22 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "new-uuid-2", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Own reply"}}}}),
		}, "\n")+"\n"))

		sumInput := func(h *harness) int64 {
			msgs, err := h.reader.ListMessages(ctx, "codex:fork-late", query.MessageOptions{Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			var total int64
			for _, m := range msgs.Items {
				total += decodeTurnPayload(t, m.Payload).Turn.Usage.Input
			}
			return total
		}

		h := newHarness(t, root, nil, nil, nil)
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if got := sumInput(h); got != 130 {
			t.Fatalf("missing-parent fallback total input = %d, want 130", got)
		}

		parentPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-late-parent.jsonl")
		writeFile(t, parentPath, []byte(strings.Join([]string{
			mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "late-parent", "cwd": "/work"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Parent ask"}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "pt1", "payload": map[string]any{"turn_id": "pt1", "total_token_usage": map[string]any{"input_tokens": 100}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Parent reply"}}}}),
		}, "\n")+"\n"))

		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if got := sumInput(h); got != 30 {
			t.Fatalf("after late parent appearance total input = %d, want 30 (parent 100 deducted)", got)
		}

		fresh := newHarness(t, root, nil, nil, nil)
		if err := fresh.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if got := sumInput(fresh); got != 30 {
			t.Fatalf("fresh DB total input = %d, want 30", got)
		}
	})
}

// TestR2M6OutOfOrderTokenUsageReplayDoesNotResetBaseline verifies M6:
// replayed out-of-order token_usage_record packets (1,100) (2,200) (1,100) (3,230) must yield 230,
// while genuine forward-time drops without last_token_usage still perform zero-delta baseline reset.
func TestR2M6OutOfOrderTokenUsageReplayDoesNotResetBaseline(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

	replayPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-replay-m6.jsonl")
	writeFile(t, replayPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "replay-m6", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Hi"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 100}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 200}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 100}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 230}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Done"}}}}),
	}, "\n")+"\n"))

	resetPath := filepath.Join(dayDir, "rollout-2026-02-01T10-01-00-reset-m6.jsonl")
	writeFile(t, resetPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "reset-m6", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Hi"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 100}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 200}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 50}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 80}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Done"}}}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	replayMsgs, err := h.reader.ListMessages(ctx, "codex:replay-m6", query.MessageOptions{Limit: 10})
	if err != nil || len(replayMsgs.Items) != 2 {
		t.Fatalf("replay msgs = %+v err=%v", replayMsgs.Items, err)
	}
	if got := decodeTurnPayload(t, replayMsgs.Items[1].Payload).Turn.Usage.Input; got != 230 {
		t.Fatalf("out-of-order replay wire input = %d, want 230", got)
	}

	resetMsgs, err := h.reader.ListMessages(ctx, "codex:reset-m6", query.MessageOptions{Limit: 10})
	if err != nil || len(resetMsgs.Items) != 2 {
		t.Fatalf("reset msgs = %+v err=%v", resetMsgs.Items, err)
	}
	if got := decodeTurnPayload(t, resetMsgs.Items[1].Payload).Turn.Usage.Input; got != 230 {
		t.Fatalf("genuine forward reset wire input = %d, want 230 (100+100+0+30)", got)
	}
}

// TestR2M7FallbackDurationMsAndModelPriority verifies M7:
// fallback durationMs spans first..last turn-associated event (turn_context -> token_usage_record = 8000ms),
// and model priority strictly follows turn_context.model -> session_meta.model -> response payload model.
func TestR2M7FallbackDurationMsAndModelPriority(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

	path := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-m7.jsonl")
	writeFile(t, path, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": base.Add(-10 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "m7-sess", "cwd": "/work", "model": "session-model"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(-5 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1"}}),
		mustLine(t, map[string]any{"timestamp": base.Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Q1"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "model": "response-model", "content": []any{map[string]any{"type": "output_text", "text": "A1"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(3 * time.Second).Format(time.RFC3339), "type": "token_usage_record", "turn_id": "t1", "payload": map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": 50}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(10 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "t2", "payload": map[string]any{"turn_id": "t2", "model": "context-model"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Q2"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(12 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t2", "payload": map[string]any{"type": "message", "role": "assistant", "model": "response-model", "content": []any{map[string]any{"type": "output_text", "text": "A2"}}}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	msgs, err := h.reader.ListMessages(ctx, "codex:m7-sess", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 4 {
		t.Fatalf("m7 msgs = %+v err=%v", msgs.Items, err)
	}
	turn1 := decodeTurnPayload(t, msgs.Items[1].Payload).Turn
	if turn1.DurationMS != 8000 {
		t.Fatalf("turn1 DurationMS = %d, want 8000", turn1.DurationMS)
	}
	if turn1.Model != "session-model" {
		t.Fatalf("turn1 Model = %q, want session-model (session_meta.model beats response.model)", turn1.Model)
	}
	turn2 := decodeTurnPayload(t, msgs.Items[3].Payload).Turn
	if turn2.Model != "context-model" {
		t.Fatalf("turn2 Model = %q, want context-model (turn_context.model beats session_meta.model)", turn2.Model)
	}
}

// TestR2M8SameIDUserInputTailOverwriteBustsProjectionCache verifies M8:
// tail-overwriting a same-ID user response_item updates block_refs, content_version, ListMessages content,
// and emits 1 message.updated event.
func TestR2M8SameIDUserInputTailOverwriteBustsProjectionCache(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	onlineAt := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

	pub := &r2EventCollector{}
	h := newHarness(t, root, func() bool { return true }, func() time.Time { return onlineAt }, pub)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dayDir, "rollout-2026-02-01T10-00-10-m8.jsonl")
	writeFile(t, path, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(10 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "m8-sess", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "id": "item-u", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "before"}}}}),
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(12 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "id": "item-a", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "reply"}}}}),
	}, "\n")+"\n"))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	msgs, err := h.reader.ListMessages(ctx, "codex:m8-sess", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 || msgs.Items[0].Content != "before" {
		t.Fatalf("initial msgs = %+v err=%v", msgs.Items, err)
	}

	appendFile(t, path, []byte(
		mustLine(t, map[string]any{"timestamp": onlineAt.Add(11 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "id": "item-u", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "after"}}}})+"\n",
	))
	if err := h.sched.PollHotFiles(ctx, "codex", []string{path}); err != nil {
		t.Fatal(err)
	}

	msgs, err = h.reader.ListMessages(ctx, "codex:m8-sess", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 || msgs.Items[0].Content != "after" {
		t.Fatalf("overwritten msgs = %+v err=%v, want first content='after'", msgs.Items, err)
	}
	if updated := pub.count(store.EventUpdated); updated != 1 {
		t.Fatalf("updated events = %d, want 1 (events=%+v)", updated, pub.all())
	}
	fresh := newHarness(t, root, nil, nil, nil)
	if err := fresh.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	freshMsgs, err := fresh.reader.ListMessages(ctx, "codex:m8-sess", query.MessageOptions{Limit: 10})
	if err != nil || len(freshMsgs.Items) != 2 || freshMsgs.Items[0].Content != "after" {
		t.Fatalf("fresh DB msgs = %+v err=%v, want first content='after'", freshMsgs.Items, err)
	}
}

// TestR2M9HistoryBaseDoesNotReinsertIndexingPlaceholder verifies M9:
// a file rejected with history_base must keep (indexing=0, parse_error=1) across 3 consecutive Polls.
func TestR2M9HistoryBaseDoesNotReinsertIndexingPlaceholder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	path := filepath.Join(root, "sessions", "2026", "02", "01", "rollout-2026-02-01T10-00-00-hist-m9.jsonl")

	writeFile(t, path, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "hist-m9", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "before history_base"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "history_base", "payload": map[string]any{"base_id": "base-1"}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	for pass := 1; pass <= 3; pass++ {
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("Poll %d: %v", pass, err)
		}
		indexing := queryInt(t, h.home, `SELECT COUNT(*) FROM sessions WHERE indexing_state = 'indexing'`)
		parseErrors := queryInt(t, h.home, `SELECT COUNT(*) FROM source_files WHERE parse_error <> ''`)
		if indexing != 0 || parseErrors != 1 {
			t.Fatalf("Poll %d: (indexing=%d, parse_error=%d), want (0, 1)", pass, indexing, parseErrors)
		}
	}
}

// TestR2M10IndexedMemberReplacedWithFIFOBlocksWholeGroup verifies M10 for Codex:
// replacing an already-indexed attached subagent file with a FIFO (with no state*.sqlite)
// must block the whole owner group and keep existing messages and subsession intact.
func TestR2M10IndexedMemberReplacedWithFIFOBlocksWholeGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mkfifo required")
	}
	t.Parallel()
	ctx := t.Context()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "02", "01")
	parentPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-00-p10.jsonl")
	childPath := filepath.Join(dayDir, "rollout-2026-02-01T10-00-02-c10.jsonl")

	writeFile(t, parentPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "p10", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Root ask"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "event_msg", "turn_id": "pt1", "payload": map[string]any{"type": "item_completed", "turn_id": "pt1", "item": map[string]any{"type": "subAgentActivity", "id": "act1", "kind": "started", "agentThreadId": "c10"}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Root reply"}}}}),
	}, "\n")+"\n"))
	writeFile(t, childPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "c10", "cwd": "/work", "source": map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "p10", "agent_nickname": "worker"}}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Child ask"}}}}),
		mustLine(t, map[string]any{"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "ct1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Child reply"}}}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if msgCount, subCount := queryInt(t, h.home, `SELECT COUNT(*) FROM messages`), queryInt(t, h.home, `SELECT COUNT(*) FROM subsessions`); msgCount != 4 || subCount != 1 {
		t.Fatalf("initial = %d msgs / %d subs, want 4/1", msgCount, subCount)
	}

	if err := os.Remove(childPath); err != nil {
		t.Fatal(err)
	}
	_ = testutil.Mkfifo(t, childPath, 0o600)
	appendFile(t, parentPath, []byte(
		mustLine(t, map[string]any{"timestamp": t0.Add(20 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "pt2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Parent turn 2 while child is FIFO"}}}})+"\n",
	))

	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if msgCount, subCount := queryInt(t, h.home, `SELECT COUNT(*) FROM messages`), queryInt(t, h.home, `SELECT COUNT(*) FROM subsessions`); msgCount != 4 || subCount != 1 {
		t.Fatalf("warm Poll after child->FIFO = %d msgs / %d subs, want 4/1 intact", msgCount, subCount)
	}

	coldProv := codex.NewAt(root, h.store)
	coldSched := scan.NewScheduler(h.store, []scan.Provider{coldProv}, nil, provider.NewMediaResolver(h.store), scan.RealClock{}, zerolog.Nop())
	if err := coldSched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if msgCount, subCount := queryInt(t, h.home, `SELECT COUNT(*) FROM messages`), queryInt(t, h.home, `SELECT COUNT(*) FROM subsessions`); msgCount != 4 || subCount != 1 {
		t.Fatalf("cold Poll after child->FIFO = %d msgs / %d subs, want 4/1 intact", msgCount, subCount)
	}
}

// TestR3CodexTokenCounterReplayAfterForwardReset verifies R3 M6:
// cumulative-only token_usage_record sequence (1,100)->(2,200)->(3,50)->(2,200)->(4,80) must reject
// the stale out-of-order replay (2,200) after the valid forward reset (3,50) and yield wire input 230,
// while preserving normal replay (1,100),(2,200),(1,100),(3,230)==230 and forward reset (1,100),(2,200),(3,50),(4,80)==230.
func TestR3CodexTokenCounterReplayAfterForwardReset(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dayDir := filepath.Join(root, "sessions", "2026", "02", "01")

	writeSeq := func(name, id string, pkts [][2]int64) {
		lines := []string{
			mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": id, "cwd": "/work"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Hi"}}}}),
		}
		for _, pkt := range pkts {
			lines = append(lines, mustLine(t, map[string]any{
				"timestamp": t0.Add(time.Duration(pkt[0]) * time.Second).Format(time.RFC3339),
				"type":      "token_usage_record",
				"turn_id":   "t1",
				"payload":   map[string]any{"turn_id": "t1", "total_token_usage": map[string]any{"input_tokens": pkt[1]}},
			}))
		}
		lines = append(lines, mustLine(t, map[string]any{"timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Done"}}}}))
		writeFile(t, filepath.Join(dayDir, name), []byte(strings.Join(lines, "\n")+"\n"))
	}

	writeSeq("rollout-2026-02-01T10-00-00-r3-reset-replay.jsonl", "r3-reset-replay", [][2]int64{
		{1, 100}, {2, 200}, {3, 50}, {2, 200}, {4, 80},
	})
	writeSeq("rollout-2026-02-01T10-01-00-r3-normal-replay.jsonl", "r3-normal-replay", [][2]int64{
		{1, 100}, {2, 200}, {1, 100}, {3, 230},
	})
	writeSeq("rollout-2026-02-01T10-02-00-r3-forward-reset.jsonl", "r3-forward-reset", [][2]int64{
		{1, 100}, {2, 200}, {3, 50}, {4, 80},
	})

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		owner string
		want  int64
	}{
		{owner: "codex:r3-reset-replay", want: 230},
		{owner: "codex:r3-normal-replay", want: 230},
		{owner: "codex:r3-forward-reset", want: 230},
	} {
		msgs, err := h.reader.ListMessages(ctx, tc.owner, query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 {
			t.Fatalf("%s msgs = %+v err=%v", tc.owner, msgs.Items, err)
		}
		if got := decodeTurnPayload(t, msgs.Items[1].Payload).Turn.Usage.Input; got != tc.want {
			t.Fatalf("%s wire input = %d, want %d", tc.owner, got, tc.want)
		}
	}
}

// TestCodexG1StateDBSingleRowUpdateOnlyReparsesAffectedGroup verifies G1:
// updating 1 row in state*.sqlite must ONLY change that session's source_files row
// on hot poll, full discovery sweep, and cold restart, while reflecting updated titles via session.get.
func TestCodexG1StateDBSingleRowUpdateOnlyReparsesAffectedGroup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const n = 24
	root := t.TempDir()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	day := filepath.Join(root, "sessions", "2026", "02", "01")
	paths := make([]string, n)
	for i := range n {
		id := fmt.Sprintf("g1-%04d", i)
		lines := []string{
			mustLine(t, map[string]any{"timestamp": t0.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": id, "cwd": "/work"}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "q " + id}}}}),
			mustLine(t, map[string]any{"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "a " + id}}}}),
		}
		paths[i] = filepath.Join(day, "rollout-2026-02-01T10-00-00-"+id+".jsonl")
		writeFile(t, paths[i], []byte(strings.Join(lines, "\n")+"\n"))
	}

	dbPath := filepath.Join(root, "state_5.sqlite")
	stateDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	stateDB.SetMaxOpenConns(1)
	for _, q := range []string{
		`PRAGMA journal_mode=WAL`,
		`CREATE TABLE threads (id TEXT PRIMARY KEY, parent_thread_id TEXT, title TEXT, cwd TEXT, archived INTEGER, source TEXT, updated_at INTEGER)`,
	} {
		if _, err := stateDB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for i := range n {
		if _, err := stateDB.ExecContext(ctx, `INSERT INTO threads VALUES(?,?,?,?,0,'cli',?)`,
			fmt.Sprintf("g1-%04d", i), "", fmt.Sprintf("Initial %d", i), "/work", t0.Unix()); err != nil {
			t.Fatal(err)
		}
	}

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("cold Poll: %v", err)
	}

	type sfState struct {
		gen, rev int64
		fp       string
	}
	snapshotSources := func() map[string]sfState {
		t.Helper()
		db, err := sql.Open("sqlite", store.SessionsPath(h.home))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := db.QueryContext(ctx, `SELECT path, generation, revision, fingerprint FROM source_files`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := make(map[string]sfState, n)
		for rows.Next() {
			var p string
			var s sfState
			if err := rows.Scan(&p, &s.gen, &s.rev, &s.fp); err != nil {
				t.Fatal(err)
			}
			out[p] = s
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	assertOnlyChanged := func(stage string, before, after map[string]sfState, wantPath string) {
		t.Helper()
		var changed []string
		for _, p := range paths {
			if before[p] != after[p] {
				changed = append(changed, p)
			}
		}
		if len(changed) != 1 || changed[0] != wantPath {
			t.Fatalf("%s: changed source_files = %d (%v), want exactly 1 (%s)", stage, len(changed), changed, wantPath)
		}
	}
	sessionTitle := func(ownerID string) string {
		t.Helper()
		sess, err := h.reader.GetSession(ctx, ownerID)
		if err != nil {
			t.Fatalf("GetSession(%s): %v", ownerID, err)
		}
		return sess.Name
	}

	before := snapshotSources()
	if _, err := stateDB.ExecContext(ctx, `UPDATE threads SET title=?, updated_at=? WHERE id='g1-0000'`, "Renamed G1 Title", t0.Add(time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.PollHotFiles(ctx, "codex", []string{dbPath + "-wal"}); err != nil {
		t.Fatalf("hot poll state DB: %v", err)
	}
	assertOnlyChanged("hot state DB update", before, snapshotSources(), paths[0])
	if got := sessionTitle("codex:g1-0000"); got != "Renamed G1 Title" {
		t.Fatalf("session title after hot DB update = %q, want %q", got, "Renamed G1 Title")
	}

	before = snapshotSources()
	appendFile(t, paths[0], []byte(mustLine(t, map[string]any{
		"timestamp": t0.Add(2 * time.Minute).Format(time.RFC3339),
		"type":      "response_item",
		"turn_id":   "t2",
		"payload":   map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "hot follow-up"}}},
	})+"\n"))
	if _, err := stateDB.ExecContext(ctx, `UPDATE threads SET updated_at=? WHERE id='g1-0000'`, t0.Add(2*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.PollHotFiles(ctx, "codex", []string{paths[0], dbPath + "-wal"}); err != nil {
		t.Fatalf("hot poll append + state DB: %v", err)
	}
	assertOnlyChanged("hot append + state DB update", before, snapshotSources(), paths[0])

	before = snapshotSources()
	if _, err := stateDB.ExecContext(ctx, `UPDATE threads SET title=?, updated_at=? WHERE id='g1-0001'`, "Sweep Renamed", t0.Add(3*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("sweep Poll: %v", err)
	}
	assertOnlyChanged("discovery sweep after 1 row update", before, snapshotSources(), paths[1])
	if got := sessionTitle("codex:g1-0001"); got != "Sweep Renamed" {
		t.Fatalf("session title after sweep = %q, want %q", got, "Sweep Renamed")
	}

	before = snapshotSources()
	if _, err := stateDB.ExecContext(ctx, `UPDATE threads SET title=?, updated_at=? WHERE id='g1-0002'`, "Cold Restart Renamed", t0.Add(4*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	prov2 := codex.NewAt(root, h.store)
	sched2 := scan.NewScheduler(h.store, []scan.Provider{prov2}, provider.NewSink(h.store, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(h.store), scan.RealClock{}, zerolog.Nop())
	if err := sched2.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("cold restart Poll: %v", err)
	}
	assertOnlyChanged("cold restart after 1 row update", before, snapshotSources(), paths[2])
	if got := sessionTitle("codex:g1-0002"); got != "Cold Restart Renamed" {
		t.Fatalf("session title after cold restart = %q, want %q", got, "Cold Restart Renamed")
	}
}

func TestCodexMidSessionAndStaleRunningTurns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	oldT := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	freshT := time.Now().UTC().Add(-20 * time.Second).Truncate(time.Second)
	dayDir := filepath.Join(root, "sessions", "2026", "12", "20")

	stalePath := filepath.Join(dayDir, "rollout-2026-12-20T10-00-00-cx-stale.jsonl")
	writeFile(t, stalePath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": oldT.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "cx-stale", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": oldT.Add(1 * time.Second).Format(time.RFC3339), "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "t1"}}),
		mustLine(t, map[string]any{"timestamp": oldT.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "turn 1 ask"}}}}),
		mustLine(t, map[string]any{"timestamp": oldT.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "turn 1 never completed"}}}}),
		mustLine(t, map[string]any{"timestamp": oldT.Add(4 * time.Second).Format(time.RFC3339), "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "t2"}}),
		mustLine(t, map[string]any{"timestamp": oldT.Add(5 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "turn 2 ask"}}}}),
		mustLine(t, map[string]any{"timestamp": oldT.Add(6 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t2", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "turn 2 stale tail"}}}}),
	}, "\n")+"\n"))
	if err := os.Chtimes(stalePath, oldT.Add(6*time.Second), oldT.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}

	livePath := filepath.Join(dayDir, "rollout-2026-12-20T10-00-01-cx-live.jsonl")
	writeFile(t, livePath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": freshT.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "cx-live", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": freshT.Add(1 * time.Second).Format(time.RFC3339), "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "lt1"}}),
		mustLine(t, map[string]any{"timestamp": freshT.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "lt1", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "live ask"}}}}),
		mustLine(t, map[string]any{"timestamp": freshT.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "lt1", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "live running"}}}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	staleMsgs, err := h.reader.ListMessages(ctx, "codex:cx-stale", query.MessageOptions{Limit: 10})
	if err != nil || len(staleMsgs.Items) != 4 {
		t.Fatalf("ListMessages(cx-stale) = %d err=%v, want 4", len(staleMsgs.Items), err)
	}
	if staleMsgs.Items[1].Status != "interrupted" || staleMsgs.Items[3].Status != "interrupted" {
		t.Fatalf("cx-stale statuses = (%q, %q), want (interrupted, interrupted)", staleMsgs.Items[1].Status, staleMsgs.Items[3].Status)
	}

	liveMsgs, err := h.reader.ListMessages(ctx, "codex:cx-live", query.MessageOptions{Limit: 10})
	if err != nil || len(liveMsgs.Items) != 2 || liveMsgs.Items[1].Status != "running" {
		t.Fatalf("ListMessages(cx-live) before append = %+v err=%v, want status=running", liveMsgs.Items, err)
	}
	f, err := os.OpenFile(livePath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": freshT.Add(4 * time.Second).Format(time.RFC3339), "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "lt2"}}),
		mustLine(t, map[string]any{"timestamp": freshT.Add(5 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "lt2", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "live ask 2"}}}}),
		mustLine(t, map[string]any{"timestamp": freshT.Add(6 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "lt2", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "live running 2"}}}}),
	}, "\n") + "\n")
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.sched.PollHotFiles(ctx, "codex", []string{livePath}); err != nil {
		t.Fatalf("PollHotFiles(cx-live): %v", err)
	}
	liveMsgs, err = h.reader.ListMessages(ctx, "codex:cx-live", query.MessageOptions{Limit: 10})
	if err != nil || len(liveMsgs.Items) != 4 {
		t.Fatalf("ListMessages(cx-live) after append = %d err=%v, want 4", len(liveMsgs.Items), err)
	}
	if liveMsgs.Items[1].Status != "interrupted" || liveMsgs.Items[3].Status != "running" {
		t.Fatalf("cx-live after append statuses = (%q, %q), want (interrupted, running)", liveMsgs.Items[1].Status, liveMsgs.Items[3].Status)
	}
}

func TestCodexR2NoTaskStartedTurnOrderMarksOlderInterruptedNewerRunning(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	base := time.Now().UTC().Add(-20 * time.Second).Truncate(time.Second)
	dayDir := filepath.Join(root, "sessions", "2026", "12", "20")

	coldPath := filepath.Join(dayDir, "rollout-2026-12-20T10-00-00-cx-r2-cold.jsonl")
	writeFile(t, coldPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": base.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "cx-r2-cold", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(1 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "t9", "payload": map[string]any{"turn_id": "t9"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t9", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Q9"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t9", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "A9"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(4 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "t10", "payload": map[string]any{"turn_id": "t10"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(5 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t10", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Q10"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(6 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t10", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "A10"}}}}),
	}, "\n")+"\n"))

	hotPath := filepath.Join(dayDir, "rollout-2026-12-20T10-00-01-cx-r2-hot.jsonl")
	writeFile(t, hotPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": base.Format(time.RFC3339), "type": "session_meta", "payload": map[string]any{"id": "cx-r2-hot", "cwd": "/work"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(1 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "t9", "payload": map[string]any{"turn_id": "t9"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(2 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t9", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Q9"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(3 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t9", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "A9"}}}}),
	}, "\n")+"\n"))

	h := newHarness(t, root, nil, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	coldMsgs, err := h.reader.ListMessages(ctx, "codex:cx-r2-cold", query.MessageOptions{Limit: 10})
	if err != nil || len(coldMsgs.Items) != 4 {
		t.Fatalf("cold ListMessages = %d err=%v, want 4", len(coldMsgs.Items), err)
	}
	if coldMsgs.Items[1].Content != "A9" || coldMsgs.Items[1].Status != "interrupted" {
		t.Fatalf("cold t9 = (content=%q, status=%q), want (A9, interrupted)", coldMsgs.Items[1].Content, coldMsgs.Items[1].Status)
	}
	if coldMsgs.Items[3].Content != "A10" || coldMsgs.Items[3].Status != "running" {
		t.Fatalf("cold t10 = (content=%q, status=%q), want (A10, running)", coldMsgs.Items[3].Content, coldMsgs.Items[3].Status)
	}

	hotMsgs, err := h.reader.ListMessages(ctx, "codex:cx-r2-hot", query.MessageOptions{Limit: 10})
	if err != nil || len(hotMsgs.Items) != 2 || hotMsgs.Items[1].Status != "running" {
		t.Fatalf("hot before append = %+v err=%v, want t9 running", hotMsgs.Items, err)
	}

	appendFile(t, hotPath, []byte(strings.Join([]string{
		mustLine(t, map[string]any{"timestamp": base.Add(4 * time.Second).Format(time.RFC3339), "type": "turn_context", "turn_id": "t10", "payload": map[string]any{"turn_id": "t10"}}),
		mustLine(t, map[string]any{"timestamp": base.Add(5 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t10", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Q10"}}}}),
		mustLine(t, map[string]any{"timestamp": base.Add(6 * time.Second).Format(time.RFC3339), "type": "response_item", "turn_id": "t10", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "A10"}}}}),
	}, "\n")+"\n"))
	if err := h.sched.PollHotFiles(ctx, "codex", []string{hotPath}); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}

	hotMsgs, err = h.reader.ListMessages(ctx, "codex:cx-r2-hot", query.MessageOptions{Limit: 10})
	if err != nil || len(hotMsgs.Items) != 4 {
		t.Fatalf("hot after append = %d err=%v, want 4", len(hotMsgs.Items), err)
	}
	if hotMsgs.Items[1].Content != "A9" || hotMsgs.Items[1].Status != "interrupted" {
		t.Fatalf("hot t9 = (content=%q, status=%q), want (A9, interrupted)", hotMsgs.Items[1].Content, hotMsgs.Items[1].Status)
	}
	if hotMsgs.Items[3].Content != "A10" || hotMsgs.Items[3].Status != "running" {
		t.Fatalf("hot t10 = (content=%q, status=%q), want (A10, running)", hotMsgs.Items[3].Content, hotMsgs.Items[3].Status)
	}
}
