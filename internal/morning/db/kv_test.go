package db_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestKVCompareAndSet(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Millisecond)
		created, err := s.PutKV(ctx, "admin", "layout", "v1", 0, now)
		if err != nil || created.Revision != 1 || created.Value != "v1" {
			t.Fatalf("create: %+v %v", created, err)
		}
		current, err := s.PutKV(ctx, "admin", "layout", "again", 0, now)
		if !errors.Is(err, errors.ErrConflict) || current.Revision != 1 || current.Value != "v1" {
			t.Fatalf("second create must conflict with the current entry: %+v %v", current, err)
		}
		updated, err := s.PutKV(ctx, "admin", "layout", "v2", 1, now)
		if err != nil || updated.Revision != 2 || updated.Value != "v2" {
			t.Fatalf("replace: %+v %v", updated, err)
		}
		current, err = s.PutKV(ctx, "admin", "layout", "stale", 1, now)
		if !errors.Is(err, errors.ErrConflict) || current.Revision != 2 || current.Value != "v2" {
			t.Fatalf("stale revision must conflict: %+v %v", current, err)
		}
		if current, err := s.PutKV(ctx, "admin", "absent", "x", 3, now); !errors.Is(err, errors.ErrConflict) || current.Revision != 0 {
			t.Fatalf("replacing an absent key must conflict with no entry: %+v %v", current, err)
		}
		if _, err := s.KVEntry(ctx, "admin", "absent"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("conflicting replace created a key: %v", err)
		}
		if _, err := s.PutKV(ctx, "channel:ch_x", "layout", "other scope", 0, now); err != nil {
			t.Fatalf("same key in another scope: %v", err)
		}
		if read, err := s.KVEntry(ctx, "admin", "layout"); err != nil || read.Value != "v2" || read.Revision != 2 {
			t.Fatalf("read: %+v %v", read, err)
		}
		if current, err := s.DeleteKV(ctx, "admin", "layout", 1); !errors.Is(err, errors.ErrConflict) || current.Revision != 2 {
			t.Fatalf("stale delete must conflict: %+v %v", current, err)
		}
		if _, err := s.DeleteKV(ctx, "admin", "layout", 2); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeleteKV(ctx, "admin", "layout", 0); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("deleting a missing key: %v", err)
		}
		if _, err := s.DeleteKV(ctx, "channel:ch_x", "layout", 0); err != nil {
			t.Fatalf("unconditional delete: %v", err)
		}
		if recreated, err := s.PutKV(ctx, "admin", "layout", "v1 again", 0, now); err != nil || recreated.Revision != 1 {
			t.Fatalf("recreate after delete: %+v %v", recreated, err)
		}
	})
}

func TestKVConcurrentCreateHasOneWinner(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		const writers = 8
		var wg sync.WaitGroup
		results := make(chan error, writers)
		for range writers {
			wg.Go(func() {
				_, err := s.PutKV(t.Context(), "admin", "race", "value", 0, time.Now())
				results <- err
			})
		}
		wg.Wait()
		close(results)
		won := 0
		for err := range results {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, errors.ErrConflict):
				t.Errorf("concurrent create: %v", err)
			}
		}
		if won != 1 {
			t.Fatalf("concurrent creates: %d winners, want 1", won)
		}
	})
}

func TestKVEntriesListsScopeInKeyOrder(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		for _, key := range []string{"b", "a", "c"} {
			if _, err := s.PutKV(t.Context(), "plugin:local-board", key, key, 0, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.PutKV(t.Context(), "admin", "z", "z", 0, time.Now()); err != nil {
			t.Fatal(err)
		}
		rows, err := s.KVEntries(t.Context(), "plugin:local-board", 2)
		if err != nil || len(rows) != 2 || rows[0].Key != "a" || rows[1].Key != "b" {
			t.Fatalf("list: %+v %v", rows, err)
		}
	})
}

func TestKVConcurrentWritesEnforceSingleScopeQuota(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		const maxScopeBytes int64 = 100
		const writers = 4
		val := strings.Repeat("x", 56)

		putScope := "plugin:quota-put-race"
		startPut := make(chan struct{})
		putErrs := make(chan error, writers)
		var putWG sync.WaitGroup
		for i := range writers {
			key := fmt.Sprintf("k%03d", i)
			putWG.Go(func() {
				<-startPut
				_, err := s.PutKVWithQuota(t.Context(), putScope, key, val, 0, maxScopeBytes, time.Now().UTC())
				putErrs <- err
			})
		}
		close(startPut)
		putWG.Wait()
		close(putErrs)

		putWins := 0
		for err := range putErrs {
			switch {
			case err == nil:
				putWins++
			case !errors.Is(err, errors.ErrResourceExhausted):
				t.Errorf("concurrent PutKVWithQuota unexpected err: %v", err)
			}
		}
		if putWins != 1 {
			t.Fatalf("concurrent PutKVWithQuota winners = %d, want 1", putWins)
		}
		putRows, err := s.KVEntries(t.Context(), putScope, 10)
		if err != nil || len(putRows) != 1 {
			t.Fatalf("put scope rows = %d err = %v, want 1", len(putRows), err)
		}

		patchScope := "plugin:quota-patch-race"
		startPatch := make(chan struct{})
		patchWinsCh := make(chan int, writers)
		var patchWG sync.WaitGroup
		for i := range writers {
			key := fmt.Sprintf("p%03d", i)
			patchWG.Go(func() {
				<-startPatch
				res, err := s.PatchKV(t.Context(), patchScope, []model.KVPatchOp{
					{Op: "set", Key: key, Value: val, ExpectedRevision: 0},
				}, maxScopeBytes, time.Now().UTC())
				if err != nil {
					t.Errorf("concurrent PatchKV unexpected err: %v", err)
					return
				}
				if len(res) == 1 && res[0].OK {
					patchWinsCh <- 1
				}
			})
		}
		close(startPatch)
		patchWG.Wait()
		close(patchWinsCh)

		patchWins := 0
		for w := range patchWinsCh {
			patchWins += w
		}
		if patchWins != 1 {
			t.Fatalf("concurrent PatchKV winners = %d, want 1", patchWins)
		}
		patchRows, err := s.KVEntries(t.Context(), patchScope, 10)
		if err != nil || len(patchRows) != 1 {
			t.Fatalf("patch scope rows = %d err = %v, want 1", len(patchRows), err)
		}
	})
}
