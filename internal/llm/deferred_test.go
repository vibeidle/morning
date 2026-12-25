package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestCompleteMessagesPending(t *testing.T) {
	t.Parallel()
	call := ToolCall{ID: "delayed", Name: "call_tool", Arguments: []byte(`{"name":"ask_user","args":{}}`)}
	input := []Message{{Role: RoleAssistant, Parts: []Part{{Type: PartToolCall, ToolCall: &call}}}}
	if got := CompleteMessages(input, call.ID); len(got) != 1 {
		t.Fatalf("pending call received a fabricated result: %+v", got)
	}
	if got := CompleteMessages(input); len(got) != 2 || !got[1].IsError {
		t.Fatalf("ordinary missing result was not repaired: %+v", got)
	}
	reused := []Message{input[0], TextMessage(RoleUser, "new turn"), input[0]}
	if got := CompleteMessages(reused, call.ID); len(got) != 4 || !got[1].IsError || got[3].Role != RoleAssistant {
		t.Fatalf("pending exemption escaped its assistant batch: %+v", got)
	}
	input = append(input, ToolMessage(call, `{"status":"answered","text":"甲"}`, nil), TextMessage(RoleUser, "notification"))
	if got := CompleteMessages(input, call.ID); len(got) != 3 || got[1].Text() != input[1].Text() {
		t.Fatalf("delayed result lost: %+v", got)
	}
}

func TestDeferredResultAdapters(t *testing.T) {
	t.Parallel()
	call := ToolCall{ID: "call_question_1", Name: "call_tool", Arguments: []byte(`{"name":"ask_user","args":{"questions":[]}}`)}
	waiting := CompleteMessages([]Message{TextMessage(RoleUser, "original"), {Role: RoleAssistant, Parts: []Part{{Type: PartToolCall, ToolCall: &call}}}}, call.ID)
	history := CompleteMessages(append(waiting, ToolMessage(call, `{"status":"answered","answers":[{"questionID":"q","optionIDs":["b"],"text":"甲"}]}`, nil), TextMessage(RoleUser, "held completion"), TextMessage(RoleUser, "new input")))
	for _, protocol := range []string{"openai-responses", "openai-completions", "anthropic-messages", "google-gemini"} {
		t.Run(protocol, func(t *testing.T) {
			body, err := RequestBody(Request{Model: adapterModel(protocol, "https://example.test"), Messages: history})
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]jsontext.Value
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			switch protocol {
			case "openai-responses":
				var rows []struct {
					Type   string `json:"type"`
					CallID string `json:"call_id"`
					Name   string `json:"name"`
					Output string `json:"output"`
				}
				if err := json.Unmarshal(fields["input"], &rows); err != nil {
					t.Fatal(err)
				}
				if len(rows) != 5 || rows[1].Type != "function_call" || rows[1].CallID != call.ID || rows[2].Type != "function_call_output" || rows[2].CallID != call.ID || !strings.Contains(rows[2].Output, `"optionIDs":["b"]`) {
					t.Fatalf("Responses pairing: %s", body)
				}
			case "openai-completions":
				var rows []struct {
					Role  string `json:"role"`
					Calls []struct {
						ID string `json:"id"`
					} `json:"tool_calls"`
					CallID  string         `json:"tool_call_id"`
					Content jsontext.Value `json:"content"`
				}
				if err := json.Unmarshal(fields["messages"], &rows); err != nil {
					t.Fatal(err)
				}
				if len(rows) != 5 || len(rows[1].Calls) != 1 || rows[1].Calls[0].ID != call.ID || rows[2].Role != "tool" || rows[2].CallID != call.ID {
					t.Fatalf("Completions pairing: %s", body)
				}
			case "anthropic-messages":
				var rows []struct {
					Role    string `json:"role"`
					Content []struct {
						Type      string `json:"type"`
						ID        string `json:"id"`
						ToolUseID string `json:"tool_use_id"`
						Text      string `json:"text"`
					} `json:"content"`
				}
				if err := json.Unmarshal(fields["messages"], &rows); err != nil {
					t.Fatal(err)
				}
				if len(rows) != 3 || rows[1].Content[0].ID != call.ID || len(rows[2].Content) != 3 || rows[2].Content[0].Type != "tool_result" || rows[2].Content[0].ToolUseID != call.ID || rows[2].Content[1].Text != "held completion" || rows[2].Content[2].Text != "new input" {
					t.Fatalf("Anthropic delayed result order: %s", body)
				}
			case "google-gemini":
				var rows []struct {
					Role  string                      `json:"role"`
					Parts []map[string]jsontext.Value `json:"parts"`
				}
				if err := json.Unmarshal(fields["contents"], &rows); err != nil {
					t.Fatal(err)
				}
				if len(rows) < 4 || len(rows[2].Parts) != 1 || rows[2].Parts[0]["functionResponse"] == nil || rows[3].Parts[0]["text"] == nil {
					t.Fatalf("Gemini mixed result/text: %s", body)
				}
				var response struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				}
				if err := json.Unmarshal(rows[2].Parts[0]["functionResponse"], &response); err != nil {
					t.Fatal(err)
				}
				if response.ID != call.ID || response.Name != "call_tool" {
					t.Fatalf("Gemini delayed identity: %s", body)
				}
			}
		})
	}
}
