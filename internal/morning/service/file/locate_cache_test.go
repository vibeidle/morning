package file

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type scriptedDiscoveryChannels struct {
	mu      sync.Mutex
	calls   atomic.Int64
	handler func(ctx context.Context, refs []mediaref.Reference, hint base.ChannelID) ([]model.FileOwner, error)
}

func (c *scriptedDiscoveryChannels) DiscoverFiles(ctx context.Context, refs []mediaref.Reference, hint base.ChannelID) ([]model.FileOwner, error) {
	c.calls.Add(1)
	c.mu.Lock()
	h := c.handler
	c.mu.Unlock()
	return h(ctx, refs, hint)
}

func (c *scriptedDiscoveryChannels) ResolveFiles(_ context.Context, _ base.ChannelID, refs []mediaref.Reference) ([]model.FileAddress, error) {
	out := make([]model.FileAddress, len(refs))
	for i, ref := range refs {
		out[i] = model.FileAddress{Ref: ref.String(), URL: "/files/" + ref.FilePath()}
	}
	return out, nil
}

func (c *scriptedDiscoveryChannels) GetFile(context.Context, base.ChannelID, string, mediaref.Reference, http.Header) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), ContentLength: 2, Header: http.Header{}}, nil
}

func (c *scriptedDiscoveryChannels) OpenFile(ctx context.Context, id base.ChannelID, ref mediaref.Reference) (*http.Response, error) {
	return c.GetFile(ctx, id, http.MethodGet, ref, nil)
}

func (c *scriptedDiscoveryChannels) LocalFile(context.Context, string) (string, int64, string, error) {
	return "", 0, "", nil
}

func TestLookupForReadSingleflightAndCancelIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		owner := base.NewChannelID()
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		channels := &scriptedDiscoveryChannels{
			handler: func(ctx context.Context, refs []mediaref.Reference, _ base.ChannelID) ([]model.FileOwner, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return []model.FileOwner{{
					ChannelID: owner,
					URL:       "https://cdn.example.com/signed?tok=secret",
					ExpiresAt: time.Now().Add(time.Hour),
				}}, nil
			},
		}
		s.SetResolver(channels, "", 5*time.Second)

		id := base.NewFileID()
		raw := "media://" + string(id) + ".png"

		const waiters = 20
		var wg sync.WaitGroup
		firstCtx, firstCancel := context.WithCancel(t.Context())
		firstErr := make(chan error, 1)
		wg.Go(func() {
			_, err := s.LookupForRead(firstCtx, raw)
			firstErr <- err
		})

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("discovery did not start")
		}

		results := make(chan error, waiters-1)
		for i := 1; i < waiters; i++ {
			idx := i
			wg.Go(func() {
				f, err := s.LookupForRead(t.Context(), fmt.Sprintf("media://%s/img-%d.png", id, idx))
				if err != nil {
					results <- fmt.Errorf("waiter %d: %w", idx, err)
					return
				}
				if f.ChannelID != owner || !f.Located || f.URL != "" {
					results <- fmt.Errorf("waiter %d unexpected row: %+v", idx, f)
					return
				}
				results <- nil
			})
		}

		// Cancel the first waiter while discovery is still in flight; remaining 19 must succeed.
		firstCancel()
		if err := <-firstErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("first canceled waiter err = %v, want context.Canceled", err)
		}

		close(release)
		wg.Wait()
		close(results)
		for err := range results {
			if err != nil {
				t.Fatal(err)
			}
		}

		if got := channels.calls.Load(); got != 1 {
			t.Fatalf("DiscoverFiles calls = %d, want 1", got)
		}

		// Must NOT persist to DB.
		if persisted, err := store.File(t.Context(), id); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("LookupForRead persisted ownership in DB: %+v, %v", persisted, err)
		}

		// Follow-up read hits in-memory cache without calling DiscoverFiles and never returns signed URL.
		cached, err := s.LookupForRead(t.Context(), raw)
		if err != nil {
			t.Fatalf("cached LookupForRead: %v", err)
		}
		if cached.ChannelID != owner || !cached.Located || !cached.LocatedFromCache || cached.URL != "" {
			t.Fatalf("cached row = %+v, want Located+LocatedFromCache with ChannelID=%s and empty URL", cached, owner)
		}
		if got := channels.calls.Load(); got != 1 {
			t.Fatalf("cached LookupForRead triggered discovery: calls=%d, want 1", got)
		}
	})
}

func TestLookupForReadNeverCachesProbedOrErrors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		owner := base.NewChannelID()
		var current model.FileOwner
		channels := &scriptedDiscoveryChannels{
			handler: func(_ context.Context, _ []mediaref.Reference, _ base.ChannelID) ([]model.FileOwner, error) {
				return []model.FileOwner{current}, nil
			},
		}
		s.SetResolver(channels, "", 5*time.Second)

		// Probed=true (HEAD 200 fallback) must NEVER be cached.
		probedID := base.NewFileID()
		current = model.FileOwner{ChannelID: owner, Probed: true}
		for i := range 2 {
			f, err := s.LookupForRead(t.Context(), "media://"+string(probedID))
			if err != nil || f.ChannelID != owner || f.LocatedFromCache {
				t.Fatalf("probed read %d: row=%+v err=%v", i, f, err)
			}
		}
		if got := channels.calls.Load(); got != 2 {
			t.Fatalf("Probed=true entered cache: DiscoverFiles calls = %d, want 2", got)
		}

		// Error="pending" must NEVER be cached.
		pendingID := base.NewFileID()
		channels.calls.Store(0)
		current = model.FileOwner{ChannelID: owner, Error: model.FileErrorPending}
		for i := range 2 {
			if _, err := s.LookupForRead(t.Context(), "media://"+string(pendingID)); !errors.Is(err, errors.ErrUnavailable) {
				t.Fatalf("pending read %d: err=%v, want ErrUnavailable", i, err)
			}
		}
		if got := channels.calls.Load(); got != 2 {
			t.Fatalf("Error=pending entered cache: DiscoverFiles calls = %d, want 2", got)
		}

		// Error="offline" must NEVER be cached.
		offlineID := base.NewFileID()
		channels.calls.Store(0)
		current = model.FileOwner{Error: model.FileErrorOffline}
		for i := range 2 {
			if _, err := s.LookupForRead(t.Context(), "media://"+string(offlineID)); !errors.Is(err, errors.ErrUnavailable) {
				t.Fatalf("offline read %d: err=%v, want ErrUnavailable", i, err)
			}
		}
		if got := channels.calls.Load(); got != 2 {
			t.Fatalf("Error=offline entered cache: DiscoverFiles calls = %d, want 2", got)
		}
	})
}

func TestLookupForReadDBPriorityInvalidateAndPartialBypass(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		chA, chB := base.NewChannelID(), base.NewChannelID()
		activeOwner := chA
		channels := &scriptedDiscoveryChannels{
			handler: func(_ context.Context, _ []mediaref.Reference, _ base.ChannelID) ([]model.FileOwner, error) {
				return []model.FileOwner{{ChannelID: activeOwner}}, nil
			},
		}
		s.SetResolver(channels, "", 5*time.Second)

		// 1. Warm cache for file1 on chA and file2 on chB.
		file1 := base.NewFileID()
		file2 := base.NewFileID()
		if f, err := s.LookupForRead(t.Context(), "media://"+string(file1)); err != nil || f.ChannelID != chA {
			t.Fatalf("warm file1: %+v %v", f, err)
		}
		activeOwner = chB
		if f, err := s.LookupForRead(t.Context(), "media://"+string(file2)); err != nil || f.ChannelID != chB {
			t.Fatalf("warm file2: %+v %v", f, err)
		}

		// 2. Partial cross-link context bypasses memory cache and singleflight.
		beforePartial := channels.calls.Load()
		partialCtx := linkcontext.WithVisited(t.Context(), []base.MorningID{base.NewMorningID()})
		if f, err := s.LookupForRead(partialCtx, "media://"+string(file1)); err != nil || f.ChannelID != chB {
			t.Fatalf("partial lookup should bypass locatedCache and see chB: %+v %v", f, err)
		}
		if channels.calls.Load() != beforePartial+1 {
			t.Fatalf("partial lookup did not bypass cache: calls=%d want %d", channels.calls.Load(), beforePartial+1)
		}

		// 3. InvalidateChannel(chA) evicts file1 while preserving file2 (on chB).
		s.InvalidateChannel(chA)
		beforeCheck := channels.calls.Load()
		if f, err := s.LookupForRead(t.Context(), "media://"+string(file2)); err != nil || f.ChannelID != chB || !f.LocatedFromCache {
			t.Fatalf("file2 should still be cached on chB: %+v %v", f, err)
		}
		if channels.calls.Load() != beforeCheck {
			t.Fatalf("file2 was evicted when invalidating chA")
		}
		if f, err := s.LookupForRead(t.Context(), "media://"+string(file1)); err != nil || f.ChannelID != chB || f.LocatedFromCache {
			t.Fatalf("file1 should have been evicted and re-discovered on chB: %+v %v", f, err)
		}
		if channels.calls.Load() != beforeCheck+1 {
			t.Fatalf("file1 did not re-discover after InvalidateChannel(chA)")
		}

		// 4. Persisted DB ownership always overrides in-memory locatedCache.
		dbOwner := base.NewChannelID()
		if err := store.CreateFile(t.Context(), &model.File{
			ID:        file2,
			Role:      model.FileRoleKnown,
			ChannelID: dbOwner,
			Size:      -1,
		}); err != nil {
			t.Fatal(err)
		}
		fDB, err := s.LookupForRead(t.Context(), "media://"+string(file2))
		if err != nil || fDB.ChannelID != dbOwner || fDB.Located || fDB.LocatedFromCache {
			t.Fatalf("DB ownership did not override locatedCache: %+v %v", fDB, err)
		}
	})
}

func TestLocatedCacheTTLAndCapacityBound(t *testing.T) {
	t.Parallel()
	lc := newLocatedCache(3, 3*time.Minute)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	lc.now = func() time.Time { return now }

	ch := base.NewChannelID()
	gen := lc.generation()
	lc.put("f1", ch, gen)
	lc.put("f2", ch, gen)
	lc.put("f3", ch, gen)
	// Touch f1 so f2 becomes LRU.
	if got, ok := lc.get("f1"); !ok || got != ch {
		t.Fatalf("get f1 = %s, %v", got, ok)
	}
	lc.put("f4", ch, gen)
	if _, ok := lc.get("f2"); ok {
		t.Fatal("f2 should have been evicted by LRU cap=3")
	}
	if _, ok := lc.get("f1"); !ok {
		t.Fatal("f1 should remain after touch")
	}

	// Advance past TTL -> expired.
	now = now.Add(3*time.Minute + time.Second)
	if _, ok := lc.get("f1"); ok {
		t.Fatal("f1 should expire after 3m TTL")
	}

	// Generation mismatch from concurrent InvalidateChannel rejects stale put.
	staleGen := lc.generation()
	lc.evictChannel(ch)
	lc.put("f-stale", ch, staleGen)
	if _, ok := lc.get("f-stale"); ok {
		t.Fatal("stale put after evictChannel should be ignored")
	}
}
