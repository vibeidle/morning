package pendingaction_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"testing"

	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	"github.com/vibeidle/morning/internal/morning/service/pipeline"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

// TestWave2M7RealWebhookManageAtomicCommitRollback verifies M7:
// Real built-in morning.db write tools (e.g. webhook.manage via real WebhookEntries + pipeline.New)
// must execute inside the same morning.db transaction as pending_actions state='succeeded'.
// Injecting a storage failure on the pending_actions succeeded update must roll back the webhook creation too
// (persisted webhooks = 0), never leaving an orphaned committed webhook with a dispatching/pending action.
func TestWave2M7RealWebhookManageAtomicCommitRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		pipeSvc := pipeline.New(store, nil)
		reg, err := agenttool.NewRegistry(morningtool.WebhookEntries(testAccounts{}, pipeSvc))
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
		paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
		})
		bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})

		createArgs := jsontext.Value(`{"op":"create","url":"https://hook.invalid/m7","events":["message.created"],"status":"disabled"}`)
		enqOut, err := cat.Call(bgCtx, "webhook.manage", "", createArgs)
		if err != nil {
			t.Fatalf("enqueue webhook.manage err = %v", err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqOut), &enq); err != nil || enq.ActionID == "" {
			t.Fatalf("unexpected enqueue output: %s", enqOut)
		}

		const cbFail = "test:m7_fail_pa_succeeded"
		injectErr := stderrors.New("injected storage error on pending_actions succeeded write")
		injected := false
		if err := h.Write().Callback().Update().Before("gorm:update").Register(cbFail, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "pending_actions" {
				return
			}
			if m, ok := tx.Statement.Dest.(map[string]any); ok {
				if m["state"] == model.PendingActionStateSucceeded {
					injected = true
					_ = tx.AddError(injectErr)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}

		_, err = paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m7-approve-fail",
		})
		_ = h.Write().Callback().Update().Remove(cbFail)
		if !injected {
			t.Fatal("test setup bug: GORM callback did not intercept pending_actions succeeded write")
		}
		if err == nil {
			t.Fatal("expected injected storage error from Decide")
		}

		webhooks, wErr := store.Webhooks(ctx, false)
		if wErr != nil {
			t.Fatal(wErr)
		}
		if len(webhooks) != 0 {
			pa, _ := store.PendingAction(ctx, enq.ActionID)
			t.Fatalf("M7 violation: persisted webhooks = %d, want 0 (action state = %q)", len(webhooks), pa.State)
		}

		paAfterFail, err := store.PendingAction(ctx, enq.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		if paAfterFail.State != model.PendingActionStatePending {
			t.Fatalf("after atomic rollback, action state = %q, want pending", paAfterFail.State)
		}

		decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m7-approve-ok",
		})
		if err != nil {
			t.Fatalf("retry Decide err = %v", err)
		}
		if decided.State != model.PendingActionStateSucceeded {
			t.Fatalf("retry state = %q, want succeeded", decided.State)
		}
		webhooks, wErr = store.Webhooks(ctx, false)
		if wErr != nil {
			t.Fatal(wErr)
		}
		if len(webhooks) != 1 {
			t.Fatalf("after retry commit, persisted webhooks = %d, want 1", len(webhooks))
		}
	})
}

// TestWave2M7RealAPIKeyRotateAtomicCommitRollback verifies M7:
// Real built-in apikey.manage op="rotate" (via APIKeyEntries + apikey.New) must execute inside the same
// morning.db transaction as pending_actions state='succeeded'. Injecting a fault on pending_actions succeeded
// write must roll back the key rotation too (raw key unchanged, action stays pending), and retrying once succeeds.
func TestWave2M7RealAPIKeyRotateAtomicCommitRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		keySvc := apikey.New(store)
		createdKey, err := keySvc.Create(ctx, &model.APIKey{
			Name:   "m7-rotate-disabled-key",
			Status: model.APIKeyStatusDisabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		origRawKey := createdKey.Key

		reg, err := agenttool.NewRegistry(morningtool.APIKeyEntries(testAccounts{}, keySvc))
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
		paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
		})
		bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})

		rotateArgs, err := json.Marshal(map[string]any{"op": "rotate", "keyID": string(createdKey.ID)})
		if err != nil {
			t.Fatal(err)
		}
		enqOut, err := cat.Call(bgCtx, "apikey.manage", "", jsontext.Value(rotateArgs))
		if err != nil {
			t.Fatalf("enqueue apikey.manage/rotate err = %v", err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqOut), &enq); err != nil || enq.ActionID == "" {
			t.Fatalf("unexpected enqueue output: %s", enqOut)
		}

		const cbFail = "test:m7_rotate_fail_pa_succeeded"
		injectErr := stderrors.New("injected storage error on pending_actions succeeded write")
		injected := false
		if err := h.Write().Callback().Update().Before("gorm:update").Register(cbFail, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "pending_actions" {
				return
			}
			if m, ok := tx.Statement.Dest.(map[string]any); ok {
				if m["state"] == model.PendingActionStateSucceeded {
					injected = true
					_ = tx.AddError(injectErr)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}

		_, err = paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m7-rotate-fail",
		})
		_ = h.Write().Callback().Update().Remove(cbFail)
		if !injected {
			t.Fatal("test setup bug: GORM callback did not intercept pending_actions succeeded write")
		}
		if err == nil {
			t.Fatal("expected injected storage error from Decide")
		}

		afterFailKey, err := keySvc.Get(ctx, createdKey.ID)
		if err != nil {
			t.Fatal(err)
		}
		paAfterFail, err := store.PendingAction(ctx, enq.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		if afterFailKey.Key != origRawKey {
			t.Fatalf("M7 violation: apikey.manage/rotate committed despite pending_actions failure! changed=true state=%q", paAfterFail.State)
		}
		if paAfterFail.State != model.PendingActionStatePending {
			t.Fatalf("after atomic rollback, action state = %q, want pending", paAfterFail.State)
		}

		decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m7-rotate-ok",
		})
		if err != nil {
			t.Fatalf("retry Decide err = %v", err)
		}
		if decided.State != model.PendingActionStateSucceeded {
			t.Fatalf("retry state = %q, want succeeded", decided.State)
		}
		afterOKKey, err := keySvc.Get(ctx, createdKey.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterOKKey.Key == origRawKey {
			t.Fatal("after retry commit, API key was not rotated")
		}
	})
}
