package outbox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestM7DifferentRecipientTargetsNeverMergeIntoProtectedDraft verifies M7:
// Under the same trigger source and automation, drafts targeting different recipient sessions,
// subsessions, or anchors MUST NOT merge into an existing protected draft; only exact target-set matches merge.
func TestM7DifferentRecipientTargetsNeverMergeIntoProtectedDraft(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "m7-ch")
		svc := newTestService(t, store, newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent"), nil
		}))
		svc.SetAccounts(&automationAccounts{principal: auth.Principal{Subject: "usr-m7", Kind: auth.LocalAdmin}})

		trigger := model.OutboxTrigger{ChannelID: string(ch), SessionID: "busy-group", MessageID: "m1"}
		makeDraft := func(targets []model.OutboxTarget, text string) model.OutboxDraft {
			d := draftInput(targets, text)
			d.AuthorKind = model.OutboxAuthorRun
			d.AuthorID = "run-m7"
			d.AutomationID = "auto-m7"
			d.Reason = "auto reply"
			d.Trigger = trigger
			return d
		}

		first, err := svc.CreateTask(ctx, makeDraft([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "busy-group"}}, "draft for busy-group"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AddCandidate(ctx, first.ID, textContents("human edit busy-group"), "", model.OutboxAuthorPrincipal, "usr-m7"); err != nil {
			t.Fatal(err)
		}

		second, err := svc.CreateTask(ctx, makeDraft([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "another-room"}}, "draft for another-room"))
		if err != nil {
			t.Fatalf("CreateTask for another-room failed: %v", err)
		}
		if second.ID == first.ID {
			t.Fatalf("M7 violation: another-room draft was merged into busy-group draft %s", first.ID)
		}
		firstDetail, err := svc.GetTaskWithTargets(ctx, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(firstDetail.Targets) != 1 || firstDetail.Targets[0].SessionID != "busy-group" || len(firstDetail.Candidates) != 2 {
			t.Fatalf("M7 violation: first draft corrupted: targets=%+v candidates=%d", firstDetail.Targets, len(firstDetail.Candidates))
		}
		secondDetail, err := svc.GetTaskWithTargets(ctx, second.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(secondDetail.Targets) != 1 || secondDetail.Targets[0].SessionID != "another-room" {
			t.Fatalf("M7 violation: second draft targets=%+v, want [another-room]", secondDetail.Targets)
		}

		third, err := svc.CreateTask(ctx, makeDraft([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "busy-group", SubsessionID: "thread-9"}}, "draft for thread-9"))
		if err != nil {
			t.Fatalf("CreateTask for thread-9 failed: %v", err)
		}
		if third.ID == first.ID {
			t.Fatalf("M7 violation: subsession thread-9 draft merged into top-level busy-group draft %s", first.ID)
		}

		fourth, err := svc.CreateTask(ctx, makeDraft([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "busy-group"}}, "second run for busy-group"))
		if err != nil {
			t.Fatalf("CreateTask for same busy-group failed: %v", err)
		}
		if fourth.ID != first.ID {
			t.Fatalf("expected identical target-set draft to append to protected %s, got %s", first.ID, fourth.ID)
		}
	})
}

// TestM8DirectAddCandidateEnforces10RunCapAndHighPositionApprove verifies M8:
// Direct AddCandidate enforces MaxRunOutboxCandidates=10 for AuthorKind=="run", ignores non-run authors in that count,
// sets has_newer_draft=true without incrementing revision, and allows approving a working candidate at position > 9.
func TestM8DirectAddCandidateEnforces10RunCapAndHighPositionApprove(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "m8-ch")
		svc := newTestService(t, store, newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent-m8"), nil
		}))
		svc.SetAccounts(&automationAccounts{principal: auth.Principal{Subject: "usr-m8", Kind: auth.LocalAdmin}})

		d := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room-m8"}}, "run-0")
		d.AuthorKind = model.OutboxAuthorRun
		d.AuthorID = "run-0"
		d.AutomationID = "auto-m8"
		d.Reason = "auto"
		task, err := svc.CreateTask(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		initialRev := task.Revision

		if _, err := svc.AddCandidate(ctx, task.ID, textContents("chat-suggestion"), "", model.OutboxAuthorChatTurn, "turn-1"); err != nil {
			t.Fatal(err)
		}

		for i := 1; i <= 12; i++ {
			if _, err := svc.AddCandidate(ctx, task.ID, textContents(fmt.Sprintf("run-%d", i)), "", model.OutboxAuthorRun, fmt.Sprintf("run-%d", i)); err != nil {
				t.Fatalf("AddCandidate(run-%d): %v", i, err)
			}
		}

		working, err := svc.AddCandidate(ctx, task.ID, textContents("human final at pos 11"), "", model.OutboxAuthorPrincipal, "usr-m8")
		if err != nil {
			t.Fatalf("AddCandidate(principal): %v", err)
		}

		detail, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		runCount, principalCount, chatCount := 0, 0, 0
		for _, c := range detail.Candidates {
			switch c.AuthorKind {
			case model.OutboxAuthorRun:
				runCount++
			case model.OutboxAuthorPrincipal:
				principalCount++
			case model.OutboxAuthorChatTurn:
				chatCount++
			}
		}
		if runCount != int(db.MaxRunOutboxCandidates) {
			t.Fatalf("M8 violation: run candidate count = %d, want %d (total=%d)", runCount, db.MaxRunOutboxCandidates, len(detail.Candidates))
		}
		if principalCount != 1 || chatCount != 1 {
			t.Fatalf("expected 1 principal and 1 chat_turn candidate, got principal=%d chat=%d", principalCount, chatCount)
		}
		if !detail.Task.HasNewerDraft {
			t.Fatalf("M8 violation: expected hasNewerDraft=true after exceeding 10 run candidates")
		}
		if detail.Task.Revision != initialRev {
			t.Fatalf("M8 violation: revision drifted from %d to %d", initialRev, detail.Task.Revision)
		}
		if working.Position <= 9 {
			t.Fatalf("expected principal working candidate at position > 9, got %d", working.Position)
		}

		approved, err := svc.ApproveTask(ctx, task.ID, model.OutboxApproveInput{
			ExpectedRevision: initialRev,
			RequestID:        "req-m8-approve",
			CandidateIndex:   working.Position,
			CandidateDigest:  working.ContentDigest,
			Approver:         "usr-m8",
		})
		if err != nil {
			t.Fatalf("ApproveTask at position %d failed: %v", working.Position, err)
		}
		if approved.SelectedCandidate == nil || *approved.SelectedCandidate != working.Position {
			t.Fatalf("approved selectedCandidate=%v, want %d", approved.SelectedCandidate, working.Position)
		}
	})
}

// TestM14StatusTransitionsIncrementRevisionAndApproveReplayReturnsFirstReceipt verifies M14:
//  1. State transitions (recalcOutbox and scheduled->pending) increment outbox.revision.
//  2. Replaying ApproveTask with the same principal, requestID, and payload after delivery drained to done
//     returns the exact first approval receipt (status=pending, initial approved revision), while GET returns
//     the latest terminal state with a strictly higher revision, and repeating replay does not bump revision.
func TestM14StatusTransitionsIncrementRevisionAndApproveReplayReturnsFirstReceipt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "m14-ch")
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent-m14"), nil
		})
		svc := newTestService(t, store, source)
		svc.SetAccounts(&automationAccounts{principal: auth.Principal{Subject: "usr-m14", Kind: auth.LocalAdmin}})

		d := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room-m14"}}, "hello m14")
		d.AuthorKind = model.OutboxAuthorRun
		d.AuthorID = "run-m14"
		d.Reason = "auto"
		task, err := svc.CreateTask(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		detail0, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}

		approveIn := model.OutboxApproveInput{
			ExpectedRevision: detail0.Task.Revision,
			RequestID:        "req-m14-approve",
			CandidateIndex:   0,
			CandidateDigest:  detail0.Candidates[0].ContentDigest,
			Approver:         "usr-m14",
		}
		firstReceipt, err := svc.ApproveTask(ctx, task.ID, approveIn)
		if err != nil {
			t.Fatalf("first ApproveTask: %v", err)
		}
		if firstReceipt.Status != model.OutboxStatusPending || firstReceipt.Revision != detail0.Task.Revision+1 {
			t.Fatalf("unexpected first approval receipt: status=%s rev=%d", firstReceipt.Status, firstReceipt.Revision)
		}

		drain(t, svc, ch)

		afterDrain, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterDrain.Task.Status != model.OutboxStatusDone {
			t.Fatalf("expected drained outbox status=done, got %s", afterDrain.Task.Status)
		}
		if afterDrain.Task.Revision <= firstReceipt.Revision {
			t.Fatalf("M14 violation: revision did not advance on pending->running->done transition (approved=%d drained=%d)", firstReceipt.Revision, afterDrain.Task.Revision)
		}

		replayed, err := svc.ApproveTask(ctx, task.ID, approveIn)
		if err != nil {
			t.Fatalf("replay ApproveTask: %v", err)
		}
		if replayed.Status != firstReceipt.Status || replayed.Revision != firstReceipt.Revision || replayed.DoneCount != firstReceipt.DoneCount {
			t.Fatalf("M14 violation: approve replay returned mutated state status=%s rev=%d done=%d, want first receipt status=%s rev=%d done=%d",
				replayed.Status, replayed.Revision, replayed.DoneCount, firstReceipt.Status, firstReceipt.Revision, firstReceipt.DoneCount)
		}

		afterReplay, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterReplay.Task.Revision != afterDrain.Task.Revision || afterReplay.Task.Status != model.OutboxStatusDone {
			t.Fatalf("M14 violation: replay mutated revision from %d to %d", afterDrain.Task.Revision, afterReplay.Task.Revision)
		}

		past := sqltype.NormalizeTime(time.Now().Add(-time.Minute))
		candJSON, _ := sqltype.EncodeJSON(textContents("sched-m14"))
		sched := &model.Outbox{
			Requested:   model.OutboxRequestedSend,
			Status:      model.OutboxStatusScheduled,
			ScheduledAt: &past,
			AuthorKind:  model.OutboxAuthorPrincipal,
			AuthorID:    "usr-m14",
		}
		if _, err := store.CreateOutbox(ctx, sched, []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room-sched"}}, []model.OutboxCandidate{{Contents: candJSON}}); err != nil {
			t.Fatal(err)
		}
		revBeforeAdmit := sched.Revision
		claimed, err := store.ClaimOutboxNext(ctx, string(ch))
		if err != nil || claimed == nil {
			t.Fatalf("ClaimNextOutbox scheduled: %v", err)
		}
		afterAdmit, err := store.OutboxTask(ctx, sched.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterAdmit.Revision <= revBeforeAdmit {
			t.Fatalf("M14 violation: scheduled->pending->running did not advance revision: before=%d after=%d", revBeforeAdmit, afterAdmit.Revision)
		}
	})
}
