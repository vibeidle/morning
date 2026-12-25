package outbox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestProbeP6P9ActiveGroupEditProtectionABAAndZero409Approve verifies active-group edit protection and ABA conflict detection:
// 20 in-place principal edits interleaved with 3 new Run arrivals keep 1 principal working candidate,
// never increment parent revision, reject stale PUTs and post-undo ABA replays with 409, and approve on the first try.
func TestProbeP6P9ActiveGroupEditProtectionABAAndZero409Approve(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "p6p9")
		var sentText string
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			if len(r.Contents) > 0 {
				sentText = r.Contents[0].Content
			}
			return sentResult(r, "sent-p6"), nil
		})
		svc := newTestService(t, store, source)
		svc.SetAccounts(&automationAccounts{principal: auth.Principal{Subject: "usr-test", Kind: auth.LocalAdmin}})

		trigger := model.OutboxTrigger{ChannelID: string(ch), SessionID: "busy-group", MessageID: "m1"}
		makeRunDraft := func(text string) model.OutboxDraft {
			d := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "busy-group"}}, text)
			d.AuthorKind = model.OutboxAuthorRun
			d.AuthorID = "run-1"
			d.AutomationID = "auto-p6"
			d.Reason = "auto reply"
			d.Trigger = trigger
			return d
		}

		task, err := svc.CreateTask(ctx, makeRunDraft("initial run reply"))
		if err != nil {
			t.Fatal(err)
		}
		initialRev := task.Revision
		if initialRev != 1 {
			t.Fatalf("initial revision = %d, want 1", initialRev)
		}

		working, err := svc.AddCandidate(ctx, task.ID, textContents("edit-0"), "", model.OutboxAuthorPrincipal, "usr-editor")
		if err != nil {
			t.Fatalf("AddCandidate: %v", err)
		}
		if working.Position != 1 || working.EditVersion != 1 || working.ContentDigest == "" {
			t.Fatalf("unexpected working candidate: %+v", working)
		}

		workingAgain, err := svc.AddCandidate(ctx, task.ID, textContents("ignored"), "dup", model.OutboxAuthorPrincipal, "usr-editor")
		if err != nil {
			t.Fatalf("second AddCandidate: %v", err)
		}
		if workingAgain.Position != working.Position || workingAgain.ContentDigest != working.ContentDigest {
			t.Fatalf("expected idempotent working candidate pos=%d digest=%s, got pos=%d digest=%s",
				working.Position, working.ContentDigest, workingAgain.Position, workingAgain.ContentDigest)
		}

		digest0 := working.ContentDigest
		afterA, err := svc.UpdateCandidate(ctx, task.ID, working.Position, "usr-editor", textContents("edit-A"), "", digest0, nil)
		if err != nil {
			t.Fatalf("edit-0 -> edit-A: %v", err)
		}
		afterUndo, err := svc.UpdateCandidate(ctx, task.ID, working.Position, "usr-editor", textContents("edit-0"), "", afterA.ContentDigest, nil)
		if err != nil {
			t.Fatalf("edit-A -> edit-0 (undo): %v", err)
		}
		if afterUndo.ContentDigest == digest0 {
			t.Fatalf("ABA vulnerability: undo reproduced identical digest %s", digest0)
		}
		if _, err := svc.UpdateCandidate(ctx, task.ID, working.Position, "usr-editor", textContents("stale-overwrite"), "", digest0, nil); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("replayed stale PUT after undo err = %v, want ErrConflict", err)
		}

		curDigest := afterUndo.ContentDigest
		staleDigest := afterA.ContentDigest
		for i := 1; i <= 20; i++ {
			if i == 5 || i == 11 || i == 17 {
				runTask, err := svc.CreateTask(ctx, makeRunDraft(fmt.Sprintf("newer run %d", i)))
				if err != nil {
					t.Fatalf("interleaved run %d: %v", i, err)
				}
				if runTask.ID != task.ID {
					t.Fatalf("interleaved run %d created new task %s instead of appending to protected draft %s", i, runTask.ID, task.ID)
				}
			}
			updated, err := svc.UpdateCandidate(ctx, task.ID, working.Position, "usr-editor", textContents(fmt.Sprintf("edit-%d", i)), "", curDigest, nil)
			if err != nil {
				t.Fatalf("edit %d failed: %v", i, err)
			}
			curDigest = updated.ContentDigest
		}

		if _, err := svc.UpdateCandidate(ctx, task.ID, working.Position, "usr-editor", textContents("lagging"), "", staleDigest, nil); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("lagging stale PUT err = %v, want ErrConflict", err)
		}

		detail, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.Status != model.OutboxStatusDraft || detail.Task.Revision != initialRev {
			t.Fatalf("draft state drifted: status=%s rev=%d want draft rev=%d", detail.Task.Status, detail.Task.Revision, initialRev)
		}
		principalCount, runCount := 0, 0
		for _, c := range detail.Candidates {
			if c.AuthorKind == model.OutboxAuthorPrincipal {
				principalCount++
			} else {
				runCount++
			}
		}
		if principalCount != 1 || runCount != 4 {
			t.Fatalf("candidate counts principal=%d run=%d, want 1 and 4", principalCount, runCount)
		}

		if _, err := svc.ApproveTask(ctx, task.ID, model.OutboxApproveInput{
			ExpectedRevision: initialRev,
			RequestID:        "req-bad-digest",
			CandidateIndex:   working.Position,
			CandidateDigest:  staleDigest,
			Approver:         "usr-editor",
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("approve with stale digest err = %v, want ErrConflict", err)
		}

		approveIn := model.OutboxApproveInput{
			ExpectedRevision: initialRev,
			RequestID:        "req-approve-p6",
			CandidateIndex:   working.Position,
			CandidateDigest:  curDigest,
			Approver:         "usr-editor",
		}
		approved, err := svc.ApproveTask(ctx, task.ID, approveIn)
		if err != nil {
			t.Fatalf("first approve failed: %v", err)
		}
		if approved.Status != model.OutboxStatusPending || approved.Revision != initialRev+1 {
			t.Fatalf("unexpected approved task: %+v", approved)
		}

		replayed, err := svc.ApproveTask(ctx, task.ID, approveIn)
		if err != nil || replayed.ID != approved.ID || replayed.Revision != approved.Revision {
			t.Fatalf("idempotent approve replay failed: %+v %v", replayed, err)
		}

		diffIn := approveIn
		diffIn.CandidateIndex = 0
		if _, err := svc.ApproveTask(ctx, task.ID, diffIn); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("approve replay with different payload err = %v, want ErrConflict", err)
		}

		drain(t, svc, ch)
		waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
		if sentText != "edit-20" {
			t.Fatalf("delivered text = %q, want %q", sentText, "edit-20")
		}
	})
}

// TestRunCandidateCapSetsHasNewerDraftWithoutCanceling verifies cap=10 on protected draft.
func TestRunCandidateCapSetsHasNewerDraftWithoutCanceling(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "cap10")
		svc := newTestService(t, store, nil)
		trigger := model.OutboxTrigger{ChannelID: string(ch), SessionID: "busy", MessageID: "m1"}
		makeRun := func(n int) model.OutboxDraft {
			d := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "busy"}}, fmt.Sprintf("run-%d", n))
			d.AuthorKind = model.OutboxAuthorRun
			d.AuthorID = "run-cap"
			d.AutomationID = "auto-cap"
			d.Reason = "auto"
			d.Trigger = trigger
			return d
		}
		task, err := svc.CreateTask(ctx, makeRun(1))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AddCandidate(ctx, task.ID, textContents("user-edit"), "", model.OutboxAuthorPrincipal, "usr-1"); err != nil {
			t.Fatal(err)
		}
		for i := 2; i <= 11; i++ {
			got, err := svc.CreateTask(ctx, makeRun(i))
			if err != nil {
				t.Fatalf("run %d: %v", i, err)
			}
			if got.ID != task.ID {
				t.Fatalf("run %d created separate task %s", i, got.ID)
			}
		}
		detail, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.Status != model.OutboxStatusDraft || !detail.Task.HasNewerDraft || detail.Task.Revision != 1 {
			t.Fatalf("expected draft with hasNewerDraft=true rev=1, got %+v", detail.Task)
		}
		runCount := 0
		for _, c := range detail.Candidates {
			if c.AuthorKind != model.OutboxAuthorPrincipal {
				runCount++
			}
		}
		if runCount != 10 {
			t.Fatalf("run candidate count = %d, want 10", runCount)
		}
	})
}

// TestMultiTargetRejectsReplyAndMentions verifies C8 across create, edit, and approve.
func TestMultiTargetRejectsReplyAndMentions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "c8")
		svc := newTestService(t, store, nil)
		twoTargets := []model.OutboxTarget{{ChannelID: string(ch), SessionID: "r1"}, {ChannelID: string(ch), SessionID: "r2"}}

		d := draftInput(twoTargets, "hi")
		d.Candidates[0].Contents[0].ReplyToMessageID = "msg-1"
		if _, err := svc.CreateTask(ctx, d); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("create multi-target with replyTo err = %v, want ErrInvalidArgument", err)
		}
		d2 := draftInput(twoTargets, "hi")
		d2.Candidates[0].Contents[0].Mentions = []base.Mention{{ContactID: "u1"}}
		if _, err := svc.CreateTask(ctx, d2); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("create multi-target with mentions err = %v, want ErrInvalidArgument", err)
		}

		clean, err := svc.CreateTask(ctx, draftInput(twoTargets, "clean"))
		if err != nil {
			t.Fatal(err)
		}
		withReply := []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "x", ReplyToMessageID: "msg-1"}}
		if _, err := svc.AddCandidate(ctx, clean.ID, withReply, "", model.OutboxAuthorPrincipal, "usr-2"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("addCandidate multi-target with replyTo err = %v, want ErrInvalidArgument", err)
		}
	})
}

// TestOutcomeUnknownBlocksRetryAndResolveWorks verifies M8/R8 online & restart outcome_unknown and resolve API.
func TestOutcomeUnknownBlocksRetryAndResolveWorks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "m8")
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return channelclient.SendResp{}, errors.ErrDeadlineExceeded.New("network timeout")
		})
		svc := newTestService(t, store, source)
		svc.SetAccounts(&automationAccounts{principal: auth.Principal{Subject: "usr-test", Kind: auth.LocalAdmin}})

		d := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "item0")
		d.Candidates[0].Contents = []model.OutboxContentItem{
			{Type: base.MessageTypeText, Content: "part-0"},
			{Type: base.MessageTypeText, Content: "part-1"},
			{Type: base.MessageTypeText, Content: "part-2"},
		}
		d.Requested = model.OutboxRequestedSend
		d.Authorized = true
		task, err := svc.CreateTask(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		drain(t, svc, ch)
		waitTaskStatus(t, svc, task.ID, model.OutboxStatusFailed)

		detail, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !detail.Targets[0].OutcomeUnknown {
			t.Fatalf("expected outcome_unknown=true after timeout, got false")
		}
		if _, err := svc.RetryTask(ctx, task.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("RetryTask on outcome_unknown err = %v, want ErrConflict", err)
		}

		res, err := svc.ResolveTask(ctx, task.ID, model.OutboxResolveInput{
			Action:                 model.OutboxResolveCreateRemainingDraft,
			RequestID:              "res-1",
			SelectedContentIndexes: []int{1, 2},
			Note:                   "confirmed part-0 arrived",
			Actor:                  "local_admin",
			Subject:                "local_admin",
		})
		if err != nil {
			t.Fatalf("ResolveTask create_remaining_draft: %v", err)
		}
		if res.Task.ResolvedAt == nil || res.Draft == nil || res.Draft.Status != model.OutboxStatusDraft {
			t.Fatalf("unexpected resolve result: %+v", res)
		}
		draftDetail, err := svc.GetTaskWithTargets(ctx, res.Draft.ID)
		if err != nil {
			t.Fatal(err)
		}
		items, err := draftDetail.Candidates[0].Contents.Decode[[]model.OutboxContentItem]()
		if err != nil || len(items) != 2 || items[0].Content != "part-1" || items[1].Content != "part-2" {
			t.Fatalf("remaining draft contents = %+v, err=%v", items, err)
		}

		task2, err := svc.CreateTask(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ClaimOutboxNext(ctx, string(ch)); err != nil {
			t.Fatal(err)
		}
		if err := store.InterruptOutbox(ctx); err != nil {
			t.Fatal(err)
		}
		detail2, err := svc.GetTaskWithTargets(ctx, task2.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail2.Targets[0].Status != model.OutboxTargetStatusFailed || !detail2.Targets[0].OutcomeUnknown {
			t.Fatalf("InterruptOutbox did not set outcome_unknown=true: %+v", detail2.Targets[0])
		}
		if _, err := svc.RetryTask(ctx, task2.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("RetryTask after InterruptOutbox err = %v, want ErrConflict", err)
		}
		res2, err := svc.ResolveTask(ctx, task2.ID, model.OutboxResolveInput{
			Action:    model.OutboxResolveMarkResolved,
			RequestID: "res-2",
			Note:      "verified manually",
			Actor:     "local_admin",
			Subject:   "local_admin",
		})
		if err != nil || res2.Task.ResolvedAt == nil {
			t.Fatalf("ResolveTask mark_resolved: %+v %v", res2, err)
		}
		res2Replay, err := svc.ResolveTask(ctx, task2.ID, model.OutboxResolveInput{
			Action:    model.OutboxResolveMarkResolved,
			RequestID: "res-2",
			Note:      "verified manually",
			Actor:     "local_admin",
			Subject:   "local_admin",
		})
		if err != nil || res2Replay.Task.ResolveRequestID != "res-2" {
			t.Fatalf("ResolveTask idempotent replay failed: %+v %v", res2Replay, err)
		}
		_ = time.Now()
	})
}
