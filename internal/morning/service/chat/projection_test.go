package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// turnBlocks reads on-demand blocks for a reply segment.
func turnBlocks(t *testing.T, store *db.Store, ref model.SessionRef, messageID string) model.SubmessagePage {
	t.Helper()
	page, err := store.Submessages(t.Context(), model.SubmessageQuery{SessionID: ref.SessionID, MessageID: messageID, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func turnMessage(t *testing.T, f *turnFixture) model.ChatMessage {
	t.Helper()
	for _, m := range f.messages(t) {
		if !m.IsSelf {
			return m
		}
	}
	t.Fatal("turn message missing")
	return model.ChatMessage{}
}

func TestTurnProjectsModelEntryBlocks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		calls := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			usage := &llm.Usage{Input: 10, Output: 2, CacheRead: 3, Total: 15}
			if calls == 1 {
				call := catalogCall("c1", "chat.list", []byte(`{"kind":"config"}`))
				return llm.Response{Status: "completed", Text: "先查时间", Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{
					{Type: llm.PartReasoning, Text: "plan"},
					{Type: llm.PartText, Text: "先查时间"},
					{Type: llm.PartToolCall, ToolCall: &call},
				}}, ToolCalls: []llm.ToolCall{call}, Usage: usage}, nil
			}
			return llm.Response{Status: "completed", Text: "已完成", Message: llm.TextMessage(llm.RoleAssistant, "已完成"), Usage: usage}, nil
		})
		run := f.send(t, "现在几点")
		f.wait(t, run)
		turn := turnMessage(t, f)
		page := turnBlocks(t, store, f.ref, turn.ID)
		if len(page.Items) != 4 {
			t.Fatalf("want reasoning, text, tool, text; got %d", len(page.Items))
		}
		for i, want := range []string{model.SubmessageTypeReasoning, model.SubmessageTypeText, model.SubmessageTypeTool, model.SubmessageTypeText} {
			if page.Items[i].Position != int64(i) || page.Items[i].Type != want {
				t.Fatalf("block %d = %+v, want %s", i, page.Items[i], want)
			}
		}
		data, err := page.Items[0].DecodeSubmessageData()
		if err != nil || data.Usage == nil || data.Usage.Input != 10 || data.Usage.CacheRead != 3 || data.Usage.Total != 15 {
			t.Fatalf("first block usage %+v %v", data, err)
		}
		tool, err := page.Items[2].DecodeSubmessageData()
		if err != nil || tool.CallID != "c1" || tool.Name != "chat.list" || tool.Output == "" || tool.Kind != "read" || page.Items[2].Status != model.MessageStatusSucceeded {
			t.Fatalf("tool block %+v %v", tool, err)
		}
		if turn.SubmessageCount != 4 || turn.Content != "先查时间\n\n已完成" || turn.Status != model.MessageStatusSucceeded {
			t.Fatalf("turn %+v", turn)
		}
		if turn.ReplyTo == "" {
			t.Fatal("replyTo lost")
		}
		entries, err := f.service.runEntries(t.Context(), run.AgentSessionID, run.InputEntryID, 0)
		if err != nil {
			t.Fatal(err)
		}
		first, err := f.service.entryRows(t.Context(), f.ref.SessionID, turn.ID, entries, nil)
		if err != nil {
			t.Fatal(err)
		}
		second, err := f.service.entryRows(t.Context(), f.ref.SessionID, turn.ID, entries, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(first) != len(second) {
			t.Fatal("projection is not deterministic", len(first), len(second))
		}
		for i := range first {
			if first[i].ID != second[i].ID || first[i].Position != second[i].Position || first[i].Status != second[i].Status {
				t.Fatalf("projection drifted at %d: %+v %+v", i, first[i], second[i])
			}
		}
	})
}

func TestTurnSkipsEmptyAndRedactedBlocks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{
				{Type: llm.PartReasoning, Native: []byte(`{"type":"redacted_thinking"}`)},
				{Type: llm.PartText, Text: ""},
				{Type: llm.PartText, Text: "正文"},
			}}}, nil
		})
		run := f.send(t, "hi")
		f.wait(t, run)
		turn := turnMessage(t, f)
		page := turnBlocks(t, store, f.ref, turn.ID)
		if len(page.Items) != 1 || page.Items[0].Type != model.SubmessageTypeText || page.Items[0].Content != "正文" || turn.SubmessageCount != 1 {
			t.Fatalf("empty or redacted blocks were persisted: %+v count=%d", page.Items, turn.SubmessageCount)
		}
	})
}

func TestInterruptTurnsRebuildsBlocksFromEntries(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		agentStore := agentdb.New(h)
		ctx := t.Context()
		session, err := agentStore.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		parts, err := json.Marshal([]llm.Message{{Role: llm.RoleAssistant, Parts: []llm.Part{
			{Type: llm.PartText, Text: "partial answer"},
			{Type: llm.PartToolCall, ToolCall: &llm.ToolCall{ID: "c1", Name: "current_time", Arguments: []byte(`{}`)}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		content := agentdb.NewContent(session.ID, "json", parts)
		output := agentdb.NewContent(session.ID, "json", []byte(`[{"role":"tool","parts":[{"type":"text","text":"tool output"}]}]`))
		definition, err := json.Marshal(struct {
			Tool      tool.ResolvedTool `json:"tool"`
			Arguments jsontext.Value    `json:"arguments"`
		}{tool.ResolvedTool{ID: "current_time", DefinitionID: "current_time", Name: "current_time"}, jsontext.Value(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		request := agentdb.NewContent(session.ID, "json", definition)
		input := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: session.ID, Kind: "message", Role: "user", Source: "input"}
		input.InputEntryID = input.ID
		if err := agentStore.Append(ctx, &input); err != nil {
			t.Fatal(err)
		}
		assistant := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: session.ID, Kind: "message", Role: "assistant", Source: "model", Status: "running", InputEntryID: input.ID, ContentID: content.ID}
		if err := agentStore.Append(ctx, &assistant, content); err != nil {
			t.Fatal(err)
		}
		toolEntry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: session.ID, Kind: "message", Role: "tool", Source: "tool", Status: "running", InputEntryID: input.ID, AssistantEntryID: assistant.ID, ProviderCallID: "c1", ToolID: "current_time", ContentID: output.ID, RequestContentID: request.ID}
		if err := agentStore.Append(ctx, &toolEntry, output, request); err != nil {
			t.Fatal(err)
		}
		if err := agentStore.InterruptRunning(ctx); err != nil {
			t.Fatal(err)
		}

		payload := builtinJSON(t, model.BuiltinMessageData{TaskIDs: []base.TaskID{}, ResultFiles: []base.FileID{}, Turn: &model.TurnSummary{StartedAt: time.Now()}})
		turn, err := f.service.appendMessage(ctx, model.ChatMessage{SessionID: f.ref.SessionID, SenderID: "assistant", SenderName: "Morning", IsSelf: false, Status: model.MessageStatusRunning, Type: base.MessageTypeText, ReplyTo: "input-1", Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		stale := model.Submessage{SessionID: f.ref.SessionID, MessageID: turn.ID, Position: 9, ID: "stale.0", Step: string(assistant.ID), Type: model.SubmessageTypeText, Status: model.MessageStatusRunning, Content: "stale"}
		if err := store.SaveSubmessage(ctx, stale); err != nil {
			t.Fatal(err)
		}
		if err := f.service.InterruptTurns(ctx); err != nil {
			t.Fatal(err)
		}
		saved, err := store.ChatMessage(ctx, f.ref.SessionID, turn.ID)
		if err != nil || saved.Status != model.MessageStatusInterrupted {
			t.Fatalf("turn not interrupted: %+v %v", saved, err)
		}
		page := turnBlocks(t, store, f.ref, turn.ID)
		if len(page.Items) != 2 || page.Items[0].Content != "partial answer" || page.Items[0].Status != model.MessageStatusInterrupted || page.Items[0].Position != 0 {
			t.Fatalf("blocks were not rebuilt from entries: %+v", page.Items)
		}
		toolData, err := page.Items[1].DecodeSubmessageData()
		if err != nil || page.Items[1].Type != model.SubmessageTypeTool || page.Items[1].Position != 1 || toolData.Kind != "other" || toolData.Output != "tool output" {
			t.Fatalf("reconciled tool block lost kind or output: %+v %v", page.Items[1], err)
		}
		if saved.SubmessageCount != 2 {
			t.Fatalf("count not reconciled: %d", saved.SubmessageCount)
		}
	})
}

func TestCompactionProjectsSeparateMessage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		input, err := f.service.appendMessage(t.Context(), model.ChatMessage{SessionID: f.ref.SessionID, SenderID: string(f.subject), Type: base.MessageTypeText, Content: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		a := &access{s: f.service, cfg: model.RunConfig{Sessions: []model.SessionRef{f.ref}}, turnID: string(base.NewBuiltinMessageID()), inputID: input.ID, opened: true, taskIDs: []base.TaskID{}, startedAt: sqltype.NormalizeTime(time.Now())}
		entry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: base.NewAgentSessionID(), Kind: "compaction", Status: "succeeded", StartedAt: time.Now(), FinishedAt: time.Now()}
		a.projectCompaction(t.Context(), entry, "compressed history")
		page, err := store.ChatMessages(t.Context(), model.MessageQuery{SessionID: f.ref.SessionID, Start: "2000-01-01T00:00:00Z", Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var compaction *model.ChatMessage
		for i := range page.Items {
			if page.Items[i].ID != input.ID {
				compaction = &page.Items[i]
			}
		}
		if compaction == nil || compaction.SenderName != "morning" || compaction.Status != model.MessageStatusSucceeded || compaction.ReplyTo != input.ID || compaction.Content != "The context has been compacted." || compaction.SubmessageCount != 1 {
			t.Fatalf("compaction message %+v", compaction)
		}
		if data := turnOf(t, *compaction); data.TaskIDs == nil || data.ResultFiles == nil {
			t.Fatalf("compaction empty references must remain arrays: %s", compaction.Payload.Bytes())
		}
		blocks := turnBlocks(t, store, f.ref, compaction.ID)
		if len(blocks.Items) != 1 || blocks.Items[0].Type != model.SubmessageTypeCompaction || blocks.Items[0].Content != "compressed history" || blocks.Items[0].Step != string(entry.ID) {
			t.Fatalf("compaction block %+v", blocks.Items)
		}
	})
}

func TestCompactionBeforeFirstPrepareProjects(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := h.Close(); err != nil {
					t.Error(err)
				}
			})
			compacted := 0
			f := newTurnFixture(t, store, h, func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				if agent.IsCompacting(ctx) {
					compacted++
					return llm.Response{Status: "completed", Text: "压缩摘要", Message: llm.TextMessage(llm.RoleAssistant, "压缩摘要")}, nil
				}
				return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
			})
			f.wait(t, f.send(t, strings.Repeat("压缩测试", 2100)))
			if compacted != 0 {
				t.Fatalf("compaction ran without history: %d", compacted)
			}
			f.wait(t, f.send(t, "second"))
			if compacted == 0 {
				t.Fatal("compaction did not run")
			}
			var compaction *model.ChatMessage
			for _, m := range f.messages(t) {
				if m.Content == "The context has been compacted." {
					value := m
					compaction = &value
				}
			}
			if compaction == nil || compaction.SubmessageCount != 1 {
				t.Fatalf("compaction message missing: %+v", compaction)
			}
			blocks := turnBlocks(t, store, f.ref, compaction.ID)
			if len(blocks.Items) != 1 || blocks.Items[0].Type != model.SubmessageTypeCompaction || blocks.Items[0].Content != "压缩摘要" {
				t.Fatalf("compaction block %+v", blocks.Items)
			}
		})
	})
}

func TestStreamingBlockMatchesFinalProjection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		payload, err := sqltype.EncodeJSON(model.BuiltinMessageData{TaskIDs: []base.TaskID{}, ResultFiles: []base.FileID{}, Turn: &model.TurnSummary{StartedAt: time.Now()}})
		if err != nil {
			t.Fatal(err)
		}
		turn, err := f.service.appendMessage(t.Context(), model.ChatMessage{SessionID: f.ref.SessionID, SenderID: "assistant", SenderName: "Morning", IsSelf: false, Status: model.MessageStatusRunning, Type: base.MessageTypeText, Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		entryID := base.NewAgentEntryID()
		a := &access{s: f.service, cfg: model.RunConfig{Sessions: []model.SessionRef{f.ref}}, turnID: turn.ID, opened: true, startedAt: sqltype.NormalizeTime(time.Now()), toolBlocks: map[string]string{}, toolKinds: map[string]string{}}
		a.projectEvent(t.Context(), entryID, llm.Event{Type: llm.EventTextDelta, Index: 0, Kind: llm.PartText, Delta: "hi"})
		running := turnBlocks(t, store, f.ref, turn.ID)
		if len(running.Items) != 1 || running.Items[0].ID != string(entryID)+".0" || running.Items[0].Position != 0 || running.Items[0].Content != "" || running.Items[0].Status != "running" {
			t.Fatalf("streamed block %+v", running.Items)
		}
		a.projectModel(t.Context(), entryID, []llm.Part{
			{Type: llm.PartReasoning, Native: []byte(`{"type":"redacted_thinking"}`)},
			{Type: llm.PartText, Text: "hi"},
		}, nil, nil, time.Now())
		final := turnBlocks(t, store, f.ref, turn.ID)
		if len(final.Items) != 1 || final.Items[0].ID != running.Items[0].ID || final.Items[0].Position != 0 || final.Items[0].Content != "hi" {
			t.Fatalf("final projection moved the streamed row: %+v vs %+v", final.Items, running.Items)
		}
	})
}

func TestFlushSegmentRebuildsTurnOnCanceledContext(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		agentStore := agentdb.New(h)
		ctx := t.Context()
		session, err := agentStore.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		parts, err := json.Marshal([]llm.Message{{Role: llm.RoleAssistant, Parts: []llm.Part{
			{Type: llm.PartText, Text: "partial answer"},
			{Type: llm.PartToolCall, ToolCall: &llm.ToolCall{ID: "c1", Name: "current_time", Arguments: []byte(`{}`)}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		content := agentdb.NewContent(session.ID, "json", parts)
		output := agentdb.NewContent(session.ID, "json", []byte(`[{"role":"tool","parts":[{"type":"text","text":"tool output"}]}]`))
		definition, err := json.Marshal(struct {
			Tool      tool.ResolvedTool `json:"tool"`
			Arguments jsontext.Value    `json:"arguments"`
		}{tool.ResolvedTool{ID: "current_time", DefinitionID: "current_time", Name: "current_time"}, jsontext.Value(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		request := agentdb.NewContent(session.ID, "json", definition)
		input := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: session.ID, Kind: "message", Role: "user", Source: "input"}
		input.InputEntryID = input.ID
		if err := agentStore.Append(ctx, &input); err != nil {
			t.Fatal(err)
		}
		assistant := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: session.ID, Kind: "message", Role: "assistant", Source: "model", Status: "succeeded", InputEntryID: input.ID, ContentID: content.ID}
		if err := agentStore.Append(ctx, &assistant, content); err != nil {
			t.Fatal(err)
		}
		toolEntry := agentmodel.Entry{ID: base.NewAgentEntryID(), SessionID: session.ID, Kind: "message", Role: "tool", Source: "tool", Status: "running", InputEntryID: input.ID, AssistantEntryID: assistant.ID, ProviderCallID: "c1", ToolID: "current_time", ContentID: output.ID, RequestContentID: request.ID}
		if err := agentStore.Append(ctx, &toolEntry, output, request); err != nil {
			t.Fatal(err)
		}
		payload := builtinJSON(t, model.BuiltinMessageData{TaskIDs: []base.TaskID{}, ResultFiles: []base.FileID{}, Turn: &model.TurnSummary{StartedAt: time.Now()}})
		turn, err := f.service.appendMessage(ctx, model.ChatMessage{SessionID: f.ref.SessionID, SenderID: "assistant", SenderName: "Morning", IsSelf: false, Status: model.MessageStatusRunning, Type: base.MessageTypeText, ReplyTo: "input-1", Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		a := &access{
			s:           f.service,
			cfg:         model.RunConfig{Sessions: []model.SessionRef{f.ref}},
			handle:      agent.Handle{SessionID: session.ID, InputEntryID: input.ID},
			turnID:      turn.ID,
			replyTo:     "input-1",
			opened:      true,
			startedAt:   sqltype.NormalizeTime(time.Now()),
			segmentText: []string{"partial answer"},
			taskIDs:     []base.TaskID{},
			toolBlocks:  map[string]string{},
			toolKinds:   map[string]string{},
		}
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if err := a.flushSegment(canceledCtx, model.MessageStatusCanceled, "", 0); err != nil {
			t.Fatalf("flushSegment on canceled ctx: %v", err)
		}
		saved, err := store.ChatMessage(ctx, f.ref.SessionID, turn.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.SubmessageCount != 2 {
			t.Fatalf("SubmessageCount = %d, want 2 after canceled flushSegment rebuild", saved.SubmessageCount)
		}
		page := turnBlocks(t, store, f.ref, turn.ID)
		if len(page.Items) != 2 || page.Items[0].Status != model.MessageStatusSucceeded || page.Items[1].Status != model.MessageStatusCanceled {
			t.Fatalf("rebuilt submessages on canceled ctx = %+v", page.Items)
		}
	})
}
