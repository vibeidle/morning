package pendingaction_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestW1PendingActionEmptyModeDefaultsAndSynthesizedCapsAtStandard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())

		var observedMode string
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "webhook.inspect_mode",
				Name:           "Inspect Mode",
				Description:    "Inspects restored RunPolicy PermissionMode",
				ReadOnly:       false,
				TimeoutSeconds: 15,
				InputSchema:    jsontext.Value(`{"type":"object","properties":{"tag":{"type":"string"}},"additionalProperties":false}`),
			},
			Execute: func(callCtx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				if p := morningtool.RunPolicyFrom(callCtx); p != nil {
					observedMode = p.PermissionMode
				}
				return `{"ok":true}`, nil
			},
		}); err != nil {
			t.Fatal(err)
		}

		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
		cat.SetBotChecker(store)
		svc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(svc)

		fullAuto := model.Automation{
			ID:             base.NewTaskID(),
			Subject:        auth.LocalAdmin,
			Name:           "Full Access Rule",
			Enabled:        true,
			Trigger:        "manual",
			Events:         sqltype.StringList{},
			PermissionMode: model.ChatPermissionFullAccess,
			Action:         mustJSON(t, `{"kind":"agent","prompt":"ok"}`),
			SessionRules:   mustJSON(t, `[]`),
			Senders:        mustJSON(t, `{}`),
			MessageFilters: mustJSON(t, `[]`),
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := store.CreateAutomation(ctx, &fullAuto); err != nil {
			t.Fatal(err)
		}

		toolDesc, err := cat.ResolveTarget(morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true}), "webhook.inspect_mode", "")
		if err != nil {
			t.Fatal(err)
		}

		args1 := jsontext.Value(`{"tag":"empty-mode"}`)
		d1, _ := morningtool.CanonicalArgsDigest(args1)
		pa1, _, err := svc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            base.NewRunID(),
			AutomationID:     fullAuto.ID,
			ToolID:           "webhook.inspect_mode",
			ToolTitle:        toolDesc.Name,
			DescriptorDigest: morningtool.DescriptorDigest(toolDesc, ""),
			Governance: &model.RunGovernance{
				AutomationID:   fullAuto.ID,
				PermissionMode: "",
				IsBackground:   true,
			},
			Args:       args1,
			ArgsDigest: d1,
		})
		if err != nil {
			t.Fatal(err)
		}
		observedMode = ""
		res1, err := svc.Decide(ctx, auth.LocalAdmin, pa1.ID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "w1-empty-mode",
		})
		if err != nil || res1.State != model.PendingActionStateSucceeded {
			t.Fatalf("Case 1 decide = (%+v, %v), want succeeded", res1, err)
		}
		if observedMode != model.ChatPermissionStandard {
			t.Fatalf("Case 1 restored PermissionMode = %q, want %q", observedMode, model.ChatPermissionStandard)
		}

		args2 := jsontext.Value(`{"tag":"synth-cap"}`)
		d2, _ := morningtool.CanonicalArgsDigest(args2)
		pa2, _, err := svc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            base.NewRunID(),
			AutomationID:     fullAuto.ID,
			ToolID:           "webhook.inspect_mode",
			ToolTitle:        toolDesc.Name,
			DescriptorDigest: morningtool.DescriptorDigest(toolDesc, ""),
			Governance:       nil,
			Args:             args2,
			ArgsDigest:       d2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.PendingAction{}).Where("id = ?", pa2.ID).Update("governance_json", nil).Error; err != nil {
			t.Fatal(err)
		}
		observedMode = ""
		res2, err := svc.Decide(ctx, auth.LocalAdmin, pa2.ID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "w1-synth-cap",
		})
		if err != nil || res2.State != model.PendingActionStateSucceeded {
			t.Fatalf("Case 2 decide = (%+v, %v), want succeeded", res2, err)
		}
		if observedMode != model.ChatPermissionStandard {
			t.Fatalf("Case 2 synthesized PermissionMode = %q, want capped at %q", observedMode, model.ChatPermissionStandard)
		}
		_ = json.Marshal
	})
}
