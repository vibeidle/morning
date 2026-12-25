package llm

import (
	"strings"
	"testing"
)

func TestCompletionsStreamAssignsBlockOrder(t *testing.T) {
	t.Parallel()
	body := strings.NewReader(
		"data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"plan\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":1}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
			"data: [DONE]\n\n")
	var events []Event
	response, err := readCompletionsStream(body, func(event Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{Type: EventTextDelta, Index: 0, Kind: PartText, Delta: "answer"},
		{Type: EventReasoningDelta, Index: 1, Kind: PartReasoning, Delta: "plan"},
		{Type: EventToolCall, Index: 2, Kind: PartToolCall},
	}
	if len(events) != len(want) {
		t.Fatalf("events %+v", events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, events[i], want[i])
		}
	}
	if len(response.Message.Parts) != 3 || response.Message.Parts[0].Type != PartText || response.Message.Parts[1].Type != PartReasoning || response.Message.Parts[2].Type != PartToolCall {
		t.Fatalf("parts order %+v", response.Message.Parts)
	}
}

func TestAnthropicStreamSkipsRedactedBlocks(t *testing.T) {
	t.Parallel()
	body := strings.NewReader(
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"a1\",\"usage\":{\"input_tokens\":1}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"redacted_thinking\"}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"answer\"}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"plan\"}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":3,\"content_block\":{\"type\":\"tool_use\",\"id\":\"c1\",\"name\":\"lookup\",\"input\":{}}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":3,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":1}\"}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	var events []Event
	response, err := readAnthropicStream(body, func(event Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{Type: EventTextDelta, Index: 0, Kind: PartText, Delta: "answer"},
		{Type: EventReasoningDelta, Index: 1, Kind: PartReasoning, Delta: "plan"},
		{Type: EventToolCall, Index: 2, Kind: PartToolCall},
	}
	if len(events) != len(want) {
		t.Fatalf("events %+v", events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, events[i], want[i])
		}
	}
	if len(response.Message.Parts) != 4 || response.Message.Parts[0].Type != PartReasoning || response.Message.Parts[0].Text != "" || response.Message.Parts[1].Type != PartText {
		t.Fatalf("parts %+v", response.Message.Parts)
	}
}

func TestCompletionsStreamKeepsReasoningDetails(t *testing.T) {
	t.Parallel()
	body := strings.NewReader(
		"data: {\"choices\":[{\"delta\":{\"reasoning_details\":[{\"type\":\"reasoning.encrypted\",\"data\":\"abc\"}]}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":1}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
			"data: [DONE]\n\n")
	var events []Event
	response, err := readCompletionsStream(body, func(event Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{Type: EventTextDelta, Index: 0, Kind: PartText, Delta: "answer"},
		{Type: EventToolCall, Index: 1, Kind: PartToolCall},
	}
	if len(events) != len(want) {
		t.Fatalf("events %+v", events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, events[i], want[i])
		}
	}
	if len(response.Message.Parts) != 3 || response.Message.Parts[0].Type != PartReasoning || response.Message.Parts[0].Text != "" || !strings.Contains(string(response.Message.Parts[0].Native), "reasoning.encrypted") {
		t.Fatalf("reasoning details lost: %+v", response.Message.Parts)
	}
}

func TestResponsesStreamRemapsOutputIndexes(t *testing.T) {
	t.Parallel()
	body := strings.NewReader(
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"reasoning\",\"id\":\"rs\",\"summary\":[]}}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":1,\"delta\":\"answer\"}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":2,\"item\":{\"type\":\"function_call\",\"id\":\"fc\",\"call_id\":\"c1\",\"name\":\"lookup\",\"arguments\":\"{}\"}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"model\":\"m\",\"status\":\"completed\",\"output\":[]}}\n\n")
	var events []Event
	if _, err := readStream(body, func(event Event) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{Type: EventTextDelta, Index: 0, Kind: PartText, Delta: "answer"},
		{Type: EventToolCall, Index: 1, Kind: PartToolCall},
	}
	if len(events) != len(want) {
		t.Fatalf("events %+v", events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, events[i], want[i])
		}
	}
}
