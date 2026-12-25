package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestChatDiscoversAndCallsSkillOperations(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		phase := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			phase++
			if len(req.Tools) != 4 && !req.DisableTools {
				t.Errorf("unexpected direct declarations: %+v", req.Tools)
			}
			switch phase {
			case 1:
				return toolCallsResponse(llm.ToolCall{ID: "discover-write", Name: "search", Arguments: jsontext.Value(`{"q":"save skill"}`)}), nil
			case 2:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), `"name":"skill.save"`) {
					t.Error("write operation was not discovered")
				}
				return toolCallsResponse(llm.ToolCall{ID: "write", Name: "call", Arguments: jsontext.Value(`{"name":"skill.save","args":{"op":"create","skillID":"catalog_fixture","name":"Fixture method","content":"Keep exact receipts."}}`)}), nil
			case 3:
				return toolCallsResponse(llm.ToolCall{ID: "discover-read", Name: "search", Arguments: jsontext.Value(`{"q":"skill list"}`)}), nil
			case 4:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), `"name":"skill.list"`) {
					t.Error("read operation was not discovered")
				}
				return toolCallsResponse(llm.ToolCall{ID: "read", Name: "call", Arguments: jsontext.Value(`{"name":"skill.list","args":{"skillID":"catalog_fixture"}}`)}), nil
			default:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), "Keep exact receipts.") {
					t.Error("actual persisted method was not read")
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Method saved and read.")}, nil
			}
		})
		resources := aiservice.New(store, nil, f.service.tools, nil)
		if err := f.service.tools.Register(morningtool.SkillEntries(f.service.accounts, resources)...); err != nil {
			t.Fatal(err)
		}
		f.service.settings = turnSettings{`{"maxSteps":6,"timeoutSeconds":10}`}
		execution, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: "text", Content: "Save a method and read it back."}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID); err != nil {
			t.Fatal(err)
		}
		entries, err := f.agents.Store().Entries(t.Context(), execution.AgentSessionID, execution.InputEntryID, 0, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for providerID, target := range map[string]string{"write": "skill.save", "read": "skill.list"} {
			if !slices.ContainsFunc(entries, func(e agentmodel.Entry) bool {
				return e.ProviderCallID == providerID && e.ToolID == target && e.Status == "succeeded"
			}) {
				t.Fatalf("resolved target missing from audit: %s %+v", target, entries)
			}
		}
		row, err := resources.Skill(t.Context(), "catalog_fixture")
		if err != nil || row.Content != "Keep exact receipts." || phase != 5 {
			t.Fatal(row, phase, err)
		}
	})
}

// TestChatFirstTurnDeclaresOnlyFrozenTools pins AC-1: every turn declares exactly search, call, execute and ask_user,
// with no raw editor and a bounded wire size, even when an older saved configuration still lists tool IDs.
func TestChatFirstTurnDeclaresOnlyFrozenTools(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		turns := 0
		fixture := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			turns++
			names := []string{}
			for _, declared := range req.Tools {
				names = append(names, declared.Name)
				if declared.Kind == llm.ToolCustom {
					t.Errorf("raw tool declared: %+v", declared)
				}
			}
			if !slices.Equal(names, []string{"search", "call", "execute", "ask_user"}) || req.TextTool != "" {
				t.Errorf("turn %d declarations = %v, text tool %q", turns, names, req.TextTool)
			}
			body, err := llm.RequestBody(req)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]jsontext.Value
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			if size := len(fields["tools"]); size == 0 || size > 1700 {
				t.Errorf("first-turn tool wire = %d bytes, want 1..1700", size)
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Ready.")}, nil
		})
		fixture.service.settings = turnSettings{`{"toolIDs":["current_time","fs_apply_patch"],"maxSteps":3}`}
		fixture.wait(t, fixture.send(t, "Hello"))
		fixture.wait(t, fixture.send(t, "Again"))
		if turns != 2 {
			t.Fatalf("model turns = %d", turns)
		}
		output, err := fixture.catalog.Call(morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true}), "chat.list", "", jsontext.Value(`{"kind":"config"}`))
		if err != nil || strings.Contains(output, "toolIDs") {
			t.Fatalf("chat.list config still exposes tool selection: %s %v", output, err)
		}
	})
}

func TestChatReadsFixtureWithNativeID(t *testing.T) {
	t.Parallel()
	streams := map[string]string{
		llm.ProtocolResponses: `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc1","call_id":"read1","name":"call","arguments":"{\"name\":\"doc.read\",\"args\":{\"path\":\"/data/source.md\"}}"}}

data: {"type":"response.completed","response":{"id":"r1","status":"completed","output":[{"type":"function_call","id":"fc1","call_id":"read1","name":"call","arguments":"{\"name\":\"doc.read\",\"args\":{\"path\":\"/data/source.md\"}}"}]}}`,
		llm.ProtocolCompletions: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read1","function":{"name":"call","arguments":"{\"name\":\"doc.read\",\"args\":{\"path\":\"/data/source.md\"}}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]",
		llm.ProtocolAnthropic: `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"read1","name":"call","input":{}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"name\":\"doc.read\",\"args\":{\"path\":\"/data/source.md\"}}"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}

data: {"type":"message_stop"}`,
		llm.ProtocolGemini: `data: {"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"call","args":{"name":"doc.read","args":{"path":"/data/source.md"}}}}]}}]}`,
	}
	for protocol, stream := range streams {
		t.Run(protocol, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil || !strings.Contains(string(body), `"name":"call"`) {
						t.Errorf("missing declaration: %v", err)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, stream+"\n\n")
				}))
				defer server.Close()
				rounds := 0
				fixture := newTurnFixture(t, store, handle, func(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
					rounds++
					req.Model.Protocol, req.Model.BaseURL, req.Model.Info.Streaming = protocol, server.URL, true
					if rounds == 1 {
						response, err := llm.New(server.Client(), nil).Generate(ctx, req, emit)
						if err != nil || len(response.ToolCalls) != 1 {
							t.Errorf("stream call: %+v, %v", response.ToolCalls, err)
						}
						return response, err
					}
					history, err := llm.RequestBody(req)
					if err != nil || !strings.Contains(string(history), "fixture-content-687") || !strings.Contains(string(history), `doc.read`) {
						t.Errorf("missing replayed read: %s %v", history, err)
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Read the document.")}, nil
				})
				chatWorkspacePatch(t, fixture.library, "*** Add File: /data/source.md\n+fixture-content-687")
				fixture.service.settings = turnSettings{`{"maxSteps":3}`}
				execution := fixture.send(t, "Read /data/source.md")
				fixture.wait(t, execution)
				entries, err := fixture.agents.Store().Entries(t.Context(), execution.AgentSessionID, execution.InputEntryID, 0, 0, 100)
				if err != nil || rounds != 2 || !slices.ContainsFunc(entries, func(entry agentmodel.Entry) bool { return entry.ToolID == "doc.read" && entry.Status == "succeeded" }) {
					t.Fatalf("recorded read: rounds=%d, err=%v", rounds, err)
				}
			})
		})
	}
}
