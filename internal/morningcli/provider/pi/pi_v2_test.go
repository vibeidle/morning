package pi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

const testPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAFgwJ/lK3VAAAAAElFTkSuQmCC"

type recordedEvent struct {
	owner string
	kind  store.EventKind
	id    string
}

type eventCollector struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (c *eventCollector) Publish(_ context.Context, _, owner string, kind store.EventKind, raw []byte) error {
	var m struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &m)
	c.mu.Lock()
	c.events = append(c.events, recordedEvent{owner: owner, kind: kind, id: m.ID})
	c.mu.Unlock()
	return nil
}

func (c *eventCollector) take() []recordedEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.events
	c.events = nil
	return out
}

type piHarness struct {
	st    *store.Store
	p     *pi.Provider
	sched *scan.Scheduler
	r     *query.Reader
	pub   *eventCollector
}

func setupPi(t *testing.T, root string, online bool, onlineAt time.Time) *piHarness {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "pi"})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	pub := &eventCollector{}
	var sink *provider.Sink
	if online {
		sink = provider.NewSink(st, zerolog.Nop(), func() bool { return true }, func() time.Time { return onlineAt }, pub)
	} else {
		sink = provider.NewSink(st, zerolog.Nop(), nil, nil, nil)
	}
	p := pi.NewAt(root, st)
	sched := scan.NewScheduler(st, []scan.Provider{p}, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	r, err := query.Open(ctx, st, query.SourceReaders([]scan.Provider{p}), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatalf("query.Open: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return &piHarness{st: st, p: p, sched: sched, r: r, pub: pub}
}

func mustLine(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func writeLines(t *testing.T, path string, lines []string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func appendLine(t *testing.T, path, line string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

type msgSnapshot struct {
	id, subID, senderID, senderName, typ, status, replyTo string
	sourceTime, textBytes                                 int64
	isSelf, subCount                                      int
	contentVersion, turnInfo, media, subsessions, blocks  []byte
}

func dumpMessages(t *testing.T, home string) map[string]msgSnapshot {
	t.Helper()
	db, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, subsession_id, source_time, sender_id, sender_name, is_self, type, text_bytes, status, reply_to, submessage_count, content_version, turn_info, media, subsessions, block_refs FROM messages`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := make(map[string]msgSnapshot)
	for rows.Next() {
		var m msgSnapshot
		if err := rows.Scan(&m.id, &m.subID, &m.sourceTime, &m.senderID, &m.senderName, &m.isSelf, &m.typ, &m.textBytes, &m.status, &m.replyTo, &m.subCount, &m.contentVersion, &m.turnInfo, &m.media, &m.subsessions, &m.blocks); err != nil {
			t.Fatal(err)
		}
		out[m.id] = m
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func countTable(t *testing.T, home, table string) int {
	t.Helper()
	db, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTreeProjectionForkAndUsageWireContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata")); err != nil {
		t.Fatal(err)
	}
	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	if n := countTable(t, h.st.Home(), "sessions"); n != 1 {
		t.Fatalf("sessions = %d, want 1", n)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 5 {
		t.Fatalf("messages = %d, want 5", n)
	}
	if n := countTable(t, h.st.Home(), "subsessions"); n != 0 {
		t.Fatalf("fork created %d subsessions, want 0", n)
	}

	sess, err := h.r.GetSession(ctx, "pi:pi-session")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	var sp struct {
		Title         string `json:"title"`
		ParentSession string `json:"parentSession"`
		Fork          bool   `json:"fork"`
	}
	if err := json.Unmarshal(sess.Payload, &sp); err != nil {
		t.Fatal(err)
	}
	if sp.Title != "Pi demo" || sp.ParentSession != "/tmp/old.jsonl" || !sp.Fork {
		t.Fatalf("session payload = %+v", sp)
	}

	e3, err := h.r.GetMessage(ctx, "pi:pi-session", "e3")
	if err != nil {
		t.Fatalf("GetMessage(e3): %v", err)
	}
	if e3.Status != "succeeded" || e3.ReplyTo != "e2" || e3.Content != "Reading\n\nDone" || e3.SubmessageCount != 4 {
		t.Fatalf("e3 = %+v", e3)
	}
	var turnPayload struct {
		Turn struct {
			Usage struct {
				Input     int64 `json:"input"`
				Output    int64 `json:"output"`
				CacheRead int64 `json:"cacheRead"`
				Total     int64 `json:"total"`
			} `json:"usage"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(e3.Payload, &turnPayload); err != nil {
		t.Fatal(err)
	}
	u := turnPayload.Turn.Usage
	if u.Input != 12 || u.Output != 5 || u.CacheRead != 2 || u.Total != 17 {
		t.Fatalf("M1 wire usage = %+v, want input=12 output=5 cacheRead=2 total=17", u)
	}

	subPage, err := h.r.ListSubmessages(ctx, "pi:pi-session", "e3", query.PageOptions{Limit: 10})
	if err != nil || len(subPage.Items) != 4 {
		t.Fatalf("ListSubmessages(e3) len=%d err=%v", len(subPage.Items), err)
	}
	var toolData struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(subPage.Items[2].Data, &toolData); err != nil || toolData.Output != "contents" {
		t.Fatalf("tool block output = %q err=%v", toolData.Output, err)
	}

	e6, err := h.r.GetMessage(ctx, "pi:pi-session", "e6")
	if err != nil || e6.Content != "Context compacted" {
		t.Fatalf("compaction e6 = %+v err=%v", e6, err)
	}
	cPage, err := h.r.ListSubmessages(ctx, "pi:pi-session", "e6", query.PageOptions{Limit: 10})
	if err != nil || len(cPage.Items) != 1 || cPage.Items[0].Type != "compaction" || cPage.Items[0].Content != "Compacted summary" {
		t.Fatalf("compaction submessages = %+v err=%v", cPage.Items, err)
	}
}

func TestDurationMsExcludesHumanIdleGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "--lab--", "2026-01-01T10-00-00_pi-gap.jsonl")
	writeLines(t, path, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-gap", "timestamp": t0.Format(time.RFC3339), "cwd": "/lab"}),
		mustLine(t, map[string]any{"type": "message", "id": "e1", "parentId": nil, "timestamp": t0.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "start"}}),
		mustLine(t, map[string]any{"type": "message", "id": "e2", "parentId": "e1", "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "toolCall", "id": "c1", "name": "read", "arguments": map[string]any{}}}, "stopReason": "toolUse"}}),
		mustLine(t, map[string]any{"type": "message", "id": "e3", "parentId": "e2", "timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "toolResult", "toolCallId": "c1", "content": []any{map[string]any{"type": "text", "text": "ok"}}}}),
		mustLine(t, map[string]any{"type": "message", "id": "e4", "parentId": "e3", "timestamp": t0.Add(3*time.Hour + time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "back after 3 hours"}}),
		mustLine(t, map[string]any{"type": "message", "id": "e5", "parentId": "e4", "timestamp": t0.Add(3*time.Hour + 4*time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "text", "text": "done"}}, "stopReason": "stop"}}),
	}, t0.Add(3*time.Hour+4*time.Second))

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	e2, err := h.r.GetMessage(ctx, "pi:pi-gap", "e2")
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Turn struct {
			DurationMS int64 `json:"durationMs"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(e2.Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p.Turn.DurationMS != 4000 {
		t.Fatalf("durationMs = %d, want 4000 (lastAssistantOrTool - turnStart, never 10800000)", p.Turn.DurationMS)
	}
}

func TestParentSessionSinceTruncation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	forkAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "--proj--", "2026-01-01T12-00-00_pi-fork.jsonl")
	writeLines(t, path, []string{
		mustLine(t, map[string]any{
			"type": "session", "version": 3, "id": "pi-fork",
			"timestamp": forkAt.Format(time.RFC3339), "cwd": "/proj",
			"parentSession": "/proj/parent.jsonl",
		}),
		mustLine(t, map[string]any{"type": "message", "id": "p1", "parentId": nil, "timestamp": forkAt.Add(-10 * time.Minute).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "parent prompt"}}),
		mustLine(t, map[string]any{"type": "message", "id": "p2", "parentId": "p1", "timestamp": forkAt.Add(-9 * time.Minute).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "parent answer"}}, "stopReason": "stop", "usage": map[string]any{"input": 9999, "output": 8888}}}),
		mustLine(t, map[string]any{"type": "message", "id": "f1", "parentId": "p2", "timestamp": forkAt.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "fork prompt"}}),
		mustLine(t, map[string]any{"type": "message", "id": "f2", "parentId": "f1", "timestamp": forkAt.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "fork answer"}}, "stopReason": "stop", "usage": map[string]any{"input": 50, "output": 25}}}),
	}, forkAt.Add(3*time.Second))

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 2 {
		t.Fatalf("messages after Since truncation = %d, want 2 (only f1, f2)", n)
	}
	if _, err := h.r.GetMessage(ctx, "pi:pi-fork", "p1"); err == nil {
		t.Fatal("pre-fork parent message p1 should not be projected")
	}
	f2, err := h.r.GetMessage(ctx, "pi:pi-fork", "f2")
	if err != nil {
		t.Fatal(err)
	}
	var tp struct {
		Turn struct {
			Usage struct {
				Input  int64 `json:"input"`
				Output int64 `json:"output"`
				Total  int64 `json:"total"`
			} `json:"usage"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(f2.Payload, &tp); err != nil {
		t.Fatal(err)
	}
	if tp.Turn.Usage.Input != 50 || tp.Turn.Usage.Output != 25 || tp.Turn.Usage.Total != 75 {
		t.Fatalf("fork usage = %+v, want 50/25/75", tp.Turn.Usage)
	}
}

func TestPiSubagentsAnchoringOrphansAndAntiDoubleCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	parentPath := filepath.Join(root, "--proj--", "2026-01-01T10-00-00_pi-parent.jsonl")
	subDir := filepath.Join(root, "--proj--", "2026-01-01T10-00-00_pi-parent", "subagents")
	childPath := filepath.Join(subDir, "2026-01-01T10-00-02_pi-child-1.jsonl")
	orphanPath := filepath.Join(subDir, "2026-01-01T10-00-03_pi-orphan-1.jsonl")

	writeLines(t, parentPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-parent", "timestamp": t0.Format(time.RFC3339), "cwd": "/proj"}),
		mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "delegate work"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content": []any{
				map[string]any{"type": "toolCall", "id": "call-sub-1", "name": "subagent", "arguments": map[string]any{"agent": "worker"}},
				map[string]any{"type": "toolCall", "id": "call-sub-2", "name": "subagent", "arguments": map[string]any{"agent": "inline"}},
			},
			"stopReason": "toolUse",
			"usage":      map[string]any{"input": 100, "output": 40},
		}}),
		mustLine(t, map[string]any{"type": "message", "id": "tr1", "parentId": "a1", "timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "message": map[string]any{
			"role": "toolResult", "toolCallId": "call-sub-1", "toolName": "subagent",
			"content": []any{map[string]any{"type": "text", "text": "worker done"}},
			"details": map[string]any{
				"results": []any{map[string]any{
					"agent": "worker", "sessionFile": childPath, "sessionId": "pi-child-1",
					"usage": map[string]any{"input": 500, "output": 200},
				}},
			},
		}}),
		mustLine(t, map[string]any{"type": "message", "id": "tr2", "parentId": "tr1", "timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "message": map[string]any{
			"role": "toolResult", "toolCallId": "call-sub-2", "toolName": "subagent",
			"content": []any{map[string]any{"type": "text", "text": "inline done"}},
			"details": map[string]any{
				"results": []any{map[string]any{
					"agent": "inline",
					"usage": map[string]any{"input": 30, "output": 10},
				}},
			},
		}}),
		mustLine(t, map[string]any{"type": "message", "id": "a2", "parentId": "tr2", "timestamp": t0.Add(7 * time.Second).Format(time.RFC3339), "message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":    []any{map[string]any{"type": "text", "text": "all complete"}},
			"stopReason": "stop",
			"usage":      map[string]any{"input": 20, "output": 10},
		}}),
	}, t0.Add(7*time.Second))

	writeLines(t, childPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-child-1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "cwd": "/proj"}),
		mustLine(t, map[string]any{"type": "message", "id": "cu1", "parentId": nil, "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "subtask"}}),
		mustLine(t, map[string]any{"type": "message", "id": "ca1", "parentId": "cu1", "timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "message": map[string]any{
			"role": "assistant", "model": "claude-haiku-4-5",
			"content":    []any{map[string]any{"type": "text", "text": "subtask result"}},
			"stopReason": "stop",
			"usage":      map[string]any{"input": 500, "output": 200},
		}}),
	}, t0.Add(4*time.Second))

	writeLines(t, orphanPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-orphan-1", "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "cwd": "/proj"}),
		mustLine(t, map[string]any{"type": "message", "id": "ou1", "parentId": nil, "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "unlinked"}}),
	}, t0.Add(3*time.Second))

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	sub, err := h.r.GetSubsession(ctx, "pi:pi-parent", "pi-child-1")
	if err != nil {
		t.Fatalf("GetSubsession(pi-child-1): %v", err)
	}
	if sub.Name != "worker" || sub.AnchorMessageID != "a1" {
		t.Fatalf("subsession = %+v, want name=worker anchor=a1", sub)
	}
	if _, err := h.r.GetSubsession(ctx, "pi:pi-parent", "pi-orphan-1"); err == nil {
		t.Fatal("orphan subsession pi-orphan-1 should not be visible")
	}

	a1, err := h.r.GetMessage(ctx, "pi:pi-parent", "a1")
	if err != nil {
		t.Fatal(err)
	}
	var tp struct {
		Turn struct {
			Usage struct {
				Input  int64 `json:"input"`
				Output int64 `json:"output"`
				Total  int64 `json:"total"`
			} `json:"usage"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(a1.Payload, &tp); err != nil {
		t.Fatal(err)
	}
	if tp.Turn.Usage.Input != 150 || tp.Turn.Usage.Output != 60 || tp.Turn.Usage.Total != 210 {
		t.Fatalf("parent a1 usage = %+v, want input=150 output=60 total=210 (child 500/200 must not be double-counted)", tp.Turn.Usage)
	}
	if len(a1.Subsessions) != 1 || a1.Subsessions[0].ID != "pi-child-1" {
		t.Fatalf("a1 subsessions = %+v, want [pi-child-1]", a1.Subsessions)
	}

	ca1, err := h.r.GetMessage(ctx, "pi:pi-parent", provider.ScopedKey("pi-child-1", "ca1"))
	if err != nil {
		t.Fatalf("GetMessage(ca1): %v", err)
	}
	if err := json.Unmarshal(ca1.Payload, &tp); err != nil {
		t.Fatal(err)
	}
	if tp.Turn.Usage.Input != 500 || tp.Turn.Usage.Output != 200 || tp.Turn.Usage.Total != 700 {
		t.Fatalf("child ca1 usage = %+v, want 500/200/700", tp.Turn.Usage)
	}

	missingSub := filepath.Join(root, "pi-subagents", "2026-01-01T10-00-09_pi-stray.jsonl")
	writeLines(t, missingSub, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-stray", "timestamp": t0.Add(9 * time.Second).Format(time.RFC3339)}),
	}, t0.Add(9*time.Second))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if got := h.sched.OrphanReasons()["provider:pi:parent_missing"]; got != 1 {
		t.Fatalf("provider:pi:parent_missing = %d, want 1 (%+v)", got, h.sched.OrphanReasons())
	}
}

func TestBranchSwitchMarksOldArchiveAndSuppressesEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "--tmp-demo--", "2026-01-01T00-00-00_pi-session.jsonl")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	h := setupPi(t, root, true, t0)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if evs := h.pub.take(); len(evs) != 0 {
		t.Fatalf("cold build emitted %d events, want 0", len(evs))
	}

	appendLine(t, path, `{"type":"message","id":"e10","parentId":"e3","timestamp":"2026-01-01T00:10:00Z","message":{"role":"assistant","content":[{"type":"text","text":"Old branch"}],"stopReason":"stop"}}`, t0.Add(10*time.Minute))
	if err := h.sched.PollHotFiles(ctx, "pi", []string{path}); err != nil {
		t.Fatal(err)
	}
	if evs := h.pub.take(); len(evs) != 0 {
		t.Fatalf("branch switch emitted %d online events (%+v), want 0 (OldArchive=true)", len(evs), evs)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 2 {
		t.Fatalf("messages after branch switch = %d, want 2", n)
	}

	appendLine(t, path, `{"type":"message","id":"e11","parentId":"e10","timestamp":"2026-01-01T00:11:00Z","message":{"role":"user","content":"Continue new branch"}}`, t0.Add(11*time.Minute))
	if err := h.sched.PollHotFiles(ctx, "pi", []string{path}); err != nil {
		t.Fatal(err)
	}
	evs := h.pub.take()
	if len(evs) != 1 || evs[0].kind != store.EventCreated || evs[0].id != "e11" {
		t.Fatalf("linear append after branch switch events = %+v, want [EventCreated e11]", evs)
	}
}

func TestArbitrarySplitIncrementalEqualsFull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	lines := []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-split", "timestamp": t0.Format(time.RFC3339), "cwd": "/repo"}),
		mustLine(t, map[string]any{"type": "model_change", "id": "e1", "parentId": nil, "timestamp": t0.Format(time.RFC3339), "provider": "anthropic", "modelId": "claude-sonnet-4-6"}),
		mustLine(t, map[string]any{"type": "message", "id": "e2", "parentId": "e1", "timestamp": t0.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "hello split"}, map[string]any{"type": "image", "mimeType": "image/png", "data": testPNGBase64}}}}),
		mustLine(t, map[string]any{"type": "message", "id": "e3", "parentId": "e2", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "thinking", "thinking": "plan"}, map[string]any{"type": "text", "text": "reading"}, map[string]any{"type": "toolCall", "id": "c1", "name": "read", "arguments": map[string]any{"path": "/a"}}}, "stopReason": "toolUse", "usage": map[string]any{"input": 100, "cacheRead": 500, "output": 40}}}),
		mustLine(t, map[string]any{"type": "message", "id": "e4", "parentId": "e3", "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "toolResult", "toolCallId": "c1", "content": []any{map[string]any{"type": "text", "text": "file body"}}}}),
		mustLine(t, map[string]any{"type": "message", "id": "e5", "parentId": "e4", "timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "text", "text": "done step"}}, "stopReason": "stop", "usage": map[string]any{"input": 20, "output": 15}}}),
		mustLine(t, map[string]any{"type": "compaction", "id": "e6", "parentId": "e5", "timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "summary": "compacted"}),
		mustLine(t, map[string]any{"type": "branch_summary", "id": "e7", "parentId": "e6", "timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "summary": "branch summary"}),
		mustLine(t, map[string]any{"type": "message", "id": "e8", "parentId": "e7", "timestamp": t0.Add(7 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "follow up"}}),
		mustLine(t, map[string]any{"type": "message", "id": "e9", "parentId": "e8", "timestamp": t0.Add(9 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "text", "text": "final answer"}}, "stopReason": "stop", "usage": map[string]any{"input": 30, "output": 10}}}),
		mustLine(t, map[string]any{"type": "session_info", "id": "e10", "parentId": "e9", "timestamp": t0.Add(10 * time.Second).Format(time.RFC3339), "name": "Split Session"}),
	}

	fullRoot := t.TempDir()
	fullPath := filepath.Join(fullRoot, "--repo--", "2026-01-01T10-00-00_pi-split.jsonl")
	writeLines(t, fullPath, lines, t0.Add(20*time.Second))
	fullH := setupPi(t, fullRoot, false, time.Time{})
	if err := fullH.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	wantMsgs := dumpMessages(t, fullH.st.Home())
	wantSess, err := fullH.r.GetSession(ctx, "pi:pi-split")
	if err != nil {
		t.Fatal(err)
	}

	for k := 1; k < len(lines); k++ {
		t.Run(fmt.Sprintf("split_%d", k), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "--repo--", "2026-01-01T10-00-00_pi-split.jsonl")
			writeLines(t, path, lines[:k], t0.Add(10*time.Second))
			h := setupPi(t, root, false, time.Time{})
			if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
				t.Fatalf("Poll([0:%d]): %v", k, err)
			}
			for i := k; i < len(lines); i++ {
				appendLine(t, path, lines[i], t0.Add(time.Duration(20+i)*time.Second))
			}
			if err := h.sched.PollHotFiles(ctx, "pi", []string{path}); err != nil {
				t.Fatalf("PollHotFiles([%d:N]): %v", k, err)
			}

			gotSess, err := h.r.GetSession(ctx, "pi:pi-split")
			if err != nil {
				t.Fatal(err)
			}
			if gotSess.Content != wantSess.Content || !bytes.Equal(gotSess.Payload, wantSess.Payload) {
				t.Fatalf("split %d session mismatch:\ngot =%q %s\nwant=%q %s", k, gotSess.Content, gotSess.Payload, wantSess.Content, wantSess.Payload)
			}
			gotMsgs := dumpMessages(t, h.st.Home())
			if len(gotMsgs) != len(wantMsgs) {
				t.Fatalf("split %d msg count=%d want=%d", k, len(gotMsgs), len(wantMsgs))
			}
			for id, want := range wantMsgs {
				got, ok := gotMsgs[id]
				if !ok {
					t.Fatalf("split %d missing msg %s", k, id)
				}
				if got.senderID != want.senderID || got.senderName != want.senderName || got.status != want.status ||
					got.replyTo != want.replyTo || got.sourceTime != want.sourceTime || got.textBytes != want.textBytes ||
					got.subCount != want.subCount || !bytes.Equal(got.turnInfo, want.turnInfo) ||
					!bytes.Equal(got.subsessions, want.subsessions) {
					t.Fatalf("split %d msg %s metadata mismatch:\ngot =%+v\nwant=%+v", k, id, got, want)
				}
				if id != "e2" {
					if !bytes.Equal(got.contentVersion, want.contentVersion) {
						t.Fatalf("split %d msg %s content_version mismatch: got=%s want=%s",
							k, id, hex.EncodeToString(got.contentVersion), hex.EncodeToString(want.contentVersion))
					}
					if !bytes.Equal(got.blocks, want.blocks) {
						t.Fatalf("split %d msg %s block_refs mismatch", k, id)
					}
				} else {
					gm, err := h.r.GetMessage(ctx, "pi:pi-split", "e2")
					if err != nil || gm.Content != "hello split" || len(gm.Media) != 1 {
						t.Fatalf("split %d e2 = %+v err=%v", k, gm, err)
					}
				}
			}
		})
	}
}

func TestTolerant64MiBMalformedAndHalfLine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "--tol--", "2026-01-01T10-00-00_pi-tol.jsonl")

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	var wantOffset int64
	writeStr := func(s string) {
		n, werr := f.WriteString(s)
		if werr != nil {
			t.Fatal(werr)
		}
		wantOffset += int64(n)
	}
	writeRepeated := func(b byte, megabytes int) {
		chunk := bytes.Repeat([]byte{b}, 1<<20)
		for range megabytes {
			n, werr := f.Write(chunk)
			if werr != nil {
				t.Fatal(werr)
			}
			wantOffset += int64(n)
		}
	}

	writeStr(mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-tol", "timestamp": t0.Format(time.RFC3339), "cwd": "/tol"}) + "\n")
	writeStr(`{"type":"message","id":"u1","parentId":null,"timestamp":"` + t0.Add(time.Second).Format(time.RFC3339) + `","message":{"role":"user","content":"`)
	writeRepeated('A', 21)
	writeStr("\"}}\n")
	writeStr(mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "first turn open"}}, "stopReason": "toolUse"}}) + "\n")
	writeStr(`{"type":"message","id":"u_huge","parentId":"a1","timestamp":"2026-01-01T10:00:05Z","message":{"role":"user","content":"`)
	writeRepeated('B', 65)
	writeStr("\"}}\n")
	writeStr("{not valid json\n")
	writeStr(mustLine(t, map[string]any{"type": "message", "id": "a2", "parentId": "u_huge", "timestamp": t0.Add(6 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "text", "text": "separate second turn"}}, "stopReason": "stop"}}) + "\n")
	if _, err := f.WriteString(`{"type":"message","id":"u_half","parentId":"a2","timestamp":"2026-01-01T10:00:10Z","message":{"role":"user","content":"half`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	sf, found, err := h.st.Source(ctx, filepath.Base(path))
	if err != nil || !found {
		t.Fatalf("Source found=%v err=%v", found, err)
	}
	if sf.SkippedRecords != 2 {
		t.Fatalf("skipped_records = %d, want 2", sf.SkippedRecords)
	}
	if sf.AcceptedOffset != wantOffset {
		t.Fatalf("accepted_offset = %d, want %d (trailing half-line must not advance)", sf.AcceptedOffset, wantOffset)
	}

	if n := countTable(t, h.st.Home(), "messages"); n != 3 {
		t.Fatalf("messages = %d, want 3 (u1, a1, a2)", n)
	}
	a1, err := h.r.GetMessage(ctx, "pi:pi-tol", "a1")
	if err != nil || a1.Content != "first turn open" {
		t.Fatalf("a1 = %+v err=%v", a1, err)
	}
	a2, err := h.r.GetMessage(ctx, "pi:pi-tol", "a2")
	if err != nil || a2.Content != "separate second turn" || a2.ReplyTo != "" {
		t.Fatalf("a2 = %+v err=%v (must be separate turn with empty replyTo)", a2, err)
	}
	rawDB, err := os.ReadFile(store.SessionsPath(h.st.Home()))
	if err != nil {
		t.Fatal(err)
	}
	if len(rawDB) > 1<<20 {
		t.Fatalf("sessions.db size = %d bytes (> 1 MiB) — Index-Only violated!", len(rawDB))
	}

	af, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := af.WriteString(` complete"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = af.Close()
	if err := h.sched.PollHotFiles(ctx, "pi", []string{path}); err != nil {
		t.Fatal(err)
	}
	uHalf, err := h.r.GetMessage(ctx, "pi:pi-tol", "u_half")
	if err != nil || uHalf.Content != "half complete" {
		t.Fatalf("completed half-line msg = %+v err=%v", uHalf, err)
	}
}

func TestGroupFailureIsolationUnsupportedAncestryAndFIFO(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	mainPath := filepath.Join(root, "--good--", "2026-01-01T10-00-00_pi-good.jsonl")
	subDir := filepath.Join(root, "--good--", "2026-01-01T10-00-00_pi-good", "subagents")
	childPath := filepath.Join(subDir, "2026-01-01T10-00-02_pi-ch.jsonl")
	blockedDir := filepath.Join(root, "--unreadable--")
	if err := os.MkdirAll(blockedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLines(t, filepath.Join(blockedDir, "blocked.jsonl"), []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-blk", "timestamp": t0.Format(time.RFC3339)}),
	}, t0)
	if err := os.Chmod(blockedDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blockedDir, 0o755) })

	goodLines := []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-good", "timestamp": t0.Format(time.RFC3339), "cwd": "/good"}),
		mustLine(t, map[string]any{"type": "message", "id": "u1", "parentId": nil, "timestamp": t0.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "original"}}),
		mustLine(t, map[string]any{"type": "message", "id": "a1", "parentId": "u1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "model": "m", "content": []any{map[string]any{"type": "toolCall", "id": "c1", "name": "subagent", "arguments": map[string]any{}}}, "stopReason": "stop"}}),
	}
	writeLines(t, mainPath, goodLines, t0.Add(2*time.Second))
	writeLines(t, childPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-ch", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "parentToolCallId": "c1", "agent": "helper"}),
		mustLine(t, map[string]any{"type": "message", "id": "cu1", "parentId": nil, "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "sub msg"}}),
	}, t0.Add(3*time.Second))

	fifoPath := filepath.Join(root, "--good--", "trap.jsonl")
	_ = testutil.Mkfifo(t, fifoPath, 0o600)

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 3 {
		t.Fatalf("initial messages = %d, want 3", n)
	}
	if n := countTable(t, h.st.Home(), "subsessions"); n != 1 {
		t.Fatalf("initial subsessions = %d, want 1", n)
	}

	if err := os.Chmod(childPath, 0o000); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 3 || countTable(t, h.st.Home(), "subsessions") != 1 {
		t.Fatalf("M6 violated on chmod 000 child: msgs=%d subs=%d, want 3/1", countTable(t, h.st.Home(), "messages"), countTable(t, h.st.Home(), "subsessions"))
	}
	_ = os.Chmod(childPath, 0o600)

	writeLines(t, mainPath, []string{
		mustLine(t, map[string]any{"type": "session", "version": 4, "id": "pi-good", "timestamp": t0.Format(time.RFC3339)}),
		goodLines[1],
	}, t0.Add(10*time.Second))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 3 {
		t.Fatalf("unsupported version wiped messages: got %d, want 3", n)
	}

	writeLines(t, mainPath, append(goodLines, mustLine(t, map[string]any{
		"type": "message", "id": "bad", "parentId": "nonexistent", "timestamp": t0.Add(12 * time.Second).Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": "broken parent"},
	})), t0.Add(12*time.Second))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 3 {
		t.Fatalf("missing ancestor wiped messages: got %d, want 3", n)
	}

	writeLines(t, mainPath, append(goodLines, mustLine(t, map[string]any{
		"type": "message", "id": "cyc", "parentId": "cyc", "timestamp": t0.Add(13 * time.Second).Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": "cyclic"},
	})), t0.Add(13*time.Second))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 3 {
		t.Fatalf("cyclic ancestry wiped messages: got %d, want 3", n)
	}

	writeLines(t, mainPath, append(goodLines, mustLine(t, map[string]any{
		"type": "message", "id": "u2", "parentId": "a1", "timestamp": t0.Add(15 * time.Second).Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": "repaired"},
	})), t0.Add(15*time.Second))
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, h.st.Home(), "messages"); n != 4 {
		t.Fatalf("after repair messages = %d, want 4", n)
	}
}

func TestImageMediaAbortedStatusesAndRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	pngBytes, _ := base64.StdEncoding.DecodeString(testPNGBase64)

	path := filepath.Join(root, "pi-status.jsonl")
	writeLines(t, path, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-status", "timestamp": t0.Format(time.RFC3339), "cwd": "/tmp"}),
		mustLine(t, map[string]any{"type": "message", "id": "e1", "parentId": nil, "timestamp": t0.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "look"}, map[string]any{"type": "image", "mimeType": "image/png", "data": testPNGBase64}}}}),
		mustLine(t, map[string]any{"type": "message", "id": "e2", "parentId": "e1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "half"}}, "stopReason": "aborted"}}),
		mustLine(t, map[string]any{"type": "message", "id": "e3", "parentId": "e2", "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "retry"}}),
		mustLine(t, map[string]any{"type": "message", "id": "e4", "parentId": "e3", "timestamp": t0.Add(4 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "working"}}}}),
		mustLine(t, map[string]any{"type": "message", "id": "e5", "parentId": "e4", "timestamp": t0.Add(5 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "again"}}),
	}, t0.Add(5*time.Second))

	h := setupPi(t, root, false, time.Time{})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}

	e1, err := h.r.GetMessage(ctx, "pi:pi-status", "e1")
	if err != nil || len(e1.Media) != 1 || e1.Media[0].MIMEType != "image/png" {
		t.Fatalf("e1 media = %+v err=%v", e1, err)
	}
	fileID := strings.TrimPrefix(e1.Media[0].URL, "media://")
	fileID, _, _ = strings.Cut(fileID, ".")
	stored, err := os.ReadFile(filepath.Join(h.st.Home(), "files", fileID))
	if err != nil || !bytes.Equal(stored, pngBytes) {
		t.Fatalf("derived PNG mismatch: len=%d err=%v", len(stored), err)
	}

	e2, err := h.r.GetMessage(ctx, "pi:pi-status", "e2")
	if err != nil || e2.Status != "interrupted" {
		t.Fatalf("e2 status = %q err=%v, want interrupted", e2.Status, err)
	}
	e4, err := h.r.GetMessage(ctx, "pi:pi-status", "e4")
	if err != nil || e4.Status != "interrupted" {
		t.Fatalf("e4 status = %q err=%v, want interrupted", e4.Status, err)
	}

	writeLines(t, path, []string{
		mustLine(t, map[string]any{"type": "session", "version": 3, "id": "pi-status", "timestamp": t0.Format(time.RFC3339), "cwd": "/tmp"}),
		mustLine(t, map[string]any{"type": "message", "id": "e1", "parentId": nil, "timestamp": t0.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "rewritten prefix longer than before"}}),
		mustLine(t, map[string]any{"type": "message", "id": "e2", "parentId": "e1", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "refreshed reply"}}, "stopReason": "stop"}}),
	}, t0.Add(10*time.Second))
	refreshed, err := h.r.GetMessage(ctx, "pi:pi-status", "e2")
	if err != nil || refreshed.Content != "refreshed reply" || refreshed.Status != "succeeded" {
		t.Fatalf("single-session refresh GetMessage(e2) = %+v err=%v", refreshed, err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := h.r.GetSession(ctx, "pi:pi-status"); err == nil {
		t.Fatal("expected GetSession to return error after source deletion")
	}
}
