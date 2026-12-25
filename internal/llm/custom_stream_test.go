package llm

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCustomStreamsRequireCompletion(t *testing.T) {
	t.Parallel()
	const input = "中文\n\"quoted\"\\path\n"
	quoted, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []string{ProtocolResponses, ProtocolCompletions} {
		for _, complete := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%v", protocol, complete), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					if protocol == ProtocolResponses {
						fmt.Fprint(w, "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"custom_tool_call\",\"name\":\"fs_apply_patch\",\"call_id\":\"call-1\",\"input\":\"\"}}\n\n")
						fmt.Fprintf(w, "data: {\"type\":\"response.custom_tool_call_input.delta\",\"output_index\":0,\"delta\":%s}\n\n", quoted)
						if complete {
							fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"custom_tool_call\",\"call_id\":\"call-1\",\"name\":\"fs_apply_patch\",\"input\":%s}]}}\n\n", quoted)
						}
					} else {
						fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"custom\",\"custom\":{\"name\":\"fs_apply_patch\",\"input\":\"\"}}]}}]}\n\n")
						fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"custom\":{\"input\":%s}}]}}]}\n\n", quoted)
						if complete {
							fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
						}
					}
				}))
				defer server.Close()
				req := Request{Model: ResolvedModel{Protocol: protocol, BaseURL: server.URL, ForwardID: "fixture", CustomTools: true, Info: ModelInfo{Kind: KindLLM, ContextWindow: 8192, Streaming: true, ToolCalling: true}}, Tools: []Tool{{Name: "fs_apply_patch", Kind: ToolCustom}}}
				result, err := New(server.Client(), nil).Generate(t.Context(), req, nil)
				if complete {
					if err != nil || len(result.ToolCalls) != 1 {
						t.Fatalf("calls=%v error=%v", result.ToolCalls, err)
					}
					call := result.ToolCalls[0]
					if call.Input != input || call.Name != "fs_apply_patch" || call.Transport != protocol || call.ID != "call-1" {
						t.Fatalf("corrupted call=%+v", call)
					}
				} else {
					if err == nil || len(result.ToolCalls) != 0 {
						t.Fatalf("incomplete stream executable: %+v error=%v", result, err)
					}
					for _, p := range result.Message.Parts {
						if p.ToolCall != nil {
							t.Fatal("incomplete raw call can replay")
						}
					}
					raw, err := json.Marshal(result.Message)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(string(raw), "中文") {
						t.Fatalf("interrupted raw input lost: %s", raw)
					}
				}
			})
		}
	}
}

func TestCustomHistoryAcrossAdapters(t *testing.T) {
	t.Parallel()
	const input = "*** Begin Patch\n*** Request ID: fixture\n*** End Patch"
	for _, transport := range []string{TransportText, ProtocolResponses, ProtocolCompletions} {
		call := ToolCall{Kind: ToolCustom, Input: input, Transport: transport, ID: "c1", Name: "fs_apply_patch"}
		m := Message{Role: RoleAssistant, Parts: []Part{{Type: PartToolCall, ToolCall: &call}}}
		if transport == TransportText {
			m.Parts = append([]Part{{Type: PartText, Text: input}}, m.Parts...)
		}
		for _, protocol := range []string{ProtocolResponses, ProtocolCompletions, ProtocolAnthropic, ProtocolGemini} {
			for _, supported := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/%v", transport, protocol, supported), func(t *testing.T) {
					req := Request{Model: ResolvedModel{Protocol: protocol, CustomTools: supported}, Tools: []Tool{{Name: call.Name, Kind: ToolCustom}}, Messages: []Message{m, ToolMessage(call, "known partial receipt", nil), TextMessage(RoleHost, "[Host validation feedback] correct the envelope")}}
					raw, err := RequestBody(req)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(string(raw), "known partial receipt") || !strings.Contains(string(raw), "Host validation feedback") {
						t.Fatalf("facts lost: %s", raw)
					}
					textTransport := transport == TransportText || !req.Model.SupportsCustomTools()
					if !textTransport {
						if protocol == ProtocolResponses && (!strings.Contains(string(raw), `"type":"custom_tool_call_output"`) || !strings.Contains(string(raw), `"call_id":"c1"`)) {
							t.Fatalf("Responses custom result lost its type or pairing: %s", raw)
						}
						if protocol == ProtocolCompletions && (!strings.Contains(string(raw), `"type":"custom"`) || !strings.Contains(string(raw), `"tool_call_id":"c1"`)) {
							t.Fatalf("Completions custom result lost its type or pairing: %s", raw)
						}
					}
					for _, native := range []string{`"custom_tool_call"`, `"custom_tool_call_output"`, `"tool_calls"`, `"tool_use"`, `"functionCall"`} {
						if textTransport && strings.Contains(string(raw), native) {
							t.Fatalf("fabricated native history: %s", raw)
						}
					}
					if !req.Model.SupportsCustomTools() && strings.Contains(string(raw), `"type":"custom"`) {
						t.Fatalf("unsupported custom declaration: %s", raw)
					}
					if m.Parts[len(m.Parts)-1].ToolCall.Name != "fs_apply_patch" {
						t.Fatal("encoding changed recorded identity")
					}
				})
			}
		}
	}
}

func TestNativeFunctionNamesOnEveryAdapter(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{ProtocolResponses, ProtocolCompletions, ProtocolAnthropic, ProtocolGemini} {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.UnmarshalRead(r.Body, &body); err != nil {
					t.Error(err)
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Error(err)
				}
				if !strings.Contains(string(raw), "fs_read") || strings.Contains(string(raw), "fsZread") {
					t.Errorf("wrong declaration: %s", raw)
				}
				switch protocol {
				case ProtocolResponses:
					fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call","call_id":"c","name":"fs_read","arguments":"{}"}]}`)
				case ProtocolCompletions:
					fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"fs_read","arguments":"{}"}}]}}]}`)
				case ProtocolAnthropic:
					fmt.Fprint(w, `{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"c","name":"fs_read","input":{}}]}`)
				case ProtocolGemini:
					fmt.Fprint(w, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"functionCall":{"name":"fs_read","args":{}}}]}}]}`)
				}
			}))
			defer server.Close()
			req := Request{Model: ResolvedModel{Protocol: protocol, BaseURL: server.URL, Info: ModelInfo{Kind: KindLLM, ContextWindow: 8192, ToolCalling: true}}, Tools: []Tool{{Name: "fs_read", Parameters: []byte(`{"type":"object"}`)}}}
			response, err := New(server.Client(), nil).Generate(t.Context(), req, nil)
			if err != nil || len(response.ToolCalls) != 1 || response.ToolCalls[0].Name != "fs_read" {
				t.Fatalf("semantic identity lost: %+v %v", response.ToolCalls, err)
			}
		})
	}
}

func TestCompletedBrokenTextEnvelopesHaveNoCalls(t *testing.T) {
	t.Parallel()
	req := Request{TextTool: "fs_apply_patch", Tools: []Tool{{Name: "fs_apply_patch", Kind: ToolCustom}}}
	for _, text := range []string{"  \n*** Begin Patch\n*** Request ID: example", "*** Begin Patch\n*** End Patch"} {
		r := textToolResponse(req, Response{Status: "completed", Message: TextMessage(RoleAssistant, text)})
		if len(r.ToolCalls) != 0 || r.HostFeedback == "" || r.Message.Text() != text {
			t.Fatalf("invalid envelope result=%+v", r)
		}
	}
}

// Ensure custom readers treat a missing input field differently from valid empty raw text.
func TestCustomCallRequiresInputField(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"status":"completed","output":[{"type":"custom_tool_call","call_id":"c","name":"raw"}]}`, `{"status":"completed","output":[{"type":"custom_tool_call","call_id":"c","name":"raw","input":""}]}`} {
		r, err := (responsesProtocol{}).decode([]byte(raw))
		if strings.Contains(raw, `"input"`) {
			if err != nil || len(r.ToolCalls) != 1 {
				t.Fatalf("empty raw text rejected: %v", err)
			}
		} else if err == nil {
			t.Fatal("missing raw input accepted")
		}
	}
}

func TestAmbiguousTextEditorsNeverExecute(t *testing.T) {
	t.Parallel()
	req := Request{TextTool: "fs_apply_patch", TextToolAmbiguous: true, Tools: []Tool{{Name: "fs_apply_patch", Kind: ToolCustom}, {Name: "other.editor", Kind: ToolCustom}}}
	body := "*** Begin Patch\n*** Request ID: fixture\n*** End Patch"
	response := textToolResponse(req, Response{Status: "completed", Message: TextMessage(RoleAssistant, body)})
	if len(response.ToolCalls) != 0 || !strings.Contains(response.HostFeedback, "ambiguous") {
		t.Fatal(response)
	}
	for _, blocked := range []Request{{DisableTools: true}, {Model: ResolvedModel{Protocol: ProtocolResponses, CustomTools: true}}} {
		blocked.TextTool, blocked.TextToolAmbiguous, blocked.Tools = req.TextTool, true, req.Tools
		response := textToolResponse(blocked, Response{Status: "completed", Message: TextMessage(RoleAssistant, body)})
		if len(response.ToolCalls) != 0 || response.HostFeedback != "" {
			t.Fatal(response)
		}
	}
}
