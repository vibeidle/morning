package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestAdmissionOnlyWakes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		records := workflowdb.New(h)
		if err := records.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			message := req.Messages[len(req.Messages)-1]
			if message.Role != llm.RoleTool {
				fields := strings.Fields(message.Text())
				if len(fields) < 2 || fields[0] != "Run" {
					t.Errorf("unexpected wake %q", message.Text())
					return llm.Response{}, errors.ErrInvalidArgument
				}
				return toolCallsResponse(catalogCall("inspect", "run.list", jsontext.Value(`{"runID":"`+fields[1]+`"}`))), nil
			}
			var value struct {
				Status, Error string
				Result        jsontext.Value
			}
			if err := json.Unmarshal([]byte(message.Text()), &value, json.MatchCaseInsensitiveNames(true)); err != nil || len(value.Result) > 0 {
				t.Errorf("run.list %q: %v", message.Text(), err)
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, value.Status+": "+value.Error)}, nil
		})
		runs := execution.New(store, records, nil, f.agents)
		if err := f.service.tools.Register(morningtool.AutomationEntries(f.service.accounts, nil, runs)...); err != nil {
			t.Fatal(err)
		}
		f.service.runs = runs
		f.service.settings = turnSettings{`{"maxSteps":3}`}
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
		config, err := sqltype.EncodeJSON(model.RunConfig{Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		lane := base.NewTaskID()
		empty, err := sqltype.ParseJSON([]byte(`[]`))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAutomation(ctx, &model.Automation{ID: lane, Name: "manual", Trigger: "manual", SessionRules: empty, MessageFilters: empty}); err != nil {
			t.Fatal(err)
		}
		evicted, err := store.AdmitRun(ctx, lane, origin.Kind, config)
		if err != nil {
			t.Fatal(err)
		}
		canceled, err := store.AdmitRun(ctx, lane, origin.Kind, config)
		if err != nil {
			t.Fatal(err)
		}
		for range db.EventQueueLimit - 1 {
			if _, err := store.AdmitRun(ctx, lane, model.RunOriginAPI, config); err != nil {
				t.Fatal(err)
			}
		}
		if ok, err := store.CancelQueuedRun(ctx, canceled.ID); err != nil || !ok {
			t.Fatal(ok, err)
		}
		for index, tc := range []struct {
			id     base.RunID
			answer string
		}{{evicted.ID, "evicted: queue full"}, {canceled.ID, "canceled: Canceled by the user"}} {
			if _, err := records.Run(ctx, tc.id); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("unexpected workflow row: %v", err)
			}
			for range 2 {
				if err := f.service.receiveRunFinished(ctx, runFinished(t, tc.id, "succeeded", origin)); err != nil {
					t.Fatal(err)
				}
			}
			rows := settled(t, f, 2*(index+1))
			if rows[len(rows)-1].Content != tc.answer || !strings.Contains(rows[len(rows)-2].Content, string(tc.id)) {
				t.Fatalf("got %+v, want %s", rows, tc.answer)
			}
		}
		if err := f.service.reconcileRunWakes(ctx); err != nil || len(f.messages(t)) != 4 {
			t.Fatal("duplicate terminal wake", err)
		}
	})
}

func TestIdleWakePublicWriteRecovery(t *testing.T) {
	t.Parallel()
	for _, sender := range []string{"system", "assistant", "agent_acceptance"} {
		for _, recovery := range []string{"rescan", "restart"} {
			t.Run(sender+"/"+recovery, func(t *testing.T) {
				dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
					ctx := t.Context()
					id := base.NewRunID()
					var reads atomic.Int32
					generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
						message := req.Messages[len(req.Messages)-1]
						if message.Role != llm.RoleTool {
							reads.Add(1)
							return toolCallsResponse(catalogCall("inspect", "run.list", jsontext.Value(`{"runID":"`+string(id)+`"}`))), nil
						}
						var result struct {
							Error string `json:"error"`
						}
						if err := json.Unmarshal([]byte(message.Text()), &result); err != nil {
							t.Error(err)
						}
						return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, result.Error)}, nil
					})
					fixture := newTurnFixture(t, store, handle, generate)
					records := workflowdb.New(handle)
					if err := records.Migrate(ctx); err != nil {
						t.Fatal(err)
					}
					runs := execution.New(store, records, nil, fixture.agents)
					if err := fixture.service.tools.Register(morningtool.AutomationEntries(fixture.service.accounts, nil, runs)...); err != nil {
						t.Fatal(err)
					}
					fixture.service.resources = restartResources{turnResources: turnResources{fixture.service.tools}}
					fixture.service.settings = turnSettings{`{"maxSteps":3}`}
					fixture.service.runs = runs
					origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: fixture.subject, SessionID: fixture.ref.SessionID}
					config, err := sqltype.EncodeJSON(model.RunConfig{Origin: origin})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := store.AdmitAssignment(ctx, model.RunAssignment{ID: id, Lane: string(id), Config: config, OriginKind: origin.Kind}, nil); err != nil {
						t.Fatal(err)
					}
					if ok, err := store.CancelQueuedRun(ctx, id); err != nil || !ok {
						t.Fatal(ok, err)
					}
					fault := errors.ErrUnavailable.New("public Chat write failed")
					writes, operation := handle.Write().Callback().Create(), "gorm:create"
					if sender == "agent_acceptance" {
						writes, operation = handle.Write().Callback().Update(), "gorm:update"
					}
					if err := writes.Before(operation).Register("test:idle_wake_write", func(tx *gorm.DB) {
						if row, ok := tx.Statement.Dest.(*model.ChatMessage); ok && row.SenderID == sender {
							tx.AddError(fault)
						}
						if fields, ok := tx.Statement.Dest.(map[string]any); ok && sender == "agent_acceptance" && fields["status"] == "running" && fields["execution"] != nil {
							tx.AddError(fault)
						}
					}); err != nil {
						t.Fatal(err)
					}
					if err := fixture.service.reconcileRunWakes(ctx); !errors.Is(err, fault) {
						t.Fatalf("missed projection fault: %v", err)
					}
					if err := writes.Remove("test:idle_wake_write"); err != nil {
						t.Fatal(err)
					}
					session, err := fixture.service.questionSession(ctx, fixture.ref)
					if err != nil {
						t.Fatal(err)
					}
					if accepted, err := fixture.agents.Store().HasHostInput(ctx, session, "msg_"+strings.TrimPrefix(string(id), "run_")); err != nil || accepted {
						t.Fatalf("failed handoff counts as accepted: %v, %v", accepted, err)
					}
					if messages, _, err := fixture.agents.Store().Messages(ctx, session); err != nil || len(messages) != 0 {
						t.Fatalf("failed handoff in model context: %v, %v", messages, err)
					}
					if delivery, err := store.ChatRunDelivery(ctx, origin.SessionID, id); err != nil || delivery.Status != "pending" || reads.Load() != 0 {
						t.Fatalf("after write failure: delivery=%s reads=%d err=%v", delivery.Status, reads.Load(), err)
					}
					restart := func() {
						rebuilt := rebuildChat(t, fixture, handle, fixture.service.accounts, fixture.service.resources, generate)
						rebuilt.runs = runs
						if err := rebuilt.RecoverTurns(ctx); err != nil {
							t.Fatal(err)
						}
					}
					if recovery == "restart" {
						restart()
					}
					for attempt := range 2 {
						if attempt == 1 {
							restart()
						}
						if err := fixture.service.reconcileRunWakes(ctx); err != nil {
							t.Fatal(err)
						}
						if active := fixture.service.activeTurn(fixture.ref); active != nil {
							if err := fixture.agents.Wait(ctx, active.handle); err != nil {
								t.Fatal(err)
							}
						}
						delivery, err := store.ChatRunDelivery(ctx, origin.SessionID, id)
						if err != nil {
							t.Fatal(err)
						}
						rows := fixture.messages(t)
						if delivery.Status != "accepted" || reads.Load() != 1 || len(rows) != 2 || rows[0].ID != "msg_"+strings.TrimPrefix(string(id), "run_") || rows[0].SenderID != "system" || rows[1].ReplyTo != rows[0].ID || rows[1].Status != model.MessageStatusSucceeded || rows[1].Content != "Canceled by the user" {
							t.Fatalf("attempt %d: delivery=%s messages=%d run.list calls=%d; want one notification and the stored cancel reason", attempt, delivery.Status, len(rows), reads.Load())
						}
					}
				})
			})
		}
	}
}

func TestIdleWakeRestartDuringUserTurn(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"before_scan", "active_steer", "system_already_visible", "active_after_projected"} {
		t.Run(boundary, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				ctx := t.Context()
				id := base.NewRunID()
				entered := make(chan struct{})
				fixture := newTurnFixture(t, store, handle, func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					for _, message := range request.Messages {
						if strings.Contains(message.Text(), string(id)) {
							t.Error("pending wake entered the ordinary user request")
						}
					}
					close(entered)
					<-ctx.Done()
					return llm.Response{}, ctx.Err()
				})
				records := workflowdb.New(handle)
				if err := records.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				runs := execution.New(store, records, nil, fixture.agents)
				if err := fixture.service.tools.Register(morningtool.AutomationEntries(fixture.service.accounts, nil, runs)...); err != nil {
					t.Fatal(err)
				}
				fixture.service.resources = restartResources{turnResources: turnResources{fixture.service.tools}}
				fixture.service.settings = turnSettings{`{"maxSteps":3}`}
				fixture.service.runs = runs
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: fixture.subject, SessionID: fixture.ref.SessionID}
				config, err := sqltype.EncodeJSON(model.RunConfig{Origin: origin})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.AdmitAssignment(ctx, model.RunAssignment{ID: id, Lane: string(id), OriginKind: origin.Kind, Config: config}, nil); err != nil {
					t.Fatal(err)
				}
				if ok, err := store.CancelQueuedRun(ctx, id); err != nil || !ok {
					t.Fatal(ok, err)
				}
				fault := errors.ErrUnavailable.New("public Chat write failed")
				sender := "system"
				if boundary == "system_already_visible" {
					sender = "assistant"
				}
				writes, operation := handle.Write().Callback().Create(), "gorm:create"
				if boundary == "active_after_projected" {
					writes, operation = handle.Write().Callback().Update(), "gorm:update"
				}
				if err := writes.Before(operation).Register("test:interleaved_wake", func(tx *gorm.DB) {
					if fields, ok := tx.Statement.Dest.(map[string]any); ok && boundary == "active_after_projected" && fields["status"] == "running" && fields["execution"] != nil {
						tx.AddError(fault)
					}
					if row, ok := tx.Statement.Dest.(*model.ChatMessage); ok && row.SenderID == sender {
						tx.AddError(fault)
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := fixture.service.reconcileRunWakes(ctx); !errors.Is(err, fault) {
					t.Fatal(err)
				}
				if err := writes.Remove("test:interleaved_wake"); err != nil {
					t.Fatal(err)
				}
				var projectedID string
				if boundary == "active_after_projected" {
					rows := fixture.messages(t)
					if len(rows) != 2 || rows[1].ReplyTo != rows[0].ID {
						t.Fatalf("want notice and first reply before acceptance, got %+v", rows)
					}
					projectedID = rows[1].ID
				}
				const question = "What time is it?"
				user := fixture.send(t, question)
				<-entered
				if boundary == "active_steer" || boundary == "active_after_projected" {
					if err := fixture.service.reconcileRunWakes(ctx); err != nil {
						t.Fatal(err)
					}
				}
				delivery, err := store.ChatRunDelivery(ctx, origin.SessionID, id)
				if err != nil || delivery.Status != "pending" {
					t.Fatal(delivery, err)
				}
				started := make(chan struct{})
				var reads atomic.Int32
				generate := compactionModel(func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					select {
					case <-started:
					case <-ctx.Done():
						return llm.Response{}, ctx.Err()
					}
					last := request.Messages[len(request.Messages)-1]
					answer := "It is noon."
					switch {
					case last.Role == llm.RoleTool:
						var result struct {
							Error string `json:"error"`
						}
						if err := json.Unmarshal([]byte(last.Text()), &result); err != nil {
							t.Error(err)
						}
						answer = result.Error
					case strings.Contains(last.Text(), string(id)):
						reads.Add(1)
						return toolCallsResponse(catalogCall("inspect", "run.list", jsontext.Value(`{"runID":"`+string(id)+`"}`))), nil
					case !strings.HasPrefix(last.Text(), question):
						t.Errorf("unexpected model input %q", last.Text())
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, answer)}, nil
				})
				rebuilt := rebuildChat(t, fixture, handle, fixture.service.accounts, fixture.service.resources, generate)
				rebuilt.runs = runs
				wakeID := "msg_" + strings.TrimPrefix(string(id), "run_")
				entries, err := fixture.agents.Store().RunningCheckpoints(ctx, user.AgentSessionID)
				if err != nil || len(entries) != 1 || entries[0].ID != user.InputEntryID {
					t.Fatalf("want only user checkpoint, got %v: %v", entries, err)
				}
				err = rebuilt.RecoverTurns(ctx)
				close(started)
				if err != nil {
					t.Fatalf("startup with user turn and pending wake: %v", err)
				}
				fixture.wait(t, user)
				for range 2 {
					if err := rebuilt.reconcileRunWakes(ctx); err != nil {
						t.Fatal(err)
					}
					if active := rebuilt.activeTurn(fixture.ref); active != nil {
						if err := fixture.agents.Wait(ctx, active.handle); err != nil {
							t.Fatal(err)
						}
					}
				}
				rows := fixture.messages(t)
				replies := map[string]string{}
				var notices int
				for _, row := range rows {
					if projectedID != "" && row.ReplyTo == wakeID && row.ID != projectedID {
						t.Errorf("wake answer ID = %s, want the original %s", row.ID, projectedID)
					}
					if row.ID == wakeID && row.SenderID == "system" {
						notices++
					}
					if row.SenderID == "assistant" && row.Status == model.MessageStatusSucceeded {
						replies[row.ReplyTo] = row.Content
					}
				}
				if len(rows) != 4 || notices != 1 || reads.Load() != 1 || replies[wakeID] != "Canceled by the user" || replies[user.InputMessageID] != "It is noon." {
					t.Fatalf("messages=%d notices=%d run.list=%d replies=%v", len(rows), notices, reads.Load(), replies)
				}
			})
		})
	}
}

func TestHeldPartialWakeLostAcknowledgment(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"chat_saved", "agent_accepted"} {
		t.Run(boundary, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				ctx := t.Context()
				var calls, writes atomic.Int32
				requests := make(chan llm.Request, 4)
				id := base.NewRunID()
				generate := compactionModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					requests <- req
					switch calls.Add(1) {
					case 1:
						return toolCallsResponse(llm.ToolCall{ID: "handoff-ask", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
					case 2:
						return toolCallsResponse(catalogCall("read", "run.list", jsontext.Value(`{"runID":"`+string(id)+`"}`))), nil
					}
					material := req.Messages[len(req.Messages)-1].Text()
					if !strings.Contains(material, "two records saved") || !strings.Contains(material, "third source offline") {
						t.Errorf("missing partial result %q", material)
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Two records saved. Third source offline.")}, nil
				})
				f := newTurnFixture(t, store, h, generate)
				setupQuestion(t, f, &writes)
				records := workflowdb.New(h)
				if err := records.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				runs := execution.New(store, records, nil, f.agents)
				if err := f.service.tools.Register(morningtool.AutomationEntries(f.service.accounts, nil, runs)...); err != nil {
					t.Fatal(err)
				}
				f.service.settings = turnSettings{`{"maxSteps":5}`}
				question := f.send(t, "ask a question")
				f.wait(t, question)
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
				run := finishedRun(t, id, "running", origin)
				admittedRuns(t, store, run)
				if _, err := store.ClaimRun(ctx, string(id)); err != nil {
					t.Fatal(err)
				}
				if err := records.CreateRun(ctx, run); err != nil {
					t.Fatal(err)
				}
				output := workflowdb.NewContent(id, "json", `{"committed":"two records saved","limitation":"third source offline"}`)
				if err := records.FinishRun(ctx, id, "partial", "", &output); err != nil {
					t.Fatal(err)
				}
				if err := store.SettleAssignment(ctx, id, "partial", "", output.CreatedAt, output.ID, true); err != nil {
					t.Fatal(err)
				}
				f.service.runs = runs
				fault := errors.ErrUnavailable.New("lost Chat delivery acknowledgment")
				updates := h.Write().Callback().Update()
				name, table := "gorm:update", "chat_run_deliveries"
				if boundary == "chat_saved" {
					updates, name, table = h.Write().Callback().Create(), "gorm:create", "agent_session_entries"
				}
				if err := updates.Before(name).Register("test:lose_ack", func(tx *gorm.DB) {
					if tx.Statement.Table == table {
						tx.AddError(fault)
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := f.service.reconcileRunWakes(ctx); !errors.Is(err, fault) {
					t.Fatalf("missed acknowledgment fault: %v", err)
				}
				if err := updates.Remove("test:lose_ack"); err != nil {
					t.Fatal(err)
				}
				restarted := rebuildChat(t, f, h, f.service.accounts, f.service.resources, generate)
				restarted.runs = runs
				if err := restarted.RecoverTurns(ctx); err != nil {
					t.Fatal(err)
				}
				if err := restarted.reconcileRunWakes(ctx); err != nil {
					t.Fatal(err)
				}
				qs, err := restarted.Questions(ctx, f.subject, f.ref.SessionID)
				if err != nil || len(qs) != 1 || qs[0].Status != "pending" || len(qs[0].Answers) != 0 || calls.Load() != 1 {
					t.Fatalf("question after redelivery: %+v calls=%d, %v", qs, calls.Load(), err)
				}
				assertPendingWakeResume(t, f, question, id, requests)
				rows := f.messages(t)
				if rows[len(rows)-1].Content != "Two records saved. Third source offline." {
					t.Fatalf("answer: %+v", rows)
				}
				notices := 0
				for _, row := range rows {
					if row.SenderID == "system" {
						notices++
					}
				}
				if notices != 1 {
					t.Fatalf("got %d system inputs, want one", notices)
				}
				noticeID := "msg_" + strings.TrimPrefix(string(id), "run_")
				linked, err := store.FirstChatReply(ctx, f.ref.SessionID, noticeID)
				if err != nil || linked.Status != "succeeded" || linked.Content != "Two records saved. Third source offline." {
					t.Fatalf("held notice reply=%q status=%s err=%v", linked.Content, linked.Status, err)
				}
			})
		})
	}
}

func TestUndeliverableChatWake(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"removed", "revoked"} {
		t.Run(reason, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				f := newTurnFixture(t, store, h, nil)
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
				run := finishedRun(t, base.NewRunID(), "canceled", origin)
				f.service.runs = admittedRuns(t, store, run)
				if reason == "revoked" {
					f.service.accounts = &compactionAccounts{}
				} else if err := h.Write().Where("id = ?", f.ref.SessionID).Delete(&model.ChatSession{}).Error; err != nil {
					t.Fatal(err)
				}
				if err := f.service.deliverFinishedRun(t.Context(), run.ID); err != nil {
					t.Fatal(err)
				}
				receipt, err := store.ChatRunDelivery(t.Context(), origin.SessionID, run.ID)
				if err != nil || receipt.Status != "undeliverable" {
					t.Fatal(receipt, err)
				}
				var count int64
				if err := h.Read().Model(&model.ChatMessage{}).Count(&count).Error; err != nil || count != 0 {
					t.Fatal(count, err)
				}
			})
		})
	}
}

func TestUndeliverableWakeAfterPublicWriteFailure(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"removed", "revoked", "regranted"} {
		t.Run(reason, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				var calls atomic.Int32
				generate := compactionModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
					calls.Add(1)
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "unexpected reply")}, nil
				})
				f := newTurnFixture(t, store, h, generate)
				f.service.resources = restartResources{turnResources: turnResources{f.service.tools}}
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
				run := finishedRun(t, base.NewRunID(), "canceled", origin)
				records := workflowdb.New(h)
				if err := records.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := store.AdmitAssignment(t.Context(), model.RunAssignment{ID: run.ID, Lane: string(run.ID), OriginKind: origin.Kind, Config: run.Config}, nil); err != nil {
					t.Fatal(err)
				}
				if ok, err := store.CancelQueuedRun(t.Context(), run.ID); err != nil || !ok {
					t.Fatal(ok, err)
				}
				f.service.runs = execution.New(store, records, nil, f.agents)
				fault := errors.ErrUnavailable.New("public Chat write failed")
				creates := h.Write().Callback().Create()
				if err := creates.Before("gorm:create").Register("test:undeliverable", func(tx *gorm.DB) {
					if row, ok := tx.Statement.Dest.(*model.ChatMessage); ok && row.SenderID == "system" {
						tx.AddError(fault)
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := f.service.reconcileRunWakes(t.Context()); !errors.Is(err, fault) {
					t.Fatal(err)
				}
				if err := creates.Remove("test:undeliverable"); err != nil {
					t.Fatal(err)
				}
				if reason != "removed" {
					f.service.accounts = &compactionAccounts{}
				} else if err := h.Write().Where("id = ?", f.ref.SessionID).Delete(&model.ChatSession{}).Error; err != nil {
					t.Fatal(err)
				}
				if err := f.service.deliverFinishedRun(t.Context(), run.ID); err != nil {
					t.Fatal(err)
				}
				receipt, err := store.ChatRunDelivery(t.Context(), origin.SessionID, run.ID)
				if err != nil || receipt.Status != "undeliverable" {
					t.Fatal(receipt, err)
				}
				if reason == "regranted" {
					f.service.accounts = &compactionAccounts{active: true}
				}
				runs := f.service.runs
				rebuilt := rebuildChat(t, f, h, f.service.accounts, f.service.resources, generate)
				rebuilt.runs = runs
				session, err := rebuilt.questionSession(t.Context(), f.ref)
				if err != nil {
					t.Fatal(err)
				}
				entries, err := f.agents.Store().RunningCheckpoints(t.Context(), session)
				if err != nil || len(entries) != 0 {
					t.Errorf("resumable checkpoints: %d, %v", len(entries), err)
				}
				if err := rebuilt.RecoverTurns(t.Context()); err != nil {
					t.Fatalf("startup: %v", err)
				}
				if active := rebuilt.activeTurn(f.ref); active != nil {
					if err := f.agents.Wait(t.Context(), active.handle); err != nil {
						t.Fatal(err)
					}
				}
				if err := rebuilt.reconcileRunWakes(t.Context()); err != nil {
					t.Fatal(err)
				}
				receipt, err = store.ChatRunDelivery(t.Context(), origin.SessionID, run.ID)
				if err != nil || receipt.Status != "undeliverable" || calls.Load() != 0 {
					t.Errorf("after restart: delivery=%s model calls=%d error=%v", receipt.Status, calls.Load(), err)
				}
				var count int64
				if err := h.Read().Model(&model.ChatMessage{}).Count(&count).Error; err != nil || count != 0 {
					t.Fatal(count, err)
				}
			})
		})
	}
}
