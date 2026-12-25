package query

import (
	"context"
	json "encoding/json/v2"
	stderrors "errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type countingSourceReader struct {
	inner     SourceReader
	readCalls atomic.Int32
}

func (c *countingSourceReader) Messages(ctx context.Context, rows []store.MessageRow, decoded []store.MessageRefs) ([]channelmodel.Message, error) {
	c.readCalls.Add(1)
	return c.inner.Messages(ctx, rows, decoded)
}

func (c *countingSourceReader) Submessages(ctx context.Context, blocks []store.BlockRef) ([]channelmodel.Submessage, error) {
	c.readCalls.Add(1)
	return c.inner.Submessages(ctx, blocks)
}

type recordedEvent struct {
	source  string
	ownerID string
	kind    store.EventKind
}

type recordingPublisher struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (p *recordingPublisher) Publish(_ context.Context, source, ownerID string, kind store.EventKind, _ []byte) error {
	p.mu.Lock()
	p.events = append(p.events, recordedEvent{source: source, ownerID: ownerID, kind: kind})
	p.mu.Unlock()
	return nil
}

func (p *recordingPublisher) createdCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, ev := range p.events {
		if ev.kind == store.EventCreated {
			count++
		}
	}
	return count
}

func writeTestJSONL(t *testing.T, path string, lines []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendTestJSONL(t *testing.T, path string, line map[string]any) {
	t.Helper()
	raw, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

type wslSourceFixture struct {
	root    string
	home    string
	srcPath string
	ownerID string
	store   *store.Store
	sched   *scan.Scheduler
	reader  *Reader
	counter *countingSourceReader
}

func newWSLSourceFixture(t *testing.T) *wslSourceFixture {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	home := t.TempDir()
	srcPath := filepath.Join(root, "projects", "-wsl-repo", "root.jsonl")
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	writeTestJSONL(t, srcPath, []map[string]any{
		{
			"type": "user", "uuid": "input", "sessionId": "root", "cwd": "/home/alice/repo",
			"timestamp": t0.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "original WSL question"},
		},
		{
			"type": "assistant", "uuid": "turn-1", "sessionId": "root",
			"timestamp": t0.Add(time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-6",
				"content": []any{
					map[string]any{"type": "text", "text": "original WSL answer"},
				},
				"stop_reason": "end_turn",
			},
		},
	})

	st, err := store.Open(ctx, home, "alice@Debian.host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	prov := claude.NewAt(root, st)
	providers := []scan.Provider{prov}
	sink := provider.NewSink(st, zerolog.Nop(), nil, nil, nil)
	sched := scan.NewScheduler(st, providers, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}

	readers := SourceReaders(providers)
	counter := &countingSourceReader{inner: readers["claude"]}
	readers["claude"] = counter

	reader, err := Open(ctx, st, readers, sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })

	return &wslSourceFixture{
		root:    root,
		home:    home,
		srcPath: srcPath,
		ownerID: "claude:root",
		store:   st,
		sched:   sched,
		reader:  reader,
		counter: counter,
	}
}

func countIndexedSessions(t *testing.T, r *Reader, ownerID string) int {
	t.Helper()
	var count int
	if err := r.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sessions WHERE id = ?`, ownerID).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return count
}

func TestStoppedSourceGateReturnsUnavailableWithoutTouchingSources(t *testing.T) {
	t.Parallel()
	f := newWSLSourceFixture(t)
	var refreshCalls atomic.Int32
	f.reader.refresh = func(context.Context, string, string) error {
		refreshCalls.Add(1)
		return nil
	}
	f.reader.SetSourceGate(func(context.Context) error {
		return errors.ErrUnavailable.New("WSL distribution Debian is not running")
	})

	assertGateErr := func(op string, err error) {
		t.Helper()
		if !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("%s error = %v, want ErrUnavailable", op, err)
		}
		report := errors.Describe(err)
		if report == nil || !strings.Contains(report.Text(), "WSL distribution Debian is not running") {
			t.Fatalf("%s error text = %+v, want distro name preserved", op, report)
		}
	}

	_, err := f.reader.GetMessage(t.Context(), f.ownerID, "input")
	assertGateErr("GetMessage", err)
	_, err = f.reader.GetSession(t.Context(), f.ownerID)
	assertGateErr("GetSession", err)
	_, err = f.reader.ListMessages(t.Context(), f.ownerID, MessageOptions{Limit: 10})
	assertGateErr("ListMessages", err)
	_, err = f.reader.ListSubmessages(t.Context(), f.ownerID, "turn-1", PageOptions{Limit: 10})
	assertGateErr("ListSubmessages", err)
	_, err = f.reader.SearchMessages(t.Context(), "", MessageOptions{Keyword: "original"})
	assertGateErr("SearchMessages cross-session", err)

	if f.counter.readCalls.Load() != 0 {
		t.Fatalf("source body reader called %d times while source gate stopped, want 0", f.counter.readCalls.Load())
	}
	if refreshCalls.Load() != 0 {
		t.Fatalf("refresh called %d times while source gate stopped, want 0", refreshCalls.Load())
	}
	if count := countIndexedSessions(t, f.reader, f.ownerID); count != 1 {
		t.Fatalf("indexed session deleted while source gate stopped: count=%d", count)
	}
}

func TestMidGateUNCRaceReturnsUnavailableWithoutRefresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "ERROR_BAD_NETPATH_53",
			err:  &os.PathError{Op: "stat", Path: `\\wsl.localhost\Debian\home\u\.claude\root.jsonl`, Err: stderrors.Join(os.ErrNotExist, syscall.Errno(53))},
		},
		{
			name: "ERROR_NETNAME_DELETED_64",
			err:  &os.PathError{Op: "stat", Path: `\\wsl.localhost\Debian\home\u\.claude\root.jsonl`, Err: syscall.Errno(64)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWSLSourceFixture(t)
			var refreshCalls atomic.Int32
			f.reader.refresh = func(context.Context, string, string) error {
				refreshCalls.Add(1)
				return nil
			}
			f.reader.SetSourceGate(func(context.Context) error { return nil })
			f.reader.stat = func(string) (os.FileInfo, error) {
				return nil, tc.err
			}
			f.reader.isUnavailableUNC = func(_ string, err error) bool {
				return stderrors.Is(err, tc.err)
			}

			if _, err := f.reader.GetMessage(t.Context(), f.ownerID, "input"); !errors.Is(err, errors.ErrUnavailable) {
				t.Fatalf("GetMessage during mid-gate UNC race = %v, want ErrUnavailable", err)
			}
			if refreshCalls.Load() != 0 {
				t.Fatalf("refresh called %d times during mid-gate UNC race, want 0", refreshCalls.Load())
			}
			if count := countIndexedSessions(t, f.reader, f.ownerID); count != 1 {
				t.Fatalf("indexed session deleted during mid-gate UNC race: count=%d", count)
			}
		})
	}
}

func TestMissingSourcesUNCUnavailableNeverDeletes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "ERROR_BAD_NETPATH_mapped_to_ErrNotExist",
			err:  &os.PathError{Op: "stat", Path: `\\wsl.localhost\Debian\home\u\.claude\root.jsonl`, Err: stderrors.Join(os.ErrNotExist, syscall.Errno(53))},
		},
		{
			name: "ERROR_NETNAME_DELETED",
			err:  &os.PathError{Op: "stat", Path: `\\wsl.localhost\Debian\home\u\.claude\root.jsonl`, Err: syscall.Errno(64)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWSLSourceFixture(t)
			uncPath := `\\wsl.localhost\Debian\home\u\.claude\root.jsonl`
			f.reader.stat = func(string) (os.FileInfo, error) {
				return nil, tc.err
			}
			f.reader.isUnavailableUNC = func(p string, err error) bool {
				return p == uncPath && stderrors.Is(err, tc.err)
			}
			missing, err := f.reader.missingSources(
				t.Context(),
				[]store.SourceFile{{Path: uncPath}},
				[]store.SourceRef{{FileID: "root"}},
			)
			if missing || !errors.Is(err, errors.ErrUnavailable) {
				t.Fatalf("missingSources() = (%v, %v), want (false, ErrUnavailable)", missing, err)
			}
		})
	}
}

// TestWSLLifecycleStopPreservesSessionsAndResumeWithoutDuplicateEvents proves the full Collector v2 WSL lifecycle:
// indexed while running -> WSL stops (Poll skips & preserves sessions, queries return ErrUnavailable)
// -> WSL resumes (sessions & messages readable again, 0 duplicate created events, new live appends emit once).
func TestWSLLifecycleStopPreservesSessionsAndResumeWithoutDuplicateEvents(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	home := t.TempDir()
	srcPath := filepath.Join(root, "projects", "-wsl-live", "sess-wsl.jsonl")
	onlineSince := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	writeTestJSONL(t, srcPath, []map[string]any{
		{
			"type": "user", "uuid": "u-hist", "sessionId": "sess-wsl", "cwd": "/home/alice/app",
			"timestamp": onlineSince.Add(-5 * time.Minute).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Historical WSL prompt"},
		},
	})

	st, err := store.Open(ctx, home, "alice@Debian.host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var running atomic.Bool
	running.Store(true)
	gate := func(context.Context) error {
		if !running.Load() {
			return errors.ErrUnavailable.New("WSL distribution Debian is not running")
		}
		return nil
	}

	pub := &recordingPublisher{}
	prov := claude.NewAt(root, st)
	providers := []scan.Provider{prov}
	sink := provider.NewSink(st, zerolog.Nop(), func() bool { return true }, func() time.Time { return onlineSince }, pub)
	sched := scan.NewScheduler(st, providers, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	sched.SetSourceGate(gate)
	sched.SetSlowPollOnly(true)

	reader, err := Open(ctx, st, SourceReaders(providers), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer reader.Close()
	reader.SetSourceGate(gate)

	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("initial Poll: %v", err)
	}
	if got := pub.createdCount(); got != 0 {
		t.Fatalf("initial cold build emitted %d created events, want 0", got)
	}
	ownerID := "claude:sess-wsl"

	appendTestJSONL(t, srcPath, map[string]any{
		"type": "user", "uuid": "u-live-1", "sessionId": "sess-wsl", "cwd": "/home/alice/app",
		"timestamp": onlineSince.Add(time.Minute).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Live WSL message 1"},
	})
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("live Poll 1: %v", err)
	}
	if got := pub.createdCount(); got != 1 {
		t.Fatalf("after live append 1: created events = %d, want 1", got)
	}
	if msg, err := reader.GetMessage(ctx, ownerID, "u-live-1"); err != nil || msg.Content != "Live WSL message 1" {
		t.Fatalf("GetMessage(u-live-1) = (%+v, %v)", msg, err)
	}

	running.Store(false)
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll while WSL stopped = %v, want nil skip", err)
	}
	if state, _ := sched.Status(); state != scan.StateReady {
		t.Fatalf("scheduler state while WSL stopped = %s, want ready", state)
	}
	sessions, err := reader.ListSessions(ctx, SessionOptions{Limit: 10})
	if err != nil || len(sessions.Items) != 1 || sessions.Items[0].ID != ownerID {
		t.Fatalf("ListSessions while WSL stopped = (%+v, %v), want 1 preserved session", sessions.Items, err)
	}
	if _, err := reader.GetSession(ctx, ownerID); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("GetSession while WSL stopped = %v, want ErrUnavailable", err)
	}
	if _, err := reader.ListMessages(ctx, ownerID, MessageOptions{Limit: 10}); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("ListMessages while WSL stopped = %v, want ErrUnavailable", err)
	}
	if _, err := reader.GetMessage(ctx, ownerID, "u-live-1"); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("GetMessage while WSL stopped = %v, want ErrUnavailable", err)
	}
	if _, err := reader.SearchMessages(ctx, "", MessageOptions{Keyword: "Live"}); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("SearchMessages while WSL stopped = %v, want ErrUnavailable", err)
	}
	if err := sched.Refresh(ctx, "claude"); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("Refresh while WSL stopped = %v, want ErrUnavailable", err)
	}
	if err := sched.RefreshSession(ctx, "claude", ownerID); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("RefreshSession while WSL stopped = %v, want ErrUnavailable", err)
	}
	if count := countIndexedSessions(t, reader, ownerID); count != 1 {
		t.Fatalf("session deleted while WSL stopped: count=%d", count)
	}

	running.Store(true)
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll after WSL resume: %v", err)
	}
	if got := pub.createdCount(); got != 1 {
		t.Fatalf("after WSL resume Poll: created events = %d, want 1 (0 duplicates)", got)
	}
	if sess, err := reader.GetSession(ctx, ownerID); err != nil || sess.ID != ownerID {
		t.Fatalf("GetSession after WSL resume = (%+v, %v)", sess, err)
	}
	msgs, err := reader.ListMessages(ctx, ownerID, MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("ListMessages after WSL resume = (%d, %v), want 2", len(msgs.Items), err)
	}

	appendTestJSONL(t, srcPath, map[string]any{
		"type": "user", "uuid": "u-live-2", "sessionId": "sess-wsl", "cwd": "/home/alice/app",
		"timestamp": onlineSince.Add(2 * time.Minute).Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "Live WSL message 2"},
	})
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("live Poll 2 after resume: %v", err)
	}
	if got := pub.createdCount(); got != 2 {
		t.Fatalf("after live append 2: created events = %d, want 2", got)
	}
	if msg, err := reader.GetMessage(ctx, ownerID, "u-live-2"); err != nil || msg.Content != "Live WSL message 2" {
		t.Fatalf("GetMessage(u-live-2) = (%+v, %v)", msg, err)
	}
}
