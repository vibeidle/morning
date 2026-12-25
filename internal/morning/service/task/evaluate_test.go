package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestEvaluateRuleReadOnlyAndGlob(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "eval-glob")
		svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})

		auto := eventAutomation(t, store, "slack.*", []model.SessionRules{{ChannelID: chID}})
		data, _ := sqltype.ParseJSON(jsontext.Value(`{"sessionID":"s1"}`))

		res, err := svc.EvaluateRule(ctx, auto, model.EventLog{
			Sequence:  1,
			EventID:   "evt_1",
			ChannelID: chID,
			Type:      "slack.database.changed",
			SessionID: "s1",
			Data:      data,
		}, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Matched || res.Reason != EvalMatched {
			t.Fatalf("expected glob match, got %+v", res)
		}

		miss, err := svc.EvaluateRule(ctx, auto, model.EventLog{
			Sequence:  2,
			EventID:   "evt_2",
			ChannelID: chID,
			Type:      "rpa.failed",
			Data:      data,
		}, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if miss.Matched || miss.Reason != EvalEventTypeMismatch {
			t.Fatalf("expected EvalEventTypeMismatch, got %+v", miss)
		}

		disabledAuto := auto
		disabledAuto.Enabled = false
		dis, err := svc.EvaluateRule(ctx, disabledAuto, model.EventLog{
			Sequence:  3,
			EventID:   "evt_3",
			ChannelID: chID,
			Type:      "slack.database.changed",
			Data:      data,
		}, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if dis.Matched || dis.Reason != EvalDisabled {
			t.Fatalf("expected EvalDisabled, got %+v", dis)
		}
	})
}

func TestScanEventsOutcomeUpdatedCoalesceAndShortCircuit(t *testing.T) {
	origTimeout := admissionGetMessageTimeout
	admissionGetMessageTimeout = 40 * time.Millisecond
	t.Cleanup(func() { admissionGetMessageTimeout = origTimeout })

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "batch-scan")
		pub := &recordingPublisher{}
		block := make(chan struct{})
		defer close(block)
		hungChans := &slowGetMessageChannels{block: block}
		svc := windowFixture(t, h, store, hungChans, &countingFunctions{coalesce: "latest"}, pub)
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		evMiss := model.EventLog{ChannelID: chID, Type: "unmatched.event", Data: mustJSON(t, `{}`), Time: time.Now()}
		if err := store.AppendEvent(ctx, &evMiss); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}
		for _, ev := range pub.snapshot() {
			if ev.Type == event.EventOutcomeUpdated {
				t.Fatalf("zero-hit batch emitted event.outcome_updated: %+v", ev)
			}
		}

		rule := eventAutomation(t, store, "rpa.*", []model.SessionRules{{ChannelID: chID}})
		t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		evs := []*model.EventLog{
			{ChannelID: chID, Type: "rpa.step", SessionID: "s1", Data: mustJSON(t, `{"sessionID":"s1","n":1}`), Time: t0},
			{ChannelID: chID, Type: "rpa.step", SessionID: "s1", Data: mustJSON(t, `{"sessionID":"s1","n":2}`), Time: t0.Add(time.Second)},
			{ChannelID: chID, Type: "rpa.step", SessionID: "s1", Data: mustJSON(t, `{"sessionID":"s1","n":3}`), Time: t0.Add(2 * time.Second)},
		}
		if err := store.AppendEventBatch(ctx, evs); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}
		lastSeq := evs[2].Sequence
		for i := range 2 {
			rows, err := store.EventExecutionResults(ctx, chID, evs[i].Sequence)
			if err != nil || len(rows) != 1 || rows[0].Status != "coalesced" || rows[0].CoalescedToSeq != lastSeq || rows[0].EventID != evs[i].EventID {
				t.Fatalf("evs[%d] execution = %+v (err=%v), want coalesced -> %d", i, rows, err, lastSeq)
			}
		}
		foundOutcome := false
		for _, published := range pub.snapshot() {
			if published.Type == event.EventOutcomeUpdated {
				var body struct {
					EventIDs []string `json:"eventIDs"`
				}
				if err := json.Unmarshal(published.Data, &body); err == nil {
					if slices.Contains(body.EventIDs, evs[0].EventID) && slices.Contains(body.EventIDs, evs[2].EventID) {
						foundOutcome = true
					}
				}
			}
		}
		if !foundOutcome {
			t.Fatalf("expected event.outcome_updated containing %s and %s", evs[0].EventID, evs[2].EventID)
		}
		_ = rule

		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Hung Msg Rule"),
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"hung-room"}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		}); err != nil {
			t.Fatal(err)
		}
		msgEvs := []*model.EventLog{
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "hung-room", MessageID: "h1", SenderID: "alice", Time: time.Now()},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "hung-room", MessageID: "h2", SenderID: "alice", Time: time.Now()},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "hung-room", MessageID: "h3", SenderID: "alice", Time: time.Now()},
		}
		if err := store.AppendEventBatch(ctx, msgEvs); err != nil {
			t.Fatal(err)
		}
		hungChans.calls.Store(0)
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}
		if got := hungChans.calls.Load(); got != admissionChannelTimeoutLimit {
			t.Fatalf("hung channel GetMessage calls = %d, want short-circuit at %d", got, admissionChannelTimeoutLimit)
		}
		for _, m := range msgEvs {
			rows, err := store.EventExecutionResults(ctx, chID, m.Sequence)
			if err != nil || len(rows) != 1 || rows[0].Status != "not_admitted" {
				t.Fatalf("hung message %s outcome = %+v (err=%v)", m.MessageID, rows, err)
			}
		}
		_ = atomic.Int32{}
	})
}

func mustJSON(t *testing.T, raw string) sqltype.JSON {
	t.Helper()
	v, err := sqltype.ParseJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (p *recordingPublisher) snapshot() []event.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

type scriptedGetMessageChannels struct {
	emptyChannels
	fn func(ctx context.Context, ch base.ChannelID, sessionID, messageID string) (model.Message, error)
}

func (c *scriptedGetMessageChannels) GetMessage(ctx context.Context, ch base.ChannelID, sessionID, messageID string) (model.Message, error) {
	return c.fn(ctx, ch, sessionID, messageID)
}

func TestScanEventsBatchBudgetAndConsecutiveTimeoutReset(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chFast := retryChannel(t, store, "m4-fast")
		chSlow := retryChannel(t, store, "m4-slow")
		pub := &recordingPublisher{}
		var slowCalls atomic.Int32
		chans := &scriptedGetMessageChannels{
			fn: func(callCtx context.Context, ch base.ChannelID, sessionID, messageID string) (model.Message, error) {
				if ch == chSlow {
					slowCalls.Add(1)
					<-callCtx.Done()
					return model.Message{}, callCtx.Err()
				}
				return model.Message{
					ID:        messageID,
					ChannelID: ch,
					SessionID: sessionID,
					SenderID:  "alice",
					Type:      "text",
					Content:   "ok",
					Time:      time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
				}, nil
			},
		}
		svc := windowFixture(t, h, store, chans, nil, pub)
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("M4 Rule"),
			Trigger: new("message"),
			SessionRules: &[]model.SessionRules{
				{ChannelID: chFast, SessionIDs: []string{"r"}},
				{ChannelID: chSlow, SessionIDs: []string{"r"}},
			},
			Action: &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		evs := []*model.EventLog{
			{ChannelID: chFast, Type: model.MessageCreated, SessionID: "r", MessageID: "fast1", SenderID: "alice", Time: now},
			{ChannelID: chSlow, Type: model.MessageCreated, SessionID: "r", MessageID: "slow1", SenderID: "alice", Time: now.Add(time.Second)},
			{ChannelID: chSlow, Type: model.MessageCreated, SessionID: "r", MessageID: "slow2", SenderID: "alice", Time: now.Add(2 * time.Second)},
			{ChannelID: chSlow, Type: model.MessageCreated, SessionID: "r", MessageID: "slow3", SenderID: "alice", Time: now.Add(3 * time.Second)},
			{ChannelID: chFast, Type: model.MessageCreated, SessionID: "r", MessageID: "fast2", SenderID: "alice", Time: now.Add(4 * time.Second)},
		}
		if err := store.AppendEventBatch(ctx, evs); err != nil {
			t.Fatal(err)
		}

		scanCtx, cancelScan := context.WithCancel(ctx)
		defer cancelScan()
		scanDone := make(chan error, 1)
		start := time.Now()
		go func() { scanDone <- svc.scanEvents(scanCtx) }()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			_, consumerSeq, err := store.EventDiagnosticState(ctx, "tasks")
			if err == nil && consumerSeq >= evs[0].Sequence {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		prefixElapsed := time.Since(start)
		_, consumerSeq, err := store.EventDiagnosticState(ctx, "tasks")
		if err != nil || consumerSeq != evs[0].Sequence {
			t.Fatalf("expected prefix [fast1] committed (consumerSeq=%d, want %d) in %v, err=%v", consumerSeq, evs[0].Sequence, prefixElapsed, err)
		}
		if prefixElapsed >= 2*time.Second {
			t.Fatalf("prefix took %v (expected ~1s budget, not 3s GetMessage timeout)", prefixElapsed)
		}
		if err := <-scanDone; err != nil {
			t.Fatal(err)
		}
		_, finalSeq, err := store.EventDiagnosticState(ctx, "tasks")
		if err != nil || finalSeq != evs[4].Sequence {
			t.Fatalf("final consumerSeq = %d, want %d (err=%v)", finalSeq, evs[4].Sequence, err)
		}
		if got := slowCalls.Load(); got > 3 {
			t.Fatalf("slow channel GetMessage calls = %d, expected short-circuit on slow3 (<= 3)", got)
		}
		fast2Rows, err := store.EventExecutionResults(ctx, chFast, evs[4].Sequence)
		if err != nil || len(fast2Rows) != 1 || fast2Rows[0].Status == "not_admitted" {
			t.Fatalf("fast2 should succeed after slow channel short-circuit, got %+v (err=%v)", fast2Rows, err)
		}
	})

	origTimeout := admissionGetMessageTimeout
	admissionGetMessageTimeout = 40 * time.Millisecond
	t.Cleanup(func() { admissionGetMessageTimeout = origTimeout })

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m4-reset")
		var calls atomic.Int32
		chans := &scriptedGetMessageChannels{
			fn: func(callCtx context.Context, ch base.ChannelID, sessionID, messageID string) (model.Message, error) {
				calls.Add(1)
				switch messageID {
				case "m1", "m3":
					<-callCtx.Done()
					return model.Message{}, callCtx.Err()
				case "m2":
					return model.Message{}, errors.ErrNotFound.New("deleted upstream")
				default:
					return model.Message{
						ID:        messageID,
						ChannelID: ch,
						SessionID: sessionID,
						SenderID:  "alice",
						Type:      "text",
						Content:   "recovered",
						Time:      time.Date(2026, 12, 20, 10, 0, 5, 0, time.UTC),
					}, nil
				}
			},
		}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M4 Reset Rule"),
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"r"}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		evs := []*model.EventLog{
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "r", MessageID: "m1", SenderID: "alice", Time: now},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "r", MessageID: "m2", SenderID: "alice", Time: now.Add(time.Second)},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "r", MessageID: "m3", SenderID: "alice", Time: now.Add(2 * time.Second)},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "r", MessageID: "m4", SenderID: "alice", Time: now.Add(3 * time.Second)},
		}
		if err := store.AppendEventBatch(ctx, evs); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}
		if got := calls.Load(); got != 4 {
			t.Fatalf("calls = %d, want 4 (normal error on m2 must reset timeout counter before m3/m4)", got)
		}
		m4Rows, err := store.EventExecutionResults(ctx, chID, evs[3].Sequence)
		if err != nil || len(m4Rows) != 1 || m4Rows[0].Status == "not_admitted" {
			t.Fatalf("m4 should not have been short-circuited, got %+v (err=%v)", m4Rows, err)
		}
	})
}

func TestScanEventsOutOfOrderCoalesceAndRestartPreservesWindow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m5-ooo")
		t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		msgs := map[string]model.Message{
			"m1": {ID: "m1", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "1", Time: t0},
			"m5": {ID: "m5", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "5", Time: t0.Add(4 * time.Second)},
			"m4": {ID: "m4", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "4", Time: t0.Add(3 * time.Second)},
			"m8": {ID: "m8", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "8", Time: t0.Add(10 * time.Second)},
			"m7": {ID: "m7", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "7", Time: t0.Add(10 * time.Second)},
		}
		chans := &scriptedGetMessageChannels{
			fn: func(_ context.Context, _ base.ChannelID, _, messageID string) (model.Message, error) {
				m, ok := msgs[messageID]
				if !ok {
					return model.Message{}, errors.ErrNotFound
				}
				return m, nil
			},
		}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("M5 OOO Rule"),
			Trigger:      new("message"),
			SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room"}}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		})
		if err != nil {
			t.Fatal(err)
		}

		svc.mu.Lock()
		svc.closed = true
		svc.mu.Unlock()

		evs := []*model.EventLog{
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m1", SenderID: "alice", Time: msgs["m1"].Time},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m5", SenderID: "alice", Time: msgs["m5"].Time},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m4", SenderID: "alice", Time: msgs["m4"].Time},
		}
		if err := store.AppendEventBatch(ctx, evs); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		m1Rows, err := store.EventExecutionResults(ctx, chID, evs[0].Sequence)
		if err != nil || len(m1Rows) != 1 || m1Rows[0].Status != "coalesced" || m1Rows[0].CoalescedToSeq != evs[1].Sequence {
			t.Fatalf("m1 execution = %+v (err=%v), want coalesced -> %d", m1Rows, err, evs[1].Sequence)
		}
		m4Rows, err := store.EventExecutionResults(ctx, chID, evs[2].Sequence)
		if err != nil || len(m4Rows) != 1 || m4Rows[0].Status != "coalesced" || m4Rows[0].CoalescedToSeq != evs[1].Sequence {
			t.Fatalf("m4 execution = %+v (err=%v), want coalesced -> %d", m4Rows, err, evs[1].Sequence)
		}
		m5Rows, err := store.EventExecutionResults(ctx, chID, evs[1].Sequence)
		if err != nil || len(m5Rows) != 1 || m5Rows[0].Status != "queued" {
			t.Fatalf("m5 execution = %+v (err=%v), want queued winner", m5Rows, err)
		}
		if m5Rows[0].WindowStart == nil || !m5Rows[0].WindowStart.Equal(t0) {
			t.Fatalf("m5 WindowStart = %v, want %v", m5Rows[0].WindowStart, t0)
		}

		recovered, err := frozenTrigger(m5Rows[0])
		if err != nil {
			t.Fatal(err)
		}
		recovered.initWindowBounds()
		win := computeMessageWindow(model.AutomationSessionState{AutomationID: rule.ID}, recovered.firstTriggerAt, recovered.latestTriggerAt, recovered.latestTriggerMsgID)
		if !win.Start.Equal(t0) || !win.End.Equal(t0.Add(4*time.Second)) || win.EndMsgID != "m5" {
			t.Fatalf("recovered window = %+v, want Start=%v End=%v EndMsgID=m5", win, t0, t0.Add(4*time.Second))
		}

		if err := store.FinishEventAttempt(ctx, evs[1].Sequence, rule.ID, "succeeded", "", model.EventAttempt{}); err != nil {
			t.Fatal(err)
		}
		tieEvs := []*model.EventLog{
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m8", SenderID: "alice", Time: msgs["m8"].Time},
			{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m7", SenderID: "alice", Time: msgs["m7"].Time},
		}
		if err := store.AppendEventBatch(ctx, tieEvs); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}
		m8Rows, err := store.EventExecutionResults(ctx, chID, tieEvs[0].Sequence)
		if err != nil || len(m8Rows) != 1 || m8Rows[0].Status != "queued" {
			t.Fatalf("m8 execution = %+v (err=%v), want queued winner", m8Rows, err)
		}
		m7Rows, err := store.EventExecutionResults(ctx, chID, tieEvs[1].Sequence)
		if err != nil || len(m7Rows) != 1 || m7Rows[0].Status != "coalesced" || m7Rows[0].CoalescedToSeq != tieEvs[0].Sequence {
			t.Fatalf("m7 execution = %+v (err=%v), want coalesced -> %d", m7Rows, err, tieEvs[0].Sequence)
		}
	})
}

// TestScanEventsShortCircuitRecoversOnNextBacklogBatch verifies M6:
// With 3 consecutive full batches (>400 messages) pre-queued for one channel where only the first 2
// GetMessage calls time out and subsequent calls succeed immediately:
// - Batch 1 short-circuits the remainder of batch 1 after 2 consecutive timeouts.
// - Batch 2 and Batch 3 automatically probe GetMessage again and recover without waiting for an empty queue.
func TestScanEventsShortCircuitRecoversOnNextBacklogBatch(t *testing.T) {
	origTimeout := admissionGetMessageTimeout
	admissionGetMessageTimeout = 30 * time.Millisecond
	t.Cleanup(func() { admissionGetMessageTimeout = origTimeout })

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m6-recover")
		var getCalls atomic.Int32
		chans := &scriptedGetMessageChannels{
			fn: func(callCtx context.Context, ch base.ChannelID, sessionID, messageID string) (model.Message, error) {
				if getCalls.Add(1) <= 2 {
					<-callCtx.Done()
					return model.Message{}, callCtx.Err()
				}
				return model.Message{
					ID:        messageID,
					ChannelID: ch,
					SessionID: sessionID,
					SenderID:  "alice",
					Type:      "text",
					Content:   "ok-" + messageID,
					Time:      time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
				}, nil
			},
		}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:            new("M6 Recover Rule"),
			Trigger:         new("message"),
			DebounceSeconds: new(int64(60)),
			SessionRules:    &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"r"}}},
			Action:          &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		}); err != nil {
			t.Fatal(err)
		}

		scanCtx, cancelScan := context.WithCancel(ctx)
		defer cancelScan()

		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		var allEvs []*model.EventLog
		for b := range 3 {
			batch := make([]*model.EventLog, admissionBatchSize)
			for i := range admissionBatchSize {
				idx := b*admissionBatchSize + i
				batch[i] = &model.EventLog{
					ChannelID: chID,
					Type:      model.MessageCreated,
					SessionID: "r",
					MessageID: "m-" + strconv.Itoa(idx),
					SenderID:  "alice",
					Time:      now.Add(time.Duration(idx) * time.Millisecond),
				}
			}
			if err := store.AppendEventBatch(ctx, batch); err != nil {
				t.Fatal(err)
			}
			allEvs = append(allEvs, batch...)
		}

		if err := svc.scanEvents(scanCtx); err != nil {
			t.Fatal(err)
		}
		cancelScan()

		if got := getCalls.Load(); got != 402 {
			t.Fatalf("GetMessage calls = %d, want 402 (2 timeouts in batch 1 + 400 recovered in batches 2 & 3)", got)
		}
		b1Last, err := store.EventExecutionResults(ctx, chID, allEvs[admissionBatchSize-1].Sequence)
		if err != nil || len(b1Last) != 1 || b1Last[0].Status != "not_admitted" || b1Last[0].Reason != "source_unreadable" {
			t.Fatalf("batch 1 last row = %+v (err=%v), want not_admitted/source_unreadable", b1Last, err)
		}
		b3Last, err := store.EventExecutionResults(ctx, chID, allEvs[len(allEvs)-1].Sequence)
		if err != nil || len(b3Last) != 1 || b3Last[0].Status != "queued" {
			t.Fatalf("batch 3 last row = %+v (err=%v), want queued after automatic next-batch recovery", b3Last, err)
		}
	})
}

// TestCrossBatchOutOfOrderCoalesceOnlineRestartAndRunFailedWake verifies M7:
//  1. Online debounced path: batch 1 m5@4s enters debounce, batch 2 m1@0s arrives -> runs ONCE with MaterialWindow 0s..4s / m5.
//  2. Restart path: batch 1 m5@4s then batch 2 m1@0s committed, service restarted -> runs ONCE with MaterialWindow 0s..4s / m5.
//  3. run_failed old winner path: m5@4s exhausts retries (slot removed, status=run_failed), then batch 2 m1@0s arrives ->
//     old winner m5 is re-woken online and runs ONCE with MaterialWindow 0s..4s / m5.
func TestCrossBatchOutOfOrderCoalesceOnlineRestartAndRunFailedWake(t *testing.T) {
	extractWindow := func(t *testing.T, raw jsontext.Value) *model.MaterialWindow {
		t.Helper()
		var payload struct {
			Trigger struct {
				MaterialWindow *model.MaterialWindow `json:"materialWindow"`
			} `json:"trigger"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode run payload: %v (%s)", err, raw)
		}
		return payload.Trigger.MaterialWindow
	}

	t.Run("online_debounce", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m7-online")
			t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
			t4 := t0.Add(4 * time.Second)
			msgs := map[string]model.Message{
				"m5": {ID: "m5", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "five", Time: t4},
				"m1": {ID: "m1", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "one", Time: t0},
			}
			chans := &scriptedGetMessageChannels{
				fn: func(_ context.Context, _ base.ChannelID, _, msgID string) (model.Message, error) {
					return msgs[msgID], nil
				},
			}
			svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			runner := &watermarkScriptRunner{}
			svc.SetScriptRunner(runner)
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:            new("M7 Online Debounce"),
				Trigger:         new("message"),
				DebounceSeconds: new(int64(1)),
				SessionRules:    &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room"}}},
				Action:          &model.AutomationAction{Kind: "script", Code: `export default (i) => i`},
			})
			if err != nil {
				t.Fatal(err)
			}

			ev5 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m5", SenderID: "alice", Time: t4}
			if err := store.AppendEventBatch(ctx, []*model.EventLog{ev5}); err != nil {
				t.Fatal(err)
			}
			if err := svc.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}
			time.Sleep(150 * time.Millisecond)

			ev1 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m1", SenderID: "alice", Time: t0}
			if err := store.AppendEventBatch(ctx, []*model.EventLog{ev1}); err != nil {
				t.Fatal(err)
			}
			if err := svc.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				state, sErr := store.AutomationSessionState(ctx, rule.ID, chID, "room")
				if sErr == nil && state.LastProcessedAt != nil {
					break
				}
				time.Sleep(30 * time.Millisecond)
			}
			inputs := runner.snapshotInputs()
			if len(inputs) != 1 {
				t.Fatalf("online path expected 1 Run, got %d", len(inputs))
			}
			mw := extractWindow(t, inputs[0])
			if mw == nil || !mw.Start.Equal(t0) || !mw.End.Equal(t4) || mw.EndMsgID != "m5" {
				t.Fatalf("online MaterialWindow = %+v, want Start=%v End=%v EndMsgID=m5", mw, t0, t4)
			}
		})
	})

	t.Run("restart_recovery", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m7-restart")
			t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
			t4 := t0.Add(4 * time.Second)
			msgs := map[string]model.Message{
				"m5": {ID: "m5", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "five", Time: t4},
				"m1": {ID: "m1", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "one", Time: t0},
			}
			chans := &scriptedGetMessageChannels{
				fn: func(_ context.Context, _ base.ChannelID, _, msgID string) (model.Message, error) {
					return msgs[msgID], nil
				},
			}
			svc1 := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			rule, err := svc1.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:            new("M7 Restart"),
				Trigger:         new("message"),
				DebounceSeconds: new(int64(5)),
				SessionRules:    &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room"}}},
				Action:          &model.AutomationAction{Kind: "script", Code: `export default (i) => i`},
			})
			if err != nil {
				t.Fatal(err)
			}

			ctx1, cancel1 := context.WithCancel(ctx)
			ev5 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m5", SenderID: "alice", Time: t4}
			if err := store.AppendEventBatch(ctx, []*model.EventLog{ev5}); err != nil {
				t.Fatal(err)
			}
			if err := svc1.scanEvents(ctx1); err != nil {
				t.Fatal(err)
			}
			ev1 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m1", SenderID: "alice", Time: t0}
			if err := store.AppendEventBatch(ctx, []*model.EventLog{ev1}); err != nil {
				t.Fatal(err)
			}
			if err := svc1.scanEvents(ctx1); err != nil {
				t.Fatal(err)
			}
			cancel1()
			svc1.Close()

			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"debounce_seconds": int64(0)}); err != nil {
				t.Fatal(err)
			}
			svc2 := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			runner2 := &watermarkScriptRunner{}
			svc2.SetScriptRunner(runner2)
			if err := svc2.resumePending(ctx); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				state, sErr := store.AutomationSessionState(ctx, rule.ID, chID, "room")
				if sErr == nil && state.LastProcessedAt != nil {
					break
				}
				time.Sleep(30 * time.Millisecond)
			}
			inputs := runner2.snapshotInputs()
			if len(inputs) != 1 {
				t.Fatalf("restart path expected 1 Run, got %d", len(inputs))
			}
			mw := extractWindow(t, inputs[0])
			if mw == nil || !mw.Start.Equal(t0) || !mw.End.Equal(t4) || mw.EndMsgID != "m5" {
				t.Fatalf("restart MaterialWindow = %+v, want Start=%v End=%v EndMsgID=m5", mw, t0, t4)
			}
		})
	})

	t.Run("run_failed_old_winner_rewoke", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m7-runfailed")
			t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
			t4 := t0.Add(4 * time.Second)
			msgs := map[string]model.Message{
				"m5": {ID: "m5", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "five", Time: t4},
				"m1": {ID: "m1", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "one", Time: t0},
			}
			chans := &scriptedGetMessageChannels{
				fn: func(_ context.Context, _ base.ChannelID, _, msgID string) (model.Message, error) {
					return msgs[msgID], nil
				},
			}
			svc1 := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			rule, err := svc1.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:            new("M7 RunFailed Rewake"),
				Trigger:         new("message"),
				DebounceSeconds: new(int64(10)),
				SessionRules:    &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room"}}},
				Action:          &model.AutomationAction{Kind: "script", Code: `export default (i) => i`},
			})
			if err != nil {
				t.Fatal(err)
			}

			ctx1, cancel1 := context.WithCancel(ctx)
			ev5 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m5", SenderID: "alice", Time: t4}
			if err := store.AppendEventBatch(ctx, []*model.EventLog{ev5}); err != nil {
				t.Fatal(err)
			}
			if err := svc1.scanEvents(ctx1); err != nil {
				t.Fatal(err)
			}
			cancel1()
			svc1.Close()

			if err := store.FinishEventAttempt(ctx, ev5.Sequence, rule.ID, "run_failed", "retry_exhausted", model.EventAttempt{}); err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"debounce_seconds": int64(0)}); err != nil {
				t.Fatal(err)
			}

			svc2 := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			runner2 := &watermarkScriptRunner{}
			svc2.SetScriptRunner(runner2)

			ev1 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m1", SenderID: "alice", Time: t0}
			if err := store.AppendEventBatch(ctx, []*model.EventLog{ev1}); err != nil {
				t.Fatal(err)
			}
			if err := svc2.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				state, sErr := store.AutomationSessionState(ctx, rule.ID, chID, "room")
				if sErr == nil && state.LastProcessedAt != nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			inputs := runner2.snapshotInputs()
			if len(inputs) != 1 {
				t.Fatalf("expected 1 re-woken run for run_failed winner, got %d", len(inputs))
			}
			mw := extractWindow(t, inputs[0])
			if mw == nil || !mw.Start.Equal(t0) || !mw.End.Equal(t4) || mw.EndMsgID != "m5" {
				t.Fatalf("re-woken run_failed MaterialWindow = %+v, want Start=%v End=%v EndMsgID=m5", mw, t0, t4)
			}
		})
	})
}

// TestTrialExcludesAutomationExcludedEvents verifies M13:
// Event automation Trial must reject AutomationExcluded event types (e.g. channel.status, sync.delta)
// even when the rule pattern (channel.*, sync.*) matches them, while still matching valid custom events.
func TestTrialExcludesAutomationExcludedEvents(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "m13-trial")
		svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})

		chRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Channel Wildcard"),
			Trigger: new("event"),
			Events:  &[]string{"channel.*"},
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Sync Wildcard"),
			Trigger: new("event"),
			Events:  &[]string{"sync.*"},
			Action:  &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Create(sync.*) err = %v, want ErrInvalidArgument", err)
		}

		resExcluded, err := svc.Trial(ctx, auth.LocalAdmin, chRule.ID, model.TrialInput{
			Event: &model.TrialEventInput{ChannelID: chID, Type: event.ChannelStatus, Data: jsontext.Value(`{"online":true}`)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if resExcluded.Matched {
			t.Fatalf("Trial(channel.status) matched channel.* rule; must be excluded")
		}

		resAllowed, err := svc.Trial(ctx, auth.LocalAdmin, chRule.ID, model.TrialInput{
			Event: &model.TrialEventInput{ChannelID: chID, Type: event.ChannelUpdated, Data: jsontext.Value(`{"displayName":"ok"}`)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resAllowed.Matched {
			t.Fatalf("Trial(channel.updated) did not match channel.* rule: %+v", resAllowed)
		}
	})
}

// TestScanEventsChannelTimeoutBoundedToOriginalBatchUnderBudgetCuts verifies bounded channel timeout handling under budget cuts:
// With 600+ backlog events where Channel A times out twice at the start and then recovers while
// Channel B's slow fetches continuously trigger the per-batch budget cut (so processed < 200 on every round),
// Channel A short-circuits only through the original batch's tail sequence and automatically re-probes and succeeds afterwards.
func TestScanEventsChannelTimeoutBoundedToOriginalBatchUnderBudgetCuts(t *testing.T) {
	origBudget := admissionBatchBudget
	origTimeout := admissionGetMessageTimeout
	admissionBatchBudget = 50 * time.Millisecond
	admissionGetMessageTimeout = 30 * time.Millisecond
	t.Cleanup(func() {
		admissionBatchBudget = origBudget
		admissionGetMessageTimeout = origTimeout
	})

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chA := retryChannel(t, store, "b1-ch-a")
		chB := retryChannel(t, store, "b1-ch-b")

		var (
			aShortCircuitBreached atomic.Int32
			aAfterTailHit         atomic.Int32
		)
		chans := &scriptedGetMessageChannels{
			fn: func(callCtx context.Context, ch base.ChannelID, sessionID, messageID string) (model.Message, error) {
				if ch == chA {
					if messageID == "m-0" || messageID == "m-1" {
						<-callCtx.Done()
						return model.Message{}, callCtx.Err()
					}
					idx, _ := strconv.Atoi(strings.TrimPrefix(messageID, "m-"))
					if idx < admissionBatchSize {
						aShortCircuitBreached.Add(1)
					} else {
						aAfterTailHit.Add(1)
					}
					return model.Message{
						ID: messageID, ChannelID: ch, SessionID: sessionID, SenderID: "alice",
						Type: "text", Content: "a-ok-" + messageID, Time: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
					}, nil
				}
				select {
				case <-time.After(3 * time.Millisecond):
				case <-callCtx.Done():
					return model.Message{}, callCtx.Err()
				}
				return model.Message{
					ID: messageID, ChannelID: ch, SessionID: sessionID, SenderID: "bob",
					Type: "text", Content: "b-ok-" + messageID, Time: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
				}, nil
			},
		}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:            new("B1 Budget Cut Rule"),
			Trigger:         new("message"),
			DebounceSeconds: new(int64(60)),
			SessionRules: &[]model.SessionRules{
				{ChannelID: chA, SessionIDs: []string{"r"}},
				{ChannelID: chB, SessionIDs: []string{"r"}},
			},
			Action: &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		}); err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		const total = 620
		allEvs := make([]*model.EventLog, 0, total)
		for offset := 0; offset < total; offset += 200 {
			end := min(offset+200, total)
			batch := make([]*model.EventLog, 0, end-offset)
			for idx := offset; idx < end; idx++ {
				ch := chB
				sender := "bob"
				if idx < 2 || idx%2 == 0 {
					ch = chA
					sender = "alice"
				}
				batch = append(batch, &model.EventLog{
					ChannelID: ch,
					Type:      model.MessageCreated,
					SessionID: "r",
					MessageID: "m-" + strconv.Itoa(idx),
					SenderID:  sender,
					Time:      now.Add(time.Duration(idx) * time.Millisecond),
				})
			}
			if err := store.AppendEventBatch(ctx, batch); err != nil {
				t.Fatal(err)
			}
			allEvs = append(allEvs, batch...)
		}

		scanCtx, cancelScan := context.WithCancel(ctx)
		defer cancelScan()
		if err := svc.scanEvents(scanCtx); err != nil {
			t.Fatal(err)
		}
		cancelScan()

		if got := aShortCircuitBreached.Load(); got != 0 {
			t.Fatalf("Channel A GetMessage calls for m-2..m-%d inside original batch = %d, want 0 (must short-circuit after 2 timeouts)", admissionBatchSize-1, got)
		}
		if got := aAfterTailHit.Load(); got == 0 {
			t.Fatalf("Channel A never re-probed after original batch tail under continuous budget cuts")
		}
		inBatchA := allEvs[10]
		inRows, err := store.EventExecutionResults(ctx, chA, inBatchA.Sequence)
		if err != nil || len(inRows) != 1 || inRows[0].Status != "not_admitted" || inRows[0].Reason != "source_unreadable" {
			t.Fatalf("in-batch A row = %+v (err=%v), want not_admitted/source_unreadable", inRows, err)
		}
		afterBatchA := allEvs[total-2]
		afterRows, err := store.EventExecutionResults(ctx, chA, afterBatchA.Sequence)
		if err != nil || len(afterRows) != 1 || afterRows[0].Status != "queued" {
			t.Fatalf("post-batch-tail A winner row = %+v (err=%v), want queued after recovery", afterRows, err)
		}
	})
}

// TestCrossBatchOutOfOrderCoalesceBarrierBeforeClaim verifies out-of-order message coalescing before claim:
// Pausing deterministically AFTER draining pending / reading EventExecutionPendingWindow and BEFORE
// startMessage claims the Run while an earlier out-of-order m1@0s is scanned and committed MUST fold
// persisted window_start=0s into the single Run's MaterialWindow (0s..4s / m5).
func TestCrossBatchOutOfOrderCoalesceBarrierBeforeClaim(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "b2-barrier")
		t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		t4 := t0.Add(4 * time.Second)
		msgs := map[string]model.Message{
			"m5": {ID: "m5", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "five", Time: t4},
			"m1": {ID: "m1", ChannelID: chID, SessionID: "room", SenderID: "alice", Type: "text", Content: "one", Time: t0},
		}
		chans := &scriptedGetMessageChannels{
			fn: func(_ context.Context, _ base.ChannelID, _, msgID string) (model.Message, error) {
				return msgs[msgID], nil
			},
		}
		svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
		runner := &watermarkScriptRunner{}
		svc.SetScriptRunner(runner)

		enteredBarrier := make(chan struct{})
		releaseBarrier := make(chan struct{})
		var barrierOnce sync.Once
		svc.beforeStartMessage = func(callCtx context.Context, _ messageKey) {
			barrierOnce.Do(func() {
				close(enteredBarrier)
				select {
				case <-releaseBarrier:
				case <-callCtx.Done():
				}
			})
		}

		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:            new("B2 Claim Barrier"),
			Trigger:         new("message"),
			DebounceSeconds: new(int64(0)),
			SessionRules:    &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room"}}},
			Action:          &model.AutomationAction{Kind: "script", Code: `export default (i) => i`},
		})
		if err != nil {
			t.Fatal(err)
		}

		ev5 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m5", SenderID: "alice", Time: t4}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{ev5}); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		select {
		case <-enteredBarrier:
		case <-time.After(3 * time.Second):
			t.Fatalf("messageLoop did not reach beforeStartMessage barrier")
		}

		ev1 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "room", MessageID: "m1", SenderID: "alice", Time: t0}
		if err := store.AppendEventBatch(ctx, []*model.EventLog{ev1}); err != nil {
			t.Fatal(err)
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatal(err)
		}

		close(releaseBarrier)

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			state, sErr := store.AutomationSessionState(ctx, rule.ID, chID, "room")
			if sErr == nil && state.LastProcessedAt != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)

		inputs := runner.snapshotInputs()
		if len(inputs) != 1 {
			t.Fatalf("expected exactly 1 Run, got %d", len(inputs))
		}
		var payload struct {
			Trigger struct {
				MaterialWindow *model.MaterialWindow `json:"materialWindow"`
			} `json:"trigger"`
		}
		if err := json.Unmarshal(inputs[0], &payload); err != nil {
			t.Fatalf("decode run payload: %v", err)
		}
		mw := payload.Trigger.MaterialWindow
		if mw == nil || !mw.Start.Equal(t0) || !mw.End.Equal(t4) || mw.EndMsgID != "m5" {
			t.Fatalf("barrier MaterialWindow = %+v, want Start=%v End=%v EndMsgID=m5", mw, t0, t4)
		}
	})
}
