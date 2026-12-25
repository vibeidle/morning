package task

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	query "github.com/vibeidle/morning/internal/morning/service/execution"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func waitAssignment(t *testing.T, store *db.Store, id base.RunID, status string) model.RunAssignment {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		row, err := store.Assignment(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == status {
			return row
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Run %s = %s (%s), want %s", id, row.Status, row.Reason, status)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestManualSerialAdmission(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fn := blockingFunction()
		service := windowFixture(t, handle, store, emptyChannels{}, fn, nil)
		row, err := service.Create(t.Context(), auth.LocalAdmin, model.AutomationChanges{Name: new("Manual"), Action: testFunctionAction()})
		if err != nil {
			t.Fatal(err)
		}
		first, err := service.Start(t.Context(), auth.LocalAdmin, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		<-fn.reached
		second, err := service.Start(t.Context(), auth.LocalAdmin, row.ID)
		if err != nil || second.Status != "queued" || second.ID == first.ID {
			t.Fatalf("second admission = %s %s, %v", second.ID, second.Status, err)
		}
		queries := query.New(store, service.records, service.engine, nil)
		waiting, err := queries.Runs(t.Context(), execution.RunFilter{AutomationID: string(row.ID), OriginKinds: []string{"api"}, Statuses: []string{"queued"}}, "", database.KeyPageEnd, 1)
		if err != nil || len(waiting) != 1 || waiting[0].ID != second.ID || waiting[0].Title != row.Name {
			t.Fatalf("queued page = %+v, %v", waiting, err)
		}
		earlier, err := queries.Runs(t.Context(), execution.RunFilter{AutomationID: string(row.ID), OriginKinds: []string{"api"}}, "", string(second.ID), 1)
		if err != nil || len(earlier) != 1 || earlier[0].ID != first.ID || earlier[0].Title != row.Name {
			t.Fatalf("previous page = %+v, %v", earlier, err)
		}
		if _, err := service.Update(t.Context(), auth.LocalAdmin, row.ID, model.AutomationChanges{Name: new("Later name")}); err != nil {
			t.Fatal(err)
		}
		close(fn.release)
		waitAssignment(t, store, second.ID, "succeeded")
		finished, err := queries.Run(t.Context(), second.ID)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := finished.Config.Decode[model.RunConfig]()
		if err != nil || cfg.Name != "Manual" || fn.calls.Load() != 2 {
			t.Fatalf("frozen name %s, calls %d, %v", cfg.Name, fn.calls.Load(), err)
		}
	})
}

func TestManualClaimRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		if handle.Backend() == database.SQLite {
			cfg := database.DefaultConfig(database.SQLite)
			cfg.SQLite.Path = filepath.Join(t.TempDir(), "workflow.db")
			separate, err := database.Open(ctx, cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := separate.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := workflowdb.New(separate).Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if err := agentdb.New(separate).Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			handle = separate
		}
		fn := &fixtureFunctions{}
		service := windowFixture(t, handle, store, emptyChannels{}, fn, nil)
		seed := func(name string) (model.Automation, sqltype.JSON) {
			t.Helper()
			rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new(name), Action: testFunctionAction()})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := service.snapshot(ctx, rule, time.Now(), nil)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Origin = startOrigin(ctx, rule, false)
			raw, err := sqltype.EncodeJSON(cfg)
			if err != nil {
				t.Fatal(err)
			}
			return rule, raw
		}
		rule, raw := seed("Interrupted")
		admit := func(lane base.TaskID, config sqltype.JSON) model.RunAssignment {
			t.Helper()
			row, err := store.AdmitRun(ctx, lane, "api", config)
			if err != nil {
				t.Fatal(err)
			}
			return row
		}
		lost := admit(rule.ID, raw)
		waiting := admit(rule.ID, raw)
		claim := func(want model.RunAssignment) {
			t.Helper()
			actual, err := store.ClaimRun(ctx, string(want.AutomationID))
			if err != nil || actual.ID != want.ID {
				t.Fatalf("claim = %s, %v", actual.ID, err)
			}
		}
		claim(lost)
		successRule, successCfg := seed("Already finished")
		success := admit(successRule.ID, successCfg)
		claim(success)
		run := success.Run()
		run.Status = "running"
		run.StartedAt = time.Now()
		if err := service.records.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		receipt := workflowdb.NewContent(run.ID, "json", `{"text":"saved"}`)
		if err := service.records.FinishRun(ctx, run.ID, "succeeded", "", &receipt); err != nil {
			t.Fatal(err)
		}
		if err := store.PruneEvents(ctx, time.Now().Add(8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := ReconcileClaims(ctx, store, service.records); err != nil {
				t.Fatal(err)
			}
			if err := service.dispatchManual(ctx); err != nil {
				t.Fatal(err)
			}
			waitAssignment(t, store, waiting.ID, "succeeded")
		}
		queries := query.New(store, service.records, service.engine, nil)
		unstarted, err := queries.Run(ctx, lost.ID)
		if err != nil || unstarted.Status != "interrupted" || fn.calls.Load() != 1 {
			t.Fatalf("interrupted run %s = %s; function invocations=%d, want only queued Run %s; %v", lost.ID, unstarted.Status, fn.calls.Load(), waiting.ID, err)
		}
		if _, err := service.records.Run(ctx, lost.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing workflow row replayed: %v", err)
		}
		projected := waitAssignment(t, store, success.ID, "succeeded")
		wf, err := queries.Run(ctx, success.ID)
		if err != nil || wf.Status != "succeeded" || wf.ResultContentID != receipt.ID || projected.ResultContentID != receipt.ID {
			t.Fatalf("reconciliation = %v %v %v", projected, wf, err)
		}
		content, err := queries.Content(ctx, wf.ID, receipt.ID)
		if err != nil || content.Data != receipt.Data {
			t.Fatalf("receipt = %v, %v", content, err)
		}
	})
}

func TestManualCancelDisableDelete(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		fn := blockingFunction()
		service := windowFixture(t, handle, store, emptyChannels{}, fn, nil)
		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Manual"), Action: testFunctionAction()})
		if err != nil {
			t.Fatal(err)
		}
		start := func() execution.Run {
			t.Helper()
			run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
			if err != nil {
				t.Fatal(err)
			}
			return run
		}
		active := start()
		<-fn.reached
		cancel, disable := start(), start()
		queries := query.New(store, service.records, service.engine, nil)
		if err := queries.Cancel(ctx, cancel.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Update(ctx, auth.LocalAdmin, rule.ID, model.AutomationChanges{Enabled: new(false)}); err != nil {
			t.Fatal(err)
		}
		later := start()
		if later.Status != "queued" {
			t.Fatal(later.Status)
		}
		if err := service.Delete(ctx, auth.LocalAdmin, rule.ID); err != nil {
			t.Fatal(err)
		}
		close(fn.release)
		waitAssignment(t, store, active.ID, "succeeded")
		for id, reason := range map[base.RunID]string{cancel.ID: "Canceled by the user", disable.ID: "Automation disabled", later.ID: "Automation deleted"} {
			row, err := queries.Run(ctx, id)
			if err != nil || row.Status != "canceled" || row.Error != reason || fn.calls.Load() != 1 {
				t.Fatalf("Run %s = %s (%s), executions %d: %v", id, row.Status, row.Error, fn.calls.Load(), err)
			}
			if err := queries.Delete(ctx, id); err != nil {
				t.Fatal(err)
			}
			if _, err := queries.Run(ctx, id); !errors.Is(err, errors.ErrNotFound) {
				t.Fatal(err)
			}
		}
	})
}
