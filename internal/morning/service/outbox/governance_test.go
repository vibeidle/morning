package outbox

import (
	"context"
	"encoding/json/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// draftInput constructs a user draft input independent of the default project.
func draftInput(targets []model.OutboxTarget, texts ...string) model.OutboxDraft {
	candidates := make([]model.OutboxCandidateDraft, len(texts))
	for i, text := range texts {
		candidates[i] = model.OutboxCandidateDraft{Contents: textContents(text)}
	}
	return model.OutboxDraft{
		Targets:    targets,
		Candidates: candidates,
		Requested:  model.OutboxRequestedDraft,
		AuthorKind: model.OutboxAuthorPrincipal,
		AuthorID:   "usr-test",
		Subject:    "usr-test",
	}
}

// approve approves the specified candidate without excluding targets.
func approve(t *testing.T, svc *Service, id string, candidate int64) *model.Outbox {
	t.Helper()
	task, err := svc.ApproveTask(t.Context(), id, model.OutboxApproveInput{CandidateIndex: candidate, Approver: "usr-approver"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestAutomaticSendsStayQueued(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "automatic-queue")
		svc := newTestService(t, store, nil)
		for range 20 {
			draft := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "hello")
			draft.Requested, draft.AuthorKind, draft.Reason, draft.Authorized = model.OutboxRequestedSend, model.OutboxAuthorRun, "automatic reply", true
			task, err := svc.CreateTask(t.Context(), draft)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status != model.OutboxStatusPending || task.HoldReason != "" || task.SelectedCandidate == nil {
				t.Fatalf("automatic send was held instead of queued: %+v", task)
			}
		}
	})
}

func TestEvaluatePolicyDraftAlwaysForcesDraft(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "policy-draft")
		svc := newTestService(t, store, nil)

		draft := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "hello")
		draft.Requested = model.OutboxRequestedSend
		draft.HoldReason = model.OutboxHoldPolicyDraft
		draft.AuthorKind = model.OutboxAuthorRun
		draft.Authorized = true
		draft.Reason = "standard downgrade"
		task, err := svc.CreateTask(t.Context(), draft)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != model.OutboxStatusDraft || task.HoldReason != model.OutboxHoldPolicyDraft || task.SelectedCandidate != nil {
			t.Fatalf("policy_draft was not forced to draft: %+v", task)
		}
		if claimed, err := store.ClaimOutboxNext(t.Context(), string(ch)); err != nil || claimed != nil {
			t.Fatalf("policy_draft entered send queue: %+v %v", claimed, err)
		}

		draft2 := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room2"}}, "hi")
		draft2.Requested = model.OutboxRequestedDraft
		draft2.HoldReason = ""
		task2, err := svc.CreateTask(t.Context(), draft2)
		if err != nil {
			t.Fatal(err)
		}
		if task2.Status != model.OutboxStatusDraft || task2.HoldReason != model.OutboxHoldApprovalRequired {
			t.Fatalf("draft did not yield approval_required: %+v", task2)
		}
	})
}

// TestDraftSurvivesInitialize verifies that reinitialization leaves drafts unclaimable and that the same source can send after approval.
func TestDraftSurvivesInitialize(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "draft-restart")
		var calls atomic.Int64
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			calls.Add(1)
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		task, err := svc.CreateTask(t.Context(), draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "s1"}, {ChannelID: string(ch), SessionID: "s2"}}, "hello"))
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != model.OutboxStatusDraft || task.HoldReason != model.OutboxHoldApprovalRequired {
			t.Fatalf("draft not held: %+v", task)
		}
		if err := svc.Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
		stored, err := svc.GetTask(t.Context(), task.ID)
		if err != nil || stored.Status != model.OutboxStatusDraft || stored.HoldReason != model.OutboxHoldApprovalRequired {
			t.Fatalf("restart changed the draft: %+v %v", stored, err)
		}
		if claimed, err := store.ClaimOutboxNext(t.Context(), string(ch)); err != nil || claimed != nil {
			t.Fatalf("draft target was claimed: %+v %v", claimed, err)
		}
		if channels, err := store.PendingOutboxChannels(t.Context()); err != nil || len(channels) != 0 {
			t.Fatalf("draft exposed as pending: %v %v", channels, err)
		}
		drain(t, svc, ch)
		if calls.Load() != 0 {
			t.Fatalf("draft reached the source %d times", calls.Load())
		}
		approve(t, svc, task.ID, 0)
		drain(t, svc, ch)
		if calls.Load() != 2 {
			t.Fatalf("approved draft reached the source %d times, want 2", calls.Load())
		}
		waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
	})
}

// TestApproveTwiceOnlyOnce verifies that approval takes effect once and a second approval returns a conflict.
func TestApproveTwiceOnlyOnce(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "approve-twice")
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		task, err := svc.CreateTask(t.Context(), draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "s1"}}, "hello"))
		if err != nil {
			t.Fatal(err)
		}
		approved := approve(t, svc, task.ID, 0)
		if approved.Status != model.OutboxStatusPending || approved.SelectedCandidate == nil || *approved.SelectedCandidate != 0 ||
			approved.ApprovedBy != "usr-approver" || approved.ApprovedAt == nil || approved.HoldReason != "" {
			t.Fatalf("approval did not write the effective state: %+v", approved)
		}
		if _, err := svc.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{CandidateIndex: 0, Approver: "usr-other"}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("second approval was accepted: %v", err)
		}
		if _, err := svc.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{CandidateIndex: 3, Approver: "usr-other"}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("out-of-range candidate reported the wrong error: %v", err)
		}
	})
}

// TestSupersededDraftIsCanceled verifies that a new record from the same author and trigger session supersedes the old draft.
func TestSupersededDraftIsCanceled(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "supersede")
		publisher := &recordingPublisher{}
		svc := newTestServiceWith(t, store, nil, publisher)
		trigger := model.OutboxTrigger{ChannelID: string(ch), SessionID: "room", MessageID: "msg-1"}
		old := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}, {ChannelID: string(ch), SessionID: "other"}}, "first")
		old.AuthorKind = model.OutboxAuthorRun
		old.AuthorID = "run-1"
		old.Reason = "first attempt"
		old.AutomationID = "auto-1"
		old.Trigger = trigger
		first, err := svc.CreateTask(t.Context(), old)
		if err != nil {
			t.Fatal(err)
		}
		next := old
		next.Candidates = []model.OutboxCandidateDraft{{Contents: textContents("second")}}
		second, err := svc.CreateTask(t.Context(), next)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := svc.GetTask(t.Context(), first.ID)
		if err != nil || stored.Status != model.OutboxStatusCanceled || stored.CancelReason != model.OutboxCancelSuperseded || stored.CanceledCount != 2 {
			t.Fatalf("superseded draft state: %+v %v", stored, err)
		}
		targets := targetsOf(t, svc, first.ID)
		for _, target := range targets {
			if target.Status != model.OutboxTargetStatusCanceled || target.CancelReason != model.OutboxCancelSuperseded {
				t.Fatalf("superseded target kept its state: %+v", targets)
			}
		}
		if superseded, err := svc.GetTask(t.Context(), second.ID); err != nil || superseded.Status != model.OutboxStatusDraft {
			t.Fatalf("new record was replaced too: %+v %v", superseded, err)
		}
		if got := len(publisher.payloads(event.OutboxFinished)); got != 1 {
			t.Fatalf("supersede did not publish one outbox.finished: %d", got)
		}
	})
}

// TestApproveExcludedTargetsCountAsCanceled verifies aggregation over remaining targets and cancellation counts after excluding targets.
func TestApproveExcludedTargetsCountAsCanceled(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "exclude")
		var sentMu sync.Mutex
		var sent []string
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			sentMu.Lock()
			sent = append(sent, r.SessionID)
			sentMu.Unlock()
			if r.SessionID == "bad" {
				return sentResult(r, "possibly-sent"), errors.ErrUpstream
			}
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		task, err := svc.CreateTask(t.Context(), draftInput([]model.OutboxTarget{
			{ChannelID: string(ch), SessionID: "ok"},
			{ChannelID: string(ch), SessionID: "bad"},
			{ChannelID: string(ch), SessionID: "excluded"},
		}, "hello"))
		if err != nil {
			t.Fatal(err)
		}
		approved, err := svc.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{CandidateIndex: 0, ExcludedTargetIDs: []int64{2}, Approver: "usr-approver"})
		if err != nil {
			t.Fatal(err)
		}
		if approved.Status != model.OutboxStatusPending || approved.CanceledCount != 1 || approved.TotalCount != 3 {
			t.Fatalf("exclusion counts: %+v", approved)
		}
		drain(t, svc, ch)
		sentMu.Lock()
		actual := slices.Clone(sent)
		sentMu.Unlock()
		if !slices.Equal(actual, []string{"ok", "bad"}) {
			t.Fatalf("actual send targets = %v, want only ok and bad", actual)
		}
		final, err := svc.GetTask(t.Context(), task.ID)
		if err != nil || final.Status != model.OutboxStatusPartial || final.DoneCount != 1 || final.FailedCount != 1 || final.CanceledCount != 1 {
			t.Fatalf("aggregate after exclusion: %+v %v", final, err)
		}
		targets := targetsOf(t, svc, task.ID)
		if targets[2].Status != model.OutboxTargetStatusCanceled || targets[2].CancelReason != model.OutboxCancelUser || targets[2].CallID != "" {
			t.Fatalf("excluded target ran or lost its reason: %+v", targets[2])
		}
		if _, err := svc.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{CandidateIndex: 0, Approver: "usr-other"}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("approved task was approved again: %v", err)
		}
	})
}

// TestNeedsSelectionHoldsMultiCandidateDraft verifies that multiple candidates without authorChoice remain a draft and approval requires an explicit candidate.
func TestNeedsSelectionHoldsMultiCandidateDraft(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "selection")
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		draft := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "one", "two")
		draft.Requested = model.OutboxRequestedSend
		draft.Authorized = true
		draft.AuthorKind = model.OutboxAuthorRun
		draft.AuthorID = "run-1"
		draft.Reason = "two candidate replies"
		task, err := svc.CreateTask(t.Context(), draft)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != model.OutboxStatusDraft || task.HoldReason != model.OutboxHoldNeedsSelection || task.SelectedCandidate != nil {
			t.Fatalf("multi-candidate send without authorChoice was not held: %+v", task)
		}
		if _, err := svc.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{CandidateIndex: 2, Approver: "usr-approver"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("out-of-range candidate was approved: %v", err)
		}
		approved := approve(t, svc, task.ID, 1)
		if approved.SelectedCandidate == nil || *approved.SelectedCandidate != 1 {
			t.Fatalf("approval did not select the requested candidate: %+v", approved)
		}
	})
}

// TestAssessmentContextIsRequired verifies rejection of the entire request when assessment basis or inputs are absent.
func TestAssessmentContextIsRequired(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "assessment")
		svc := newTestService(t, store, nil)
		valid := model.OutboxAssessment{
			Scorer:     model.OutboxScorer{Kind: "agent", ID: "scorer-1"},
			Dimension:  "tone",
			Value:      0.8,
			Scale:      "0-1",
			Basis:      "matches the room tone",
			Inputs:     []string{"msg-1", "msg-2"},
			ProducedAt: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
		}
		cases := map[string]model.OutboxAssessment{
			"missing basis":  func() model.OutboxAssessment { v := valid; v.Basis = ""; return v }(),
			"missing inputs": func() model.OutboxAssessment { v := valid; v.Inputs = nil; return v }(),
			"missing scorer": func() model.OutboxAssessment { v := valid; v.Scorer.ID = ""; return v }(),
			"missing scale":  func() model.OutboxAssessment { v := valid; v.Scale = ""; return v }(),
			"missing time":   func() model.OutboxAssessment { v := valid; v.ProducedAt = time.Time{}; return v }(),
		}
		for name, assessment := range cases {
			draft := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "hello")
			draft.Candidates[0].Assessments = []model.OutboxAssessment{assessment}
			if _, err := svc.CreateTask(t.Context(), draft); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s accepted: %v", name, err)
			}
		}
		draft := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "hello")
		draft.Candidates[0].Assessments = []model.OutboxAssessment{valid}
		task, err := svc.CreateTask(t.Context(), draft)
		if err != nil {
			t.Fatal(err)
		}
		detail, err := svc.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil || len(detail.Candidates) != 1 || detail.Candidates[0].Assessments.IsSQLNull() {
			t.Fatalf("valid assessment was not stored: %+v %v", detail.Candidates, err)
		}
		assessments, err := detail.Candidates[0].Assessments.Decode[[]model.OutboxAssessment]()
		if err != nil || !reflect.DeepEqual(assessments, []model.OutboxAssessment{valid}) {
			t.Fatalf("stored assessment = %+v, %v; want %+v", assessments, err, valid)
		}
	})
}

// TestExecuteUsesSelectedCandidate verifies that execution sends only the candidate fixed at approval.
func TestExecuteUsesSelectedCandidate(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "selected-candidate")
		var sent atomic.Value
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			texts := make([]string, 0, len(r.Contents))
			for _, content := range r.Contents {
				texts = append(texts, content.Content)
			}
			sent.Store(strings.Join(texts, "|"))
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		task, err := svc.CreateTask(t.Context(), draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "first", "second"))
		if err != nil {
			t.Fatal(err)
		}
		approve(t, svc, task.ID, 1)
		drain(t, svc, ch)
		waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
		if value, _ := sent.Load().(string); value != "second" {
			t.Fatalf("executor did not send the selected candidate: %q", value)
		}
		detail, err := svc.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil || len(detail.Candidates) != 2 || detail.Task.SelectedCandidate == nil || *detail.Task.SelectedCandidate != 1 {
			t.Fatalf("selected candidate drifted: %+v %v", detail.Task, err)
		}
	})
}

// TestOutboxEvents verifies events for draft creation, terminal state, and discard, without ChannelID.
func TestOutboxEvents(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "events")
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent"), nil
		})
		publisher := &recordingPublisher{}
		svc := newTestServiceWith(t, store, source, publisher)

		draft := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "hello")
		draft.Trigger = model.OutboxTrigger{ChannelID: string(ch), SessionID: "trigger", MessageID: "msg-1"}
		held, err := svc.CreateTask(t.Context(), draft)
		if err != nil {
			t.Fatal(err)
		}
		drafted := publisher.payloads(event.OutboxDrafted)
		if len(drafted) != 1 || !strings.Contains(drafted[0], held.ID) || !strings.Contains(drafted[0], model.OutboxHoldApprovalRequired) ||
			!strings.Contains(drafted[0], `"sessionID":"trigger"`) {
			t.Fatalf("outbox.drafted payload: %v", drafted)
		}
		var draftEvent model.OutboxDrafted
		if err := json.Unmarshal([]byte(drafted[0]), &draftEvent); err != nil || draftEvent.OutboxID != held.ID || draftEvent.AuthorKind != model.OutboxAuthorPrincipal || draftEvent.AuthorID != "usr-test" || draftEvent.HoldReason != model.OutboxHoldApprovalRequired || draftEvent.SessionRef == nil || string(draftEvent.SessionRef.ChannelID) != string(ch) || draftEvent.SessionRef.SessionID != "trigger" {
			t.Fatalf("draft event fields = %+v, %v", draftEvent, err)
		}

		approve(t, svc, held.ID, 0)
		drain(t, svc, ch)
		waitTaskStatus(t, svc, held.ID, model.OutboxStatusDone)
		finished := publisher.payloads(event.OutboxFinished)
		if len(finished) != 1 || !strings.Contains(finished[0], held.ID) || !strings.Contains(finished[0], model.OutboxStatusDone) {
			t.Fatalf("outbox.finished payload: %v", finished)
		}
		var finishEvent model.OutboxFinished
		if err := json.Unmarshal([]byte(finished[0]), &finishEvent); err != nil || finishEvent.OutboxID != held.ID || finishEvent.Status != model.OutboxStatusDone || finishEvent.AuthorKind != model.OutboxAuthorPrincipal || finishEvent.RunID != "" || finishEvent.SessionRef == nil || string(finishEvent.SessionRef.ChannelID) != string(ch) || finishEvent.SessionRef.SessionID != "trigger" {
			t.Fatalf("finish event fields = %+v, %v", finishEvent, err)
		}

		discardInput := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, "later")
		discardTarget, err := svc.CreateTask(t.Context(), discardInput)
		if err != nil {
			t.Fatal(err)
		}
		discarded, err := svc.DiscardTask(t.Context(), discardTarget.ID)
		if err != nil {
			t.Fatal(err)
		}
		if discarded.Status != model.OutboxStatusCanceled || discarded.CancelReason != model.OutboxCancelUser || discarded.CanceledCount != 1 {
			t.Fatalf("discard state: %+v", discarded)
		}
		if _, err := svc.DiscardTask(t.Context(), discardTarget.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("discard was not terminal: %v", err)
		}
		if got := len(publisher.payloads(event.OutboxFinished)); got != 2 {
			t.Fatalf("discard did not publish outbox.finished: %d", got)
		}
		if err := json.Unmarshal([]byte(publisher.payloads(event.OutboxFinished)[1]), &finishEvent); err != nil || finishEvent.OutboxID != discardTarget.ID || finishEvent.Status != model.OutboxStatusCanceled || finishEvent.AuthorKind != model.OutboxAuthorPrincipal || finishEvent.RunID != "" || finishEvent.SessionRef == nil || string(finishEvent.SessionRef.ChannelID) != string(ch) || finishEvent.SessionRef.SessionID != "room" {
			t.Fatalf("discard event fields = %+v, %v", finishEvent, err)
		}
		for _, value := range publisher.values {
			if value.ChannelID != "" {
				t.Fatalf("outbox event carried a channel ID: %+v", value)
			}
		}
	})
}
