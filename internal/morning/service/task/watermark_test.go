package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type watermarkScriptRunner struct {
	mu      sync.Mutex
	inputs  []jsontext.Value
	failRun atomic.Bool
}

func (r *watermarkScriptRunner) Run(_ context.Context, req runtime.Request) (runtime.Result, error) {
	r.mu.Lock()
	r.inputs = append(r.inputs, append(jsontext.Value(nil), req.Input...))
	r.mu.Unlock()
	if r.failRun.Load() {
		return runtime.Result{}, errors.ErrUpstream.New("simulated script failure")
	}
	return runtime.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
}

func (r *watermarkScriptRunner) snapshotInputs() []jsontext.Value {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]jsontext.Value, len(r.inputs))
	copy(out, r.inputs)
	return out
}

type watermarkChannels struct {
	emptyChannels
	mu   sync.Mutex
	msgs map[string][]model.Message
}

func (c *watermarkChannels) addMessage(m model.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.msgs == nil {
		c.msgs = map[string][]model.Message{}
	}
	c.msgs[m.SessionID] = append(c.msgs[m.SessionID], m)
}

func (c *watermarkChannels) GetMessage(_ context.Context, _ base.ChannelID, sessionID, msgID string) (model.Message, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.msgs[sessionID] {
		if m.ID == msgID {
			return m, nil
		}
	}
	return model.Message{}, errors.ErrNotFound
}

func (c *watermarkChannels) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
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

func waitRunCallbacks(t *testing.T, engine *workflow.Engine, id base.RunID) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for engine.Active(id) {
		if time.Now().After(deadline) {
			t.Fatalf("Run %s still has active completion callbacks", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func isTerminalRunStatus(status string) bool {
	switch status {
	case "succeeded", "failed", "canceled", "partial":
		return true
	default:
		return false
	}
}

func waitRunTerminal(t *testing.T, ctx context.Context, service *Service, id base.RunID) {
	t.Helper()
	if id == "" {
		t.Fatal("waitRunTerminal called with empty RunID")
	}
	const timeout = 15 * time.Second
	deadline := time.Now().Add(timeout)
	var lastStatus string
	var lastErr error
	var lastActive bool
	for {
		if service.engine.Active(id) {
			waitCtx, cancel := context.WithDeadline(ctx, deadline)
			err := service.engine.Wait(waitCtx, id)
			cancel()
			if err != nil && ctx.Err() != nil {
				t.Fatalf("context ended while waiting for Run %s: %v", id, err)
			}
		}
		run, err := service.records.Run(ctx, id)
		active := service.engine.Active(id)
		lastStatus, lastErr, lastActive = run.Status, err, active
		if err == nil && isTerminalRunStatus(run.Status) && !active {
			return
		}
		if time.Now().After(deadline) {
			var asgnStatus string
			var asgnErr error
			if service.store != nil {
				asgn, err := service.store.Assignment(ctx, id)
				asgnStatus, asgnErr = asgn.Status, err
			}
			t.Fatalf(
				"timed out waiting for Run %s to reach terminal state after %s: status=%q recordErr=%v engineActive=%v assignmentStatus=%q assignmentErr=%v",
				id, timeout, lastStatus, lastErr, lastActive, asgnStatus, asgnErr,
			)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("context canceled waiting for Run %s: %v", id, ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

type barrierScriptRunner struct {
	mu      sync.Mutex
	inputs  []jsontext.Value
	entered chan struct{}
	release chan struct{}
	block   atomic.Bool
}

func (r *barrierScriptRunner) Run(_ context.Context, req runtime.Request) (runtime.Result, error) {
	r.mu.Lock()
	r.inputs = append(r.inputs, append(jsontext.Value(nil), req.Input...))
	entered, release := r.entered, r.release
	r.mu.Unlock()
	if r.block.Swap(false) && entered != nil && release != nil {
		close(entered)
		<-release
	}
	return runtime.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
}

func (r *barrierScriptRunner) armBarrier() (entered, release chan struct{}) {
	entered = make(chan struct{})
	release = make(chan struct{})
	r.mu.Lock()
	r.entered = entered
	r.release = release
	r.mu.Unlock()
	r.block.Store(true)
	return entered, release
}

func TestMessageDebouncePreservesFirstTriggerAndAdvancesWatermark(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "wm-msg-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		channels := &watermarkChannels{}
		service := windowFixture(t, h, store, channels, nil, &recordingPublisher{})
		service.accounts = accounts
		runner := &watermarkScriptRunner{}
		service.SetScriptRunner(runner)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:            new("Debounced watcher"),
			Trigger:         new("message"),
			DebounceSeconds: new(int64(1)),
			SessionRules:    new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room_1"}}}),
			Action:          &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}

		baseTime := time.Now().UTC().Truncate(time.Hour)
		admitMsg := func(seq int64, msgID string, at time.Time) {
			t.Helper()
			m := model.Message{ID: msgID, ChannelID: chID, SessionID: "room_1", SenderID: "alice", Content: "msg " + msgID, Time: at}
			channels.addMessage(m)
			mi := messageInput(m)
			rawIn, encErr := sqltype.EncodeJSON(mi)
			if encErr != nil {
				t.Fatal(encErr)
			}
			attempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
			evExec := model.EventExecution{
				Sequence:     seq,
				AutomationID: rule.ID,
				ChannelID:    chID,
				SessionID:    "room_1",
				Type:         model.MessageCreated,
				MessageID:    msgID,
				Coalesce:     "latest",
				Status:       "queued",
				Input:        rawIn,
				Attempts:     attempts,
			}
			if err := h.Write().WithContext(ctx).Create(&evExec).Error; err != nil {
				t.Fatal(err)
			}
			key := messageKey{automationID: rule.ID, session: model.SessionRef{ChannelID: chID, SessionID: "room_1"}}
			if !service.admit(ctx, key, messageTrigger{sequence: seq, coalesce: "latest", message: mi, arrived: at}) {
				t.Fatalf("failed to admit message %s", msgID)
			}
		}

		t1 := baseTime
		t5 := baseTime.Add(4 * time.Second)
		for i := range 5 {
			admitMsg(int64(i+1), "m"+string(rune('1'+i)), baseTime.Add(time.Duration(i)*time.Second))
			time.Sleep(40 * time.Millisecond)
		}

		deadline := time.Now().Add(8 * time.Second)
		var state model.AutomationSessionState
		for time.Now().Before(deadline) {
			state, err = store.AutomationSessionState(ctx, rule.ID, chID, "room_1")
			if err == nil && state.LastProcessedAt != nil {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if state.LastProcessedAt == nil || !state.LastProcessedAt.Equal(t5) || state.LastProcessedMsgID != "m5" {
			t.Fatalf("after debounced Run 1, watermark = (%v, %q), want (%v, %q)", state.LastProcessedAt, state.LastProcessedMsgID, t5, "m5")
		}

		inputs := runner.snapshotInputs()
		if len(inputs) != 1 {
			t.Fatalf("expected 1 coalesced debounced Run, got %d", len(inputs))
		}
		var payload1 struct {
			Trigger struct {
				Sources        []model.InvocationSource `json:"sources"`
				MaterialWindow *model.MaterialWindow    `json:"materialWindow"`
			} `json:"trigger"`
		}
		if err := json.Unmarshal(inputs[0], &payload1); err != nil {
			t.Fatalf("decode Run 1 payload: %v (%s)", err, inputs[0])
		}
		mw1 := payload1.Trigger.MaterialWindow
		if mw1 == nil || !mw1.Start.Equal(t1) || !mw1.End.Equal(t5) || mw1.AfterMsgID != "" {
			t.Fatalf("Run 1 materialWindow = %+v, want Start=%v End=%v AfterMsgID=''", mw1, t1, t5)
		}
		if len(payload1.Trigger.Sources) != 1 || payload1.Trigger.Sources[0].Window == nil || !payload1.Trigger.Sources[0].Window.Start.Equal(t1) || !payload1.Trigger.Sources[0].Window.End.Equal(t5) {
			t.Fatalf("Run 1 sources[0].window = %+v", payload1.Trigger.Sources)
		}

		execSvc := execution.New(store, service.records, service.engine, nil)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/automations/"+string(rule.ID)+"/sessions", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /automations/%s/sessions = %d: %s", rule.ID, rec.Code, rec.Body.String())
		}
		var sessEnv struct {
			Data morninghttp.AutomationSessionsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &sessEnv); err != nil {
			t.Fatal(err)
		}
		if len(sessEnv.Data.Items) != 1 || sessEnv.Data.Items[0].LastProcessedAt == nil || !sessEnv.Data.Items[0].LastProcessedAt.Equal(t5) || sessEnv.Data.Items[0].LastProcessedMsgID != "m5" {
			t.Fatalf("HTTP session state missing watermark: %+v", sessEnv.Data.Items)
		}

		runner.failRun.Store(true)
		t6 := baseTime.Add(10 * time.Second)
		admitMsg(6, "m6", t6)
		deadlineFail := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadlineFail) {
			if len(runner.snapshotInputs()) >= 2 {
				time.Sleep(150 * time.Millisecond)
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		stateAfterFail, err := store.AutomationSessionState(ctx, rule.ID, chID, "room_1")
		if err != nil {
			t.Fatal(err)
		}
		if stateAfterFail.LastProcessedAt == nil || !stateAfterFail.LastProcessedAt.Equal(t5) || stateAfterFail.LastProcessedMsgID != "m5" {
			t.Fatalf("failed Run advanced watermark: (%v, %q), want (%v, %q)", stateAfterFail.LastProcessedAt, stateAfterFail.LastProcessedMsgID, t5, "m5")
		}

		runner.failRun.Store(false)
		for range 50 {
			service.mu.Lock()
			busy := service.messageBusy(rule.ID)
			service.mu.Unlock()
			if !busy {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if _, err := service.Start(ctx, auth.LocalAdmin, rule.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("manual Start on message rule err = %v, want ErrInvalidArgument", err)
		}
		stateAfterManual, err := store.AutomationSessionState(ctx, rule.ID, chID, "room_1")
		if err != nil {
			t.Fatal(err)
		}
		if stateAfterManual.LastProcessedAt == nil || !stateAfterManual.LastProcessedAt.Equal(t5) || stateAfterManual.LastProcessedMsgID != "m5" {
			t.Fatalf("rejected manual Start mutated watermark: (%v, %q), want (%v, %q)", stateAfterManual.LastProcessedAt, stateAfterManual.LastProcessedMsgID, t5, "m5")
		}

		t7 := baseTime.Add(20 * time.Second)
		t8 := baseTime.Add(22 * time.Second)
		admitMsg(7, "m7", t7)
		time.Sleep(40 * time.Millisecond)
		admitMsg(8, "m8", t8)

		deadline2 := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline2) {
			state, err = store.AutomationSessionState(ctx, rule.ID, chID, "room_1")
			if err == nil && state.LastProcessedMsgID == "m8" {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if state.LastProcessedAt == nil || !state.LastProcessedAt.Equal(t8) || state.LastProcessedMsgID != "m8" {
			t.Fatalf("after second succeeded Run, watermark = (%v, %q), want (%v, %q)", state.LastProcessedAt, state.LastProcessedMsgID, t8, "m8")
		}

		allInputs := runner.snapshotInputs()
		lastInput := allInputs[len(allInputs)-1]
		var payload3 struct {
			Trigger struct {
				Sources        []model.InvocationSource `json:"sources"`
				MaterialWindow *model.MaterialWindow    `json:"materialWindow"`
			} `json:"trigger"`
		}
		if err := json.Unmarshal(lastInput, &payload3); err != nil {
			t.Fatalf("decode Run 3 payload: %v (%s)", err, lastInput)
		}
		mw3 := payload3.Trigger.MaterialWindow
		if mw3 == nil || !mw3.Start.Equal(t5) || !mw3.End.Equal(t8) || mw3.AfterMsgID != "m5" {
			t.Fatalf("Run 3 materialWindow = %+v, want Start=%v End=%v AfterMsgID='m5'", mw3, t5, t8)
		}
		if len(payload3.Trigger.Sources) != 1 || payload3.Trigger.Sources[0].Window == nil || payload3.Trigger.Sources[0].Window.AfterMsgID != "m5" {
			t.Fatalf("Run 3 sources[0].window = %+v", payload3.Trigger.Sources)
		}

		if err := store.AdvanceAutomationSessionWatermark(ctx, rule.ID, chID, "room_1", baseTime.Add(-time.Hour), "m_old"); err != nil {
			t.Fatal(err)
		}
		finalState, err := store.AutomationSessionState(ctx, rule.ID, chID, "room_1")
		if err != nil {
			t.Fatal(err)
		}
		if finalState.LastProcessedAt == nil || !finalState.LastProcessedAt.Equal(t8) || finalState.LastProcessedMsgID != "m8" {
			t.Fatalf("late historical timestamp moved watermark backwards: (%v, %q)", finalState.LastProcessedAt, finalState.LastProcessedMsgID)
		}
	})
}

func TestMultiSourceCronAndIntervalIndependentWatermarks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "wm-sched-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		channels := &watermarkChannels{}
		service := windowFixture(t, h, store, channels, nil, &recordingPublisher{})
		service.accounts = accounts
		runner := &watermarkScriptRunner{}
		service.SetScriptRunner(runner)

		cutoff := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
		priorWatermarkA := cutoff.Add(-10 * time.Minute)

		channels.addMessage(model.Message{ID: "ma_1", ChannelID: chID, SessionID: "sess_a", SenderID: "u1", Content: "a1", Time: cutoff.Add(-5 * time.Minute)})
		channels.addMessage(model.Message{ID: "ma_2", ChannelID: chID, SessionID: "sess_a", SenderID: "u1", Content: "a2", Time: cutoff.Add(-2 * time.Minute)})
		channels.addMessage(model.Message{ID: "mb_1", ChannelID: chID, SessionID: "sess_b", SenderID: "u2", Content: "b1", Time: cutoff.Add(-3 * time.Minute)})

		for _, tc := range []struct {
			name    string
			changes model.AutomationChanges
			wantFB  time.Time
		}{
			{
				name: "interval",
				changes: model.AutomationChanges{
					Name:         new("Multi-source interval"),
					Trigger:      new("interval"),
					EverySeconds: new(int64(1800)),
					SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"sess_a", "sess_b"}}}),
					Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
				},
				wantFB: cutoff.Add(-30 * time.Minute),
			},
			{
				name: "cron",
				changes: model.AutomationChanges{
					Name:         new("Multi-source cron"),
					Trigger:      new("cron"),
					Cron:         new("0 * * * *"),
					SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"sess_a", "sess_b"}}}),
					Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
				},
				wantFB: func() time.Time {
					start, _, err := cronWindow("0 * * * *", cutoff)
					if err != nil {
						t.Fatal(err)
					}
					return start
				}(),
			},
		} {
			rule, err := service.Create(ctx, auth.LocalAdmin, tc.changes)
			if err != nil {
				t.Fatalf("%s create: %v", tc.name, err)
			}
			if err := store.AdvanceAutomationSessionWatermark(ctx, rule.ID, chID, "sess_a", priorWatermarkA, "ma_0"); err != nil {
				t.Fatal(err)
			}

			manualRun, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
			if err != nil {
				t.Fatalf("%s manual Start: %v", tc.name, err)
			}
			waitRunTerminal(t, ctx, service, manualRun.ID)
			stAManual, _ := store.AutomationSessionState(ctx, rule.ID, chID, "sess_a")
			stBManual, _ := store.AutomationSessionState(ctx, rule.ID, chID, "sess_b")
			if stAManual.LastProcessedAt == nil || !stAManual.LastProcessedAt.Equal(priorWatermarkA) || stAManual.LastProcessedMsgID != "ma_0" {
				t.Fatalf("%s manual run mutated sess_a watermark: %+v", tc.name, stAManual)
			}
			if stBManual.LastProcessedAt != nil {
				t.Fatalf("%s manual run mutated sess_b watermark: %+v", tc.name, stBManual)
			}

			due := cutoff
			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due}); err != nil {
				t.Fatal(err)
			}
			runner.failRun.Store(true)
			failRun, err := service.startAt(ctx, rule.ID, true, cutoff)
			if err != nil {
				t.Fatalf("%s failed startAt: %v", tc.name, err)
			}
			waitRunTerminal(t, ctx, service, failRun.ID)
			stAFail, _ := store.AutomationSessionState(ctx, rule.ID, chID, "sess_a")
			stBFail, _ := store.AutomationSessionState(ctx, rule.ID, chID, "sess_b")
			if stAFail.LastProcessedAt == nil || !stAFail.LastProcessedAt.Equal(priorWatermarkA) || stBFail.LastProcessedAt != nil {
				t.Fatalf("%s failed scheduled run advanced watermarks: A=%+v B=%+v", tc.name, stAFail, stBFail)
			}

			runner.failRun.Store(false)
			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due}); err != nil {
				t.Fatal(err)
			}
			okRun, err := service.startAt(ctx, rule.ID, true, cutoff)
			if err != nil {
				t.Fatalf("%s succeeded startAt: %v", tc.name, err)
			}
			waitRunTerminal(t, ctx, service, okRun.ID)

			saved, err := service.records.Run(ctx, okRun.ID)
			if err != nil || saved.Status != "succeeded" {
				t.Fatalf("%s saved run = %+v err=%v", tc.name, saved, err)
			}
			cfg, err := saved.Config.Decode[model.RunConfig]()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Invocation == nil || len(cfg.Invocation.Sources) != 2 {
				t.Fatalf("%s expected 2 sources in Invocation, got %+v", tc.name, cfg.Invocation)
			}
			srcA, srcB := cfg.Invocation.Sources[0], cfg.Invocation.Sources[1]
			if srcA.SessionID != "sess_a" || srcA.Window == nil || !srcA.Window.Start.Equal(priorWatermarkA) || !srcA.Window.End.Equal(cutoff) || srcA.Window.AfterMsgID != "ma_0" {
				t.Fatalf("%s sess_a window mismatch: %+v", tc.name, srcA)
			}
			if srcB.SessionID != "sess_b" || srcB.Window == nil || !srcB.Window.Start.Equal(tc.wantFB) || !srcB.Window.End.Equal(cutoff) || srcB.Window.AfterMsgID != "" {
				t.Fatalf("%s sess_b window mismatch: %+v (want Start=%v)", tc.name, srcB, tc.wantFB)
			}

			stA, err := store.AutomationSessionState(ctx, rule.ID, chID, "sess_a")
			if err != nil {
				t.Fatal(err)
			}
			stB, err := store.AutomationSessionState(ctx, rule.ID, chID, "sess_b")
			if err != nil {
				t.Fatal(err)
			}
			if stA.LastProcessedAt == nil || !stA.LastProcessedAt.Equal(cutoff) || stA.LastProcessedMsgID != "ma_2" {
				t.Fatalf("%s sess_a watermark after success = (%v, %q), want (%v, 'ma_2')", tc.name, stA.LastProcessedAt, stA.LastProcessedMsgID, cutoff)
			}
			if stB.LastProcessedAt == nil || !stB.LastProcessedAt.Equal(cutoff) || stB.LastProcessedMsgID != "mb_1" {
				t.Fatalf("%s sess_b watermark after success = (%v, %q), want (%v, 'mb_1')", tc.name, stB.LastProcessedAt, stB.LastProcessedMsgID, cutoff)
			}
		}
	})
}

func TestScheduledRunCancelBeforeTerminalPreservesWatermark(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "wm-cancel-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		channels := &watermarkChannels{}
		service := windowFixture(t, h, store, channels, nil, &recordingPublisher{})
		service.accounts = accounts
		runner := &barrierScriptRunner{}
		service.SetScriptRunner(runner)

		cutoff := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
		priorAt := cutoff.Add(-15 * time.Minute)
		channels.addMessage(model.Message{ID: "m1", ChannelID: chID, SessionID: "room_c", SenderID: "u1", Content: "hello", Time: cutoff.Add(-time.Minute)})

		for _, tc := range []struct {
			name    string
			changes model.AutomationChanges
		}{
			{
				name: "interval",
				changes: model.AutomationChanges{
					Name:         new("Cancel interval"),
					Trigger:      new("interval"),
					EverySeconds: new(int64(1800)),
					SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room_c"}}}),
					Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
				},
			},
			{
				name: "cron",
				changes: model.AutomationChanges{
					Name:         new("Cancel cron"),
					Trigger:      new("cron"),
					Cron:         new("0 * * * *"),
					SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room_c"}}}),
					Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
				},
			},
		} {
			rule, err := service.Create(ctx, auth.LocalAdmin, tc.changes)
			if err != nil {
				t.Fatalf("%s create: %v", tc.name, err)
			}
			if err := store.AdvanceAutomationSessionWatermark(ctx, rule.ID, chID, "room_c", priorAt, "m0"); err != nil {
				t.Fatal(err)
			}
			due := cutoff.Add(-time.Second)
			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due}); err != nil {
				t.Fatal(err)
			}

			entered, release := runner.armBarrier()
			canceledRun, err := service.startAt(ctx, rule.ID, true, cutoff)
			if err != nil {
				t.Fatalf("%s canceled startAt: %v", tc.name, err)
			}
			<-entered
			if err := service.engine.Cancel(canceledRun.ID); err != nil {
				t.Fatalf("%s engine.Cancel: %v", tc.name, err)
			}
			close(release)
			waitRunTerminal(t, ctx, service, canceledRun.ID)

			savedCanceled, err := service.records.Run(ctx, canceledRun.ID)
			if err != nil {
				t.Fatal(err)
			}
			if savedCanceled.Status != "canceled" {
				t.Fatalf("%s expected canceled status, got %q", tc.name, savedCanceled.Status)
			}
			stCanceled, err := store.AutomationSessionState(ctx, rule.ID, chID, "room_c")
			if err != nil {
				t.Fatal(err)
			}
			if stCanceled.LastProcessedAt == nil || !stCanceled.LastProcessedAt.Equal(priorAt) || stCanceled.LastProcessedMsgID != "m0" {
				t.Fatalf("%s canceled Run mutated watermark: (%v, %q), want (%v, %q)", tc.name, stCanceled.LastProcessedAt, stCanceled.LastProcessedMsgID, priorAt, "m0")
			}

			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due}); err != nil {
				t.Fatal(err)
			}
			okRun, err := service.startAt(ctx, rule.ID, true, cutoff)
			if err != nil {
				t.Fatalf("%s succeeded startAt: %v", tc.name, err)
			}
			waitRunTerminal(t, ctx, service, okRun.ID)

			savedOK, err := service.records.Run(ctx, okRun.ID)
			if err != nil || savedOK.Status != "succeeded" {
				t.Fatalf("%s expected succeeded status, got %+v err=%v", tc.name, savedOK, err)
			}
			stOK, err := store.AutomationSessionState(ctx, rule.ID, chID, "room_c")
			if err != nil {
				t.Fatal(err)
			}
			if stOK.LastProcessedAt == nil || !stOK.LastProcessedAt.Equal(cutoff) || stOK.LastProcessedMsgID != "m1" {
				t.Fatalf("%s succeeded Run watermark = (%v, %q), want (%v, %q)", tc.name, stOK.LastProcessedAt, stOK.LastProcessedMsgID, cutoff, "m1")
			}
		}
	})
}

func TestScheduledRunFreezesRightCursorBeforeExecution(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "wm-freeze-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}

		cutoff := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
		cutoff2 := cutoff.Add(time.Minute)

		for _, tc := range []struct {
			name        string
			sessionID   string
			lateMsgID   string
			lateMsgTime time.Time
		}{
			{
				name:        "same_timestamp_at_window_end",
				sessionID:   "sess_same",
				lateMsgID:   "m2",
				lateMsgTime: cutoff,
			},
			{
				name:        "later_timestamp_after_window_end",
				sessionID:   "sess_later",
				lateMsgID:   "m3",
				lateMsgTime: cutoff.Add(time.Second),
			},
		} {
			channels := &watermarkChannels{}
			channels.addMessage(model.Message{ID: "m1", ChannelID: chID, SessionID: tc.sessionID, SenderID: "u1", Content: "before", Time: cutoff})

			service := windowFixture(t, h, store, channels, nil, &recordingPublisher{})
			service.accounts = accounts
			runner := &barrierScriptRunner{}
			service.SetScriptRunner(runner)

			rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("Freeze " + tc.name),
				Trigger:      new("interval"),
				EverySeconds: new(int64(60)),
				SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{tc.sessionID}}}),
				Action:       &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
			})
			if err != nil {
				t.Fatalf("%s create: %v", tc.name, err)
			}

			due1 := cutoff.Add(-time.Second)
			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due1}); err != nil {
				t.Fatal(err)
			}
			entered, release := runner.armBarrier()
			run1, err := service.startAt(ctx, rule.ID, true, cutoff)
			if err != nil {
				t.Fatalf("%s run1 startAt: %v", tc.name, err)
			}
			<-entered
			channels.addMessage(model.Message{ID: tc.lateMsgID, ChannelID: chID, SessionID: tc.sessionID, SenderID: "u2", Content: "during", Time: tc.lateMsgTime})
			close(release)

			waitRunTerminal(t, ctx, service, run1.ID)

			saved1, err := service.records.Run(ctx, run1.ID)
			if err != nil || saved1.Status != "succeeded" {
				t.Fatalf("%s run1 = %+v err=%v", tc.name, saved1, err)
			}
			cfg1, err := saved1.Config.Decode[model.RunConfig]()
			if err != nil {
				t.Fatal(err)
			}
			if cfg1.Invocation == nil || len(cfg1.Invocation.Sources) != 1 || cfg1.Invocation.Sources[0].Window == nil || cfg1.Invocation.Sources[0].Window.EndMsgID != "m1" {
				t.Fatalf("%s run1 pre-frozen window = %+v, want EndMsgID='m1'", tc.name, cfg1.Invocation)
			}

			st1, err := store.AutomationSessionState(ctx, rule.ID, chID, tc.sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if st1.LastProcessedAt == nil || !st1.LastProcessedAt.Equal(cutoff) || st1.LastProcessedMsgID != "m1" {
				t.Fatalf("%s run1 watermark = (%v, %q), want (%v, 'm1')", tc.name, st1.LastProcessedAt, st1.LastProcessedMsgID, cutoff)
			}

			due2 := cutoff2.Add(-time.Second)
			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": due2}); err != nil {
				t.Fatal(err)
			}
			run2, err := service.startAt(ctx, rule.ID, true, cutoff2)
			if err != nil {
				t.Fatalf("%s run2 startAt: %v", tc.name, err)
			}
			waitRunTerminal(t, ctx, service, run2.ID)

			saved2, err := service.records.Run(ctx, run2.ID)
			if err != nil || saved2.Status != "succeeded" {
				t.Fatalf("%s run2 = %+v err=%v", tc.name, saved2, err)
			}
			cfg2, err := saved2.Config.Decode[model.RunConfig]()
			if err != nil {
				t.Fatal(err)
			}
			if cfg2.Invocation == nil || len(cfg2.Invocation.Sources) != 1 || cfg2.Invocation.Sources[0].Window == nil {
				t.Fatalf("%s run2 missing source window: %+v", tc.name, cfg2.Invocation)
			}
			win2 := cfg2.Invocation.Sources[0].Window
			if !win2.Start.Equal(cutoff) || win2.AfterMsgID != "m1" || !win2.End.Equal(cutoff2) || win2.EndMsgID != tc.lateMsgID {
				t.Fatalf("%s run2 window = %+v, want Start=%v AfterMsgID='m1' End=%v EndMsgID=%q", tc.name, win2, cutoff, cutoff2, tc.lateMsgID)
			}

			st2, err := store.AutomationSessionState(ctx, rule.ID, chID, tc.sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if st2.LastProcessedAt == nil || !st2.LastProcessedAt.Equal(cutoff2) || st2.LastProcessedMsgID != tc.lateMsgID {
				t.Fatalf("%s run2 watermark = (%v, %q), want (%v, %q)", tc.name, st2.LastProcessedAt, st2.LastProcessedMsgID, cutoff2, tc.lateMsgID)
			}
		}
	})
}

func TestMessageDebounceOutOfOrderTracksMaxTimeAndID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "wm-ooo-ch")
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		channels := &watermarkChannels{}
		service := windowFixture(t, h, store, channels, nil, &recordingPublisher{})
		service.accounts = accounts
		runner := &watermarkScriptRunner{}
		service.SetScriptRunner(runner)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:            new("Out-of-order debounced watcher"),
			Trigger:         new("message"),
			DebounceSeconds: new(int64(1)),
			SessionRules:    new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room_ooo"}}}),
			Action:          &model.AutomationAction{Kind: "script", Code: "export default (i) => i"},
		})
		if err != nil {
			t.Fatal(err)
		}

		baseTime := time.Now().UTC().Truncate(time.Hour)
		admitMsg := func(seq int64, msgID string, at time.Time) {
			t.Helper()
			m := model.Message{ID: msgID, ChannelID: chID, SessionID: "room_ooo", SenderID: "alice", Content: "msg " + msgID, Time: at}
			channels.addMessage(m)
			mi := messageInput(m)
			rawIn, encErr := sqltype.EncodeJSON(mi)
			if encErr != nil {
				t.Fatal(encErr)
			}
			attempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
			evExec := model.EventExecution{
				Sequence:     seq,
				AutomationID: rule.ID,
				ChannelID:    chID,
				SessionID:    "room_ooo",
				Type:         model.MessageCreated,
				MessageID:    msgID,
				Coalesce:     "latest",
				Status:       "queued",
				Input:        rawIn,
				Attempts:     attempts,
			}
			if err := h.Write().WithContext(ctx).Create(&evExec).Error; err != nil {
				t.Fatal(err)
			}
			key := messageKey{automationID: rule.ID, session: model.SessionRef{ChannelID: chID, SessionID: "room_ooo"}}
			if !service.admit(ctx, key, messageTrigger{sequence: seq, coalesce: "latest", message: mi, arrived: at}) {
				t.Fatalf("failed to admit message %s", msgID)
			}
		}

		batch1 := []struct {
			seq    int64
			id     string
			offset time.Duration
		}{
			{1, "m1", 0},
			{2, "m2", time.Second},
			{3, "m3", 2 * time.Second},
			{4, "m5", 4 * time.Second},
			{5, "m4", 3 * time.Second},
		}
		for _, item := range batch1 {
			admitMsg(item.seq, item.id, baseTime.Add(item.offset))
			time.Sleep(40 * time.Millisecond)
		}

		tStart := baseTime
		tMax := baseTime.Add(4 * time.Second)
		deadline := time.Now().Add(8 * time.Second)
		var state model.AutomationSessionState
		for time.Now().Before(deadline) {
			state, err = store.AutomationSessionState(ctx, rule.ID, chID, "room_ooo")
			if err == nil && state.LastProcessedAt != nil {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if state.LastProcessedAt == nil || !state.LastProcessedAt.Equal(tMax) || state.LastProcessedMsgID != "m5" {
			t.Fatalf("after out-of-order debounced batch, watermark = (%v, %q), want (%v, %q)", state.LastProcessedAt, state.LastProcessedMsgID, tMax, "m5")
		}

		inputs := runner.snapshotInputs()
		if len(inputs) != 1 {
			t.Fatalf("expected 1 coalesced debounced Run, got %d", len(inputs))
		}
		var payload struct {
			Trigger struct {
				Sources        []model.InvocationSource `json:"sources"`
				MaterialWindow *model.MaterialWindow    `json:"materialWindow"`
			} `json:"trigger"`
		}
		if err := json.Unmarshal(inputs[0], &payload); err != nil {
			t.Fatalf("decode payload: %v (%s)", err, inputs[0])
		}
		mw := payload.Trigger.MaterialWindow
		if mw == nil || !mw.Start.Equal(tStart) || !mw.End.Equal(tMax) || mw.AfterMsgID != "" || mw.EndMsgID != "m5" {
			t.Fatalf("materialWindow = %+v, want Start=%v End=%v AfterMsgID='' EndMsgID='m5'", mw, tStart, tMax)
		}
		if len(payload.Trigger.Sources) != 1 || payload.Trigger.Sources[0].Window == nil {
			t.Fatalf("sources = %+v", payload.Trigger.Sources)
		}
		sw := payload.Trigger.Sources[0].Window
		if !sw.Start.Equal(tStart) || !sw.End.Equal(tMax) || sw.AfterMsgID != "" || sw.EndMsgID != "m5" {
			t.Fatalf("sources[0].window = %+v, want Start=%v End=%v AfterMsgID='' EndMsgID='m5'", sw, tStart, tMax)
		}

		tSameMax := baseTime.Add(10 * time.Second)
		admitMsg(6, "m8", tSameMax)
		time.Sleep(40 * time.Millisecond)
		admitMsg(7, "m7", tSameMax)

		deadline2 := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline2) {
			state, err = store.AutomationSessionState(ctx, rule.ID, chID, "room_ooo")
			if err == nil && state.LastProcessedAt != nil && state.LastProcessedAt.Equal(tSameMax) {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if state.LastProcessedAt == nil || !state.LastProcessedAt.Equal(tSameMax) || state.LastProcessedMsgID != "m8" {
			t.Fatalf("after same-timestamp reverse-ID batch, watermark = (%v, %q), want (%v, %q)", state.LastProcessedAt, state.LastProcessedMsgID, tSameMax, "m8")
		}
	})
}
