package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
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
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	runtime "github.com/vibeidle/morning/internal/script"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// blockingScriptRunner lets tests pause a specific script execution at a barrier and optionally return an error.
type blockingScriptRunner struct {
	mu     sync.Mutex
	calls  atomic.Int32
	inputs []jsontext.Value
	onCall func(callNum int32, ctx context.Context, req runtime.Request) (runtime.Result, error)
}

func (r *blockingScriptRunner) Run(ctx context.Context, req runtime.Request) (runtime.Result, error) {
	n := r.calls.Add(1)
	r.mu.Lock()
	r.inputs = append(r.inputs, append(jsontext.Value(nil), req.Input...))
	fn := r.onCall
	r.mu.Unlock()
	if fn != nil {
		return fn(n, ctx, req)
	}
	return runtime.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
}

// TestWave5M4FirstPollErrorPreservesEarliestWindowStart verifies M4:
//  1. Partial error on first poll (s1/s2 have new messages, s5 has a message at T-60s but errors):
//     next_run_at advances, s1/s2 advance watermarks, s5 keeps LastProcessedAt=nil,
//     and at T+300s after clearing s5 error, s5 picks up its original T-60s message ONCE and advances watermark.
//  2. All-error first poll with delayed retry at T+600s still catches the T-60s message ONCE.
//  3. Existing-watermark source that errors at T catches its T-60s message at T+300s.
func TestWave5M4FirstPollErrorPreservesEarliestWindowStart(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m4-poll-err-ch")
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

		cutoff1 := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		chans.addMsg(model.Message{ID: "m_s1", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "msg1", Time: cutoff1.Add(-time.Minute)})
		chans.addMsg(model.Message{ID: "m_s2", ChannelID: chID, SessionID: "s2", SenderID: "u2", Content: "msg2", Time: cutoff1.Add(-30 * time.Second)})
		chans.addMsg(model.Message{ID: "m_s5", ChannelID: chID, SessionID: "s5", SenderID: "u5", Content: "msg5", Time: cutoff1.Add(-time.Minute)})
		chans.setErr("s5", errors.ErrUpstream.New("s5 temporary outage"))

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M4 Partial Error Rule"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1", "s2", "s3", "s4", "s5"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		due1 := cutoff1.Add(-time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due1}); err != nil {
			t.Fatal(err)
		}

		run1, err := svc.startAt(ctx, rule.ID, true, cutoff1)
		if err != nil || run1.ID == "" {
			t.Fatalf("cycle 1 startAt: run=%+v err=%v", run1, err)
		}
		waitRunTerminal(t, ctx, svc, run1.ID)

		st5Before, err := store.AutomationSessionState(ctx, rule.ID, chID, "s5")
		if err != nil {
			t.Fatal(err)
		}
		if st5Before.LastProcessedAt != nil || st5Before.LastProcessedMsgID != "" {
			t.Fatalf("s5 watermark must stay nil after failed probe, got (%v, %q)", st5Before.LastProcessedAt, st5Before.LastProcessedMsgID)
		}

		chans.setErr("s5", nil)
		cutoff2 := cutoff1.Add(300 * time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff2.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		run2, err := svc.startAt(ctx, rule.ID, true, cutoff2)
		if err != nil || run2.ID == "" {
			t.Fatalf("M4 violation: cycle 2 at T+300s missed s5's original T-60s message (run=%+v err=%v)", run2, err)
		}
		waitRunTerminal(t, ctx, svc, run2.ID)

		st5After, err := store.AutomationSessionState(ctx, rule.ID, chID, "s5")
		if err != nil {
			t.Fatal(err)
		}
		if st5After.LastProcessedAt == nil || !st5After.LastProcessedAt.Equal(cutoff2) || st5After.LastProcessedMsgID != "m_s5" {
			t.Fatalf("M4 violation: expected s5 watermark=(%v, 'm_s5'), got (%v, %q)", cutoff2, st5After.LastProcessedAt, st5After.LastProcessedMsgID)
		}
		cutoff3 := cutoff2.Add(300 * time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff3.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		run3, err := svc.startAt(ctx, rule.ID, true, cutoff3)
		if err != nil || run3.ID != "" {
			t.Fatalf("expected cycle 3 to skip empty, got run=%+v err=%v", run3, err)
		}

		chans.addMsg(model.Message{ID: "m_all_err", ChannelID: chID, SessionID: "s_all_err", SenderID: "u6", Content: "delayed", Time: cutoff1.Add(-time.Minute)})
		chans.setErr("s_all_err", errors.ErrUpstream.New("all-error outage"))
		allErrRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M4 All-Error Delayed Retry"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s_all_err"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, allErrRule.ID, map[string]any{"next_run_at": due1}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.startAt(ctx, allErrRule.ID, true, cutoff1); err == nil {
			t.Fatal("expected all-error poll to fail")
		}
		chans.setErr("s_all_err", nil)
		delayedCutoff := cutoff1.Add(600 * time.Second)
		allErrRun, err := svc.startAt(ctx, allErrRule.ID, true, delayedCutoff)
		if err != nil || allErrRun.ID == "" {
			t.Fatalf("M4 violation (all-error delayed retry): missed m_all_err at T+600s (run=%+v err=%v)", allErrRun, err)
		}
		waitRunTerminal(t, ctx, svc, allErrRun.ID)
		stAllErr, err := store.AutomationSessionState(ctx, allErrRule.ID, chID, "s_all_err")
		if err != nil {
			t.Fatal(err)
		}
		if stAllErr.LastProcessedAt == nil || !stAllErr.LastProcessedAt.Equal(delayedCutoff) || stAllErr.LastProcessedMsgID != "m_all_err" {
			t.Fatalf("expected s_all_err watermark=(%v, 'm_all_err'), got (%v, %q)", delayedCutoff, stAllErr.LastProcessedAt, stAllErr.LastProcessedMsgID)
		}

		wmRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M4 Existing Watermark Error Recovery"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s_wm"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AdvanceAutomationSessionWatermark(ctx, wmRule.ID, chID, "s_wm", cutoff1.Add(-300*time.Second), "m_prev"); err != nil {
			t.Fatal(err)
		}
		chans.addMsg(model.Message{ID: "m_after", ChannelID: chID, SessionID: "s_wm", SenderID: "u7", Content: "after-wm", Time: cutoff1.Add(-time.Minute)})
		chans.setErr("s_wm", errors.ErrUpstream.New("existing-wm outage"))
		if err := store.UpdateAutomation(ctx, wmRule.ID, map[string]any{"next_run_at": due1}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.startAt(ctx, wmRule.ID, true, cutoff1); err == nil {
			t.Fatal("expected existing-wm errored poll to fail")
		}
		chans.setErr("s_wm", nil)
		wmRun, err := svc.startAt(ctx, wmRule.ID, true, cutoff2)
		if err != nil || wmRun.ID == "" {
			t.Fatalf("M4 violation (existing watermark): missed m_after on recovery (run=%+v err=%v)", wmRun, err)
		}
		waitRunTerminal(t, ctx, svc, wmRun.ID)
		stWM, err := store.AutomationSessionState(ctx, wmRule.ID, chID, "s_wm")
		if err != nil {
			t.Fatal(err)
		}
		if stWM.LastProcessedAt == nil || !stWM.LastProcessedAt.Equal(cutoff2) || stWM.LastProcessedMsgID != "m_after" {
			t.Fatalf("expected s_wm watermark=(%v, 'm_after'), got (%v, %q)", cutoff2, stWM.LastProcessedAt, stWM.LastProcessedMsgID)
		}
	})
}

// TestWave5M5CrossCycleOverlapDeferredScanNoDuplicateExecution verifies M5:
//  1. When Run 1 (at T+600s) is in flight on message "overlap" (at T+315s), and T+900s fires with no new messages:
//     After Run 1 succeeds, the deferred T+900s cycle re-probes against the committed watermark, finds 0 new messages,
//     and settles with ZERO extra script executions and ZERO extra workflow Runs (total script runs = 1).
//  2. When Run 1 fails (watermark NOT advanced), the deferred T+900s cycle picks up "overlap" and succeeds (total script runs = 2).
func TestWave5M5CrossCycleOverlapDeferredScanNoDuplicateExecution(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m5-overlap-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts

		baseT := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		wmAt := baseT.Add(300 * time.Second)
		cutoff1 := baseT.Add(600 * time.Second)
		cutoff2 := baseT.Add(900 * time.Second)

		entered1 := make(chan struct{})
		release1 := make(chan struct{})
		var rel1Once sync.Once
		doRel1 := func() { rel1Once.Do(func() { close(release1) }) }
		t.Cleanup(doRel1)

		runnerA := &blockingScriptRunner{
			onCall: func(n int32, callCtx context.Context, _ runtime.Request) (runtime.Result, error) {
				if n == 1 {
					close(entered1)
					select {
					case <-release1:
					case <-callCtx.Done():
						return runtime.Result{}, callCtx.Err()
					}
				}
				return runtime.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
			},
		}
		svc.SetScriptRunner(runnerA)

		chans.addMsg(model.Message{ID: "overlap", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "once-only", Time: baseT.Add(315 * time.Second)})
		ruleA, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M5 Overlap Success"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AdvanceAutomationSessionWatermark(ctx, ruleA.ID, chID, "s1", wmAt, "m_prev"); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, ruleA.ID, map[string]any{"next_run_at": cutoff1.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}

		run1, err := svc.startAt(ctx, ruleA.ID, true, cutoff1)
		if err != nil || run1.ID == "" {
			t.Fatalf("run1 startAt: run=%+v err=%v", run1, err)
		}
		<-entered1

		if err := store.UpdateAutomation(ctx, ruleA.ID, map[string]any{"next_run_at": cutoff2.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.startAt(ctx, ruleA.ID, true, cutoff2); err != nil {
			t.Fatalf("cycle 2 startAt during in-flight run1: %v", err)
		}

		doRel1()
		waitRunTerminal(t, ctx, svc, run1.ID)
		if err := svc.dispatchManual(ctx); err != nil {
			t.Fatal(err)
		}

		if got := runnerA.calls.Load(); got != 1 {
			t.Fatalf("M5 violation: expected strictly 1 script execution across overlapping cycles, got %d", got)
		}
		var wfRuns int64
		if err := h.Read().Model(&execution.Run{}).Where("automation_id = ?", string(ruleA.ID)).Count(&wfRuns).Error; err != nil || wfRuns != 1 {
			t.Fatalf("M5 violation: expected strictly 1 workflow run, got %d (err=%v)", wfRuns, err)
		}
		stA, err := store.AutomationSessionState(ctx, ruleA.ID, chID, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if stA.LastProcessedAt == nil || !stA.LastProcessedAt.Equal(cutoff1) || stA.LastProcessedMsgID != "overlap" {
			t.Fatalf("expected s1 watermark=(%v, 'overlap'), got (%v, %q)", cutoff1, stA.LastProcessedAt, stA.LastProcessedMsgID)
		}

		enteredB := make(chan struct{})
		releaseB := make(chan struct{})
		var relBOnce sync.Once
		doRelB := func() { relBOnce.Do(func() { close(releaseB) }) }
		t.Cleanup(doRelB)
		secondDone := make(chan struct{})
		var secondOnce sync.Once

		runnerB := &blockingScriptRunner{
			onCall: func(n int32, callCtx context.Context, _ runtime.Request) (runtime.Result, error) {
				if n == 1 {
					close(enteredB)
					select {
					case <-releaseB:
					case <-callCtx.Done():
						return runtime.Result{}, callCtx.Err()
					}
					return runtime.Result{}, errors.ErrUpstream.New("synthetic first-run failure")
				}
				secondOnce.Do(func() { close(secondDone) })
				return runtime.Result{Output: jsontext.Value(`{"retried":true}`)}, nil
			},
		}
		svc.SetScriptRunner(runnerB)

		chans.addMsg(model.Message{ID: "overlap_retry", ChannelID: chID, SessionID: "s2", SenderID: "u2", Content: "retry-me", Time: baseT.Add(315 * time.Second)})
		ruleB, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M5 Overlap Failure Retry"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s2"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AdvanceAutomationSessionWatermark(ctx, ruleB.ID, chID, "s2", wmAt, "m_prev2"); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, ruleB.ID, map[string]any{"next_run_at": cutoff1.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}

		runB1, err := svc.startAt(ctx, ruleB.ID, true, cutoff1)
		if err != nil || runB1.ID == "" {
			t.Fatalf("runB1 startAt: run=%+v err=%v", runB1, err)
		}
		<-enteredB

		if err := store.UpdateAutomation(ctx, ruleB.ID, map[string]any{"next_run_at": cutoff2.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		runB2, err := svc.startAt(ctx, ruleB.ID, true, cutoff2)
		if err != nil {
			t.Fatalf("cycle 2 startAt during failing runB1: %v", err)
		}

		doRelB()
		waitRunTerminal(t, ctx, svc, runB1.ID)
		select {
		case <-secondDone:
		case <-time.After(5 * time.Second):
			t.Fatal("M5 violation: deferred cycle did not retry after first run failed")
		}
		if runB2.ID != "" {
			waitRunTerminal(t, ctx, svc, runB2.ID)
		}
		if got := runnerB.calls.Load(); got != 2 {
			t.Fatalf("expected 2 script executions (1 failed + 1 retry), got %d", got)
		}
		stB, err := store.AutomationSessionState(ctx, ruleB.ID, chID, "s2")
		if err != nil {
			t.Fatal(err)
		}
		if stB.LastProcessedAt == nil || !stB.LastProcessedAt.Equal(cutoff2) || stB.LastProcessedMsgID != "overlap_retry" {
			t.Fatalf("expected s2 watermark=(%v, 'overlap_retry'), got (%v, %q)", cutoff2, stB.LastProcessedAt, stB.LastProcessedMsgID)
		}
		var decoded struct {
			Trigger struct {
				Sources []model.InvocationSource `json:"sources"`
			} `json:"trigger"`
		}
		runnerB.mu.Lock()
		secondIn := runnerB.inputs[1]
		runnerB.mu.Unlock()
		if err := json.Unmarshal(secondIn, &decoded); err != nil || len(decoded.Trigger.Sources) != 1 || decoded.Trigger.Sources[0].SessionID != "s2" {
			t.Fatalf("unexpected retry script input: %s (err=%v)", secondIn, err)
		}
	})
}

// TestWave5M6AtomicWatermarkSettlementAndRestartRecovery verifies M6:
//   - Injecting a transient DB failure on the first automation_session_states create rolls back ALL
//     watermark advances in the transaction and keeps run_assignments.watermark_settled_at IS NULL.
//   - ReconcileClaims (via ReconcileUnsettledWatermarks) atomically advances ALL frozen sources
//     to their frozen watermarks, sets watermark_settled_at, and stays idempotent without re-running scripts.
func TestWave5M6AtomicWatermarkSettlementAndRestartRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m6-wm-recover-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts
		runner := &blockingScriptRunner{}
		svc.SetScriptRunner(runner)

		cutoff := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		chans.addMsg(model.Message{ID: "m_s1", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "one", Time: cutoff.Add(-time.Minute)})
		chans.addMsg(model.Message{ID: "m_s2", ChannelID: chID, SessionID: "s2", SenderID: "u2", Content: "two", Time: cutoff.Add(-30 * time.Second)})

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M6 Atomic Watermark Rule"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1", "s2"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}

		var injected atomic.Bool
		cbCreateName := "test:m6_inject_wm_create_err:" + string(rule.ID)
		if err := h.Write().Callback().Create().Before("gorm:create").Register(cbCreateName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "automation_session_states" {
				if row, ok := tx.Statement.Dest.(*model.AutomationSessionState); ok && row != nil && row.LastProcessedAt != nil && !injected.Swap(true) {
					_ = tx.AddError(errors.ErrUnavailable.New("synthetic transient watermark create error"))
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Write().Callback().Create().Remove(cbCreateName)
		})
		cbUpdateName := "test:m6_inject_wm_update_err:" + string(rule.ID)
		if err := h.Write().Callback().Update().Before("gorm:update").Register(cbUpdateName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "automation_session_states" {
				if dest, ok := tx.Statement.Dest.(map[string]any); ok {
					if _, has := dest["last_processed_at"]; has && !injected.Swap(true) {
						_ = tx.AddError(errors.ErrUnavailable.New("synthetic transient watermark update error"))
					}
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Write().Callback().Update().Remove(cbUpdateName)
		})

		run, err := svc.startAt(ctx, rule.ID, true, cutoff)
		if err != nil || run.ID == "" {
			t.Fatalf("startAt: run=%+v err=%v", run, err)
		}
		waitRunTerminal(t, ctx, svc, run.ID)

		if !injected.Load() {
			t.Fatal("expected synthetic watermark create failure to fire")
		}
		for _, sid := range []string{"s1", "s2"} {
			st, stErr := store.AutomationSessionState(ctx, rule.ID, chID, sid)
			if stErr != nil {
				t.Fatal(stErr)
			}
			if st.LastProcessedAt != nil {
				t.Fatalf("M6 violation: expected atomic rollback leaving %s watermark nil on transient error, got (%v, %q)", sid, st.LastProcessedAt, st.LastProcessedMsgID)
			}
		}

		if err := ReconcileClaims(ctx, store, svc.records); err != nil {
			t.Fatalf("ReconcileClaims: %v", err)
		}
		for _, want := range []struct {
			sid string
			msg string
		}{
			{"s1", "m_s1"},
			{"s2", "m_s2"},
		} {
			st, stErr := store.AutomationSessionState(ctx, rule.ID, chID, want.sid)
			if stErr != nil {
				t.Fatal(stErr)
			}
			if st.LastProcessedAt == nil || !st.LastProcessedAt.Equal(cutoff) || st.LastProcessedMsgID != want.msg {
				t.Fatalf("M6 violation: after ReconcileClaims, %s watermark=(%v, %q), want (%v, %q)", want.sid, st.LastProcessedAt, st.LastProcessedMsgID, cutoff, want.msg)
			}
		}
		assign, err := store.Assignment(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if assign.WatermarkSettledAt == nil {
			t.Fatal("M6 violation: expected watermark_settled_at to be set after reconciliation")
		}

		if err := ReconcileClaims(ctx, store, svc.records); err != nil {
			t.Fatalf("second ReconcileClaims: %v", err)
		}
		if got := runner.calls.Load(); got != 1 {
			t.Fatalf("M6 violation: expected strictly 1 script execution after recovery, got %d", got)
		}
	})
}

// TestWave5M4PendingWindowStartAtomicWithNextRunAdvance verifies R2 M4:
// When s1/s2 have new messages and s5 errors on first poll, injecting a DB write failure on s5's
// pending_window_start MUST NOT advance next_run_at and drop s5's T-60s message.
// After clearing the DB error and s5 probe error, retrying at T+300s picks up m_s5 exactly once.
func TestWave5M4PendingWindowStartAtomicWithNextRunAdvance(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m4-r2-atomic-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts
		runner := &blockingScriptRunner{}
		svc.SetScriptRunner(runner)

		cutoff1 := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		chans.addMsg(model.Message{ID: "m_s1", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "msg1", Time: cutoff1.Add(-time.Minute)})
		chans.addMsg(model.Message{ID: "m_s2", ChannelID: chID, SessionID: "s2", SenderID: "u2", Content: "msg2", Time: cutoff1.Add(-30 * time.Second)})
		chans.addMsg(model.Message{ID: "m_s5", ChannelID: chID, SessionID: "s5", SenderID: "u5", Content: "msg5", Time: cutoff1.Add(-time.Minute)})
		chans.setErr("s5", errors.ErrUpstream.New("s5 temporary outage"))

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M4 R2 Atomic Pending Start Rule"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1", "s2", "s3", "s4", "s5"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		due1 := cutoff1.Add(-time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due1}); err != nil {
			t.Fatal(err)
		}

		var injectedS5 atomic.Bool
		cbName := "test:m4_r2_fail_s5_pending:" + string(rule.ID)
		if err := h.Write().Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "automation_session_states" {
				if row, ok := tx.Statement.Dest.(*model.AutomationSessionState); ok && row != nil && row.SessionID == "s5" && !injectedS5.Swap(true) {
					_ = tx.AddError(errors.ErrUnavailable.New("synthetic s5 pending_window_start write failure"))
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Write().Callback().Create().Remove(cbName)
		})

		run1, err1 := svc.startAt(ctx, rule.ID, true, cutoff1)
		if run1.ID != "" {
			waitRunTerminal(t, ctx, svc, run1.ID)
		}
		if !injectedS5.Load() {
			t.Fatal("expected synthetic s5 pending_window_start write failure to fire")
		}
		if err1 == nil {
			t.Fatalf("M4 R2 violation: cycle 1 must fail and roll back when persisting s5 pending_window_start fails (run1=%+v)", run1)
		}
		ruleAfterFail, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !sqltype.NormalizeTime(ruleAfterFail.NextRunAt).Equal(sqltype.NormalizeTime(due1)) {
			t.Fatalf("M4 R2 violation: next_run_at advanced from %v to %v despite s5 pending_window_start write failure", due1, ruleAfterFail.NextRunAt)
		}

		chans.setErr("s5", nil)
		cutoff2 := cutoff1.Add(300 * time.Second)
		run2, err := svc.startAt(ctx, rule.ID, true, cutoff2)
		if err != nil || run2.ID == "" {
			t.Fatalf("M4 R2 violation: retry at T+300s must pick up m_s5, got run=%+v err=%v", run2, err)
		}
		waitRunTerminal(t, ctx, svc, run2.ID)

		st5, err := store.AutomationSessionState(ctx, rule.ID, chID, "s5")
		if err != nil {
			t.Fatal(err)
		}
		if st5.LastProcessedAt == nil || !st5.LastProcessedAt.Equal(cutoff2) || st5.LastProcessedMsgID != "m_s5" {
			t.Fatalf("M4 R2 violation: expected s5 watermark=(%v, 'm_s5'), got (%v, %q)", cutoff2, st5.LastProcessedAt, st5.LastProcessedMsgID)
		}

		cutoff3 := cutoff2.Add(300 * time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff3.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		run3, err := svc.startAt(ctx, rule.ID, true, cutoff3)
		if err != nil || run3.ID != "" {
			t.Fatalf("expected cycle 3 to skip empty after m_s5 settled, got run=%+v err=%v", run3, err)
		}
		if got := runner.calls.Load(); got != 1 {
			t.Fatalf("expected strictly 1 script execution processing m_s5 once, got %d", got)
		}
	})
}

// TestWave5M5FirstCycleNoHistoryFailOrCancelRetriesOverlap verifies R2 M5:
// Without any prior historical watermark, when Cycle 1 (at T+600s) processes overlap_retry (at T+315s)
// and either fails or is canceled via engine.Cancel while Cycle 2 (at T+900s) is queued as deferred scan:
// Cycle 2 MUST retain the first window start, retry overlap_retry (total script executions=2),
// and advance the watermark upon success.
func TestWave5M5FirstCycleNoHistoryFailOrCancelRetriesOverlap(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m5-r2-no-hist-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts

		baseT := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		cutoff1 := baseT.Add(600 * time.Second)
		cutoff2 := baseT.Add(900 * time.Second)

		for _, tc := range []struct {
			name      string
			sessionID string
			msgID     string
			cancel    bool
		}{
			{name: "first_cycle_fails", sessionID: "s_fail", msgID: "overlap_retry", cancel: false},
			{name: "first_cycle_canceled", sessionID: "s_cancel", msgID: "overlap_cancel", cancel: true},
		} {
			entered1 := make(chan struct{})
			release1 := make(chan struct{})
			var relOnce sync.Once
			doRelease := func() { relOnce.Do(func() { close(release1) }) }
			t.Cleanup(doRelease)
			secondDone := make(chan struct{})
			var secondOnce sync.Once

			runner := &blockingScriptRunner{
				onCall: func(n int32, callCtx context.Context, _ runtime.Request) (runtime.Result, error) {
					if n == 1 {
						close(entered1)
						select {
						case <-release1:
						case <-callCtx.Done():
							return runtime.Result{}, callCtx.Err()
						}
						return runtime.Result{}, errors.ErrUpstream.New("synthetic first-cycle failure")
					}
					secondOnce.Do(func() { close(secondDone) })
					return runtime.Result{Output: jsontext.Value(`{"retried":true}`)}, nil
				},
			}
			svc.SetScriptRunner(runner)

			chans.addMsg(model.Message{ID: tc.msgID, ChannelID: chID, SessionID: tc.sessionID, SenderID: "u1", Content: "retry-me", Time: baseT.Add(315 * time.Second)})
			rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("M5 R2 " + tc.name),
				Trigger:      new("interval"),
				EverySeconds: new(int64(300)),
				SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{tc.sessionID}}}),
				Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff1.Add(-time.Second)}); err != nil {
				t.Fatal(err)
			}

			run1, err := svc.startAt(ctx, rule.ID, true, cutoff1)
			if err != nil || run1.ID == "" {
				t.Fatalf("%s run1 startAt: run=%+v err=%v", tc.name, run1, err)
			}
			<-entered1

			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff2.Add(-time.Second)}); err != nil {
				t.Fatal(err)
			}
			run2, err := svc.startAt(ctx, rule.ID, true, cutoff2)
			if err != nil || run2.ID == "" {
				t.Fatalf("%s cycle 2 startAt during in-flight run1: run=%+v err=%v", tc.name, run2, err)
			}

			if tc.cancel {
				if err := svc.engine.Cancel(run1.ID); err != nil {
					t.Fatalf("%s engine.Cancel(run1): %v", tc.name, err)
				}
			} else {
				doRelease()
			}
			waitRunTerminal(t, ctx, svc, run1.ID)

			select {
			case <-secondDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("M5 R2 violation (%s): deferred cycle did not retry %s after first cycle ended without prior watermark (calls=%d)", tc.name, tc.msgID, runner.calls.Load())
			}
			waitRunTerminal(t, ctx, svc, run2.ID)

			if got := runner.calls.Load(); got != 2 {
				t.Fatalf("M5 R2 violation (%s): expected 2 script executions, got %d", tc.name, got)
			}
			st, err := store.AutomationSessionState(ctx, rule.ID, chID, tc.sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if st.LastProcessedAt == nil || !st.LastProcessedAt.Equal(cutoff2) || st.LastProcessedMsgID != tc.msgID {
				t.Fatalf("M5 R2 violation (%s): expected watermark=(%v, %q), got (%v, %q)", tc.name, cutoff2, tc.msgID, st.LastProcessedAt, st.LastProcessedMsgID)
			}
			if st.PendingWindowStart != nil {
				t.Fatalf("M5 R2 violation (%s): expected pending_window_start cleared after success, got %v", tc.name, st.PendingWindowStart)
			}
		}
	})
}

// TestWave5M6ImmediateStartAtReconcilesUnsettledWatermarksBeforeProbe verifies R2 M6:
// With s1 already at watermark prev and s2 first-scanned, injecting a transient DB failure on s2
// during SettleAssignmentWatermarks rolls back s1 to prev and leaves watermark_settled_at IS NULL.
// When the next scheduled cycle enters startAt BEFORE dispatchManual reconciles watermarks (with no new messages):
//   - If reconciliation still fails, startAt aborts without re-executing the script.
//   - Once DB recovers, startAt reconciles both watermarks first, sees 0 new messages, skips creating a Run,
//     and keeps total script executions strictly 1.
func TestWave5M6ImmediateStartAtReconcilesUnsettledWatermarksBeforeProbe(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m6-r2-startat-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts
		runner := &blockingScriptRunner{}
		svc.SetScriptRunner(runner)

		cutoff1 := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		prevAt := cutoff1.Add(-300 * time.Second)
		chans.addMsg(model.Message{ID: "m_s1", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "one", Time: cutoff1.Add(-time.Minute)})
		chans.addMsg(model.Message{ID: "m_s2", ChannelID: chID, SessionID: "s2", SenderID: "u2", Content: "two", Time: cutoff1.Add(-30 * time.Second)})

		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M6 R2 Immediate Reconcile Rule"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1", "s2"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AdvanceAutomationSessionWatermark(ctx, rule.ID, chID, "s1", prevAt, "m_prev"); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff1.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}

		var failS2Watermark atomic.Bool
		var injectedS2Count atomic.Int32
		failS2Watermark.Store(true)
		cbCreate := "test:m6_r2_fail_s2_create:" + string(rule.ID)
		if err := h.Write().Callback().Create().Before("gorm:create").Register(cbCreate, func(tx *gorm.DB) {
			if !failS2Watermark.Load() || tx.Statement == nil || tx.Statement.Table != "automation_session_states" {
				return
			}
			if row, ok := tx.Statement.Dest.(*model.AutomationSessionState); ok && row != nil && row.SessionID == "s2" && row.LastProcessedAt != nil {
				injectedS2Count.Add(1)
				_ = tx.AddError(errors.ErrUnavailable.New("synthetic s2 watermark create failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Create().Remove(cbCreate) })

		cbUpdate := "test:m6_r2_fail_s2_update:" + string(rule.ID)
		if err := h.Write().Callback().Update().Before("gorm:update").Register(cbUpdate, func(tx *gorm.DB) {
			if !failS2Watermark.Load() || tx.Statement == nil || tx.Statement.Table != "automation_session_states" {
				return
			}
			if dest, ok := tx.Statement.Dest.(map[string]any); ok {
				if msgID, ok := dest["last_processed_msg_id"].(string); ok && msgID == "m_s2" {
					injectedS2Count.Add(1)
					_ = tx.AddError(errors.ErrUnavailable.New("synthetic s2 watermark update failure"))
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Update().Remove(cbUpdate) })

		run1, err := svc.startAt(ctx, rule.ID, true, cutoff1)
		if err != nil || run1.ID == "" {
			t.Fatalf("run1 startAt: run=%+v err=%v", run1, err)
		}
		waitRunTerminal(t, ctx, svc, run1.ID)

		if injectedS2Count.Load() < 1 {
			t.Fatal("expected synthetic s2 watermark advancement failure to fire")
		}
		st1RolledBack, err := store.AutomationSessionState(ctx, rule.ID, chID, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if st1RolledBack.LastProcessedAt == nil || !st1RolledBack.LastProcessedAt.Equal(prevAt) || st1RolledBack.LastProcessedMsgID != "m_prev" {
			t.Fatalf("expected s1 rolled back to prev watermark, got (%v, %q)", st1RolledBack.LastProcessedAt, st1RolledBack.LastProcessedMsgID)
		}

		cutoff2 := cutoff1.Add(300 * time.Second)
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": cutoff2.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		if runErr, err := svc.startAt(ctx, rule.ID, true, cutoff2); err == nil || runErr.ID != "" {
			t.Fatalf("M6 R2 violation: startAt must fail closed when watermark reconciliation fails, got run=%+v err=%v", runErr, err)
		}
		if got := runner.calls.Load(); got != 1 {
			t.Fatalf("M6 R2 violation: script re-executed while watermark reconciliation failed, got %d calls", got)
		}

		failS2Watermark.Store(false)
		run2, err := svc.startAt(ctx, rule.ID, true, cutoff2)
		if err != nil || run2.ID != "" {
			t.Fatalf("M6 R2 violation: startAt after watermark reconciliation should skip empty cycle with 0 new runs, got run=%+v err=%v", run2, err)
		}
		if got := runner.calls.Load(); got != 1 {
			t.Fatalf("M6 R2 violation: expected strictly 1 script execution total, got %d", got)
		}
		for _, want := range []struct {
			sid string
			msg string
		}{
			{"s1", "m_s1"},
			{"s2", "m_s2"},
		} {
			st, stErr := store.AutomationSessionState(ctx, rule.ID, chID, want.sid)
			if stErr != nil {
				t.Fatal(stErr)
			}
			if st.LastProcessedAt == nil || !st.LastProcessedAt.Equal(cutoff1) || st.LastProcessedMsgID != want.msg {
				t.Fatalf("M6 R2 violation: %s watermark=(%v, %q), want (%v, %q)", want.sid, st.LastProcessedAt, st.LastProcessedMsgID, cutoff1, want.msg)
			}
		}
		assign1, err := store.Assignment(ctx, run1.ID)
		if err != nil || assign1.WatermarkSettledAt == nil {
			t.Fatalf("expected run1 watermark_settled_at to be populated after startAt reconciliation, got %+v err=%v", assign1, err)
		}
	})
}

// TestWave5M8DeferredScanChannelErrorDoesNotAbortListenOrHealthyRules verifies R2 M8:
// When ruleA has a queued deferred-scan cycle whose sole source channel returns an upstream error,
// starting a fresh task.Service and calling Listen MUST return nil (not abort application startup),
// continue dispatching healthy queued rules, and preserve ruleA's schedule_error and queued retry window.
func TestWave5M8DeferredScanChannelErrorDoesNotAbortListenOrHealthyRules(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m8-r2-channel-err-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		chans := &probeChannels{}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		svc.accounts = accounts

		baseT := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))
		wmAt := baseT.Add(300 * time.Second)
		cutoff1 := baseT.Add(600 * time.Second)
		cutoff2 := baseT.Add(900 * time.Second)

		entered1 := make(chan struct{})
		release1 := make(chan struct{})
		var relOnce sync.Once
		doRelease := func() { relOnce.Do(func() { close(release1) }) }
		t.Cleanup(doRelease)

		runner1 := &blockingScriptRunner{
			onCall: func(n int32, callCtx context.Context, _ runtime.Request) (runtime.Result, error) {
				if n == 1 {
					close(entered1)
					select {
					case <-release1:
					case <-callCtx.Done():
						return runtime.Result{}, callCtx.Err()
					}
				}
				return runtime.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
			},
		}
		svc.SetScriptRunner(runner1)

		chans.addMsg(model.Message{ID: "overlap", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "m1", Time: baseT.Add(315 * time.Second)})
		ruleA, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M8 Failing Deferred Rule"),
			Trigger:      new("interval"),
			EverySeconds: new(int64(300)),
			SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1"}}}),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AdvanceAutomationSessionWatermark(ctx, ruleA.ID, chID, "s1", wmAt, "m_prev"); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, ruleA.ID, map[string]any{"next_run_at": cutoff1.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}

		run1, err := svc.startAt(ctx, ruleA.ID, true, cutoff1)
		if err != nil || run1.ID == "" {
			t.Fatalf("run1 startAt: run=%+v err=%v", run1, err)
		}
		<-entered1

		if err := store.UpdateAutomation(ctx, ruleA.ID, map[string]any{"next_run_at": cutoff2.Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		deferredRun, err := svc.startAt(ctx, ruleA.ID, true, cutoff2)
		if err != nil || deferredRun.ID == "" {
			t.Fatalf("deferred cycle startAt: run=%+v err=%v", deferredRun, err)
		}

		chans.setErr("s1", errors.ErrUpstream.New("single channel unavailable"))
		doRelease()
		waitRunTerminal(t, ctx, svc, run1.ID)

		healthyRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("M8 Healthy Rule"),
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: "export default () => ({ healthy: true })"},
		})
		if err != nil {
			t.Fatal(err)
		}
		healthyCfg, err := svc.snapshot(ctx, healthyRule, sqltype.NormalizeTime(time.Now()), nil)
		if err != nil {
			t.Fatal(err)
		}
		healthyCfg.Origin = startOrigin(ctx, healthyRule, false)
		rawHealthyCfg, err := sqltype.EncodeJSON(healthyCfg)
		if err != nil {
			t.Fatal(err)
		}
		healthyAssign, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:            base.NewRunID(),
			AutomationID:  healthyRule.ID,
			PriorityClass: model.PriorityForeground,
			Lane:          string(healthyRule.ID),
			Subject:       healthyCfg.Subject,
			OriginKind:    healthyCfg.Origin.Kind,
			Config:        rawHealthyCfg,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}

		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })

		restartedSvc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		restartedSvc.accounts = accounts
		healthyDone := make(chan struct{})
		var healthyOnce sync.Once
		restartedRunner := &blockingScriptRunner{
			onCall: func(_ int32, _ context.Context, _ runtime.Request) (runtime.Result, error) {
				healthyOnce.Do(func() { close(healthyDone) })
				return runtime.Result{Output: jsontext.Value(`{"healthy":true}`)}, nil
			},
		}
		restartedSvc.SetScriptRunner(restartedRunner)

		if err := restartedSvc.Listen(ctx, hub); err != nil {
			t.Fatalf("M8 R2 violation: Listen must not fail due to single channel upstream error on deferred rule, got: %v", err)
		}
		t.Cleanup(restartedSvc.Close)

		select {
		case <-healthyDone:
		case <-time.After(5 * time.Second):
			t.Fatal("M8 R2 violation: healthy queued rule was starved during Listen startup")
		}
		waitRunTerminal(t, ctx, restartedSvc, healthyAssign.ID)

		ruleAAfter, err := store.Automation(ctx, ruleA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(ruleAAfter.ScheduleError, "single channel unavailable") {
			t.Fatalf("M8 R2 violation: expected ruleA schedule_error to record upstream error, got %q", ruleAAfter.ScheduleError)
		}
		deferredAfter, err := store.Assignment(ctx, deferredRun.ID)
		if err != nil {
			t.Fatalf("M8 R2 violation: deferred retry assignment must be preserved, got err=%v", err)
		}
		if deferredAfter.Status != "queued" || !deferredAfter.DeferredScan {
			t.Fatalf("M8 R2 violation: expected deferred assignment to remain queued+deferred_scan, got status=%q deferred=%v", deferredAfter.Status, deferredAfter.DeferredScan)
		}

		chans.setErr("s1", nil)
		deadline := time.Now().Add(3 * time.Second)
		for {
			if err := restartedSvc.dispatchManual(ctx); err != nil {
				t.Fatalf("dispatchManual after s1 recovery: %v", err)
			}
			_, err := store.Assignment(ctx, deferredRun.ID)
			if errors.Is(err, errors.ErrNotFound) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected empty deferred assignment to be cleaned up after s1 recovery, got err=%v", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		ruleARecovered, err := store.Automation(ctx, ruleA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if ruleARecovered.ScheduleError != "" {
			t.Fatalf("expected ruleA schedule_error cleared after recovery, got %q", ruleARecovered.ScheduleError)
		}
	})
}

// TestWave5M4RollbackRetryAnchorsWindowToPreservedNextRunAt verifies R3 M4:
// After an initial scheduled scan rolls back without writing watermarks or pending_window_start
// (preserving next_run_at), retrying later MUST anchor the fallback lookback window to the
// preserved rule.NextRunAt (never shortening the window to retry cutoff), covering:
//  1. 300s interval, s5 message at T-299.5s, retry at T+1s;
//  2. 300s interval, s5 message at T-60s, retry at T+250s;
//  3. 5m cron "*/5 * * * *", due 08:00:00 UTC, first scan 08:00:00.500, retry at 08:05:00.500.
func TestWave5M4RollbackRetryAnchorsWindowToPreservedNextRunAt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m4-r3-anchor-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}

		baseT := sqltype.NormalizeTime(time.Now().UTC().Truncate(time.Hour).Add(time.Hour))

		cases := []struct {
			name        string
			trigger     string
			everySec    int64
			cronExpr    string
			due1        time.Time
			cutoff1     time.Time
			s1Time      time.Time
			s2Time      time.Time
			s5Time      time.Time
			cutoff2     time.Time
			wantNextAt2 time.Time
			cutoff3     time.Time
		}{
			{
				name:        "interval_300s_retry_T_plus_1s",
				trigger:     "interval",
				everySec:    300,
				due1:        baseT,
				cutoff1:     baseT,
				s1Time:      baseT.Add(-time.Minute),
				s2Time:      baseT.Add(-30 * time.Second),
				s5Time:      baseT.Add(-299500 * time.Millisecond),
				cutoff2:     baseT.Add(time.Second),
				wantNextAt2: baseT.Add(300 * time.Second),
				cutoff3:     baseT.Add(301 * time.Second),
			},
			{
				name:        "interval_300s_retry_T_plus_250s",
				trigger:     "interval",
				everySec:    300,
				due1:        baseT,
				cutoff1:     baseT,
				s1Time:      baseT.Add(-time.Minute),
				s2Time:      baseT.Add(-30 * time.Second),
				s5Time:      baseT.Add(-time.Minute),
				cutoff2:     baseT.Add(250 * time.Second),
				wantNextAt2: baseT.Add(300 * time.Second),
				cutoff3:     baseT.Add(301 * time.Second),
			},
			{
				name:        "cron_5m_retry_across_tick_08_05",
				trigger:     "cron",
				cronExpr:    "*/5 * * * *",
				due1:        baseT,
				cutoff1:     baseT.Add(500 * time.Millisecond),
				s1Time:      baseT.Add(-time.Minute),
				s2Time:      baseT.Add(-30 * time.Second),
				s5Time:      baseT.Add(-4 * time.Minute),
				cutoff2:     baseT.Add(5*time.Minute + 500*time.Millisecond),
				wantNextAt2: baseT.Add(10 * time.Minute),
				cutoff3:     baseT.Add(10*time.Minute + 500*time.Millisecond),
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				chans := &probeChannels{}
				svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
				svc.accounts = accounts
				runner := &blockingScriptRunner{}
				svc.SetScriptRunner(runner)

				chans.addMsg(model.Message{ID: "m_s1", ChannelID: chID, SessionID: "s1", SenderID: "u1", Content: "msg1", Time: tc.s1Time})
				chans.addMsg(model.Message{ID: "m_s2", ChannelID: chID, SessionID: "s2", SenderID: "u2", Content: "msg2", Time: tc.s2Time})
				chans.addMsg(model.Message{ID: "m_s5", ChannelID: chID, SessionID: "s5", SenderID: "u5", Content: "msg5", Time: tc.s5Time})
				chans.setErr("s5", errors.ErrUpstream.New("s5 temporary outage"))

				changes := model.AutomationChanges{
					Name:         new("M4 R3 " + tc.name),
					Trigger:      new(tc.trigger),
					SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1", "s2", "s3", "s4", "s5"}}}),
					Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
				}
				if tc.trigger == "interval" {
					changes.EverySeconds = new(tc.everySec)
				} else {
					changes.Cron = new(tc.cronExpr)
				}
				rule, err := svc.Create(ctx, auth.LocalAdmin, changes)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": tc.due1}); err != nil {
					t.Fatal(err)
				}

				var injectedS5 atomic.Bool
				cbName := "test:m4_r3_fail_s5_pending:" + string(rule.ID)
				if err := h.Write().Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
					if tx.Statement != nil && tx.Statement.Table == "automation_session_states" {
						if row, ok := tx.Statement.Dest.(*model.AutomationSessionState); ok && row != nil && row.AutomationID == rule.ID && row.SessionID == "s5" && !injectedS5.Swap(true) {
							_ = tx.AddError(errors.ErrUnavailable.New("synthetic s5 pending_window_start write failure"))
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = h.Write().Callback().Create().Remove(cbName)
				})

				run1, err1 := svc.startAt(ctx, rule.ID, true, tc.cutoff1)
				if run1.ID != "" {
					waitRunTerminal(t, ctx, svc, run1.ID)
				}
				if !injectedS5.Load() {
					t.Fatal("expected synthetic s5 pending_window_start write failure to fire")
				}
				if err1 == nil {
					t.Fatalf("expected cycle 1 rollback error, got nil (run1=%+v)", run1)
				}
				ruleAfterFail, err := store.Automation(ctx, rule.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !sqltype.NormalizeTime(ruleAfterFail.NextRunAt).Equal(sqltype.NormalizeTime(tc.due1)) {
					t.Fatalf("expected next_run_at preserved at %v after rollback, got %v", tc.due1, ruleAfterFail.NextRunAt)
				}

				chans.setErr("s5", nil)
				run2, err := svc.startAt(ctx, rule.ID, true, tc.cutoff2)
				if err != nil || run2.ID == "" {
					t.Fatalf("M4 R3 violation: retry at %v must pick up m_s5, got run=%+v err=%v", tc.cutoff2, run2, err)
				}
				waitRunTerminal(t, ctx, svc, run2.ID)

				st5, err := store.AutomationSessionState(ctx, rule.ID, chID, "s5")
				if err != nil {
					t.Fatal(err)
				}
				if st5.LastProcessedAt == nil || !st5.LastProcessedAt.Equal(tc.cutoff2) || st5.LastProcessedMsgID != "m_s5" {
					t.Fatalf("M4 R3 violation: expected s5 watermark=(%v, 'm_s5'), got (%v, %q)", tc.cutoff2, st5.LastProcessedAt, st5.LastProcessedMsgID)
				}
				ruleAfterRetry, err := store.Automation(ctx, rule.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !sqltype.NormalizeTime(ruleAfterRetry.NextRunAt).Equal(sqltype.NormalizeTime(tc.wantNextAt2)) {
					t.Fatalf("expected next_run_at=%v after retry, got %v", tc.wantNextAt2, ruleAfterRetry.NextRunAt)
				}

				run3, err := svc.startAt(ctx, rule.ID, true, tc.cutoff3)
				if err != nil || run3.ID != "" {
					t.Fatalf("expected empty cycle at %v to skip with 0 runs, got run=%+v err=%v", tc.cutoff3, run3, err)
				}
				if got := runner.calls.Load(); got != 1 {
					t.Fatalf("expected strictly 1 script execution across retry + empty cycle, got %d", got)
				}
			})
		}
	})
}
