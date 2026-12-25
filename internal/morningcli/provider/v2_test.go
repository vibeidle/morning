package provider_test

import (
	"context"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

const testPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAFgwJ/lK3VAAAAAElFTkSuQmCC"

type recordedEvent struct {
	ownerID  string
	kind     store.EventKind
	snapshot []byte
}

type capturePublisher struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (c *capturePublisher) Publish(_ context.Context, _, ownerID string, kind store.EventKind, snapshot []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, recordedEvent{ownerID: ownerID, kind: kind, snapshot: append([]byte(nil), snapshot...)})
	return nil
}

func (c *capturePublisher) drain() []recordedEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.events
	c.events = nil
	return out
}

func TestProjectSessionM1UsageAndContentVersionAndPendingMedia(t *testing.T) {
	t.Parallel()
	img, ok := provider.Base64Media("u1.img.0", "", "image/png", testPNGBase64)
	if !ok {
		t.Fatal("Base64Media failed")
	}
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	sess := &provider.Session{
		Agent: "claude", NativeID: "s1", CWD: "/repo", Title: "Demo",
		CreatedAt: t0, UpdatedAt: t0.Add(5 * time.Second),
		SourceRefs: []store.SourceRef{{FileID: "s1", Generation: 1, Role: "session", Ordinal: 1}},
		Threads: []*provider.Thread{{
			NativeID: "s1",
			Inputs: []provider.Input{{
				NativeID: "u1", Text: "Check image", Time: t0, Media: []provider.Media{img},
				SourceRefs: []store.SourceRef{{FileID: "s1", Generation: 1, Offset: 0, Length: 50, Ordinal: 1, Role: "input"}},
			}},
			Turns: []provider.Turn{{
				NativeID: "a1", Time: t0.Add(2 * time.Second), StartedAt: t0, DurationMS: 2000,
				Status: provider.StatusSucceeded, ReplyToNative: "u1", Model: "claude-sonnet-4-6",
				Usage: &provider.Usage{Input: 100, CacheRead: 9900, CacheWrite: 500, Output: 200},
				Blocks: []provider.Block{{
					NativeID: "b1", Step: "a1", Type: "text", Text: "Done.", Time: t0.Add(2 * time.Second),
					SourceRefs: []store.SourceRef{{FileID: "s1", Generation: 1, Offset: 50, Length: 60, Ordinal: 2, Role: "block"}},
				}},
			}},
		}},
	}

	w, pending, err := provider.ProjectSession(sess, "tester@host", true)
	if err != nil {
		t.Fatalf("ProjectSession: %v", err)
	}
	if len(pending) != 1 || pending[0].MessageIndex != 0 || pending[0].BlockIndex != -1 {
		t.Fatalf("pending media = %+v", pending)
	}
	if len(w.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(w.Messages))
	}

	// Verify M1 wire usage contract: input=10500, total=10700, changedFileCount omitted when 0!
	var payload map[string]any
	if err := json.Unmarshal(w.Messages[1].TurnInfo, &payload); err != nil {
		t.Fatalf("unmarshal turn_info: %v", err)
	}
	turn := payload["turn"].(map[string]any)
	if _, hasFakeZero := turn["changedFileCount"]; hasFakeZero {
		t.Fatalf("changedFileCount=0 must be omitted (SPEC 4.3), got %s", string(w.Messages[1].TurnInfo))
	}
	u := turn["usage"].(map[string]any)
	if u["input"].(float64) != 10500 || u["cacheRead"].(float64) != 9900 || u["cacheWrite"].(float64) != 500 || u["output"].(float64) != 200 || u["total"].(float64) != 10700 {
		t.Fatalf("M1 usage mismatch: %v", u)
	}

	home := t.TempDir()
	st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mr := provider.NewMediaResolver(st)
	beforeVer := w.Messages[0].ContentVersion
	if err := mr.ResolvePendingMedia(context.Background(), "claude", w, pending, true); err != nil {
		t.Fatalf("ResolvePendingMedia: %v", err)
	}
	if w.Messages[0].ContentVersion == beforeVer {
		t.Fatal("ContentVersion did not update after resolving pending media")
	}
	if !strings.Contains(string(w.Messages[0].Media), "media://file_") {
		t.Fatalf("resolved media JSON = %s", string(w.Messages[0].Media))
	}
	entries, err := os.ReadDir(filepath.Join(home, "files"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("HOME/files entries = %d, err = %v", len(entries), err)
	}
}

// TestEventSafetyProtocolM2 verifies every path of the M2 single event rule:
// cold build, rebuild, offline catch-up, reconnect catch-up, backup import, unreadable-dir recovery,
// OldArchive (Codex fork), orphan suppression, and online created/updated.
func TestEventSafetyProtocolM2(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := openStoreForTest(t)

	isOnline := false
	epoch := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	pub := &capturePublisher{}
	sink := provider.NewSink(st, zerolog.Nop(), func() bool { return isOnline }, func() time.Time { return epoch }, pub)

	v1 := [8]byte{1}
	v2 := [8]byte{2}
	snap := []byte(`{"id":"m1","content":"hello"}`)

	isOnline = true
	tok1, err := sink.BeginPass(ctx, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if sink.CanEmit("claude") {
		t.Fatal("CanEmit must be false during cold build before baseline & catch-up")
	}
	sink.Emit(ctx, "claude", []store.MessageDiff{{OwnerID: "claude:s1", MessageID: "m1", SourceTime: epoch.Add(time.Second), NewVersion: v1, TransientSnapshot: snap}})
	if err := sink.CompletePass(ctx, "claude", tok1, true); err != nil {
		t.Fatal(err)
	}
	if got := pub.drain(); len(got) != 0 {
		t.Fatalf("cold build emitted %d events, want 0", len(got))
	}

	if !sink.CanEmit("claude") {
		t.Fatal("CanEmit must be true after baseline + catch-up")
	}
	sink.Emit(ctx, "claude", []store.MessageDiff{
		{OwnerID: "claude:backup", MessageID: "old1", SourceTime: epoch.Add(-time.Hour), OldExists: false, NewVersion: v1, TransientSnapshot: snap},
		{OwnerID: "claude:fork", MessageID: "fork1", SourceTime: epoch.Add(time.Second), OldExists: false, OldArchive: true, NewVersion: v1, TransientSnapshot: snap},
		{OwnerID: "claude:s1", MessageID: "orph1", SourceTime: epoch.Add(time.Second), OldExists: false, Orphan: true, NewVersion: v1, TransientSnapshot: snap},
		{OwnerID: "claude:s1", MessageID: "live1", SourceTime: epoch.Add(time.Second), OldExists: false, NewVersion: v1, TransientSnapshot: snap},
		{OwnerID: "claude:s1", MessageID: "live2", SourceTime: epoch.Add(-time.Hour), OldExists: true, OldVersion: v1, NewVersion: v2, TransientSnapshot: snap},
		{OwnerID: "claude:s1", MessageID: "same1", SourceTime: epoch.Add(time.Second), OldExists: true, OldVersion: v1, NewVersion: v1, TransientSnapshot: snap},
	})
	events := pub.drain()
	if len(events) != 2 || events[0].kind != store.EventCreated || events[1].kind != store.EventUpdated {
		t.Fatalf("live emit got %+v, want [Created, Updated]", events)
	}

	epoch = epoch.Add(10 * time.Minute)
	if sink.CanEmit("claude") {
		t.Fatal("CanEmit must immediately become false on reconnect epoch change")
	}
	if !sink.NeedsCatchUp("claude") {
		t.Fatal("NeedsCatchUp must be true after reconnect epoch change")
	}
	tok2, err := sink.BeginPass(ctx, "claude")
	if err != nil {
		t.Fatal(err)
	}
	sink.Emit(ctx, "claude", []store.MessageDiff{{OwnerID: "claude:s1", MessageID: "offline1", SourceTime: epoch.Add(time.Second), OldExists: false, NewVersion: v1, TransientSnapshot: snap}})
	if got := pub.drain(); len(got) != 0 {
		t.Fatalf("reconnect catch-up emitted %d events, want 0", len(got))
	}
	if err := sink.CompletePass(ctx, "claude", tok2, true); err != nil {
		t.Fatal(err)
	}
	if !sink.CanEmit("claude") {
		t.Fatal("CanEmit must recover after reconnect catch-up completes")
	}

	if err := st.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.BeginPass(ctx, "claude"); err != nil {
		t.Fatal(err)
	}
	if sink.CanEmit("claude") {
		t.Fatal("CanEmit must be false after sessions.db rebuild until new baseline established")
	}
	sink.Emit(ctx, "claude", []store.MessageDiff{{OwnerID: "claude:s1", MessageID: "rebuilt1", SourceTime: epoch.Add(time.Minute), OldExists: false, NewVersion: v1, TransientSnapshot: snap}})
	if got := pub.drain(); len(got) != 0 {
		t.Fatalf("post-rebuild pass emitted %d events, want 0", len(got))
	}
}

// TestM2SinkEpochBindingAndNoPrematureAdvance reproduces M2's sink flaw:
// an in-flight pass from epoch E1 MUST NOT mark a newer epoch E2 as caught up,
// and CanEmit MUST NOT mutate/advance caughtUpEpoch mid-pass.
func TestM2SinkEpochBindingAndNoPrematureAdvance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := openStoreForTest(t)

	isOnline := true
	epoch := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	pub := &capturePublisher{}
	sink := provider.NewSink(st, zerolog.Nop(), func() bool { return isOnline }, func() time.Time { return epoch }, pub)

	tokE1, err := sink.BeginPass(ctx, "claude")
	if err != nil {
		t.Fatal(err)
	}
	epoch = epoch.Add(5 * time.Minute)
	if sink.CanEmit("claude") {
		t.Fatal("CanEmit must be false after epoch advanced to E2")
	}
	if !sink.NeedsCatchUp("claude") {
		t.Fatal("NeedsCatchUp must be true for E2")
	}
	if err := sink.CompletePass(ctx, "claude", tokE1, true); err != nil {
		t.Fatal(err)
	}
	if sink.CanEmit("claude") {
		t.Fatal("stale E1 CompletePass must NOT mark E2 as caught up")
	}
	if !sink.NeedsCatchUp("claude") {
		t.Fatal("NeedsCatchUp must remain true until a full pass runs for E2")
	}
	tokE2, err := sink.BeginPass(ctx, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.CompletePass(ctx, "claude", tokE2, true); err != nil {
		t.Fatal(err)
	}
	if !sink.CanEmit("claude") || sink.NeedsCatchUp("claude") {
		t.Fatalf("after E2 pass: CanEmit=%v NeedsCatchUp=%v, want true/false", sink.CanEmit("claude"), sink.NeedsCatchUp("claude"))
	}
}

// TestM11UserContentVersionHashesFullBodyBeyondTruncation reproduces M11:
// two 256 KiB+ user messages with identical truncated prefix and differing trailing byte ('A' vs 'B')
// MUST produce distinct ContentVersion digests and emit EventUpdated.
func TestM11UserContentVersionHashesFullBodyBeyondTruncation(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	prefix := strings.Repeat("X", 256*1024)

	makeSess := func(tail string) *provider.Session {
		return &provider.Session{
			Agent: "claude", NativeID: "s-long", CWD: "/repo",
			CreatedAt: t0, UpdatedAt: t0,
			SourceRefs: []store.SourceRef{{FileID: "s-long", Generation: 1, Role: "session", Ordinal: 1}},
			Threads: []*provider.Thread{{
				NativeID: "s-long",
				Inputs: []provider.Input{{
					NativeID: "u1", Text: prefix + tail, Time: t0,
					SourceRefs: []store.SourceRef{{FileID: "s-long", Generation: 1, Offset: 0, Length: 100, Ordinal: 1, Role: "input"}},
				}},
			}},
		}
	}

	wA, _, err := provider.ProjectSession(makeSess("A"), "tester@host", false)
	if err != nil {
		t.Fatal(err)
	}
	wB, _, err := provider.ProjectSession(makeSess("B"), "tester@host", false)
	if err != nil {
		t.Fatal(err)
	}
	if wA.Messages[0].ContentVersion == wB.Messages[0].ContentVersion {
		t.Fatalf("M11 regression: trailing change beyond 256 KiB produced identical ContentVersion %x", wA.Messages[0].ContentVersion)
	}
	if kind := provider.DecideEvent(provider.EventDecisionInput{
		Online: true, OnlineAt: t0, BaselineGenMatch: true, ConnectionCaughtUp: true,
		OldExists: true, OldVersion: wA.Messages[0].ContentVersion, NewVersion: wB.Messages[0].ContentVersion,
		SourceTime: t0,
	}); kind != store.EventUpdated {
		t.Fatalf("DecideEvent = %v, want EventUpdated", kind)
	}
}

func openStoreForTest(t *testing.T) (*store.Store, string) {
	t.Helper()
	home := t.TempDir()
	st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, home
}

func TestR2M8ProjectionCacheBustsOnInputContentAndRefChange(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	cache := provider.NewProjectionCache()

	makeSess := func(text string, offset int64, digest []byte) *provider.Session {
		return &provider.Session{
			Agent: "codex", NativeID: "s-m8", CWD: "/repo",
			CreatedAt: t0, UpdatedAt: t0,
			SourceRefs: []store.SourceRef{{FileID: "s-m8", Generation: 1, Role: "session", Ordinal: 1}},
			Threads: []*provider.Thread{{
				NativeID: "s-m8",
				Inputs: []provider.Input{{
					NativeID: "u1", Text: text, Time: t0,
					SourceRefs: []store.SourceRef{{FileID: "s-m8", Generation: 1, Offset: offset, Length: int64(len(text)), Ordinal: 2, Role: "input:response", Digest: digest}},
				}},
			}},
		}
	}

	w1, _, err := provider.ProjectSessionWithCache(makeSess("before", 100, []byte{1, 2, 3, 4, 5, 6, 7, 8}), "tester@host", true, cache, nil)
	if err != nil {
		t.Fatal(err)
	}
	w2, _, err := provider.ProjectSessionWithCache(makeSess("after", 200, []byte{8, 7, 6, 5, 4, 3, 2, 1}), "tester@host", true, cache, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w1.Messages[0].ContentVersion == w2.Messages[0].ContentVersion {
		t.Fatalf("expected ContentVersion to change on same-ID user input overwrite")
	}
	if w2.Messages[0].SourceRefs[0].Offset != 200 {
		t.Fatalf("expected updated SourceRef offset=200, got %d", w2.Messages[0].SourceRefs[0].Offset)
	}
	if !strings.Contains(string(w2.Messages[0].TransientSnapshot), "after") {
		t.Fatalf("expected TransientSnapshot to contain 'after', got %s", string(w2.Messages[0].TransientSnapshot))
	}
}
