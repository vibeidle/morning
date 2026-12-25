package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type turnSettings struct{ raw string }

func (s turnSettings) Get(context.Context, string) (string, error)     { return s.raw, nil }
func (turnSettings) Set(context.Context, string, string, string) error { return nil }

type turnResources struct{ registry *tool.Registry }

func (turnResources) ResolveModel(_ context.Context, opts model.ModelSelectOptions) (llm.ResolvedModel, error) {
	resolved := llm.ResolvedModel{Protocol: llm.ProtocolResponses, ForwardID: "test", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 16000, ToolCalling: true}}
	return llm.ApplyExecutionPreferences(resolved, opts.Preferences), nil
}
func (turnResources) ValidateModelRef(_ context.Context, _, reasoning string, _ llm.Requirements) error {
	if !llm.ValidReasoning(reasoning) {
		return errors.ErrInvalidArgument.New("Reasoning must be empty, off, minimal, low, medium, high, xhigh or max")
	}
	return nil
}
func (turnResources) IsResolvedAvailable(context.Context, llm.ResolvedModel, llm.Requirements) (bool, error) {
	return true, nil
}
func (turnResources) Skill(context.Context, base.SkillID) (model.Skill, error) {
	return model.Skill{}, errors.ErrNotFound
}
func (r turnResources) ResolveTool(_ context.Context, id base.ToolID) (tool.ResolvedTool, error) {
	return r.registry.Resolve(string(id), string(id), "", "", nil)
}

type turnFixture struct {
	store    *db.Store
	service  *Service
	agents   *agent.Service
	ref      model.SessionRef
	subject  string
	catalog  *morningtool.Catalog
	library  *workspace.Service
	engine   *scriptservice.Service
	created  []channelclient.MessageResp
	updated  []channelclient.MessageResp
	stopSubs func()
	changed  chan struct{}
	mu       sync.Mutex
}

// turnOptions replaces one collaborator of the fixture's frozen four-tool runtime.
type turnOptions struct {
	scriptModel   agent.Model
	scriptRecords scriptservice.Records
	chatEntries   func(*Service) []tool.Entry
}

type turnOption func(*turnOptions)

// fixtureModels lets scripts select models through the Chat service's current resources, which tests may replace.
type fixtureModels struct{ f *turnFixture }

func (m fixtureModels) SelectModel(ctx context.Context, id string, needs llm.Requirements) (llm.ResolvedModel, error) {
	return m.f.service.resources.ResolveModel(ctx, model.ModelSelectOptions{Ref: id, Needs: needs})
}

func withScriptModel(m agent.Model) turnOption { return func(o *turnOptions) { o.scriptModel = m } }

func withScriptRecords(r scriptservice.Records) turnOption {
	return func(o *turnOptions) { o.scriptRecords = r }
}

// withChatEntries builds the Chat configuration tools after the shared catalog, so it may wrap the Chat service's accounts.
func withChatEntries(c func(*Service) []tool.Entry) turnOption {
	return func(o *turnOptions) { o.chatEntries = c }
}

// newTurnFixture wires the same four first-turn tools as the application: search, call, execute and ask_user.
func newTurnFixture(t *testing.T, store *db.Store, h *database.Handle, generate compactionModel, options ...turnOption) *turnFixture {
	t.Helper()
	opts := turnOptions{scriptRecords: scriptdb.New(h), chatEntries: func(s *Service) []tool.Entry { return morningtool.ChatEntries(s.accounts, s) }}
	for _, option := range options {
		option(&opts)
	}
	agentStore := agentdb.New(h)
	agents := agent.NewService(agentStore)
	t.Cleanup(agents.Close)
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	channels, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, hub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { channels.Close() })
	registry, err := tool.NewRegistry(tool.Builtins(&tool.HTTP{}))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(model.ChatConfig{MaxSteps: 4, TimeoutSeconds: 10})
	f := &turnFixture{store: store, agents: agents, subject: auth.LocalAdmin, changed: make(chan struct{}, 1)}
	f.service = New(store, turnSettings{string(raw)}, &compactionAccounts{active: true}, turnResources{registry}, channels, generate, registry, agents, hub)
	f.catalog = morningtool.NewCatalog(f.service.accounts, ai.New(store, nil, registry, nil), registry, channels)
	f.library = workspace.New(store, f.catalog)
	f.engine = scriptservice.New(f.catalog, fixtureModels{f}, opts.scriptModel, agents, opts.scriptRecords)
	t.Cleanup(f.engine.Close)
	f.engine.SetTables(f.library)
	receipts := &morningtool.Late[morningtool.ScriptReceipts]{}
	receipts.Set(f.engine)
	system := morningtool.SystemEntries(f.service.accounts, morningtool.SystemServices{Workspace: f.library, Scripts: receipts})
	for _, entries := range [][]tool.Entry{opts.chatEntries(f.service), morningtool.WorkspaceEntries(f.service.accounts, f.library), f.catalog.Entries(), f.engine.Entries(), system} {
		if err := registry.Register(entries...); err != nil {
			t.Fatal(err)
		}
	}
	f.service.SetCatalog(f.catalog)
	session, err := f.service.CreateSession(t.Context(), f.subject, "")
	if err != nil {
		t.Fatal(err)
	}
	f.ref = model.SessionRef{SessionID: session.ID}
	obs, err := hub.Observe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var ev event.Event
			select {
			case <-obs.Done():
				return
			case ev = <-obs.Events():
			}
			if ev.ChatSessionID == "" {
				continue
			}
			var dst *[]channelclient.MessageResp
			switch ev.Type {
			case "message.created":
				dst = &f.created
			case "message.updated":
				dst = &f.updated
			default:
				continue
			}
			var m channelclient.MessageResp
			if json.Unmarshal(ev.Data, &m) == nil {
				f.mu.Lock()
				*dst = append(*dst, m)
				f.mu.Unlock()
				select {
				case f.changed <- struct{}{}:
				default:
				}
			}
		}
	}()
	f.stopSubs = sync.OnceFunc(func() {
		obs.Stop()
		<-done
	})
	t.Cleanup(f.stopSubs)
	return f
}

func (f *turnFixture) send(t *testing.T, text string) model.ChatExecution {
	t.Helper()
	run, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: text}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *turnFixture) wait(t *testing.T, run model.ChatExecution) {
	t.Helper()
	if err := f.service.Wait(t.Context(), run.AgentSessionID, run.InputEntryID); err != nil {
		t.Fatal(err)
	}
}

func (f *turnFixture) messages(t *testing.T) []model.ChatMessage {
	t.Helper()
	page, err := f.store.ChatMessages(t.Context(), model.MessageQuery{SessionID: f.ref.SessionID, After: "", Start: "2000-01-01T00:00:00Z", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return page.Items
}

// drain waits for asynchronous notifications to arrive before unsubscribing.
func (f *turnFixture) drain(t *testing.T, created, updated int) {
	t.Helper()
	for {
		f.mu.Lock()
		ok := len(f.created) >= created && len(f.updated) >= updated
		f.mu.Unlock()
		if ok {
			break
		}
		f.waitChange(t)
	}
	f.stopSubs()
}

// waitChange waits for an observed notification with only the entire test's deadline as a bound, without unsubscribing early.
func (f *turnFixture) waitChange(t *testing.T) {
	t.Helper()
	ctx := testutil.Context(t)
	select {
	case <-f.changed:
	case <-ctx.Done():
		t.Fatalf("message observation did not arrive: %v", ctx.Err())
	}
}

func turnOf(t *testing.T, m model.ChatMessage) model.BuiltinMessageData {
	t.Helper()
	data, err := m.Payload.Decode[model.BuiltinMessageData]()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTurnWritesOneUserAndOneTurnMessage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		calls := 0
		var callers []model.ToolCaller
		f := newTurnFixture(t, store, h, func(ctx context.Context, r llm.Request, emit func(llm.Event) error) (llm.Response, error) {
			if !strings.Contains(r.Instructions, "Answer in the language of the user's message.") {
				t.Error("chat request lacks the user-message language instruction")
			}
			calls++
			callers = append(callers, model.ToolCallerFrom(ctx))
			usage := &llm.Usage{Input: 10, Output: 2, Total: 12}
			if calls == 1 {
				call := catalogCall("c1", "chat.list", []byte(`{"kind":"config"}`))
				return llm.Response{Status: "completed", Model: "actual", Text: "先查时间", Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartReasoning, Text: "plan"}, {Type: llm.PartText, Text: "先查时间"}, {Type: llm.PartToolCall, ToolCall: &call}}}, ToolCalls: []llm.ToolCall{call}, Usage: usage}, nil
			}
			if emit != nil {
				_ = emit(llm.Event{Type: "text_delta", Delta: "已完成"})
			}
			return llm.Response{Status: "completed", Model: "actual", Text: "已完成", Message: llm.TextMessage(llm.RoleAssistant, "已完成"), Usage: usage}, nil
		})
		run := f.send(t, "现在几点")
		f.wait(t, run)
		for _, caller := range callers {
			if caller.Kind != "agent_run" || caller.ID != string(run.AgentSessionID) {
				t.Fatalf("chat caller does not identify its Agent session: %+v", caller)
			}
		}
		f.drain(t, 2, 1)
		rows := f.messages(t)
		if len(rows) != 2 || !rows[0].IsSelf || rows[1].IsSelf {
			t.Fatalf("want one user and one turn message, got %d", len(rows))
		}
		turn := rows[1]
		data := turnOf(t, turn)
		if turn.Content != "先查时间\n\n已完成" || turn.SenderID != "assistant" || turn.SenderName != "morning" || turn.Status != model.MessageStatusSucceeded || data.Turn == nil {
			t.Fatalf("terminal turn: %q %+v", turn.Content, data.Turn)
		}
		if turn.ReplyTo != rows[0].ID || rows[0].ReplyTo != "" {
			t.Fatalf("turn replyTo = %q, input = %q", turn.ReplyTo, rows[0].ID)
		}
		s := data.Turn.Stats
		if s == nil || s.Texts != 2 || s.Reasoning != 1 || s.Tools != 1 || s.FailedTools != 0 || s.Steps != 4 || s.Kinds["read"] != 1 {
			t.Fatalf("stats: %+v", s)
		}
		if data.Turn.Usage == nil || data.Turn.Usage.Total != 24 || data.Turn.Model != "actual" || data.Turn.ChangedFileCount != 0 {
			t.Fatalf("usage/model/files: %+v", data.Turn)
		}
		if len(f.created) != 2 || len(f.updated) != 1 || f.created[1].ID != turn.ID || f.updated[0].ID != turn.ID {
			t.Fatalf("events created=%d updated=%d", len(f.created), len(f.updated))
		}
		var opened model.BuiltinMessageData
		if json.Unmarshal(f.created[1].Payload, &opened) != nil || opened.Turn == nil || f.created[1].Status != model.MessageStatusRunning || f.created[1].Content != "" {
			t.Fatal("turn was not created as running", string(f.created[1].Payload))
		}
		for _, m := range append(f.created, f.updated...) {
			var payload map[string]jsontext.Value
			if err := json.Unmarshal(m.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if string(payload["taskIDs"]) != "[]" || string(payload["resultFiles"]) != "[]" {
				t.Fatalf("empty references must remain arrays: %s", m.Payload)
			}
			if strings.Contains(m.Content, "正在") || strings.Contains(m.Content, "工具调用") {
				t.Fatal("progress message written", m.Content)
			}
		}
	})
}

func TestTurnTerminalStatusLines(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"failed", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				entered := make(chan struct{})
				f := newTurnFixture(t, store, h, func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if mode == "failed" {
						return llm.Response{}, errors.ErrUpstream.New("Model provider failed")
					}
					close(entered)
					<-ctx.Done()
					return llm.Response{}, ctx.Err()
				})
				run := f.send(t, "hi")
				if mode == "canceled" {
					<-entered
					if err := f.agents.Cancel(t.Context(), run.AgentSessionID); err != nil {
						t.Fatal(err)
					}
				}
				f.wait(t, run)
				f.drain(t, 2, 1)
				rows := f.messages(t)
				if len(rows) != 2 {
					t.Fatal("message count", len(rows))
				}
				data := turnOf(t, rows[1])
				if mode == "failed" && data.Turn.Error == "" {
					t.Fatal("missing error summary")
				}
				if rows[1].Status != mode || rows[1].Content != "" {
					t.Fatalf("terminal turn content %q %s", rows[1].Content, rows[1].Status)
				}
			})
		})
	}
}

func TestSteerWritesUserMessageAndCutsSegment(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, release := make(chan struct{}), make(chan struct{})
		calls := 0
		f := newTurnFixture(t, store, h, func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			if calls == 1 {
				close(entered)
				<-release
			}
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		resume := sync.OnceFunc(func() { close(release) })
		t.Cleanup(resume)
		run := f.send(t, "start")
		<-entered
		if _, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "补充"}, nil); err != nil {
			t.Fatal(err)
		}
		resume()
		f.wait(t, run)
		if err := f.service.Steer(t.Context(), f.subject, run.AgentSessionID, "迟到"); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("idle session accepted steer", err)
		}
		f.drain(t, 4, 2)
		rows := f.messages(t)
		if len(rows) != 4 {
			t.Fatalf("want input, first segment, steer, second segment; got %d", len(rows))
		}
		for _, m := range rows {
			if m.Content == "迟到" {
				t.Fatal("rejected steer was saved")
			}
		}
		input, first, steer, second := rows[0], rows[1], rows[2], rows[3]
		if !input.IsSelf || first.IsSelf || !steer.IsSelf || second.IsSelf {
			t.Fatalf("unexpected senders: %+v", rows)
		}
		if steer.Content != "补充" || steer.Status != "" || turnOf(t, steer).Turn != nil {
			t.Fatal("accepted steer not saved as a plain user message")
		}
		if first.ReplyTo != input.ID || first.Status != model.MessageStatusSucceeded || first.Content != "ok" {
			t.Fatalf("first segment: replyTo=%q status=%s content=%q", first.ReplyTo, first.Status, first.Content)
		}
		if second.ReplyTo != steer.ID || second.Status != model.MessageStatusSucceeded || second.Content != "ok" {
			t.Fatalf("second segment: replyTo=%q status=%s content=%q", second.ReplyTo, second.Status, second.Content)
		}
		if s := turnOf(t, first).Turn.Stats; s == nil || s.Texts != 1 || s.Steps != 1 {
			t.Fatalf("first segment stats: %+v", s)
		}
		if s := turnOf(t, second).Turn.Stats; s == nil || s.Texts != 1 || s.Steps != 1 {
			t.Fatalf("second segment stats not reset: %+v", s)
		}
		if !second.Time.After(steer.Time) {
			t.Fatalf("segment time %s is not after steer %s", second.Time, steer.Time)
		}
		kept := map[string]int{}
		for _, m := range rows {
			kept[m.ID] = 0
		}
		for _, m := range f.created {
			if _, ok := kept[m.ID]; ok {
				kept[m.ID]++
			} else if m.Content != "迟到" {
				t.Fatalf("unexpected created event: %+v", m)
			}
		}
		for id, n := range kept {
			if n != 1 {
				t.Fatalf("message %s created %d times", id, n)
			}
		}
		if len(f.updated) != 2 {
			t.Fatalf("events updated=%d", len(f.updated))
		}
	})
}

// TestSteerRemovesSavedMessageWhenQueueRejected keeps the finished turn registered so steering saves the input before its queue rejects it.
func TestSteerRemovesSavedMessageWhenQueueRejected(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		run := f.send(t, "start")
		f.wait(t, run)
		before := len(f.messages(t))
		f.service.turnsMu.Lock()
		f.service.turns[run.AgentSessionID] = &access{s: f.service, cfg: model.RunConfig{Sessions: []model.SessionRef{f.ref}}}
		f.service.turnsMu.Unlock()
		defer func() {
			f.service.turnsMu.Lock()
			delete(f.service.turns, run.AgentSessionID)
			f.service.turnsMu.Unlock()
		}()
		if err := f.service.Steer(t.Context(), f.subject, run.AgentSessionID, "未入队"); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("queue rejection not reported", err)
		}
		rows := f.messages(t)
		if len(rows) != before {
			t.Fatalf("rejected steer left %d messages", len(rows)-before)
		}
		for _, m := range rows {
			if m.Content == "未入队" {
				t.Fatal("message saved before a rejected enqueue was not removed")
			}
		}
	})
}

func TestInterruptTurns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		payload := builtinJSON(t, model.BuiltinMessageData{TaskIDs: []base.TaskID{}, ResultFiles: []base.FileID{}, Turn: &model.TurnSummary{StartedAt: time.Now()}})
		left, err := f.service.appendMessage(t.Context(), model.ChatMessage{
			SessionID: f.ref.SessionID, SenderID: "assistant", IsSelf: false, Status: model.MessageStatusRunning, Type: base.MessageTypeText,
			ReplyTo: "input-1", SubsessionID: "thread-1",
			Subsessions:     builtinJSON(t, []model.SubsessionSummary{{ID: "thread-2", Name: "线程", ReplyCount: 3, LastReplyTime: time.Now()}}),
			SubmessageCount: 1, Submessages: builtinJSON(t, []channelclient.SubmessageResp{{Type: "text", Content: "步骤"}}),
			Payload: payload,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.InterruptTurns(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.drain(t, 1, 1)
		saved, err := store.ChatMessage(t.Context(), f.ref.SessionID, left.ID)
		if err != nil {
			t.Fatal(err)
		}
		if data := turnOf(t, saved); saved.Content != "" || saved.Status != model.MessageStatusInterrupted || data.Turn == nil {
			t.Fatalf("not interrupted: %q %s", saved.Content, saved.Status)
		}
		subsessions, err := saved.DecodeSubsessions()
		if err != nil {
			t.Fatal(err)
		}
		nodes, err := saved.Submessages.Decode[[]channelclient.SubmessageResp]()
		if err != nil {
			t.Fatal(err)
		}
		if saved.ReplyTo != "input-1" || saved.SubsessionID != "thread-1" || saved.SubmessageCount != 1 || len(subsessions) != 1 || subsessions[0].Name != "线程" || len(nodes) != 1 || nodes[0].Content != "步骤" {
			t.Fatalf("interrupt cleared protocol columns: %+v %+v %+v", saved, subsessions, nodes)
		}
		if rows, err := store.RunningChatTurns(t.Context()); err != nil || len(rows) != 0 {
			t.Fatal("running turns remain", rows, err)
		}
		if len(f.updated) != 1 {
			t.Fatal("message.updated not published", len(f.updated))
		}
	})
}

func TestToolRunReferences(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"complete", `{"fresh":false,"run":{"id":"run-created","automationID":"task-created"}}`} {
		t.Run("configured_analyze/"+text, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }))
				defer endpoint.Close()
				f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					message := req.Messages[len(req.Messages)-1]
					if message.Role != llm.RoleTool {
						return toolCallsResponse(catalogCall("analyze", "analyze", jsontext.Value(`{}`))), nil
					}
					if message.IsError || message.Text() != text {
						t.Errorf("model received %q (error %v)", message.Text(), message.IsError)
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "received")}, nil
				})
				resources := ai.New(store, nil, f.service.tools, nil)
				config := builtinJSON(t, tool.HTTPToolConfig{Method: "POST", URL: endpoint.URL, Headers: []llm.Header{}, InputSchema: jsontext.Value(`{"type":"object"}`)})
				if err := resources.CreateTool(t.Context(), &model.Tool{ID: "analyze", Name: "Analyze", Template: "httptool", Config: config}); err != nil {
					t.Fatal(err)
				}
				f.service.resources = configuredChatTools{turnResources{f.service.tools}, resources}
				f.service.SetCatalog(morningtool.NewCatalog(f.service.accounts, resources, f.service.tools, f.service.channels.(*channel.Service)))
				f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":3}`}
				turn := f.send(t, "Call analyze")
				f.wait(t, turn)
				msg, err := store.ChatMessage(t.Context(), f.ref.SessionID, turn.MessageID)
				if err != nil {
					t.Fatal(err)
				}
				payload := turnOf(t, msg)
				if msg.Status != "succeeded" || msg.Content != "received" || len(payload.TaskIDs)+len(payload.RunIDs) != 0 {
					t.Fatalf("configured tool: status=%s content=%q runIDs=%v taskIDs=%v", msg.Status, msg.Content, payload.RunIDs, payload.TaskIDs)
				}
			})
		})
	}
	for _, tc := range []struct {
		name, result string
		runs         []base.RunID
		tasks        []base.TaskID
	}{
		{"run.list", `{"id":"run-existing","automationID":"task-existing"}`, []base.RunID{"run-existing"}, []base.TaskID{"task-existing"}},
	} {
		t.Run(tc.name+tc.result, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				f := newTurnFixture(t, store, h, nil)
				registry := f.service.tools
				if err := registry.Register(tool.Entry{Definition: tool.ToolDefinition{ID: tc.name, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), TimeoutSeconds: 1}, Execute: func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) { return tc.result, nil }}); err != nil {
					t.Fatal(err)
				}
				selected, err := registry.Resolve(tc.name, tc.name, "", "", nil)
				if err != nil {
					t.Fatal(err)
				}
				a := &access{s: f.service, cfg: model.RunConfig{Subject: f.subject, Sessions: []model.SessionRef{f.ref}}, kinds: map[string]int64{}}
				for range 2 {
					if _, err := a.Execute(t.Context(), selected, jsontext.Value(`{}`)); err != nil {
						t.Fatal(err)
					}
				}
				msg, err := a.turnMessage("", "", "succeeded", 0, nil, nil, nil, nil, model.ChatProjectionVersion)
				if err != nil {
					t.Fatal(err)
				}
				var payload model.BuiltinMessageData
				if err := json.Unmarshal(msg.Payload.Bytes(), &payload); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(payload.RunIDs, tc.runs) || !slices.Equal(payload.TaskIDs, tc.tasks) {
					t.Fatalf("references=%+v", payload)
				}
			})
		})
	}
}

func builtinJSON(t *testing.T, value any) sqltype.JSON {
	t.Helper()
	raw, err := sqltype.EncodeJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestInterruptTurnsPreservesMessageEntity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		at := time.Date(2026, 11, 2, 2, 3, 4, 123456000, time.UTC)
		wantEvents := make(map[string]channelclient.MessageResp)
		for _, kind := range []string{"rich", "null", "empty"} {
			t.Run(kind, func(t *testing.T) {
				original := model.ChatMessage{ID: string(base.NewBuiltinMessageID()), SessionID: f.ref.SessionID, SessionName: "会话", SenderID: "assistant", SenderName: "Morning", Time: at, Type: "text", Content: "保留正文", ReplyTo: "input-1", Status: model.MessageStatusRunning, SubsessionID: "parent"}
				want := channelclient.MessageResp{ID: original.ID, SessionID: f.ref.SessionID, SessionName: "会话", SenderID: "assistant", SenderName: "Morning", Time: at, Type: "text", Content: "保留正文", ReplyTo: "input-1", Status: model.MessageStatusInterrupted, SubsessionID: "parent", Media: []base.Media{}, Mentions: []base.Mention{}}
				switch kind {
				case "rich":
					want.Media = []base.Media{{Type: "image", URL: "media://file_0000000000e008000000000000", Name: "图片"}}
					want.Mentions = []base.Mention{{ContactID: "alice", Name: "Alice"}}
					want.Subsessions = []channelclient.SubsessionSummary{{ID: "child", Name: "线程", ReplyCount: 3, LastReplyTime: at, CreatedAt: at}}
					want.Submessages = []channelclient.SubmessageResp{{ID: "inline", Type: "text", Content: "内联步骤", Time: at}}
					want.SubmessageCount = 1
					want.Payload = builtinJSON(t, map[string]any{"n": int64(9007199254740993), "extension": map[string]any{"flag": false, "count": 0, "items": []string{}}}).Bytes()
					original.Media = builtinJSON(t, want.Media)
					original.Mentions = builtinJSON(t, want.Mentions)
					original.Subsessions = builtinJSON(t, want.Subsessions)
					original.Submessages = builtinJSON(t, want.Submessages)
					original.SubmessageCount = 1
					original.Payload = builtinJSON(t, want.Payload)
				case "empty":
					original.Media = builtinJSON(t, []base.Media{})
					original.Mentions = builtinJSON(t, []base.Mention{})
					original.Subsessions = builtinJSON(t, []model.SubsessionSummary{})
					original.Submessages = builtinJSON(t, []channelclient.SubmessageResp{})
					want.Subsessions = []channelclient.SubsessionSummary{}
				}
				wantEvents[original.ID] = want
				if _, err := f.service.appendMessage(t.Context(), original); err != nil {
					t.Fatal(err)
				}
				if err := f.service.InterruptTurns(t.Context()); err != nil {
					t.Fatal(err)
				}
				saved, err := store.ChatMessage(t.Context(), f.ref.SessionID, original.ID)
				if err != nil {
					t.Fatal(err)
				}
				original.Status = model.MessageStatusInterrupted
				if !reflect.DeepEqual(saved, original) {
					t.Fatalf("recovery lost message fields (%s):\ngot %+v\nwant %+v", kind, saved, original)
				}
			})
		}
		f.drain(t, 3, 3)
		for _, updated := range f.updated {
			want, ok := wantEvents[updated.ID]
			if !ok {
				t.Fatalf("unexpected or duplicate recovery event: %+v", updated)
			}
			updated.Time = updated.Time.UTC()
			if !reflect.DeepEqual(updated, want) {
				t.Errorf("recovery event lost fields (%s):\ngot %+v\nwant %+v", updated.ID, updated, want)
			}
			delete(wantEvents, updated.ID)
		}
		if len(wantEvents) != 0 {
			t.Fatalf("missing recovery events: %+v", wantEvents)
		}
	})
}

func TestBuiltinChatInputMediaAndIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		item := model.OutboxContentItem{Type: "text", Content: "带附件", Media: []base.Media{{Type: "image", URL: "https://example.com/image.png", Name: "image.png"}}}
		run, err := f.service.Start(t.Context(), f.subject, f.ref, item, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, run)
		f.drain(t, 2, 1)
		rows := f.messages(t)
		if len(rows) != 2 {
			t.Fatalf("messages=%+v", rows)
		}
		input := rows[0]
		media, err := input.Media.Decode[[]base.Media]()
		if err != nil {
			t.Fatal(err)
		}
		if input.SenderID != string(f.subject) || !input.IsSelf || input.Content != "带附件" || !reflect.DeepEqual(media, item.Media) || input.Time.IsZero() || input.Status != "" || rows[1].ReplyTo != input.ID {
			t.Fatalf("input/response lost fields: %+v %+v", input, rows[1])
		}
		sent := f.created[0]
		if sent.ID != input.ID || sent.SenderID != input.SenderID || sent.Content != input.Content || !sent.Time.Equal(input.Time) || !reflect.DeepEqual(sent.Media, item.Media) {
			t.Fatalf("input notification=%+v", sent)
		}
		f.service.accounts = &compactionAccounts{active: false}
		if _, err := f.service.Start(t.Context(), f.subject, f.ref, item, nil); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("disabled account accepted: %v", err)
		}
		if got := f.messages(t); len(got) != 2 {
			t.Fatalf("disabled account wrote messages: %+v", got)
		}
	})
}

func TestCloseDrainsTrackedTurnWatchers(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		started := make(chan struct{})
		release := make(chan struct{})
		f := newTurnFixture(t, store, h, func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return llm.Response{}, ctx.Err()
			}
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		run, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "watch"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-started
		f.service.Close()
		f.service.turnsMu.Lock()
		_, stillTracked := f.service.turns[run.AgentSessionID]
		f.service.turnsMu.Unlock()
		if stillTracked {
			t.Fatalf("turn %s remained tracked after Service.Close()", run.AgentSessionID)
		}
		close(release)
		f.wait(t, run)
	})
}

func TestChatDefaultTurnTimeoutAndMediaPromptGuidance(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var gotInstructions string
		var gotDeadline time.Time
		var hasDeadline bool
		f := newTurnFixture(t, store, h, func(ctx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			gotInstructions = req.Instructions
			gotDeadline, hasDeadline = ctx.Deadline()
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = turnSettings{`{}`}
		before := time.Now()
		run, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "check"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, run)
		if !hasDeadline {
			t.Fatal("default chat turn had no deadline")
		}
		remaining := gotDeadline.Sub(before)
		if remaining < 1780*time.Second || remaining > 1820*time.Second {
			t.Fatalf("default chat timeout = %v, want ~1800s", remaining)
		}
		wantPrompt := "Render media:// references from tool results with Markdown image or link syntax, and use search when a source card or link has no direct URL."
		if !strings.Contains(gotInstructions, wantPrompt) {
			t.Fatalf("chat instructions missing media guidance: %s", gotInstructions)
		}
	})
}

func TestChatPassesStableCacheKeyAcrossTurns(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var mu sync.Mutex
		var seenKeys []string
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seenKeys = append(seenKeys, req.CacheKey)
			mu.Unlock()
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = turnSettings{`{}`}

		run1, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "first turn"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, run1)

		run2, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "second turn"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, run2)

		wantKey := "chat:" + f.ref.SessionID
		mu.Lock()
		defer mu.Unlock()
		if len(seenKeys) != 2 {
			t.Fatalf("expected 2 model calls, got %d (%v)", len(seenKeys), seenKeys)
		}
		for i, k := range seenKeys {
			if k != wantKey {
				t.Fatalf("turn %d CacheKey = %q, want %q", i+1, k, wantKey)
			}
		}
	})
}
