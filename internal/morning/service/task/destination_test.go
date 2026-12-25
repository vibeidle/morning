package task

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	query "github.com/vibeidle/morning/internal/morning/service/execution"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func interruptWorkflowWrite(t *testing.T, handle *database.Handle) func() {
	t.Helper()
	callbacks := handle.Write().Callback().Create()
	if err := callbacks.Before("gorm:create").Register("fixture:workflow_write", func(tx *gorm.DB) {
		if tx.Statement.Table == "runs" {
			tx.AddError(errors.New("workflow write interrupted"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := callbacks.Remove("fixture:workflow_write"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClaimedMessageAndOnceNeverRedispatch(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"message", "once"} {
		t.Run(kind, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				f := newPluginFixture(t, store, handle)
				ctx := f.ctx
				fn := f.bundle.Manifest.Tools["check"]
				fn.InputSchema = jsontext.Value(`{"type":"object","properties":{"area":{"type":"string"}}}`)
				f.bundle.Manifest.Tools["check"] = fn
				f.install(t)
				var owner base.RunID
				if kind == "once" {
					at := time.Now().Add(time.Hour)
					rule, err := f.s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
						Name:    new("Once report"),
						Trigger: new("once"),
						At:      &at,
						Action:  &model.AutomationAction{Kind: "tool", Tool: "local-followup.check", Input: jsontext.Value(`{"area":"once"}`)},
					})
					if err != nil {
						t.Fatal(err)
					}
					dueAt := time.Now().Add(-time.Second)
					if err := store.UpdateAutomation(ctx, rule.ID, map[string]any{"next_run_at": dueAt}); err != nil {
						t.Fatal(err)
					}
					restore := interruptWorkflowWrite(t, handle)
					run, err := f.s.startAt(ctx, rule.ID, true, time.Now())
					restore()
					if err == nil || run.ID == "" {
						t.Fatal(run, err)
					}
					owner = run.ID
					if retried, err := f.s.startAt(ctx, rule.ID, true, time.Now()); err != nil || retried.ID != "" {
						t.Fatalf("re-dispatched consumed once: %v %v", retried, err)
					}
				} else {
					session := model.SessionRef{ChannelID: f.channel, SessionID: "room"}
					rule, err := f.s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Message report"), Trigger: new("message"), SessionRules: &[]model.SessionRules{{ChannelID: f.channel, SessionIDs: []string{"room"}}}, Action: &model.AutomationAction{Kind: "tool", Tool: "local-followup.check", Input: jsontext.Value(`{"area":"message"}`)}})
					if err != nil {
						t.Fatal(err)
					}
					if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
						t.Fatal(err)
					}
					var trigger messageTrigger
					for _, id := range []string{"first", "last"} {
						msg := model.MessageInput{ID: id, SessionID: session.SessionID, ChannelID: f.channel, Time: time.Now()}
						accepted, err := f.s.acceptInstalled(ctx, rule, &msg, nil)
						if err != nil {
							t.Fatal(err)
						}
						msg.Installed = &accepted
						record := model.EventLog{ChannelID: f.channel, SessionID: session.SessionID, MessageID: id, Time: msg.Time}
						if err = store.AppendEvent(ctx, &record); err != nil {
							t.Fatal(err)
						}
						raw, err := sqltype.EncodeJSON(msg)
						if err != nil {
							t.Fatal(err)
						}
						attempts, err := sqltype.EncodeJSON([]model.EventAttempt{})
						if err != nil {
							t.Fatal(err)
						}
						err = store.AssignEvent(ctx, "tasks", record.Sequence, []model.EventExecution{{Sequence: record.Sequence, AutomationID: rule.ID, ChannelID: f.channel, SessionID: msg.SessionID, MessageID: id, Coalesce: "latest", Input: raw, Attempts: attempts, Status: "queued"}})
						if err != nil {
							t.Fatal(err)
						}
						trigger = messageTrigger{message: msg, sequence: record.Sequence, arrived: msg.Time}
					}
					action, err := actionValue(rule)
					if err != nil {
						t.Fatal(err)
					}
					var slot messageSlot
					restore := interruptWorkflowWrite(t, handle)
					_, err = f.s.startTriggerRun(ctx, messageKey{rule.ID, session}, &slot, rule, action, &trigger)
					restore()
					if err == nil || slot.runID == "" {
						t.Fatal(slot.runID, err)
					}
					owner = slot.runID
					if _, err := store.RecoverEventExecutions(ctx); err != nil {
						t.Fatal(err)
					}
					pending, err := store.PendingEventExecutions(ctx)
					if err != nil || len(pending) != 0 {
						t.Fatalf("re-dispatchable message after recovery: %v %v", pending, err)
					}
					refs, err := store.ListEventAdmissions(ctx, f.channel, model.Page{Limit: 10})
					if err != nil || len(refs) != 2 || refs[0].MessageID != "first" || refs[1].MessageID != "last" {
						t.Fatalf("admitted references: %+v %v", refs, err)
					}
					for _, ref := range refs {
						records, err := store.EventExecutionResults(ctx, f.channel, ref.Sequence)
						if err != nil || len(records) != 1 || records[0].AutomationID != rule.ID || records[0].MessageID != ref.MessageID {
							t.Fatalf("outcome for %s at %d: %+v %v", ref.MessageID, ref.Sequence, records, err)
						}
						row := records[0]
						if row.MessageID == "first" && row.Status != "coalesced" {
							t.Fatal(row.Status)
						}
						if row.MessageID == "last" {
							attempts, err := row.Attempts.Decode[[]model.EventAttempt]()
							if err != nil || row.Status != "interrupted" || len(attempts) != 1 || attempts[0].RunID != owner {
								t.Fatal(row.Status, attempts, err)
							}
						}
					}
				}
				restarted := db.New(handle)
				if err := ReconcileClaims(ctx, restarted, f.s.records); err != nil {
					t.Fatal(err)
				}
				run, err := query.New(restarted, f.s.records, f.s.engine, nil).Run(ctx, owner)
				if err != nil || run.Status != "interrupted" {
					t.Fatal(run, err)
				}
				cfg, err := run.Config.Decode[model.RunConfig]()
				if err != nil || cfg.Plugin == nil || cfg.Plugin.Name != "local-followup.check" {
					t.Fatal(cfg.Plugin, err)
				}
			})
		})
	}
}

func TestImmediateAssignmentRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, business *database.Handle) {
		workflow := business
		if business.Backend() == database.SQLite {
			cfg := database.DefaultConfig(database.SQLite)
			cfg.SQLite.Path = filepath.Join(t.TempDir(), "workflow.db")
			var err error
			workflow, err = database.Open(t.Context(), cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := workflow.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := workflowdb.New(workflow).Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		service, packages, ctx := installedFixture(t, workflow, store, windowSource{}, pauseEntry(func(context.Context) (string, error) { t.Error("faulted work executed"); return `{}`, nil }))
		bundle := installedBundle(`export default () => morning.call('text.pause_read',{})`, "none")
		fn := bundle.Manifest.Tools["add"]
		fn.InputSchema = jsontext.Value(`{"type":"object","required":["area"],"properties":{"area":{"type":"string"}}}`)
		bundle.Manifest.Tools["add"] = fn
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		row, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Report"), Trigger: new("event"), Events: &[]string{"fixture.changed"}, Action: &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{"area":"sales.v2"}`)}})
		if err != nil {
			t.Fatal(err)
		}
		observe := func(owners int) {
			t.Helper()
			var runs int
			if err := dbtest.ReadConnection(t, business).QueryRowContext(ctx, `SELECT COUNT(*) FROM run_assignments`).Scan(&runs); err != nil || runs != owners {
				t.Fatalf("claimed Runs = %d; want %d: %v", runs, owners, err)
			}
		}
		observe(0)
		failAt := func(handle *database.Handle, table string) {
			t.Helper()
			fault := errors.New("injected " + table + " insert failure")
			callbacks := handle.Write().Callback().Create()
			position := callbacks.Before("gorm:create")
			if table == "run_assignments" {
				position = callbacks.After("gorm:create")
			}
			if err := position.Register("fixture:destination", func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					tx.AddError(fault)
				}
			}); err != nil {
				t.Fatal(err)
			}
			_, err := service.startAt(ctx, row.ID, false, time.Now())
			if remove := callbacks.Remove("fixture:destination"); remove != nil {
				t.Fatal(remove)
			}
			if !errors.Is(err, fault) {
				t.Fatalf("fault %s: %v", table, err)
			}
		}
		failAt(business, "run_assignments")
		observe(0)
		failAt(workflow, "runs")
		observe(1)
		restarted := db.New(business)
		claims, err := restarted.ClaimedRuns(ctx)
		if err != nil || len(claims) != 1 {
			t.Fatalf("claimed owners: %+v %v", claims, err)
		}
		if err := ReconcileClaims(ctx, restarted, service.records); err != nil {
			t.Fatal(err)
		}
		if err := service.dispatchManual(ctx); err != nil {
			t.Fatal(err)
		}
		run, err := query.New(restarted, service.records, service.engine, nil).Run(ctx, claims[0].ID)
		if err != nil || run.Status != "interrupted" {
			t.Fatal(run.Status, err)
		}
		cfg, err := run.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Plugin == nil || cfg.Plugin.Name != "local-todo.add" {
			t.Fatalf("interrupted Run lost its function: %+v", cfg.Plugin)
		}
		observe(1)
	})
}
