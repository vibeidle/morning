package task

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestUpsertDedupKeyConcurrentAndReviveDisabledOnce(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		service, _ := originFixture(t, handle, store)

		const dedup = "followup:ch_1:sess_1"
		const workers = 8
		var wg sync.WaitGroup
		ids := make([]base.TaskID, workers)
		errs := make([]error, workers)
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				at := time.Now().Add(time.Duration(idx+2) * time.Minute)
				row, err := service.Upsert(ctx, auth.LocalAdmin, model.AutomationChanges{
					DedupKey: new(dedup),
					Name:     new(fmt.Sprintf("Follow-up %d", idx)),
					Trigger:  new("once"),
					At:       &at,
					Action:   &model.AutomationAction{Kind: "script", Code: `export default () => ({ ok: true })`},
				})
				ids[idx], errs[idx] = row.ID, err
			}(i)
		}
		wg.Wait()
		var firstID base.TaskID
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d upsert failed: %v", i, errs[i])
			}
			if firstID == "" {
				firstID = ids[i]
			} else if ids[i] != firstID {
				t.Fatalf("concurrent upsert produced distinct IDs: %s vs %s", firstID, ids[i])
			}
		}

		disabled := false
		if _, err := service.Update(ctx, auth.LocalAdmin, firstID, model.AutomationChanges{Enabled: &disabled}); err != nil {
			t.Fatal(err)
		}
		afterDisable, err := store.Automation(ctx, firstID)
		if err != nil || afterDisable.Enabled || !afterDisable.NextRunAt.IsZero() {
			t.Fatalf("expected disabled once rule, got %+v %v", afterDisable, err)
		}

		nextAt := sqltype.NormalizeTime(time.Now().Add(10 * time.Minute))
		revived, err := service.Upsert(ctx, auth.LocalAdmin, model.AutomationChanges{
			DedupKey: new(dedup),
			At:       &nextAt,
		})
		if err != nil {
			t.Fatalf("revive upsert failed: %v", err)
		}
		if revived.ID != firstID || !revived.Enabled || !revived.NextRunAt.Equal(nextAt) {
			t.Fatalf("revived rule mismatch: id=%s enabled=%v nextRunAt=%v want=%v", revived.ID, revived.Enabled, revived.NextRunAt, nextAt)
		}

		explicitOff := false
		paused, err := service.Upsert(ctx, auth.LocalAdmin, model.AutomationChanges{
			DedupKey: new(dedup),
			Enabled:  &explicitOff,
		})
		if err != nil {
			t.Fatalf("pause upsert failed: %v", err)
		}
		if paused.Enabled || !paused.NextRunAt.IsZero() {
			t.Fatalf("explicit enabled=false not honored: %+v", paused)
		}

		all, err := service.List(ctx, auth.LocalAdmin, model.Page{Limit: 100})
		if err != nil || len(all) != 1 {
			t.Fatalf("expected exactly 1 row for dedupKey, got %d (%v)", len(all), err)
		}
	})
}

func TestOnceCapacityFullPreservesNextRunAtAndRetries(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, wfStore, 1, 1, func(err error) { t.Error(err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		service := New(store, activeHistoryAccounts{}, emptyChannels{}, engine, wfStore, &recordingPublisher{}, 60)
		t.Cleanup(service.Close)
		service.SetInstalledFunctions(&fixtureFunctions{})

		at := time.Now().Add(time.Hour)
		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Critical once"),
			Trigger: new("once"),
			At:      &at,
			Action:  testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		dueAt := sqltype.NormalizeTime(time.Now().Add(-time.Second))
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
			t.Fatal(err)
		}

		started := make(chan struct{})
		release := make(chan struct{})
		blockerCfg, err := sqltype.ParseJSON([]byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		blocker, err := engine.ClaimBackground(ctx, func() (execution.Run, error) {
			return execution.Run{ID: base.NewRunID(), MaxParallel: 1, OriginKind: model.RunOriginAPI, Config: blockerCfg}, nil
		}, func(ctx context.Context, _ execution.Run, _ *workflow.Flow) (workflow.Outcome, error) {
			close(started)
			<-release
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-started

		if _, err := service.startAt(ctx, rule.ID, true, time.Now()); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable when capacity is full, got %v", err)
		}
		afterBusy, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !afterBusy.Enabled || !afterBusy.NextRunAt.Equal(dueAt) {
			t.Fatalf("once schedule was lost under capacity exhaustion: enabled=%v nextRunAt=%v want=%v", afterBusy.Enabled, afterBusy.NextRunAt, dueAt)
		}

		close(release)
		if err := engine.Wait(ctx, blocker.ID); err != nil {
			t.Fatal(err)
		}
		run, err := service.startAt(ctx, rule.ID, true, time.Now())
		if err != nil || run.ID == "" {
			t.Fatalf("expected once retry to succeed once capacity freed: run=%+v err=%v", run, err)
		}
		if err := engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		waitRunCallbacks(t, engine, run.ID)
		afterRun, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRun.Enabled || !afterRun.NextRunAt.IsZero() {
			t.Fatalf("once schedule should be consumed after run started: enabled=%v nextRunAt=%v", afterRun.Enabled, afterRun.NextRunAt)
		}
	})
}

func TestOnceConsumeFailureRollsBackRunAndRetriesOnce(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, wfStore, 2, 2, func(err error) { t.Error(err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		var calls atomic.Int32
		service := New(store, activeHistoryAccounts{}, emptyChannels{}, engine, wfStore, &recordingPublisher{}, 60)
		t.Cleanup(service.Close)
		service.SetInstalledFunctions(&callbackInstalled{fn: func(_ context.Context, _ *model.PluginSnapshot, _ *model.InvocationInput) {
			calls.Add(1)
		}})

		at := time.Now().Add(time.Hour)
		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Transactional once"),
			Trigger: new("once"),
			At:      &at,
			Action:  testFunctionAction(),
		})
		if err != nil {
			t.Fatal(err)
		}
		dueAt := sqltype.NormalizeTime(time.Now().Add(-time.Second))
		if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
			t.Fatal(err)
		}

		fault := errors.ErrUnavailable.New("injected once schedule consume failure")
		var injected atomic.Bool
		const hook = "fail_once_schedule_consume"
		if err := handle.Write().Callback().Update().After("gorm:update").Register(hook, func(tx *gorm.DB) {
			if fields, ok := tx.Statement.Dest.(map[string]any); ok && tx.Statement.Table == "automations" {
				if enabled, ok := fields["enabled"].(bool); ok && !enabled && injected.CompareAndSwap(false, true) {
					tx.AddError(fault)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := handle.Write().Callback().Update().Remove(hook); err != nil {
				t.Error(err)
			}
		})

		failedRun, err := service.startAt(ctx, rule.ID, true, time.Now())
		if !errors.Is(err, fault) {
			t.Fatalf("expected injected consume fault, got run=%+v err=%v", failedRun, err)
		}
		if failedRun.ID != "" {
			t.Fatalf("expected no Run ID after rollback, got %q", failedRun.ID)
		}
		if !injected.Load() {
			t.Fatal("expected once consumption fault callback to trigger")
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("expected zero side effects after rollback, got %d calls", got)
		}
		var assignments, runs int64
		if err := handle.Read().WithContext(ctx).Model(&model.RunAssignment{}).Where("automation_id = ?", rule.ID).Count(&assignments).Error; err != nil {
			t.Fatal(err)
		}
		if err := handle.Read().WithContext(ctx).Model(&execution.Run{}).Where("automation_id = ?", string(rule.ID)).Count(&runs).Error; err != nil {
			t.Fatal(err)
		}
		if assignments != 0 || runs != 0 {
			t.Fatalf("expected rollback to leave 0 assignments and 0 runs, got assignments=%d runs=%d", assignments, runs)
		}
		afterFailure, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !afterFailure.Enabled || !afterFailure.NextRunAt.Equal(dueAt) {
			t.Fatalf("expected once schedule preserved for retry: enabled=%v nextRunAt=%v want=%v", afterFailure.Enabled, afterFailure.NextRunAt, dueAt)
		}

		run, err := service.startAt(ctx, rule.ID, true, time.Now())
		if err != nil || run.ID == "" {
			t.Fatalf("expected once retry to succeed, got run=%+v err=%v", run, err)
		}
		if err := engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		waitRunCallbacks(t, engine, run.ID)
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 execution after retry, got %d", got)
		}
		afterRetry, err := store.Automation(ctx, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRetry.Enabled || !afterRetry.NextRunAt.IsZero() || afterRetry.ScheduleError != "" {
			t.Fatalf("expected once schedule consumed after retry: enabled=%v nextRunAt=%v scheduleError=%q", afterRetry.Enabled, afterRetry.NextRunAt, afterRetry.ScheduleError)
		}

		duplicate, err := service.startAt(ctx, rule.ID, true, time.Now())
		if err != nil || duplicate.ID != "" {
			t.Fatalf("expected no duplicate run after consumption, got run=%+v err=%v", duplicate, err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected execution count to remain 1, got %d", got)
		}
	})
}

func TestMessageDebounceCoalescesRapidMessages(t *testing.T) {
	databasetest.Serial("synctest lifecycle kept serial")
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			})
			ctx := t.Context()
			chID := retryChannel(t, store, "debounce-ch")
			var runCount atomic.Int32
			var lastMsgID atomic.Value
			installed := &callbackInstalled{fn: func(_ context.Context, _ *model.PluginSnapshot, in *model.InvocationInput) {
				runCount.Add(1)
				if in.MessageRef != nil {
					lastMsgID.Store(in.MessageRef.MessageID)
				}
			}}
			service, _ := originFixture(t, handle, store)
			service.SetInstalledFunctions(installed)

			rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:            new("Debounced group reply"),
				Trigger:         new("message"),
				DebounceSeconds: new(int64(3)),
				SessionRules:    &[]model.SessionRules{{ChannelID: chID, SessionIDs: []string{"room"}}},
				Action:          testFunctionAction(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
				t.Fatal(err)
			}

			key := messageKey{rule.ID, model.SessionRef{ChannelID: chID, SessionID: "room"}}
			admitMsg := func(id string) {
				msg := model.MessageInput{ID: id, ChannelID: chID, SessionID: "room", SenderID: "alice", Time: time.Now()}
				accepted, err := service.acceptInstalled(ctx, rule, &msg, nil)
				if err != nil {
					t.Fatal(err)
				}
				msg.Installed = &accepted
				ev := model.EventLog{ChannelID: chID, SessionID: "room", Type: model.MessageCreated, MessageID: id, SenderID: "alice", Time: msg.Time}
				if err := store.AppendEvent(ctx, &ev); err != nil {
					t.Fatal(err)
				}
				raw, err := sqltype.EncodeJSON(msg)
				if err != nil {
					t.Fatal(err)
				}
				attempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
				if err := store.AssignEvent(ctx, "tasks", ev.Sequence, []model.EventExecution{{
					Sequence: ev.Sequence, AutomationID: rule.ID, ChannelID: chID, SessionID: "room",
					Type: model.MessageCreated, MessageID: id, Coalesce: "latest", Input: raw, Attempts: attempts, Status: "queued",
				}}); err != nil {
					t.Fatal(err)
				}
				if !service.admit(ctx, key, messageTrigger{sequence: ev.Sequence, coalesce: "latest", message: msg, arrived: msg.Time}) {
					t.Fatalf("failed to admit message %s", id)
				}
			}

			admitMsg("m1")
			synctest.Wait()
			time.Sleep(time.Second)
			synctest.Wait()
			if runCount.Load() != 0 {
				t.Fatalf("ran too early after m1: count=%d", runCount.Load())
			}

			admitMsg("m2")
			synctest.Wait()
			time.Sleep(time.Second)
			synctest.Wait()
			if runCount.Load() != 0 {
				t.Fatalf("ran too early after m2: count=%d", runCount.Load())
			}

			admitMsg("m3")
			synctest.Wait()
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if runCount.Load() != 0 {
				t.Fatalf("ran too early before m3 debounce elapsed: count=%d", runCount.Load())
			}

			time.Sleep(time.Second)
			synctest.Wait()
			service.Close()

			if got := runCount.Load(); got != 1 {
				t.Fatalf("expected 1 debounced execution, got %d", got)
			}
			if got, _ := lastMsgID.Load().(string); got != "m3" {
				t.Fatalf("expected latest message m3, got %q", got)
			}
		})
	})
}

func TestScriptAndAgentActionValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		service, _ := originFixture(t, handle, store)
		service.SetInstalledFunctions(nil)

		if _, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   new("Bad script"),
			Action: &model.AutomationAction{Kind: "script", Code: `export default () => {`},
		}); err == nil {
			t.Fatal("expected syntax error for invalid script code")
		}

		sRow, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   new("Inline TS"),
			Action: &model.AutomationAction{Kind: "script", Code: `export default (input: any) => ({ ok: true, input })`, Input: jsontext.Value(`{"a":1}`)},
		})
		if err != nil {
			t.Fatalf("inline TS script create failed: %v", err)
		}
		if sRow.ID == "" {
			t.Fatal("missing automation ID")
		}

		err = store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories("/scripts/冷场跟进"); err != nil {
				return err
			}
			_, err := w.CreateNode("/scripts/冷场跟进", "document", "# 冷场跟进\n\n```ts\nexport default (input: any) => ({ ok: true })\n```\n")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		pRow, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   new("Path script"),
			Action: &model.AutomationAction{Kind: "script", ScriptPath: "/scripts/冷场跟进"},
		})
		if err != nil {
			t.Fatalf("scriptPath create failed: %v", err)
		}
		cfg, err := service.snapshot(ctx, pRow, time.Now(), nil)
		if err != nil {
			t.Fatalf("scriptPath snapshot failed: %v", err)
		}
		if cfg.ScriptReceiptID == "" || cfg.ScriptSnapshot == nil || cfg.ScriptSnapshot.ScriptPath != "/scripts/冷场跟进" || cfg.ScriptSnapshot.Digest == "" {
			t.Fatalf("unexpected script snapshot: %+v", cfg.ScriptSnapshot)
		}

		skill := model.Skill{ID: base.SkillID("daily-review"), Name: "Daily Review", Content: "Summarize concisely."}
		if err := store.CreateSkill(ctx, &skill); err != nil {
			t.Fatal(err)
		}
		aRow, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name: new("Valid agent"),
			Action: &model.AutomationAction{
				Kind:   "agent",
				Prompt: "/" + string(skill.ID) + "\n\nSummarize today",
			},
		})
		if err != nil {
			t.Fatalf("valid agent create failed: %v", err)
		}
		aCfg, err := service.snapshot(ctx, aRow, time.Now(), nil)
		if err != nil {
			t.Fatalf("agent snapshot failed: %v", err)
		}
		if aCfg.MaxSteps != 32 || aCfg.MaxParallel != 8 || aCfg.Action == nil || aCfg.Action.Kind != "agent" {
			t.Fatalf("unexpected agent RunConfig: %+v", aCfg)
		}
	})
}

type callbackInstalled struct {
	fixtureFunctions
	fn func(context.Context, *model.PluginSnapshot, *model.InvocationInput)
}

func (c *callbackInstalled) RunAccepted(ctx context.Context, snap *model.PluginSnapshot, in *model.InvocationInput) (script.Result, error) {
	if c.fn != nil {
		c.fn(ctx, snap, in)
	}
	return script.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
}
