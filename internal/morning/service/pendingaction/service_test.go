package pendingaction_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"sync"
	"sync/atomic"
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
	"github.com/vibeidle/morning/pkg/errors"
)

type testAccounts struct{}

func (testAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if subject == auth.LocalAdmin {
		return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
	}
	return nil, errors.ErrPermissionDenied
}

type testResources struct{ reg *agenttool.Registry }

func (r testResources) Tools(context.Context, model.Page) ([]model.ToolResource, error) {
	defs := r.reg.Definitions()
	out := make([]model.ToolResource, 0, len(defs))
	for _, d := range defs {
		out = append(out, model.ToolResource{
			Tool:           model.Tool{ID: base.ToolID(d.ID), Description: d.Description},
			Builtin:        true,
			Domain:         d.Domain,
			ReadOnly:       d.ReadOnly,
			ManagementOnly: d.ManagementOnly,
			InputSchema:    d.InputSchema,
		})
	}
	return out, nil
}

func (r testResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	for _, d := range r.reg.Definitions() {
		if d.ID == string(id) {
			return agenttool.ResolvedTool{
				ID:             d.ID,
				DefinitionID:   d.ID,
				Name:           d.Name,
				Description:    d.Description,
				InputSchema:    d.InputSchema,
				ReadOnly:       d.ReadOnly,
				ManagementOnly: d.ManagementOnly,
				TimeoutSeconds: d.TimeoutSeconds,
			}, nil
		}
	}
	return agenttool.ResolvedTool{}, base.ErrToolNotFound
}

func mustJSON(t *testing.T, s string) sqltype.JSON {
	t.Helper()
	j, err := sqltype.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestPendingActionEnqueueConcurrentCASAtomicAndCallIDDedup(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		var extExecs atomic.Int64
		extSchema := jsontext.Value(`{"type":"object","required":["target","text"],"properties":{"target":{"type":"string"},"text":{"type":"string"},"apiKey":{"type":"string"}},"additionalProperties":false}`)
		autoSaveSchema := jsontext.Value(`{"type":"object","required":["op","name"],"properties":{"op":{"type":"string"},"name":{"type":"string"}},"additionalProperties":false}`)

		if err := reg.Register(
			agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID: "webhook.manage", Name: "Manage Webhook", Description: "Post to external service",
					ReadOnly: false, ManagementOnly: false, TimeoutSeconds: 15, InputSchema: extSchema,
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
					extExecs.Add(1)
					return `{"posted":true,"args":` + string(raw) + `}`, nil
				},
			},
			agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID: "automation.save", Name: "Save Automation", Description: "Save automation in morning.db",
					ReadOnly: false, ManagementOnly: false, TimeoutSeconds: 15, InputSchema: autoSaveSchema,
				},
				IsAtomic: func(args jsontext.Value) bool {
					return morningtool.ExtractToolOp(args) == "create"
				},
				Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
					var in struct {
						Op   string `json:"op"`
						Name string `json:"name"`
					}
					if err := json.Unmarshal(raw, &in); err != nil {
						return "", err
					}
					now := sqltype.NormalizeTime(time.Now())
					row := model.Automation{
						ID:             base.NewTaskID(),
						Subject:        auth.LocalAdmin,
						Name:           in.Name,
						Enabled:        true,
						Trigger:        "manual",
						Events:         sqltype.StringList{},
						Action:         mustJSON(t, `{"kind":"agent","prompt":"ok"}`),
						SessionRules:   mustJSON(t, `[]`),
						Senders:        mustJSON(t, `{}`),
						MessageFilters: mustJSON(t, `[]`),
						PermissionMode: model.ChatPermissionStandard,
						CreatedAt:      now,
						UpdatedAt:      now,
					}
					if err := store.CreateAutomation(ctx, &row); err != nil {
						return "", err
					}
					b, _ := json.Marshal(map[string]any{"id": string(row.ID), "name": row.Name})
					return string(b), nil
				},
			},
		); err != nil {
			t.Fatal(err)
		}

		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
		cat.SetBotChecker(store)
		cat.SetApprovalSecretStore(store)
		svc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(svc)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
		})
		reqPolicyCtx := morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})

		recorder := &morningtool.TrialRecorder{}
		dryCtx := morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true, DryRun: true, DryRunRecorder: recorder,
		})
		if _, err := cat.Call(dryCtx, "webhook.manage", "", jsontext.Value(`{"target":"t1","text":"dry"}`)); err != nil {
			t.Fatalf("dry-run call err = %v", err)
		}
		if len(recorder.Actions()) != 1 {
			t.Fatalf("dry-run actions = %d, want 1", len(recorder.Actions()))
		}
		if existing, err := store.PendingActionsForRun(ctx, runID); err != nil || len(existing) != 0 {
			t.Fatalf("dry-run leaked %d pending_actions (err=%v)", len(existing), err)
		}

		rawOut, err := cat.Call(reqPolicyCtx, "webhook.manage", "", jsontext.Value(`{"target":"t1","text":"orig","apiKey":"sk-secret-123"}`))
		if err != nil {
			t.Fatalf("require_approval enqueue err = %v", err)
		}
		var enqResp struct {
			Status   string `json:"status"`
			ActionID string `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(rawOut), &enqResp); err != nil {
			t.Fatal(err)
		}
		if enqResp.Status != "pending_approval" || base.PendingActionID(enqResp.ActionID).Validate() != nil {
			t.Fatalf("unexpected enqueue response: %s", rawOut)
		}
		if extExecs.Load() != 0 {
			t.Fatalf("tool executed before approval")
		}
		actionID := base.PendingActionID(enqResp.ActionID)

		if _, err := svc.Decide(ctx, auth.LocalAdmin, actionID, model.PendingActionDecisionInput{
			Decision:   model.PendingActionDecisionApprove,
			RequestID:  "req-bad-edit",
			EditedArgs: jsontext.Value(`{"target":"t2"}`),
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("editing non-whitelisted target err = %v, want ErrInvalidArgument", err)
		}

		var wg sync.WaitGroup
		var okCount atomic.Int64
		var conflictCount atomic.Int64
		for i := range 6 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				dec := model.PendingActionDecisionApprove
				reqID := "race-approve-" + string(rune('a'+idx))
				var edited jsontext.Value
				if idx == 0 {
					edited = jsontext.Value(`{"text":"edited-ok"}`)
				}
				if idx%2 == 1 {
					dec = model.PendingActionDecisionReject
				}
				_, dErr := svc.Decide(ctx, auth.LocalAdmin, actionID, model.PendingActionDecisionInput{
					Decision: dec, RequestID: reqID, EditedArgs: edited, RejectReason: "no",
				})
				if dErr == nil {
					okCount.Add(1)
				} else if errors.Is(dErr, errors.ErrConflict) {
					conflictCount.Add(1)
				} else {
					t.Errorf("unexpected error in race[%d]: %v", idx, dErr)
				}
			}(i)
		}
		wg.Wait()
		if okCount.Load() != 1 || conflictCount.Load() != 5 {
			t.Fatalf("race outcomes ok=%d conflict=%d, want 1 and 5", okCount.Load(), conflictCount.Load())
		}
		if extExecs.Load() > 1 {
			t.Fatalf("ext.post executed %d times, want <= 1", extExecs.Load())
		}

		rawAutoOut, err := cat.Call(reqPolicyCtx, "automation.save", "", jsontext.Value(`{"op":"create","name":"Approved Rule"}`))
		if err != nil {
			t.Fatalf("automation.save enqueue err = %v", err)
		}
		var autoEnq struct {
			ActionID string `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(rawAutoOut), &autoEnq); err != nil {
			t.Fatal(err)
		}
		autoActID := base.PendingActionID(autoEnq.ActionID)
		approvedAuto, err := svc.Decide(ctx, auth.LocalAdmin, autoActID, model.PendingActionDecisionInput{
			Decision: model.PendingActionDecisionApprove, RequestID: "atomic-req-1",
		})
		if err != nil {
			t.Fatalf("atomic approve err = %v", err)
		}
		if approvedAuto.State != model.PendingActionStateSucceeded {
			t.Fatalf("atomic approve state = %q, want succeeded", approvedAuto.State)
		}
		replayAuto, err := svc.Decide(ctx, auth.LocalAdmin, autoActID, model.PendingActionDecisionInput{
			Decision: model.PendingActionDecisionApprove, RequestID: "atomic-req-1",
		})
		if err != nil || replayAuto.State != model.PendingActionStateSucceeded {
			t.Fatalf("idempotent replay = (%q, %v)", replayAuto.State, err)
		}
		if _, err := svc.Decide(ctx, auth.LocalAdmin, autoActID, model.PendingActionDecisionInput{
			Decision: model.PendingActionDecisionReject, RequestID: "atomic-req-1",
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("same requestID different payload err = %v, want ErrConflict", err)
		}
		autos, err := store.Automations(ctx, model.Page{Limit: 10})
		if err != nil || len(autos) != 1 || autos[0].Name != "Approved Rule" {
			t.Fatalf("expected exactly 1 atomically created automation, got %+v (err=%v)", autos, err)
		}

		extTool, err := cat.Resolve(bgCtx, "webhook.manage")
		if err != nil {
			t.Fatal(err)
		}
		frozenArgs := jsontext.Value(`{"target":"t9","text":"once"}`)
		digest, err := morningtool.CanonicalArgsDigest(frozenArgs)
		if err != nil {
			t.Fatal(err)
		}
		before := extExecs.Load()
		dupCallID := base.NewToolCallID()
		if _, err := cat.ExecuteWithCallID(reqPolicyCtx, extTool, frozenArgs, dupCallID, digest); err != nil {
			t.Fatalf("first ExecuteWithCallID err = %v", err)
		}
		if _, err := cat.ExecuteWithCallID(reqPolicyCtx, extTool, frozenArgs, dupCallID, digest); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("second ExecuteWithCallID with same callID err = %v, want ErrPermissionDenied", err)
		}
		if extExecs.Load() != before+1 {
			t.Fatalf("duplicate ExecuteWithCallID caused %d executions, want 1", extExecs.Load()-before)
		}
	})
}
