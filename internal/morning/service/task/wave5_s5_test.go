package task

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type probeChannels struct {
	emptyChannels
	mu        sync.Mutex
	msgs      map[string][]model.Message
	errBySess map[string]error
	delay     time.Duration
	calls     atomic.Int64
}

func (c *probeChannels) addMsg(m model.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.msgs == nil {
		c.msgs = map[string][]model.Message{}
	}
	c.msgs[m.SessionID] = append(c.msgs[m.SessionID], m)
}

func (c *probeChannels) setErr(sess string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.errBySess == nil {
		c.errBySess = map[string]error{}
	}
	c.errBySess[sess] = err
}

func (c *probeChannels) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	c.calls.Add(1)
	if c.delay > 0 {
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return model.MessagePage{}, ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.errBySess[q.SessionID]; err != nil {
		return model.MessagePage{}, err
	}
	var start, end time.Time
	if q.Start != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, q.Start); err == nil {
			start = sqltype.NormalizeTime(parsed)
		}
	}
	if q.End != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, q.End); err == nil {
			end = sqltype.NormalizeTime(parsed)
		}
	}
	items := make([]model.Message, 0, len(c.msgs[q.SessionID]))
	for _, m := range c.msgs[q.SessionID] {
		mt := sqltype.NormalizeTime(m.Time)
		if !start.IsZero() && mt.Before(start) {
			continue
		}
		if !end.IsZero() && !mt.Before(end) {
			continue
		}
		items = append(items, m)
	}
	return model.MessagePage{Items: items}, nil
}

// TestWave5ProbeP5HundredSourcesOutsideServiceMutexAndZeroEmptyRuns verifies Probe P5 and S-5:
//  1. Probing 100 sources runs completely outside s.mu (concurrent s.mu lock acquisitions stay sub-millisecond).
//  2. When all 100 sources have zero new messages and zero errors, next_run_at advances atomically,
//     ZERO workflow Runs and ZERO run_assignments are created, and skippedEmptyPolls increments.
func TestWave5ProbeP5HundredSourcesOutsideServiceMutexAndZeroEmptyRuns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "p5-100-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{delay: 12 * time.Millisecond}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts
		runner := &watermarkScriptRunner{}
		svc.SetScriptRunner(runner)

		sessions := make([]string, 100)
		for i := range 100 {
			sessions[i] = fmt.Sprintf("grp_%03d", i)
		}
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("100-Group Incremental Poll"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: sessions}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		cutoff := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		dueAt := cutoff.Add(-time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
			t.Fatal(err)
		}

		stopProbe := make(chan struct{})
		var maxLockWait atomic.Int64
		var lockSamples atomic.Int64
		var wg sync.WaitGroup
		wg.Go(func() {
			for {
				select {
				case <-stopProbe:
					return
				default:
					t0 := time.Now()
					svc.mu.Lock()
					wait := time.Since(t0)
					svc.mu.Unlock()
					lockSamples.Add(1)
					for {
						prev := maxLockWait.Load()
						if int64(wait) <= prev || maxLockWait.CompareAndSwap(prev, int64(wait)) {
							break
						}
					}
					time.Sleep(2 * time.Millisecond)
				}
			}
		})

		probeStart := time.Now()
		run, err := svc.startAt(ctx, rule.ID, true, cutoff)
		probeElapsed := time.Since(probeStart)
		close(stopProbe)
		wg.Wait()

		if err != nil {
			t.Fatalf("all-empty 100-source poll returned error: %v", err)
		}
		if run.ID != "" {
			t.Fatalf("expected ZERO Run created on all-empty poll, got runID=%s", run.ID)
		}
		if got := chans.calls.Load(); got != 100 {
			t.Fatalf("expected 100 source probes, got %d", got)
		}
		if len(runner.snapshotInputs()) != 0 {
			t.Fatalf("expected 0 script invocations, got %d", len(runner.snapshotInputs()))
		}
		var runCount, assignCount int64
		if err := h.Read().Model(&execution.Run{}).Where("automation_id = ?", string(rule.ID)).Count(&runCount).Error; err != nil || runCount != 0 {
			t.Fatalf("expected 0 workflow runs, got %d (err=%v)", runCount, err)
		}
		if err := h.Read().Model(&model.RunAssignment{}).Where("automation_id = ?", rule.ID).Count(&assignCount).Error; err != nil || assignCount != 0 {
			t.Fatalf("expected 0 run_assignments, got %d (err=%v)", assignCount, err)
		}
		updated, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !updated.NextRunAt.After(cutoff) {
			t.Fatalf("expected next_run_at to advance past %v, got %v", cutoff, updated.NextRunAt)
		}
		if svc.SkippedEmptyPolls() != 1 || svc.SkippedEmptyPollsFor(rule.ID) != 1 {
			t.Fatalf("expected skippedEmptyPolls=1, got total=%d rule=%d", svc.SkippedEmptyPolls(), svc.SkippedEmptyPollsFor(rule.ID))
		}
		maxWait := time.Duration(maxLockWait.Load())
		t.Logf("Probe P5: 100 sources elapsed=%v, s.mu samples=%d, max s.mu wait=%v", probeElapsed, lockSamples.Load(), maxWait)
		if maxWait > 25*time.Millisecond {
			t.Fatalf("P5 violation: s.mu blocked for %v while probing 100 sources (want < 25ms)", maxWait)
		}
	})
}

// TestWave5S5PartialNewMessagesAndErrorIsolation verifies S-5 partial probing and error handling:
//  1. When 2 sources have new messages, 2 are empty, and 1 returns a channel error, ONLY the 2 new-message
//     sources enter scan_window_json and advance watermarks; the errored source never advances watermark.
//  2. When all probed sources error (0 confirmed new), the error is returned and never disguised as empty.
func TestWave5S5PartialNewMessagesAndErrorIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "s5-partial-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts
		runner := &watermarkScriptRunner{}
		svc.SetScriptRunner(runner)

		cutoff := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		chans.addMsg(model.Message{ID: "m_s1", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "new1", Time: cutoff.Add(-time.Minute)})
		chans.addMsg(model.Message{ID: "m_s2", ChannelID: chID, SessionID: "s2", SenderID: "u2", Content: "new2", Time: cutoff.Add(-30 * time.Second)})
		chans.setErr("s5", errors.ErrUpstream.New("channel timeout on s5"))

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Partial Poll"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1", "s2", "s3", "s4", "s5"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		dueAt := cutoff.Add(-time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
			t.Fatal(err)
		}

		run, err := svc.startAt(ctx, rule.ID, true, cutoff)
		if err != nil || run.ID == "" {
			t.Fatalf("partial poll startAt failed: run=%+v err=%v", run, err)
		}
		waitRunTerminal(t, ctx, svc, run.ID)

		assign, err := store.Assignment(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := assign.ScanWindowJSON.Decode[[]model.ScanWindowEntry]()
		if err != nil || len(entries) != 2 {
			t.Fatalf("expected 2 entries in scan_window_json, got %+v (err=%v)", entries, err)
		}
		if entries[0].SessionID != "s1" || entries[0].EndMsgID != "m_s1" || entries[1].SessionID != "s2" || entries[1].EndMsgID != "m_s2" {
			t.Fatalf("unexpected scan_window_json entries: %+v", entries)
		}

		for _, sid := range []struct {
			id      string
			wantMsg string
		}{
			{"s1", "m_s1"},
			{"s2", "m_s2"},
			{"s3", ""},
			{"s4", ""},
			{"s5", ""},
		} {
			st, stErr := store.AutomationSessionState(ctx, rule.ID, chID, sid.id)
			if stErr != nil {
				t.Fatal(stErr)
			}
			if sid.wantMsg != "" {
				if st.LastProcessedAt == nil || !st.LastProcessedAt.Equal(cutoff) || st.LastProcessedMsgID != sid.wantMsg {
					t.Fatalf("%s watermark = (%v, %q), want (%v, %q)", sid.id, st.LastProcessedAt, st.LastProcessedMsgID, cutoff, sid.wantMsg)
				}
			} else if st.LastProcessedAt != nil {
				t.Fatalf("%s watermark must remain nil, got (%v, %q)", sid.id, st.LastProcessedAt, st.LastProcessedMsgID)
			}
		}

		errRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("All-Error Poll"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s5"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, errRule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
			t.Fatal(err)
		}
		_, err = svc.startAt(ctx, errRule.ID, true, cutoff)
		if err == nil {
			t.Fatal("expected channel error on all-error poll, got nil")
		}
		errRow, err := store.Automation(ctx, errRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if errRow.ScheduleError == "" || !errRow.NextRunAt.Equal(dueAt) {
			t.Fatalf("expected schedule_error set and next_run_at preserved on error, got err=%q nextRunAt=%v", errRow.ScheduleError, errRow.NextRunAt)
		}
		if svc.SkippedEmptyPollsFor(errRule.ID) != 0 {
			t.Fatalf("errored poll must NOT increment skippedEmptyPolls, got %d", svc.SkippedEmptyPollsFor(errRule.ID))
		}
	})
}

// TestWave5S5QueuedAndImmediateShareFrozenWatermarkAndRestartRecovery verifies:
//  1. A scheduled Run queued while background capacity is full persists scan_window_json and later advances
//     watermarks strictly to its frozen upper bound via the shared commitRunWatermarks callback, leaving
//     messages that arrived during queuing/execution for the next cycle.
//  2. Process restart recovery (ReconcileClaims) compensates watermarks for a claimed Run whose workflow.Run
//     already committed status="succeeded" before process exit.
func TestWave5S5QueuedAndImmediateShareFrozenWatermarkAndRestartRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "s5-queued-ch")
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 2, 2, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

		chans := &probeChannels{}
		svc := New(store, stabilityAccounts{}, chans, eng, wfStore, &recordingPublisher{}, 30)
		runner := &watermarkScriptRunner{}
		svc.SetScriptRunner(runner)

		cutoff1 := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		chans.addMsg(model.Message{ID: "m1", ChannelID: chID, SessionID: "grp_q", SenderID: "u1", Content: "first", Time: cutoff1.Add(-20 * time.Second)})

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Queued Watermark Rule"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(60)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"grp_q"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff1.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}

		bgEntered := make(chan struct{})
		bgRelease := make(chan struct{})
		var releaseOnce sync.Once
		releaseBG := func() { releaseOnce.Do(func() { close(bgRelease) }) }
		t.Cleanup(releaseBG)
		blockerCfg, _ := sqltype.ParseJSON([]byte(`{}`))
		blocker, err := eng.StartWithOptions(ctx, execution.Run{MaxParallel: 1, OriginKind: model.RunOriginSchedule, Config: blockerCfg}, workflow.StartOptions{Background: true}, func(workCtx context.Context, _ execution.Run, _ *workflow.Flow) (workflow.Outcome, error) {
			close(bgEntered)
			select {
			case <-bgRelease:
			case <-workCtx.Done():
			}
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-bgEntered

		queuedRun, err := svc.startAt(ctx, rule.ID, true, cutoff1)
		if err != nil || queuedRun.ID == "" {
			t.Fatalf("queued scheduled startAt: run=%+v err=%v", queuedRun, err)
		}
		assign, err := store.Assignment(ctx, queuedRun.ID)
		if err != nil || assign.Status != "queued" || assign.ScanWindowJSON.IsSQLNull() {
			t.Fatalf("expected queued assignment with scan_window_json, got %+v err=%v", assign, err)
		}

		cutoff2 := cutoff1.Add(time.Minute)
		chans.addMsg(model.Message{ID: "m2", ChannelID: chID, SessionID: "grp_q", SenderID: "u2", Content: "during-queue", Time: cutoff1.Add(10 * time.Second)})

		releaseBG()
		waitRunTerminal(t, ctx, svc, blocker.ID)
		if err := svc.dispatchManual(ctx); err != nil {
			t.Fatal(err)
		}
		waitRunTerminal(t, ctx, svc, queuedRun.ID)

		st1, err := store.AutomationSessionState(ctx, rule.ID, chID, "grp_q")
		if err != nil {
			t.Fatal(err)
		}
		if st1.LastProcessedAt == nil || !st1.LastProcessedAt.Equal(cutoff1) || st1.LastProcessedMsgID != "m1" {
			t.Fatalf("queued run watermark = (%v, %q), want frozen (%v, 'm1')", st1.LastProcessedAt, st1.LastProcessedMsgID, cutoff1)
		}

		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff2.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		run2, err := svc.startAt(ctx, rule.ID, true, cutoff2)
		if err != nil || run2.ID == "" {
			t.Fatalf("run2 startAt: run=%+v err=%v", run2, err)
		}
		waitRunTerminal(t, ctx, svc, run2.ID)

		st2, err := store.AutomationSessionState(ctx, rule.ID, chID, "grp_q")
		if err != nil {
			t.Fatal(err)
		}
		if st2.LastProcessedAt == nil || !st2.LastProcessedAt.Equal(cutoff2) || st2.LastProcessedMsgID != "m2" {
			t.Fatalf("run2 watermark = (%v, %q), want (%v, 'm2')", st2.LastProcessedAt, st2.LastProcessedMsgID, cutoff2)
		}

		cutoff3 := cutoff2.Add(time.Minute)
		crashRunID := base.NewRunID()
		rawScan, err := sqltype.EncodeJSON([]model.ScanWindowEntry{{ChannelID: chID, SessionID: "grp_q", EndMsgID: "m3", EndTime: cutoff3}})
		if err != nil {
			t.Fatal(err)
		}
		rawCfg, _ := sqltype.EncodeJSON(model.RunConfig{Subject: auth.LocalAdmin, Origin: model.RunOrigin{Kind: model.RunOriginSchedule}})
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:             crashRunID,
			AutomationID:   rule.ID,
			PriorityClass:  model.PriorityBackground,
			Lane:           string(rule.ID),
			Subject:        auth.LocalAdmin,
			OriginKind:     model.RunOriginSchedule,
			Config:         rawCfg,
			ScanWindowJSON: rawScan,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.CreateRun(ctx, execution.Run{ID: crashRunID, AutomationID: string(rule.ID), OriginKind: model.RunOriginSchedule, Config: rawCfg, Status: "running", StartedAt: cutoff3, MaxParallel: 1, TotalSteps: -1}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, crashRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := ReconcileClaims(ctx, store, wfStore); err != nil {
			t.Fatalf("ReconcileClaims: %v", err)
		}
		st3, err := store.AutomationSessionState(ctx, rule.ID, chID, "grp_q")
		if err != nil {
			t.Fatal(err)
		}
		if st3.LastProcessedAt == nil || !st3.LastProcessedAt.Equal(cutoff3) || st3.LastProcessedMsgID != "m3" {
			t.Fatalf("restart reconciliation watermark = (%v, %q), want (%v, 'm3')", st3.LastProcessedAt, st3.LastProcessedMsgID, cutoff3)
		}
	})
}
