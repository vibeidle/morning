package task

import (
	"context"
	"slices"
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

type filterTestChannels struct {
	emptyChannels
	mu             sync.Mutex
	messages       map[string]model.Message
	sessions       map[string]model.Session
	sessionDecl    bool
	getMessageCnt  atomic.Int32
	getSessionCnt  atomic.Int32
	sessionTargets *model.SessionTargets
}

func (c *filterTestChannels) GetMessage(_ context.Context, _ base.ChannelID, _, msgID string) (model.Message, error) {
	c.getMessageCnt.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.messages[msgID]; ok {
		return m, nil
	}
	return model.Message{}, errors.ErrNotFound
}

func (c *filterTestChannels) GetSessionReadOnly(_ context.Context, chID base.ChannelID, sessionID string) (model.Session, bool, error) {
	c.getSessionCnt.Add(1)
	if !c.sessionDecl {
		return model.Session{}, false, nil
	}
	c.mu.Lock()
	sess, ok := c.sessions[sessionID]
	c.mu.Unlock()
	if !ok {
		return model.Session{}, true, errors.ErrNotFound
	}
	if c.sessionTargets != nil {
		epoch, seq := c.sessionTargets.BeginObservation(chID)
		c.sessionTargets.Observe(chID, sess.ID, sess.GroupID, sess.ContactID, true, epoch, seq)
	}
	return sess, true, nil
}

func TestTwoStageFilterAdmissionM1M2M3R1R2(t *testing.T) {
	t.Parallel()

	t.Run("M1 stage2 content mismatch writes zero event_executions, zero broadcasts, zero runs; match sets longest matchedPrefix", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m1-stage2")
			pub := &recordingPublisher{}
			t0 := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
			chans := &filterTestChannels{
				messages: map[string]model.Message{
					"m1": {ID: "m1", ChannelID: chID, SessionID: "grp-a", SenderID: "u1", Type: "text", Content: "今天吃什么", Time: t0},
					"m2": {ID: "m2", ChannelID: chID, SessionID: "grp-a", SenderID: "u1", Type: "text", Content: "  #内部讨论 退款流程", Time: t0.Add(time.Second)},
					"m3": {ID: "m3", ChannelID: chID, SessionID: "grp-a", SenderID: "u1", Type: "text", Content: "  /ASK-ALL 客户申请退款，订单 1001", Time: t0.Add(2 * time.Second)},
				},
			}
			svc := windowFixture(t, h, store, chans, nil, pub)
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			rule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("Refund Triage"),
				Trigger:      new("message"),
				SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"grp-a"}}},
				MessageFilters: &[]model.MessageFilter{{
					Contains:       []string{"退款", "故障"},
					Prefixes:       []string{"/ask", "/ask-all "},
					IgnorePrefixes: []string{"#"},
				}},
				Action: &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
			})
			if err != nil {
				t.Fatal(err)
			}

			ev1 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "grp-a", MessageID: "m1", SenderID: "u1", Time: t0}
			ev2 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "grp-a", MessageID: "m2", SenderID: "u1", Time: t0.Add(time.Second)}
			if err := store.AppendEventBatch(ctx, []*model.EventLog{ev1, ev2}); err != nil {
				t.Fatal(err)
			}
			if err := svc.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}
			for _, ev := range []*model.EventLog{ev1, ev2} {
				rows, err := store.EventExecutionResults(ctx, chID, ev.Sequence)
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 0 {
					t.Fatalf("Stage 2 mismatch for %s wrote %d event_executions, want 0: %+v", ev.MessageID, len(rows), rows)
				}
			}
			for _, p := range pub.snapshot() {
				if p.Type == event.EventOutcomeUpdated {
					t.Fatalf("Stage 2 mismatch emitted event.outcome_updated: %+v", p)
				}
			}
			if chans.getMessageCnt.Load() != 2 {
				t.Fatalf("GetMessage calls = %d, want 2", chans.getMessageCnt.Load())
			}

			ev3 := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "grp-a", MessageID: "m3", SenderID: "u1", Time: t0.Add(2 * time.Second)}
			if err := store.AppendEvent(ctx, ev3); err != nil {
				t.Fatal(err)
			}
			if err := svc.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}
			rows, err := store.EventExecutionResults(ctx, chID, ev3.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].AutomationID != rule.ID {
				t.Fatalf("m3 execution rows = %+v, want 1 for %s", rows, rule.ID)
			}
			frozen, err := rows[0].Input.Decode[model.MessageInput]()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(frozen.MatchedTriggers, []int{0}) {
				t.Fatalf("MatchedTriggers = %v, want [0]", frozen.MatchedTriggers)
			}
			if frozen.MatchedPrefix != "/ask-all " {
				t.Fatalf("MatchedPrefix = %q, want %q", frozen.MatchedPrefix, "/ask-all ")
			}

			beforeMsgCalls := chans.getMessageCnt.Load()
			beforeSessCalls := chans.getSessionCnt.Load()
			diags, err := svc.DiagnoseEvent(ctx, *ev1)
			if err != nil {
				t.Fatal(err)
			}
			if len(diags) != 1 || !diags[0].Matched || !diags[0].NeedsContentCheck {
				t.Fatalf("DiagnoseEvent(ev1) = %+v, want Matched=true NeedsContentCheck=true", diags)
			}
			if chans.getMessageCnt.Load() != beforeMsgCalls || chans.getSessionCnt.Load() != beforeSessCalls {
				t.Fatalf("DiagnoseEvent must make zero RPCs")
			}
		})
	})

	t.Run("M2 regression: baseInput.IsMentionSelf preserved when GetMessage returns IsMentionSelf=false", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m2-mention")
			t0 := time.Date(2027, 1, 1, 11, 0, 0, 0, time.UTC)
			chans := &filterTestChannels{
				messages: map[string]model.Message{
					"m-mention": {ID: "m-mention", ChannelID: chID, SessionID: "grp-a", SenderID: "u1", Type: "text", Content: "hello", IsMentionSelf: false, Time: t0},
				},
			}
			svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("Mention Only"),
				Trigger:        new("message"),
				SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"grp-a"}}},
				MessageFilters: &[]model.MessageFilter{{MentionSelf: true}},
				Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
			}); err != nil {
				t.Fatal(err)
			}
			ev := &model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "grp-a", MessageID: "m-mention", SenderID: "u1", IsMentionSelf: true, Time: t0}
			if err := store.AppendEvent(ctx, ev); err != nil {
				t.Fatal(err)
			}
			if err := svc.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}
			rows, err := store.EventExecutionResults(ctx, chID, ev.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("expected 1 execution when baseInput.IsMentionSelf=true despite GetMessage IsMentionSelf=false, got %d", len(rows))
			}
			frozen, err := rows[0].Input.Decode[model.MessageInput]()
			if err != nil {
				t.Fatal(err)
			}
			if !frozen.IsMentionSelf {
				t.Fatal("frozen.IsMentionSelf = false, want true")
			}
		})
	})

	t.Run("M3 directOnly: cached group skips RPC, unconfirmed dedups GetSessionReadOnly to 1x per batch, authoritative unknown skips RPC", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m3-direct")
			targets := model.NewSessionTargets()
			epoch, seq := targets.BeginObservation(chID)
			targets.Observe(chID, "grp-known", "g1", "", true, epoch, seq)
			epoch2, seq2 := targets.BeginObservation(chID)
			targets.Observe(chID, "auth-unknown", "", "", true, epoch2, seq2)

			t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			chans := &filterTestChannels{
				sessionDecl:    true,
				sessionTargets: targets,
				sessions: map[string]model.Session{
					"dm-cold": {ID: "dm-cold", ChannelID: chID, ContactID: "c1"},
					"c-miss":  {ID: "c-miss", ChannelID: chID},
				},
				messages: map[string]model.Message{
					"msg-dm-1": {ID: "msg-dm-1", ChannelID: chID, SessionID: "dm-cold", SenderID: "u1", Type: "text", Content: "hi 1", Time: t0},
					"msg-dm-2": {ID: "msg-dm-2", ChannelID: chID, SessionID: "dm-cold", SenderID: "u1", Type: "text", Content: "hi 2", Time: t0.Add(time.Second)},
				},
			}
			svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			svc.SetSessionTargets(targets)
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("Direct Only Rule"),
				Trigger:        new("message"),
				SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"grp-known", "dm-cold", "auth-unknown", "c-miss"}}},
				MessageFilters: &[]model.MessageFilter{{DirectOnly: true}},
				Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
			}); err != nil {
				t.Fatal(err)
			}

			evs := []*model.EventLog{
				{ChannelID: chID, Type: model.MessageCreated, SessionID: "out-of-scope", MessageID: "msg-oos", SenderID: "u1", Time: t0},
				{ChannelID: chID, Type: model.MessageCreated, SessionID: "grp-known", MessageID: "msg-grp", SenderID: "u1", Time: t0},
				{ChannelID: chID, Type: model.MessageCreated, SessionID: "auth-unknown", MessageID: "msg-auth", SenderID: "u1", Time: t0},
				{ChannelID: chID, Type: model.MessageCreated, SessionID: "dm-cold", MessageID: "msg-dm-1", SenderID: "u1", Time: t0},
				{ChannelID: chID, Type: model.MessageCreated, SessionID: "dm-cold", MessageID: "msg-dm-2", SenderID: "u1", Time: t0.Add(time.Second)},
				{ChannelID: chID, Type: model.MessageCreated, SessionID: "c-miss", MessageID: "msg-miss", SenderID: "u1", Time: t0.Add(2 * time.Second)},
			}
			if err := store.AppendEventBatch(ctx, evs); err != nil {
				t.Fatal(err)
			}
			if err := svc.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}

			if got := chans.getSessionCnt.Load(); got != 2 {
				t.Fatalf("GetSessionReadOnly calls = %d, want 2", got)
			}
			if got := chans.getMessageCnt.Load(); got != 2 {
				t.Fatalf("GetMessage calls = %d, want 2", got)
			}

			for _, idx := range []int{0, 1, 2, 5} {
				rows, err := store.EventExecutionResults(ctx, chID, evs[idx].Sequence)
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 0 {
					t.Fatalf("evs[%d] (%s) should not match, got %+v", idx, evs[idx].SessionID, rows)
				}
			}
			rowsDM2, err := store.EventExecutionResults(ctx, chID, evs[4].Sequence)
			if err != nil || len(rowsDM2) != 1 {
				t.Fatalf("dm-cold second event executions = %+v (err=%v), want 1", rowsDM2, err)
			}

			beforeSess := chans.getSessionCnt.Load()
			evUncached := model.EventLog{ChannelID: chID, Type: model.MessageCreated, SessionID: "c-miss", MessageID: "msg-miss", SenderID: "u1", Time: t0}
			diags, err := svc.DiagnoseEvent(ctx, evUncached)
			if err != nil {
				t.Fatal(err)
			}
			if len(diags) != 1 || diags[0].Matched || diags[0].Detail != DetailDirectStateUnresolved {
				t.Fatalf("DiagnoseEvent(unresolved direct) = %+v, want detail=%q", diags, DetailDirectStateUnresolved)
			}
			if chans.getSessionCnt.Load() != beforeSess {
				t.Fatal("DiagnoseEvent triggered GetSessionReadOnly")
			}
		})
	})

	t.Run("R1 legacy [{mentionSelf:false}] updated twice persists [] not null; R2 blank contains errors", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "r1-r2")
			svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})

			_, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("Bad Filter"),
				Trigger:        new("message"),
				SessionRules:   &[]model.SessionRules{{ChannelID: chID}},
				MessageFilters: &[]model.MessageFilter{{Contains: []string{"  "}}},
				Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("Create with blank contains err = %v, want ErrInvalidArgument", err)
			}

			created, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("Legacy Rule"),
				Trigger:      new("message"),
				SessionRules: &[]model.SessionRules{{ChannelID: chID}},
				Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if err != nil {
				t.Fatal(err)
			}
			legacyJSON, err := sqltype.ParseJSON([]byte(`[{"mentionSelf":false}]`))
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateAutomation(ctx, created.ID, map[string]any{"message_filters": legacyJSON}); err != nil {
				t.Fatal(err)
			}

			if _, err := svc.Update(ctx, auth.LocalAdmin, created.ID, model.AutomationChanges{Name: new("Legacy Rule Renamed")}); err != nil {
				t.Fatalf("Update #1 (rename) failed: %v", err)
			}
			if _, err := svc.Update(ctx, auth.LocalAdmin, created.ID, model.AutomationChanges{Enabled: new(false)}); err != nil {
				t.Fatalf("Update #2 (disable) failed: %v", err)
			}

			stored, err := store.Automation(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			raw := strings.TrimSpace(string(stored.MessageFilters.Bytes()))
			if raw != "[]" {
				t.Fatalf("stored message_filters = %q, want \"[]\" (not null)", raw)
			}
		})
	})

	t.Run("Trial executes full two-stage filter and reports directOnly unresolved reason", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "trial-2stage")
			svc := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})

			contentRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("Trial Content Rule"),
				Trigger:      new("message"),
				SessionRules: &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"s1"}}},
				MessageFilters: &[]model.MessageFilter{{
					Contains:       []string{"refund"},
					Prefixes:       []string{"/ask "},
					IgnorePrefixes: []string{"#"},
				}},
				Action: &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if err != nil {
				t.Fatal(err)
			}

			miss, err := svc.Trial(ctx, auth.LocalAdmin, contentRule.ID, model.TrialInput{
				Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "s1", Content: "just chatting"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if miss.Matched {
				t.Fatalf("expected content mismatch in trial, got %+v", miss)
			}

			hit, err := svc.Trial(ctx, auth.LocalAdmin, contentRule.ID, model.TrialInput{
				Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "s1", Content: " /ask Refund please"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !hit.Matched || !strings.Contains(hit.Steps[0].Detail, `matchedPrefix="/ask "`) {
				t.Fatalf("expected match with matchedPrefix, got %+v", hit)
			}

			directRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("Trial Direct Rule"),
				Trigger:        new("message"),
				SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"session_trial_1"}}},
				MessageFilters: &[]model.MessageFilter{{DirectOnly: true}},
				Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if err != nil {
				t.Fatal(err)
			}
			directRes, err := svc.Trial(ctx, auth.LocalAdmin, directRule.ID, model.TrialInput{
				Message: &model.TrialMessageInput{ChannelID: chID, SessionID: "session_trial_1", Content: "hi"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if directRes.Matched || !strings.Contains(directRes.Steps[0].Detail, DetailDirectStateUnresolved) {
				t.Fatalf("expected direct unresolved detail in trial, got %+v", directRes)
			}
		})
	})

	t.Run("M1 review regression: stale direct GetSessionReadOnly overridden by newer group observation does not admit directOnly rule", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			chID := retryChannel(t, store, "m1-arb")
			targets := model.NewSessionTargets()
			t0 := time.Date(2027, 1, 1, 14, 0, 0, 0, time.UTC)

			raceChans := &staleSessionRaceChannels{
				targets: targets,
				msg: model.Message{
					ID:        "msg-race",
					ChannelID: chID,
					SessionID: "room-race",
					SenderID:  "u1",
					Type:      "text",
					Content:   "hello",
					Time:      t0,
				},
			}
			svc := windowFixture(t, h, store, raceChans, nil, &recordingPublisher{})
			svc.SetSessionTargets(targets)
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("Direct Only Race"),
				Trigger:        new("message"),
				SessionRules:   &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room-race"}}},
				MessageFilters: &[]model.MessageFilter{{DirectOnly: true}},
				Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
			}); err != nil {
				t.Fatal(err)
			}

			ev := &model.EventLog{
				ChannelID: chID,
				Type:      model.MessageCreated,
				SessionID: "room-race",
				MessageID: "msg-race",
				SenderID:  "u1",
				Time:      t0,
			}
			if err := store.AppendEvent(ctx, ev); err != nil {
				t.Fatal(err)
			}
			if err := svc.scanEvents(ctx); err != nil {
				t.Fatal(err)
			}

			snap := targets.Lookup(chID, "room-race")
			if snap.State != model.SessionTargetResolved || snap.GroupID != "g1" || snap.ContactID != "" {
				t.Fatalf("targets.Lookup = %+v, want GroupID=g1 ContactID=\"\"", snap)
			}
			if got := raceChans.getSessionCnt.Load(); got != 1 {
				t.Fatalf("GetSessionReadOnly calls = %d, want 1", got)
			}
			if got := raceChans.getMessageCnt.Load(); got != 0 {
				t.Fatalf("GetMessage calls = %d, want 0", got)
			}
			rows, err := store.EventExecutionResults(ctx, chID, ev.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 0 {
				t.Fatalf("event_executions = %+v, want 0 rows", rows)
			}
		})
	})
}

type staleSessionRaceChannels struct {
	emptyChannels
	targets       *model.SessionTargets
	msg           model.Message
	getMessageCnt atomic.Int32
	getSessionCnt atomic.Int32
}

func (c *staleSessionRaceChannels) GetMessage(_ context.Context, _ base.ChannelID, _, _ string) (model.Message, error) {
	c.getMessageCnt.Add(1)
	return c.msg, nil
}

func (c *staleSessionRaceChannels) GetSessionReadOnly(_ context.Context, chID base.ChannelID, sessionID string) (model.Session, bool, error) {
	c.getSessionCnt.Add(1)
	staleEpoch, staleSeq := c.targets.BeginObservation(chID)
	newerEpoch, newerSeq := c.targets.BeginObservation(chID)
	c.targets.Observe(chID, sessionID, "g1", "", true, newerEpoch, newerSeq)
	staleResp := model.Session{ID: sessionID, ChannelID: chID, ContactID: "alice"}
	c.targets.Observe(chID, staleResp.ID, staleResp.GroupID, staleResp.ContactID, true, staleEpoch, staleSeq)
	return staleResp, true, nil
}
