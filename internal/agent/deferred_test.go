package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type deferredTools struct {
	raw agent.Tools
	ask tool.ResolvedTool
}

func (d deferredTools) ResolveCall(_ context.Context, t tool.ResolvedTool, args jsontext.Value) (tool.ResolvedTool, jsontext.Value, error) {
	if t.ID == "call_tool" {
		return d.ask, jsontext.Value(`{}`), nil
	}
	return t, args, nil
}
func (d deferredTools) Execute(ctx context.Context, t tool.ResolvedTool, args jsontext.Value) (string, error) {
	if t.ID == "ask_user" {
		return "", &tool.Deferred{Principal: "fixture", SessionID: "chat", MessageID: "message", Input: jsontext.Value(`{"questions":[]}`)}
	}
	return d.raw.Execute(ctx, t, args)
}

func TestDeferredCustomHistoryCoexists(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{llm.ProtocolResponses, llm.ProtocolCompletions, llm.ProtocolAnthropic, llm.ProtocolGemini} {
		t.Run(origin, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				effects := 0
				selected, raw := rawFixture(t, func(input string) (string, error) {
					effects++
					if input != rawPatch {
						t.Error("raw bytes changed")
					}
					return "recorded raw result", nil
				})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					rawProviderReply(t, w, origin, rawPatch, origin == llm.ProtocolResponses || origin == llm.ProtocolCompletions)
				}))
				defer server.Close()
				req := rawRequest(origin, server.URL, selected)
				dispatch := tool.ResolvedTool{ID: "call_tool", InputSchema: jsontext.Value(`{"type":"object"}`), TimeoutSeconds: 1, ReadOnly: true}
				req.Tools = append(req.Tools, dispatch)
				ask := dispatch
				ask.ID = "ask_user"
				tools := deferredTools{raw: raw, ask: ask}
				phase := 0
				client := llm.New(server.Client(), nil)
				generator := generateFunc(func(ctx context.Context, r llm.Request, emit func(llm.Event) error) (llm.Response, error) {
					phase++
					if phase == 1 {
						return client.Generate(ctx, r, emit)
					}
					call := llm.ToolCall{ID: "call_question_1", Name: "call_tool", Arguments: jsontext.Value(`{"name":"ask_user","args":{}}`)}
					return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{call}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}}, nil
				})
				store := agentdb.New(h)
				service := agent.NewService(store)
				session, err := store.Resolve(t.Context(), "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				result, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: generator, Tools: tools})
				service.Close()
				if err != nil || !result.AwaitingInput || effects != 1 || phase != 2 {
					t.Fatalf("pending=%v effects=%d phase=%d err=%v", result.AwaitingInput, effects, phase, err)
				}
				waiting, _, err := store.Messages(t.Context(), session.ID)
				if err != nil {
					t.Fatal(err)
				}
				var original llm.ToolCall
				for _, m := range waiting {
					for _, p := range m.Parts {
						if p.ToolCall != nil && p.ToolCall.Kind == llm.ToolCustom {
							original = *p.ToolCall
						}
					}
					if m.ToolCallID == "call_question_1" {
						t.Fatal("pending got a fabricated result")
					}
				}
				if original.ID == "" || original.Transport == "" || original.Input != rawPatch {
					t.Fatalf("raw fact missing: %+v", original)
				}
				pending, err := store.Pending(t.Context(), session.ID)
				if err != nil || pending.ToolID != "ask_user" {
					t.Fatal(pending, err)
				}
				service = agent.NewService(agentdb.New(h))
				defer service.Close()
				if _, err := service.Notify(t.Context(), session.ID, "held completion", ""); err != nil {
					t.Fatal(err)
				}
				row, won, err := store.SettleDeferred(t.Context(), pending.ID, "fixture", "answered", jsontext.Value(`{"status":"answered","answers":[{"questionID":"q","optionIDs":["b"],"text":"甲"}]}`))
				if err != nil || !won {
					t.Fatal(row, won, err)
				}
				d, err := row.Deferred.Decode[agentmodel.Deferred]()
				if err != nil {
					t.Fatal(err)
				}
				resumed := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					foundRaw, foundAnswer := false, false
					for _, m := range r.Messages {
						for _, p := range m.Parts {
							if p.ToolCall != nil && p.ToolCall.Kind == llm.ToolCustom {
								foundRaw = true
								if p.ToolCall.ID != original.ID || p.ToolCall.Transport != original.Transport || p.ToolCall.Input != original.Input {
									t.Errorf("raw call rewritten: %+v", p.ToolCall)
								}
							}
						}
						if m.ToolCallID == original.ID && (m.ToolKind != llm.ToolCustom || m.ToolTransport != original.Transport) {
							t.Errorf("raw result transport rewritten: %+v", m)
						}
						if m.ToolCallID == "call_question_1" {
							foundAnswer = true
							if m.ToolName != "call_tool" || m.IsError {
								t.Errorf("bad delayed result: %+v", m)
							}
						}
					}
					if !foundRaw || !foundAnswer {
						t.Error("coexisting history missing")
					}
					before, err := json.Marshal(r.Messages)
					if err != nil {
						t.Fatal(err)
					}
					for _, target := range []string{llm.ProtocolResponses, llm.ProtocolCompletions, llm.ProtocolAnthropic, llm.ProtocolGemini} {
						wire := r
						wire.Model.Protocol = target
						wire.Model.CustomTools = target == llm.ProtocolResponses || target == llm.ProtocolCompletions
						body, err := llm.RequestBody(wire)
						if err != nil {
							t.Fatal(target, err)
						}
						if !strings.Contains(string(body), "call_question_1") || !strings.Contains(string(body), "held completion") || !strings.Contains(string(body), "answered") {
							t.Errorf("delayed pairing missing in %s: %s", target, body)
						}
						if !wire.Model.CustomTools && (strings.Contains(string(body), `"type":"custom_tool_call"`) || strings.Contains(string(body), `"type":"custom"`)) {
							t.Errorf("unsupported native replay in %s", target)
						}
					}
					after, err := json.Marshal(r.Messages)
					if err != nil || string(before) != string(after) {
						t.Fatal("adapter mutated recorded identities or transports", err)
					}
					return response("continued"), nil
				})
				if _, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, ResumeEntryID: d.ResumeEntryID, Request: request("continue", ""), Model: resumed, Tools: tools}); err != nil {
					t.Fatal(err)
				}
				if effects != 1 {
					t.Fatal("raw history executed twice")
				}
			})
		})
	}
}

func TestDeferredPairSurvivesCompaction(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		service := agent.NewService(agentdb.New(h))
		defer service.Close()
		session, err := service.Store().Resolve(t.Context(), "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: request("old input", ""), Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return response(strings.Repeat("Historical material. ", 900)), nil
		})}); err != nil {
			t.Fatal(err)
		}
		dispatch := tool.ResolvedTool{ID: "call_tool", InputSchema: jsontext.Value(`{"type":"object"}`), TimeoutSeconds: 1, ReadOnly: true}
		ask := dispatch
		ask.ID = "ask_user"
		req := request("question", "topic")
		req.Tools = []tool.ResolvedTool{dispatch}
		generator := generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			call := llm.ToolCall{ID: "pinned", Name: "call_tool", Arguments: jsontext.Value(`{}`)}
			return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{call}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}}, nil
		})
		if result, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: generator, Tools: deferredTools{ask: ask}}); err != nil || !result.AwaitingInput {
			t.Fatal(result, err)
		}
		pending, err := service.Store().Pending(t.Context(), session.ID)
		if err != nil {
			t.Fatal(err)
		}
		row, _, err := service.Store().SettleDeferred(t.Context(), pending.ID, "fixture", "answered", jsontext.Value(`{"status":"answered","text":"saved"}`))
		if err != nil {
			t.Fatal(err)
		}
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		resumed := request("continue", "")
		resumed.Model.Model.Info.ContextWindow = 2000
		compacted := false
		model := generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if agent.IsCompacting(ctx) {
				compacted = true
				for _, m := range r.Messages {
					if strings.Contains(m.Text(), "pinned") {
						t.Error("newly answered call was summarized before reaching model")
					}
				}
				return response("Earlier discussion summarized."), nil
			}
			callAt, resultAt := -1, -1
			for i, m := range r.Messages {
				for _, p := range m.Parts {
					if p.ToolCall != nil && p.ToolCall.ID == "pinned" {
						callAt = i
					}
				}
				if m.ToolCallID == "pinned" {
					resultAt = i
					if m.IsError || !strings.Contains(m.Text(), "saved") {
						t.Error("saved answer changed")
					}
				}
			}
			if callAt < 0 || resultAt != callAt+1 {
				t.Fatalf("delayed pair was split: %+v", r.Messages)
			}
			return response("continued"), nil
		})
		if _, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, ResumeEntryID: d.ResumeEntryID, Request: resumed, Model: model}); err != nil {
			t.Fatal(err)
		}
		if !compacted {
			t.Fatal("fixture did not exercise compaction")
		}
	})
}
