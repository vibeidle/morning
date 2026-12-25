package task

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botsvc "github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func seedTestBot(t *testing.T, store *db.Store, slug string, _ int64) model.Bot {
	t.Helper()
	now := sqltype.NormalizeTime(time.Now())
	row := model.Bot{
		ID:        base.NewBotID(),
		Slug:      slug,
		Name:      slug,
		Enabled:   true,
		StopEpoch: 0,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateBot(t.Context(), &row); err != nil {
		t.Fatal(err)
	}
	return row
}

// TestM1ManualStartRejectsDisabledBotAndDisableRace verifies M1:
// 1. After DisableBot, Start must reject and leave zero new assignments.
// 2. If DisableBot commits between snapshot and AdmitAssignment (or before ClaimRun), admission/claim must reject.
func TestM1ManualStartRejectsDisabledBotAndDisableRace(t *testing.T) {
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
		botService := botsvc.New(store, eng, svc, ReconcileBotSchedule)

		botRow := seedTestBot(t, store, "m1-bot", 1)
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M1 Interval"),
			BotID:        &botRow.ID,
			Trigger:      new("interval"),
			EverySeconds: new(int64(60)),
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}

		firstRun, err := svc.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("initial Start failed: %v", err)
		}
		waitAssignment(t, store, firstRun.ID, "succeeded")

		if _, err := botService.Disable(ctx, botRow.ID); err != nil {
			t.Fatalf("DisableBot failed: %v", err)
		}

		var beforeCount int64
		if err := h.Read().Model(&model.RunAssignment{}).Where("automation_id = ?", rule.ID).Count(&beforeCount).Error; err != nil {
			t.Fatal(err)
		}
		if run, startErr := svc.Start(ctx, auth.LocalAdmin, rule.ID); startErr == nil {
			t.Fatalf("M1 violation: Start succeeded after DisableBot: run=%+v", run)
		}
		var afterCount int64
		if err := h.Read().Model(&model.RunAssignment{}).Where("automation_id = ?", rule.ID).Count(&afterCount).Error; err != nil {
			t.Fatal(err)
		}
		if afterCount != beforeCount {
			t.Fatalf("M1 violation: Start created assignment after DisableBot: before=%d after=%d", beforeCount, afterCount)
		}

		if _, err := botService.Enable(ctx, botRow.ID); err != nil {
			t.Fatalf("EnableBot failed: %v", err)
		}
		snapshotCfg, err := svc.snapshot(ctx, rule, sqltype.NormalizeTime(time.Now()), nil)
		if err != nil {
			t.Fatalf("snapshot failed: %v", err)
		}
		rawCfg, err := sqltype.EncodeJSON(snapshotCfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := botService.Disable(ctx, botRow.ID); err != nil {
			t.Fatal(err)
		}
		_, admitErr := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:            base.NewRunID(),
			AutomationID:  rule.ID,
			BotID:         string(snapshotCfg.BotID),
			BotStopEpoch:  snapshotCfg.BotStopEpoch,
			PriorityClass: model.PriorityForeground,
			Lane:          string(rule.ID),
			Subject:       snapshotCfg.Subject,
			OriginKind:    model.RunOriginAPI,
			Config:        rawCfg,
		}, nil)
		if admitErr == nil {
			t.Fatalf("M1 violation: AdmitAssignment accepted snapshot after DisableBot committed")
		}

		if _, err := botService.Enable(ctx, botRow.ID); err != nil {
			t.Fatal(err)
		}
		_, staleErr := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:            base.NewRunID(),
			AutomationID:  rule.ID,
			BotID:         string(snapshotCfg.BotID),
			BotStopEpoch:  snapshotCfg.BotStopEpoch,
			PriorityClass: model.PriorityForeground,
			Lane:          string(rule.ID),
			Subject:       snapshotCfg.Subject,
			OriginKind:    model.RunOriginAPI,
			Config:        rawCfg,
		}, nil)
		if staleErr == nil {
			t.Fatalf("M1 violation: AdmitAssignment accepted stale stop_epoch=%d after re-enable", snapshotCfg.BotStopEpoch)
		}

		staleQueued := model.RunAssignment{
			ID:            base.NewRunID(),
			AutomationID:  rule.ID,
			BotID:         string(botRow.ID),
			BotStopEpoch:  snapshotCfg.BotStopEpoch,
			PriorityClass: model.PriorityForeground,
			Lane:          string(rule.ID),
			Subject:       auth.LocalAdmin,
			OriginKind:    model.RunOriginAPI,
			Status:        "queued",
			Config:        rawCfg,
			AdmittedAt:    sqltype.NormalizeTime(time.Now()),
		}
		if err := h.Write().Create(&staleQueued).Error; err != nil {
			t.Fatal(err)
		}
		if claimed, claimErr := store.ClaimRun(ctx, string(rule.ID)); claimErr == nil {
			t.Fatalf("M1 violation: ClaimRun claimed stale stop_epoch row: %+v", claimed)
		}
	})
}

type barrierGetMessageChannels struct {
	emptyChannels
	mu       sync.Mutex
	blockID  string
	entered  chan struct{}
	release  chan struct{}
	messages map[string]model.Message
}

func (c *barrierGetMessageChannels) GetMessage(ctx context.Context, ch base.ChannelID, sess, msgID string) (model.Message, error) {
	c.mu.Lock()
	shouldBlock := msgID == c.blockID
	msg, ok := c.messages[msgID]
	c.mu.Unlock()
	if shouldBlock {
		close(c.entered)
		select {
		case <-c.release:
		case <-ctx.Done():
			return model.Message{}, ctx.Err()
		}
	}
	if !ok {
		return model.Message{}, errors.ErrNotFound
	}
	return msg, nil
}

// TestM2StopEpochZeroFastDisableReenableAndCanceledNotRequeued verifies M2:
//  1. Fresh Bot (stop_epoch == 0): block GetMessage on first event, disable then re-enable Bot, unblock ->
//     old event (frozen with epoch 0) MUST be rejected, new event (epoch 1) MUST succeed.
//  2. FinishEventAttempt MUST NOT overwrite a canceled row back to queued/retrying.
func TestM2StopEpochZeroFastDisableReenableAndCanceledNotRequeued(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m2-ch")
		now := sqltype.NormalizeTime(time.Now())
		chans := &barrierGetMessageChannels{
			blockID: "msg-old",
			entered: make(chan struct{}),
			release: make(chan struct{}),
			messages: map[string]model.Message{
				"msg-old": {ID: "msg-old", ChannelID: chID, SessionID: "room-1", SenderID: "alice", Content: "old", Type: base.MessageTypeText, Time: now},
				"msg-new": {ID: "msg-new", ChannelID: chID, SessionID: "room-1", SenderID: "alice", Content: "new", Type: base.MessageTypeText, Time: now.Add(time.Second)},
			},
		}
		fn := &fixtureFunctions{}
		svc := windowFixture(t, h, store, chans, fn, &recordingPublisher{})
		botService := botsvc.New(store, svc.engine, svc, ReconcileBotSchedule)

		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		botRow := seedTestBot(t, store, "m2-epoch0-bot", 2)
		if botRow.StopEpoch != 0 {
			t.Fatalf("expected fresh bot stop_epoch=0, got %d", botRow.StopEpoch)
		}
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M2 Msg Rule"),
			BotID:        &botRow.ID,
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}

		evOld := model.EventLog{ChannelID: chID, SessionID: "room-1", Type: model.MessageCreated, MessageID: "msg-old", SenderID: "alice", Time: now}
		if err := store.AppendEvent(ctx, &evOld); err != nil {
			t.Fatal(err)
		}

		scanDone := make(chan error, 1)
		go func() {
			scanDone <- svc.scanEvents(ctx)
		}()
		<-chans.entered

		if _, err := botService.Disable(ctx, botRow.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := botService.Enable(ctx, botRow.ID); err != nil {
			t.Fatal(err)
		}
		close(chans.release)
		if err := <-scanDone; err != nil {
			t.Fatalf("scanEvents err: %v", err)
		}

		oldRows, err := store.EventExecutionResults(ctx, chID, evOld.Sequence)
		if err != nil || len(oldRows) != 1 {
			t.Fatalf("expected 1 execution result for old event, got %+v (%v)", oldRows, err)
		}
		if oldRows[0].Status != "rejected" {
			t.Fatalf("M2 violation: old event frozen at stop_epoch=0 was accepted with status=%q (botStopEpoch=%d), want rejected", oldRows[0].Status, oldRows[0].BotStopEpoch)
		}

		evNew := model.EventLog{ChannelID: chID, SessionID: "room-1", Type: model.MessageCreated, MessageID: "msg-new", SenderID: "alice", Time: now.Add(time.Second)}
		if err := store.AppendEvent(ctx, &evNew); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatalf("scanEvents new err: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			newRows, _ := store.EventExecutionResults(ctx, chID, evNew.Sequence)
			if len(newRows) == 1 && newRows[0].Status == "succeeded" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		newRows, err := store.EventExecutionResults(ctx, chID, evNew.Sequence)
		if err != nil || len(newRows) != 1 || newRows[0].Status != "succeeded" {
			t.Fatalf("expected new event at epoch=1 to succeed, got %+v (%v)", newRows, err)
		}

		ev3 := model.EventLog{ChannelID: chID, SessionID: "room-1", Type: model.MessageCreated, MessageID: "msg-cancel", SenderID: "alice", Time: now.Add(2 * time.Second)}
		if err := store.AppendEvent(ctx, &ev3); err != nil {
			t.Fatal(err)
		}
		emptyAttempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
		evExec := model.EventExecution{
			Sequence:     ev3.Sequence,
			AutomationID: rule.ID,
			BotID:        string(botRow.ID),
			BotStopEpoch: 1,
			ChannelID:    chID,
			SessionID:    "room-1",
			Type:         model.MessageCreated,
			MessageID:    "msg-cancel",
			Coalesce:     "latest",
			Status:       "queued",
			Attempts:     emptyAttempts,
		}
		if err := store.AssignEvent(ctx, "tasks", ev3.Sequence, []model.EventExecution{evExec}); err != nil {
			t.Fatal(err)
		}
		if _, err := botService.Disable(ctx, botRow.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishEventAttempt(ctx, ev3.Sequence, rule.ID, "queued", "", model.EventAttempt{}); err != nil {
			t.Fatal(err)
		}
		res3, err := store.EventExecutionResults(ctx, chID, ev3.Sequence)
		if err != nil || len(res3) != 1 {
			t.Fatalf("EventExecutionResults(ev3) = %+v (%v)", res3, err)
		}
		if res3[0].Status != "canceled" {
			t.Fatalf("M2 violation: FinishEventAttempt overwrote canceled row to %q", res3[0].Status)
		}
		pending, err := store.PendingEventExecutions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pending {
			if p.Sequence == ev3.Sequence && p.AutomationID == rule.ID {
				t.Fatalf("M2 violation: canceled event %d re-entered PendingEventExecutions", ev3.Sequence)
			}
		}
	})
}

// TestM4DuplicateEnableDoesNotExpireDueOnceOrSkipInterval verifies M4:
// Repeated POST enable on an already-enabled Bot must be a no-op and MUST NOT expire a due once rule
// or skip a due interval rule before the scheduler scans it.
func TestM4DuplicateEnableDoesNotExpireDueOnceOrSkipInterval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		svc := windowFixture(t, h, store, emptyChannels{}, &fixtureFunctions{}, &recordingPublisher{})
		botService := botsvc.New(store, svc.engine, svc, ReconcileBotSchedule)

		botRow := seedTestBot(t, store, "m4-bot", 2)
		future := sqltype.NormalizeTime(time.Now().Add(time.Hour))
		onceRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("M4 Once"),
			BotID:   &botRow.ID,
			Trigger: new("once"),
			At:      &future,
			Action:  testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		pastDue := sqltype.NormalizeTime(time.Now().Add(-2 * time.Second))
		if err := store.UpdateAutomation(ctx, onceRule.ID, map[string]any{"at": pastDue, "next_run_at": pastDue}); err != nil {
			t.Fatal(err)
		}

		summary, err := botService.Enable(ctx, botRow.ID)
		if err != nil {
			t.Fatalf("duplicate Enable failed: %v", err)
		}
		if summary.ExpiredOnceSchedules != 0 {
			t.Fatalf("M4 violation: duplicate Enable expired %d once schedules on already-enabled Bot", summary.ExpiredOnceSchedules)
		}
		afterDup, err := store.Automation(ctx, onceRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !afterDup.Enabled || afterDup.ScheduleError != "" || !afterDup.NextRunAt.Equal(pastDue) {
			t.Fatalf("M4 violation: duplicate Enable mutated due once rule: enabled=%v scheduleError=%q nextRunAt=%v", afterDup.Enabled, afterDup.ScheduleError, afterDup.NextRunAt)
		}

		run, err := svc.startAt(ctx, onceRule.ID, true, sqltype.NormalizeTime(time.Now()))
		if err != nil || run.ID == "" {
			t.Fatalf("expected due once rule to execute once, run=%+v err=%v", run, err)
		}
		waitAssignment(t, store, run.ID, "succeeded")

		onceRule2, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("M4 Real Disabled Once"),
			BotID:   &botRow.ID,
			Trigger: new("once"),
			At:      &future,
			Action:  testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := botService.Disable(ctx, botRow.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, onceRule2.ID, map[string]any{"at": pastDue, "next_run_at": pastDue}); err != nil {
			t.Fatal(err)
		}
		reSummary, err := botService.Enable(ctx, botRow.ID)
		if err != nil {
			t.Fatal(err)
		}
		if reSummary.ExpiredOnceSchedules != 1 {
			t.Fatalf("expected real disable->enable to expire 1 once schedule, got %d", reSummary.ExpiredOnceSchedules)
		}
	})
}

// TestM11SingleSlotSameRuleMixedPriorityNoDeadlock verifies M11:
// With MaxConcurrent == 1, a background scheduled cycle queued ahead of a foreground manual Start
// on the SAME rule MUST NOT livelock; foreground takes the freed slot first, then background completes.
func TestM11SingleSlotSameRuleMixedPriorityNoDeadlock(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 1, 1, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

		svc := New(store, stabilityAccounts{}, emptyChannels{}, eng, wfStore, &recordingPublisher{}, 30)
		svc.SetInstalledFunctions(&fixtureFunctions{})

		botRow := seedTestBot(t, store, "m11-bot", 1)
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M11 Same Rule"),
			BotID:        &botRow.ID,
			Trigger:      new("interval"),
			EverySeconds: new(int64(60)),
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		dueAt := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
			t.Fatal(err)
		}

		blockerStarted := make(chan struct{})
		blockerRelease := make(chan struct{})
		emptyCfg, _ := sqltype.ParseJSON([]byte(`{}`))
		blocker, err := eng.StartBackground(ctx, execution.Run{Config: emptyCfg, OriginKind: model.RunOriginSchedule}, func(context.Context, execution.Run, *workflow.Flow) (workflow.Outcome, error) {
			close(blockerStarted)
			<-blockerRelease
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-blockerStarted

		bgRun, err := svc.startAt(ctx, rule.ID, true, sqltype.NormalizeTime(time.Now()))
		if err != nil || bgRun.ID == "" {
			t.Fatalf("scheduled enqueue failed: run=%+v err=%v", bgRun, err)
		}
		fgRun, err := svc.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil || fgRun.ID == "" {
			t.Fatalf("manual Start failed: run=%+v err=%v", fgRun, err)
		}

		if err := svc.dispatchManual(ctx); err != nil {
			t.Fatalf("pre-release dispatchManual err: %v", err)
		}
		close(blockerRelease)
		if err := eng.Wait(ctx, blocker.ID); err != nil {
			t.Fatal(err)
		}
		if err := svc.dispatchManual(ctx); err != nil {
			t.Fatalf("dispatchManual err: %v", err)
		}

		fgDone := waitAssignment(t, store, fgRun.ID, "succeeded")
		bgDone := waitAssignment(t, store, bgRun.ID, "succeeded")
		if fgDone.ClaimedAt.After(bgDone.ClaimedAt) {
			t.Fatalf("M11 violation: foreground claimed at %v after background claimed at %v", fgDone.ClaimedAt, bgDone.ClaimedAt)
		}
	})
}

// TestM12ScheduledEnqueueBackpressureAt256NoEviction verifies M12:
// EnqueueScheduledRun at queue limit (256) MUST apply backpressure (not advance next_run_at,
// not evict existing queued scheduled or manual assignments).
func TestM12ScheduledEnqueueBackpressureAt256NoEviction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 1, 1, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

		svc := New(store, stabilityAccounts{}, emptyChannels{}, eng, wfStore, &recordingPublisher{}, 30)
		svc.SetInstalledFunctions(&fixtureFunctions{})

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M12 Interval"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(60)),
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}

		blockerStarted := make(chan struct{})
		blockerRelease := make(chan struct{})
		defer close(blockerRelease)
		emptyCfg, _ := sqltype.ParseJSON([]byte(`{}`))
		if _, err := eng.StartBackground(ctx, execution.Run{Config: emptyCfg, OriginKind: model.RunOriginSchedule}, func(context.Context, execution.Run, *workflow.Flow) (workflow.Outcome, error) {
			close(blockerStarted)
			<-blockerRelease
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		<-blockerStarted

		manualRun, err := svc.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}

		baseDue := sqltype.NormalizeTime(time.Now().Add(-10 * time.Hour))
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": baseDue}); err != nil {
			t.Fatal(err)
		}
		rawCfg, _ := sqltype.EncodeJSON(model.RunConfig{Name: rule.Name, Subject: auth.LocalAdmin})
		curDue := baseDue
		var firstSchedID base.RunID
		for i := range db.EventQueueLimit - 1 {
			nextDue := sqltype.NormalizeTime(curDue.Add(time.Minute))
			asgn, enqueued, err := store.EnqueueScheduledRun(ctx, rule.ID, curDue, nextDue, 0, model.RunAssignment{
				ID:            base.NewRunID(),
				AutomationID:  rule.ID,
				PriorityClass: model.PriorityBackground,
				Lane:          string(rule.ID),
				Subject:       auth.LocalAdmin,
				OriginKind:    model.RunOriginSchedule,
				Config:        rawCfg,
			}, nil)
			if err != nil || !enqueued {
				t.Fatalf("cycle %d failed: enqueued=%v err=%v", i, enqueued, err)
			}
			if i == 0 {
				firstSchedID = asgn.ID
			}
			curDue = nextDue
		}

		overflowNext := sqltype.NormalizeTime(curDue.Add(time.Minute))
		_, overflowEnqueued, err := store.EnqueueScheduledRun(ctx, rule.ID, curDue, overflowNext, 0, model.RunAssignment{
			ID:            base.NewRunID(),
			AutomationID:  rule.ID,
			PriorityClass: model.PriorityBackground,
			Lane:          string(rule.ID),
			Subject:       auth.LocalAdmin,
			OriginKind:    model.RunOriginSchedule,
			Config:        rawCfg,
		}, nil)
		if err != nil {
			t.Fatalf("overflow EnqueueScheduledRun unexpected err: %v", err)
		}
		if overflowEnqueued {
			t.Fatalf("M12 violation: EnqueueScheduledRun succeeded past EventQueueLimit instead of applying backpressure")
		}
		gotRule, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !gotRule.NextRunAt.Equal(curDue) {
			t.Fatalf("M12 violation: next_run_at advanced from %v to %v despite queue full", curDue, gotRule.NextRunAt)
		}
		gotManual, err := store.Assignment(ctx, manualRun.ID)
		if err != nil || gotManual.Status != "queued" {
			t.Fatalf("M12 violation: manual run status=%q (err=%v), want queued (not evicted)", gotManual.Status, err)
		}
		gotFirstSched, err := store.Assignment(ctx, firstSchedID)
		if err != nil || gotFirstSched.Status != "queued" {
			t.Fatalf("M12 violation: first scheduled run status=%q (err=%v), want queued (not evicted)", gotFirstSched.Status, err)
		}
		var evictedCount int64
		if err := h.Read().Model(&model.RunAssignment{}).Where("lane = ? AND status = ?", string(rule.ID), "evicted").Count(&evictedCount).Error; err != nil {
			t.Fatal(err)
		}
		if evictedCount != 0 {
			t.Fatalf("M12 violation: found %d evicted runs", evictedCount)
		}
	})
}

// TestM2UnbindRejectsFrozenEvent verifies M2-a:
// Unbinding a rule (BotID -> "") while GetMessage is blocked after DisableBot must still reject/cancel
// the old frozen event (frozenBotID != "" vs currentBotID == ""), with zero function calls.
func TestM2UnbindRejectsFrozenEvent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m2-r2-ch")
		now := sqltype.NormalizeTime(time.Now())
		chans := &barrierGetMessageChannels{
			blockID: "msg-unbind-old",
			entered: make(chan struct{}),
			release: make(chan struct{}),
			messages: map[string]model.Message{
				"msg-unbind-old": {ID: "msg-unbind-old", ChannelID: chID, SessionID: "room-1", SenderID: "alice", Content: "old", Type: base.MessageTypeText, Time: now},
			},
		}
		fn := &fixtureFunctions{}
		svc := windowFixture(t, h, store, chans, fn, &recordingPublisher{})
		botService := botsvc.New(store, svc.engine, svc, ReconcileBotSchedule)

		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		botRow := seedTestBot(t, store, "m2-r2-unbind-bot", 2)
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M2 R2 Unbind Rule"),
			BotID:        &botRow.ID,
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-1"}}},
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}

		evOld := model.EventLog{ChannelID: chID, SessionID: "room-1", Type: model.MessageCreated, MessageID: "msg-unbind-old", SenderID: "alice", Time: now}
		if err := store.AppendEvent(ctx, &evOld); err != nil {
			t.Fatal(err)
		}

		scanDone := make(chan error, 1)
		go func() {
			scanDone <- svc.scanEvents(ctx)
		}()
		<-chans.entered

		if _, err := botService.Disable(ctx, botRow.ID); err != nil {
			t.Fatal(err)
		}
		emptyBot := base.BotID("")
		if _, err := svc.Update(ctx, auth.LocalAdmin, rule.ID, model.AutomationChanges{BotID: &emptyBot}); err != nil {
			t.Fatalf("Update unbind botID failed: %v", err)
		}

		close(chans.release)
		if err := <-scanDone; err != nil {
			t.Fatalf("scanEvents err: %v", err)
		}

		deadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(deadline) {
			if fn.calls.Load() > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		oldRows, err := store.EventExecutionResults(ctx, chID, evOld.Sequence)
		if err != nil || len(oldRows) != 1 {
			t.Fatalf("expected 1 execution result for old event, got %+v (%v)", oldRows, err)
		}
		if oldRows[0].Status != "rejected" && oldRows[0].Status != "canceled" {
			t.Fatalf("M2 violation: unbound old event status=%q epoch=%d botID=%q calls=%d, want rejected/canceled and calls=0", oldRows[0].Status, oldRows[0].BotStopEpoch, oldRows[0].BotID, fn.calls.Load())
		}
		if gotCalls := fn.calls.Load(); gotCalls != 0 {
			t.Fatalf("M2 violation: unbound old event executed function %d times, want 0", gotCalls)
		}
	})
}

// TestM2ConcurrentFinishEventAttemptCannotResurrectCanceled verifies M2-b:
// On PG 18, a concurrent DisableBot committing between FinishEventAttempt's SELECT and UPDATE must not
// be resurrected back to queued; row stays canceled and absent from PendingEventExecutions.
func TestM2ConcurrentFinishEventAttemptCannotResurrectCanceled(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m2-r2-race-ch")
		now := sqltype.NormalizeTime(time.Now())
		svc := windowFixture(t, h, store, emptyChannels{}, &fixtureFunctions{}, &recordingPublisher{})
		botService := botsvc.New(store, svc.engine, svc, ReconcileBotSchedule)

		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		botRow2 := seedTestBot(t, store, "m2-r2-race-bot", 2)
		rule2, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M2 R2 Race Rule"),
			BotID:        &botRow2.ID,
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-2"}}},
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		evRace := model.EventLog{ChannelID: chID, SessionID: "room-2", Type: model.MessageCreated, MessageID: "msg-race", SenderID: "alice", Time: now}
		if err := store.AppendEvent(ctx, &evRace); err != nil {
			t.Fatal(err)
		}
		emptyAttempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
		evExec := model.EventExecution{
			Sequence:     evRace.Sequence,
			AutomationID: rule2.ID,
			BotID:        string(botRow2.ID),
			BotStopEpoch: 0,
			ChannelID:    chID,
			SessionID:    "room-2",
			Type:         model.MessageCreated,
			MessageID:    "msg-race",
			Coalesce:     "latest",
			Status:       "queued",
			Attempts:     emptyAttempts,
		}
		if err := store.AssignEvent(ctx, "tasks", evRace.Sequence, []model.EventExecution{evExec}); err != nil {
			t.Fatal(err)
		}

		if h.Backend() == database.PostgreSQL {
			var armed atomic.Bool
			readPaused := make(chan struct{})
			releaseUpdate := make(chan struct{})
			pauseOnce := sync.OnceFunc(func() {
				close(readPaused)
				<-releaseUpdate
			})
			t.Cleanup(func() {
				select {
				case <-releaseUpdate:
				default:
					close(releaseUpdate)
				}
			})
			if err := h.Write().Callback().Query().After("gorm:query").Register("m2_hold_finish_select", func(tx *gorm.DB) {
				if !armed.Load() || tx.Statement.Table != "event_executions" {
					return
				}
				sqlText := strings.ToLower(tx.Statement.SQL.String())
				if strings.Contains(sqlText, "sequence =") && strings.Contains(sqlText, "automation_id =") {
					pauseOnce()
				}
			}); err != nil {
				t.Fatal(err)
			}
			armed.Store(true)
			finishDone := make(chan error, 1)
			go func() {
				finishDone <- store.FinishEventAttempt(ctx, evRace.Sequence, rule2.ID, "queued", "", model.EventAttempt{})
			}()

			select {
			case <-readPaused:
			case err := <-finishDone:
				t.Fatalf("FinishEventAttempt finished before hitting SELECT barrier: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for FinishEventAttempt SELECT barrier")
			}

			disableSummary, err := botService.Disable(ctx, botRow2.ID)
			if err != nil {
				t.Fatalf("DisableBot during FinishEventAttempt failed: %v", err)
			}
			if disableSummary.CanceledEvents != 1 {
				t.Fatalf("expected DisableBot to cancel 1 event, got %d", disableSummary.CanceledEvents)
			}
			beforeRows, err := store.EventExecutionResults(ctx, chID, evRace.Sequence)
			if err != nil || len(beforeRows) != 1 || beforeRows[0].Status != "canceled" {
				t.Fatalf("expected row canceled before FinishEventAttempt write-back, got %+v (%v)", beforeRows, err)
			}

			close(releaseUpdate)
			if err := <-finishDone; err != nil {
				t.Fatalf("FinishEventAttempt returned error: %v", err)
			}
		} else {
			if _, err := botService.Disable(ctx, botRow2.ID); err != nil {
				t.Fatal(err)
			}
			if err := store.FinishEventAttempt(ctx, evRace.Sequence, rule2.ID, "queued", "", model.EventAttempt{}); err != nil {
				t.Fatal(err)
			}
		}

		afterRows, err := store.EventExecutionResults(ctx, chID, evRace.Sequence)
		if err != nil || len(afterRows) != 1 {
			t.Fatalf("EventExecutionResults(evRace) = %+v (%v)", afterRows, err)
		}
		if afterRows[0].Status != "canceled" {
			t.Fatalf("M2 violation: concurrent FinishEventAttempt resurrected canceled row to %q", afterRows[0].Status)
		}
		pending, err := store.PendingEventExecutions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pending {
			if p.Sequence == evRace.Sequence && p.AutomationID == rule2.ID {
				t.Fatalf("M2 violation: canceled event %d re-entered PendingEventExecutions", evRace.Sequence)
			}
		}
	})
}

// TestM12ManualStartAt256ScheduledDoesNotEvictCommittedCycle verifies M12 R2:
//  1. When a rule lane is full with 256 committed scheduled cycles, manual Start must return a queue-full
//     backpressure error and MUST NOT evict the first scheduled cycle.
//  2. When a full 256 lane contains a mix of scheduled and manual runs, manual Start evicts only the oldest
//     manual run while keeping all committed scheduled cycles queued.
func TestM12ManualStartAt256ScheduledDoesNotEvictCommittedCycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 1, 1, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

		svc := New(store, stabilityAccounts{}, emptyChannels{}, eng, wfStore, &recordingPublisher{}, 30)
		svc.SetInstalledFunctions(&fixtureFunctions{})

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M12 R2 Full Scheduled"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(60)),
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}

		blockerStarted := make(chan struct{})
		blockerRelease := make(chan struct{})
		defer close(blockerRelease)
		emptyCfg, _ := sqltype.ParseJSON([]byte(`{}`))
		if _, err := eng.StartBackground(ctx, execution.Run{Config: emptyCfg, OriginKind: model.RunOriginSchedule}, func(context.Context, execution.Run, *workflow.Flow) (workflow.Outcome, error) {
			close(blockerStarted)
			<-blockerRelease
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		<-blockerStarted

		baseDue := sqltype.NormalizeTime(time.Now().Add(-10 * time.Hour))
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": baseDue}); err != nil {
			t.Fatal(err)
		}

		var firstSchedID base.RunID
		for i := range db.EventQueueLimit {
			curRule, err := store.Automation(ctx, rule.ID)
			if err != nil {
				t.Fatal(err)
			}
			run, err := svc.startAt(ctx, rule.ID, true, curRule.NextRunAt)
			if err != nil || run.ID == "" {
				t.Fatalf("scheduled cycle %d failed: run=%+v err=%v", i, run, err)
			}
			if i == 0 {
				firstSchedID = run.ID
			}
		}

		ruleAt256, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		overflowRun, overflowErr := svc.startAt(ctx, rule.ID, true, ruleAt256.NextRunAt)
		if overflowErr != nil || overflowRun.ID != "" {
			t.Fatalf("257th scheduled startAt should backpressure cleanly, got run=%+v err=%v", overflowRun, overflowErr)
		}
		ruleAfterOverflow, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !ruleAfterOverflow.NextRunAt.Equal(ruleAt256.NextRunAt) {
			t.Fatalf("257th scheduled startAt advanced next_run_at from %v to %v", ruleAt256.NextRunAt, ruleAfterOverflow.NextRunAt)
		}

		manualRun, manualErr := svc.Start(ctx, auth.LocalAdmin, rule.ID)
		if !errors.Is(manualErr, errors.ErrUnavailable) {
			t.Fatalf("M12 violation: manual Start on 256-scheduled lane returned run=%+v err=%v, want ErrUnavailable backpressure", manualRun, manualErr)
		}
		firstAsgn, err := store.Assignment(ctx, firstSchedID)
		if err != nil || firstAsgn.Status != "queued" {
			t.Fatalf("M12 violation: first scheduled cycle status=%q (err=%v), want queued (not evicted)", firstAsgn.Status, err)
		}
		var evictedCount int64
		if err := h.Read().Model(&model.RunAssignment{}).Where("lane = ? AND status = ?", string(rule.ID), "evicted").Count(&evictedCount).Error; err != nil {
			t.Fatal(err)
		}
		if evictedCount != 0 {
			t.Fatalf("M12 violation: expected 0 evicted runs on full-scheduled lane, got %d", evictedCount)
		}

		mixedRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M12 R2 Mixed Lane"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(60)),
			Action:       testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, mixedRule.ID, map[string]any{"next_run_at": baseDue}); err != nil {
			t.Fatal(err)
		}
		firstMixedSched, err := svc.startAt(ctx, mixedRule.ID, true, baseDue)
		if err != nil || firstMixedSched.ID == "" {
			t.Fatalf("mixed first scheduled failed: %+v %v", firstMixedSched, err)
		}
		oldestManual, err := svc.Start(ctx, auth.LocalAdmin, mixedRule.ID)
		if err != nil || oldestManual.ID == "" {
			t.Fatalf("mixed manual start failed: %+v %v", oldestManual, err)
		}
		for i := range db.EventQueueLimit - 2 {
			curRule, err := store.Automation(ctx, mixedRule.ID)
			if err != nil {
				t.Fatal(err)
			}
			run, err := svc.startAt(ctx, mixedRule.ID, true, curRule.NextRunAt)
			if err != nil || run.ID == "" {
				t.Fatalf("mixed scheduled cycle %d failed: %+v %v", i, run, err)
			}
		}
		newestManual, err := svc.Start(ctx, auth.LocalAdmin, mixedRule.ID)
		if err != nil || newestManual.ID == "" {
			t.Fatalf("mixed lane manual Start should evict oldest manual run and succeed, got run=%+v err=%v", newestManual, err)
		}
		gotFirstMixedSched, err := store.Assignment(ctx, firstMixedSched.ID)
		if err != nil || gotFirstMixedSched.Status != "queued" {
			t.Fatalf("M12 mixed violation: oldest scheduled cycle status=%q (err=%v), want queued", gotFirstMixedSched.Status, err)
		}
		gotOldestManual, err := store.Assignment(ctx, oldestManual.ID)
		if err != nil || gotOldestManual.Status != "evicted" {
			t.Fatalf("M12 mixed violation: oldest manual run status=%q (err=%v), want evicted", gotOldestManual.Status, err)
		}
		gotNewestManual, err := store.Assignment(ctx, newestManual.ID)
		if err != nil || gotNewestManual.Status != "queued" {
			t.Fatalf("M12 mixed violation: newest manual run status=%q (err=%v), want queued", gotNewestManual.Status, err)
		}
	})
}
