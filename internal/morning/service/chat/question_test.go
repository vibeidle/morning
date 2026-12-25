package chat

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/pkg/database/databasetest"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

const questionArgs = `{"questions":[{"id":"pick","header":"选择","question":"选哪个？","type":"single","options":[{"id":"a","label":"相同","description":"first"},{"id":"b","label":"相同","description":"second"}]},{"id":"tags","header":"标签","question":"多选","type":"multi","options":[{"id":"x","label":"X","description":""},{"id":"y","label":"Y","description":""}]},{"id":"details","header":"补充","question":"文字","type":"text"}]}`

func setupQuestion(t *testing.T, f *turnFixture, writes *atomic.Int32) {
	t.Helper()
	if err := f.service.tools.Register(tool.Entry{Definition: tool.ToolDefinition{ID: "write_b", Name: "Write B", Description: "fixture", InputSchema: jsontext.Value(`{"type":"object"}`), TimeoutSeconds: 5}, Execute: func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
		writes.Add(1)
		return "written", nil
	}}); err != nil {
		t.Fatal(err)
	}
	f.service.settings = turnSettings{`{"maxSteps":5}`}
}

func TestDeferredQuestionLifecycle(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"answered", "canceled", "superseded"} {
		t.Run(state, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				var calls, writes atomic.Int32
				requests := make(chan llm.Request, 8)
				f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					requests <- req
					if calls.Add(1) == 1 {
						return toolCallsResponse(catalogCall("before", "chat.list", jsontext.Value(`{"kind":"config"}`)), llm.ToolCall{ID: "ask-call", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}, catalogCall("after", "write_b", jsontext.Value(`{}`))), nil
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "continued")}, nil
				})
				setupQuestion(t, f, &writes)
				run := f.send(t, "ask me")
				f.wait(t, run)
				if writes.Load() != 0 || calls.Load() != 1 || f.agents.Active(run.AgentSessionID) {
					t.Fatalf("pending did not release execution: writes=%d requests=%d", writes.Load(), calls.Load())
				}
				qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
				if err != nil || len(qs) != 1 || qs[0].Status != "pending" {
					t.Fatalf("question=%+v err=%v", qs, err)
				}
				_, receipt, err := f.agents.Execution(t.Context(), agent.Handle{SessionID: run.AgentSessionID, InputEntryID: run.InputEntryID})
				if err != nil || receipt.Status != "awaiting_input" {
					t.Fatalf("receipt=%+v err=%v", receipt, err)
				}
				pending, err := f.agents.Store().Pending(t.Context(), run.AgentSessionID)
				if err != nil || pending.ToolID != "ask_user" {
					t.Fatalf("audit target=%+v err=%v", pending, err)
				}
				f.agents.Close()
				f.agents = agent.NewService(agentdb.New(h))
				f.service.agents = f.agents
				t.Cleanup(f.agents.Close)
				if err := f.service.RecoverTurns(t.Context()); err != nil {
					t.Fatal(err)
				}
				origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
				finished := finishedRun(t, base.NewRunID(), "succeeded", origin)
				f.service.runs = admittedRuns(t, store, finished)
				if err := f.service.receiveRunFinished(t.Context(), runFinished(t, finished.ID, "succeeded", origin)); err != nil {
					t.Fatal(err)
				}
				if calls.Load() != 1 {
					t.Fatal("notification woke pending session")
				}
				if _, err := f.service.Answer(t.Context(), "another-admin", f.ref.SessionID, qs[0].ID, nil); !errors.Is(err, errors.ErrPermissionDenied) {
					t.Fatalf("foreign principal answer=%v", err)
				}
				if _, err := f.service.CancelSession(t.Context(), "another-admin", f.ref); !errors.Is(err, errors.ErrPermissionDenied) {
					t.Fatalf("foreign principal cancel=%v", err)
				}
				switch state {
				case "answered":
					q, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, []model.QuestionAnswer{{QuestionID: "pick", OptionIDs: []string{"b"}, Text: "其他，保持"}, {QuestionID: "tags", OptionIDs: []string{"y", "x"}}, {QuestionID: "details", Text: "甲\n\"乙\"\\"}})
					if err != nil || q.Status != "answered" || q.ResumeError != "" {
						t.Fatalf("answer=%+v err=%v", q, err)
					}
					row, err := f.agents.Store().Entry(t.Context(), q.ID)
					if err != nil {
						t.Fatal(err)
					}
					d, err := row.Deferred.Decode[agentmodel.Deferred]()
					if err != nil {
						t.Fatal(err)
					}
					if err := f.service.Wait(t.Context(), run.AgentSessionID, d.ResumeEntryID); err != nil {
						t.Fatal(err)
					}
					messages := f.messages(t)
					if messages[len(messages)-1].ReplyTo != run.InputMessageID {
						t.Fatal("resumed segment no longer replies to original user input")
					}

				case "canceled":
					if ok, err := f.service.CancelSession(t.Context(), f.subject, f.ref); err != nil || !ok {
						t.Fatal(ok, err)
					}
					if calls.Load() != 1 {
						t.Fatal("cancel woke model")
					}
					next := f.send(t, "new user message")
					f.wait(t, next)
				case "superseded":
					next := f.send(t, "skip that, list today's sessions")
					f.wait(t, next)
				}
				<-requests
				resumed := <-requests
				resultAt, noticeAt, newAt := -1, -1, -1
				for i, m := range resumed.Messages {
					if m.ToolCallID == "ask-call" {
						resultAt = i
						if m.ToolName != "ask_user" || !strings.Contains(m.Text(), state) || m.IsError || state == "canceled" && m.Text() != `{"status":"canceled"}` {
							t.Fatalf("bad pairing: %+v", m)
						}
					}
					if strings.Contains(m.Text(), string(finished.ID)) {
						noticeAt = i
					}
					if m.Text() == "new user message" || strings.HasPrefix(m.Text(), "skip that") {
						newAt = i
					}
					if strings.Contains(m.Text(), "no completed execution record") {
						t.Fatal("pending received generic missing result")
					}
				}
				if resultAt < 0 || noticeAt <= resultAt || newAt >= 0 && newAt <= noticeAt {
					t.Fatalf("bad order result=%d notice=%d new=%d: %+v", resultAt, noticeAt, newAt, resumed.Messages)
				}
				if calls.Load() != 2 || writes.Load() != 0 {
					t.Fatal("replayed calls", calls.Load(), writes.Load())
				}
			})
		})
	}
}

func TestQuestionConcurrentAnswerAndSavedResume(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var calls, writes atomic.Int32
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if calls.Add(1) == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "once", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
			}
			found := false
			for _, m := range req.Messages {
				if m.ToolCallID == "once" && strings.Contains(m.Text(), "saved answer") {
					found = true
				}
			}
			if !found {
				t.Error("saved answer missing from resumed request")
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "continued")}, nil
		})
		setupQuestion(t, f, &writes)
		run := f.send(t, "ask")
		f.wait(t, run)
		qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 1 {
			t.Fatal(qs, err)
		}
		settings := f.service.settings
		f.service.settings = turnSettings{`invalid configuration`}
		answers := []model.QuestionAnswer{{QuestionID: "pick", OptionIDs: []string{"a"}}, {QuestionID: "tags", OptionIDs: []string{"x"}}, {QuestionID: "details", Text: "saved answer"}}
		results := make(chan model.ChatQuestion, 2)
		failures := make(chan error, 2)
		for range 2 {
			go func() {
				q, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, answers)
				results <- q
				failures <- err
			}()
		}
		for range 2 {
			q := <-results
			if err := <-failures; err != nil || q.Status != "answered" || q.ResumeError == "" {
				t.Fatalf("saved answer=%+v err=%v", q, err)
			}
		}
		if calls.Load() != 1 {
			t.Fatal("invalid configuration still generated")
		}
		f.service.settings = settings
		q, err := f.service.ResumeQuestion(t.Context(), f.subject, f.ref.SessionID, qs[0].ID)
		if err != nil || q.ResumeError != "" {
			t.Fatal(q, err)
		}
		row, err := f.agents.Store().Entry(t.Context(), q.ID)
		if err != nil {
			t.Fatal(err)
		}
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Wait(t.Context(), run.AgentSessionID, d.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ResumeQuestion(t.Context(), f.subject, f.ref.SessionID, q.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, q.ID, answers); err != nil {
			t.Fatal(err)
		}
		entries, err := f.agents.Store().Entries(t.Context(), run.AgentSessionID, "", 0, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		resumes, resultsCount := 0, 0
		for _, e := range entries {
			if e.Source == "resume" {
				resumes++
			}
			if e.Role == "tool" && e.ProviderCallID == "once" && e.ContentID != "" {
				resultsCount++
			}
		}
		if resumes != 1 || resultsCount != 1 || calls.Load() != 2 {
			t.Fatalf("resumes=%d results=%d requests=%d", resumes, resultsCount, calls.Load())
		}
	})
}

func TestQuestionRevokedCaller(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var writes atomic.Int32
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return toolCallsResponse(llm.ToolCall{ID: "auth", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
		})
		setupQuestion(t, f, &writes)
		run := f.send(t, "ask")
		f.wait(t, run)
		qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 1 {
			t.Fatal(qs, err)
		}
		f.service.accounts.(*compactionAccounts).active = false
		if got, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID); err == nil || len(got) != 0 {
			t.Fatal("revoked connection can read question", got, err)
		}
		if _, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, nil); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatal("revoked caller can submit", err)
		}
		f.service.accounts = questionAccounts{"observer": true}
		visible, err := f.service.Questions(t.Context(), "observer", f.ref.SessionID)
		if err != nil || len(visible) != 1 || visible[0].Status != "canceled" || visible[0].CanAnswer {
			t.Fatal("lost authority did not cancel pending question", visible, err)
		}

	})
}

func TestCancelOldQuestionAndExpiredResult(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var n, writes atomic.Int32
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			id := "old"
			if n.Add(1) > 1 {
				id = "new"
			}
			return toolCallsResponse(llm.ToolCall{ID: id, Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
		})
		setupQuestion(t, f, &writes)
		first := f.send(t, "first")
		f.wait(t, first)
		qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 1 {
			t.Fatal(qs, err)
		}
		old := qs[0].ID
		second := f.send(t, "replace it")
		f.wait(t, second)
		receipt, err := f.service.CancelQuestion(t.Context(), f.subject, f.ref.SessionID, old)
		if err != nil || receipt.Status != "superseded" {
			t.Fatal(receipt, err)
		}
		pending, err := f.agents.Store().Pending(t.Context(), first.AgentSessionID)
		if err != nil || pending.ProviderCallID != "new" {
			t.Fatal("old card canceled new question", pending, err)
		}
		if _, err := f.service.settleDeferredCard(t.Context(), pending, "", "expired"); err != nil {
			t.Fatal(err)
		}
		messages, _, err := f.agents.Store().Messages(t.Context(), first.AgentSessionID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(messages, func(m llm.Message) bool {
			return m.ToolCallID == "new" && m.Text() == `{"status":"expired"}` && !m.IsError
		}) {
			t.Fatalf("expired result missing: %+v", messages)
		}
		qs, err = f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 2 || qs[1].Status != "expired" || qs[1].CanAnswer {
			t.Fatal(qs, err)
		}
	})
}

func TestQuestionHoldsNotificationAcceptedDuringModelCall(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		var n, writes atomic.Int32
		prompts := make(chan llm.Request, 2)
		f := newTurnFixture(t, store, h, func(ctx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			prompts <- req
			if n.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return llm.Response{}, ctx.Err()
				}
				return toolCallsResponse(llm.ToolCall{ID: "defer", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "finished")}, nil
		})
		setupQuestion(t, f, &writes)
		run := f.send(t, "ask")
		<-entered
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
		finished := finishedRun(t, base.NewRunID(), "succeeded", origin)
		if err := f.service.wakeChat(t.Context(), finished, origin); err != nil {
			t.Fatal(err)
		}
		close(release)
		f.wait(t, run)
		if n.Load() != 1 {
			t.Fatal("accepted notification woke pending model")
		}
		qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 1 {
			t.Fatal(qs, err)
		}
		if _, err := f.service.CancelQuestion(t.Context(), f.subject, f.ref.SessionID, qs[0].ID); err != nil {
			t.Fatal(err)
		}
		next := f.send(t, "continue")
		f.wait(t, next)
		<-prompts
		req := <-prompts
		count := 0
		for _, m := range req.Messages {
			if strings.Contains(m.Text(), string(finished.ID)) {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("notification was lost or duplicated: %d %+v", count, req.Messages)
		}
	})
}

func TestQuestionOutlivesExecutionTimeout(t *testing.T) {
	databasetest.Serial("synctest owns execution timers")
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := h.Close(); err != nil {
					t.Error(err)
				}
			})
			var n, writes atomic.Int32
			f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
				if n.Add(1) == 1 {
					return toolCallsResponse(llm.ToolCall{ID: "long-wait", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
			})
			setupQuestion(t, f, &writes)
			run := f.send(t, "ask")
			f.wait(t, run)
			time.Sleep(61 * time.Second)
			qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
			if err != nil || len(qs) != 1 || qs[0].Status != "pending" || n.Load() != 1 {
				t.Fatal(qs, n.Load(), err)
			}
			if _, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, []model.QuestionAnswer{{QuestionID: "pick", Text: "Other"}, {QuestionID: "tags", OptionIDs: []string{"x"}}, {QuestionID: "details", Text: "after 61 seconds"}}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if n.Load() != 2 {
				t.Fatal("answer after timeout did not resume")
			}
		})
	})
}

func TestQuestionSettlementRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var n, writes atomic.Int32
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			if n.Add(1) == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "atomic-answer", Name: "ask_user", Arguments: jsontext.Value(questionArgs)}), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
		})
		setupQuestion(t, f, &writes)
		run := f.send(t, "ask")
		f.wait(t, run)
		qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 1 {
			t.Fatal(qs, err)
		}
		ddl := `CREATE TRIGGER fail_resume BEFORE INSERT ON agent_session_entries WHEN NEW.source = 'resume' BEGIN SELECT RAISE(ABORT, 'injected resume reservation failure'); END`
		drop := `DROP TRIGGER fail_resume`
		if h.Backend() == database.PostgreSQL {
			if err := h.Write().Exec(`CREATE FUNCTION fail_resume() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.source = 'resume' THEN RAISE EXCEPTION 'injected resume reservation failure'; END IF; RETURN NEW; END $$`).Error; err != nil {
				t.Fatal(err)
			}
			ddl = `CREATE TRIGGER fail_resume BEFORE INSERT ON agent_session_entries FOR EACH ROW EXECUTE FUNCTION fail_resume()`
			drop = `DROP TRIGGER fail_resume ON agent_session_entries`
		}
		if err := h.Write().Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
		answers := []model.QuestionAnswer{{QuestionID: "pick", Text: "Other"}, {QuestionID: "tags", OptionIDs: []string{"x"}}, {QuestionID: "details", Text: "atomic"}}
		if _, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, answers); err == nil {
			t.Fatal("injected reservation failure was ignored")
		}
		row, err := f.agents.Store().Pending(t.Context(), run.AgentSessionID)
		if err != nil || row.ContentID != "" {
			t.Fatal("result escaped rollback", row, err)
		}
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil || d.State != "pending" || d.ResumeEntryID != "" {
			t.Fatal("terminal receipt escaped rollback", d, err)
		}
		if n.Load() != 1 {
			t.Fatal("failed transaction woke model")
		}
		if err := h.Write().Exec(drop).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, answers); err != nil {
			t.Fatal(err)
		}
	})
}

func TestQuestionCatalogOnlyInteractiveChat(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var writes atomic.Int32
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			t.Error("catalog check invoked model")
			return llm.Response{}, nil
		})
		setupQuestion(t, f, &writes)
		for _, management := range []bool{false, true} {
			ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: f.subject, Management: management})
			found, err := f.service.catalog.Search(ctx, model.ToolQuery{Q: "ask_user"})
			if err != nil || slices.ContainsFunc(found.Items, func(item model.CatalogTool) bool { return item.Name == "ask_user" }) {
				t.Fatal("non-Chat discovery exposed ask_user", found, err)
			}
			if _, err := f.service.catalog.Call(ctx, "ask_user", "", jsontext.Value(questionArgs)); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatal("non-Chat call accepted", err)
			}
		}
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: f.subject, Management: true, ChatSessionID: f.ref.SessionID, ChatMessageID: "message"})
		found, err := f.service.catalog.Search(ctx, model.ToolQuery{Q: "ask_user"})
		if err != nil || len(found.Items) == 0 || found.Items[0].Name != "ask_user" {
			t.Fatal("Chat discovery missing", found, err)
		}
	})
}

type questionAccounts map[string]bool

func (a questionAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if !a[subject] {
		return nil, errors.ErrUnauthenticated
	}
	return &auth.Principal{Kind: auth.LocalAdmin, Subject: subject}, nil
}
