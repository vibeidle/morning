package db_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func activeDrafts(t *testing.T, h *database.Handle, channel base.ChannelID) int64 {
	t.Helper()
	var count int64
	if err := h.Write().Model(&model.Outbox{}).Where("status = ? AND trigger_channel_id = ?", model.OutboxStatusDraft, string(channel)).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

// A draft written by a transaction that has not committed yet is invisible to a concurrent writer's supersede scan
// under PostgreSQL READ COMMITTED; the store must still leave one active draft per trigger scope.
func TestOutboxConcurrentDraftsLeaveOne(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"author", "automation"} {
		t.Run(scope, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				ctx := t.Context()
				channel := base.NewChannelID()
				automationID := ""
				if scope == "automation" {
					automationID = string(base.NewTaskID())
				}
				draft := func(message, author string) model.Outbox {
					return model.Outbox{Status: model.OutboxStatusDraft, TriggerChannelID: string(channel), TriggerSessionID: "room", TriggerMessageID: message, AutomationID: automationID, AuthorKind: "run", AuthorID: author}
				}
				target := func() []model.OutboxTarget {
					return []model.OutboxTarget{{ChannelID: string(channel), SessionID: "room"}}
				}

				inserted, release := make(chan struct{}), make(chan struct{})
				held := make(chan error, 1)
				go func() {
					held <- h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
						now := time.Now().UTC()
						row := draft("m1", "author")
						row.ID, row.Requested, row.CreatedAt, row.UpdatedAt = string(base.NewOutboxID()), model.OutboxRequestedDraft, now, now
						row.TargetScopeDigest = model.ComputeTargetScopeDigest(target())
						if err := tx.Create(&row).Error; err != nil {
							return err
						}
						close(inserted)
						<-release
						return nil
					})
				}()
				<-inserted
				second := make(chan error, 1)
				go func() {
					row := draft("m2", "author")
					_, err := store.CreateOutbox(ctx, &row, target(), []model.OutboxCandidate{outboxCandidate(t)})
					second <- err
				}()
				select {
				case err := <-second:
					second <- err
				case <-time.After(500 * time.Millisecond):
				}
				close(release)
				if err := <-held; err != nil {
					t.Fatal(err)
				}
				if err := <-second; err != nil {
					t.Fatalf("second draft: %v", err)
				}
				if got := activeDrafts(t, h, channel); got != 1 {
					t.Fatalf("active drafts after a concurrent write = %d, want 1", got)
				}

				var wg sync.WaitGroup
				start := make(chan struct{})
				errs := make(chan error, 2)
				for i := range 2 {
					wg.Go(func() {
						row := draft(string(rune('a'+i)), "author")
						<-start
						_, err := store.CreateOutbox(ctx, &row, target(), []model.OutboxCandidate{outboxCandidate(t)})
						errs <- err
					})
				}
				close(start)
				wg.Wait()
				close(errs)
				for err := range errs {
					if err != nil {
						t.Fatalf("barrier draft: %v", err)
					}
				}
				if got := activeDrafts(t, h, channel); got != 1 {
					t.Fatalf("active drafts after a barrier burst = %d, want 1", got)
				}
			})
		})
	}
}

// Drafts duplicated before the draft indexes existed are superseded oldest-first so initialization still succeeds.
func TestOutboxMigrateSupersedesDuplicateDrafts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		for _, index := range []string{"idx_outbox_draft_automation", "idx_outbox_draft_author"} {
			if err := h.Write().Migrator().DropIndex(&model.Outbox{}, index); err != nil {
				t.Fatal(err)
			}
		}
		channel := base.NewChannelID()
		base0 := time.Now().UTC().Add(-time.Hour)
		ids := make([]string, 3)
		for i := range ids {
			ids[i] = string(base.NewOutboxID())
			row := model.Outbox{ID: ids[i], Status: model.OutboxStatusDraft, Requested: model.OutboxRequestedDraft, TriggerChannelID: string(channel), TriggerSessionID: "room", TriggerMessageID: "m", AuthorKind: "run", AuthorID: "author", CreatedAt: base0.Add(time.Duration(i) * time.Minute), UpdatedAt: base0}
			if err := h.Write().Create(&row).Error; err != nil {
				t.Fatal(err)
			}
			target := model.OutboxTarget{OutboxID: ids[i], ChannelID: string(channel), SessionID: "room", Status: model.OutboxTargetStatusPending, CreatedAt: base0}
			if err := h.Write().Create(&target).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		for i, id := range ids {
			detail, err := store.OutboxTaskWithTargets(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			want, wantTarget := model.OutboxStatusCanceled, model.OutboxTargetStatusCanceled
			if i == len(ids)-1 {
				want, wantTarget = model.OutboxStatusDraft, model.OutboxTargetStatusPending
			}
			if detail.Task.Status != want || detail.Targets[0].Status != wantTarget {
				t.Fatalf("draft %d after initialization = %s/%s, want %s/%s", i, detail.Task.Status, detail.Targets[0].Status, want, wantTarget)
			}
		}
		for _, index := range []string{"idx_outbox_draft_automation", "idx_outbox_draft_author"} {
			if !h.Write().Migrator().HasIndex(&model.Outbox{}, index) {
				t.Fatalf("missing %s", index)
			}
		}
	})
}

// A scheduled task becomes claimable as soon as its time arrives, without waiting for the scheduler to move it to pending.
func TestOutboxClaimsDueScheduledTask(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "outbox-due")
		if err != nil {
			t.Fatal(err)
		}
		due := time.Now().Add(200 * time.Millisecond)
		task := &model.Outbox{ScheduledAt: &due}
		if _, err := store.CreateOutbox(ctx, task, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s"}}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}
		if task.Status != model.OutboxStatusScheduled {
			t.Fatalf("created status = %s", task.Status)
		}
		if claimed, err := store.ClaimOutboxNext(ctx, string(ch.ID)); err != nil || claimed != nil {
			t.Fatalf("claimed before its time: %+v %v", claimed, err)
		}
		time.Sleep(time.Until(due) + 50*time.Millisecond)
		channels, err := store.PendingOutboxChannels(ctx)
		if err != nil || !slices.Contains(channels, string(ch.ID)) {
			t.Fatalf("due Channel not listed: %v %v", channels, err)
		}
		claimed, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed == nil || claimed.OutboxID != task.ID {
			t.Fatalf("due scheduled target not claimed: %+v %v", claimed, err)
		}
		detail, err := store.OutboxTaskWithTargets(ctx, task.ID)
		if err != nil || detail.Task.Status != model.OutboxStatusRunning {
			t.Fatalf("claimed task status = %+v %v", detail.Task, err)
		}
	})
}
