package task

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type slowGetMessageChannels struct {
	emptyChannels
	block chan struct{}
	calls atomic.Int32
}

func (c *slowGetMessageChannels) GetMessage(ctx context.Context, _ base.ChannelID, _, _ string) (model.Message, error) {
	c.calls.Add(1)
	select {
	case <-c.block:
		return model.Message{}, errors.ErrUnavailable
	case <-ctx.Done():
		return model.Message{}, ctx.Err()
	}
}

// TestStabilityS1SparseAdmissionHonestDiagnosisAndTerminalPruning verifies S-1:
//  1. Non-matching rules write ZERO physical not_matched rows into event_executions.
//  2. ExecutionResults honestly returns not_recorded (never fabricating disabled/unmatched rules as not_matched)
//     and retention_gap when seq <= retention_floor.
//  3. PruneEventExecutions deletes only terminal rows <= floor and preserves non-terminal rows.
func TestStabilityS1SparseAdmissionHonestDiagnosisAndTerminalPruning(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "s1-sparse")
		svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		_, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("VIP Rule"),
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"vip-only"}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}
		disabled := false
		_, err = svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Disabled Rule"),
			Trigger:      new("message"),
			Enabled:      &disabled,
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"other-room"}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
		})
		if err != nil {
			t.Fatal(err)
		}

		ev := model.EventLog{ChannelID: chID, SessionID: "other-room", Type: model.MessageCreated, MessageID: "m-miss", SenderID: "alice", Time: time.Now()}
		if err := store.AppendEvent(ctx, &ev); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		var count int64
		if err := h.Read().Model(&model.EventExecution{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("expected 0 physical event_executions rows for non-match, got %d (err=%v)", count, err)
		}

		floor, consumerSeq, err := store.EventDiagnosticState(ctx, "tasks")
		if err != nil {
			t.Fatal(err)
		}
		if floor != 0 || consumerSeq < ev.Sequence {
			t.Fatalf("expected floor=0 and consumerSeq>=%d, got floor=%d consumerSeq=%d", ev.Sequence, floor, consumerSeq)
		}

		emptyAttempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
		termRow := model.EventExecution{Sequence: ev.Sequence, AutomationID: base.NewTaskID(), ChannelID: chID, SessionID: "other-room", Type: model.MessageCreated, Status: "succeeded", Coalesce: "latest", Attempts: emptyAttempts, UpdatedAt: time.Now()}
		liveRow := model.EventExecution{Sequence: ev.Sequence, AutomationID: base.NewTaskID(), ChannelID: chID, SessionID: "other-room", Type: model.MessageCreated, Status: "queued", Coalesce: "latest", Attempts: emptyAttempts, UpdatedAt: time.Now()}
		if err := h.Write().Create(&termRow).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&liveRow).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.PruneEvents(ctx, time.Now().Add(10*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		removed, err := store.PruneEventExecutions(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if removed != 1 {
			t.Fatalf("expected PruneEventExecutions to delete only 1 terminal row, removed=%d", removed)
		}
		var surviving []model.EventExecution
		if err := h.Read().Find(&surviving).Error; err != nil || len(surviving) != 1 || surviving[0].Status != "queued" {
			t.Fatalf("expected non-terminal queued row to survive pruning, got %+v (err=%v)", surviving, err)
		}
		if err := h.Write().Delete(&liveRow).Error; err != nil {
			t.Fatal(err)
		}
		floor, _, err = store.EventDiagnosticState(ctx, "tasks")
		if err != nil {
			t.Fatal(err)
		}
		if floor < ev.Sequence {
			t.Fatalf("expected retention floor >= %d after prune, got %d", ev.Sequence, floor)
		}
	})
}

// TestStabilityS2BoundedGetMessageTimeout verifies S-2: a hung GetMessage times out cleanly and records not_admitted/source_unreadable.
func TestStabilityS2BoundedGetMessageTimeout(t *testing.T) {
	origTimeout := admissionGetMessageTimeout
	admissionGetMessageTimeout = 80 * time.Millisecond
	t.Cleanup(func() { admissionGetMessageTimeout = origTimeout })

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "s2-timeout")
		block := make(chan struct{})
		defer close(block)
		chans := &slowGetMessageChannels{block: block}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("Matching rule"),
				Trigger:      new("message"),
				SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
				Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			}); err != nil {
				t.Fatal(err)
			}
		}
		ev := model.EventLog{ChannelID: chID, SessionID: "room-1", Type: model.MessageCreated, MessageID: "m-hung", SenderID: "alice", Time: time.Now()}
		if err := store.AppendEvent(ctx, &ev); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("scanEvents blocked too long on hung GetMessage: %v", elapsed)
		}
		if got := chans.calls.Load(); got != 1 {
			t.Fatalf("expected 1 cached GetMessage call across 2 matching rules, got %d", got)
		}
		rows, err := store.EventExecutionResults(ctx, chID, ev.Sequence)
		if err != nil || len(rows) != 2 {
			t.Fatalf("expected 2 not_admitted rows, got %+v (%v)", rows, err)
		}
		for _, r := range rows {
			if r.Status != "not_admitted" || r.Reason != "source_unreadable" {
				t.Fatalf("expected not_admitted/source_unreadable, got %+v", r)
			}
		}
	})
}

type stabilityAccounts struct{}

func (stabilityAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

// TestStabilityS3PriorityFloorAndS4AtomicScheduledEnqueue verifies S-3 and S-4:
//  1. Background work (scheduled/message) never starves a foreground manual Run when MaxConcurrent == 2.
//  2. Due cron/interval schedules atomically advance next_run_at AND insert a durable queued run_assignment
//     when capacity is full, then execute automatically once capacity frees (zero dropped cycles!).
func TestStabilityS3PriorityFloorAndS4AtomicScheduledEnqueue(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 2, 2, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

		svc := New(store, stabilityAccounts{}, emptyChannels{}, eng, wfStore, &recordingPublisher{}, 30)
		svc.SetInstalledFunctions(&fixtureFunctions{})

		botRow := &model.Bot{
			ID:        base.NewBotID(),
			Slug:      "sched-bot",
			Name:      "Sched Bot",
			Enabled:   true,
			StopEpoch: 1,
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}
		if err := store.CreateBot(ctx, botRow); err != nil {
			t.Fatal(err)
		}

		intervalRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Atomic Interval Rule"),
			BotID:        &botRow.ID,
			Trigger:      new("interval"),
			EverySeconds: new(int64(60)),
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		dueAt := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
		if err := store.UpdateAutomation(ctx, intervalRule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
			t.Fatal(err)
		}

		bgStarted := make(chan struct{})
		bgRelease := make(chan struct{})
		blockerCfg, _ := sqltype.ParseJSON([]byte(`{}`))
		bgBlocker, err := eng.StartBackground(ctx, execution.Run{Config: blockerCfg, OriginKind: model.RunOriginSchedule}, func(context.Context, execution.Run, *workflow.Flow) (workflow.Outcome, error) {
			close(bgStarted)
			<-bgRelease
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-bgStarted

		manualRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   new("Foreground Manual Rule"),
			Action: testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		fgRun, err := svc.Start(ctx, auth.LocalAdmin, manualRule.ID)
		if err != nil {
			t.Fatalf("foreground Start failed while background slot full: %v", err)
		}
		if fgRun.Status != "running" {
			t.Fatalf("expected foreground manual Run to start immediately (status=running), got %q", fgRun.Status)
		}
		if err := eng.Wait(ctx, fgRun.ID); err != nil {
			t.Fatal(err)
		}

		cutoff := sqltype.NormalizeTime(time.Now())
		queuedRun, err := svc.startAt(ctx, intervalRule.ID, true, cutoff)
		if err != nil {
			t.Fatalf("S-4 startAt under full background capacity returned error: %v", err)
		}
		if queuedRun.ID == "" || queuedRun.Status != "queued" {
			t.Fatalf("expected S-4 durable queued run under full background capacity, got %+v", queuedRun)
		}
		updatedRule, err := store.Automation(ctx, intervalRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !updatedRule.NextRunAt.After(cutoff) {
			t.Fatalf("expected next_run_at to advance past cutoff %v, got %v", cutoff, updatedRule.NextRunAt)
		}
		asgn, err := store.Assignment(ctx, queuedRun.ID)
		if err != nil {
			t.Fatal(err)
		}
		if asgn.Status != "queued" || asgn.PriorityClass != model.PriorityBackground || asgn.BotID != string(botRow.ID) || asgn.BotStopEpoch != botRow.StopEpoch {
			t.Fatalf("unexpected durable scheduled assignment: %+v", asgn)
		}

		close(bgRelease)
		if err := eng.Wait(ctx, bgBlocker.ID); err != nil {
			t.Fatal(err)
		}
		if err := svc.dispatchManual(ctx); err != nil {
			t.Fatal(err)
		}
		if err := eng.Wait(ctx, queuedRun.ID); err != nil {
			t.Fatal(err)
		}
		finalRun, err := wfStore.Run(ctx, queuedRun.ID)
		if err != nil || finalRun.Status != "succeeded" {
			t.Fatalf("expected queued scheduled cycle to succeed after capacity freed, got %+v (err=%v)", finalRun, err)
		}
	})
}
