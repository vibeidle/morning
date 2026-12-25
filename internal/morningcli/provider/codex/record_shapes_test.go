package codex

import (
	json "encoding/json/v2"
	"testing"
)

func TestRecordShapesRejectUnsupportedTypes(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"type":"CommandExecution","command":7}`,
		`{"type":"CommandExecution","command":["bash",null]}`,
		`{"type":"CommandExecution","command":["bash",7]}`,
		`{"type":"CommandExecution","command":{}}`,
		`{"type":"message","command":["bash"]}`,
		`{"type":"Reasoning","summary_text":7}`,
		`{"type":"Reasoning","summary_text":["Plan A",null]}`,
		`{"type":"Reasoning","summary_text":["Plan A",{}]}`,
		`{"type":"Reasoning","summary_text":{}}`,
		`{"type":"contextCompaction","summary_text":["Plan A"]}`,
		`{"type":"function_call_output","output":7}`,
		`{"type":"custom_tool_call_output","output":{}}`,
		`{"type":"function_call_output","output":["done"]}`,
		`{"type":"custom_tool_call_output","output":[null]}`,
		`{"type":"function_call_output","output":[{"type":"input_text","text":7}]}`,
		`{"type":"custom_tool_call_output","output":[{"type":"input_image","image_url":true}]}`,
		`{"type":"mcpToolCall","output":[{"type":"input_text","text":"done"}]}`,
		`{"type":"reasoning","summary":7}`,
		`{"type":"reasoning","content":true}`,
		`{"type":"reasoning","summary":[7]}`,
		`{"type":"reasoning","summary":["text",null]}`,
		`{"type":"reasoning","content":[{"type":"text","text":"ok"},"mixed"]}`,
		`{"type":"reasoning","summary":[{"text":7}]}`,
		`{"type":"message","content":["not reasoning"]}`,
		`{"type":"agentMessage","summary":["not reasoning"]}`,
		`{"type":"mcpToolCall","error":7}`,
		`{"type":"mcpToolCall","error":[]}`,
		`{"type":"mcpToolCall","error":{"message":7}}`,
		`{"type":"mcpToolCall","error":{}}`,
		`{"type":"mcpToolCall","error":{"message":null}}`,
		`{"type":"function_call","error":{"message":"unsupported record"}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			var value codexItem
			if err := json.Unmarshal([]byte(raw), &value); err == nil {
				t.Fatalf("accepted unsupported field shape: %s", raw)
			}
		})
	}
}
