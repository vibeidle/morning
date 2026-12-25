package db_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func parseJSON(t *testing.T, s string) sqltype.JSON {
	t.Helper()
	j, err := sqltype.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestPendingActionSchemaDedupAndUncertainProtection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		for _, idx := range []string{
			"idx_pending_actions_active_dedup",
			"idx_pending_actions_state_created",
			"idx_pending_actions_bot_state",
			"idx_pending_actions_automation_state",
		} {
			if !handle.Write().Migrator().HasIndex(&model.PendingAction{}, idx) {
				t.Fatalf("missing expected index %q on pending_actions", idx)
			}
		}

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		row := model.PendingAction{
			RunID:            runID,
			AutomationID:     autoID,
			ToolID:           "channel.ch_1.react",
			ToolTitle:        "Add reaction",
			DescriptorDigest: "desc-1",
			ArgsJSON:         parseJSON(t, `{"emoji":"thumbsup"}`),
			ArgsDigest:       "args-sha-1",
		}
		saved, created, err := store.EnqueuePendingAction(ctx, &row)
		if err != nil || !created {
			t.Fatalf("first enqueue = (%v, %v, %v), want created=true", saved.ID, created, err)
		}

		dup1 := row
		dup1.ID = ""
		gotDup1, created1, err := store.EnqueuePendingAction(ctx, &dup1)
		if err != nil || created1 || gotDup1.ID != saved.ID {
			t.Fatalf("pending dedup = (%v, %v, %v), want existing %v", gotDup1.ID, created1, err, saved.ID)
		}

		callID := base.NewToolCallID()
		claimRes, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
			ID:                   saved.ID,
			DecidedBy:            "local_admin",
			RequestID:            "req-1",
			PayloadDigest:        "pay-1",
			LiveDescriptorDigest: "desc-1",
			CallID:               callID,
		})
		if err != nil || !claimRes.Won || claimRes.Action.State != model.PendingActionStateDispatching {
			t.Fatalf("claim = (%+v, %v)", claimRes, err)
		}
		dup2 := row
		dup2.ID = ""
		gotDup2, created2, err := store.EnqueuePendingAction(ctx, &dup2)
		if err != nil || created2 || gotDup2.ID != saved.ID {
			t.Fatalf("dispatching dedup = (%v, %v, %v), want existing %v", gotDup2.ID, created2, err, saved.ID)
		}

		uncertainRow, won, err := store.CompleteDispatchedPendingAction(ctx, saved.ID, callID, model.PendingActionStateUncertain, sqltype.JSON{}, "timeout", time.Now())
		if err != nil || !won || uncertainRow.State != model.PendingActionStateUncertain {
			t.Fatalf("complete uncertain = (%+v, %v, %v)", uncertainRow, won, err)
		}
		dup3 := row
		dup3.ID = ""
		gotDup3, created3, err := store.EnqueuePendingAction(ctx, &dup3)
		if err != nil || created3 || gotDup3.ID != saved.ID {
			t.Fatalf("uncertain dedup = (%v, %v, %v), want existing %v", gotDup3.ID, created3, err, saved.ID)
		}

		var wg sync.WaitGroup
		results := make([]model.PendingActionResolveResult, 4)
		errs := make([]error, 4)
		for i := range 4 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				res, _, rErr := store.ResolvePendingAction(ctx, db.PendingActionResolveTxInput{
					ID:            saved.ID,
					Action:        model.PendingActionResolveAndRecreate,
					DecidedBy:     "local_admin",
					RequestID:     "resolve-req-1",
					PayloadDigest: "resolve-pay-1",
					Note:          "verified remote had no effect",
				})
				results[idx] = res
				errs[idx] = rErr
			}(i)
		}
		wg.Wait()

		var firstNewID base.PendingActionID
		for i := range 4 {
			if errs[i] != nil {
				t.Fatalf("concurrent resolve[%d] err = %v", i, errs[i])
			}
			if results[i].Action.State != model.PendingActionStateResolved {
				t.Fatalf("resolve[%d] old state = %q, want resolved", i, results[i].Action.State)
			}
			if results[i].NewAction == nil || results[i].NewAction.ID == "" {
				t.Fatalf("resolve[%d] missing new action", i)
			}
			if firstNewID == "" {
				firstNewID = results[i].NewAction.ID
			} else if results[i].NewAction.ID != firstNewID {
				t.Fatalf("resolve[%d] newID = %s, want identical %s", i, results[i].NewAction.ID, firstNewID)
			}
			if results[i].Action.ReplacedByActionID != firstNewID {
				t.Fatalf("resolve[%d] replacedBy = %s, want %s", i, results[i].Action.ReplacedByActionID, firstNewID)
			}
		}
		allForRun, err := store.PendingActionsForRun(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if len(allForRun) != 2 {
			t.Fatalf("expected exactly 2 actions (1 resolved + 1 recreated pending), got %d", len(allForRun))
		}
	})
}

func TestPendingActionRecovery64KiBTruncationAndFailed(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chID := base.NewChannelID()

		callTrunc := base.NewToolCallID()
		truncRaw := `{"items":["` + strings.Repeat("a", 32)
		if err := store.InsertToolCall(ctx, &model.ToolCall{
			ID:            callTrunc,
			ChannelID:     chID,
			Name:          "ext.write",
			CallerKind:    "script_call",
			CallerID:      string(callTrunc),
			Arguments:     `{}`,
			ArgumentsSize: 2,
			Status:        "succeeded",
			Result:        truncRaw,
			ResultSize:    70000,
			StartedAt:     time.Now(),
			FinishedAt:    time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		a1, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "channel." + string(chID) + ".ext.write",
			DescriptorDigest: "d1",
			ArgsJSON:         parseJSON(t, `{"x":1}`),
			ArgsDigest:       "a1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
			ID: a1.ID, DecidedBy: "local_admin", RequestID: "r1", PayloadDigest: "p1", LiveDescriptorDigest: "d1", CallID: callTrunc,
		}); err != nil {
			t.Fatal(err)
		}

		callFailed := base.NewToolCallID()
		if err := store.InsertToolCall(ctx, &model.ToolCall{
			ID:            callFailed,
			ChannelID:     chID,
			Name:          "ext.write",
			CallerKind:    "script_call",
			CallerID:      string(callFailed),
			Arguments:     `{}`,
			ArgumentsSize: 2,
			Status:        "failed",
			Error:         "Interrupted by restart",
			StartedAt:     time.Now(),
			FinishedAt:    time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		a2, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "channel." + string(chID) + ".ext.write",
			DescriptorDigest: "d2",
			ArgsJSON:         parseJSON(t, `{"x":2}`),
			ArgsDigest:       "a2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
			ID: a2.ID, DecidedBy: "local_admin", RequestID: "r2", PayloadDigest: "p2", LiveDescriptorDigest: "d2", CallID: callFailed,
		}); err != nil {
			t.Fatal(err)
		}

		a3, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "plugin.write",
			DescriptorDigest: "d3",
			ArgsJSON:         parseJSON(t, `{"x":3}`),
			ArgsDigest:       "a3",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
			ID: a3.ID, DecidedBy: "local_admin", RequestID: "r3", PayloadDigest: "p3", LiveDescriptorDigest: "d3", CallID: base.NewToolCallID(),
		}); err != nil {
			t.Fatal(err)
		}

		repaired, err := store.RecoverDispatchingPendingActions(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if repaired != 3 {
			t.Fatalf("repaired = %d, want 3", repaired)
		}

		got1, err := store.PendingAction(ctx, a1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got1.State != model.PendingActionStateSucceeded {
			t.Fatalf("truncated tool_call action state = %q, want succeeded", got1.State)
		}
		var receipt struct {
			Status     string `json:"status"`
			Truncated  bool   `json:"truncated"`
			ToolCallID string `json:"toolCallID"`
		}
		if err := json.Unmarshal(jsontext.Value(got1.ResultJSON.Bytes()), &receipt); err != nil {
			t.Fatalf("invalid fallback JSON: %v (%s)", err, got1.ResultJSON.Bytes())
		}
		if receipt.Status != "succeeded" || !receipt.Truncated || receipt.ToolCallID != string(callTrunc) {
			t.Fatalf("unexpected truncated receipt: %+v", receipt)
		}

		got2, err := store.PendingAction(ctx, a2.ID)
		if err != nil || got2.State != model.PendingActionStateUncertain {
			t.Fatalf("failed tool_call action = (%q, %v), want uncertain", got2.State, err)
		}
		got3, err := store.PendingAction(ctx, a3.ID)
		if err != nil || got3.State != model.PendingActionStateUncertain {
			t.Fatalf("missing tool_call action = (%q, %v), want uncertain", got3.State, err)
		}
	})
}

func TestPendingActionBotDisableAndBidirectionalBindingCheck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		bot := seedBot(t, store, "pa-bot", "PA Bot")
		auto := seedAutomationForBot(t, store, bot.ID, "manual", true, time.Time{})

		a1, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     auto.ID,
			BotID:            bot.ID,
			BotStopEpoch:     0,
			ToolID:           "doc.write",
			DescriptorDigest: "d1",
			ArgsJSON:         parseJSON(t, `{}`),
			ArgsDigest:       "ad1",
		})
		if err != nil {
			t.Fatal(err)
		}
		dis, err := store.DisableBot(ctx, bot.ID, now.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if dis.CanceledPendingActions != 1 {
			t.Fatalf("CanceledPendingActions = %d, want 1", dis.CanceledPendingActions)
		}
		got1, err := store.PendingAction(ctx, a1.ID)
		if err != nil || got1.State != model.PendingActionStateCanceled {
			t.Fatalf("disabled bot pending action = (%q, %v), want canceled", got1.State, err)
		}

		unboundAuto := auto
		unboundAuto.ID = base.NewTaskID()
		unboundAuto.BotID = ""
		if err := store.CreateAutomation(ctx, &unboundAuto); err != nil {
			t.Fatal(err)
		}
		a2, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     unboundAuto.ID,
			BotID:            "",
			BotStopEpoch:     0,
			ToolID:           "doc.write",
			DescriptorDigest: "d2",
			ArgsJSON:         parseJSON(t, `{}`),
			ArgsDigest:       "ad2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, unboundAuto.ID, map[string]any{"bot_id": bot.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
			ID: a2.ID, DecidedBy: "local_admin", RequestID: "req-bidir", PayloadDigest: "p-bidir", LiveDescriptorDigest: "d2",
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("approving action after automation bot_id changed from empty to bot err = %v, want ErrConflict", err)
		}
	})
}

func TestPendingActionDisableBotAndExpirationCleanUpApprovalSecrets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		bot := seedBot(t, store, "pa-sec-bot", "PA Secret Bot")
		auto := seedAutomationForBot(t, store, bot.ID, "manual", true, time.Time{})

		directRef := "asec_disable_direct"
		directAct, _, err := store.EnqueuePendingActionWithSecret(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     auto.ID,
			BotID:            bot.ID,
			BotStopEpoch:     0,
			ToolID:           "http.call",
			DescriptorDigest: "d-sec-1",
			ArgsJSON:         parseJSON(t, `{"token":"[REDACTED]"}`),
			SecretRef:        directRef,
			ArgsDigest:       "ad-sec-1",
		}, `{"/token":"\"secret-direct\""}`)
		if err != nil {
			t.Fatal(err)
		}

		uncRef := "asec_disable_uncertain"
		uncAct, _, err := store.EnqueuePendingActionWithSecret(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     auto.ID,
			BotID:            bot.ID,
			BotStopEpoch:     0,
			ToolID:           "http.call",
			DescriptorDigest: "d-sec-2",
			ArgsJSON:         parseJSON(t, `{"token":"[REDACTED]"}`),
			SecretRef:        uncRef,
			ArgsDigest:       "ad-sec-2",
		}, `{"/token":"\"secret-uncertain\""}`)
		if err != nil {
			t.Fatal(err)
		}
		callID := base.NewToolCallID()
		if _, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
			ID: uncAct.ID, DecidedBy: "local_admin", RequestID: "r-u1", PayloadDigest: "p-u1", LiveDescriptorDigest: "d-sec-2", CallID: callID,
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CompleteDispatchedPendingAction(ctx, uncAct.ID, callID, model.PendingActionStateUncertain, sqltype.JSON{}, "timeout", now); err != nil {
			t.Fatal(err)
		}
		recRes, won, err := store.ResolvePendingAction(ctx, db.PendingActionResolveTxInput{
			ID: uncAct.ID, Action: model.PendingActionResolveAndRecreate, DecidedBy: "local_admin", RequestID: "r-rec-1", PayloadDigest: "p-rec-1",
		})
		if err != nil || !won || recRes.NewAction == nil || recRes.NewAction.SecretRef == "" {
			t.Fatalf("ResolvePendingAction = (%+v, %v, %v), want recreated successor with SecretRef", recRes, won, err)
		}
		succRef := recRes.NewAction.SecretRef
		if _, err := store.GetApprovalSecret(ctx, directRef); err != nil {
			t.Fatalf("direct secret missing before DisableBot: %v", err)
		}
		if _, err := store.GetApprovalSecret(ctx, succRef); err != nil {
			t.Fatalf("successor secret missing before DisableBot: %v", err)
		}

		dis, err := store.DisableBot(ctx, bot.ID, now.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if dis.CanceledPendingActions != 2 {
			t.Fatalf("CanceledPendingActions = %d, want 2", dis.CanceledPendingActions)
		}
		if got, err := store.PendingAction(ctx, directAct.ID); err != nil || got.State != model.PendingActionStateCanceled {
			t.Fatalf("directAct = (%q, %v), want canceled", got.State, err)
		}
		if got, err := store.PendingAction(ctx, recRes.NewAction.ID); err != nil || got.State != model.PendingActionStateCanceled {
			t.Fatalf("successor = (%q, %v), want canceled", got.State, err)
		}
		if _, err := store.GetApprovalSecret(ctx, directRef); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("direct secret after DisableBot err = %v, want ErrNotFound", err)
		}
		if _, err := store.GetApprovalSecret(ctx, succRef); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("successor secret after DisableBot err = %v, want ErrNotFound", err)
		}

		past := sqltype.NormalizeTime(now.Add(-time.Minute))
		expClaimRef := "asec_exp_claim"
		expClaim, _, err := store.EnqueuePendingActionWithSecret(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "http.call",
			DescriptorDigest: "d-exp-1",
			ArgsJSON:         parseJSON(t, `{"token":"[REDACTED]"}`),
			SecretRef:        expClaimRef,
			ArgsDigest:       "ad-exp-1",
			ExpiresAt:        &past,
		}, `{"/token":"\"secret-exp-claim\""}`)
		if err != nil {
			t.Fatal(err)
		}
		claimRes, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
			ID: expClaim.ID, DecidedBy: "local_admin", RequestID: "r-exp-1", PayloadDigest: "p-exp-1", LiveDescriptorDigest: "d-exp-1", Now: now,
		})
		if err != nil || !claimRes.Expired || claimRes.Action.State != model.PendingActionStateExpired {
			t.Fatalf("ApprovePendingActionClaim expired = (%+v, %v), want expired", claimRes, err)
		}
		if _, err := store.GetApprovalSecret(ctx, expClaimRef); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expired claim secret err = %v, want ErrNotFound", err)
		}

		expAtomicRef := "asec_exp_atomic"
		expAtomic, _, err := store.EnqueuePendingActionWithSecret(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "doc.write",
			DescriptorDigest: "d-exp-2",
			ArgsJSON:         parseJSON(t, `{"token":"[REDACTED]"}`),
			SecretRef:        expAtomicRef,
			ArgsDigest:       "ad-exp-2",
			ExpiresAt:        &past,
		}, `{"/token":"\"secret-exp-atomic\""}`)
		if err != nil {
			t.Fatal(err)
		}
		atomicRes, err := store.ApprovePendingActionAtomic(ctx, db.PendingActionDecisionTxInput{
			ID: expAtomic.ID, DecidedBy: "local_admin", RequestID: "r-exp-2", PayloadDigest: "p-exp-2", LiveDescriptorDigest: "d-exp-2", Now: now,
		}, func(_ context.Context, _ model.PendingAction, _ jsontext.Value) (sqltype.JSON, error) {
			t.Fatal("expired atomic action must not execute")
			return sqltype.JSON{}, nil
		})
		if err != nil || !atomicRes.Expired || atomicRes.Action.State != model.PendingActionStateExpired {
			t.Fatalf("ApprovePendingActionAtomic expired = (%+v, %v), want expired", atomicRes, err)
		}
		if _, err := store.GetApprovalSecret(ctx, expAtomicRef); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expired atomic secret err = %v, want ErrNotFound", err)
		}
	})
}
