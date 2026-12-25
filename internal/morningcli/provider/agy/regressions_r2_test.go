package agy_test

import (
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/agy"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
)

func openHarnessAtHome(t *testing.T, home string, roots []string, online func() bool, onlineAt func() time.Time) *harness {
	t.Helper()
	ctx := t.Context()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "agy"})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	pub := &recordingPub{}
	prov := agy.NewAt(roots, st)
	sink := provider.NewSink(st, zerolog.Nop(), online, onlineAt, pub)
	provs := []scan.Provider{prov}
	sched := scan.NewScheduler(st, provs, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	reader, err := query.Open(ctx, st, query.SourceReaders(provs), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		_ = st.Close()
		t.Fatalf("query.Open: %v", err)
	}
	return &harness{home: home, store: st, prov: prov, sched: sched, reader: reader, sink: sink, pub: pub}
}

func closeHarness(h *harness) {
	if h == nil {
		return
	}
	_ = h.reader.Close()
	_ = h.store.Close()
}

func countTableRows(t *testing.T, home, table string) int {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "db", "sessions.db"))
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

func sourceGenerations(t *testing.T, home string) map[string]int64 {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "db", "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT path, generation FROM source_files WHERE format <> 'dir'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := make(map[string]int64)
	for rows.Next() {
		var p string
		var g int64
		if err := rows.Scan(&p, &g); err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = g
	}
	return out
}

// M1: Late parent read failure / FIFO must NOT delete already-indexed child (both cases:
// parent z arrives as FIFO, and existing child a turns into FIFO as parent z arrives).
func TestAgyR2LateParentBlockedPreservesChild(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX FIFO required")
	}
	ctx := t.Context()
	baseT := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("late_fifo_parent_preserves_child", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		createSummariesDB(t, root, false,
			[6]string{"a", "Child A", "", `["file:///workspaces/m1"]`, "z", "sub"},
			[6]string{"z", "Parent Z", "", `["file:///workspaces/m1"]`, "", ""},
		)
		writeLines(t, transcriptPath(root, "a", "transcript_full.jsonl"),
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nchild ask\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "child answer"},
		)
		h := newHarness(t, []string{root}, nil, nil)
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("initial Poll: %v", err)
		}
		ownerA := "agy:" + provider.NativeKey("a")
		msgs, err := h.reader.ListMessages(ctx, ownerA, query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 {
			t.Fatalf("initial child msgs = %d err=%v, want 2", len(msgs.Items), err)
		}

		parentPath := transcriptPath(root, "z", "transcript_full.jsonl")
		if err := os.MkdirAll(filepath.Dir(parentPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if !testutil.Mkfifo(t, parentPath, 0o600) {
			t.Fatal("Mkfifo returned false")
		}

		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("blocked parent Poll: %v", err)
		}
		if got := countTableRows(t, h.home, "sessions"); got != 1 {
			t.Fatalf("sessions count = %d, want 1 (child a preserved)", got)
		}
		msgs, err = h.reader.ListMessages(ctx, ownerA, query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 {
			t.Fatalf("preserved child msgs = %d err=%v, want 2", len(msgs.Items), err)
		}
	})

	t.Run("child_becomes_fifo_while_parent_arrives_preserves_child", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		createSummariesDB(t, root, false,
			[6]string{"a", "Child A", "", `["file:///workspaces/m1"]`, "z", "sub"},
			[6]string{"z", "Parent Z", "", `["file:///workspaces/m1"]`, "", ""},
		)
		childPath := transcriptPath(root, "a", "transcript_full.jsonl")
		writeLines(t, childPath,
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nchild ask\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "child answer"},
		)
		h := newHarness(t, []string{root}, nil, nil)
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("initial Poll: %v", err)
		}

		if err := os.Remove(childPath); err != nil {
			t.Fatal(err)
		}
		if !testutil.Mkfifo(t, childPath, 0o600) {
			t.Fatal("Mkfifo returned false")
		}
		writeLines(t, transcriptPath(root, "z", "transcript_full.jsonl"),
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nparent ask\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "parent answer"},
		)

		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("blocked child + parent Poll: %v", err)
		}
		ownerA := "agy:" + provider.NativeKey("a")
		if got := countTableRows(t, h.home, "sessions"); got != 1 {
			t.Fatalf("sessions count = %d, want 1 (child a preserved)", got)
		}
		if got := countTableRows(t, h.home, "messages"); got != 2 {
			t.Fatalf("messages count = %d, want 2 (child a messages preserved)", got)
		}
		if !h.store.OwnerExists(ctx, ownerA) {
			t.Fatalf("expected %s to remain indexed while blocked", ownerA)
		}
	})
}

// M2: Hot authoritative root switch must update BOTH the new group in B AND the old group z in A
// losing member a, with zero duplicate messages/subsessions and zero duplicate created events.
func TestAgyR2HotRootSwitchUpdatesBothGroups(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rootA := t.TempDir()
	rootB := t.TempDir()
	baseT := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	onlineEpoch := baseT.Add(-time.Minute)

	createSummariesDB(t, rootA, false,
		[6]string{"z", "Parent Z", "", `["file:///workspaces/m2"]`, "", ""},
		[6]string{"a", "Child A", "", `[]`, "z", "sub"},
	)
	writeLines(t, transcriptPath(rootA, "z", "transcript.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nparent prompt\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "parent reply"},
	)
	writeLines(t, transcriptPath(rootA, "a", "transcript.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nchild prompt\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "child reply"},
	)
	writeLines(t, transcriptPath(rootB, "other", "transcript.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nother\n</USER_REQUEST>"},
	)

	h := newHarness(t, []string{rootA, rootB}, func() bool { return true }, func() time.Time { return onlineEpoch })
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	h.pub.drain()

	w := scan.NewWatcher(h.prov.WatchPaths, time.Now)
	_, _ = w.Sync()

	bPath := transcriptPath(rootB, "a", "transcript_full.jsonl")
	writeLines(t, bPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nchild prompt\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "child reply from B"},
	)

	changed, dirty := w.Sync()
	if !changed || !slices.Contains(dirty, bPath) {
		t.Fatalf("Watcher.Sync = (%v, %v), want %q", changed, dirty, bPath)
	}
	if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}

	if got := countTableRows(t, h.home, "subsessions"); got != 0 {
		t.Fatalf("subsessions count = %d, want 0 (a detached from z)", got)
	}
	if got := countTableRows(t, h.home, "messages"); got != 5 {
		t.Fatalf("messages count = %d, want 5 (no duplicates)", got)
	}
	msgsZ, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("z"), query.MessageOptions{Limit: 10})
	if err != nil || len(msgsZ.Items) != 2 || len(msgsZ.Items[1].Subsessions) != 0 {
		t.Fatalf("z messages = %+v err=%v, want 2 msgs and 0 subsessions", msgsZ, err)
	}
	msgsA, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("a"), query.MessageOptions{Limit: 10})
	if err != nil || len(msgsA.Items) != 2 || msgsA.Items[1].Content != "child reply from B" {
		t.Fatalf("a messages = %+v err=%v, want 2 msgs from B", msgsA, err)
	}

	events := h.pub.drain()
	for _, ev := range events {
		if ev.kind == store.EventCreated {
			t.Fatalf("unexpected duplicate EventCreated during root switch: %+v", events)
		}
	}
}

// M3: After restart & deletion of authoritative root B, unchanged fast-path must NOT validate
// stale root A fingerprint against B's projection, and superseded source_files must be cleaned up.
func TestAgyR2RestartAuthoritativeRootDeletedRestoresFallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	home := t.TempDir()
	rootA := t.TempDir()
	rootB := t.TempDir()
	baseT := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	ownerID := "agy:" + provider.NativeKey("conv-m3")

	pathA := transcriptPath(rootA, "conv-m3", "transcript.jsonl")
	writeLines(t, pathA,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfrom A\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "content A"},
	)

	h1 := openHarnessAtHome(t, home, []string{rootA, rootB}, nil, nil)
	if err := h1.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		closeHarness(h1)
		t.Fatalf("Pass 1 Poll: %v", err)
	}
	s1, err := h1.reader.GetSession(ctx, ownerID)
	if err != nil || s1.Content != "content A" {
		closeHarness(h1)
		t.Fatalf("Pass 1 session = %+v err=%v", s1, err)
	}
	closeHarness(h1)
	if got := countTableRows(t, home, "source_files"); got != 1 {
		t.Fatalf("Pass 1 source_files = %d, want 1", got)
	}

	pathB := transcriptPath(rootB, "conv-m3", "transcript_full.jsonl")
	writeLines(t, pathB,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfrom B\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "content B"},
	)
	h2 := openHarnessAtHome(t, home, []string{rootA, rootB}, nil, nil)
	if err := h2.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		closeHarness(h2)
		t.Fatalf("Pass 2 Poll: %v", err)
	}
	s2, err := h2.reader.GetSession(ctx, ownerID)
	if err != nil || s2.Content != "content B" {
		closeHarness(h2)
		t.Fatalf("Pass 2 session = %+v err=%v", s2, err)
	}
	closeHarness(h2)
	if got := countTableRows(t, home, "source_files"); got != 1 {
		t.Fatalf("Pass 2 source_files = %d, want 1 (stale A cleaned up)", got)
	}

	if err := os.RemoveAll(filepath.Join(rootB, "brain")); err != nil {
		t.Fatal(err)
	}
	h3 := openHarnessAtHome(t, home, []string{rootA, rootB}, nil, nil)
	defer closeHarness(h3)
	if err := h3.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Pass 3 Poll: %v", err)
	}
	s3, err := h3.reader.GetSession(ctx, ownerID)
	if err != nil || s3.Content != "content A" {
		t.Fatalf("Pass 3 session content = %q err=%v, want 'content A'", s3.Content, err)
	}
	msgs3, err := h3.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs3.Items) != 2 || msgs3.Items[1].Content != "content A" {
		t.Fatalf("Pass 3 messages = %+v err=%v, want content A readable from A", msgs3, err)
	}
	if got := countTableRows(t, home, "source_files"); got != 1 {
		t.Fatalf("Pass 3 source_files = %d, want 1 (stale B cleaned up)", got)
	}
}

// M4: New higher-tier file containing only an incomplete half-line must NOT wipe existing
// readable session or re-emit created once completed.
func TestAgyR2HalfLineHigherTierPreservesReadableSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	onlineEpoch := baseT.Add(-time.Minute)
	ownerID := "agy:" + provider.NativeKey("a")

	line0 := mustJSON(t, map[string]any{
		"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT",
		"created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nhello half line\n</USER_REQUEST>",
	})
	shortPath := transcriptPath(root, "a", "transcript.jsonl")
	fullPath := transcriptPath(root, "a", "transcript_full.jsonl")
	writeLines(t, shortPath, line0)

	h := newHarness(t, []string{root}, func() bool { return true }, func() time.Time { return onlineEpoch })
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	h.pub.drain()
	msgs, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 1 {
		t.Fatalf("initial msgs = %d err=%v, want 1", len(msgs.Items), err)
	}
	firstMsgID := msgs.Items[0].ID

	if err := os.WriteFile(fullPath, []byte(line0[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.PollHotFiles(ctx, "agy", []string{fullPath}); err != nil {
		t.Fatalf("half-line PollHotFiles: %v", err)
	}
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("half-line Poll: %v", err)
	}
	if got := countTableRows(t, h.home, "sessions"); got != 1 {
		t.Fatalf("sessions count after half-line = %d, want 1 (preserved)", got)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 1 || msgs.Items[0].Content != "hello half line" {
		t.Fatalf("msgs after half-line = %+v err=%v", msgs, err)
	}
	if evs := h.pub.drain(); len(evs) != 0 {
		t.Fatalf("unexpected events during half-line: %+v", evs)
	}

	if err := os.WriteFile(fullPath, []byte(line0+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.PollHotFiles(ctx, "agy", []string{fullPath}); err != nil {
		t.Fatalf("completed PollHotFiles: %v", err)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 1 || msgs.Items[0].ID != firstMsgID {
		t.Fatalf("msgs after completion = %+v err=%v, want same ID %q", msgs, err, firstMsgID)
	}
	for _, ev := range h.pub.drain() {
		if ev.kind == store.EventCreated {
			t.Fatalf("re-emitted EventCreated for %s after higher-tier completion", ev.msgID)
		}
	}
}

// M5: Concurrent Poll + PollHotFiles must be 100% data-race free, AND ParseGroup must always
// use the immutable group snapshot it was scheduled with (never mismatched files vs fingerprint).
func TestAgyR2ConcurrentPollAndHotNoRace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rootA := t.TempDir()
	rootB := t.TempDir()
	baseT := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	createSummariesDB(t, rootA, false,
		[6]string{"z", "Parent Z", "", `["file:///workspaces/m5"]`, "", ""},
		[6]string{"a", "Child A", "", `[]`, "z", "sub"},
	)
	zPath := transcriptPath(rootA, "z", "transcript_full.jsonl")
	aPath := transcriptPath(rootA, "a", "transcript_full.jsonl")
	writeLines(t, zPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nz0\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "zr0"},
	)
	writeLines(t, aPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\na0\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "ar0"},
	)

	h := newHarness(t, []string{rootA}, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 20 {
			_ = h.sched.Poll(ctx, scan.ModeDiscovery)
		}
	})
	wg.Go(func() {
		for range 20 {
			_ = h.sched.PollHotFiles(ctx, "agy", []string{aPath, zPath})
		}
	})
	wg.Go(func() {
		for range 20 {
			if disc, err := h.prov.Discover(ctx); err == nil {
				for _, g := range disc.Groups {
					_ = h.prov.DiscoverPlaceholder(ctx, g)
				}
			}
		}
	})
	wg.Wait()

	writeLines(t, transcriptPath(rootA, "plan-x", "transcript.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfrom A\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "reply A"},
	)
	h2 := newHarness(t, []string{rootA, rootB}, nil, nil)
	discA, err := h2.prov.Discover(ctx)
	if err != nil {
		t.Fatalf("Discover A: %v", err)
	}
	var oldGroupA scan.Group
	for _, g := range discA.Groups {
		if g.Key == "plan-x" {
			oldGroupA = g
		}
	}
	if oldGroupA.Key == "" {
		t.Fatal("missing plan-x in Discover A")
	}

	bPath := transcriptPath(rootB, "plan-x", "transcript_full.jsonl")
	writeLines(t, bPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfrom B\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "reply B"},
	)
	if _, err := h2.prov.ResolveFiles(ctx, []string{bPath}); err != nil {
		t.Fatalf("ResolveFiles B: %v", err)
	}

	res, err := h2.prov.ParseGroup(ctx, oldGroupA, &scan.ParseContext{})
	if err != nil {
		t.Fatalf("ParseGroup(oldGroupA): %v", err)
	}
	if res.Write == nil || res.Write.Content != "reply A" || len(res.Write.Sources) != 1 || res.Write.Sources[0].Path != oldGroupA.Files[0] {
		t.Fatalf("stale group ParseGroup mismatch: content=%q sources=%+v want path=%q",
			res.Write.Content, res.Write.Sources, oldGroupA.Files[0])
	}
}

// M6: Child directory symlinks inside a configured root must NEVER be followed,
// while a symlinked configured root directory itself remains allowed.
func TestAgyR2ChildDirSymlinkBlockedWhileRootSymlinkAllowed(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks required")
	}
	ctx := t.Context()
	baseT := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)

	realRoot := t.TempDir()
	symlinkRoot := filepath.Join(t.TempDir(), "linked-root")
	if err := os.Symlink(realRoot, symlinkRoot); err != nil {
		t.Fatal(err)
	}
	outsideRoot := t.TempDir()

	writeLines(t, transcriptPath(realRoot, "inside", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\ninside prompt\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "inside ok"},
	)

	outsideLogs := filepath.Join(outsideRoot, "secret-logs")
	writeLines(t, filepath.Join(outsideLogs, "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\noutside\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "outside"},
	)

	sysGenDir := filepath.Join(realRoot, "brain", "c", ".system_generated")
	if err := os.MkdirAll(sysGenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideLogs, filepath.Join(sysGenDir, "logs")); err != nil {
		t.Fatal(err)
	}

	outsideChunks := filepath.Join(outsideRoot, "secret-chunks")
	writeLines(t, filepath.Join(outsideChunks, "transcript_full", "chunk_1.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\noutside chunk\n</USER_REQUEST>"},
	)
	dLogsDir := filepath.Join(realRoot, "brain", "d", ".system_generated", "logs")
	if err := os.MkdirAll(dLogsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideChunks, filepath.Join(dLogsDir, "chunks")); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, []string{symlinkRoot}, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if !h.store.OwnerExists(ctx, "agy:"+provider.NativeKey("inside")) {
		t.Fatal("symlinked configured root should still be indexed")
	}
	if h.store.OwnerExists(ctx, "agy:"+provider.NativeKey("c")) {
		t.Fatal("symlinked child logs directory MUST NOT be followed")
	}
	if h.store.OwnerExists(ctx, "agy:"+provider.NativeKey("d")) {
		t.Fatal("symlinked child chunks directory MUST NOT be followed")
	}
}

// M7: Temporarily unreadable .db / conversation_summaries.db must preserve old group & usage
// intact and recover cleanly once permissions are restored.
func TestAgyR2UnreadableSupplementDBPreservesUsageAndRecovers(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("non-root POSIX chmod 000 required")
	}
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	onlineEpoch := baseT.Add(-time.Minute)
	ownerID := "agy:" + provider.NativeKey("conv-m7")

	createSummariesDB(t, root, false,
		[6]string{"conv-m7", "M7 Title", "", `["file:///workspaces/m7"]`, "", ""},
	)
	tPath := transcriptPath(root, "conv-m7", "transcript_full.jsonl")
	writeLines(t, tPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nturn1\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "input_tokens": 10, "output_tokens": 7, "content": "reply1"},
	)

	dbPath := filepath.Join(root, "conversations", "conv-m7.db")
	cdb := openSynthDB(t, dbPath, false)
	createConvDBSchema(t, cdb)
	if _, err := cdb.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		createdAt:  baseT.Add(time.Second),
		finishedAt: baseT.Add(1500 * time.Millisecond),
		input:      10,
		output:     7,
		cacheWrite: 30,
	})); err != nil {
		t.Fatal(err)
	}
	_ = cdb.Close()

	h := newHarness(t, []string{root}, func() bool { return true }, func() time.Time { return onlineEpoch })
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	h.pub.drain()
	msgs, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("initial msgs = %d err=%v", len(msgs.Items), err)
	}
	ti := decodeTurnInfo(t, msgs.Items[1])
	if ti.Turn.Usage == nil || ti.Turn.Usage.CacheWrite != 30 || ti.Turn.Usage.Total != 47 {
		t.Fatalf("initial usage = %+v, want cacheWrite=30 total=47", ti.Turn.Usage)
	}

	if err := os.Chmod(dbPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dbPath, 0o600) })
	appendLine(t, tPath, map[string]any{
		"step_index": 2, "source": "USER_EXPLICIT", "type": "USER_INPUT",
		"created_at": baseT.Add(5 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nturn2\n</USER_REQUEST>",
	})

	if err := h.sched.PollHotFiles(ctx, "agy", []string{tPath}); err != nil {
		t.Fatalf("unreadable db PollHotFiles: %v", err)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("while db unreadable, msgs = %d err=%v, want old 2 preserved", len(msgs.Items), err)
	}
	ti = decodeTurnInfo(t, msgs.Items[1])
	if ti.Turn.Usage == nil || ti.Turn.Usage.CacheWrite != 30 || ti.Turn.Usage.Total != 47 {
		t.Fatalf("while db unreadable, usage degraded to %+v, want cacheWrite=30 total=47", ti.Turn.Usage)
	}
	if evs := h.pub.drain(); len(evs) != 0 {
		t.Fatalf("unexpected events while db unreadable: %+v", evs)
	}

	if err := os.Chmod(dbPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.PollHotFiles(ctx, "agy", []string{tPath}); err != nil {
		t.Fatalf("recovered PollHotFiles: %v", err)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 3 {
		t.Fatalf("after recovery, msgs = %d err=%v, want 3", len(msgs.Items), err)
	}
	ti = decodeTurnInfo(t, msgs.Items[1])
	if ti.Turn.Usage == nil || ti.Turn.Usage.CacheWrite != 30 || ti.Turn.Usage.Total != 47 {
		t.Fatalf("after recovery, usage = %+v, want cacheWrite=30 total=47", ti.Turn.Usage)
	}

	sumDBPath := filepath.Join(root, "conversation_summaries.db")
	if err := os.Chmod(sumDBPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sumDBPath, 0o600) })
	appendLine(t, tPath, map[string]any{
		"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": baseT.Add(6 * time.Second).Format(time.RFC3339), "content": "reply2",
	})
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("unreadable summaries Poll: %v", err)
	}
	sess, err := h.reader.GetSession(ctx, ownerID)
	var sp struct {
		CWD string `json:"cwd"`
	}
	_ = json.Unmarshal(sess.Payload, &sp)
	if err != nil || sp.CWD != "/workspaces/m7" {
		t.Fatalf("while summaries unreadable, session = %+v cwd=%q err=%v, want preserved CWD", sess, sp.CWD, err)
	}
	if err := os.Chmod(sumDBPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("recovered summaries Poll: %v", err)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 4 {
		t.Fatalf("after summaries recovery, msgs = %d err=%v, want 4", len(msgs.Items), err)
	}
}

// M8: Whole-turn durationMs must use firstStep.db.f1 (fallback firstStep.jsonl.ts) and
// lastStep.db.f7 (fallback lastStep.jsonl.ts) when only partial steps have .db timestamps.
func TestAgyR2PartialDBTimingWholeTurnDuration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)

	writeLines(t, transcriptPath(root, "partial-first", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nq\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(1 * time.Second).Format(time.RFC3339), "thinking": "step1"},
		map[string]any{"step_index": 2, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "step2"},
	)
	db1 := openSynthDB(t, filepath.Join(root, "conversations", "partial-first.db"), false)
	createConvDBSchema(t, db1)
	if _, err := db1.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		createdAt:  baseT.Add(1 * time.Second),
		finishedAt: baseT.Add(1100 * time.Millisecond),
	})); err != nil {
		t.Fatal(err)
	}
	_ = db1.Close()

	writeLines(t, transcriptPath(root, "partial-last", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nq\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(1 * time.Second).Format(time.RFC3339), "thinking": "step1"},
		map[string]any{"step_index": 2, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "step2"},
	)
	db2 := openSynthDB(t, filepath.Join(root, "conversations", "partial-last.db"), false)
	createConvDBSchema(t, db2)
	if _, err := db2.Exec(`INSERT INTO steps (idx, metadata) VALUES (2, ?)`, encodeStepMeta(synthStepMeta{
		createdAt:  baseT.Add(2 * time.Second),
		finishedAt: baseT.Add(2100 * time.Millisecond),
	})); err != nil {
		t.Fatal(err)
	}
	_ = db2.Close()

	h := newHarness(t, []string{root}, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	msgs1, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("partial-first"), query.MessageOptions{Limit: 10})
	if err != nil || len(msgs1.Items) != 2 {
		t.Fatalf("partial-first msgs = %d err=%v", len(msgs1.Items), err)
	}
	if got := decodeTurnInfo(t, msgs1.Items[1]).Turn.DurationMS; got != 1000 {
		t.Fatalf("partial-first durationMs = %d, want 1000", got)
	}

	msgs2, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("partial-last"), query.MessageOptions{Limit: 10})
	if err != nil || len(msgs2.Items) != 2 {
		t.Fatalf("partial-last msgs = %d err=%v", len(msgs2.Items), err)
	}
	if got := decodeTurnInfo(t, msgs2.Items[1]).Turn.DurationMS; got != 1100 {
		t.Fatalf("partial-last durationMs = %d, want 1100", got)
	}
}

// M9a: Child .db writing a response_id ahead of child transcript must NOT dedup parent's usage to zero.
func TestAgyR2DedupDBAheadOfChildTranscript(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)

	createSummariesDB(t, root, false,
		[6]string{"p", "Parent", "", `["file:///workspaces/m9a"]`, "", ""},
		[6]string{"c", "Child", "", `[]`, "p", "sub"},
	)
	writeLines(t, transcriptPath(root, "p", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nstart\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "input_tokens": 10, "output_tokens": 7, "content": "parent reply"},
	)
	childPath := transcriptPath(root, "c", "transcript_full.jsonl")
	writeLines(t, childPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nchild task\n</USER_REQUEST>"},
	)

	pdb := openSynthDB(t, filepath.Join(root, "conversations", "p.db"), false)
	createConvDBSchema(t, pdb)
	if _, err := pdb.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		input: 10, output: 7, responseID: "resp-shared",
	})); err != nil {
		t.Fatal(err)
	}
	_ = pdb.Close()

	cdb := openSynthDB(t, filepath.Join(root, "conversations", "c.db"), false)
	createConvDBSchema(t, cdb)
	if _, err := cdb.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		input: 10, output: 7, responseID: "resp-shared",
	})); err != nil {
		t.Fatal(err)
	}
	_ = cdb.Close()

	h := newHarness(t, []string{root}, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll 1: %v", err)
	}
	ownerP := "agy:" + provider.NativeKey("p")
	msgs, err := h.reader.ListMessages(ctx, ownerP, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("Poll 1 msgs = %d err=%v", len(msgs.Items), err)
	}
	ti := decodeTurnInfo(t, msgs.Items[1])
	if ti.Turn.Usage == nil || ti.Turn.Usage.Total != 17 {
		t.Fatalf("Poll 1 parent usage = %+v, want total=17 (not zeroed by unprojected child DB step)", ti.Turn.Usage)
	}

	appendLine(t, childPath, map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "input_tokens": 10, "output_tokens": 7, "content": "child done",
	})
	if err := h.sched.PollHotFiles(ctx, "agy", []string{childPath}); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerP, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("Poll 2 parent msgs = %d err=%v", len(msgs.Items), err)
	}
	if decodeTurnInfo(t, msgs.Items[1]).Turn.Usage != nil {
		t.Fatalf("Poll 2 parent usage should be deduped once child planner response arrived: %+v", decodeTurnInfo(t, msgs.Items[1]).Turn.Usage)
	}
	subMsgs, err := h.reader.ListMessages(ctx, ownerP, query.MessageOptions{Subsession: provider.NativeKey("c"), Limit: 10})
	if err != nil || len(subMsgs.Items) != 2 {
		t.Fatalf("Poll 2 child msgs = %d err=%v", len(subMsgs.Items), err)
	}
	if got := decodeTurnInfo(t, subMsgs.Items[1]).Turn.Usage; got == nil || got.Total != 17 {
		t.Fatalf("Poll 2 child usage = %+v, want total=17", got)
	}
}

// M9b: Same-conversation .db writing a later step ahead of JSONL must NOT dedup earlier step to zero.
func TestAgyR2DedupDBAheadOfSameFileStep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 21, 15, 30, 0, 0, time.UTC)

	tPath := transcriptPath(root, "single-m9", "transcript_full.jsonl")
	writeLines(t, tPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nhi\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "input_tokens": 10, "output_tokens": 7, "content": "step1"},
	)
	db := openSynthDB(t, filepath.Join(root, "conversations", "single-m9.db"), false)
	createConvDBSchema(t, db)
	for _, idx := range []int{1, 2} {
		if _, err := db.Exec(`INSERT INTO steps (idx, metadata) VALUES (?, ?)`, idx, encodeStepMeta(synthStepMeta{
			input: 10, output: 7, responseID: "resp-same",
		})); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	h := newHarness(t, []string{root}, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll 1: %v", err)
	}
	owner := "agy:" + provider.NativeKey("single-m9")
	msgs, err := h.reader.ListMessages(ctx, owner, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("Poll 1 msgs = %d err=%v", len(msgs.Items), err)
	}
	if got := decodeTurnInfo(t, msgs.Items[1]).Turn.Usage; got == nil || got.Total != 17 {
		t.Fatalf("Poll 1 usage = %+v, want total=17 (step 2 not yet in JSONL)", got)
	}

	appendLine(t, tPath, map[string]any{
		"step_index": 2, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "input_tokens": 10, "output_tokens": 7, "content": "step2",
	})
	if err := h.sched.PollHotFiles(ctx, "agy", []string{tPath}); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}
	msgs, err = h.reader.ListMessages(ctx, owner, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("Poll 2 msgs = %d err=%v", len(msgs.Items), err)
	}
	if got := decodeTurnInfo(t, msgs.Items[1]).Turn.Usage; got == nil || got.Total != 17 {
		t.Fatalf("Poll 2 usage = %+v, want total=17", got)
	}
}

// M10a: Warm chunk append (adding chunk_10.jsonl while chunk_2.jsonl is unchanged) must keep
// chunk_2.jsonl generation at 1 and produce byte-identical block_refs to cold build.
func TestAgyR2WarmChunkPreservesPriorGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)

	c2 := transcriptPath(root, "chunk-m10", filepath.Join("chunks", "transcript_full", "chunk_2.jsonl"))
	c10 := transcriptPath(root, "chunk-m10", filepath.Join("chunks", "transcript_full", "chunk_10.jsonl"))
	writeLines(t, c2,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nrun tools\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "tool_calls": []map[string]any{
			{"name": "shell", "args": map[string]any{"cmd": "echo 1"}},
			{"name": "shell", "args": map[string]any{"cmd": "echo 2"}},
		}},
	)

	hWarm := newHarness(t, []string{root}, nil, nil)
	if err := hWarm.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("warm Poll 1: %v", err)
	}

	writeLines(t, c10,
		map[string]any{"step_index": 2, "source": "MODEL", "type": "GENERIC", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "out1"},
		map[string]any{"step_index": 3, "source": "MODEL", "type": "GENERIC", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "out2"},
	)
	if err := hWarm.sched.PollHotFiles(ctx, "agy", []string{c10}); err != nil {
		t.Fatalf("warm PollHotFiles(c10): %v", err)
	}

	gens := sourceGenerations(t, hWarm.home)
	if gens["chunk_2.jsonl"] != 1 || gens["chunk_10.jsonl"] != 1 {
		t.Fatalf("warm chunk generations = %+v, want chunk_2=1, chunk_10=1", gens)
	}

	hCold := newHarness(t, []string{root}, nil, nil)
	if err := hCold.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("cold Poll: %v", err)
	}
	warmDigest := dumpMessageDigest(t, hWarm.home)
	coldDigest := dumpMessageDigest(t, hCold.home)
	if !slices.Equal(warmDigest, coldDigest) {
		t.Fatalf("warm chunk block_refs mismatch vs cold build!\nwarm: %v\ncold: %v", warmDigest, coldDigest)
	}
}

// M10b: Overwriting an existing step_index with identical content (same content_version)
// must still update block_refs in SQLite to match cold build while keeping events silent.
func TestAgyR2SameValueStepRewriteUpdatesBlockRefsSilently(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	onlineEpoch := baseT.Add(-time.Minute)

	tPath := transcriptPath(root, "same-val", "transcript_full.jsonl")
	step1 := map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "identical body",
	}
	writeLines(t, tPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nhi\n</USER_REQUEST>"},
		step1,
	)

	hWarm := newHarness(t, []string{root}, func() bool { return true }, func() time.Time { return onlineEpoch })
	if err := hWarm.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("warm Poll: %v", err)
	}
	hWarm.pub.drain()

	appendLine(t, tPath, step1)
	if err := hWarm.sched.PollHotFiles(ctx, "agy", []string{tPath}); err != nil {
		t.Fatalf("warm PollHotFiles: %v", err)
	}
	if evs := hWarm.pub.drain(); len(evs) != 0 {
		t.Fatalf("same-value rewrite must stay silent, got events: %+v", evs)
	}

	hCold := newHarness(t, []string{root}, nil, nil)
	if err := hCold.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("cold Poll: %v", err)
	}
	warmDigest := dumpMessageDigest(t, hWarm.home)
	coldDigest := dumpMessageDigest(t, hCold.home)
	if !slices.Equal(warmDigest, coldDigest) {
		t.Fatalf("same-value rewrite block_refs mismatch vs cold build!\nwarm: %v\ncold: %v", warmDigest, coldDigest)
	}
}

// M11: ResolveFiles, ResolveOwner, and RefreshSession must NOT walk unrelated sessions or
// scan conversations/ (keeping EncryptedSkipped=0 and latency tiny). Also verifies empty
// brain/<id> + encrypted conversations/<id>.db is counted only ONCE during Discover.
func TestAgyR2HotAndRefreshDoNotWalkUnrelatedSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)

	targetPath := transcriptPath(root, "target-conv", "transcript_full.jsonl")
	writeLines(t, targetPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\ntarget\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "ok"},
	)
	for i := range 600 {
		id := fmt.Sprintf("unrelated-%04d", i)
		p := filepath.Join(root, "brain", id, ".system_generated", "logs")
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "brain", "enc-both"), 0o755); err != nil {
		t.Fatal(err)
	}
	encPath := filepath.Join(root, "conversations", "enc-both.db")
	if err := os.MkdirAll(filepath.Dir(encPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(encPath, []byte("encrypted-placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, []string{root}, nil, nil)
	ownerID := "agy:" + provider.NativeKey("target-conv")

	groups, err := h.prov.ResolveFiles(ctx, []string{targetPath})
	if err != nil {
		t.Fatalf("ResolveFiles: %v", err)
	}
	if len(groups) != 1 || groups[0].OwnerID != ownerID {
		t.Fatalf("ResolveFiles = %+v, want 1 group for %s", groups, ownerID)
	}
	if got := h.prov.EncryptedSkipped(); got != 0 {
		t.Fatalf("ResolveFiles walked unrelated dirs: EncryptedSkipped = %d, want 0", got)
	}

	g, found, err := h.prov.ResolveOwner(ctx, ownerID)
	if err != nil || !found || g.OwnerID != ownerID {
		t.Fatalf("ResolveOwner = (%+v, %v, %v), want found %s", g, found, err, ownerID)
	}
	if got := h.prov.EncryptedSkipped(); got != 0 {
		t.Fatalf("ResolveOwner walked unrelated dirs: EncryptedSkipped = %d, want 0", got)
	}

	if err := h.sched.RefreshSession(ctx, "agy", ownerID); err != nil {
		t.Fatalf("RefreshSession: %v", err)
	}
	if got := h.prov.EncryptedSkipped(); got != 0 {
		t.Fatalf("RefreshSession walked unrelated dirs: EncryptedSkipped = %d, want 0", got)
	}
	if got := countTableRows(t, h.home, "sessions"); got != 1 {
		t.Fatalf("sessions count = %d, want 1", got)
	}

	if _, err := h.prov.Discover(ctx); err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := h.prov.EncryptedSkipped(); got != 1 {
		t.Fatalf("Discover EncryptedSkipped = %d, want 1 (no double-count)", got)
	}
	if !strings.Contains(targetPath, "target-conv") {
		t.Fatal("sanity")
	}
}
