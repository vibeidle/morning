package agy_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

func distinctMessageIDCount(t *testing.T, home string) (totalRows, distinctIDs int) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "db", "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow("SELECT COUNT(*), COUNT(DISTINCT id) FROM messages").Scan(&totalRows, &distinctIDs); err != nil {
		t.Fatal(err)
	}
	return totalRows, distinctIDs
}

// M2 (R3): Cross-root hot switch must be atomic when EITHER the winning side (B/conversations/kid.db)
// OR the losing side (A/conversations/zed.db) is unreadable: pre-switch projection stays intact
// (5 rows, 5 distinct IDs, 1 subsession, 0 duplicate/lost messages) until both sides recover and commit together.
func TestAgyR3CrossRootSwitchBlockedEitherSide(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod 000 required")
	}
	if os.Geteuid() == 0 {
		t.Skip("chmod 000 does not block root")
	}
	ctx := t.Context()

	runCase := func(t *testing.T, blockTarget bool) {
		t.Helper()
		rootA := t.TempDir()
		rootB := t.TempDir()
		baseT := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
		onlineEpoch := baseT.Add(-time.Minute)

		createSummariesDB(t, rootA, false,
			[6]string{"zed", "Parent Zed", "", `["file:///workspaces/r3-m2"]`, "", ""},
			[6]string{"kid", "Child Kid", "", `[]`, "zed", "sub"},
		)
		writeLines(t, transcriptPath(rootA, "zed", "transcript.jsonl"),
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nzed prompt\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "zed reply"},
		)
		writeLines(t, transcriptPath(rootA, "kid", "transcript.jsonl"),
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nkid prompt\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "kid reply from A"},
		)
		writeLines(t, transcriptPath(rootB, "other", "transcript.jsonl"),
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nother\n</USER_REQUEST>"},
		)

		zedDBPath := filepath.Join(rootA, "conversations", "zed.db")
		dbZ := openSynthDB(t, zedDBPath, false)
		createConvDBSchema(t, dbZ)
		if _, err := dbZ.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{input: 5, output: 3})); err != nil {
			t.Fatal(err)
		}
		_ = dbZ.Close()

		h := newHarness(t, []string{rootA, rootB}, func() bool { return true }, func() time.Time { return onlineEpoch })
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("initial Poll: %v", err)
		}
		h.pub.drain()

		rows, distinct := distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("initial messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}

		w := scan.NewWatcher(h.prov.WatchPaths, time.Now)
		_, _ = w.Sync()

		kidDBPath := filepath.Join(rootB, "conversations", "kid.db")
		dbK := openSynthDB(t, kidDBPath, false)
		createConvDBSchema(t, dbK)
		if _, err := dbK.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{input: 11, output: 7})); err != nil {
			t.Fatal(err)
		}
		_ = dbK.Close()

		blockedDB := zedDBPath
		if blockTarget {
			blockedDB = kidDBPath
		}
		if err := os.Chmod(blockedDB, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(blockedDB, 0o600) })

		bKidPath := transcriptPath(rootB, "kid", "transcript_full.jsonl")
		writeLines(t, bKidPath,
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nkid prompt\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "kid reply from B"},
		)

		_, dirty := w.Sync()
		if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
			t.Fatalf("blocked PollHotFiles: %v", err)
		}

		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("while blocked (hot): messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		if got := countTableRows(t, h.home, "subsessions"); got != 1 {
			t.Fatalf("while blocked (hot): subsessions = %d, want 1", got)
		}
		if evs := h.pub.drain(); len(evs) != 0 {
			t.Fatalf("while blocked (hot): unexpected events %+v", evs)
		}

		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("while blocked full Poll: %v", err)
		}
		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("while blocked (full Poll): messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		if got := countTableRows(t, h.home, "subsessions"); got != 1 {
			t.Fatalf("while blocked (full Poll): subsessions = %d, want 1", got)
		}
		if got := countTableRows(t, h.home, "sessions"); got != 2 {
			t.Fatalf("while blocked (full Poll): sessions = %d, want 2 (no phantom placeholder)", got)
		}

		if err := os.Chmod(blockedDB, 0o600); err != nil {
			t.Fatal(err)
		}
		changed, dirty := w.Sync()
		if !changed || !slices.Contains(dirty, blockedDB) {
			t.Fatalf("recovery Watcher.Sync = (%v, %v), want %q", changed, dirty, blockedDB)
		}
		if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
			t.Fatalf("recovery PollHotFiles: %v", err)
		}

		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("after recovery: messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		if got := countTableRows(t, h.home, "subsessions"); got != 0 {
			t.Fatalf("after recovery: subsessions = %d, want 0", got)
		}
		msgsZ, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("zed"), query.MessageOptions{Limit: 10})
		if err != nil || len(msgsZ.Items) != 2 || len(msgsZ.Items[1].Subsessions) != 0 {
			t.Fatalf("after recovery zed = %+v err=%v, want 2 msgs and 0 subsessions", msgsZ, err)
		}
		msgsK, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("kid"), query.MessageOptions{Limit: 10})
		if err != nil || len(msgsK.Items) != 2 || msgsK.Items[1].Content != "kid reply from B" {
			t.Fatalf("after recovery kid = %+v err=%v, want 2 msgs from B", msgsK, err)
		}
		for _, ev := range h.pub.drain() {
			if ev.kind == store.EventCreated {
				t.Fatalf("unexpected duplicate EventCreated on recovery: %+v", ev)
			}
		}
	}

	t.Run("case_a_target_kid_db_blocked", func(t *testing.T) {
		t.Parallel()
		runCase(t, true)
	})
	t.Run("case_b_source_zed_db_blocked", func(t *testing.T) {
		t.Parallel()
		runCase(t, false)
	})
}

// M6 (R3): A symlinked <root>/conversations directory pointing outside configured roots must NEVER
// influence candidate selection (compositeModTime), group fingerprints, or WatchPaths().
func TestAgyR3ConversationsDirSymlinkIgnoredInSelectionAndWatch(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	ctx := t.Context()
	rootA := t.TempDir()
	rootB := t.TempDir()
	outside := t.TempDir()
	baseT := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)

	aPath := transcriptPath(rootA, "pick", "transcript.jsonl")
	bPath := transcriptPath(rootB, "pick", "transcript.jsonl")
	writeLines(t, aPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\npick\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "from A"},
	)
	writeLines(t, bPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\npick\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "from B"},
	)
	tOld := baseT
	tNew := baseT.Add(time.Second)
	if err := os.Chtimes(aPath, tOld, tOld); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(bPath, tNew, tNew); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, []string{rootA, rootB}, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll 1: %v", err)
	}
	ownerID := "agy:" + provider.NativeKey("pick")
	msgs, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 || msgs.Items[1].Content != "from B" {
		t.Fatalf("Poll 1 content = %+v err=%v, want from B", msgs, err)
	}

	outDB := filepath.Join(outside, "pick.db")
	db := openSynthDB(t, outDB, false)
	createConvDBSchema(t, db)
	if _, err := db.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{input: 99, output: 1})); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	tNewer := baseT.Add(30 * time.Second)
	if err := os.Chtimes(outDB, tNewer, tNewer); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(rootA, "conversations")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rootB, "conversations")); err != nil {
		t.Fatal(err)
	}

	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll 2: %v", err)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 || msgs.Items[1].Content != "from B" {
		t.Fatalf("Poll 2 flipped authority via symlinked conversations/: content = %+v err=%v, want from B", msgs, err)
	}
	if u := decodeTurnInfo(t, msgs.Items[1]).Turn.Usage; u != nil && u.Total > 0 {
		t.Fatalf("symlinked conversations/ leaked outside DB usage: %+v", u)
	}

	watchPaths := h.prov.WatchPaths()
	for _, forbidden := range []string{
		filepath.Join(rootA, "conversations"),
		filepath.Join(rootA, "conversations", "pick.db"),
		filepath.Join(rootB, "conversations"),
		filepath.Join(rootB, "conversations", "pick.db"),
	} {
		if slices.Contains(watchPaths, filepath.Clean(forbidden)) {
			t.Fatalf("WatchPaths must skip symlinked conversations/, got %q in %v", forbidden, watchPaths)
		}
	}
}

// M7 (R3): When conversation_summaries.db is chmod 000 while a transcript receives an append,
// restoring chmod 0600 (without changing any SQLite rows) must retry previously blocked groups
// on both hot poll (ResolveFiles([conversation_summaries.db])) and full Poll.
func TestAgyR3SummariesDBRecoveryRetriesBlockedAppends(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod 000 required")
	}
	if os.Geteuid() == 0 {
		t.Skip("chmod 000 does not block root")
	}
	ctx := t.Context()

	runMode := func(t *testing.T, recoverViaFullPoll bool) {
		t.Helper()
		root := t.TempDir()
		baseT := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
		onlineEpoch := baseT.Add(-time.Minute)

		createSummariesDB(t, root, false,
			[6]string{"sum-rec", "Summaries Recovery", "", `["file:///workspaces/m7"]`, "", ""},
		)
		sumDBPath := filepath.Join(root, "conversation_summaries.db")
		tPath := transcriptPath(root, "sum-rec", "transcript_full.jsonl")
		writeLines(t, tPath,
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nq1\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "a1"},
		)

		h := newHarness(t, []string{root}, func() bool { return true }, func() time.Time { return onlineEpoch })
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("initial Poll: %v", err)
		}
		h.pub.drain()

		ownerID := "agy:" + provider.NativeKey("sum-rec")
		w := scan.NewWatcher(h.prov.WatchPaths, time.Now)
		_, _ = w.Sync()

		if err := os.Chmod(sumDBPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sumDBPath, 0o600) })

		appendLine(t, tPath, map[string]any{
			"step_index": 2, "source": "USER_EXPLICIT", "type": "USER_INPUT",
			"created_at": baseT.Add(2 * time.Second).Format(time.RFC3339),
			"content":    "<USER_REQUEST>\nq2 while blocked\n</USER_REQUEST>",
		})

		mode, dirty := w.PollHot()
		if mode != scan.ModeActive || len(dirty) == 0 {
			_, dirty = w.Sync()
		}
		if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
			t.Fatalf("blocked PollHotFiles: %v", err)
		}
		msgs, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 {
			t.Fatalf("while blocked: msgs = %d err=%v, want 2", len(msgs.Items), err)
		}
		if evs := h.pub.drain(); len(evs) != 0 {
			t.Fatalf("while blocked: unexpected events %+v", evs)
		}

		if err := os.Chmod(sumDBPath, 0o600); err != nil {
			t.Fatal(err)
		}

		if recoverViaFullPoll {
			if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
				t.Fatalf("recovery Poll: %v", err)
			}
		} else {
			mode, dirty = w.PollHot()
			if mode != scan.ModeActive || !slices.Equal(dirty, []string{sumDBPath}) {
				t.Fatalf("recovery PollHot = (%v, %v), want ModeActive [%s]", mode, dirty, sumDBPath)
			}
			if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
				t.Fatalf("recovery PollHotFiles: %v", err)
			}
		}

		msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 3 {
			t.Fatalf("after recovery: msgs = %d err=%v, want 3", len(msgs.Items), err)
		}
		created := 0
		for _, ev := range h.pub.drain() {
			if ev.kind == store.EventCreated {
				created++
			}
		}
		if created != 1 {
			t.Fatalf("after recovery: created events = %d, want 1", created)
		}
	}

	t.Run("hot_poll_recovery", func(t *testing.T) {
		t.Parallel()
		runMode(t, false)
	})
	t.Run("full_poll_recovery", func(t *testing.T) {
		t.Parallel()
		runMode(t, true)
	})
}

// M9 (R3): A child MODEL/PLANNER_RESPONSE with status=RUNNING and NO blocks (no thinking/content/tool_calls)
// will be dropped as an empty turn and therefore MUST NOT claim/win response_id dedup and zero out
// parent+child total usage. Total must stay 27 across all 3 states: initial -> RUNNING empty -> DONE.
func TestAgyR3RunningEmptyChildStepDoesNotZeroDedupUsage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	createSummariesDB(t, root, false,
		[6]string{"p-m9r3", "Parent", "", `["file:///workspaces/m9r3"]`, "", ""},
		[6]string{"c-m9r3", "Child", "", `[]`, "p-m9r3", "sub"},
	)
	pPath := transcriptPath(root, "p-m9r3", "transcript_full.jsonl")
	cPath := transcriptPath(root, "c-m9r3", "transcript_full.jsonl")
	writeLines(t, pPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\ngo\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "input_tokens": 21, "output_tokens": 6, "content": "parent plan"},
	)
	writeLines(t, cPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nchild task\n</USER_REQUEST>"},
	)

	for _, id := range []string{"p-m9r3", "c-m9r3"} {
		db := openSynthDB(t, filepath.Join(root, "conversations", id+".db"), false)
		createConvDBSchema(t, db)
		if _, err := db.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
			input: 21, output: 6, responseID: "resp-shared-r3",
		})); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
	}

	h := newHarness(t, []string{root}, nil, nil)
	owner := "agy:" + provider.NativeKey("p-m9r3")
	subID := provider.NativeKey("c-m9r3")

	totalGroupUsage := func(stage string) (total int64, msgCount int) {
		t.Helper()
		pMsgs, err := h.reader.ListMessages(ctx, owner, query.MessageOptions{Limit: 10})
		if err != nil {
			t.Fatalf("%s parent ListMessages: %v", stage, err)
		}
		cMsgs, err := h.reader.ListMessages(ctx, owner, query.MessageOptions{Subsession: subID, Limit: 10})
		if err != nil {
			t.Fatalf("%s child ListMessages: %v", stage, err)
		}
		for _, m := range append(pMsgs.Items, cMsgs.Items...) {
			if m.IsSelf {
				continue
			}
			if u := decodeTurnInfo(t, m).Turn.Usage; u != nil {
				total += u.Total
			}
		}
		return total, len(pMsgs.Items) + len(cMsgs.Items)
	}

	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("State 1 Poll: %v", err)
	}
	if total, n := totalGroupUsage("state1"); total != 27 || n != 3 {
		t.Fatalf("State 1 = (usage=%d, msgs=%d), want (27, 3)", total, n)
	}

	appendLine(t, cPath, map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING",
		"model":      "gemini-4-neon-high",
		"created_at": baseT.Add(3 * time.Second).Format(time.RFC3339),
	})
	if err := h.sched.PollHotFiles(ctx, "agy", []string{cPath}); err != nil {
		t.Fatalf("State 2 PollHotFiles: %v", err)
	}
	if total, n := totalGroupUsage("state2"); total != 27 || n != 3 {
		t.Fatalf("State 2 (empty RUNNING child) = (usage=%d, msgs=%d), want (27, 3)", total, n)
	}

	appendLine(t, cPath, map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"model":         "gemini-4-neon-high",
		"created_at":    baseT.Add(4 * time.Second).Format(time.RFC3339),
		"input_tokens":  21,
		"output_tokens": 6,
		"content":       "child final answer",
	})
	if err := h.sched.PollHotFiles(ctx, "agy", []string{cPath}); err != nil {
		t.Fatalf("State 3 PollHotFiles: %v", err)
	}
	if total, n := totalGroupUsage("state3"); total != 27 || n != 4 {
		t.Fatalf("State 3 (DONE child) = (usage=%d, msgs=%d), want (27, 4)", total, n)
	}
}
