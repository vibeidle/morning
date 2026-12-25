package db_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestCancelHeadDuringFullRunAdmission(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		lane := base.NewTaskID()
		seedAutomation(t, store, lane)
		raw, err := sqltype.EncodeJSON("frozen action")
		if err != nil {
			t.Fatal(err)
		}
		var first, second base.RunID
		for index := range db.EventQueueLimit + 1 {
			row, err := store.AdmitRun(ctx, lane, "api", raw)
			if err != nil {
				t.Fatal(err)
			}
			switch index {
			case 0:
				if _, err := store.ClaimRun(ctx, string(lane)); err != nil {
					t.Fatal(err)
				}
			case 1:
				first = row.ID
			case 2:
				second = row.ID
			}
		}
		updated, commit := make(chan struct{}), make(chan struct{})
		releaseCancel := sync.OnceFunc(func() { close(commit) })
		defer releaseCancel()
		holdCancel := sync.OnceFunc(func() { close(updated); <-commit })
		updates := handle.Write().Callback().Update()
		if err := updates.After("gorm:update").Before("gorm:commit_or_rollback_transaction").Register("hold_head_cancel", func(tx *gorm.DB) {
			if tx.Statement.Table == "run_assignments" {
				holdCancel()
			}
		}); err != nil {
			t.Fatal(err)
		}
		cancelDone := make(chan struct{})
		var cancelErr error
		queries := handle.Write().Callback().Query()
		if err := queries.After("gorm:query").Register("hold_full_count", func(tx *gorm.DB) {
			if tx.Statement.Table == "run_assignments" && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "count(*)") {
				releaseCancel()
				<-cancelDone
			}
		}); err != nil {
			t.Fatal(err)
		}
		go func() {
			ok, err := store.CancelQueuedRun(ctx, first)
			if err == nil && !ok {
				err = errors.ErrConflict.New("head cancellation lost")
			}
			cancelErr = err
			close(cancelDone)
		}()
		select {
		case <-updated:
		case <-cancelDone:
			t.Fatalf("cancel before update barrier: %v", cancelErr)
		}
		laneLocked := true
		if handle.Backend() == database.PostgreSQL {
			var available []base.TaskID
			if err := handle.Write().Raw("SELECT id FROM automations WHERE id = ? FOR UPDATE SKIP LOCKED", lane).Scan(&available).Error; err != nil {
				t.Fatal(err)
			}
			laneLocked = len(available) == 0
		}
		started := make(chan struct{})
		admitted := make(chan model.RunAssignment, 1)
		admitErr := make(chan error, 1)
		go func() {
			close(started)
			row, err := store.AdmitRun(ctx, lane, "api", raw)
			admitted <- row
			admitErr <- err
		}()
		<-started
		if laneLocked {
			releaseCancel()
		}
		<-cancelDone
		if cancelErr != nil {
			t.Fatal(cancelErr)
		}
		newest := <-admitted
		if err := <-admitErr; err != nil {
			t.Fatal(err)
		}
		for id, want := range map[base.RunID]string{first: "canceled", second: "queued", newest.ID: "queued"} {
			row, err := store.Assignment(ctx, id)
			if err != nil || row.Status != want {
				t.Fatalf("Run %s = %s (%s), want %s: %v", id, row.Status, row.Reason, want, err)
			}
		}
	})
}

func TestRunLaneLimitAndAtomicClaim(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		lane, other := base.NewTaskID(), base.NewTaskID()
		seedAutomation(t, store, lane)
		seedAutomation(t, store, other)
		raw, err := sqltype.EncodeJSON("frozen action")
		if err != nil {
			t.Fatal(err)
		}
		admit := func(lane base.TaskID) model.RunAssignment {
			t.Helper()
			row, err := store.AdmitRun(ctx, lane, "api", raw)
			if err != nil {
				t.Fatal(err)
			}
			return row
		}
		active := admit(lane)
		isolated := admit(other)
		var wg sync.WaitGroup
		claims := make(chan model.RunAssignment, 2)
		for range 2 {
			wg.Go(func() {
				row, err := store.ClaimRun(ctx, string(lane))
				if err == nil {
					claims <- row
				} else if !errors.Is(err, errors.ErrNotFound) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		close(claims)
		if len(claims) != 1 || (<-claims).ID != active.ID {
			t.Fatal("same assignment was not claimed exactly once")
		}
		oldest := admit(lane)
		next := admit(lane)
		for range 254 {
			admit(lane)
		}
		newest := admit(lane)
		if err := store.PruneEvents(ctx, time.Now().Add(8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		for id, status := range map[base.RunID]string{active.ID: "claimed", isolated.ID: "queued", oldest.ID: "evicted", next.ID: "queued", newest.ID: "queued"} {
			row, err := store.Assignment(ctx, id)
			if err != nil || row.Status != status || row.Status == "evicted" && row.Reason != "queue full" || string(row.Config.Bytes()) != string(raw.Bytes()) {
				t.Fatalf("Run %s = %s (%s), want %s, %v", id, row.Status, row.Reason, status, err)
			}
		}
		if err := store.SettleAssignment(ctx, active.ID, "interrupted", "unknown outcome", time.Now(), "", false); err != nil {
			t.Fatal(err)
		}
		claimed, err := store.ClaimRun(ctx, string(lane))
		if err != nil || claimed.ID != next.ID {
			t.Fatalf("next claim = %s, want %s, %v", claimed.ID, next.ID, err)
		}
	})
}
