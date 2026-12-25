package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSessionKeyReuseAndCompactionKeepsOriginals(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	summaries := 0
	model := generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		if strings.Contains(r.Instructions, "Compact the conversation") {
			summaries++
			return response("保留用户目标与已完成的答复。"), nil
		}
		if r.Instructions != "current policy" {
			t.Fatal("old policy inherited")
		}
		return response(strings.Repeat("historical answer ", 350)), nil
	})
	var sessionID string
	for range 4 {
		req := request("keep this goal", "current policy")
		req.Model.Model.Info.ContextWindow = 8000
		_, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "shared", Request: req, Model: model})
		if err != nil {
			t.Fatal(err)
		}
		session, err := s.Store().Resolve(t.Context(), "", "test", "shared")
		if err != nil {
			t.Fatal(err)
		}
		if sessionID != "" && sessionID != string(session.ID) {
			t.Fatal("key did not reuse context")
		}
		sessionID = string(session.ID)
	}
	row, err := s.Store().Resolve(t.Context(), "", "test", "shared")
	if err != nil {
		t.Fatal(err)
	}
	if summaries == 0 || row.CompactionID == "" {
		t.Fatal("context was not compacted")
	}
	entries, err := s.Store().Entries(t.Context(), row.ID, "", 0, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	inputs := 0
	for _, e := range entries {
		if e.Source == "input" {
			inputs++
		}
	}
	if inputs != 4 {
		t.Fatal("compaction deleted originals", inputs)
	}
	messages, _, err := s.Store().Messages(t.Context(), row.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(messages)
	if !strings.Contains(string(raw), "keep this goal") || !strings.Contains(string(raw), "Historical conversation summary") {
		t.Fatal("goal or summary missing")
	}
	old := row.CompactionID
	req := request("next goal", "current policy")
	req.Model.Model.Info.ContextWindow = 3000
	_, err = s.Run(t.Context(), agent.Call{SessionID: row.ID, Request: req, Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
		return response(""), nil
	})})
	if err == nil {
		t.Fatal("empty compression accepted")
	}
	row, err = s.Store().Session(t.Context(), row.ID)
	if err != nil || row.CompactionID != old {
		t.Fatal("failed compaction replaced anchor", err)
	}
	entries, _ = s.Store().Entries(t.Context(), row.ID, "", 0, 0, 200)
	last := entries[len(entries)-1]
	if last.Kind != "compaction" || last.Status != "failed" {
		t.Fatal("failed summary missing", last)
	}
	var x agentmodel.Execution
	for _, e := range entries {
		if e.ID == last.InputEntryID {
			x, _ = e.Execution.Decode[agentmodel.Execution]()
		}
	}
	if x.Status != "failed" {
		t.Fatal("compaction failure not reflected in loop")
	}
}

func TestHistoricalToolRejectionDoesNotReplayOrReviveSystem(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s := agent.NewService(agentdb.New(h))
		defer s.Close()
		var effects []string
		tools := toolFunc(func(_ context.Context, selected tool.ResolvedTool, _ jsontext.Value) (string, error) {
			effects = append(effects, selected.ID)
			return "effect committed", nil
		})
		checkHistory := func(r llm.Request) {
			t.Helper()
			for _, selected := range r.Tools {
				if selected.Name == "forbidden" {
					t.Fatal("historical rejection revived a forbidden capability")
				}
			}
			seen := map[string]int{}
			for _, message := range r.Messages {
				if message.Role == "system" || strings.Contains(message.Text(), "OLD SYSTEM") {
					t.Fatal("historical system instruction revived")
				}
				if message.Role != llm.RoleTool {
					continue
				}
				seen[message.ToolCallID]++
				switch message.ToolCallID {
				case "completed":
					if message.IsError || message.Text() != "effect committed" {
						t.Fatalf("completed effect lost: %+v", message)
					}
				case "unexecuted":
					if !message.IsError || !strings.Contains(message.Text(), "not selected") {
						t.Fatalf("unselected tool rejection lost: %+v", message)
					}
				default:
					t.Fatalf("unexpected historical tool result: %+v", message)
				}
			}
			if len(seen) != 2 || seen["completed"] != 1 || seen["unexecuted"] != 1 {
				t.Fatalf("incomplete or duplicate history: %v", seen)
			}
		}
		first := true
		model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if r.Instructions != "current policy" {
				t.Fatal("current policy lost")
			}
			if first {
				first = false
				return callsResponse(llm.ToolCall{ID: "completed", Name: "allowed", Arguments: jsontext.Value(`{}`)}, llm.ToolCall{ID: "unexecuted", Name: "forbidden", Arguments: jsontext.Value(`{}`)}), nil
			}
			checkHistory(r)
			return response("resumed safely"), nil
		})
		bad := request("first", "current policy")
		bad.Model.Messages = append([]llm.Message{{Role: "system", Parts: []llm.Part{{Type: llm.PartText, Text: "OLD SYSTEM"}}}}, bad.Model.Messages...)
		if _, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "rejected", Request: bad, Model: model, Tools: tools}); err == nil {
			t.Fatal("system message accepted as conversation input")
		}
		sessions, err := s.Store().Sessions(t.Context(), "", "", 10)
		if err != nil || len(sessions) != 0 {
			t.Fatalf("rejected system input left a session: %+v %v", sessions, err)
		}
		req := request("first", "current policy")
		req.Tools = []tool.ResolvedTool{{ID: "allowed", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}}
		result, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "rejected", Request: req, Model: model, Tools: tools})
		if err != nil || result.Response.Text != "resumed safely" || !slices.Equal(effects, []string{"allowed"}) {
			t.Fatalf("rejection executed a tool or blocked correction: %q %v %v", result.Response.Text, effects, err)
		}
		result, err = s.Run(t.Context(), agent.Call{Scope: "test", Key: "rejected", Request: request("second", "new policy"), Tools: tools, Model: generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if r.Instructions != "new policy" || len(r.Tools) != 0 {
				t.Fatal("historical policy or capabilities revived")
			}
			checkHistory(r)
			return response("new turn safely"), nil
		})})
		if err != nil || result.Response.Text != "new turn safely" || !slices.Equal(effects, []string{"allowed"}) {
			t.Fatalf("historical effects replayed: %q %v %v", result.Response.Text, effects, err)
		}
	})
}

// TestHistoricalMissingToolRecordStaysUnexecuted models a process stopping after the model call but before the tool record is saved.
func TestHistoricalMissingToolRecordStaysUnexecuted(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		store := agentdb.New(h)
		s := agent.NewService(store)
		defer s.Close()
		session, err := store.Resolve(t.Context(), "", "test", "missing-record")
		if err != nil {
			t.Fatal(err)
		}
		message := toolResponse("unexecuted", "forbidden").Message
		raw, err := json.Marshal([]llm.Message{message})
		if err != nil {
			t.Fatal(err)
		}
		content := agentdb.NewContent(session.ID, "json", raw)
		entry := agentmodel.Entry{SessionID: session.ID, Kind: "message", Role: "assistant", Source: "model", Status: "succeeded", ContentID: content.ID}
		if err := store.Append(t.Context(), &entry, content); err != nil {
			t.Fatal(err)
		}
		result, err := s.Run(t.Context(), agent.Call{SessionID: session.ID, Request: request("second", "new policy"), Model: generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if r.Instructions != "new policy" || len(r.Tools) != 0 {
				t.Fatal("historical capabilities revived")
			}
			var results []llm.Message
			for _, message := range r.Messages {
				if message.Role == llm.RoleTool {
					results = append(results, message)
				}
			}
			if len(results) != 1 || results[0].ToolCallID != "unexecuted" || !results[0].IsError || !strings.Contains(results[0].Text(), "no completed execution record") {
				t.Fatalf("unsafe inherited context: %+v", r.Messages)
			}
			return response("resumed safely"), nil
		})})
		if err != nil || result.Response.Text != "resumed safely" {
			t.Fatalf("missing historical record executed or blocked the new turn: %q %v", result.Response.Text, err)
		}
	})
}

func TestCompactionDuringToolLoopKeepsGoalAndPairs(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		s := agent.NewService(agentdb.New(handle))
		defer s.Close()
		session, err := s.Store().Resolve(t.Context(), "", "test", "long-tools")
		if err != nil {
			t.Fatal(err)
		}
		selected, err := tool.ResolveHTTP("lookup", "Lookup", "Read data", tool.HTTPToolConfig{URL: "https://example.test", Method: "GET", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)})
		if err != nil {
			t.Fatal(err)
		}
		req := request("CURRENT GOAL MUST SURVIVE", "current policy")
		req.MaxSteps = 9
		req.Model.Model.Info.ContextWindow = 7000
		req.Model.CacheKey = "chat:fixture"
		req.Tools = []tool.ResolvedTool{selected}
		summaries, calls := 0, 0
		model := generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if r.CacheKey != "chat:fixture" {
				t.Errorf("request CacheKey = %q, want %q (compaction=%v)", r.CacheKey, "chat:fixture", strings.Contains(r.Instructions, "Compact the conversation"))
			}
			if strings.Contains(r.Instructions, "Compact the conversation") {
				summaries++
				if strings.Contains(r.Messages[0].Text(), "no completed execution record") {
					t.Error("compaction replaced a successful result with an incomplete exchange")
				}
				return response("已读取资料，继续完成当前目标。"), nil
			}
			calls++
			raw, _ := json.Marshal(r.Messages)
			if !strings.Contains(string(raw), "CURRENT GOAL MUST SURVIVE") {
				t.Fatal("active goal lost")
			}
			pending := map[string]bool{}
			for _, m := range r.Messages {
				if m.Role == llm.RoleTool {
					if m.IsError || !strings.Contains(m.Text(), "资料") {
						t.Errorf("successful tool evidence lost before compaction: %+v", m)
					}
					if !pending[m.ToolCallID] {
						t.Fatal("orphan result")
					}
					delete(pending, m.ToolCallID)
				}
				for _, p := range m.Parts {
					if p.Type == llm.PartToolCall {
						pending[p.ToolCall.ID] = true
					}
				}
			}
			if len(pending) > 0 {
				t.Fatal("incomplete tool exchange")
			}
			if calls == 9 {
				return response("done"), nil
			}
			if err := s.Steer(session.ID, fmt.Sprintf("correction %d", calls), ""); err != nil {
				t.Fatal(err)
			}
			return toolResponse(fmt.Sprint(calls), "lookup"), nil
		})
		_, err = s.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: model, Tools: toolFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
			return strings.Repeat("资料", 900), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if summaries < 2 {
			t.Fatal("expected repeated active-loop compaction", summaries)
		}
		rows, err := s.Store().Entries(t.Context(), session.ID, "", 0, 0, 200)
		if err != nil {
			t.Fatal(err)
		}
		tools := 0
		for _, e := range rows {
			if e.Role == "tool" {
				tools++
			}
		}
		if tools != 8 {
			t.Fatal("original tools lost", tools)
		}
	})
}

// toolResponse is a complete model tool-call output.
func toolResponse(id, name string) llm.Response {
	call := llm.ToolCall{ID: id, Name: name, Arguments: jsontext.Value(`{}`)}
	return llm.Response{Status: "completed", Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}, ToolCalls: []llm.ToolCall{call}}
}

type toolFunc func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error)

func (f toolFunc) Execute(ctx context.Context, t tool.ResolvedTool, v jsontext.Value) (string, error) {
	return f(ctx, t, v)
}

func TestReuseWithSmallerModelCompactsLargeCompletedAnswer(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	req := request("previous goal", "previous policy")
	req.Model.Model.Info.ContextWindow = 100000
	_, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "large-answer", Request: req, Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
		return response(strings.Repeat("长报告内容", 4000)), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	req = request("NEW GOAL", "new policy")
	req.Model.Model.Info.ContextWindow = 5000
	summaries := 0
	_, err = s.Run(t.Context(), agent.Call{Scope: "test", Key: "large-answer", Request: req, Model: generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		if err := r.CheckInputBudget(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.Instructions, "Compact the conversation") {
			summaries++
			return response("保留旧报告中的已知信息。"), nil
		}
		raw, _ := json.Marshal(r.Messages)
		if !strings.Contains(string(raw), "NEW GOAL") || !strings.Contains(string(raw), "Historical conversation summary") {
			t.Fatal("missing active input or summary")
		}
		return response("answer"), nil
	})})
	if err != nil || summaries < 2 {
		t.Fatal("failed to compact large previous answer", err, summaries)
	}
}

// Compaction uses only readable content; native protocol items and encrypted reasoning do not enter summary requests.
func TestCompactionMaterialOmitsProtocolPayloads(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	signed := llm.Response{Status: "completed", Text: strings.Repeat("历史答复", 900), Message: llm.Message{Role: llm.RoleAssistant, Origin: &llm.Origin{Protocol: "openai-responses", ProviderID: "p", Model: "test"}, Parts: []llm.Part{
		{Type: llm.PartReasoning, Native: jsontext.Value(`{"type":"reasoning","encrypted_content":"SECRET-REASONING"}`)},
		{Type: llm.PartText, Text: strings.Repeat("历史答复", 900), Native: jsontext.Value(`{"type":"message","id":"NATIVE-ID"}`)},
	}}}
	req := request("goal", "policy")
	req.Model.Model.Info.ContextWindow = 100000
	if _, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "native", Request: req, Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
		return signed, nil
	})}); err != nil {
		t.Fatal(err)
	}
	req = request("next", "policy")
	req.Model.Model.Info.ContextWindow = 4000
	summarized := false
	_, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "native", Request: req, Model: generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		if strings.Contains(r.Instructions, "Compact the conversation") {
			summarized = true
			raw, _ := json.Marshal(r.Messages)
			if strings.Contains(string(raw), "SECRET-REASONING") || strings.Contains(string(raw), "NATIVE-ID") || !strings.Contains(string(raw), "历史答复") {
				t.Error("compaction material carried protocol payloads or lost text")
			}
			return response("摘要"), nil
		}
		return response("done"), nil
	})})
	if err != nil || !summarized {
		t.Fatal("compaction did not run", err, summarized)
	}
}

func TestCompactionFitsLatestToolResult(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	previous := request("previous goal", "current policy")
	if _, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "fit-tool", Request: previous, Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
		return response(strings.Repeat("previous answer ", 100)), nil
	})}); err != nil {
		t.Fatal(err)
	}
	selected, err := tool.ResolveHTTP("lookup", "Lookup", "Read data", tool.HTTPToolConfig{URL: "https://example.test", Method: "GET", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)})
	if err != nil {
		t.Fatal(err)
	}
	req := request("CURRENT GOAL MUST SURVIVE", "current policy")
	req.Model.Model.Info.ContextWindow = 4000
	req.Tools = []tool.ResolvedTool{selected}
	full := "LATEST RESULT " + strings.Repeat("complete tool evidence ", 600)
	result, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "fit-tool", Request: req, Model: generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		if agent.IsCompacting(ctx) {
			for _, m := range r.Messages {
				if strings.Contains(m.Text(), "LATEST RESULT") {
					t.Fatal("latest tool result entered summary material")
				}
			}
			return response("Earlier work completed."), nil
		}
		if err := r.CheckInputBudget(); err != nil {
			t.Fatal("outgoing request exceeds budget", err)
		}
		goal, call, output := false, false, false
		for _, m := range r.Messages {
			goal = goal || m.Role == llm.RoleUser && m.Text() == "CURRENT GOAL MUST SURVIVE"
			for _, p := range m.Parts {
				call = call || p.ToolCall != nil && p.ToolCall.ID == "latest-call" && p.ToolCall.Name == "lookup"
			}
			if m.Role == llm.RoleTool {
				output = true
				if m.ToolCallID != "latest-call" || m.Text() == full || !strings.Contains(m.Text(), "was truncated; the full result remains in the tool call record") {
					t.Fatal("latest result lost identity or truncation notice", m)
				}
			}
		}
		if !goal {
			t.Fatal("current user goal lost")
		}
		if output {
			if !call {
				t.Fatal("latest tool call lost")
			}
			return response("finished using the fitted result"), nil
		}
		return toolResponse("latest-call", "lookup"), nil
	}), Tools: toolFunc(func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
		return full, nil
	})})
	if err != nil {
		t.Fatal("fit-capable request failed", err)
	}
	if result.Response.Text != "finished using the fitted result" || !strings.Contains(strings.Join(result.Limitations, "\n"), "was truncated") {
		t.Fatal("missing final answer or truncation limitation", result)
	}
	session, err := s.Store().Resolve(t.Context(), "", "test", "fit-tool")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := s.Store().Entries(t.Context(), session.ID, "", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	storedTool, storedLimitation, storedTruncation := false, false, false
	for _, entry := range entries {
		if entry.Role == "tool" {
			messages, err := s.Store().EntryMessages(t.Context(), entry)
			if err != nil || len(messages) != 1 || messages[0].Text() != full {
				t.Fatal("full tool record was changed", messages, err)
			}
			storedTool = true
		}
		if entry.Source == "input" {
			receipt, err := entry.Execution.Decode[agentmodel.Execution]()
			if err != nil {
				t.Fatal(err)
			}
			storedLimitation = storedLimitation || strings.Contains(strings.Join(receipt.Limitations, "\n"), "was truncated")
		}
		if entry.Role == "assistant" && entry.RequestContentID != "" {
			content, err := s.Store().Content(t.Context(), entry.RequestContentID)
			if err != nil {
				t.Fatal(err)
			}
			var snapshot agentmodel.RequestSnapshot
			if err := json.Unmarshal([]byte(content.Data), &snapshot); err != nil {
				t.Fatal(err)
			}
			for _, input := range snapshot.Inputs {
				storedTruncation = storedTruncation || input.Truncated
			}
		}
	}
	if !storedTool || !storedLimitation || !storedTruncation {
		t.Fatal("missing original tool output, receipt limitation, or truncated request snapshot", storedTool, storedLimitation, storedTruncation)
	}
}

func TestCompactionKeepsFittingContextWhenSummaryDoesNotImprove(t *testing.T) {
	t.Parallel()
	for _, size := range []int{500, 1400} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			s := sessionService(t)
			history := strings.Repeat("h", 300)
			if _, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "nonimproving", Request: request("previous goal", "policy"), Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
				return response(history), nil
			})}); err != nil {
				t.Fatal(err)
			}
			session, err := s.Store().Resolve(t.Context(), "", "test", "nonimproving")
			if err != nil {
				t.Fatal(err)
			}
			req := request("CURRENT GOAL", strings.Repeat("p", 2800))
			req.Model.Model.Info.ContextWindow = 2000
			original := req.Model
			messages, _, err := s.Store().Messages(t.Context(), session.ID)
			if err != nil {
				t.Fatal(err)
			}
			original.Messages = append(messages, req.Model.Messages...)
			used, limit, err := original.InputBudget()
			if err != nil || used <= original.Model.Info.AnalysisInputLimit() || used > limit {
				t.Fatalf("fixture must trigger compaction while fitting: used=%d limit=%d err=%v", used, limit, err)
			}
			summary := strings.Repeat("s", size)
			result, err := s.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				if agent.IsCompacting(ctx) {
					return response(summary), nil
				}
				if err := r.CheckInputBudget(); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(r.Messages, original.Messages) {
					t.Fatal("nonimproving summary replaced original context")
				}
				return response("continued with original context"), nil
			})})
			if err != nil || result.Response.Text != "continued with original context" {
				t.Fatal("valid original request rejected", result.Response.Text, err)
			}
			saved, err := s.Store().Session(t.Context(), session.ID)
			if err != nil || saved.CompactionID != session.CompactionID {
				t.Fatal("nonimproving summary activated", saved.CompactionID, err)
			}
			entries, err := s.Store().Entries(t.Context(), session.ID, "", 0, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			attempted := false
			for _, entry := range entries {
				attempted = attempted || entry.Kind == "compaction"
			}
			if !attempted {
				t.Fatal("fixture never generated a summary")
			}
		})
	}
}

func TestCompactionRejectsOversizedPinnedContextWithoutReplacingHistory(t *testing.T) {
	t.Parallel()
	for _, oversized := range []string{"input", "tools"} {
		t.Run(oversized, func(t *testing.T) {
			s := sessionService(t)
			if _, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "oversized", Request: request("previous goal", "policy"), Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
				return response(strings.Repeat("historical answer ", 300)), nil
			})}); err != nil {
				t.Fatal(err)
			}
			req := request("recent goal", "policy")
			req.Model.Model.Info.ContextWindow = 2000
			if _, err := s.Run(t.Context(), agent.Call{Scope: "test", Key: "oversized", Request: req, Model: generateFunc(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				if agent.IsCompacting(ctx) {
					return response("Valid historical summary."), nil
				}
				return response("Recent exchange completed."), nil
			})}); err != nil {
				t.Fatal(err)
			}
			session, err := s.Store().Resolve(t.Context(), "", "test", "oversized")
			if err != nil || session.CompactionID == "" {
				t.Fatal("fixture needs an active summary", session, err)
			}
			entries, err := s.Store().Entries(t.Context(), session.ID, "", 0, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			contents := make(map[string]string)
			for _, entry := range entries {
				if entry.ContentID != "" {
					content, err := s.Store().Content(t.Context(), entry.ContentID)
					if err != nil {
						t.Fatal(err)
					}
					contents[string(entry.ID)] = content.Data
				}
			}
			req = request("current goal", "policy")
			req.Model.Model.Info.ContextWindow = 2000
			large := strings.Repeat("cannot remove this ", 300)
			if oversized == "input" {
				req.Model.Messages = []llm.Message{llm.TextMessage(llm.RoleUser, large)}
			} else {
				selected, err := tool.ResolveHTTP("lookup", "Lookup", large, tool.HTTPToolConfig{URL: "https://example.test", Method: "GET", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)})
				if err != nil {
					t.Fatal(err)
				}
				req.Tools = []tool.ResolvedTool{selected}
			}
			_, err = s.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: generateFunc(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				if !agent.IsCompacting(ctx) {
					t.Fatal("oversized retained context reached the model")
				}
				return response("Candidate summary."), nil
			})})
			if !errors.Is(err, errors.ErrResourceExhausted) {
				t.Fatal("oversized pinned context must fail explicitly", err)
			}
			saved, err := s.Store().Session(t.Context(), session.ID)
			if err != nil || saved.CompactionID != session.CompactionID {
				t.Fatal("invalid candidate replaced previous summary", saved.CompactionID, err)
			}
			for _, entry := range entries {
				saved, err := s.Store().Entry(t.Context(), entry.ID)
				if err != nil || !reflect.DeepEqual(saved, entry) {
					t.Fatal("original entry changed", entry.ID, err)
				}
				if entry.ContentID != "" {
					content, err := s.Store().Content(t.Context(), entry.ContentID)
					if err != nil || content.Data != contents[string(entry.ID)] {
						t.Fatal("original content changed", entry.ID, err)
					}
				}
			}
		})
	}
}
