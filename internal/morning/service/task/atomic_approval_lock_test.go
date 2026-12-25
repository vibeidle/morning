package task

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
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type gkAccounts struct{}

func (gkAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if subject == auth.LocalAdmin {
		return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
	}
	return nil, errors.ErrPermissionDenied
}

type gkResources struct{ reg *agenttool.Registry }

func (r gkResources) Tools(context.Context, model.Page) ([]model.ToolResource, error) {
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

func (r gkResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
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

// gkOpenProdSQLite opens SQLite with the production pool topology: single writer + 4-connection reader pool (internal/morning/morning.go).
func gkOpenProdSQLite(t *testing.T) (*db.Store, *database.Handle) {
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

func gkEnqueueAutomationSave(t *testing.T, cat *morningtool.Catalog, rawArgs string) base.PendingActionID {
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
	out, err := cat.Call(bgCtx, "automation.save", "", jsontext.Value(rawArgs))
	if err != nil {
		t.Fatalf("enqueue automation.save: %v", err)
	}
	var enq struct {
		ActionID base.PendingActionID `json:"action_id"`
	}
	if err := json.Unmarshal([]byte(out), &enq); err != nil || enq.ActionID == "" {
		t.Fatalf("unexpected enqueue output %s", out)
	}
	return enq.ActionID
}

func runTaskAtomicApprovalLockOrderScenario(t *testing.T, store *db.Store, h *database.Handle) {
	t.Helper()
	svc := New(store, gkAccounts{}, nil, nil, nil, nil, 0)
	reg, err := agenttool.NewRegistry(morningtool.AutomationEntries(gkAccounts{}, svc, nil))
	if err != nil {
		t.Fatal(err)
	}
	cat := morningtool.NewCatalog(gkAccounts{}, gkResources{reg: reg}, reg, nil)
	pa := pendingaction.New(store, gkAccounts{}, cat, nil)
	cat.SetPendingActionEnqueuer(pa)

	id1 := gkEnqueueAutomationSave(t, cat, `{"op":"create","name":"one","action":{"kind":"agent","prompt":"hi"}}`)
	got, err := pa.Decide(t.Context(), auth.LocalAdmin, id1, model.PendingActionDecisionInput{
		Decision:  model.PendingActionDecisionApprove,
		RequestID: "r1",
	})
	if err != nil || got.State != model.PendingActionStateSucceeded {
		t.Fatalf("uncontended approve: state=%q err=%v", got.State, err)
	}

	id2 := gkEnqueueAutomationSave(t, cat, `{"op":"create","name":"two","action":{"kind":"agent","prompt":"hi"}}`)
	svc.mu.Lock()
	done := make(chan struct {
		row model.PendingAction
		err error
	}, 1)
	go func() {
		row, decErr := pa.Decide(context.Background(), auth.LocalAdmin, id2, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "r2",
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
	werr := store.SettleAssignment(wctx, base.NewRunID(), "succeeded", "", time.Now(), "", true)
	cancel()
	svc.mu.Unlock()

	res := <-done
	if werr != nil && (errors.Is(werr, context.DeadlineExceeded) || strings.Contains(werr.Error(), "deadline")) {
		t.Fatalf("DEADLOCK: write under task s.mu blocked on DB writer held by atomic approval tx waiting for s.mu (err=%v)", werr)
	}
	if werr != nil && !errors.Is(werr, errors.ErrNotFound) {
		t.Fatalf("unexpected SettleAssignment error under task s.mu: %v", werr)
	}
	if res.err != nil || res.row.State != model.PendingActionStateSucceeded {
		t.Fatalf("contended approve: state=%q err=%v", res.row.State, res.err)
	}
}

func TestGatekeeperAtomicApprovalVsTaskMutexDeadlock(t *testing.T) {
	t.Run("sqlite_production_pool", func(t *testing.T) {
		store, h := gkOpenProdSQLite(t)
		runTaskAtomicApprovalLockOrderScenario(t, store, h)
	})
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		runTaskAtomicApprovalLockOrderScenario(t, store, h)
	})
}

func TestAtomicApprovalTaskRollbackConsistency(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		svc := New(store, gkAccounts{}, nil, nil, nil, nil, 0)
		reg, err := agenttool.NewRegistry(morningtool.AutomationEntries(gkAccounts{}, svc, nil))
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(gkAccounts{}, gkResources{reg: reg}, reg, nil)
		pa := pendingaction.New(store, gkAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(pa)

		first, err := svc.Create(t.Context(), auth.LocalAdmin, model.AutomationChanges{
			Name:     new("existing"),
			DedupKey: new("dup-1"),
			Action:   &model.AutomationAction{Kind: "agent", Prompt: "hello"},
		})
		if err != nil {
			t.Fatalf("seed rule: %v", err)
		}

		actionID := gkEnqueueAutomationSave(t, cat, `{"op":"create","name":"conflicting","dedupKey":"dup-1","action":{"kind":"agent","prompt":"hi"}}`)
		decided, err := pa.Decide(t.Context(), auth.LocalAdmin, actionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "req-rollback-1",
		})
		if err != nil {
			t.Fatalf("Decide returned error instead of failed_no_effect: %v", err)
		}
		if decided.State != model.PendingActionStateFailedNoEffect {
			t.Fatalf("expected state=%s on sub-tx rollback, got %s", model.PendingActionStateFailedNoEffect, decided.State)
		}

		rows, err := svc.List(t.Context(), auth.LocalAdmin, model.Page{Limit: 20})
		if err != nil {
			t.Fatalf("list automations: %v", err)
		}
		if len(rows) != 1 || rows[0].ID != first.ID || rows[0].Name != "existing" {
			t.Fatalf("unexpected automations after rolled-back atomic approval: %+v", rows)
		}

		updated, err := svc.Update(t.Context(), auth.LocalAdmin, first.ID, model.AutomationChanges{Name: new("still-healthy")})
		if err != nil || updated.Name != "still-healthy" {
			t.Fatalf("subsequent Update after rollback failed: row=%+v err=%v", updated, err)
		}
	})
}
