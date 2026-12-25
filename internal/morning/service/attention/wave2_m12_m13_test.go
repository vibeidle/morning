package attention_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/attention"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type attTestAccounts struct{}

func (attTestAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	return &auth.Principal{Subject: subject, Kind: auth.LocalAdmin}, nil
}

type countingDeferredReader struct {
	calls atomic.Int64
}

func (r *countingDeferredReader) ActiveDeferredCards(context.Context) ([]model.ActiveDeferredCard, error) {
	r.calls.Add(1)
	return nil, nil
}

// TestWave2M12ResolvedZeroWorkflowReadsAndExcludesUnresolvedUnknown verifies M12:
//  1. bucket=resolved must NEVER call workflow.db's ActiveDeferredCards (calls == 0).
//  2. Unresolved outcome_unknown and partial-delivery Outbox tasks belong in bucket=attention
//     and must NOT leak into bucket=resolved until resolved_at is set.
func TestWave2M12ResolvedZeroWorkflowReadsAndExcludesUnresolvedUnknown(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		ch, err := store.EnsureChannel(ctx, "discord", "m12-acct")
		if err != nil {
			t.Fatal(err)
		}
		obSvc := outbox.New(store, nil, time.Second, nil)

		makeTask := func(name string) model.Outbox {
			t.Helper()
			task, err := obSvc.CreateTask(ctx, model.OutboxDraft{
				Name:       name,
				Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-1"}},
				Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: name}}}},
				Requested:  model.OutboxRequestedDraft,
				Reason:     name,
				AuthorKind: model.OutboxAuthorRun,
				AuthorID:   string(base.NewRunID()),
				Authorized: true,
				Subject:    auth.LocalAdmin,
			})
			if err != nil {
				t.Fatal(err)
			}
			return *task
		}

		unknownTask := makeTask("Unknown Send")
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", unknownTask.ID).Updates(map[string]any{
			"status": model.OutboxStatusFailed, "updated_at": sqltype.NormalizeTime(now.Add(1 * time.Second)),
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.OutboxTarget{}).Where("outbox_id = ?", unknownTask.ID).Updates(map[string]any{
			"status": model.OutboxTargetStatusFailed, "outcome_unknown": true,
		}).Error; err != nil {
			t.Fatal(err)
		}

		partialTask := makeTask("Partial Send")
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", partialTask.ID).Updates(map[string]any{
			"status": model.OutboxStatusFailed, "updated_at": sqltype.NormalizeTime(now.Add(2 * time.Second)),
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.OutboxTarget{}).Where("outbox_id = ?", partialTask.ID).Updates(map[string]any{
			"status": model.OutboxTargetStatusFailed, "message_ids": sqltype.StringList{"msg_sent_1"},
		}).Error; err != nil {
			t.Fatal(err)
		}

		doneTask := makeTask("Done Send")
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", doneTask.ID).Updates(map[string]any{
			"status": model.OutboxStatusDone, "updated_at": sqltype.NormalizeTime(now.Add(3 * time.Second)),
		}).Error; err != nil {
			t.Fatal(err)
		}

		counter := &countingDeferredReader{}
		attSvc := attention.New(store, attTestAccounts{}, obSvc, counter)

		resolved, err := attSvc.List(ctx, auth.LocalAdmin, attention.Query{Bucket: attention.BucketResolved, Limit: 50})
		if err != nil {
			t.Fatalf("List(resolved) err = %v", err)
		}
		if got := counter.calls.Load(); got != 0 {
			t.Fatalf("M12 violation: bucket=resolved called ActiveDeferredCards %d times, want 0", got)
		}

		for _, it := range resolved.Items {
			if it.ID == unknownTask.ID || it.ID == partialTask.ID {
				t.Fatalf("M12 violation: unresolved attention task %q (%s) leaked into bucket=resolved!", it.ID, it.Title)
			}
		}
		if len(resolved.Items) != 1 || resolved.Items[0].ID != doneTask.ID {
			t.Fatalf("resolved items = %+v, want only doneTask %s", resolved.Items, doneTask.ID)
		}

		att, err := attSvc.List(ctx, auth.LocalAdmin, attention.Query{Bucket: attention.BucketAttention})
		if err != nil {
			t.Fatal(err)
		}
		seenAtt := map[string]bool{}
		for _, it := range att.Items {
			if it.Outbox != nil {
				seenAtt[it.Outbox.ID] = true
			}
		}
		if !seenAtt[unknownTask.ID] || !seenAtt[partialTask.ID] {
			t.Fatalf("expected unknownTask and partialTask in attention bucket, got %+v", seenAtt)
		}

		resAt := sqltype.NormalizeTime(now.Add(4 * time.Second))
		if err := h.Write().WithContext(ctx).Model(&model.Outbox{}).Where("id = ?", unknownTask.ID).Updates(map[string]any{
			"resolved_at": &resAt,
			"updated_at":  resAt,
		}).Error; err != nil {
			t.Fatal(err)
		}
		resolvedAfter, err := attSvc.List(ctx, auth.LocalAdmin, attention.Query{Bucket: attention.BucketResolved, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		seenRes := map[string]bool{}
		for _, it := range resolvedAfter.Items {
			seenRes[it.ID] = true
		}
		if !seenRes[unknownTask.ID] || !seenRes[doneTask.ID] || seenRes[partialTask.ID] {
			t.Fatalf("after resolving unknownTask, resolved=%+v, want unknownTask+doneTask only", seenRes)
		}
	})
}

// TestWave2M13PendingDefaultLimit500FilterBeforeTruncateAndExactCounts verifies M13:
//  1. 51 pending actions -> default List(bucket=action) returns all 51, Counts.Action=51, Truncated=false.
//  2. 503 pending actions -> default List(bucket=action) returns 500, Counts.Action=503, Truncated=true.
//  3. Only the oldest (503rd) has title containing "Oldest" -> List(bucket=action, Q="Oldest") returns 1 item,
//     Counts.Action=1, Truncated=false.
func TestWave2M13PendingDefaultLimit500FilterBeforeTruncateAndExactCounts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		baseTime := sqltype.NormalizeTime(time.Now().Add(-2 * time.Hour))
		attSvc := attention.New(store, attTestAccounts{}, nil, nil)

		insertActions := func(start, count int) {
			t.Helper()
			for i := start; i < start+count; i++ {
				title := fmt.Sprintf("Action Item %03d", i)
				if i == 0 {
					title = "Oldest Action Item 000"
				}
				ts := sqltype.NormalizeTime(baseTime.Add(time.Duration(i) * time.Second))
				_, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
					RunID:            base.NewRunID(),
					AutomationID:     base.NewTaskID(),
					ToolID:           "webhook.manage",
					ToolTitle:        title,
					DescriptorDigest: "d-m13",
					ArgsDigest:       fmt.Sprintf("args-%03d", i),
					CreatedAt:        ts,
				})
				if err != nil {
					t.Fatalf("EnqueuePendingAction #%d: %v", i, err)
				}
			}
		}

		insertActions(0, 51)
		res51, err := attSvc.List(ctx, auth.LocalAdmin, attention.Query{Bucket: attention.BucketAction})
		if err != nil {
			t.Fatal(err)
		}
		if len(res51.Items) != 51 || res51.Counts.Action != 51 || res51.Truncated {
			t.Fatalf("M13 violation (51 items): len=%d count=%d truncated=%v, want len=51 count=51 truncated=false",
				len(res51.Items), res51.Counts.Action, res51.Truncated)
		}

		insertActions(51, 503-51)
		res503, err := attSvc.List(ctx, auth.LocalAdmin, attention.Query{Bucket: attention.BucketAction})
		if err != nil {
			t.Fatal(err)
		}
		if len(res503.Items) != 500 || res503.Counts.Action != 503 || !res503.Truncated {
			t.Fatalf("M13 violation (503 items): len=%d count=%d truncated=%v, want len=500 count=503 truncated=true",
				len(res503.Items), res503.Counts.Action, res503.Truncated)
		}

		resOldest, err := attSvc.List(ctx, auth.LocalAdmin, attention.Query{Bucket: attention.BucketAction, Q: "Oldest"})
		if err != nil {
			t.Fatal(err)
		}
		if len(resOldest.Items) != 1 || resOldest.Counts.Action != 1 || resOldest.Truncated {
			t.Fatalf("M13 violation (q=Oldest on 503 items): len=%d count=%d truncated=%v, want len=1 count=1 truncated=false",
				len(resOldest.Items), resOldest.Counts.Action, resOldest.Truncated)
		}
		if resOldest.Items[0].Title != "Oldest Action Item 000" {
			t.Fatalf("expected Oldest Action Item 000, got %q", resOldest.Items[0].Title)
		}
	})
}
