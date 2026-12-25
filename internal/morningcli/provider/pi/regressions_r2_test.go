package pi_test

import (
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/pi"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
)

type piTurnPayloadView struct {
	Turn struct {
		Usage struct {
			Input  int64 `json:"input"`
			Output int64 `json:"output"`
			Total  int64 `json:"total"`
		} `json:"usage"`
	} `json:"turn"`
}

func decodePiTurnPayload(t *testing.T, raw []byte) piTurnPayloadView {
	t.Helper()
	var v piTurnPayloadView
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("unmarshal payload %s: %v", string(raw), err)
		}
	}
	return v
}

// TestR2M10PiIndexedSubagentReplacedWithFIFOBlocksWholeGroup verifies M10 for Pi:
// replacing an already-indexed subagent file with a FIFO must block the entire group,
// preserving existing messages, subsession, and rollup suppression intact.
func TestR2M10PiIndexedSubagentReplacedWithFIFOBlocksWholeGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mkfifo required")
	}
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

	mainPath := filepath.Join(root, "--proj--", "2026-02-01T10-00-00_pi-m10.jsonl")
	childPath := filepath.Join(root, "--proj--", "2026-02-01T10-00-00_pi-m10", "subagents", "2026-02-01T10-00-02_pi-ch10.jsonl")

	writeLines(t, mainPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-m10", "timestamp": t0.Format(time.RFC3339), "cwd": "/proj"}),
		mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Spawn helper"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet", "content": []any{map[string]any{"type": "toolCall", "id": "tc1", "name": "subagent", "arguments": map[string]any{}}}, "stopReason": "toolUse"}}),
		mustLine(t, map[string]any{"type": "message", "id": "tr1", "parentId": "a1", "timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "message": map[string]any{
			"role": "toolResult", "toolCallId": "tc1", "toolName": "subagent",
			"content": []any{map[string]any{"type": "text", "text": "helper done"}},
			"details": map[string]any{"results": []any{map[string]any{
				"agent": "helper", "sessionId": "pi-ch10",
				"usage": map[string]any{"input": 500, "output": 20},
			}}},
		}}),
	}, t0.Add(4*time.Second))
	writeLines(t, childPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-ch10", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "parentToolCallId": "tc1", "agent": "helper"}),
		mustLine(t, map[string]any{"type": "message", "id": "cu1", "parentId": nil, "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Sub work"}}),
	}, t0.Add(3*time.Second))

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n, subs := countTable(t, h.st.Home(), "messages"), countTable(t, h.st.Home(), "subsessions"); n != 3 || subs != 1 {
		t.Fatalf("initial = %d msgs / %d subs, want 3/1", n, subs)
	}
	parentMsgs, err := h.r.ListMessages(ctx, "pi:pi-m10", query.MessageOptions{Limit: 10})
	if err != nil || len(parentMsgs.Items) != 2 {
		t.Fatalf("initial parent msgs = %+v err=%v", parentMsgs.Items, err)
	}
	if u := decodePiTurnPayload(t, parentMsgs.Items[1].Payload).Turn.Usage; u.Total != 0 {
		t.Fatalf("initial parent rollup not suppressed: usage=%+v", u)
	}

	if err := os.Remove(childPath); err != nil {
		t.Fatal(err)
	}
	_ = testutil.Mkfifo(t, childPath, 0o600)

	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n, subs := countTable(t, h.st.Home(), "messages"), countTable(t, h.st.Home(), "subsessions"); n != 3 || subs != 1 {
		t.Fatalf("warm Poll after child->FIFO = %d msgs / %d subs, want 3/1", n, subs)
	}
	parentMsgs, err = h.r.ListMessages(ctx, "pi:pi-m10", query.MessageOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if u := decodePiTurnPayload(t, parentMsgs.Items[1].Payload).Turn.Usage; u.Total != 0 {
		t.Fatalf("warm Poll after child->FIFO leaked parent rollup: usage=%+v", u)
	}

	coldProv := pi.NewAt(root, h.st)
	coldSched := scan.NewScheduler(h.st, []scan.Provider{coldProv}, nil, provider.NewMediaResolver(h.st), scan.RealClock{}, zerolog.Nop())
	if err := coldSched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n, subs := countTable(t, h.st.Home(), "messages"), countTable(t, h.st.Home(), "subsessions"); n != 3 || subs != 1 {
		t.Fatalf("cold Poll after child->FIFO = %d msgs / %d subs, want 3/1", n, subs)
	}
}

// TestR2M11PiTransientChmod000OnRenamedFileProtectsTrueOwner verifies M11:
// when renamed.jsonl (header id=parent) becomes unreadable via chmod 000, the true stored owner pi:parent
// and its 2 messages MUST stay intact (not swept because filename-derived pi:renamed differs).
func TestR2M11PiTransientChmod000OnRenamedFileProtectsTrueOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod 000 required")
	}
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

	renamedPath := filepath.Join(root, "--proj--", "renamed.jsonl")
	writeLines(t, renamedPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "parent", "timestamp": t0.Format(time.RFC3339), "cwd": "/proj"}),
		mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Hello"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "World"}}, "stopReason": "stop"}}),
	}, t0.Add(2*time.Second))

	h := setupPi(t, root, false, time.Time{})
	for pass := 1; pass <= 2; pass++ {
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("Poll %d: %v", pass, err)
		}
	}
	msgs, err := h.r.ListMessages(ctx, "pi:parent", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("initial pi:parent msgs = %d err=%v, want 2", len(msgs.Items), err)
	}

	if err := os.Chmod(renamedPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(renamedPath, 0o600) })

	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 2 {
		t.Fatalf("warm Poll after chmod 000 messages = %d, want 2", n)
	}
	if _, err := h.r.GetSession(ctx, "pi:parent"); err != nil {
		t.Fatalf("pi:parent disappeared after chmod 000: %v", err)
	}

	coldProv := pi.NewAt(root, h.st)
	coldSched := scan.NewScheduler(h.st, []scan.Provider{coldProv}, nil, provider.NewMediaResolver(h.st), scan.RealClock{}, zerolog.Nop())
	if err := coldSched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 2 {
		t.Fatalf("cold Poll after chmod 000 messages = %d, want 2", n)
	}
}

// TestR2M12PiHotPollPicksUpNewlyCreatedPiSubagentsChild verifies M12:
// real Watcher dirty paths for parent + newly created parent/pi-subagents/child.jsonl must immediately
// index the subsession and suppress parent rollup tokens (0 double-counted rollup).
func TestR2M12PiHotPollPicksUpNewlyCreatedPiSubagentsChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

	parentPath := filepath.Join(root, "--proj--", "2026-02-01T10-00-00_pi-m12.jsonl")
	childPath := filepath.Join(root, "--proj--", "2026-02-01T10-00-00_pi-m12", "pi-subagents", "2026-02-01T10-00-05_pi-ch12.jsonl")

	writeLines(t, parentPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-m12", "timestamp": t0.Format(time.RFC3339), "cwd": "/proj"}),
		mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Run subagent"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet", "content": []any{map[string]any{"type": "toolCall", "id": "tc1", "name": "subagent", "arguments": map[string]any{}}}, "stopReason": "toolUse"}}),
	}, t0.Add(2*time.Second))

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	w := scan.NewWatcher(h.p.WatchPaths, func() time.Time { return t0.Add(10 * time.Second) })
	_, _ = w.Sync()
	w.ConsumeReconcile()

	writeLines(t, childPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-ch12", "timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "parentToolCallId": "tc1", "agent": "worker"}),
		mustLine(t, map[string]any{"type": "message", "id": "cu1", "parentId": nil, "timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Do child work"}}),
		mustLine(t, map[string]any{"type": "message", "id": "ca1", "parentId": "cu1", "timestamp": t0.Add(7 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet", "content": []any{map[string]any{"type": "text", "text": "Child done"}}, "usage": map[string]any{"input": 500, "output": 20}, "stopReason": "stop"}}),
	}, t0.Add(7*time.Second))
	appendLine(t, parentPath, mustLine(t, map[string]any{
		"type": "message", "id": "tr1", "parentId": "a1", "timestamp": t0.Add(8 * time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "toolResult", "toolCallId": "tc1", "toolName": "subagent",
			"content": []any{map[string]any{"type": "text", "text": "worker done"}},
			"details": map[string]any{"results": []any{map[string]any{
				"agent": "worker", "sessionId": "pi-ch12",
				"usage": map[string]any{"input": 500, "output": 20},
			}}},
		},
	}), t0.Add(8*time.Second))

	changed, dirty := w.Sync()
	if !changed || w.ConsumeReconcile() || len(dirty) != 2 {
		t.Fatalf("Watcher.Sync() = changed:%v dirty:%v, want changed=true reconcile=false 2 dirty paths", changed, dirty)
	}

	if err := h.sched.PollHotFiles(ctx, "pi", dirty); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}

	if subs := countTable(t, h.st.Home(), "subsessions"); subs != 1 {
		t.Fatalf("subsessions after hot poll = %d, want 1", subs)
	}
	parentMsgs, err := h.r.ListMessages(ctx, "pi:pi-m12", query.MessageOptions{Limit: 10})
	if err != nil || len(parentMsgs.Items) != 2 {
		t.Fatalf("parent msgs = %+v err=%v", parentMsgs.Items, err)
	}
	if u := decodePiTurnPayload(t, parentMsgs.Items[1].Payload).Turn.Usage; u.Total != 0 {
		t.Fatalf("parent rollup was double-counted on hot poll: usage=%+v, want 0", u)
	}
	sub, err := h.r.GetSubsession(ctx, "pi:pi-m12", "pi-ch12")
	if err != nil || sub.ReplyCount != 2 {
		t.Fatalf("subsession pi-ch12 = %+v err=%v, want ReplyCount=2", sub, err)
	}
}

// TestR3PiSamePathReplacedWithNewSessionPreservesSourceFiles verifies R3 M11:
// replacing an indexed renamed.jsonl (header id=parent) at the exact same path with header id=replacement
// must atomically replace pi:parent with pi:replacement without wiping source_files, across consecutive Polls.
func TestR3PiSamePathReplacedWithNewSessionPreservesSourceFiles(t *testing.T) {
	t.Parallel()
	t.Run("ReplacedAtSamePath", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		root := t.TempDir()
		t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

		renamedPath := filepath.Join(root, "--proj--", "renamed.jsonl")
		writeLines(t, renamedPath, []string{
			mustLine(t, map[string]any{"type": "session", "version": 3, "id": "parent", "timestamp": t0.Format(time.RFC3339), "cwd": "/proj"}),
			mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Old question"}}),
			mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "Old answer"}}, "stopReason": "stop"}}),
		}, t0.Add(2*time.Second))

		h := setupPi(t, root, false, time.Time{})
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("initial Poll: %v", err)
		}
		if _, err := h.r.GetSession(ctx, "pi:parent"); err != nil {
			t.Fatalf("initial GetSession(pi:parent): %v", err)
		}

		if err := os.Rename(renamedPath, renamedPath+".bak"); err != nil {
			t.Fatal(err)
		}
		writeLines(t, renamedPath, []string{
			mustLine(t, map[string]any{"type": "session", "version": 3, "id": "replacement", "timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "cwd": "/proj"}),
			mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(11 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Replacement question"}}),
			mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(12 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "Replacement answer"}}, "stopReason": "stop"}}),
		}, t0.Add(12*time.Second))

		for pass := 1; pass <= 2; pass++ {
			if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
				t.Fatalf("Poll %d after replacement: %v", pass, err)
			}
			if n := countTable(t, h.st.Home(), "sessions"); n != 1 {
				t.Fatalf("Poll %d: sessions = %d, want 1", pass, n)
			}
			if n := countTable(t, h.st.Home(), "messages"); n != 2 {
				t.Fatalf("Poll %d: messages = %d, want 2", pass, n)
			}
			if n := countTable(t, h.st.Home(), "source_files"); n != 1 {
				t.Fatalf("Poll %d: source_files = %d, want 1", pass, n)
			}
			if _, err := h.r.GetSession(ctx, "pi:parent"); !errors.Is(err, query.ErrNotFound) {
				t.Fatalf("Poll %d: GetSession(pi:parent) err = %v, want ErrNotFound", pass, err)
			}
			sess, err := h.r.GetSession(ctx, "pi:replacement")
			if err != nil || sess.ID != "pi:replacement" {
				t.Fatalf("Poll %d: GetSession(pi:replacement) = %+v err=%v", pass, sess, err)
			}
			msgs, err := h.r.ListMessages(ctx, "pi:replacement", query.MessageOptions{Limit: 10})
			if err != nil || len(msgs.Items) != 2 || msgs.Items[0].Content != "Replacement question" || msgs.Items[1].Content != "Replacement answer" {
				t.Fatalf("Poll %d: ListMessages(pi:replacement) = %+v err=%v", pass, msgs.Items, err)
			}
		}
	})

	t.Run("RenamedInsideRootAndReplacedAtOldPath", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		root := t.TempDir()
		t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

		renamedPath := filepath.Join(root, "--proj--", "renamed.jsonl")
		movedPath := filepath.Join(root, "--proj--", "moved-parent.jsonl")
		writeLines(t, renamedPath, []string{
			mustLine(t, map[string]any{"type": "session", "version": 3, "id": "parent", "timestamp": t0.Format(time.RFC3339), "cwd": "/proj"}),
			mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Parent question"}}),
			mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "Parent answer"}}, "stopReason": "stop"}}),
		}, t0.Add(2*time.Second))

		h := setupPi(t, root, false, time.Time{})
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("initial Poll: %v", err)
		}

		if err := os.Rename(renamedPath, movedPath); err != nil {
			t.Fatal(err)
		}
		writeLines(t, renamedPath, []string{
			mustLine(t, map[string]any{"type": "session", "version": 3, "id": "replacement", "timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "cwd": "/proj"}),
			mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(11 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Replacement question"}}),
			mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(12 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "Replacement answer"}}, "stopReason": "stop"}}),
		}, t0.Add(12*time.Second))

		for pass := 1; pass <= 2; pass++ {
			if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
				t.Fatalf("Poll %d: %v", pass, err)
			}
			if n := countTable(t, h.st.Home(), "sessions"); n != 2 {
				t.Fatalf("Poll %d: sessions = %d, want 2", pass, n)
			}
			if n := countTable(t, h.st.Home(), "messages"); n != 4 {
				t.Fatalf("Poll %d: messages = %d, want 4", pass, n)
			}
			if n := countTable(t, h.st.Home(), "source_files"); n != 2 {
				t.Fatalf("Poll %d: source_files = %d, want 2", pass, n)
			}
			for _, id := range []string{"pi:parent", "pi:replacement"} {
				if _, err := h.r.GetSession(ctx, id); err != nil {
					t.Fatalf("Poll %d: GetSession(%s): %v", pass, id, err)
				}
				msgs, err := h.r.ListMessages(ctx, id, query.MessageOptions{Limit: 10})
				if err != nil || len(msgs.Items) != 2 {
					t.Fatalf("Poll %d: ListMessages(%s) = %d err=%v, want 2", pass, id, len(msgs.Items), err)
				}
			}
		}
	})

	t.Run("InPlaceOverwriteAndHotPoll", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		root := t.TempDir()
		t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

		renamedPath := filepath.Join(root, "--proj--", "renamed.jsonl")
		writeLines(t, renamedPath, []string{
			mustLine(t, map[string]any{"type": "session", "version": 3, "id": "parent", "timestamp": t0.Format(time.RFC3339), "cwd": "/proj"}),
			mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "Before"}}),
			mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "Before reply"}}, "stopReason": "stop"}}),
		}, t0.Add(2*time.Second))

		h := setupPi(t, root, false, time.Time{})
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}

		writeLines(t, renamedPath, []string{
			mustLine(t, map[string]any{"type": "session", "version": 3, "id": "replacement", "timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "cwd": "/proj"}),
			mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(11 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "After"}}),
			mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(12 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "After reply"}}, "stopReason": "stop"}}),
		}, t0.Add(12*time.Second))

		if err := h.sched.PollHotFiles(ctx, "pi", []string{renamedPath}); err != nil {
			t.Fatalf("PollHotFiles: %v", err)
		}
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("follow-up Poll: %v", err)
		}
		if n := countTable(t, h.st.Home(), "sessions"); n != 1 {
			t.Fatalf("sessions = %d, want 1", n)
		}
		if n := countTable(t, h.st.Home(), "source_files"); n != 1 {
			t.Fatalf("source_files = %d, want 1", n)
		}
		if _, err := h.r.GetSession(ctx, "pi:replacement"); err != nil {
			t.Fatalf("GetSession(pi:replacement): %v", err)
		}
		msgs, err := h.r.ListMessages(ctx, "pi:replacement", query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 || msgs.Items[0].Content != "After" {
			t.Fatalf("ListMessages(pi:replacement) = %+v err=%v", msgs.Items, err)
		}
	})
}

// TestPiG3DuplicateSessionIDSingleAuthoritativeSource verifies G3 for Pi:
// duplicate session ID across two directories must select one deterministic authoritative file
// across Discover, ResolveFiles, and ResolveOwner, emitting live created events once with zero duplicates
// across repeated full sweeps and cleanly falling back if the winning file is deleted.
func TestPiG3DuplicateSessionIDSingleAuthoritativeSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	online := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	oldAt := online.Add(-time.Hour)

	baseLines := []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "dup", "timestamp": oldAt.Format(time.RFC3339), "cwd": "/work"}),
		mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": oldAt.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "q1"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": oldAt.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "ans1"}}, "stopReason": "stop"}}),
	}
	pa := filepath.Join(root, "a", "x_dup.jsonl")
	pb := filepath.Join(root, "b", "x_dup.jsonl")
	writeLines(t, pa, baseLines, oldAt)
	writeLines(t, pb, baseLines, oldAt)

	h := setupPi(t, root, true, online)
	for range 2 {
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
	}
	_ = h.pub.take()

	liveAt := online.Add(time.Minute)
	appendLine(t, pb, mustLine(t, map[string]any{"type": "message", "id": "u2", "parentId": "a1", "timestamp": liveAt.Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "q2"}}), liveAt)
	appendLine(t, pb, mustLine(t, map[string]any{"type": "message", "id": "a2", "parentId": "u2", "timestamp": liveAt.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "ans2"}}, "stopReason": "stop"}}), liveAt.Add(time.Second))

	if err := h.sched.PollHotFiles(ctx, "pi", []string{pb}); err != nil {
		t.Fatalf("PollHotFiles(pb): %v", err)
	}
	var created, updated int
	for _, ev := range h.pub.take() {
		if ev.kind == store.EventCreated {
			created++
		} else {
			updated++
		}
	}
	if created != 2 || updated != 0 {
		t.Fatalf("live append to pb: created=%d updated=%d, want 2,0", created, updated)
	}

	for i := range 4 {
		otherID := fmt.Sprintf("other-%d", i)
		otherPath := filepath.Join(root, "c", "x_"+otherID+".jsonl")
		writeLines(t, otherPath, []string{
			mustLine(t, map[string]any{"type": "session", "version": 3, "id": otherID, "timestamp": oldAt.Format(time.RFC3339), "cwd": "/work"}),
			mustLine(t, map[string]any{"type": "message", "id": "ou1", "parentId": nil, "timestamp": oldAt.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "other"}}),
		}, oldAt)
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(otherPath); err != nil {
			t.Fatal(err)
		}
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if dupEvs := h.pub.take(); len(dupEvs) != 0 {
			t.Fatalf("sweep %d emitted duplicate events: %+v", i+1, dupEvs)
		}
		msgs, err := h.r.ListMessages(ctx, "pi:dup", query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 4 {
			t.Fatalf("sweep %d dup messages = %d (err=%v), want 4", i+1, len(msgs.Items), err)
		}
	}

	if err := os.Chtimes(pa, liveAt.Add(2*time.Second), liveAt.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.PollHotFiles(ctx, "pi", []string{pa}); err != nil {
		t.Fatalf("PollHotFiles(pa): %v", err)
	}
	if dupEvs := h.pub.take(); len(dupEvs) != 0 {
		t.Fatalf("hot poll on losing copy emitted events: %+v", dupEvs)
	}
	if msgs, err := h.r.ListMessages(ctx, "pi:dup", query.MessageOptions{Limit: 10}); err != nil || len(msgs.Items) != 4 {
		t.Fatalf("after hot poll on losing copy: messages = %d (err=%v), want 4", len(msgs.Items), err)
	}

	if err := os.Remove(pb); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll after removing winning copy: %v", err)
	}
	msgs, err := h.r.ListMessages(ctx, "pi:dup", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("after deleting winning copy: messages = %d (err=%v), want 2", len(msgs.Items), err)
	}
	sf, found, err := h.st.Source(ctx, "x_dup.jsonl")
	if err != nil || !found || sf.Path != pa {
		t.Fatalf("after deleting winning copy: source = %+v found=%v err=%v, want path=%s", sf, found, err, pa)
	}
}

func TestPiMidSessionAndStaleRunningTurns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	oldT := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	freshT := time.Now().UTC().Add(-20 * time.Second).Truncate(time.Second)

	stalePath := filepath.Join(root, "pi-stale.jsonl")
	writeLines(t, stalePath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-stale", "timestamp": oldT.Format(time.RFC3339), "cwd": "/tmp"}),
		mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": oldT.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "step 1"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": oldT.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "stopReason": "toolUse", "content": []any{map[string]any{"type": "text", "text": "superseded pi turn"}, map[string]any{"type": "toolCall", "id": "tc-mid", "name": "bash", "arguments": map[string]any{"cmd": "pwd"}}}}}),
		mustLine(t, map[string]any{"type": "message", "id": "u2", "parentId": "a1", "timestamp": oldT.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "step 2"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a2", "parentId": "u2", "timestamp": oldT.Add(4 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "stopReason": "toolUse", "content": []any{map[string]any{"type": "text", "text": "abandoned pi tail"}, map[string]any{"type": "toolCall", "id": "tc-done", "name": "bash", "arguments": map[string]any{"cmd": "echo hi"}}, map[string]any{"type": "toolCall", "id": "tc-hang", "name": "bash", "arguments": map[string]any{"cmd": "sleep 999"}}}}}),
		mustLine(t, map[string]any{"type": "message", "id": "tr1", "parentId": "a2", "timestamp": oldT.Add(5 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "toolResult", "toolCallId": "tc-done", "content": "hi"}}),
	}, oldT.Add(5*time.Second))

	livePath := filepath.Join(root, "pi-live.jsonl")
	writeLines(t, livePath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-live", "timestamp": freshT.Format(time.RFC3339), "cwd": "/tmp"}),
		mustLine(t, map[string]any{"type": "message", "id": "lu1", "parentId": nil, "timestamp": freshT.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "run live"}}),
		mustLine(t, map[string]any{"type": "message", "id": "la1", "parentId": "lu1", "timestamp": freshT.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "stopReason": "toolUse", "content": []any{map[string]any{"type": "text", "text": "active pi tail"}, map[string]any{"type": "toolCall", "id": "tc-live", "name": "bash", "arguments": map[string]any{"cmd": "go test"}}}}}),
	}, freshT.Add(2*time.Second))

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	rawDB, err := sql.Open("sqlite", store.SessionsPath(h.st.Home()))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	var dbA1, dbA2 string
	if err := rawDB.QueryRowContext(ctx, `SELECT status FROM messages WHERE id = 'a1'`).Scan(&dbA1); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.QueryRowContext(ctx, `SELECT status FROM messages WHERE id = 'a2'`).Scan(&dbA2); err != nil {
		t.Fatal(err)
	}
	if dbA1 != "interrupted" || dbA2 != "running" {
		t.Fatalf("stored DB statuses (a1, a2) = (%q, %q), want (interrupted, running)", dbA1, dbA2)
	}

	staleList, err := h.r.ListMessages(ctx, "pi:pi-stale", query.MessageOptions{Limit: 10})
	if err != nil || len(staleList.Items) != 4 {
		t.Fatalf("ListMessages(pi-stale) = %d err=%v, want 4", len(staleList.Items), err)
	}
	if staleList.Items[1].Status != "interrupted" || staleList.Items[3].Status != "interrupted" {
		t.Fatalf("ListMessages statuses = (%q, %q), want (interrupted, interrupted)", staleList.Items[1].Status, staleList.Items[3].Status)
	}
	gotA2, err := h.r.GetMessage(ctx, "pi:pi-stale", "a2")
	if err != nil || gotA2.Status != "interrupted" {
		t.Fatalf("GetMessage(a2) = %q err=%v, want interrupted", gotA2.Status, err)
	}
	searchRes, err := h.r.SearchMessages(ctx, "", query.MessageOptions{Keyword: "abandoned pi tail", Limit: 10})
	if err != nil || len(searchRes.Items) != 1 || searchRes.Items[0].Status != "interrupted" {
		t.Fatalf("SearchMessages(abandoned pi tail) = %+v err=%v, want 1 item with status=interrupted", searchRes.Items, err)
	}
	staleSubs, err := h.r.ListSubmessages(ctx, "pi:pi-stale", "a2", query.PageOptions{Limit: 10})
	if err != nil || len(staleSubs.Items) != 3 {
		t.Fatalf("ListSubmessages(a2) = %+v err=%v, want 3", staleSubs.Items, err)
	}
	if staleSubs.Items[1].Status != "succeeded" || staleSubs.Items[2].Status != "interrupted" {
		t.Fatalf("ListSubmessages(a2) tool statuses = (%q, %q), want (succeeded, interrupted)", staleSubs.Items[1].Status, staleSubs.Items[2].Status)
	}
	midSubs, err := h.r.ListSubmessages(ctx, "pi:pi-stale", "a1", query.PageOptions{Limit: 10})
	if err != nil || len(midSubs.Items) != 2 || midSubs.Items[1].Status != "interrupted" {
		t.Fatalf("ListSubmessages(a1) = %+v err=%v, want superseded tool status=interrupted", midSubs.Items, err)
	}

	liveList, err := h.r.ListMessages(ctx, "pi:pi-live", query.MessageOptions{Limit: 10})
	if err != nil || len(liveList.Items) != 2 || liveList.Items[1].Status != "running" {
		t.Fatalf("ListMessages(pi-live) = %+v err=%v, want status=running", liveList.Items, err)
	}
	liveMsg, err := h.r.GetMessage(ctx, "pi:pi-live", "la1")
	if err != nil || liveMsg.Status != "running" {
		t.Fatalf("GetMessage(la1) = %q err=%v, want running", liveMsg.Status, err)
	}
	liveSearch, err := h.r.SearchMessages(ctx, "", query.MessageOptions{Keyword: "active pi tail", Limit: 10})
	if err != nil || len(liveSearch.Items) != 1 || liveSearch.Items[0].Status != "running" {
		t.Fatalf("SearchMessages(active pi tail) = %+v err=%v, want 1 item with status=running", liveSearch.Items, err)
	}
	liveSubs, err := h.r.ListSubmessages(ctx, "pi:pi-live", "la1", query.PageOptions{Limit: 10})
	if err != nil || len(liveSubs.Items) != 2 || liveSubs.Items[1].Status != "running" {
		t.Fatalf("ListSubmessages(la1) = %+v err=%v, want tool status=running", liveSubs.Items, err)
	}
}
