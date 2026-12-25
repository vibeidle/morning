package db_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func outboxCandidate(t *testing.T) model.OutboxCandidate {
	t.Helper()
	contents, err := sqltype.EncodeJSON([]model.OutboxContentItem{{Type: "text", Content: "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	return model.OutboxCandidate{Contents: contents}
}

func TestOutboxTaskLifecycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "mock", "outbox-lifecycle")
		if err != nil {
			t.Fatal(err)
		}
		task := &model.Outbox{

			Name: "broadcast",

			Priority: 7,
			Subject:  "usr-owner",
		}
		targets := []model.OutboxTarget{
			{ChannelID: string(ch.ID), SessionID: "s1", SubsessionID: "thread"},
			{ChannelID: string(ch.ID), SessionID: "s2"},
		}
		if _, err := s.CreateOutbox(ctx, task, targets, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}
		if task.ID == "" || task.Status != model.OutboxStatusPending || task.TotalCount != 2 {
			t.Fatalf("unexpected prepared task: %+v", task)
		}

		detail, err := s.OutboxTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Targets) != 2 || detail.Targets[0].Position != 0 || detail.Targets[1].Position != 1 ||
			detail.Targets[0].Status != model.OutboxTargetStatusPending || detail.Targets[0].SubsessionID != "thread" {
			t.Fatalf("targets not stored in request order: %+v", detail.Targets)
		}

		channels, err := s.PendingOutboxChannels(ctx)
		if err != nil || !slices.Equal(channels, []string{string(ch.ID)}) {
			t.Fatalf("pending channels: %v %v", channels, err)
		}

		claimed, err := s.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed == nil {
			t.Fatalf("first claim: %+v %v", claimed, err)
		}
		if claimed.Position != 0 || claimed.Status != model.OutboxTargetStatusRunning || claimed.CallID == "" || claimed.StartedAt == nil {
			t.Fatalf("unexpected claimed target: %+v", claimed)
		}
		if again, err := s.ClaimOutboxNext(ctx, string(ch.ID)); err != nil || again != nil {
			t.Fatalf("same channel claimed twice: %+v %v", again, err)
		}
		if stored, err := s.OutboxTask(ctx, task.ID); err != nil || stored.Status != model.OutboxStatusRunning {
			t.Fatalf("claim did not aggregate task status: %+v %v", stored, err)
		}

		claimed.MessageIDs = sqltype.StringList{"m1"}
		claimed.Status = model.OutboxTargetStatusDone
		if _, err := s.FinishOutboxTarget(ctx, *claimed); err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishOutboxTarget(ctx, *claimed); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("finished target twice: %v", err)
		}
		stored, err := s.OutboxTask(ctx, task.ID)
		if err != nil || stored.DoneCount != 1 || stored.Status != model.OutboxStatusRunning {
			t.Fatalf("first target result: %+v %v", stored, err)
		}

		second, err := s.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || second == nil || second.Position != 1 {
			t.Fatalf("second claim: %+v %v", second, err)
		}
		second.Status = model.OutboxTargetStatusFailed
		second.ErrorCode = "upstream"
		second.Error = "upstream failed"
		if _, err := s.FinishOutboxTarget(ctx, *second); err != nil {
			t.Fatal(err)
		}
		stored, err = s.OutboxTask(ctx, task.ID)
		if err != nil || stored.Status != model.OutboxStatusPartial || stored.DoneCount != 1 || stored.FailedCount != 1 || stored.CanceledCount != 0 {
			t.Fatalf("partial aggregation: %+v %v", stored, err)
		}
		detail, err = s.OutboxTaskWithTargets(ctx, task.ID)
		if err != nil || !slices.Equal(detail.Targets[0].MessageIDs, []string{"m1"}) ||
			detail.Targets[1].ErrorCode != "upstream" || detail.Targets[1].Error != "upstream failed" || detail.Targets[1].FinishedAt == nil {
			t.Fatalf("target results: %+v %v", detail.Targets, err)
		}

		next, created, err := s.RetryOutbox(ctx, task.ID)
		if err != nil || !created {
			t.Fatalf("first RetryOutbox = (%+v, created=%v, err=%v), want created=true", next, created, err)
		}
		if next.ID == task.ID || next.Status != model.OutboxStatusPending || next.TotalCount != 1 ||
			next.Name != "broadcast (retry)" || next.RetryFromID == nil || *next.RetryFromID != task.ID || next.RootID != task.ID {
			t.Fatalf("unexpected retry task: %+v", next)
		}
		retried, err := s.OutboxTaskWithTargets(ctx, next.ID)
		if err != nil || len(retried.Targets) != 1 || retried.Targets[0].Position != 0 || retried.Targets[0].SessionID != "s2" {
			t.Fatalf("retry targets: %+v %v", retried, err)
		}
		duplicate, dupCreated, err := s.RetryOutbox(ctx, task.ID)
		if err != nil || dupCreated || duplicate.ID != next.ID {
			t.Fatalf("retry is not idempotent: %+v created=%v err=%v", duplicate, dupCreated, err)
		}

		canceled, _, err := s.CancelOutbox(ctx, next.ID)
		if err != nil || canceled != 1 {
			t.Fatalf("cancel pending task: %d %v", canceled, err)
		}
		stored, err = s.OutboxTask(ctx, next.ID)
		if err != nil || stored.Status != model.OutboxStatusCanceled || stored.CanceledCount != 1 || !stored.CancelRequested {
			t.Fatalf("canceled task state: %+v %v", stored, err)
		}
		if canceled, _, err := s.CancelOutbox(ctx, next.ID); err != nil || canceled != 0 {
			t.Fatalf("cancel is not idempotent: %d %v", canceled, err)
		}
		if _, _, err := s.CancelOutbox(ctx, task.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("terminal task was canceled: %v", err)
		}
		if _, err := s.OutboxTask(ctx, "ob_missing"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing task error: %v", err)
		}
	})
}

func TestOutboxScheduledAndInterrupt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "mock", "outbox-scheduled")
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
		task := &model.Outbox{ScheduledAt: &at}
		targets := []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s1"}, {ChannelID: string(ch.ID), SessionID: "s2"}}
		if _, err := s.CreateOutbox(ctx, task, targets, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}
		if task.Status != model.OutboxStatusScheduled {
			t.Fatalf("scheduled task status: %+v", task)
		}
		if channels, err := s.PendingOutboxChannels(ctx); err != nil || len(channels) != 0 {
			t.Fatalf("scheduled task exposed targets: %v %v", channels, err)
		}
		if claimed, err := s.ClaimOutboxNext(ctx, string(ch.ID)); err != nil || claimed != nil {
			t.Fatalf("scheduled target was claimed: %+v %v", claimed, err)
		}

		renamed := "renamed"
		later := at.Add(time.Hour)
		if err := s.UpdateOutboxSchedule(ctx, task.ID, &later, &renamed); err != nil {
			t.Fatal(err)
		}
		stored, err := s.OutboxTask(ctx, task.ID)
		if err != nil || stored.Name != renamed || stored.ScheduledAt == nil || !stored.ScheduledAt.Equal(later) {
			t.Fatalf("schedule update: %+v %v", stored, err)
		}

		canceled, _, err := s.CancelOutbox(ctx, task.ID)
		if err != nil || canceled != 2 {
			t.Fatalf("cancel scheduled task: %d %v", canceled, err)
		}
		stored, err = s.OutboxTask(ctx, task.ID)
		if err != nil || stored.Status != model.OutboxStatusCanceled || stored.CanceledCount != 2 {
			t.Fatalf("scheduled cancel state: %+v %v", stored, err)
		}
		if err := s.UpdateOutboxSchedule(ctx, task.ID, &later, nil); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("canceled task rescheduled: %v", err)
		}

		running := &model.Outbox{}
		if _, err := s.CreateOutbox(ctx, running, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s3"}}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}
		claimed, err := s.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed == nil {
			t.Fatalf("claim before interrupt: %+v %v", claimed, err)
		}
		if err := s.InterruptOutbox(ctx); err != nil {
			t.Fatal(err)
		}
		targetsAfter, err := s.OutboxTargetsByStatus(ctx, running.ID, model.OutboxTargetStatusFailed)
		if err != nil || len(targetsAfter) != 1 || targetsAfter[0].Error == "" || targetsAfter[0].FinishedAt == nil {
			t.Fatalf("interrupted target: %+v %v", targetsAfter, err)
		}
		stored, err = s.OutboxTask(ctx, running.ID)
		if err != nil || stored.Status != model.OutboxStatusFailed || stored.FailedCount != 1 {
			t.Fatalf("interrupted task: %+v %v", stored, err)
		}
	})
}

func TestOutboxClaimOrder(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "mock", "outbox-order")
		if err != nil {
			t.Fatal(err)
		}
		low := &model.Outbox{Priority: 1}
		if _, err := s.CreateOutbox(ctx, low, []model.OutboxTarget{
			{ChannelID: string(ch.ID), SessionID: "low-0"},
			{ChannelID: string(ch.ID), SessionID: "low-1"},
		}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}
		high := &model.Outbox{Priority: 9}
		if _, err := s.CreateOutbox(ctx, high, []model.OutboxTarget{
			{ChannelID: string(ch.ID), SessionID: "high-0"},
			{ChannelID: string(ch.ID), SessionID: "high-1"},
		}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}
		finish := func(target *model.OutboxTarget) {
			t.Helper()
			target.Status = model.OutboxTargetStatusDone
			if _, err := s.FinishOutboxTarget(ctx, *target); err != nil {
				t.Fatal(err)
			}
		}

		first, err := s.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || first == nil || first.OutboxID != high.ID || first.SessionID != "high-0" {
			t.Fatalf("high priority task must be claimed first: %+v %v", first, err)
		}
		finish(first)
		second, err := s.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || second == nil || second.OutboxID != high.ID || second.SessionID != "high-1" {
			t.Fatalf("same task must keep position order: %+v %v", second, err)
		}
		finish(second)
		third, err := s.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || third == nil || third.OutboxID != low.ID || third.SessionID != "low-0" {
			t.Fatalf("lower priority task claimed before high finished: %+v %v", third, err)
		}
		if _, err := s.FinishOutboxTarget(ctx, model.OutboxTarget{OutboxID: low.ID, Position: 1, Status: model.OutboxTargetStatusDone}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("pending target finished: %v", err)
		}
	})
}

func TestOutboxListsAndIndexes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		first, err := s.EnsureChannel(ctx, "mock", "outbox-list-a")
		if err != nil {
			t.Fatal(err)
		}
		second, err := s.EnsureChannel(ctx, "mock", "outbox-list-b")
		if err != nil {
			t.Fatal(err)
		}
		one := &model.Outbox{Subject: "u1"}
		if _, err := s.CreateOutbox(ctx, one, []model.OutboxTarget{
			{ChannelID: string(first.ID), SessionID: "room-a"},
			{ChannelID: string(first.ID), SessionID: "room-b"},
			{ChannelID: string(second.ID), SessionID: "room-a"},
		}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}
		two := &model.Outbox{Subject: "u2", Status: model.OutboxStatusDraft}
		if _, err := s.CreateOutbox(ctx, two, []model.OutboxTarget{{ChannelID: string(second.ID), SessionID: "room-c"}}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatal(err)
		}

		if rows, total, err := s.ListOutbox(ctx, model.OutboxFilter{Page: model.Page{Limit: 10}}); err != nil || total != 2 || len(rows) != 2 {
			t.Fatalf("unfiltered list: %d %d %v", len(rows), total, err)
		}
		if rows, _, err := s.ListOutbox(ctx, model.OutboxFilter{Subject: "u2"}); err != nil || len(rows) != 1 || rows[0].ID != two.ID {
			t.Fatalf("list by subject: %+v %v", rows, err)
		}
		if rows, total, err := s.ListOutbox(ctx, model.OutboxFilter{ChannelID: string(first.ID)}); err != nil || total != 1 || len(rows) != 1 || rows[0].ID != one.ID {
			t.Fatalf("list by channel: %+v %v", rows, err)
		}
		if rows, _, err := s.ListOutbox(ctx, model.OutboxFilter{SessionID: "room-c"}); err != nil || len(rows) != 1 || rows[0].ID != two.ID {
			t.Fatalf("list by session: %+v %v", rows, err)
		}
		if rows, total, err := s.ListOutbox(ctx, model.OutboxFilter{ChannelID: string(first.ID), SessionID: "room-c"}); err != nil || total != 0 || len(rows) != 0 {
			t.Fatalf("channel and session must match one target: %+v %v", rows, err)
		}
		if rows, _, err := s.ListOutbox(ctx, model.OutboxFilter{Statuses: []string{model.OutboxStatusPending}, Page: model.Page{Limit: 1}}); err != nil || len(rows) != 1 {
			t.Fatalf("list page by status: %+v %v", rows, err)
		}
		if rows, total, err := s.ListOutbox(ctx, model.OutboxFilter{Statuses: []string{model.OutboxStatusDraft}}); err != nil || total != 1 || len(rows) != 1 || rows[0].ID != two.ID {
			t.Fatalf("list by draft status: %+v %v", rows, err)
		}
		if rows, total, err := s.ListOutbox(ctx, model.OutboxFilter{Statuses: []string{model.OutboxStatusDraft, model.OutboxStatusPending}}); err != nil || total != 2 || len(rows) != 2 {
			t.Fatalf("list by multiple statuses: %+v %v", rows, err)
		}
		if rows, total, err := s.ListOutbox(ctx, model.OutboxFilter{Statuses: []string{model.OutboxStatusDraft, model.OutboxStatusCanceled}}); err != nil || total != 1 || len(rows) != 1 || rows[0].ID != two.ID {
			t.Fatalf("list by partially matching statuses: %+v %v", rows, err)
		}
		if rows, total, err := s.ListOutbox(ctx, model.OutboxFilter{Statuses: []string{}}); err != nil || total != 2 || len(rows) != 2 {
			t.Fatalf("empty statuses must not filter: %+v %v", rows, err)
		}

		page, total, err := s.ListOutboxTargets(ctx, one.ID, "", model.Page{Limit: 1})
		if err != nil || total != 3 || len(page) != 1 || page[0].Position != 0 {
			t.Fatalf("target page head: %+v %d %v", page, total, err)
		}
		page, _, err = s.ListOutboxTargets(ctx, one.ID, "", model.Page{After: "0", Limit: 1})
		if err != nil || len(page) != 1 || page[0].Position != 1 {
			t.Fatalf("target page after: %+v %v", page, err)
		}
		page, _, err = s.ListOutboxTargets(ctx, one.ID, "", model.Page{Before: database.KeyPageEnd, Limit: 1})
		if err != nil || len(page) != 1 || page[0].Position != 2 {
			t.Fatalf("target page end: %+v %v", page, err)
		}
		if _, _, err := s.ListOutboxTargets(ctx, one.ID, "", model.Page{After: "first"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid target page cursor: %v", err)
		}
		if mine, err := s.CountOutboxRoot(ctx, one.ID); err != nil || mine != 0 {
			t.Fatalf("retry depth: %d %v", mine, err)
		}

		for _, index := range []struct{ table, name string }{
			{"outbox", "idx_outbox_status"},
			{"outbox", "idx_outbox_status_created"},
			{"outbox", "idx_outbox_root"},
			{"outbox", "idx_outbox_author"},
			{"outbox", "idx_outbox_trigger_session"},
			{"outbox", "idx_outbox_draft_automation"},
			{"outbox", "idx_outbox_draft_author"},
			{"outbox_targets", "idx_outbox_target_claim"},
			{"outbox_targets", "idx_outbox_target_status"},
			{"outbox_targets", "idx_outbox_target_session"},
		} {
			if !h.Write().Migrator().HasIndex(index.table, index.name) {
				t.Fatalf("missing index %s on %s", index.name, index.table)
			}
		}
		if !h.Write().Migrator().HasColumn(&model.OutboxCandidate{}, "contents") {
			t.Fatal("missing outbox_candidates.contents")
		}
		for _, table := range []string{"outbox", "outbox_targets", "outbox_candidates"} {
			if !h.Write().Migrator().HasTable(table) {
				t.Fatalf("missing migrated table %s", table)
			}
		}
		columns, err := h.Write().Migrator().ColumnTypes(&model.OutboxTarget{})
		if err != nil {
			t.Fatal(err)
		}
		primary := map[string]bool{}
		for _, column := range columns {
			isPrimary, ok := column.PrimaryKey()
			primary[column.Name()] = ok && isPrimary
		}
		for name, isPrimary := range primary {
			if isPrimary != (name == "outbox_id" || name == "position") {
				t.Fatalf("outbox_targets primary key: %+v", primary)
			}
		}
	})
}

func TestOutboxSupersedeSeparatesTriggerChannels(t *testing.T) {
	t.Parallel()
	for _, author := range []string{"automation", "author"} {
		t.Run(author, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				ctx := t.Context()
				channelA, channelB := base.NewChannelID(), base.NewChannelID()
				automationID := ""
				if author == "automation" {
					automationID = string(base.NewTaskID())
				}
				create := func(channel base.ChannelID, message string) (model.Outbox, []model.Outbox) {
					t.Helper()
					row := model.Outbox{Status: model.OutboxStatusDraft, TriggerChannelID: string(channel), TriggerSessionID: "room", TriggerMessageID: message, AutomationID: automationID, AuthorKind: "run", AuthorID: "same-author"}
					replaced, err := store.CreateOutbox(ctx, &row, []model.OutboxTarget{{ChannelID: string(channel), SessionID: "room"}}, []model.OutboxCandidate{outboxCandidate(t)})
					if err != nil {
						t.Fatal(err)
					}
					return row, replaced
				}
				oldA, _ := create(channelA, "a1")
				oldB, replaced := create(channelB, "b1")
				if len(replaced) != 0 {
					t.Fatalf("cross-channel drafts replaced: %+v", replaced)
				}
				_, replaced = create(channelB, "b2")
				if len(replaced) != 1 || replaced[0].ID != oldB.ID {
					t.Fatalf("same-channel replacement = %+v", replaced)
				}
				for _, row := range []model.Outbox{oldA, oldB} {
					detail, err := store.OutboxTaskWithTargets(ctx, row.ID)
					if err != nil || len(detail.Targets) != 1 {
						t.Fatalf("draft detail = %+v, %v", detail, err)
					}
					wantStatus, wantTarget := model.OutboxStatusDraft, model.OutboxTargetStatusPending
					if row.ID == oldB.ID {
						wantStatus, wantTarget = model.OutboxStatusCanceled, model.OutboxTargetStatusCanceled
					}
					if detail.Task.Status != wantStatus || detail.Targets[0].Status != wantTarget {
						t.Fatalf("draft or target status = %+v", detail)
					}
				}
			})
		})
	}
}

func TestPendingOutboxChannelsUsesReadPool(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "outbox-reader.db")
	cfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 2}
	handle, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Error(err)
		}
	})
	store := db.New(handle)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	ch, err := store.EnsureChannel(t.Context(), "mock", "outbox-reader")
	if err != nil {
		t.Fatal(err)
	}
	task := &model.Outbox{Name: "broadcast", Subject: "usr-owner"}
	if _, err := store.CreateOutbox(t.Context(), task, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s1"}}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
		t.Fatal(err)
	}
	err = handle.Write().WithContext(t.Context()).Transaction(func(_ *gorm.DB) error {
		readCtx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		channels, err := store.PendingOutboxChannels(readCtx)
		if err != nil {
			return err
		}
		if !slices.Equal(channels, []string{string(ch.ID)}) {
			t.Fatalf("pending channels = %v, want [%s]", channels, ch.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("PendingOutboxChannels blocked on write pool: %v", err)
	}
}
