package claude_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
)

// fakeTicker & fakeClock let tests drive Run's 2s active and 30s discovery ticks deterministically.
type fakeTicker struct {
	ch chan time.Time
}

func (f *fakeTicker) C() <-chan time.Time { return f.ch }
func (f *fakeTicker) Stop()               {}

type fakeClock struct {
	mu        sync.Mutex
	now       time.Time
	active    *fakeTicker
	discovery *fakeTicker
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{
		now:       now,
		active:    &fakeTicker{ch: make(chan time.Time, 16)},
		discovery: &fakeTicker{ch: make(chan time.Time, 16)},
	}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) NewTicker(d time.Duration) scan.Ticker {
	if d == scan.ActiveInterval {
		return c.active
	}
	return c.discovery
}

func (c *fakeClock) TickActive()    { c.active.ch <- c.Now() }
func (c *fakeClock) TickDiscovery() { c.discovery.ch <- c.Now() }

type hookProvider struct {
	scan.Provider
	onDiscover   func(ctx context.Context, next func() (scan.DiscoveryResult, error)) (scan.DiscoveryResult, error)
	onParseGroup func(ctx context.Context, g scan.Group, pctx *scan.ParseContext, next func() (scan.ParseResult, error)) (scan.ParseResult, error)
}

func (h *hookProvider) Discover(ctx context.Context) (scan.DiscoveryResult, error) {
	if h.onDiscover != nil {
		return h.onDiscover(ctx, func() (scan.DiscoveryResult, error) { return h.Provider.Discover(ctx) })
	}
	return h.Provider.Discover(ctx)
}

func (h *hookProvider) ParseGroup(ctx context.Context, g scan.Group, pctx *scan.ParseContext) (scan.ParseResult, error) {
	if h.onParseGroup != nil {
		return h.onParseGroup(ctx, g, pctx, func() (scan.ParseResult, error) { return h.Provider.ParseGroup(ctx, g, pctx) })
	}
	return h.Provider.ParseGroup(ctx, g, pctx)
}

type recordedEvent struct {
	ownerID  string
	kind     store.EventKind
	snapshot []byte
}

type eventCollector struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (c *eventCollector) Publish(_ context.Context, _, ownerID string, kind store.EventKind, snap []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, recordedEvent{ownerID: ownerID, kind: kind, snapshot: append([]byte(nil), snap...)})
	return nil
}

func (c *eventCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

func (c *eventCollector) take() []recordedEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]recordedEvent(nil), c.events...)
	c.events = nil
	return out
}

func (c *eventCollector) snapshot() []recordedEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]recordedEvent(nil), c.events...)
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func appendLine(t *testing.T, path string, line string, mtime time.Time) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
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

func countMessages(t *testing.T, home string) int {
	t.Helper()
	db, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestM2ReconnectCatchUpAndStaleColdPass verifies reconnect catch-up and stale cold-pass isolation:
// 1) Online epoch bump with no disk changes triggers a silent full sweep on discovery/active tick so CanEmit recovers and subsequent hot append emits Created.
// 2) In-flight cold pass + offline zero-time message + epoch bump -> old pass MUST NOT mark new epoch caught up -> zero false events on catch-up!
func TestM2ReconnectCatchUpAndStaleColdPass(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("reconnect_no_file_change_triggers_sweep_then_emits", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		home := t.TempDir()
		path := filepath.Join(root, "projects", "-m2a", "s1.jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		appendLine(t, path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "s1",
			"timestamp": t0.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "init"},
		}), t0)

		st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var epochMu sync.Mutex
		epoch := t0
		pub := &eventCollector{}
		sink := provider.NewSink(st, zerolog.Nop(),
			func() bool { return true },
			func() time.Time {
				epochMu.Lock()
				defer epochMu.Unlock()
				return epoch
			}, pub)
		clk := newFakeClock(t0.Add(time.Minute))
		p := claude.NewAt(root, st)
		sched := scan.NewScheduler(st, []scan.Provider{p}, sink, provider.NewMediaResolver(st), clk, zerolog.Nop())

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			sched.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()

		waitUntil(t, 5*time.Second, "initial cold build caught up", func() bool {
			return sink.CanEmit("claude")
		})

		epochMu.Lock()
		epoch = t0.Add(5 * time.Minute)
		epochMu.Unlock()
		if sink.CanEmit("claude") {
			t.Fatal("CanEmit must immediately be false after epoch bump")
		}

		clk.TickDiscovery()
		waitUntil(t, 5*time.Second, "reconnect catch-up sweep", func() bool {
			return sink.CanEmit("claude")
		})

		appendLine(t, path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u2", "sessionId": "s1",
			"timestamp": t0.Add(6 * time.Minute).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "after reconnect"},
		}), t0.Add(6*time.Minute))
		if err := sched.PollHotFiles(ctx, "claude", []string{path}); err != nil {
			t.Fatal(err)
		}
		evs := pub.snapshot()
		if len(evs) != 1 || evs[0].kind != store.EventCreated {
			t.Fatalf("events after reconnect hot append = %+v, want 1 EventCreated", evs)
		}
	})

	t.Run("inflight_cold_pass_with_offline_zerotime_and_epoch_bump_zero_false_events", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		home := t.TempDir()
		path := filepath.Join(root, "projects", "-m2b", "s1.jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		appendLine(t, path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "s1",
			"timestamp": t0.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "initial"},
		}), t0)

		st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var epochMu sync.Mutex
		epoch := t0
		pub := &eventCollector{}
		sink := provider.NewSink(st, zerolog.Nop(),
			func() bool { return true },
			func() time.Time {
				epochMu.Lock()
				defer epochMu.Unlock()
				return epoch
			}, pub)

		paused := make(chan struct{})
		release := make(chan struct{})
		var pausedOnce atomic.Bool
		baseP := claude.NewAt(root, st)
		hp := &hookProvider{
			Provider: baseP,
			onParseGroup: func(ctx context.Context, g scan.Group, pctx *scan.ParseContext, next func() (scan.ParseResult, error)) (scan.ParseResult, error) {
				res, err := next()
				if !pctx.Hot && pausedOnce.CompareAndSwap(false, true) {
					close(paused)
					<-release
				}
				return res, err
			},
		}
		sched := scan.NewScheduler(st, []scan.Provider{hp}, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

		pollDone := make(chan error, 1)
		go func() {
			pollDone <- sched.Poll(context.Background(), scan.ModeDiscovery)
		}()

		<-paused
		appendLine(t, path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u-offline-zero", "sessionId": "s1",
			"message": map[string]any{"role": "user", "content": "offline zero-time"},
		}), t0.Add(time.Second))
		epochMu.Lock()
		epoch = t0.Add(10 * time.Minute)
		epochMu.Unlock()

		close(release)
		if err := <-pollDone; err != nil {
			t.Fatalf("cold Poll: %v", err)
		}
		if sink.CanEmit("claude") {
			t.Fatal("M2 regression: stale E1 cold pass marked newer epoch E2 as caught up")
		}
		if err := sched.PollHotFiles(context.Background(), "claude", []string{path}); err != nil {
			t.Fatal(err)
		}
		if got := pub.count(); got != 0 {
			t.Fatalf("M2 regression: emitted %d false events for offline zero-time message before E2 catch-up", got)
		}
		if err := sched.Poll(context.Background(), scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if got := pub.count(); got != 0 {
			t.Fatalf("M2 regression: E2 catch-up sweep emitted %d events, want 0", got)
		}
		if !sink.CanEmit("claude") {
			t.Fatal("expected CanEmit=true after E2 catch-up sweep")
		}
	})
}

// TestM3StaleColdResultDoesNotOverwriteHotAppend reproduces M3:
// cold parse produces 1-msg snapshot and pauses -> hot append commits 2-msg snapshot -> paused cold result released ->
// DB stays at 2 msgs (and stays 2 after subsequent Poll(ModeDiscovery)).
func TestM3StaleColdResultDoesNotOverwriteHotAppend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "projects", "-m3", "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	appendLine(t, path, mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "s1",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "msg 1"},
	}), t0)

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	coldPaused := make(chan struct{})
	coldRelease := make(chan struct{})
	var coldOnce atomic.Bool

	baseP := claude.NewAt(root, st)
	hp := &hookProvider{
		Provider: baseP,
		onParseGroup: func(ctx context.Context, g scan.Group, pctx *scan.ParseContext, next func() (scan.ParseResult, error)) (scan.ParseResult, error) {
			res, err := next()
			if !pctx.Hot && coldOnce.CompareAndSwap(false, true) {
				close(coldPaused)
				<-coldRelease
			}
			return res, err
		},
	}
	sched := scan.NewScheduler(st, []scan.Provider{hp}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

	coldErrCh := make(chan error, 1)
	go func() {
		coldErrCh <- sched.Poll(ctx, scan.ModeDiscovery)
	}()

	<-coldPaused
	appendLine(t, path, mustLine(t, map[string]any{
		"type": "user", "uuid": "u2", "sessionId": "s1",
		"timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "msg 2"},
	}), t0.Add(time.Second))
	if err := sched.PollHotFiles(ctx, "claude", []string{path}); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}
	if n := countMessages(t, home); n != 2 {
		t.Fatalf("messages after hot commit = %d, want 2", n)
	}

	close(coldRelease)
	if err := <-coldErrCh; err != nil {
		t.Fatalf("cold Poll: %v", err)
	}
	if n := countMessages(t, home); n != 2 {
		t.Fatalf("M3 regression: stale cold snapshot overwrote DB to %d messages, want 2", n)
	}
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countMessages(t, home); n != 2 {
		t.Fatalf("M3 regression: messages after follow-up Poll = %d, want 2", n)
	}
}

// TestM4ShutdownWaitsForColdBuildNoPanic reproduces M4:
// pause Discover, cancel ctx, verify Run waits until Discover exits before returning, then Store.Close() -> zero panic!
func TestM4ShutdownWaitsForColdBuildNoPanic(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := t.TempDir()
	st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}

	inDiscover := make(chan struct{})
	releaseDiscover := make(chan struct{})
	baseP := claude.NewAt(root, st)
	hp := &hookProvider{
		Provider: baseP,
		onDiscover: func(ctx context.Context, next func() (scan.DiscoveryResult, error)) (scan.DiscoveryResult, error) {
			close(inDiscover)
			<-releaseDiscover
			return next()
		},
	}
	sched := scan.NewScheduler(st, []scan.Provider{hp}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		sched.Run(ctx)
	}()

	<-inDiscover
	cancel()

	select {
	case <-runDone:
		t.Fatal("M4 regression: Run returned while initial cold-build goroutine was still running")
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseDiscover)
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit after Discover barrier released")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}
}

// TestM5WriteErrorPropagatedAndLRURecovers reproduces M5:
// a transient SQLite RAISE(ABORT) trigger on messages INSERT must make PollHotFiles return an error
// AND must NOT advance LRU so the next poll after dropping the trigger recovers all messages.
func TestM5WriteErrorPropagatedAndLRURecovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "projects", "-m5", "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	appendLine(t, path, mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "s1",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "msg 1"},
	}), t0)

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := claude.NewAt(root, st)
	sched := scan.NewScheduler(st, []scan.Provider{p}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countMessages(t, home); n != 1 {
		t.Fatalf("initial messages = %d, want 1", n)
	}

	rawDB, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER m5_fail_insert BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT, 'injected write failure'); END`); err != nil {
		t.Fatal(err)
	}

	appendLine(t, path, mustLine(t, map[string]any{
		"type": "user", "uuid": "u2", "sessionId": "s1",
		"timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "msg 2"},
	}), t0.Add(time.Second))

	if err := sched.PollHotFiles(ctx, "claude", []string{path}); err == nil {
		t.Fatal("M5 regression: PollHotFiles swallowed SQLite write error and returned nil")
	}
	if n := countMessages(t, home); n != 1 {
		t.Fatalf("messages after failed write = %d, want 1", n)
	}

	if _, err := rawDB.ExecContext(ctx, `DROP TRIGGER m5_fail_insert`); err != nil {
		t.Fatal(err)
	}
	if err := sched.PollHotFiles(ctx, "claude", []string{path}); err != nil {
		t.Fatalf("PollHotFiles recovery failed: %v", err)
	}
	if n := countMessages(t, home); n != 2 {
		t.Fatalf("M5 regression: messages after recovery = %d, want 2", n)
	}
}

// TestM6WatcherEditsDeletionsAndSymlinkProjects reproduces all 3 M6 cases:
// (a) hot append + new sibling file -> both committed;
// (b) root file deletion during hot poll -> owner removed on sync;
// (c) symlinked projects/ directory -> appends captured!
func TestM6WatcherEditsDeletionsAndSymlinkProjects(t *testing.T) {
	t.Parallel()

	t.Run("hot_append_plus_sibling_and_root_deletion", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC().Truncate(time.Second)
		root := t.TempDir()
		home := t.TempDir()
		proj := filepath.Join(root, "projects", "-m6")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		s1Path := filepath.Join(proj, "s1.jsonl")
		appendLine(t, s1Path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "s1",
			"timestamp": now.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "s1 msg 1"},
		}), now)

		st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		clk := newFakeClock(now)
		p := claude.NewAt(root, st)
		sched := scan.NewScheduler(st, []scan.Provider{p}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), clk, zerolog.Nop())

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			sched.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()

		waitUntil(t, 5*time.Second, "initial 1 msg", func() bool { return countMessages(t, home) == 1 })

		t2 := now.Add(2 * time.Second)
		appendLine(t, s1Path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u2", "sessionId": "s1",
			"timestamp": t2.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "s1 msg 2"},
		}), t2)
		s2Path := filepath.Join(proj, "s2.jsonl")
		appendLine(t, s2Path, mustLine(t, map[string]any{
			"type": "user", "uuid": "b1", "sessionId": "s2",
			"timestamp": t2.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "s2 msg 1"},
		}), t2)

		clk.Advance(2 * time.Second)
		clk.TickActive()
		waitUntil(t, 5*time.Second, "both s1 append and s2 sibling committed (3 msgs)", func() bool {
			return countMessages(t, home) == 3
		})

		if err := os.Remove(s1Path); err != nil {
			t.Fatal(err)
		}
		clk.Advance(2 * time.Second)
		clk.TickActive()
		clk.TickDiscovery()
		waitUntil(t, 5*time.Second, "deleted s1 removed leaving only s2", func() bool {
			owners, err := st.SessionOwnerIDs(context.Background())
			return err == nil && len(owners) == 1 && owners[0] == "claude:s2"
		})
	})

	t.Run("symlinked_projects_directory_captures_appends", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC().Truncate(time.Second)
		realProjects := filepath.Join(t.TempDir(), "real-projects")
		proj := filepath.Join(realProjects, "-sym")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		s1Path := filepath.Join(proj, "s1.jsonl")
		appendLine(t, s1Path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "s1",
			"timestamp": now.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "sym 1"},
		}), now)

		root := t.TempDir()
		if err := os.Symlink(realProjects, filepath.Join(root, "projects")); err != nil {
			t.Fatal(err)
		}
		home := t.TempDir()
		st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		clk := newFakeClock(now)
		p := claude.NewAt(root, st)
		sched := scan.NewScheduler(st, []scan.Provider{p}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), clk, zerolog.Nop())

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			sched.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()

		waitUntil(t, 5*time.Second, "symlinked initial 1 msg", func() bool { return countMessages(t, home) == 1 })

		t2 := now.Add(2 * time.Second)
		appendLine(t, s1Path, mustLine(t, map[string]any{
			"type": "user", "uuid": "u2", "sessionId": "s1",
			"timestamp": t2.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "sym 2"},
		}), t2)
		clk.Advance(2 * time.Second)
		clk.TickActive()
		waitUntil(t, 5*time.Second, "symlinked append committed (2 msgs)", func() bool {
			return countMessages(t, home) == 2
		})
	})
}

// TestM7UnreadableMemberMetaAndFIFONoHang reproduces all 3 M7 cases:
// 1) chmod 000 on child JSONL + warm main append -> blocked, 3 msgs preserved (not 4);
// 2) chmod 000 on .meta.json (with mtime bump) -> blocked, 3 msgs & 1 anchor preserved (not 4 with 0 anchors);
// 3) FIFO at .meta.json -> Poll returns without blocking!
func TestM7UnreadableMemberMetaAndFIFONoHang(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-m7")
	subDir := filepath.Join(proj, "s1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	mainPath := filepath.Join(proj, "s1.jsonl")
	childPath := filepath.Join(subDir, "agent-child-1.jsonl")
	metaPath := filepath.Join(subDir, "agent-child-1.meta.json")

	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "s1", "timestamp": t0.Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": "Delegate"},
	}), t0)
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "a1", "sessionId": "s1", "timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "tool_use", "id": "call-sub", "name": "Agent", "input": map[string]any{}}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(time.Second))
	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "cu1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Subtask"},
	}), t0.Add(2*time.Second))
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"explorer","description":"Sub worker","toolUseId":"call-sub"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	st, _, sched, r := setupClaude(t, root)
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countMessages(t, st.Home()); n != 3 {
		t.Fatalf("initial messages = %d, want 3", n)
	}

	if err := os.Chmod(childPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(childPath, 0o600) })
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "u2", "sessionId": "s1", "timestamp": t0.Add(3 * time.Second).Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": "Main append while child unreadable"},
	}), t0.Add(3*time.Second))
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countMessages(t, st.Home()); n != 3 {
		t.Fatalf("M7-1 regression: committed %d messages while child JSONL unreadable, want 3", n)
	}

	if err := os.Chmod(childPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(metaPath, t0.Add(4*time.Second), t0.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(metaPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(metaPath, 0o600) })
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if n := countMessages(t, st.Home()); n != 3 {
		t.Fatalf("M7-2 regression: committed %d messages while .meta.json unreadable, want 3", n)
	}
	sub, err := r.GetSubsession(ctx, "claude:s1", "child-1")
	if err != nil || sub.ID != "child-1" {
		t.Fatalf("M7-2 regression: attached subsession lost when .meta.json unreadable: %+v err=%v", sub, err)
	}

	if err := os.Chmod(metaPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(metaPath); err != nil {
		t.Fatal(err)
	}
	if !testutil.Mkfifo(t, metaPath, 0o600) {
		return
	}
	pollDone := make(chan error, 1)
	go func() {
		pollDone <- sched.Poll(ctx, scan.ModeDiscovery)
	}()
	select {
	case err := <-pollDone:
		if err != nil {
			t.Fatalf("Poll with FIFO .meta.json failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("M7-3 regression: Poll hung on FIFO .meta.json")
	}
}

// TestM8EmptySessionTwiceAndDeletedSubagentRescan reproduces M8-1 and M8-2:
// 1) Scanning an empty-message file twice leaves 0 'indexing' placeholder rows.
// 2) Deleting a child subagent file and rescanning with a fresh Provider removes the stale subsession.
func TestM8EmptySessionTwiceAndDeletedSubagentRescan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	t.Run("empty_session_scanned_twice_zero_indexing_rows", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		proj := filepath.Join(root, "projects", "-m8-empty")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		appendLine(t, filepath.Join(proj, "empty-1.jsonl"), mustLine(t, map[string]any{
			"type": "custom-title", "sessionId": "empty-1", "customTitle": "Empty",
		}), t0)

		st, _, sched, _ := setupClaude(t, root)
		for pass := 1; pass <= 2; pass++ {
			if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
				t.Fatalf("pass %d Poll: %v", pass, err)
			}
			db, err := sql.Open("sqlite", store.SessionsPath(st.Home()))
			if err != nil {
				t.Fatal(err)
			}
			var indexing int
			if err := db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE indexing_state = 'indexing'`).Scan(&indexing); err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
			_ = db.Close()
			if indexing != 0 {
				t.Fatalf("M8-1 regression: pass %d left %d indexing placeholder rows, want 0", pass, indexing)
			}
		}
	})

	t.Run("deleted_subagent_with_fresh_provider_removes_subsession", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		proj := filepath.Join(root, "projects", "-m8-del")
		subDir := filepath.Join(proj, "s1", "subagents")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(proj, "s1.jsonl")
		childPath := filepath.Join(subDir, "agent-child-1.jsonl")
		metaPath := filepath.Join(subDir, "agent-child-1.meta.json")

		appendLine(t, mainPath, mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "s1", "timestamp": t0.Format(time.RFC3339),
			"message": map[string]any{"role": "user", "content": "Delegate"},
		}), t0)
		appendLine(t, mainPath, mustLine(t, map[string]any{
			"type": "assistant", "uuid": "a1", "sessionId": "s1", "timestamp": t0.Add(time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-6",
				"content":     []any{map[string]any{"type": "tool_use", "id": "call-sub", "name": "Agent", "input": map[string]any{}}},
				"stop_reason": "end_turn",
			},
		}), t0.Add(time.Second))
		appendLine(t, childPath, mustLine(t, map[string]any{
			"type": "user", "uuid": "cu1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
			"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Subtask"},
		}), t0.Add(2*time.Second))
		if err := os.WriteFile(metaPath, []byte(`{"agentType":"explorer","toolUseId":"call-sub"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		st, _, sched1, _ := setupClaude(t, root)
		if err := sched1.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}

		if err := os.Remove(childPath); err != nil {
			t.Fatal(err)
		}
		freshP := claude.NewAt(root, st)
		sched2 := scan.NewScheduler(st, []scan.Provider{freshP}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
		if err := sched2.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}

		db, err := sql.Open("sqlite", store.SessionsPath(st.Home()))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var subCount int
		if err := db.QueryRow(`SELECT COUNT(*) FROM subsessions`).Scan(&subCount); err != nil {
			t.Fatal(err)
		}
		if subCount != 0 {
			t.Fatalf("M8-2 regression: subsessions = %d after deleting child & fresh Provider rescan, want 0", subCount)
		}
	})
}

// TestM11EndToEndLongUserBodyEmitsUpdated verifies M11 end-to-end through Claude + Scheduler + Sink:
// modifying only the byte past 256 KiB on a user message changes content_version and emits message.updated.
func TestM11EndToEndLongUserBodyEmitsUpdated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "projects", "-m11", "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	prefix := strings.Repeat("Z", 256*1024)
	writeBody := func(tail string, mtime time.Time) {
		line := mustLine(t, map[string]any{
			"type": "user", "uuid": "u1", "sessionId": "s1",
			"timestamp": t0.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": prefix + tail},
		})
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	writeBody("A", t0)

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	pub := &eventCollector{}
	sink := provider.NewSink(st, zerolog.Nop(), func() bool { return true }, func() time.Time { return t0 }, pub)
	p := claude.NewAt(root, st)
	sched := scan.NewScheduler(st, []scan.Provider{p}, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if pub.count() != 0 {
		t.Fatalf("cold pass emitted %d events, want 0", pub.count())
	}

	writeBody("B", t0.Add(time.Second))
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	evs := pub.snapshot()
	if len(evs) != 1 || evs[0].kind != store.EventUpdated {
		t.Fatalf("M11 regression: events = %+v, want 1 EventUpdated", evs)
	}
}

func countTableRows(t *testing.T, home, table string) int {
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

type msgSnapshotRow struct {
	id             string
	senderID       string
	senderName     string
	contentVersion []byte
	turnInfo       []byte
	subsessions    []byte
	blockRefs      []byte
}

func readAllMsgSnapshots(t *testing.T, home string) map[string]msgSnapshotRow {
	t.Helper()
	db, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, sender_id, sender_name, content_version, turn_info, subsessions, block_refs FROM messages`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := make(map[string]msgSnapshotRow)
	for rows.Next() {
		var r msgSnapshotRow
		if err := rows.Scan(&r.id, &r.senderID, &r.senderName, &r.contentVersion, &r.turnInfo, &r.subsessions, &r.blockRefs); err != nil {
			t.Fatal(err)
		}
		out[r.id] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestM3StaleColdDiscoverMemberListPreservesHotSubagent verifies stale cold discovery preserves hot subagents:
// pause real Discover after capturing only the main file -> add attached subagent + .meta.json and commit
// via PollHotFiles (4 msgs, 2 source_files) -> release Discover -> assert all 4 msgs and 2 source_files remain intact.
func TestM3StaleColdDiscoverMemberListPreservesHotSubagent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	proj := filepath.Join(root, "projects", "-m3-members")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(proj, "s1.jsonl")
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "s1",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Delegate task"},
	}), t0)
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "a1", "sessionId": "s1",
		"timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "tool_use", "id": "call-sub", "name": "Agent", "input": map[string]any{}}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(time.Second))

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	discPaused := make(chan struct{})
	discRelease := make(chan struct{})
	var pauseOnce atomic.Bool
	baseP := claude.NewAt(root, st)
	hp := &hookProvider{
		Provider: baseP,
		onDiscover: func(ctx context.Context, next func() (scan.DiscoveryResult, error)) (scan.DiscoveryResult, error) {
			res, err := next()
			if pauseOnce.CompareAndSwap(false, true) {
				close(discPaused)
				<-discRelease
			}
			return res, err
		},
	}
	sched := scan.NewScheduler(st, []scan.Provider{hp}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

	coldErrCh := make(chan error, 1)
	go func() {
		coldErrCh <- sched.Poll(ctx, scan.ModeDiscovery)
	}()

	<-discPaused

	subDir := filepath.Join(proj, "s1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	childPath := filepath.Join(subDir, "agent-child-1.jsonl")
	metaPath := filepath.Join(subDir, "agent-child-1.meta.json")
	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "cu1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Subtask prompt"},
	}), t0.Add(2*time.Second))
	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "ca1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "Subtask done"}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(3*time.Second))
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"explorer","toolUseId":"call-sub"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := sched.PollHotFiles(ctx, "claude", []string{childPath}); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}
	if n := countMessages(t, home); n != 4 {
		t.Fatalf("messages after hot commit = %d, want 4", n)
	}
	if n := countTableRows(t, home, "source_files"); n != 2 {
		t.Fatalf("source_files after hot commit = %d, want 2", n)
	}

	close(discRelease)
	if err := <-coldErrCh; err != nil {
		t.Fatalf("cold Poll: %v", err)
	}

	if state, _ := sched.Status(); state != scan.StateReady {
		t.Fatalf("M3 regression: Poll status = %q, want %q", state, scan.StateReady)
	}
	if prog := sched.Progress(); prog.Indexed != 1 || prog.Discovered != 1 {
		t.Fatalf("M3 regression: Poll progress on first ready = %d/%d, want 1/1", prog.Indexed, prog.Discovered)
	}
	if n := countMessages(t, home); n != 4 {
		t.Fatalf("M3 regression: stale cold member list reduced messages to %d, want 4", n)
	}
	if n := countTableRows(t, home, "source_files"); n != 2 {
		t.Fatalf("M3 regression: stale cold member list reduced source_files to %d, want 2", n)
	}
	if n := countTableRows(t, home, "subsessions"); n != 1 {
		t.Fatalf("M3 regression: subsessions = %d, want 1", n)
	}

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	if prog := sched.Progress(); prog.Indexed != 1 || prog.Discovered != 1 {
		t.Fatalf("M3 regression after follow-up poll: progress = %d/%d, want 1/1", prog.Indexed, prog.Discovered)
	}
	if n := countMessages(t, home); n != 4 || countTableRows(t, home, "source_files") != 2 {
		t.Fatalf("M3 regression after follow-up poll: msgs=%d sources=%d, want 4 and 2",
			countMessages(t, home), countTableRows(t, home, "source_files"))
	}
}

type fakeM3Ticker struct {
	ch chan time.Time
}

func (f *fakeM3Ticker) C() <-chan time.Time { return f.ch }
func (f *fakeM3Ticker) Stop()               {}

type fakeM3Clock struct {
	mu      sync.Mutex
	now     time.Time
	tickers map[time.Duration]*fakeM3Ticker
}

func newFakeM3Clock(now time.Time) *fakeM3Clock {
	return &fakeM3Clock{now: now, tickers: make(map[time.Duration]*fakeM3Ticker)}
}

func (c *fakeM3Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeM3Clock) NewTicker(d time.Duration) scan.Ticker {
	c.mu.Lock()
	defer c.mu.Unlock()
	tk := &fakeM3Ticker{ch: make(chan time.Time, 8)}
	c.tickers[d] = tk
	return tk
}

func (c *fakeM3Clock) tick(d time.Duration, step time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(step)
	now := c.now
	tk := c.tickers[d]
	c.mu.Unlock()
	if tk != nil {
		tk.ch <- now
	}
}

func (c *fakeM3Clock) waitTicker(t *testing.T, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, ok := c.tickers[d]
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for ticker %v", d)
}

// TestM3RunColdSkipReportsFullProgressOnFirstReady verifies cold-skip full progress reporting on first ready:
// background Run with real Watcher + hot worker commits 4 messages & 2 sources while initial Discover is paused;
// releasing Discover MUST reach first ready with indexed=1, discovered=1 (never 0/1), 4 messages, and 2 sources.
func TestM3RunColdSkipReportsFullProgressOnFirstReady(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Now().UTC().Truncate(time.Second)

	proj := filepath.Join(root, "projects", "-m3-run")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(proj, "s1.jsonl")
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "s1",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Delegate task"},
	}), t0)
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "a1", "sessionId": "s1",
		"timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "tool_use", "id": "call-sub", "name": "Agent", "input": map[string]any{}}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(time.Second))

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	discPaused := make(chan struct{})
	discRelease := make(chan struct{})
	var pauseOnce atomic.Bool
	baseP := claude.NewAt(root, st)
	hp := &hookProvider{
		Provider: baseP,
		onDiscover: func(ctx context.Context, next func() (scan.DiscoveryResult, error)) (scan.DiscoveryResult, error) {
			res, err := next()
			if pauseOnce.CompareAndSwap(false, true) {
				close(discPaused)
				<-discRelease
			}
			return res, err
		},
	}

	clk := newFakeM3Clock(t0.Add(2 * time.Second))
	sched := scan.NewScheduler(st, []scan.Provider{hp}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), clk, zerolog.Nop())

	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		sched.Run(ctx)
	}()

	<-discPaused
	clk.waitTicker(t, scan.ActiveInterval)

	subDir := filepath.Join(proj, "s1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	childPath := filepath.Join(subDir, "agent-child-1.jsonl")
	metaPath := filepath.Join(subDir, "agent-child-1.meta.json")
	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "cu1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Subtask prompt"},
	}), t0.Add(3*time.Second))
	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "ca1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "Subtask done"}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(4*time.Second))
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"explorer","toolUseId":"call-sub"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(metaPath, t0.Add(4*time.Second), t0.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}

	clk.tick(scan.ActiveInterval, 2*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countMessages(t, home) == 4 && countTableRows(t, home, "source_files") == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := countMessages(t, home); n != 4 {
		t.Fatalf("hot worker did not commit 4 messages before cold release: got %d", n)
	}

	close(discRelease)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, _ := sched.Status(); st == scan.StateReady {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	state, detail := sched.Status()
	prog := sched.Progress()
	msgs := countMessages(t, home)
	sources := countTableRows(t, home, "source_files")
	subs := countTableRows(t, home, "subsessions")

	cancel()
	<-runDone

	if state != scan.StateReady {
		t.Fatalf("M3 Run status = %q (%q), want %q", state, detail, scan.StateReady)
	}
	if prog.Indexed != 1 || prog.Discovered != 1 {
		t.Fatalf("M3 Run progress on first ready = %d/%d, want 1/1", prog.Indexed, prog.Discovered)
	}
	if msgs != 4 || sources != 2 || subs != 1 {
		t.Fatalf("M3 Run data on first ready: messages=%d sources=%d subsessions=%d, want 4/2/1", msgs, sources, subs)
	}
}

// TestM3PostDequeueSupersededCountsProgressOnce verifies the second skip point (after dequeue in cold workers)
// also counts superseded sessions exactly once in progress so first ready reports N/N.
func TestM3PostDequeueSupersededCountsProgressOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	proj := filepath.Join(root, "projects", "-m3-post-dequeue")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	// Create 6 sessions (more than max coldW=4) with strictly descending mtimes so s0..s3 dequeue first
	// while s5 remains queued in jobCh until after a hot commit supersedes s5!
	const totalSessions = 6
	paths := make([]string, totalSessions)
	for i := range totalSessions {
		sid := fmt.Sprintf("s%d", i)
		p := filepath.Join(proj, sid+".jsonl")
		paths[i] = p
		ts := t0.Add(time.Duration(totalSessions-i) * time.Minute)
		appendLine(t, p, mustLine(t, map[string]any{
			"type": "user", "uuid": sid + "-u1", "sessionId": sid,
			"timestamp": ts.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Hello " + sid},
		}), ts)
		appendLine(t, p, mustLine(t, map[string]any{
			"type": "assistant", "uuid": sid + "-a1", "sessionId": sid,
			"timestamp": ts.Add(time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-6",
				"content":     []any{map[string]any{"type": "text", "text": "Reply " + sid}},
				"stop_reason": "end_turn",
			},
		}), ts.Add(time.Second))
	}

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	workerEntered := make(chan struct{}, totalSessions)
	releaseWorkers := make(chan struct{})
	var s5ParsedByCold atomic.Bool
	baseP := claude.NewAt(root, st)
	hp := &hookProvider{
		Provider: baseP,
		onParseGroup: func(ctx context.Context, g scan.Group, pctx *scan.ParseContext, next func() (scan.ParseResult, error)) (scan.ParseResult, error) {
			if !pctx.Hot {
				if g.OwnerID == "claude:s5" {
					s5ParsedByCold.Store(true)
				} else {
					workerEntered <- struct{}{}
					<-releaseWorkers
				}
			}
			return next()
		},
	}
	sched := scan.NewScheduler(st, []scan.Provider{hp}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

	coldErrCh := make(chan error, 1)
	go func() {
		coldErrCh <- sched.Poll(ctx, scan.ModeDiscovery)
	}()

	<-workerEntered
	<-workerEntered

	if err := sched.PollHotFiles(ctx, "claude", []string{paths[5]}); err != nil {
		t.Fatalf("PollHotFiles(s5): %v", err)
	}

	close(releaseWorkers)
	if err := <-coldErrCh; err != nil {
		t.Fatalf("cold Poll: %v", err)
	}
	if s5ParsedByCold.Load() {
		t.Fatal("expected s5 to be skipped post-dequeue by cold worker, not parsed")
	}
	if prog := sched.Progress(); prog.Indexed != totalSessions || prog.Discovered != totalSessions {
		t.Fatalf("M3 post-dequeue progress = %d/%d, want %d/%d", prog.Indexed, prog.Discovered, totalSessions, totalSessions)
	}
}

// TestM12SubagentMetaRenameUpdatesFinalizedTurnSenderAndVersion verifies subagent meta rename propagation:
// attached subagent writes stop_hook_summary (finalized turn), then .meta.json renames agentType explorer -> reviewer.
// Warm scan MUST update senderID, content_version, and online EventUpdated emissions identically to a fresh full scan.
func TestM12SubagentMetaRenameUpdatesFinalizedTurnSenderAndVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	proj := filepath.Join(root, "projects", "-m12-meta")
	subDir := filepath.Join(proj, "s1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(proj, "s1.jsonl")
	childPath := filepath.Join(subDir, "agent-child-1.jsonl")
	metaPath := filepath.Join(subDir, "agent-child-1.meta.json")

	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "s1",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Run subagent"},
	}), t0)
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "a1", "sessionId": "s1",
		"timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "tool_use", "id": "call-sub", "name": "Agent", "input": map[string]any{}}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(time.Second))
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "system", "subtype": "stop_hook_summary", "uuid": "sh-main", "sessionId": "s1",
		"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
	}), t0.Add(2*time.Second))

	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "cu1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Inspect code"},
	}), t0.Add(3*time.Second))
	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "ca1", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "Looks good"}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(4*time.Second))
	appendLine(t, childPath, mustLine(t, map[string]any{
		"type": "system", "subtype": "stop_hook_summary", "uuid": "sh-sub", "sessionId": "s1", "agentId": "child-1", "isSidechain": true,
		"timestamp": t0.Add(5 * time.Second).Format(time.RFC3339),
	}), t0.Add(5*time.Second))
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"explorer","toolUseId":"call-sub"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(metaPath, t0.Add(5*time.Second), t0.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	pub := &eventCollector{}
	sink := provider.NewSink(st, zerolog.Nop(), func() bool { return true }, func() time.Time { return t0 }, pub)
	p := claude.NewAt(root, st)
	sched := scan.NewScheduler(st, []scan.Provider{p}, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	r, err := query.Open(ctx, st, query.SourceReaders([]scan.Provider{p}), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	subMsgID := provider.ScopedKey("child-1", "ca1")
	beforeMsg, err := r.GetMessage(ctx, "claude:s1", subMsgID)
	if err != nil {
		t.Fatalf("GetMessage before rename: %v", err)
	}
	if beforeMsg.SenderID != "agent:claude/explorer" {
		t.Fatalf("before rename senderID = %q, want agent:claude/explorer", beforeMsg.SenderID)
	}

	if err := os.WriteFile(metaPath, []byte(`{"agentType":"reviewer","toolUseId":"call-sub"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(metaPath, t0.Add(10*time.Second), t0.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := sched.PollHotFiles(ctx, "claude", []string{metaPath}); err != nil {
		t.Fatalf("PollHotFiles after meta rename: %v", err)
	}

	afterMsg, err := r.GetMessage(ctx, "claude:s1", subMsgID)
	if err != nil {
		t.Fatalf("GetMessage after rename: %v", err)
	}
	if afterMsg.SenderID != "agent:claude/reviewer" {
		t.Fatalf("M12 regression: senderID after rename = %q, want agent:claude/reviewer", afterMsg.SenderID)
	}

	evs := pub.snapshot()
	if len(evs) != 2 {
		t.Fatalf("M12 regression: online events after meta rename = %d, want 2 (%+v)", len(evs), evs)
	}
	for i, ev := range evs {
		if ev.kind != store.EventUpdated {
			t.Fatalf("event[%d] kind = %v, want EventUpdated", i, ev.kind)
		}
	}

	freshSt, _, freshSched, _ := setupClaude(t, root)
	if err := freshSched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	warmRows := readAllMsgSnapshots(t, home)
	freshRows := readAllMsgSnapshots(t, freshSt.Home())
	if len(warmRows) != len(freshRows) {
		t.Fatalf("message count mismatch warm=%d fresh=%d", len(warmRows), len(freshRows))
	}
	for id, want := range freshRows {
		got, ok := warmRows[id]
		if !ok {
			t.Fatalf("missing message %q in warm store", id)
		}
		if got.senderID != want.senderID || got.senderName != want.senderName {
			t.Fatalf("M12 regression on %q sender: warm=(%q,%q) fresh=(%q,%q)", id, got.senderID, got.senderName, want.senderID, want.senderName)
		}
		if !bytes.Equal(got.contentVersion, want.contentVersion) {
			t.Fatalf("M12 regression on %q content_version: warm=%s fresh=%s",
				id, strings.ToUpper(hex.EncodeToString(got.contentVersion)), strings.ToUpper(hex.EncodeToString(want.contentVersion)))
		}
		if !bytes.Equal(got.subsessions, want.subsessions) || !bytes.Equal(got.blockRefs, want.blockRefs) {
			t.Fatalf("M12 regression on %q projection differs from fresh full scan", id)
		}
	}
}

// TestM13ConcurrentRewritesSameGenerationReplaceBlockRefs verifies concurrent rewrite block_ref replacement:
// from generation 1, two concurrent full rewrites both compute generation 2 with different offsets for a1;
// committing rewrite 1 then rewrite 2 MUST replace a1's block_refs with rewrite 2's offset so ReadSources succeeds.
func TestM13ConcurrentRewritesSameGenerationReplaceBlockRefs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	proj := filepath.Join(root, "projects", "-m13-refs")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(proj, "s1.jsonl")
	writeSession := func(userText string, mtime time.Time) {
		lines := strings.Join([]string{
			mustLine(t, map[string]any{
				"type": "user", "uuid": "u1", "sessionId": "s1",
				"timestamp": t0.Format(time.RFC3339),
				"message":   map[string]any{"role": "user", "content": userText},
			}),
			mustLine(t, map[string]any{
				"type": "assistant", "uuid": "a1", "sessionId": "s1",
				"timestamp": t0.Add(time.Second).Format(time.RFC3339),
				"message": map[string]any{
					"role": "assistant", "model": "claude-sonnet-4-6",
					"content":     []any{map[string]any{"type": "text", "text": "unchanged reply"}},
					"stop_reason": "end_turn",
				},
			}),
		}, "\n") + "\n"
		if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	writeSession("initial", t0)

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var pauseCold atomic.Bool
	var pauseHot atomic.Bool
	coldPaused := make(chan int64, 1)
	coldRelease := make(chan struct{})
	hotPaused := make(chan int64, 1)
	hotRelease := make(chan struct{})

	extractA1Offset := func(res scan.ParseResult) int64 {
		if res.Write == nil {
			return -1
		}
		for _, m := range res.Write.Messages {
			if m.ID == "a1" && len(m.Blocks) > 0 && len(m.Blocks[0].SourceRefs) > 0 {
				return m.Blocks[0].SourceRefs[0].Offset
			}
		}
		return -1
	}

	baseP := claude.NewAt(root, st)
	hp := &hookProvider{
		Provider: baseP,
		onParseGroup: func(ctx context.Context, g scan.Group, pctx *scan.ParseContext, next func() (scan.ParseResult, error)) (scan.ParseResult, error) {
			res, err := next()
			if err != nil {
				return res, err
			}
			if !pctx.Hot && pauseCold.CompareAndSwap(true, false) {
				coldPaused <- extractA1Offset(res)
				<-coldRelease
			} else if pctx.Hot && pauseHot.CompareAndSwap(true, false) {
				hotPaused <- extractA1Offset(res)
				<-hotRelease
			}
			return res, nil
		},
	}
	sched := scan.NewScheduler(st, []scan.Provider{hp}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	sf0, found, err := st.Source(ctx, "s1")
	if err != nil || !found || sf0.Generation != 1 {
		t.Fatalf("initial source = %+v found=%v err=%v, want generation=1", sf0, found, err)
	}

	writeSession("first edit", t0.Add(2*time.Second))
	pauseCold.Store(true)
	coldErrCh := make(chan error, 1)
	go func() {
		coldErrCh <- sched.Poll(ctx, scan.ModeDiscovery)
	}()
	coldOffset := <-coldPaused
	if coldOffset <= 0 {
		t.Fatalf("invalid cold a1 offset = %d", coldOffset)
	}

	writeSession("second edit is longer", t0.Add(4*time.Second))
	pauseHot.Store(true)
	hotErrCh := make(chan error, 1)
	go func() {
		hotErrCh <- sched.PollHotFiles(ctx, "claude", []string{path})
	}()
	hotOffset := <-hotPaused
	if hotOffset <= 0 || hotOffset == coldOffset {
		t.Fatalf("expected distinct hot offset (%d) vs cold offset (%d)", hotOffset, coldOffset)
	}

	close(coldRelease)
	if err := <-coldErrCh; err != nil {
		t.Fatalf("cold Poll commit: %v", err)
	}
	close(hotRelease)
	if err := <-hotErrCh; err != nil {
		t.Fatalf("hot PollHotFiles commit: %v", err)
	}

	rows := readAllMsgSnapshots(t, home)
	a1Row, ok := rows["a1"]
	if !ok {
		t.Fatal("a1 row missing from messages")
	}
	decoded, err := store.DecodeBlockRefs(a1Row.blockRefs, a1Row.id, a1Row.senderID, a1Row.senderName)
	if err != nil {
		t.Fatalf("DecodeBlockRefs: %v", err)
	}
	if len(decoded.Blocks) == 0 || len(decoded.Blocks[0].SourceRefs) == 0 {
		t.Fatalf("a1 decoded blocks missing source refs: %+v", decoded)
	}
	gotOffset := decoded.Blocks[0].SourceRefs[0].Offset
	if gotOffset != hotOffset {
		t.Fatalf("M13 regression: stored a1 block_refs offset = %d (stale cold=%d), want hot=%d", gotOffset, coldOffset, hotOffset)
	}

	rawVals, err := provider.ReadSources(ctx, st, decoded.Blocks[0].SourceRefs)
	if err != nil {
		t.Fatalf("M13 regression: ReadSources failed with stored block_refs: %v", err)
	}
	if len(rawVals) != 1 || !strings.Contains(string(rawVals[0]), "unchanged reply") {
		t.Fatalf("unexpected ReadSources payload: %q", string(rawVals[0]))
	}
}

// TestM14Subagent65thAppendSetsSubsessionsTruncated verifies the 65th subagent append sets subsessionsTruncated:
// finalized turn a1 has 64 attached subagents (c00..c63) and c64 starts unattached;
// appending ONE line to c64 attaching it to a1 MUST flip subsessionsTruncated=true and match a fresh full scan 100%.
func TestM14Subagent65thAppendSetsSubsessionsTruncated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	proj := filepath.Join(root, "projects", "-m14-cap")
	subDir := filepath.Join(proj, "s1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(proj, "s1.jsonl")
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "user", "uuid": "u1", "sessionId": "s1",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Fan out 65 subagents"},
	}), t0)
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "a1", "sessionId": "s1",
		"timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "Dispatched all"}},
			"stop_reason": "end_turn",
		},
	}), t0.Add(time.Second))
	appendLine(t, mainPath, mustLine(t, map[string]any{
		"type": "system", "subtype": "stop_hook_summary", "uuid": "sh-1", "sessionId": "s1",
		"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
	}), t0.Add(2*time.Second))

	for i := range 64 {
		cid := fmt.Sprintf("c%02d", i)
		cPath := filepath.Join(subDir, fmt.Sprintf("agent-%s.jsonl", cid))
		ts := t0.Add(time.Duration(10+i) * time.Second)
		appendLine(t, cPath, mustLine(t, map[string]any{
			"type": "user", "uuid": cid + "-u1", "parentUuid": "a1", "sessionId": "s1", "agentId": cid, "isSidechain": true,
			"timestamp": ts.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Sub " + cid},
		}), ts)
	}
	c64Path := filepath.Join(subDir, "agent-c64.jsonl")
	t64 := t0.Add(200 * time.Second)
	appendLine(t, c64Path, mustLine(t, map[string]any{
		"type": "user", "uuid": "c64-u1", "sessionId": "s1", "agentId": "c64", "isSidechain": true,
		"timestamp": t64.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Sub c64 start"},
	}), t64)

	st, _, sched, r := setupClaude(t, root)
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	beforeA1, err := r.GetMessage(ctx, "claude:s1", "a1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(beforeA1.Payload), "subsessionsTruncated") {
		t.Fatalf("expected subsessionsTruncated omitted at 64 subagents, got payload=%s", string(beforeA1.Payload))
	}
	beforeSubs := readAllMsgSnapshots(t, st.Home())["a1"].subsessions

	t64b := t0.Add(205 * time.Second)
	appendLine(t, c64Path, mustLine(t, map[string]any{
		"type": "assistant", "uuid": "c64-a1", "parentUuid": "a1", "sessionId": "s1", "agentId": "c64", "isSidechain": true,
		"timestamp": t64b.Format(time.RFC3339),
		"message": map[string]any{
			"role": "assistant", "model": "claude-sonnet-4-6",
			"content":     []any{map[string]any{"type": "text", "text": "Sub c64 reply"}},
			"stop_reason": "end_turn",
		},
	}), t64b)

	if err := sched.PollHotFiles(ctx, "claude", []string{c64Path}); err != nil {
		t.Fatalf("PollHotFiles for c64 append: %v", err)
	}

	afterA1, err := r.GetMessage(ctx, "claude:s1", "a1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterA1.Payload), `"subsessionsTruncated":true`) {
		t.Fatalf("M14 regression: warm append missed subsessionsTruncated=true on a1 payload=%s", string(afterA1.Payload))
	}

	freshSt, _, freshSched, _ := setupClaude(t, root)
	if err := freshSched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	warmA1 := readAllMsgSnapshots(t, st.Home())["a1"]
	freshA1 := readAllMsgSnapshots(t, freshSt.Home())["a1"]
	if !bytes.Equal(beforeSubs, warmA1.subsessions) {
		t.Fatalf("test invariant violated: expected first-64 subsessions JSON to remain identical before/after 65th subagent")
	}
	if !bytes.Equal(warmA1.turnInfo, freshA1.turnInfo) {
		t.Fatalf("M14 regression: a1 turn_info mismatch:\nwarm =%s\nfresh=%s", warmA1.turnInfo, freshA1.turnInfo)
	}
	if !bytes.Equal(warmA1.contentVersion, freshA1.contentVersion) {
		t.Fatalf("M14 regression: a1 content_version mismatch: warm=%s fresh=%s",
			strings.ToUpper(hex.EncodeToString(warmA1.contentVersion)),
			strings.ToUpper(hex.EncodeToString(freshA1.contentVersion)))
	}
}

// TestClaudeG2VanishAndReturnRestoresAllSessions verifies G2:
// moving projects/ away deletes sessions; moving projects/ back unchanged must restore all 3 sessions
// and all 6 messages across both warm provider and recreated provider+scheduler, even if source_files
// rows persisted across the disappearance.
func TestClaudeG2VanishAndReturnRestoresAllSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	at := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

	writeTurn := func(sid string) string {
		return mustLine(t, map[string]any{
			"type": "user", "uuid": sid + "-u1", "sessionId": sid, "cwd": "/work",
			"timestamp": at.Format(time.RFC3339Nano),
			"message":   map[string]any{"role": "user", "content": "q " + sid},
		}) + "\n" + mustLine(t, map[string]any{
			"type": "assistant", "uuid": sid + "-a1", "requestId": sid + "-r1", "sessionId": sid,
			"timestamp": at.Add(time.Second).Format(time.RFC3339Nano),
			"message": map[string]any{
				"id": sid + "-m1", "role": "assistant", "model": "claude-sonnet-4-6",
				"content": []any{map[string]any{"type": "text", "text": "ans " + sid}}, "stop_reason": "end_turn",
			},
		}) + "\n"
	}

	projectsDir := filepath.Join(root, "projects")
	awayDir := filepath.Join(root, "away")
	for _, sid := range []string{"s1", "s2", "s3"} {
		p := filepath.Join(projectsDir, "-work", sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(writeTurn(sid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	st, _, sched, r := setupClaude(t, root)
	assertCounts := func(stage string, wantSessions, wantMsgs int) {
		t.Helper()
		list, err := r.ListSessions(ctx, query.SessionOptions{Limit: 10})
		if err != nil {
			t.Fatalf("%s ListSessions: %v", stage, err)
		}
		if len(list.Items) != wantSessions {
			t.Fatalf("%s sessions = %d, want %d", stage, len(list.Items), wantSessions)
		}
		if got := countMessages(t, st.Home()); got != wantMsgs {
			t.Fatalf("%s messages = %d, want %d", stage, got, wantMsgs)
		}
	}

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	assertCounts("initial", 3, 6)

	if err := os.Rename(projectsDir, awayDir); err != nil {
		t.Fatal(err)
	}
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("vanish Poll: %v", err)
	}
	assertCounts("after vanish", 0, 0)
	var remainingSources int
	_ = st.WalkSources(ctx, func(sf store.SourceFile) error {
		if sf.Format != "dir" {
			remainingSources++
		}
		return nil
	})
	if remainingSources != 0 {
		t.Fatalf("after vanish: orphaned unreferenced source_files = %d, want 0", remainingSources)
	}

	if err := os.Rename(awayDir, projectsDir); err != nil {
		t.Fatal(err)
	}
	p2 := claude.NewAt(root, st)
	s2 := scan.NewScheduler(st, []scan.Provider{p2}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := s2.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("return cold Poll: %v", err)
	}
	assertCounts("after return + recreated provider/scheduler", 3, 6)

	if err := os.Rename(projectsDir, awayDir); err != nil {
		t.Fatal(err)
	}
	if err := s2.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("warm vanish Poll: %v", err)
	}
	assertCounts("after warm vanish", 0, 0)
	if err := os.Rename(awayDir, projectsDir); err != nil {
		t.Fatal(err)
	}
	if err := s2.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("warm return Poll: %v", err)
	}
	assertCounts("after warm return", 3, 6)

	db, err := sql.Open("sqlite", store.SessionsPath(st.Home()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM messages; DELETE FROM subsessions; DELETE FROM sessions;`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	if err := s2.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("warm stale-source_files Poll: %v", err)
	}
	assertCounts("after stale source_files warm recovery", 3, 6)

	db, err = sql.Open("sqlite", store.SessionsPath(st.Home()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM messages; DELETE FROM subsessions; DELETE FROM sessions;`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	p3 := claude.NewAt(root, st)
	s3 := scan.NewScheduler(st, []scan.Provider{p3}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := s3.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("cold stale-source_files Poll: %v", err)
	}
	assertCounts("after stale source_files cold recovery", 3, 6)
}

// TestClaudeG3DuplicateSessionIDSingleAuthoritativeSource verifies G3:
// duplicate session ID across two project directories must select one deterministic authoritative file
// across Discover, ResolveFiles, and ResolveOwner, emitting live created events once with zero duplicates
// across repeated full sweeps and cleanly falling back if the winning file is deleted.
func TestClaudeG3DuplicateSessionIDSingleAuthoritativeSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	online := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	oldAt := online.Add(-time.Hour)

	makeTurn := func(sid, n string, at time.Time) string {
		return mustLine(t, map[string]any{
			"type": "user", "uuid": sid + "-u" + n, "sessionId": sid, "cwd": "/work",
			"timestamp": at.Format(time.RFC3339Nano),
			"message":   map[string]any{"role": "user", "content": "q " + n},
		}) + "\n" + mustLine(t, map[string]any{
			"type": "assistant", "uuid": sid + "-a" + n, "requestId": sid + "-r" + n, "sessionId": sid,
			"timestamp": at.Add(time.Millisecond).Format(time.RFC3339Nano),
			"message": map[string]any{
				"id": sid + "-m" + n, "role": "assistant", "model": "claude-sonnet-4-6",
				"content": []any{map[string]any{"type": "text", "text": "ans " + n}}, "stop_reason": "end_turn",
			},
		}) + "\n"
	}
	writeRaw := func(path, body string, mtime time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	pa := filepath.Join(root, "projects", "-a", "dup.jsonl")
	pb := filepath.Join(root, "projects", "-b", "dup.jsonl")
	oldTurn := makeTurn("dup", "1", oldAt)
	writeRaw(pa, oldTurn, oldAt)
	writeRaw(pb, oldTurn, oldAt)

	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	pub := &eventCollector{}
	p := claude.NewAt(root, st)
	sink := provider.NewSink(st, zerolog.Nop(), func() bool { return true }, func() time.Time { return online }, pub)
	sched := scan.NewScheduler(st, []scan.Provider{p}, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	r, err := query.Open(ctx, st, query.SourceReaders([]scan.Provider{p}), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	for range 2 {
		if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
	}
	_ = pub.take()

	liveAt := online.Add(time.Minute)
	f, err := os.OpenFile(pb, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(makeTurn("dup", "2", liveAt)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if err := os.Chtimes(pb, liveAt, liveAt); err != nil {
		t.Fatal(err)
	}
	if err := sched.PollHotFiles(ctx, "claude", []string{pb}); err != nil {
		t.Fatalf("PollHotFiles(pb): %v", err)
	}
	evs := pub.take()
	var created, updated int
	for _, ev := range evs {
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
		unrelated := filepath.Join(root, "projects", "-c", fmt.Sprintf("other-%d.jsonl", i))
		writeRaw(unrelated, makeTurn(fmt.Sprintf("other-%d", i), "1", oldAt), oldAt)
		if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(unrelated); err != nil {
			t.Fatal(err)
		}
		if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatal(err)
		}
		if dupEvs := pub.take(); len(dupEvs) != 0 {
			t.Fatalf("sweep %d emitted duplicate events: %+v", i+1, dupEvs)
		}
		msgs, err := r.ListMessages(ctx, "claude:dup", query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 4 {
			t.Fatalf("sweep %d dup messages = %d (err=%v), want 4", i+1, len(msgs.Items), err)
		}
	}

	if err := os.Chtimes(pa, liveAt.Add(time.Second), liveAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := sched.PollHotFiles(ctx, "claude", []string{pa}); err != nil {
		t.Fatalf("PollHotFiles(pa): %v", err)
	}
	if dupEvs := pub.take(); len(dupEvs) != 0 {
		t.Fatalf("hot poll on losing copy emitted events: %+v", dupEvs)
	}
	if msgs, err := r.ListMessages(ctx, "claude:dup", query.MessageOptions{Limit: 10}); err != nil || len(msgs.Items) != 4 {
		t.Fatalf("after hot poll on losing copy: messages = %d (err=%v), want 4", len(msgs.Items), err)
	}

	if err := os.Remove(pb); err != nil {
		t.Fatal(err)
	}
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll after removing winning copy: %v", err)
	}
	msgs, err := r.ListMessages(ctx, "claude:dup", query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("after deleting winning copy: messages = %d (err=%v), want 2", len(msgs.Items), err)
	}
	sf, found, err := st.Source(ctx, "dup")
	if err != nil || !found || sf.Path != pa {
		t.Fatalf("after deleting winning copy: source = %+v found=%v err=%v, want path=%s", sf, found, err, pa)
	}
}

func TestClaudeMidSessionAndStaleRunningTurns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	home := t.TempDir()
	oldT := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	freshT := time.Now().UTC().Add(-30 * time.Second).Truncate(time.Second)

	projDir := filepath.Join(root, "projects", "p-stale")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONLLines := func(path string, lines []string, mtime time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	stalePath := filepath.Join(projDir, "s-stale.jsonl")
	writeJSONLLines(stalePath, []string{
		mustLine(t, map[string]any{"type": "user", "uuid": "u1", "sessionId": "s-stale", "timestamp": oldT.Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "q1"}}),
		mustLine(t, map[string]any{"type": "assistant", "uuid": "a1", "sessionId": "s-stale", "timestamp": oldT.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"id": "m1", "role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "text", "text": "mid unclosed"}, map[string]any{"type": "tool_use", "id": "tu-mid", "name": "Bash", "input": map[string]any{"command": "ls"}}}, "stop_reason": "tool_use"}}),
		mustLine(t, map[string]any{"type": "user", "uuid": "u2", "sessionId": "s-stale", "timestamp": oldT.Add(2 * time.Second).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "q2"}}),
		mustLine(t, map[string]any{"type": "assistant", "uuid": "a2", "sessionId": "s-stale", "timestamp": oldT.Add(3 * time.Second).Format(time.RFC3339), "message": map[string]any{"id": "m2", "role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "text", "text": "eof stale"}, map[string]any{"type": "tool_use", "id": "tu-eof", "name": "Bash", "input": map[string]any{"command": "pwd"}}}, "stop_reason": "tool_use"}}),
	}, oldT.Add(3*time.Second))

	livePath := filepath.Join(projDir, "s-live.jsonl")
	writeJSONLLines(livePath, []string{
		mustLine(t, map[string]any{"type": "user", "uuid": "lu1", "sessionId": "s-live", "timestamp": freshT.Format(time.RFC3339), "message": map[string]any{"role": "user", "content": "lq1"}}),
		mustLine(t, map[string]any{"type": "assistant", "uuid": "la1", "sessionId": "s-live", "timestamp": freshT.Add(1 * time.Second).Format(time.RFC3339), "message": map[string]any{"id": "lm1", "role": "assistant", "model": "claude-sonnet-4-6", "content": []any{map[string]any{"type": "text", "text": "eof live"}, map[string]any{"type": "tool_use", "id": "tu-live", "name": "Bash", "input": map[string]any{"command": "ls"}}}, "stop_reason": "tool_use"}}),
	}, freshT.Add(1*time.Second))

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	prov := claude.NewAt(root, st)
	sched := scan.NewScheduler(st, []scan.Provider{prov}, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	r, err := query.Open(ctx, st, query.SourceReaders([]scan.Provider{prov}), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	staleMsgs, err := r.ListMessages(ctx, "claude:s-stale", query.MessageOptions{Limit: 10})
	if err != nil || len(staleMsgs.Items) != 4 {
		t.Fatalf("ListMessages(s-stale) = %d err=%v, want 4", len(staleMsgs.Items), err)
	}
	if staleMsgs.Items[1].Status != "interrupted" || staleMsgs.Items[3].Status != "interrupted" {
		t.Fatalf("s-stale statuses = (%q, %q), want (interrupted, interrupted)", staleMsgs.Items[1].Status, staleMsgs.Items[3].Status)
	}
	if subs, err := r.ListSubmessages(ctx, "claude:s-stale", staleMsgs.Items[1].ID, query.PageOptions{Limit: 10}); err != nil || len(subs.Items) != 2 || subs.Items[1].Status != "interrupted" {
		t.Fatalf("s-stale mid submessages = %+v err=%v, want tool status=interrupted", subs.Items, err)
	}
	if subs, err := r.ListSubmessages(ctx, "claude:s-stale", staleMsgs.Items[3].ID, query.PageOptions{Limit: 10}); err != nil || len(subs.Items) != 2 || subs.Items[1].Status != "interrupted" {
		t.Fatalf("s-stale eof submessages = %+v err=%v, want tool status=interrupted", subs.Items, err)
	}

	liveMsgs, err := r.ListMessages(ctx, "claude:s-live", query.MessageOptions{Limit: 10})
	if err != nil || len(liveMsgs.Items) != 2 || liveMsgs.Items[1].Status != "running" {
		t.Fatalf("ListMessages(s-live) = %+v err=%v, want status=running", liveMsgs.Items, err)
	}
}
