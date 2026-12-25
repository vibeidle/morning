package pendingaction_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync/atomic"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	"github.com/vibeidle/morning/internal/morning/service/pipeline"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPendingActionPanicAndAtomicErrorRedaction(t *testing.T) {
	t.Parallel()

	t.Run("atomic_tool_panic_rolls_back_db_and_after_commit_and_idempotent_replay", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			ctx := t.Context()
			const secretVal = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

			pipeSvc := pipeline.New(store, nil)
			entries := morningtool.WebhookEntries(testAccounts{}, pipeSvc)
			var execCount atomic.Int32
			var reachedPanic atomic.Bool
			var afterCommitRan atomic.Bool
			for i := range entries {
				if entries[i].Definition.ID == "webhook.manage" {
					origExec := entries[i].Execute
					entries[i].Execute = func(ctx context.Context, resolved agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
						execCount.Add(1)
						if _, err := origExec(ctx, resolved, raw); err != nil {
							return "", err
						}
						db.RunAfterCommit(ctx, func() {
							afterCommitRan.Store(true)
						})
						reachedPanic.Store(true)
						panic("simulated atomic panic leaking " + secretVal)
					}
				}
			}

			reg, err := agenttool.NewRegistry(entries)
			if err != nil {
				t.Fatal(err)
			}
			cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
			cat.SetApprovalSecretStore(store)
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

			createArgs := jsontext.Value(`{"op":"create","url":"https://hook.invalid/atomic-panic","events":["message.created"],"secret":"` + secretVal + `","status":"disabled"}`)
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

			decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
				Decision:  model.PendingActionDecisionApprove,
				RequestID: "req-atomic-panic-1",
			})
			if err != nil {
				t.Fatalf("Decide err = %v, want failed_no_effect row without uncaught error", err)
			}
			if !reachedPanic.Load() {
				t.Fatal("test setup bug: webhook.manage failed before reaching panic")
			}
			if decided.State != model.PendingActionStateFailedNoEffect {
				t.Fatalf("state = %q, want %q", decided.State, model.PendingActionStateFailedNoEffect)
			}
			if strings.Contains(decided.ErrorMessage, secretVal) {
				t.Fatalf("atomic panic error_message leaked secret: %q", decided.ErrorMessage)
			}
			if afterCommitRan.Load() {
				t.Fatal("afterCommit callback ran despite atomic panic rollback")
			}
			webhooks, err := store.Webhooks(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(webhooks) != 0 {
				t.Fatalf("persisted webhooks = %d, want 0 after savepoint rollback", len(webhooks))
			}

			replay, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
				Decision:  model.PendingActionDecisionApprove,
				RequestID: "req-atomic-panic-1",
			})
			if err != nil {
				t.Fatalf("idempotent replay err = %v", err)
			}
			if replay.State != model.PendingActionStateFailedNoEffect {
				t.Fatalf("replay state = %q, want %q", replay.State, model.PendingActionStateFailedNoEffect)
			}
			if execCount.Load() != 1 {
				t.Fatalf("execCount = %d, want 1 (idempotent replay must not re-execute)", execCount.Load())
			}
		})
	})

	t.Run("atomic_tool_error_message_redacts_known_secrets", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			ctx := t.Context()
			const secretVal = "synth-atomic-err-secret-777"

			pipeSvc := pipeline.New(store, nil)
			entries := morningtool.WebhookEntries(testAccounts{}, pipeSvc)
			for i := range entries {
				if entries[i].Definition.ID == "webhook.manage" {
					entries[i].Execute = func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
						return "", errors.Define("test.atomic_secret_fail", errors.Upstream, "upstream rejected secret "+secretVal, "").New("")
					}
				}
			}

			reg, err := agenttool.NewRegistry(entries)
			if err != nil {
				t.Fatal(err)
			}
			cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
			cat.SetApprovalSecretStore(store)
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

			createArgs := jsontext.Value(`{"op":"create","url":"https://hook.invalid/atomic-err","events":["message.created"],"secret":"` + secretVal + `","status":"disabled"}`)
			enqOut, err := cat.Call(bgCtx, "webhook.manage", "", createArgs)
			if err != nil {
				t.Fatalf("enqueue err = %v", err)
			}
			var enq struct {
				ActionID base.PendingActionID `json:"action_id"`
			}
			if err := json.Unmarshal([]byte(enqOut), &enq); err != nil {
				t.Fatal(err)
			}

			decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
				Decision:  model.PendingActionDecisionApprove,
				RequestID: "req-atomic-err-1",
			})
			if err != nil {
				t.Fatalf("Decide err = %v", err)
			}
			if decided.State != model.PendingActionStateFailedNoEffect {
				t.Fatalf("state = %q, want %q", decided.State, model.PendingActionStateFailedNoEffect)
			}
			if strings.Contains(decided.ErrorMessage, secretVal) {
				t.Fatalf("atomic error_message leaked secret: %q", decided.ErrorMessage)
			}
			if !strings.Contains(decided.ErrorMessage, "[REDACTED]") {
				t.Fatalf("atomic error_message = %q, want [REDACTED]", decided.ErrorMessage)
			}
		})
	})

	t.Run("two_phase_non_atomic_panic_settles_uncertain_and_preserves_secret_ref", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			ctx := t.Context()
			const secretVal = "synth-twophase-panic-secret-555"

			reg, err := agenttool.NewRegistry([]agenttool.Entry{{
				Definition: agenttool.ToolDefinition{
					ID:             "ext_panic_action",
					Name:           "External Panic Action",
					Description:    "Non-atomic external tool that panics",
					ReadOnly:       false,
					TimeoutSeconds: 15,
					InputSchema:    jsontext.Value(`{"type":"object","required":["target","token"],"properties":{"target":{"type":"string"},"token":{"type":"string"}},"additionalProperties":false}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					panic("remote side effect boom " + secretVal)
				},
			}})
			if err != nil {
				t.Fatal(err)
			}
			cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
			cat.SetApprovalSecretStore(store)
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

			enqOut, err := cat.Call(bgCtx, "ext_panic_action", "", jsontext.Value(`{"target":"room-1","token":"`+secretVal+`"}`))
			if err != nil {
				t.Fatalf("enqueue err = %v", err)
			}
			var enq struct {
				ActionID base.PendingActionID `json:"action_id"`
			}
			if err := json.Unmarshal([]byte(enqOut), &enq); err != nil {
				t.Fatal(err)
			}

			decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
				Decision:  model.PendingActionDecisionApprove,
				RequestID: "req-twophase-panic-1",
			})
			if err != nil {
				t.Fatalf("Decide err = %v", err)
			}
			if decided.State != model.PendingActionStateUncertain {
				t.Fatalf("state = %q, want %q", decided.State, model.PendingActionStateUncertain)
			}
			if strings.Contains(decided.ErrorMessage, secretVal) {
				t.Fatalf("two-phase panic error_message leaked secret: %q", decided.ErrorMessage)
			}
			rawRow, err := store.PendingAction(ctx, enq.ActionID)
			if err != nil {
				t.Fatal(err)
			}
			if rawRow.SecretRef == "" {
				t.Fatal("expected non-empty SecretRef on uncertain action")
			}
			if _, err := store.GetApprovalSecret(ctx, rawRow.SecretRef); err != nil {
				t.Fatalf("SecretRef must be preserved on uncertain panic for resolve_and_recreate, got err=%v", err)
			}

			resolved, err := paSvc.Resolve(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionResolveInput{
				Action:    model.PendingActionResolveAndRecreate,
				RequestID: "req-resolve-recreate-1",
				Note:      "recreate after panic",
			})
			if err != nil {
				t.Fatalf("Resolve(resolve_and_recreate) err = %v", err)
			}
			if resolved.NewAction == nil || resolved.NewAction.State != model.PendingActionStatePending {
				t.Fatalf("expected recreated pending action, got %+v", resolved.NewAction)
			}
			newRaw, err := store.PendingAction(ctx, resolved.NewAction.ID)
			if err != nil {
				t.Fatal(err)
			}
			if newRaw.SecretRef == "" {
				t.Fatal("recreated pending action lost SecretRef")
			}
			if payload, err := store.GetApprovalSecret(ctx, newRaw.SecretRef); err != nil || !strings.Contains(payload, secretVal) {
				t.Fatalf("recreated SecretRef payload err=%v payload=%q", err, payload)
			}
		})
	})
}
