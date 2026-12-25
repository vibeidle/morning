package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type projectionModel struct {
	calls int
	seen  string
}

func (m *projectionModel) Generate(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
	m.calls++
	if m.calls == 1 {
		call := llm.ToolCall{ID: "provider-call-1", Name: "tool_a", Arguments: []byte(`{}`)}
		return llm.Response{Status: "completed", Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}, ToolCalls: []llm.ToolCall{call}}, nil
	}
	m.seen = req.Messages[len(req.Messages)-1].Text()
	return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
}

type projectionTools struct{}

func (projectionTools) Execute(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
	return "raw output", nil
}

type phoneProjectionTools struct{}

func (phoneProjectionTools) Execute(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
	return "phone 1234", nil
}

func TestToolProjectionUsesAfterToolOutput(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := agentdb.New(handle)
	agents := agent.NewService(store)
	t.Cleanup(agents.Close)

	var projected []agent.ToolProjection
	request := agent.Request{
		Model:    llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", ForwardID: "test", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 16000, ToolCalling: true}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "run")}},
		Tools:    []tool.ResolvedTool{{ID: "tool_a", Name: "tool_a", InputSchema: []byte(`{"type":"object","properties":{},"additionalProperties":false}`), TimeoutSeconds: 5}},
		MaxSteps: 3,
	}
	entered := make(chan base.AgentEntryID, 1)
	release := make(chan struct{})
	request.Hooks.AfterTool = func(ctx context.Context, _ tool.ResolvedTool, _ agent.ToolResult) (agent.ToolResult, error) {
		entered <- agent.EntryIDFrom(ctx)
		select {
		case <-release:
			return agent.ToolResult{Text: "phone ****"}, nil
		case <-ctx.Done():
			return agent.ToolResult{}, ctx.Err()
		}
	}
	request.Hooks.ToolResult = func(_ context.Context, result agent.ToolProjection) {
		projected = append(projected, result)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	model := &projectionModel{}
	run, err := agents.Start(ctx, agent.Call{Request: request, Model: model, Tools: phoneProjectionTools{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var toolID base.AgentEntryID
	select {
	case toolID = <-entered:
	case <-ctx.Done():
		t.Fatal("AfterTool did not enter")
	}
	live, err := store.Entry(ctx, toolID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := store.Content(ctx, live.ContentID)
	if err != nil || !strings.Contains(raw.Data, "phone 1234") || live.Status != "running" || !live.FinishedAt.IsZero() || live.ModelContentID != "" {
		t.Fatalf("raw result not recorded before AfterTool: contentID=%q status=%s output=%q err=%v", live.ContentID, live.Status, raw.Data, err)
	}
	for _, status := range []string{"running", "interrupted"} {
		pending := live
		pending.Status = status
		if messages, err := store.EntryMessages(ctx, pending); err != nil || len(messages) != 0 {
			t.Fatalf("%s result entered model history before AfterTool completed: %+v %v", status, messages, err)
		}
	}
	close(release)
	if err := agents.Wait(ctx, run); err != nil {
		t.Fatal(err)
	}
	if model.seen != "phone ****" {
		t.Fatalf("model saw %q", model.seen)
	}
	if len(projected) != 1 {
		t.Fatalf("projection callback ran %d times", len(projected))
	}
	if projected[0].Output != "phone ****" || projected[0].Status != "succeeded" || projected[0].ProviderCallID != "provider-call-1" || projected[0].AssistantEntryID == "" {
		t.Fatalf("projection did not use the transformed result: %+v", projected[0])
	}
	all, err := store.Entries(t.Context(), mustSession(t, store), "", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range all {
		if entry.ProviderCallID != "provider-call-1" {
			continue
		}
		found = true
		if entry.ModelContentID == "" || entry.ContentID != live.ContentID {
			t.Fatal("AfterTool output was not recorded separately from the original result")
		}
		content, err := store.Content(t.Context(), entry.ModelContentID)
		if err != nil || !strings.Contains(content.Data, "phone ****") {
			t.Fatalf("model-visible content %q %v", content.Data, err)
		}
	}
	if !found {
		t.Fatal("tool entry missing")
	}
}

func mustSession(t *testing.T, store *agentdb.Store) base.AgentSessionID {
	t.Helper()
	rows, err := store.Sessions(t.Context(), "", "", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("sessions %+v %v", rows, err)
	}
	return rows[0].ID
}

func TestToolProjectionRunsWhenAfterToolKeepsResult(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := agentdb.New(handle)
	agents := agent.NewService(store)
	t.Cleanup(agents.Close)

	var projected []agent.ToolProjection
	request := agent.Request{
		Model:    llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", ForwardID: "test", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 16000, ToolCalling: true}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "run")}},
		Tools:    []tool.ResolvedTool{{ID: "tool_a", Name: "tool_a", InputSchema: []byte(`{"type":"object","properties":{},"additionalProperties":false}`), TimeoutSeconds: 5}},
		MaxSteps: 3,
	}
	request.Hooks.AfterTool = func(_ context.Context, _ tool.ResolvedTool, result agent.ToolResult) (agent.ToolResult, error) {
		return result, nil
	}
	request.Hooks.ToolResult = func(_ context.Context, result agent.ToolProjection) {
		projected = append(projected, result)
	}
	if _, err := agents.Run(t.Context(), agent.Call{Request: request, Model: &projectionModel{}, Tools: projectionTools{}}); err != nil {
		t.Fatal(err)
	}
	if len(projected) != 1 || projected[0].Output != "raw output" || projected[0].Status != "succeeded" {
		t.Fatalf("unchanged result was not projected: %+v", projected)
	}
	all, err := store.Entries(t.Context(), mustSession(t, store), "", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range all {
		if entry.ProviderCallID == "provider-call-1" && entry.ModelContentID != "" {
			t.Fatal("unchanged result was saved again")
		}
	}
}

type mutableProjectionTools struct{ projectionTools }

func (mutableProjectionTools) ExecuteContent(context.Context, tool.ResolvedTool, jsontext.Value) (agent.ToolResult, error) {
	return agent.ToolResult{Content: []llm.Part{{Type: llm.PartText, Text: "raw output"}}}, nil
}

func TestToolProjectionRetainsRawContentBeforeHookMutation(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := agentdb.New(handle)
	agents := agent.NewService(store)
	defer agents.Close()
	req := request("run", "")
	req.Tools = []tool.ResolvedTool{{ID: "tool_a", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}}
	req.Hooks.AfterTool = func(_ context.Context, _ tool.ResolvedTool, result agent.ToolResult) (agent.ToolResult, error) {
		result.Content[0].Text = "transformed output"
		return result, nil
	}
	if _, err := agents.Run(t.Context(), agent.Call{Request: req, Model: &projectionModel{}, Tools: mutableProjectionTools{}}); err != nil {
		t.Fatal(err)
	}
	entries, err := store.Entries(t.Context(), mustSession(t, store), "", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Role != "tool" {
			continue
		}
		raw, err := store.Content(t.Context(), entry.ContentID)
		if err != nil {
			t.Fatal(err)
		}
		shown, err := store.Content(t.Context(), entry.ModelContentID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(raw.Data, "raw output") || strings.Contains(raw.Data, "transformed output") || !strings.Contains(shown.Data, "transformed output") {
			t.Fatalf("original and model-visible results conflated: raw=%s shown=%s", raw.Data, shown.Data)
		}
		return
	}
	t.Fatal("tool record missing")
}
