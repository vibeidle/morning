package agy_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/agy"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

func atomicReplaceSameContent(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	tmp := path + ".r4tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatalf("write temp %s: %v", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatalf("rename %s -> %s: %v", tmp, path, err)
	}
}

// M2 (R4): When B/conversations/kid.db is chmod 000 during a pending cross-root handoff of child kid
// from A/zed to B/kid, atomically replacing A/zed's transcript and calling ListMessages("agy:zed")
// triggers on-demand RefreshSession. RefreshSession must couple the pending handoff peer(s) so
// zed NEVER commits solo without kid (preserving all 5 rows and 1 subsession) and restoring 0600
// commits cleanly with 0 duplicate EventCreated in both sync PollHotFiles and real-clock Scheduler.Run.
func TestAgyR4RefreshDuringCrossRootBlockedPreservesChild(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod 000 required")
	}
	if os.Geteuid() == 0 {
		t.Skip("chmod 000 does not block root")
	}

	setupFixture := func(t *testing.T) (rootA, rootB, aZedPath string, baseT, onlineEpoch time.Time) {
		t.Helper()
		rootA = t.TempDir()
		rootB = t.TempDir()
		baseT = time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
		onlineEpoch = baseT.Add(-time.Minute)

		createSummariesDB(t, rootA, false,
			[6]string{"zed", "Parent Zed", "", `["file:///workspaces/r4-m2"]`, "", ""},
			[6]string{"kid", "Child Kid", "", `[]`, "zed", "sub"},
		)
		aZedPath = transcriptPath(rootA, "zed", "transcript.jsonl")
		writeLines(t, aZedPath,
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
		return rootA, rootB, aZedPath, baseT, onlineEpoch
	}

	writeBlockedBKid := func(t *testing.T, rootB string, baseT time.Time, chmodZero bool) string {
		t.Helper()
		kidDBPath := filepath.Join(rootB, "conversations", "kid.db")
		dbK := openSynthDB(t, kidDBPath, false)
		createConvDBSchema(t, dbK)
		if _, err := dbK.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{input: 11, output: 7})); err != nil {
			t.Fatal(err)
		}
		_ = dbK.Close()
		if chmodZero {
			if err := os.Chmod(kidDBPath, 0o000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(kidDBPath, 0o600) })
		}
		bKidPath := transcriptPath(rootB, "kid", "transcript_full.jsonl")
		writeLines(t, bKidPath,
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nkid prompt\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "kid reply from B"},
		)
		return kidDBPath
	}

	assertNoCreatedEvents := func(t *testing.T, stage string, evs []recordedEvent) {
		t.Helper()
		for _, ev := range evs {
			if ev.kind == store.EventCreated {
				t.Fatalf("%s: unexpected duplicate EventCreated: %+v", stage, ev)
			}
		}
	}

	t.Run("sync_hot_poll", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		rootA, rootB, aZedPath, baseT, onlineEpoch := setupFixture(t)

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

		kidDBPath := writeBlockedBKid(t, rootB, baseT, true)

		_, dirty := w.Sync()
		if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
			t.Fatalf("blocked PollHotFiles: %v", err)
		}
		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 || countTableRows(t, h.home, "subsessions") != 1 {
			t.Fatalf("after blocked hot poll: (%d rows, %d distinct, %d subsessions), want (5, 5, 1)", rows, distinct, countTableRows(t, h.home, "subsessions"))
		}
		if evs := h.pub.drain(); len(evs) != 0 {
			t.Fatalf("after blocked hot poll: unexpected events %+v", evs)
		}

		atomicReplaceSameContent(t, aZedPath)
		zedOwner := "agy:" + provider.NativeKey("zed")
		_, listErr := h.reader.ListMessages(ctx, zedOwner, query.MessageOptions{Limit: 10})
		if listErr == nil {
			t.Fatalf("ListMessages(zed) during blocked handoff succeeded unexpectedly; expected blocked refresh error")
		}
		if errors.Is(listErr, query.ErrNotFound) {
			t.Fatalf("ListMessages(zed) returned ErrNotFound during blocked handoff: %v", listErr)
		}

		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("after ListMessages(zed) while blocked: messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		if subs := countTableRows(t, h.home, "subsessions"); subs != 1 {
			t.Fatalf("after ListMessages(zed) while blocked: subsessions = %d, want 1", subs)
		}
		if evs := h.pub.drain(); len(evs) != 0 {
			t.Fatalf("after ListMessages(zed) while blocked: unexpected events %+v", evs)
		}

		if err := os.Chmod(kidDBPath, 0o600); err != nil {
			t.Fatal(err)
		}
		changed, dirty := w.Sync()
		if !changed || !slices.Contains(dirty, kidDBPath) {
			t.Fatalf("recovery Watcher.Sync = (%v, %v), want %q", changed, dirty, kidDBPath)
		}
		if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
			t.Fatalf("recovery PollHotFiles: %v", err)
		}

		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("after recovery: messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		if subs := countTableRows(t, h.home, "subsessions"); subs != 0 {
			t.Fatalf("after recovery: subsessions = %d, want 0", subs)
		}
		msgsZ, err := h.reader.ListMessages(ctx, zedOwner, query.MessageOptions{Limit: 10})
		if err != nil || len(msgsZ.Items) != 2 || len(msgsZ.Items[1].Subsessions) != 0 {
			t.Fatalf("after recovery zed = %+v err=%v, want 2 msgs and 0 subsessions", msgsZ, err)
		}
		msgsK, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("kid"), query.MessageOptions{Limit: 10})
		if err != nil || len(msgsK.Items) != 2 || msgsK.Items[1].Content != "kid reply from B" {
			t.Fatalf("after recovery kid = %+v err=%v, want 2 msgs from B", msgsK, err)
		}
		assertNoCreatedEvents(t, "sync_hot_poll recovery", h.pub.drain())
	})

	t.Run("real_clock_run", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		rootA, rootB, aZedPath, baseT, onlineEpoch := setupFixture(t)

		h := newHarness(t, []string{rootA, rootB}, func() bool { return true }, func() time.Time { return onlineEpoch })
		runCtx, cancel := context.WithCancel(ctx)
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			h.sched.Run(runCtx)
		}()
		t.Cleanup(func() {
			cancel()
			<-runDone
		})

		waitFor := func(desc string, timeout time.Duration, cond func() bool) {
			t.Helper()
			deadline := time.Now().Add(timeout)
			for time.Now().Before(deadline) {
				if cond() {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			t.Fatalf("timed out waiting for %s", desc)
		}

		waitFor("initial cold scan ready", 10*time.Second, func() bool {
			st, _ := h.sched.Status()
			rows, distinct := distinctMessageIDCount(t, h.home)
			return st == scan.StateReady && rows == 5 && distinct == 5 && countTableRows(t, h.home, "subsessions") == 1
		})
		h.pub.drain()

		kidDBPath := writeBlockedBKid(t, rootB, baseT, true)

		time.Sleep(2500 * time.Millisecond)
		rows, distinct := distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 || countTableRows(t, h.home, "subsessions") != 1 {
			t.Fatalf("after blocked real-clock poll: (%d rows, %d distinct, %d subsessions), want (5, 5, 1)", rows, distinct, countTableRows(t, h.home, "subsessions"))
		}
		if evs := h.pub.drain(); len(evs) != 0 {
			t.Fatalf("after blocked real-clock poll: unexpected events %+v", evs)
		}

		atomicReplaceSameContent(t, aZedPath)
		zedOwner := "agy:" + provider.NativeKey("zed")
		_, listErr := h.reader.ListMessages(ctx, zedOwner, query.MessageOptions{Limit: 10})
		if listErr == nil {
			t.Fatalf("ListMessages(zed) during blocked handoff succeeded unexpectedly; expected blocked refresh error")
		}
		if errors.Is(listErr, query.ErrNotFound) {
			t.Fatalf("ListMessages(zed) returned ErrNotFound during blocked handoff: %v", listErr)
		}

		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("after ListMessages(zed) while blocked (Run): messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		if subs := countTableRows(t, h.home, "subsessions"); subs != 1 {
			t.Fatalf("after ListMessages(zed) while blocked (Run): subsessions = %d, want 1", subs)
		}
		if evs := h.pub.drain(); len(evs) != 0 {
			t.Fatalf("after ListMessages(zed) while blocked (Run): unexpected events %+v", evs)
		}

		if err := os.Chmod(kidDBPath, 0o600); err != nil {
			t.Fatal(err)
		}
		kidOwner := "agy:" + provider.NativeKey("kid")
		waitFor("real-clock recovery handoff commit", 10*time.Second, func() bool {
			if countTableRows(t, h.home, "subsessions") != 0 {
				return false
			}
			msgsK, err := h.reader.ListMessages(ctx, kidOwner, query.MessageOptions{Limit: 10})
			return err == nil && len(msgsK.Items) == 2 && msgsK.Items[1].Content == "kid reply from B"
		})

		rows, distinct = distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("after real-clock recovery: messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		msgsZ, err := h.reader.ListMessages(ctx, zedOwner, query.MessageOptions{Limit: 10})
		if err != nil || len(msgsZ.Items) != 2 || len(msgsZ.Items[1].Subsessions) != 0 {
			t.Fatalf("after real-clock recovery zed = %+v err=%v, want 2 msgs and 0 subsessions", msgsZ, err)
		}
		assertNoCreatedEvents(t, "real_clock_run recovery", h.pub.drain())
	})

	t.Run("unblocked_refresh_commits_handoff_atomically", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		rootA, rootB, aZedPath, baseT, onlineEpoch := setupFixture(t)

		h := newHarness(t, []string{rootA, rootB}, func() bool { return true }, func() time.Time { return onlineEpoch })
		if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("initial Poll: %v", err)
		}
		h.pub.drain()

		_ = writeBlockedBKid(t, rootB, baseT, false)
		atomicReplaceSameContent(t, aZedPath)

		zedOwner := "agy:" + provider.NativeKey("zed")
		msgsZ, err := h.reader.ListMessages(ctx, zedOwner, query.MessageOptions{Limit: 10})
		if err != nil || len(msgsZ.Items) != 2 || len(msgsZ.Items[1].Subsessions) != 0 {
			t.Fatalf("ListMessages(zed) during unblocked handoff = %+v err=%v, want 2 msgs and 0 subsessions", msgsZ, err)
		}
		rows, distinct := distinctMessageIDCount(t, h.home)
		if rows != 5 || distinct != 5 {
			t.Fatalf("after unblocked RefreshSession: messages = (%d rows, %d distinct), want (5, 5)", rows, distinct)
		}
		if subs := countTableRows(t, h.home, "subsessions"); subs != 0 {
			t.Fatalf("after unblocked RefreshSession: subsessions = %d, want 0", subs)
		}
		msgsK, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("kid"), query.MessageOptions{Limit: 10})
		if err != nil || len(msgsK.Items) != 2 || msgsK.Items[1].Content != "kid reply from B" {
			t.Fatalf("after unblocked RefreshSession kid = %+v err=%v, want 2 msgs from B", msgsK, err)
		}
		assertNoCreatedEvents(t, "unblocked_refresh_commits_handoff_atomically", h.pub.drain())
	})
}

// TestAgyG4FingerprintHashesPreviewIndexOnly verifies G4 (Red Line 2 Index-Only):
// agy must hash metaStamp before storing it in source_files.fingerprint so zero raw preview/title bytes
// ever appear in source_files.fingerprint and fingerprint size remains bounded across chunks,
// while preview/title edits still trigger re-indexing.
func TestAgyG4FingerprintHashesPreviewIndexOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	const headSentinel = "HEAD-PREVIEW-SENTINEL-G4"
	const deepSentinel = "DEEP-PREVIEW-SENTINEL-BEYOND-4KIB"
	const titleSentinel = "SECRET-TITLE-SENTINEL-G4"
	preview := headSentinel + strings.Repeat("p", 9000) + deepSentinel
	createSummariesDB(t, root, false, [6]string{"c1", titleSentinel, preview, `[]`, "", ""})
	for i := range 3 {
		writeLines(t, transcriptPath(root, "c1", "chunks/transcript_full/chunk_"+string(rune('1'+i))+".jsonl"),
			map[string]any{"step_index": i * 2, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": base.Format(time.RFC3339), "content": "hi"},
			map[string]any{"step_index": i*2 + 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": base.Add(time.Second).Format(time.RFC3339), "content": "yo"})
	}

	h := newHarness(t, []string{root}, func() bool { return false }, func() time.Time { return base })
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	db, err := sql.Open("sqlite", store.SessionsPath(h.home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `SELECT fingerprint FROM source_files`)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	var firstFP string
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		count++
		if firstFP == "" {
			firstFP = fp
		}
		for _, needle := range []string{headSentinel, deepSentinel, titleSentinel} {
			if strings.Contains(fp, needle) {
				_ = rows.Close()
				t.Fatalf("G4 Red Line 2 violation: source_files.fingerprint leaked raw metadata %q (len=%d)", needle, len(fp))
			}
		}
		if len(fp) > 512 {
			_ = rows.Close()
			t.Fatalf("G4 fingerprint too large: len=%d, want <= 512", len(fp))
		}
	}
	_ = rows.Close()
	if count != 3 {
		t.Fatalf("source_files count = %d, want 3", count)
	}

	sumDB, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sumDB.ExecContext(ctx, `UPDATE conversation_summaries SET title = ? WHERE conversation_id = 'c1'`, "Updated Title G4"); err != nil {
		_ = sumDB.Close()
		t.Fatal(err)
	}
	_ = sumDB.Close()
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll after title change: %v", err)
	}
	var updatedFP string
	if err := db.QueryRowContext(ctx, `SELECT fingerprint FROM source_files LIMIT 1`).Scan(&updatedFP); err != nil {
		t.Fatal(err)
	}
	if updatedFP == firstFP {
		t.Fatalf("fingerprint did not change after summary title update")
	}
	sess, err := h.reader.GetSession(ctx, "agy:"+provider.NativeKey("c1"))
	if err != nil || sess.Name != "Updated Title G4" {
		t.Fatalf("GetSession after title update = %+v err=%v, want Name=%q", sess, err, "Updated Title G4")
	}
}

func TestAgyWatchPrunesStepsAndUnrelatedSubtrees(t *testing.T) {
	ctx := t.Context()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, ".config"))
	t.Setenv(agy.EnvRoots, "")

	orcaBase := filepath.Join(fakeHome, ".config", "orca")
	if runtime.GOOS == "darwin" {
		orcaBase = filepath.Join(fakeHome, "Library", "Application Support", "orca")
	}
	slotsParent := filepath.Join(orcaBase, "agy-sessions")
	slot32 := "0123456789abcdef0123456789abcdef"
	slotRoot := filepath.Join(slotsParent, slot32)
	invalidSlot := filepath.Join(slotsParent, "not-a-valid-slot")
	convID := "conv-prune-1"

	tPath := transcriptPath(slotRoot, convID, "transcript_full.jsonl")
	chunkPath := filepath.Join(slotRoot, "brain", convID, ".system_generated", "logs", "chunks", "transcript_full", "chunk_1.jsonl")
	now := time.Now().UTC().Truncate(time.Second)
	writeLines(t, tPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": now.Add(-10 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nhello\n</USER_REQUEST>"},
	)
	writeLines(t, chunkPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": now.Add(-10 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nhello\n</USER_REQUEST>"},
	)

	stepsBase := filepath.Join(slotRoot, "brain", convID, ".system_generated", "steps")
	for i := 1; i <= 500; i++ {
		stepDir := filepath.Join(stepsBase, fmt.Sprintf("%d", i))
		if err := os.MkdirAll(stepDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stepDir, "output.txt"), []byte("step output"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, junk := range []string{
		filepath.Join(slotRoot, "brain", convID, "scratch", "foo.txt"),
		filepath.Join(slotRoot, "brain", convID, "artifact.png"),
		filepath.Join(slotRoot, "cache", "blob.bin"),
		filepath.Join(slotRoot, "conversations", convID+".db.migrating"),
		filepath.Join(invalidSlot, "brain", "ignored", ".system_generated", "logs", "transcript_full.jsonl"),
	} {
		if err := os.MkdirAll(filepath.Dir(junk), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(junk, []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	dbPath := filepath.Join(slotRoot, "conversations", convID+".db")
	wdb := openSynthDB(t, dbPath, true)
	defer wdb.Close()
	createConvDBSchema(t, wdb)
	if _, err := wdb.ExecContext(ctx, `INSERT INTO gen_metadata (idx, data) VALUES (0, ?)`, encodeGenMeta(19, "gemini-4-neon-n", nil)); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prov := agy.NewAt(nil, st)

	watchPaths := prov.WatchPaths()
	if !slices.Contains(watchPaths, filepath.Clean(slotsParent)) {
		t.Fatalf("WatchPaths missing orca slots parent %q: %v", slotsParent, watchPaths)
	}
	for _, forbiddenDir := range []string{
		filepath.Clean(slotRoot),
		filepath.Clean(filepath.Join(slotRoot, "brain")),
		filepath.Clean(filepath.Join(slotRoot, "conversations")),
	} {
		if slices.Contains(watchPaths, forbiddenDir) {
			t.Fatalf("WatchPaths emitted duplicate nested dir %q already covered by %q: %v", forbiddenDir, slotsParent, watchPaths)
		}
	}

	w := scan.NewWatcher(prov.WatchPaths, time.Now).WithFilter(prov)
	_, _ = w.Sync()

	trackedDirs, trackedFiles := w.TrackedPaths()
	for _, p := range append(slices.Clone(trackedDirs), trackedFiles...) {
		slash := filepath.ToSlash(p)
		for _, forbidden := range []string{"/steps", "/scratch", "/cache", "not-a-valid-slot", ".db.migrating", "artifact.png"} {
			if strings.Contains(slash, forbidden) {
				t.Fatalf("Watcher tracked pruned path %q (matched %q)", p, forbidden)
			}
		}
	}
	if !slices.Contains(trackedFiles, filepath.Clean(tPath)) {
		t.Fatalf("Watcher missing transcript_full.jsonl %q in tracked files %v", tPath, trackedFiles)
	}
	if !slices.Contains(trackedFiles, filepath.Clean(chunkPath)) {
		t.Fatalf("Watcher missing chunk jsonl %q in tracked files %v", chunkPath, trackedFiles)
	}
	if !slices.Contains(trackedFiles, filepath.Clean(dbPath)) {
		t.Fatalf("Watcher missing conversation db %q in tracked files %v", dbPath, trackedFiles)
	}

	step501 := filepath.Join(stepsBase, "501")
	if err := os.MkdirAll(step501, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(step501, "output.txt"), []byte("new step"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slotRoot, "brain", convID, "scratch", "bar.txt"), []byte("scratch"), 0o600); err != nil {
		t.Fatal(err)
	}
	if mode, dirty := w.PollHot(); mode != 0 || len(dirty) != 0 {
		t.Fatalf("PollHot after steps/501 + scratch write = (%v, %v), want (0, nil)", mode, dirty)
	}

	appendLine(t, tPath, map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING",
		"created_at": now.Format(time.RFC3339), "content": "streaming",
	})
	mode, dirty := w.PollHot()
	if mode != scan.ModeActive || !slices.Contains(dirty, filepath.Clean(tPath)) {
		t.Fatalf("PollHot after transcript append = (%v, %v), want ModeActive containing %q", mode, dirty, tPath)
	}

	gen0 := int64(0)
	if _, err := wdb.ExecContext(ctx, `INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		createdAt: now, finishedAt: now.Add(500 * time.Millisecond), input: 100, output: 10, genIdx: &gen0,
	})); err != nil {
		t.Fatal(err)
	}
	mode, dirty = w.PollHot()
	if mode != scan.ModeActive || !slices.Contains(dirty, filepath.Clean(dbPath+"-wal")) {
		t.Fatalf("PollHot after db WAL write = (%v, %v), want ModeActive containing %q", mode, dirty, dbPath+"-wal")
	}
}

func TestAgyMidSessionAndStaleRunningTurns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	oldT := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	freshT := time.Now().UTC().Add(-30 * time.Second).Truncate(time.Second)

	stalePath := transcriptPath(root, "conv-stale", "transcript_full.jsonl")
	writeLines(t, stalePath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": oldT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfirst\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": oldT.Add(time.Second).Format(time.RFC3339), "content": "superseded draft", "tool_calls": []map[string]any{{"name": "read_file", "args": map[string]any{"path": "a.go"}}}},
		map[string]any{"step_index": 2, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": oldT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nsecond\n</USER_REQUEST>"},
		map[string]any{"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": oldT.Add(3 * time.Second).Format(time.RFC3339), "content": "abandoned tail", "tool_calls": []map[string]any{{"name": "run_command", "args": map[string]any{"cmd": "ls"}}}},
	)
	if err := os.Chtimes(stalePath, oldT.Add(3*time.Second), oldT.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}

	livePath := transcriptPath(root, "conv-live-eof", "transcript_full.jsonl")
	writeLines(t, livePath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": freshT.Format(time.RFC3339), "content": "<USER_REQUEST>\nlive\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": freshT.Add(time.Second).Format(time.RFC3339), "content": "actively streaming", "tool_calls": []map[string]any{{"name": "read_file", "args": map[string]any{"path": "b.go"}}}},
	)

	h := newHarness(t, []string{root}, nil, nil)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	staleOwner := "agy:" + provider.NativeKey("conv-stale")
	staleMsgs, err := h.reader.ListMessages(ctx, staleOwner, query.MessageOptions{Limit: 10})
	if err != nil || len(staleMsgs.Items) != 4 {
		t.Fatalf("stale ListMessages = %d err=%v, want 4", len(staleMsgs.Items), err)
	}
	if staleMsgs.Items[1].Status != "interrupted" || staleMsgs.Items[3].Status != "interrupted" {
		t.Fatalf("stale statuses = (%q, %q), want (interrupted, interrupted)", staleMsgs.Items[1].Status, staleMsgs.Items[3].Status)
	}
	if subs, err := h.reader.ListSubmessages(ctx, staleOwner, staleMsgs.Items[3].ID, query.PageOptions{Limit: 10}); err != nil || len(subs.Items) != 2 || subs.Items[1].Status != "interrupted" {
		t.Fatalf("stale tail submessages = %+v err=%v, want tool status=interrupted", subs.Items, err)
	}

	liveOwner := "agy:" + provider.NativeKey("conv-live-eof")
	liveMsgs, err := h.reader.ListMessages(ctx, liveOwner, query.MessageOptions{Limit: 10})
	if err != nil || len(liveMsgs.Items) != 2 || liveMsgs.Items[1].Status != "running" {
		t.Fatalf("live ListMessages = %+v err=%v, want status=running", liveMsgs.Items, err)
	}
	if subs, err := h.reader.ListSubmessages(ctx, liveOwner, liveMsgs.Items[1].ID, query.PageOptions{Limit: 10}); err != nil || len(subs.Items) != 2 || subs.Items[1].Status != "running" {
		t.Fatalf("live tail submessages = %+v err=%v, want tool status=running", subs.Items, err)
	}
}

func TestAgyR2ExplicitNestedRootsStillWatched(t *testing.T) {
	ctx := t.Context()
	parent := t.TempDir()
	slot32 := "0123456789abcdef0123456789abcdef"
	slotRoot := filepath.Join(parent, slot32)
	convID := "conv-nested-1"
	now := time.Now().UTC().Truncate(time.Second)

	tPath := transcriptPath(slotRoot, convID, "transcript_full.jsonl")
	writeLines(t, tPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": now.Add(-10 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\ninitial\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": now.Add(-9 * time.Second).Format(time.RFC3339), "content": "first reply"},
	)

	t.Setenv(agy.EnvRoots, strings.Join([]string{parent, slotRoot}, string(os.PathListSeparator)))

	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prov := agy.NewAt(nil, st)

	watchPaths := prov.WatchPaths()
	wantBrain := filepath.Clean(filepath.Join(slotRoot, "brain"))
	if !slices.Contains(watchPaths, filepath.Clean(parent)) {
		t.Fatalf("WatchPaths missing explicit parent %q: %v", parent, watchPaths)
	}
	if !slices.Contains(watchPaths, wantBrain) {
		t.Fatalf("WatchPaths dropped nested child root %q: %v", wantBrain, watchPaths)
	}

	w := scan.NewWatcher(prov.WatchPaths, time.Now).WithFilter(prov)
	_, _ = w.Sync()

	appendLine(t, tPath, map[string]any{
		"step_index": 2, "source": "USER_EXPLICIT", "type": "USER_INPUT",
		"created_at": now.Add(-5 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nfollow up\n</USER_REQUEST>",
	})
	mode, dirty := w.PollHot()
	if mode != scan.ModeActive || !slices.Contains(dirty, filepath.Clean(tPath)) {
		t.Fatalf("PollHot after append = (%v, %v), want ModeActive containing %q", mode, dirty, tPath)
	}

	appendLine(t, tPath, map[string]any{
		"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": now.Format(time.RFC3339), "content": "second reply",
	})
	changed, syncDirty := w.Sync()
	if !changed || !slices.Contains(syncDirty, filepath.Clean(tPath)) {
		t.Fatalf("Sync after append = (%v, %v), want changed=true containing %q", changed, syncDirty, tPath)
	}
}

func TestAgyR2IdleOrcaSlotNewConversationDiscoveredInHotPoll(t *testing.T) {
	ctx := t.Context()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, ".config"))
	t.Setenv(agy.EnvRoots, "")

	orcaBase := filepath.Join(fakeHome, ".config", "orca")
	if runtime.GOOS == "darwin" {
		orcaBase = filepath.Join(fakeHome, "Library", "Application Support", "orca")
	}
	slotsParent := filepath.Join(orcaBase, "agy-sessions")
	slot32 := "fedcba9876543210fedcba9876543210"
	slotRoot := filepath.Join(slotsParent, slot32)

	oldTime := time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Second)
	oldPath := transcriptPath(slotRoot, "old", "transcript_full.jsonl")
	writeLines(t, oldPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": oldTime.Format(time.RFC3339), "content": "<USER_REQUEST>\nold\n</USER_REQUEST>"},
	)
	oldStepsDir := filepath.Join(slotRoot, "brain", "old", ".system_generated", "steps")
	if err := os.MkdirAll(filepath.Join(oldStepsDir, "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldStepsDir, "1", "output.txt"), []byte("step1"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		oldPath,
		filepath.Dir(oldPath),
		filepath.Join(slotRoot, "brain", "old", ".system_generated"),
		filepath.Join(slotRoot, "brain", "old"),
		filepath.Join(slotRoot, "brain"),
		slotRoot,
		slotsParent,
	} {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prov := agy.NewAt(nil, st)

	watchPaths := prov.WatchPaths()
	if !slices.Contains(watchPaths, filepath.Clean(slotsParent)) {
		t.Fatalf("WatchPaths missing slots parent %q: %v", slotsParent, watchPaths)
	}
	if slices.Contains(watchPaths, filepath.Clean(filepath.Join(slotRoot, "brain"))) {
		t.Fatalf("WatchPaths must not double-walk slot brain dir: %v", watchPaths)
	}

	clockNow := oldTime
	w := scan.NewWatcher(prov.WatchPaths, func() time.Time { return clockNow }).WithFilter(prov)
	_, _ = w.Sync()

	clockNow = clockNow.Add(16 * time.Minute)
	_, _ = w.Sync()

	step999 := filepath.Join(oldStepsDir, "999")
	if err := os.MkdirAll(step999, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(step999, "output.txt"), []byte("step999"), 0o600); err != nil {
		t.Fatal(err)
	}
	if mode, dirty := w.PollHot(); mode != 0 || len(dirty) != 0 {
		t.Fatalf("PollHot after steps/999 write = (%v, %v), want (0, nil)", mode, dirty)
	}

	newPath := transcriptPath(slotRoot, "new", "transcript_full.jsonl")
	writeLines(t, newPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": clockNow.Format(time.RFC3339), "content": "<USER_REQUEST>\nbrand new\n</USER_REQUEST>"},
	)
	mode, dirty := w.PollHot()
	if mode != scan.ModeDiscovery || len(dirty) != 0 {
		t.Fatalf("PollHot after creating brain/new = (%v, %v), want (ModeDiscovery, nil)", mode, dirty)
	}

	changed, syncDirty := w.Sync()
	if !changed || !slices.Contains(syncDirty, filepath.Clean(newPath)) {
		t.Fatalf("Sync after ModeDiscovery = (%v, %v), want changed=true containing %q", changed, syncDirty, newPath)
	}
}
