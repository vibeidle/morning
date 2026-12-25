package scan_test

import (
	"bytes"
	"context"
	"database/sql"
	stderrors "errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
)

func TestStreamReaderTolerant64MiBAndHalfLineAndRewrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")

	imgPayload := strings.Repeat("A", 21<<20)
	line1 := `{"id":"u1","img":"` + imgPayload + `"}` + "\n"
	oversized := `{"id":"huge","data":"` + strings.Repeat("B", 65<<20) + `"}` + "\n"
	badJSON := "{not valid json\n"
	line4 := `{"id":"u4","text":"ok"}` + "\n"
	half := `{"id":"u5","text":"part`

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{line1, oversized, badJSON, line4, half} {
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	sr := scan.NewStreamReader()
	defer sr.Close()

	var lines []scan.JSONLLine
	res, err := sr.ReadStream(context.Background(), path, scan.JSONLState{}, 0, func(l scan.JSONLLine) error {
		l.Value = bytes.Clone(l.Value)
		lines = append(lines, l)
		return nil
	})
	if err != nil {
		t.Fatalf("ReadStream: %v", err)
	}
	if res.LineCount != 2 {
		t.Fatalf("LineCount = %d, want 2", res.LineCount)
	}
	if res.SkippedRecords != 2 {
		t.Fatalf("SkippedRecords = %d, want 2", res.SkippedRecords)
	}
	if len(lines) != 4 {
		t.Fatalf("delivered lines = %d, want 4", len(lines))
	}
	if lines[0].Skipped || lines[0].Ordinal != 1 || len(lines[0].Value) < 21<<20 {
		t.Fatalf("line 1 unexpected: skipped=%v ord=%d len=%d", lines[0].Skipped, lines[0].Ordinal, len(lines[0].Value))
	}
	if !lines[1].Skipped || lines[1].SkipReason != "record_too_large" || lines[1].Ordinal != 2 {
		t.Fatalf("line 2 unexpected: %+v", lines[1])
	}
	if !lines[2].Skipped || lines[2].SkipReason != "invalid_json" || lines[2].Ordinal != 3 {
		t.Fatalf("line 3 unexpected: %+v", lines[2])
	}
	if lines[3].Skipped || lines[3].Ordinal != 4 || string(lines[3].Value) != `{"id":"u4","text":"ok"}` {
		t.Fatalf("line 4 unexpected: %+v", lines[3])
	}
	wantOffset := int64(len(line1) + len(oversized) + len(badJSON) + len(line4))
	if res.Next.Offset != wantOffset {
		t.Fatalf("accepted_offset = %d, want %d (trailing half-line must not advance)", res.Next.Offset, wantOffset)
	}

	af, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := af.WriteString(`ial"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = af.Close()

	var tail []scan.JSONLLine
	res2, err := sr.ReadStream(context.Background(), path, res.Next, res.Ordinal, func(l scan.JSONLLine) error {
		l.Value = bytes.Clone(l.Value)
		tail = append(tail, l)
		return nil
	})
	if err != nil {
		t.Fatalf("ReadStream tail: %v", err)
	}
	if res2.Rewritten {
		t.Fatal("pure tail append unexpectedly flagged Rewritten")
	}
	if len(tail) != 1 || tail[0].Ordinal != 5 || string(tail[0].Value) != `{"id":"u5","text":"partial"}` {
		t.Fatalf("tail unexpected: %+v", tail)
	}
}

func TestStreamReaderZstdAppendAndRewrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl.zst")

	writeZst := func(content string) {
		t.Helper()
		enc, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer enc.Close()
		if err := os.WriteFile(path, enc.EncodeAll([]byte(content), nil), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	l1 := `{"n":1}` + "\n"
	l2 := `{"n":2}` + "\n"
	writeZst(l1)

	sr := scan.NewStreamReader()
	defer sr.Close()

	var got []string
	res1, err := sr.ReadStream(context.Background(), path, scan.JSONLState{}, 0, func(l scan.JSONLLine) error {
		got = append(got, string(l.Value))
		return nil
	})
	if err != nil || len(got) != 1 || got[0] != `{"n":1}` {
		t.Fatalf("zst pass 1: err=%v got=%v", err, got)
	}

	writeZst(l1 + l2)
	got = nil
	res2, err := sr.ReadStream(context.Background(), path, res1.Next, res1.Ordinal, func(l scan.JSONLLine) error {
		got = append(got, string(l.Value))
		return nil
	})
	if err != nil || res2.Rewritten || len(got) != 1 || got[0] != `{"n":2}` {
		t.Fatalf("zst pass 2: err=%v rewritten=%v got=%v", err, res2.Rewritten, got)
	}

	writeZst(`{"n":99}` + "\n" + l2)
	got = nil
	res3, err := sr.ReadStream(context.Background(), path, res2.Next, res2.Ordinal, func(l scan.JSONLLine) error {
		got = append(got, string(l.Value))
		return nil
	})
	if err != nil || !res3.Rewritten || len(got) != 2 || got[0] != `{"n":99}` {
		t.Fatalf("zst pass 3: err=%v rewritten=%v got=%v", err, res3.Rewritten, got)
	}
}

func TestOpenRegularFileRejectsFIFO(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "pipe.jsonl")
	if !testutil.Mkfifo(t, fifo, 0o600) {
		return
	}
	if f, err := scan.OpenRegularFile(fifo); err == nil {
		_ = f.Close()
		t.Fatal("OpenRegularFile unexpectedly opened a FIFO")
	}
}

func TestWatcherQuietDirLstatAndHotSetAndSymlinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	quietDir := filepath.Join(root, "quiet")
	blockedDir := filepath.Join(root, "blocked")
	if err := os.MkdirAll(quietDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(blockedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(quietDir, "old.jsonl")
	if err := os.WriteFile(oldFile, []byte(`{"v":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(oldFile, oldTime, oldTime)
	_ = os.Chtimes(quietDir, oldTime, oldTime)

	if err := os.Chmod(blockedDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blockedDir, 0o755) })

	_ = os.Symlink(root, filepath.Join(quietDir, "loop"))

	rootLink := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Fatal(err)
	}

	w := scan.NewWatcher(func() []string { return []string{rootLink} }, time.Now)
	w.Sync()

	af, err := os.OpenFile(oldFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = af.WriteString(`{"v":2}` + "\n")
	_ = af.Close()
	_ = os.Chtimes(quietDir, oldTime, oldTime)

	changed, dirty := w.Sync()
	if !changed || len(dirty) == 0 {
		t.Fatalf("Sync missed append to quiet-dir old file (M12): changed=%v dirty=%v", changed, dirty)
	}

	time.Sleep(15 * time.Millisecond)
	af, err = os.OpenFile(oldFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = af.WriteString(`{"v":3}` + "\n")
	_ = af.Close()

	mode, hotDirty := w.PollHot()
	if mode != scan.ModeActive || len(hotDirty) != 1 {
		t.Fatalf("PollHot got mode=%v dirty=%v, want ModeActive with 1 file", mode, hotDirty)
	}
}

func TestByteLRUEviction(t *testing.T) {
	t.Parallel()
	lru := scan.NewByteLRU[string, int](100)
	lru.Put("a", 1, 40)
	lru.Put("b", 2, 40)
	if v, ok := lru.Get("a"); !ok || v != 1 {
		t.Fatalf("Get(a) = %d, %v", v, ok)
	}
	lru.Put("c", 3, 40)
	if _, ok := lru.Get("b"); ok {
		t.Fatal("expected b to be evicted")
	}
	if _, ok := lru.Get("a"); !ok {
		t.Fatal("expected a to remain")
	}
	if lru.UsedBytes() != 80 {
		t.Fatalf("UsedBytes = %d, want 80", lru.UsedBytes())
	}
}

type fakeTicker struct{ ch chan time.Time }

func (t *fakeTicker) C() <-chan time.Time { return t.ch }
func (t *fakeTicker) Stop()               {}

type fakeClock struct {
	now         time.Time
	activeCh    chan time.Time
	discoveryCh chan time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) NewTicker(d time.Duration) scan.Ticker {
	if d == scan.ActiveInterval {
		return &fakeTicker{ch: c.activeCh}
	}
	return &fakeTicker{ch: c.discoveryCh}
}

type stubRecoveryProvider struct {
	root string
	file string
}

func (p *stubRecoveryProvider) Agent() string        { return "claude" }
func (p *stubRecoveryProvider) Root() string         { return p.root }
func (p *stubRecoveryProvider) WatchPaths() []string { return []string{p.root} }
func (p *stubRecoveryProvider) EvictGroup(string)    {}
func (p *stubRecoveryProvider) ResolveFiles(context.Context, []string) ([]scan.Group, error) {
	return nil, nil
}
func (p *stubRecoveryProvider) ResolveOwner(context.Context, string) (scan.Group, bool, error) {
	return scan.Group{}, false, nil
}
func (p *stubRecoveryProvider) DiscoverPlaceholder(context.Context, scan.Group) *store.SessionPlaceholder {
	return nil
}
func (p *stubRecoveryProvider) Discover(context.Context) (scan.DiscoveryResult, error) {
	info, err := os.Stat(p.file)
	if err != nil {
		return scan.DiscoveryResult{}, err
	}
	return scan.DiscoveryResult{
		Groups: []scan.Group{{
			Key: p.file, OwnerID: "claude:s1", ModTime: info.ModTime(), Files: []string{p.file},
		}},
	}, nil
}
func (p *stubRecoveryProvider) ParseGroup(_ context.Context, g scan.Group, _ *scan.ParseContext) (scan.ParseResult, error) {
	now := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	return scan.ParseResult{
		OwnerID: g.OwnerID,
		Write: &store.SessionWrite{
			OwnerID:         g.OwnerID,
			NativeID:        "s1",
			IndexingState:   "indexed",
			LastMessageTime: now,
			Payload:         []byte(`{"agent":"claude","title":"Recovered"}`),
			SourceRefs:      []store.SourceRef{{FileID: "s1", Generation: 1, Role: "session"}},
			Sources: []store.SourceFile{{
				LogicalID: "s1", Path: p.file, Format: "jsonl", NativeID: "s1", Generation: 1,
			}},
			Messages: []store.MessageWrite{{
				ID: "m1", SenderID: "user:t@h", SenderName: "t@h", IsSelf: true,
				Type: "text", TextBytes: 5, Media: []byte("[]"), Subsessions: []byte("[]"),
			}},
		},
	}, nil
}

// TestSchedulerRecoversFromInitialFailureToReady verifies that if the initial cold scan fails
// (leaving Status == StateFailed), a subsequent successful sweep transitions Status cleanly to StateReady
// with updated progress and indexed rows.
func TestSchedulerRecoversFromInitialFailureToReady(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	root := t.TempDir()
	srcFile := filepath.Join(root, "s1.jsonl")
	if err := os.WriteFile(srcFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	st, err := store.Open(ctx, home, "t@h", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	faultDB, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer faultDB.Close()
	if _, err := faultDB.ExecContext(ctx, `PRAGMA busy_timeout = 5000`); err != nil {
		t.Fatal(err)
	}
	if _, err := faultDB.ExecContext(ctx, `CREATE TRIGGER gate_fail BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT,'transient'); END`); err != nil {
		t.Fatal(err)
	}

	clk := &fakeClock{
		now:         time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		activeCh:    make(chan time.Time, 8),
		discoveryCh: make(chan time.Time, 8),
	}
	sched := scan.NewScheduler(st, []scan.Provider{&stubRecoveryProvider{root: root, file: srcFile}}, nil, nil, clk, zerolog.Nop())

	done := make(chan struct{})
	go func() {
		defer close(done)
		sched.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	waitFor := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		state, detail := sched.Status()
		t.Fatalf("timed out waiting for %s (state=%q detail=%q prog=%+v)", desc, state, detail, sched.Progress())
	}

	waitFor("initial failed state", func() bool {
		state, _ := sched.Status()
		return state == scan.StateFailed
	})

	if _, err := faultDB.ExecContext(ctx, `DROP TRIGGER gate_fail`); err != nil {
		t.Fatal(err)
	}
	clk.activeCh <- clk.now.Add(scan.ActiveInterval)
	clk.discoveryCh <- clk.now.Add(scan.DiscoveryInterval)

	waitFor("recovery to StateReady", func() bool {
		state, detail := sched.Status()
		prog := sched.Progress()
		return state == scan.StateReady && detail == "" && prog.Indexed == 1 && prog.Discovered == 1 && st.OwnerIndexed(ctx, "claude:s1")
	})
}

type trackingClock struct {
	mu      sync.Mutex
	tickers map[time.Duration]*fakeTicker
}

func newTrackingClock() *trackingClock {
	return &trackingClock{tickers: make(map[time.Duration]*fakeTicker)}
}

func (c *trackingClock) Now() time.Time { return time.Now() }

func (c *trackingClock) NewTicker(d time.Duration) scan.Ticker {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTicker{ch: make(chan time.Time, 4)}
	c.tickers[d] = t
	return t
}

func (c *trackingClock) ticker(d time.Duration) *fakeTicker {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tickers[d]
}

type countingProvider struct {
	stubRecoveryProvider
	discoverCalls atomic.Int32
}

func (p *countingProvider) Discover(ctx context.Context) (scan.DiscoveryResult, error) {
	p.discoverCalls.Add(1)
	return p.stubRecoveryProvider.Discover(ctx)
}

func TestSchedulerSlowPollOnlyAndStoppedSourceGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	srcFile := filepath.Join(root, "s1.jsonl")
	if err := os.WriteFile(srcFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	st, err := store.Open(ctx, home, "t@h", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	prov := &countingProvider{root: root, file: srcFile}
	clock := newTrackingClock()
	scheduler := scan.NewScheduler(st, []scan.Provider{prov}, nil, nil, clock, zerolog.Nop())

	if err := scheduler.Poll(ctx, scan.ModeActive); err != nil {
		t.Fatalf("initial poll: %v", err)
	}
	if prov.discoverCalls.Load() != 1 {
		t.Fatalf("discover calls = %d, want 1", prov.discoverCalls.Load())
	}

	var gateBlocked atomic.Bool
	gateBlocked.Store(true)
	gateErr := stderrors.New("wsl stopped")
	scheduler.SetSourceGate(func(context.Context) error {
		if gateBlocked.Load() {
			return gateErr
		}
		return nil
	})
	scheduler.SetSlowPollOnly(true)

	if err := scheduler.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("gated poll error = %v, want nil skip", err)
	}
	if prov.discoverCalls.Load() != 1 {
		t.Fatalf("discover calls after gated poll = %d, want 1", prov.discoverCalls.Load())
	}
	if state, _ := scheduler.Status(); state != scan.StateReady {
		t.Fatalf("status after gated poll = %s, want ready", state)
	}

	if err := scheduler.Refresh(ctx, "claude"); !stderrors.Is(err, gateErr) {
		t.Fatalf("gated Refresh error = %v, want gateErr", err)
	}
	if err := scheduler.RefreshSession(ctx, "claude", "claude:s1"); !stderrors.Is(err, gateErr) {
		t.Fatalf("gated RefreshSession error = %v, want gateErr", err)
	}
	if prov.discoverCalls.Load() != 1 {
		t.Fatalf("discover calls after gated refresh = %d, want 1", prov.discoverCalls.Load())
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scheduler.Run(runCtx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for clock.ticker(scan.DiscoveryInterval) == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if clock.ticker(scan.ActiveInterval) != nil {
		cancel()
		<-done
		t.Fatal("SlowPollOnly created ActiveInterval ticker")
	}
	disc := clock.ticker(scan.DiscoveryInterval)
	if disc == nil {
		cancel()
		<-done
		t.Fatal("SlowPollOnly did not create DiscoveryInterval ticker")
	}

	disc.ch <- time.Now()
	time.Sleep(25 * time.Millisecond)
	if prov.discoverCalls.Load() != 1 {
		cancel()
		<-done
		t.Fatalf("discover calls while gate closed = %d, want 1", prov.discoverCalls.Load())
	}

	gateBlocked.Store(false)
	disc.ch <- time.Now()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if prov.discoverCalls.Load() >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if prov.discoverCalls.Load() < 2 {
		t.Fatalf("discover calls after gate opened = %d, want >= 2", prov.discoverCalls.Load())
	}
}

type multiSessionStubProvider struct {
	mu       sync.Mutex
	root     string
	sessions map[string]time.Time
	indexed  map[string]bool
}

func (p *multiSessionStubProvider) Agent() string        { return "agy" }
func (p *multiSessionStubProvider) WatchPaths() []string { return []string{p.root} }
func (p *multiSessionStubProvider) EvictGroup(string)    {}

func (p *multiSessionStubProvider) Discover(context.Context) (scan.DiscoveryResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var groups []scan.Group
	for id, ts := range p.sessions {
		groups = append(groups, scan.Group{
			Key: id, OwnerID: "agy:" + id, ModTime: ts, Files: []string{filepath.Join(p.root, id+".jsonl")},
		})
	}
	return scan.DiscoveryResult{Groups: groups}, nil
}

func (p *multiSessionStubProvider) DiscoverPlaceholder(_ context.Context, g scan.Group) *store.SessionPlaceholder {
	return &store.SessionPlaceholder{ID: g.OwnerID, NativeID: g.Key, LastMessageTime: g.ModTime, Payload: []byte(`{}`)}
}

func (p *multiSessionStubProvider) ResolveFiles(_ context.Context, paths []string) ([]scan.Group, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []scan.Group
	for _, path := range paths {
		id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if ts, ok := p.sessions[id]; ok {
			out = append(out, scan.Group{Key: id, OwnerID: "agy:" + id, ModTime: ts, Files: []string{path}})
		}
	}
	return out, nil
}

func (p *multiSessionStubProvider) ResolveOwner(_ context.Context, ownerID string) (scan.Group, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := strings.TrimPrefix(ownerID, "agy:")
	ts, ok := p.sessions[id]
	if !ok {
		return scan.Group{}, false, nil
	}
	return scan.Group{Key: id, OwnerID: ownerID, ModTime: ts, Files: []string{filepath.Join(p.root, id+".jsonl")}}, true, nil
}

func (p *multiSessionStubProvider) ParseGroup(_ context.Context, g scan.Group, pctx *scan.ParseContext) (scan.ParseResult, error) {
	p.mu.Lock()
	already := p.indexed[g.Key]
	if !already || (pctx != nil && pctx.Force) {
		p.indexed[g.Key] = true
	}
	p.mu.Unlock()
	if already && (pctx == nil || !pctx.Force) {
		return scan.ParseResult{OwnerID: g.OwnerID, Unchanged: true}, nil
	}
	return scan.ParseResult{
		OwnerID: g.OwnerID,
		Write: &store.SessionWrite{
			OwnerID:         g.OwnerID,
			NativeID:        g.Key,
			IndexingState:   "indexed",
			LastMessageTime: g.ModTime,
			Payload:         []byte(`{"agent":"agy"}`),
			Messages: []store.MessageWrite{{
				ID: "m1", SenderID: "user:tester@host", SenderName: "tester@host", IsSelf: true,
				Type: "text", TextBytes: 2, ContentVersion: [8]byte{1}, Media: []byte("[]"), Subsessions: []byte("[]"),
			}},
			Sources: []store.SourceFile{{
				LogicalID: g.Key, Path: g.Files[0], Format: "jsonl", NativeID: g.Key, Generation: 1,
			}},
		},
	}, nil
}

func TestOldestIndexedAtPreservedAcrossSweepsAndHotUpdates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	tOld := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	tMid := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 12, 24, 2, 49, 39, 0, time.UTC)

	prov := &multiSessionStubProvider{
		root: root,
		sessions: map[string]time.Time{
			"s-old": tOld,
			"s-mid": tMid,
		},
		indexed: make(map[string]bool),
	}
	sched := scan.NewScheduler(st, []scan.Provider{prov}, nil, nil, scan.RealClock{}, zerolog.Nop())

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	if got := sched.Progress().OldestIndexedAt; !got.Equal(tOld) {
		t.Fatalf("initial OldestIndexedAt = %v, want %v", got, tOld)
	}

	prov.mu.Lock()
	prov.sessions["s-new"] = tNew
	prov.mu.Unlock()
	if err := sched.PollHotFiles(ctx, "agy", []string{filepath.Join(root, "s-new.jsonl")}); err != nil {
		t.Fatalf("PollHotFiles(s-new): %v", err)
	}
	if got := sched.Progress().OldestIndexedAt; !got.Equal(tOld) {
		t.Fatalf("after hot update OldestIndexedAt = %v, want %v", got, tOld)
	}

	prov.mu.Lock()
	prov.sessions["s-newer"] = tNew.Add(time.Minute)
	prov.mu.Unlock()
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("second Poll: %v", err)
	}
	if got := sched.Progress().OldestIndexedAt; !got.Equal(tOld) {
		t.Fatalf("after second sweep OldestIndexedAt = %v, want %v", got, tOld)
	}

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("all-unchanged Poll: %v", err)
	}
	if got := sched.Progress().OldestIndexedAt; !got.Equal(tOld) {
		t.Fatalf("after all-unchanged sweep OldestIndexedAt = %v, want %v", got, tOld)
	}

	prov.mu.Lock()
	delete(prov.sessions, "s-old")
	prov.mu.Unlock()
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll after deleting oldest: %v", err)
	}
	if got := sched.Progress().OldestIndexedAt; !got.Equal(tMid) {
		t.Fatalf("after deleting oldest OldestIndexedAt = %v, want %v", got, tMid)
	}
}
