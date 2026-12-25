package pipeline

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type gkPipelineAccounts struct{}

func (gkPipelineAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if subject == auth.LocalAdmin {
		return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
	}
	return nil, errors.ErrPermissionDenied
}

type gkPipelineResources struct{ reg *agenttool.Registry }

func (r gkPipelineResources) Tools(context.Context, model.Page) ([]model.ToolResource, error) {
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

func (r gkPipelineResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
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

func gkOpenProdSQLitePipeline(t *testing.T) (*db.Store, *database.Handle) {
	t.Helper()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "morning.db")
	cfg.SQLite.Reader = database.PoolConfig{MaxOpen: 4, MaxIdle: 2}
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	store := db.New(h)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return store, h
}

func gkEnqueueWebhookManage(t *testing.T, cat *morningtool.Catalog, rawArgs string) base.PendingActionID {
	t.Helper()
	runID := base.NewRunID()
	autoID := base.NewTaskID()
	bgCtx := morningtool.WithAccess(t.Context(), morningtool.Access{
		Subject:      auth.LocalAdmin,
		Management:   true,
		ExecutionID:  string(runID),
		RunID:        runID,
		AutomationID: autoID,
	})
	bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
		RunID:          runID,
		AutomationID:   autoID,
		PermissionMode: model.ChatPermissionStandard,
		IsBackground:   true,
	})
	out, err := cat.Call(bgCtx, "webhook.manage", "", jsontext.Value(rawArgs))
	if err != nil {
		t.Fatalf("enqueue webhook.manage: %v", err)
	}
	var enq struct {
		ActionID base.PendingActionID `json:"action_id"`
	}
	if err := json.Unmarshal([]byte(out), &enq); err != nil || enq.ActionID == "" {
		t.Fatalf("unexpected enqueue output %s", out)
	}
	return enq.ActionID
}

func runPipelineAtomicApprovalLockOrderScenario(t *testing.T, store *db.Store, h *database.Handle) {
	t.Helper()
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	svc := New(store, hub)
	if err := svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)

	reg, err := agenttool.NewRegistry(morningtool.WebhookEntries(gkPipelineAccounts{}, svc))
	if err != nil {
		t.Fatal(err)
	}
	cat := morningtool.NewCatalog(gkPipelineAccounts{}, gkPipelineResources{reg: reg}, reg, nil)
	pa := pendingaction.New(store, gkPipelineAccounts{}, cat, nil)
	cat.SetPendingActionEnqueuer(pa)

	id1 := gkEnqueueWebhookManage(t, cat, `{"op":"create","url":"https://example.invalid/hook-1","events":["message.created"]}`)
	got, err := pa.Decide(t.Context(), auth.LocalAdmin, id1, model.PendingActionDecisionInput{
		Decision:  model.PendingActionDecisionApprove,
		RequestID: "wh-r1",
	})
	if err != nil || got.State != model.PendingActionStateSucceeded {
		t.Fatalf("uncontended webhook approve: state=%q err=%v", got.State, err)
	}
	if len(svc.routes.Load().exact["message.created"]) == 0 {
		t.Fatalf("expected routeTable entry for message.created after committed atomic approval")
	}

	id2 := gkEnqueueWebhookManage(t, cat, `{"op":"create","url":"https://example.invalid/hook-2","events":["message.updated"]}`)
	svc.mu.Lock()
	done := make(chan struct {
		row model.PendingAction
		err error
	}, 1)
	go func() {
		row, decErr := pa.Decide(context.Background(), auth.LocalAdmin, id2, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "wh-r2",
		})
		done <- struct {
			row model.PendingAction
			err error
		}{row: row, err: decErr}
	}()

	deadline := time.Now().Add(200 * time.Millisecond)
	for h.Stats().Writer.InUse == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	wctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	werr := store.DeleteWebhook(wctx, base.NewWebhookID())
	cancel()
	svc.mu.Unlock()

	res := <-done
	if werr != nil && (errors.Is(werr, context.DeadlineExceeded) || strings.Contains(werr.Error(), "deadline")) {
		t.Fatalf("DEADLOCK: DeleteWebhook under pipeline s.mu blocked on DB writer held by atomic approval tx waiting for s.mu (err=%v)", werr)
	}
	if werr != nil && !errors.Is(werr, errors.ErrNotFound) {
		t.Fatalf("unexpected DeleteWebhook error under pipeline s.mu: %v", werr)
	}
	if res.err != nil || res.row.State != model.PendingActionStateSucceeded {
		t.Fatalf("contended webhook approve: state=%q err=%v", res.row.State, res.err)
	}
}

func TestGatekeeperAtomicApprovalVsPipelineMutexDeadlock(t *testing.T) {
	t.Run("sqlite_production_pool", func(t *testing.T) {
		store, h := gkOpenProdSQLitePipeline(t)
		runPipelineAtomicApprovalLockOrderScenario(t, store, h)
	})
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		runPipelineAtomicApprovalLockOrderScenario(t, store, h)
	})
}

func TestAtomicApprovalPipelineRollbackPreservesForwards(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		svc := New(store, hub)
		if err := svc.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(svc.Close)

		seeded, err := svc.SaveWebhook(t.Context(), "", model.WebhookChanges{
			URL:    new("https://example.invalid/seeded"),
			Events: new([]string{"message.created"}),
		})
		if err != nil {
			t.Fatalf("seed webhook: %v", err)
		}
		if len(svc.routes.Load().exact["message.created"]) == 0 {
			t.Fatalf("expected seeded routeTable entry for message.created")
		}

		argsDel, _ := sqltype.ParseJSON([]byte(`{"op":"delete"}`))
		paRow, _, err := store.EnqueuePendingAction(t.Context(), &model.PendingAction{
			ID:           base.NewPendingActionID(),
			RunID:        base.NewRunID(),
			AutomationID: base.NewTaskID(),
			ToolID:       "webhook.manage",
			ArgsJSON:     argsDel,
			ArgsDigest:   "digest-rollback-delete",
			State:        model.PendingActionStatePending,
		})
		if err != nil {
			t.Fatalf("enqueue pending action: %v", err)
		}
		res, err := store.ApprovePendingActionAtomic(t.Context(), db.PendingActionDecisionTxInput{
			ID:            paRow.ID,
			DecidedBy:     auth.LocalAdmin,
			RequestID:     "req-wh-rb-del",
			PayloadDigest: "pd-1",
			Now:           time.Now(),
		}, func(txCtx context.Context, _ model.PendingAction, _ jsontext.Value) (sqltype.JSON, error) {
			if delErr := svc.DeleteWebhook(txCtx, seeded.ID); delErr != nil {
				return sqltype.JSON{}, delErr
			}
			return sqltype.JSON{}, errors.ErrInternal.New("simulated post-delete failure")
		})
		if err != nil {
			t.Fatalf("ApprovePendingActionAtomic: %v", err)
		}
		if res.Action.State != model.PendingActionStateFailedNoEffect {
			t.Fatalf("expected failed_no_effect, got %s", res.Action.State)
		}

		if _, err := svc.Webhook(t.Context(), seeded.ID); err != nil {
			t.Fatalf("expected seeded webhook to survive rollback: %v", err)
		}
		if len(svc.routes.Load().exact["message.created"]) == 0 {
			t.Fatalf("CORRUPTED IN-MEMORY STATE: message.created route was removed despite rolled-back DeleteWebhook tx")
		}

		argsCreate, _ := sqltype.ParseJSON([]byte(`{"op":"create"}`))
		paRow2, _, err := store.EnqueuePendingAction(t.Context(), &model.PendingAction{
			ID:           base.NewPendingActionID(),
			RunID:        base.NewRunID(),
			AutomationID: base.NewTaskID(),
			ToolID:       "webhook.manage",
			ArgsJSON:     argsCreate,
			ArgsDigest:   "digest-rollback-create",
			State:        model.PendingActionStatePending,
		})
		if err != nil {
			t.Fatalf("enqueue pending action 2: %v", err)
		}
		res2, err := store.ApprovePendingActionAtomic(t.Context(), db.PendingActionDecisionTxInput{
			ID:            paRow2.ID,
			DecidedBy:     auth.LocalAdmin,
			RequestID:     "req-wh-rb-create",
			PayloadDigest: "pd-2",
			Now:           time.Now(),
		}, func(txCtx context.Context, _ model.PendingAction, _ jsontext.Value) (sqltype.JSON, error) {
			if _, saveErr := svc.SaveWebhook(txCtx, "", model.WebhookChanges{
				URL:    new("https://example.invalid/rolled-back"),
				Events: new([]string{"event.rolled_back"}),
			}); saveErr != nil {
				return sqltype.JSON{}, saveErr
			}
			return sqltype.JSON{}, errors.ErrInternal.New("simulated post-create failure")
		})
		if err != nil {
			t.Fatalf("ApprovePendingActionAtomic 2: %v", err)
		}
		if res2.Action.State != model.PendingActionStateFailedNoEffect {
			t.Fatalf("expected failed_no_effect, got %s", res2.Action.State)
		}
		if len(svc.routes.Load().exact["event.rolled_back"]) != 0 {
			t.Fatalf("CORRUPTED IN-MEMORY STATE: event.rolled_back route leaked despite rolled-back SaveWebhook tx")
		}
	})
}
