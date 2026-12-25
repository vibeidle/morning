package agent_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRecordedRawCallsRestartAndCompact(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{llm.ProtocolResponses, llm.ProtocolCompletions, llm.ProtocolAnthropic, llm.ProtocolGemini} {
		t.Run(protocol, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				var effects []string
				selected, executor := rawFixture(t, func(input string) (string, error) {
					effects = append(effects, input)
					return `{"status":"partial","applied":["A"],"failed":["B"]}`, nil
				})
				phase, n := 0, 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n++
					var body map[string]any
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Error(err)
					}
					raw, err := json.Marshal(body)
					if err != nil {
						t.Error(err)
					}
					current := protocol
					if phase > 0 {
						current = llm.ProtocolAnthropic
					}
					if n == 1 {
						rawProviderReply(t, w, current, rawPatch, protocol == llm.ProtocolResponses || protocol == llm.ProtocolCompletions)
						return
					}
					if phase == 1 {
						if !strings.Contains(string(raw), "partial") || !strings.Contains(string(raw), "Host tool result") {
							t.Errorf("restarted history lost receipt: %s", raw)
						}
						if strings.Contains(string(raw), `"tool_use"`) || strings.Contains(string(raw), `"custom_tool_call"`) {
							t.Errorf("unsupported native replay: %s", raw)
						}
					}
					text := "finished"
					if phase == 0 {
						text = strings.Repeat("Original historical answer. ", 400)
					}
					rawProviderReply(t, w, current, text, false)
				}))
				defer server.Close()
				store := agentdb.New(h)
				session, err := store.Resolve(t.Context(), "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				client := llm.New(server.Client(), nil)
				service := agent.NewService(store)
				result, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: rawRequest(protocol, server.URL, selected), Model: client, Tools: executor})
				service.Close()
				if err != nil || !result.WriteAttempted {
					t.Fatalf("initial call: attempted=%v error=%v", result.WriteAttempted, err)
				}
				service = agent.NewService(agentdb.New(h))
				defer service.Close()
				phase = 1
				req := rawRequest(llm.ProtocolAnthropic, server.URL, selected)
				if _, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: client, Tools: executor}); err != nil {
					t.Fatal(err)
				}
				phase = 2
				req.Model.Model.Info.ContextWindow = 3000
				summarized := false
				sawCall, sawResult := false, false
				model := generateFunc(func(ctx context.Context, r llm.Request, emit func(llm.Event) error) (llm.Response, error) {
					if strings.Contains(r.Instructions, "Compact the conversation") {
						summarized = true
						text := r.Messages[0].Text()
						sawCall = sawCall || strings.Contains(text, "fs_apply_patch")
						sawResult = sawResult || strings.Contains(text, "partial")
						return response("Already executed fs_apply_patch; A applied, B failed. Do not repeat A."), nil
					}
					return client.Generate(ctx, r, emit)
				})
				if _, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: model, Tools: executor}); err != nil {
					t.Fatal(err)
				}
				session, err = store.Session(t.Context(), session.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !summarized || !sawCall || !sawResult || session.CompactionID == "" || !slices.Equal(effects, []string{rawPatch}) {
					t.Fatalf("compacted=%v anchor=%s effects=%q", summarized, session.CompactionID, effects)
				}
				entries, err := store.Entries(t.Context(), session.ID, "", 0, 0, 100)
				if err != nil {
					t.Fatal(err)
				}
				var calls, results int
				for _, entry := range entries {
					if entry.Kind != "message" {
						continue
					}
					messages, err := store.EntryMessages(t.Context(), entry)
					if err != nil {
						t.Fatal(err)
					}
					for _, m := range messages {
						if m.Role == llm.RoleTool {
							results++
							if m.ToolKind != llm.ToolCustom || m.ToolTransport == "" || !strings.Contains(m.Text(), "partial") {
								t.Fatalf("result fact lost: %+v", m)
							}
						}
						for _, p := range m.Parts {
							if p.ToolCall != nil {
								calls++
								if p.ToolCall.Input != rawPatch || p.ToolCall.Name != selected.ID || p.ToolCall.Transport == "" {
									t.Fatalf("call fact lost: %+v", p.ToolCall)
								}
							}
						}
					}
				}
				if calls != 1 || results != 1 {
					t.Fatalf("original pairing changed: calls=%d results=%d", calls, results)
				}
			})
		})
	}
}

func TestRawPartialReceiptRetainsWriteMark(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"partial then corrected", "parse error", "failed write", "unknown write", "hook failure"} {
		t.Run(scenario, func(t *testing.T) {
			var effects []string
			selected, executor := rawFixture(t, func(input string) (string, error) {
				effects = append(effects, input)
				switch scenario {
				case "failed write":
					return "known partial", errors.ErrInternal
				case "unknown write":
					return "", errors.ErrUnavailable
				}
				return `{"status":"partial","applied":["A"],"failed":["B"]}`, nil
			})
			n := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n++
				text := rawPatch
				if scenario == "parse error" {
					text = strings.Replace(text, "*** Add File:", "invalid syntax", 1)
				}
				if n == 2 && scenario == "partial then corrected" {
					text = strings.Replace(text, "/中文.md", "/failed-only.md", 1)
				} else if n > 1 {
					w.WriteHeader(503)
					return
				}
				rawProviderReply(t, w, llm.ProtocolResponses, text, true)
			}))
			defer server.Close()
			req := rawRequest(llm.ProtocolResponses, server.URL, selected)
			if scenario == "hook failure" {
				req.Hooks.AfterTool = func(_ context.Context, _ tool.ResolvedTool, out agent.ToolResult) (agent.ToolResult, error) {
					return out, errors.ErrInternal
				}
			}
			result, err := agent.New(llm.New(server.Client(), nil), executor).Run(t.Context(), req, nil)
			wantWrite := scenario != "parse error"
			if err == nil || result.WriteAttempted != wantWrite {
				t.Fatalf("attempted=%v want=%v error=%v", result.WriteAttempted, wantWrite, err)
			}
			if scenario == "partial then corrected" && len(effects) != 2 {
				t.Fatalf("partial receipt blocked corrected call: %q", effects)
			}
			if scenario == "parse error" && len(effects) != 0 {
				t.Fatalf("parser failure executed: %q", effects)
			}
			if scenario != "partial then corrected" && scenario != "parse error" && len(effects) != 1 {
				t.Fatalf("write was retried: %q", effects)
			}
		})
	}
}

func TestHostEnvelopeFeedbackPersistsWithoutToolRecord(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		selected, executor := rawFixture(t, func(string) (string, error) { t.Error("incomplete envelope executed"); return "", nil })
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rawProviderReply(t, w, llm.ProtocolAnthropic, "*** Begin Patch\n*** Request ID: incomplete", false)
		}))
		defer server.Close()
		service := agent.NewService(agentdb.New(h))
		defer service.Close()
		session, err := service.Store().Resolve(t.Context(), "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		req := rawRequest(llm.ProtocolAnthropic, server.URL, selected)
		req.MaxSteps = 2
		result, err := service.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: llm.New(server.Client(), nil), Tools: executor})
		if err != nil || result.WriteAttempted {
			t.Fatalf("unexpected execution: %v %v", result.WriteAttempted, err)
		}
		messages, entries, err := service.Store().Messages(t.Context(), session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(messages, func(m llm.Message) bool { return m.Role == llm.RoleHost }) {
			t.Fatal("host feedback not persisted")
		}
		for _, entry := range entries {
			if entry.Role == "tool" {
				t.Fatal("fabricated tool record")
			}
		}
		data, err := json.Marshal(messages)
		if err != nil {
			t.Fatal(err)
		}
		var decoded []llm.Message
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		for _, m := range decoded {
			if err := m.Validate(); err != nil {
				t.Fatal(err)
			}
		}
	})
}
