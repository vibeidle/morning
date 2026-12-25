package llm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Replay same-model output items unchanged, including signatures, encrypted reasoning, and order; other models replay only text and complete calls.
func TestResponsesReplayKeepsNativeItemsOnlyForSameModel(t *testing.T) {
	t.Parallel()
	m := testModel("https://example.test")
	reasoning := jsontext.Value(`{"type":"reasoning","id":"rs_1","encrypted_content":"secret"}`)
	call := jsontext.Value(`{"type":"function_call","id":"fc_1","call_id":"c1","name":"lookup","arguments":"{}"}`)
	text := jsontext.Value(`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"hi"}]}`)
	assistant := Message{Role: RoleAssistant, Parts: []Part{
		{Type: PartReasoning, Text: "thinking", Native: reasoning},
		{Type: PartToolCall, ToolCall: &ToolCall{ID: "c1", Name: "lookup", Arguments: jsontext.Value(`{}`)}, Native: call},
		{Type: PartText, Text: "hi", Native: text},
	}}
	input := func(origin Origin) string {
		a := assistant
		a.Origin = &origin
		body, err := RequestBody(Request{Model: m, Messages: []Message{TextMessage(RoleUser, "q"), a, ToolMessage(ToolCall{ID: "c1", Name: "lookup"}, "ok", nil)}})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]jsontext.Value
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		return string(fields["input"])
	}
	same := input(OriginOf(m))
	want := `[{"content":"q","role":"user"},` + string(reasoning) + `,` + string(call) + `,` + string(text) + `,{"call_id":"c1","output":"ok","type":"function_call_output"}]`
	if same != want {
		t.Fatalf("same-model replay changed native items:\n%s\n%s", same, want)
	}
	other := input(Origin{Protocol: m.Protocol, ProviderID: "other", Model: m.ForwardID})
	if strings.Contains(other, "secret") || strings.Contains(other, "rs_1") || strings.Contains(other, "thinking") {
		t.Fatal("reasoning from another model was replayed", other)
	}
	if !strings.Contains(other, `{"arguments":"{}","call_id":"c1","name":"lookup","type":"function_call"}`) || !strings.Contains(other, `{"content":"hi","role":"assistant"}`) {
		t.Fatal("cross-model replay lost text or tool call", other)
	}
}

func TestCompleteMessagesPairsToolCalls(t *testing.T) {
	t.Parallel()
	call := func(id string) Part {
		return Part{Type: PartToolCall, ToolCall: &ToolCall{ID: id, Name: "lookup", Arguments: jsontext.Value(`{}`)}}
	}
	input := []Message{
		TextMessage(RoleUser, "q"),
		{Role: RoleAssistant, Parts: []Part{call("a"), call("b")}},
		ToolMessage(ToolCall{ID: "b", Name: "lookup"}, "done", nil),
		ToolMessage(ToolCall{ID: "orphan", Name: "lookup"}, "stale", nil),
		TextMessage(RoleUser, "next"),
		{Role: RoleAssistant, Parts: []Part{{Type: PartText, Text: "partial"}, {Type: PartToolCall, Native: jsontext.Value(`{"type":"tool_use","id":"c"}`)}}},
		{Role: RoleAssistant, Parts: []Part{{Type: PartToolCall, Native: jsontext.Value(`{"type":"tool_use","id":"d"}`)}}},
	}
	out := CompleteMessages(input)
	if len(out) != 6 || out[2].ToolCallID != "b" || out[3].ToolCallID != "a" || !out[3].IsError || out[3].Text() != missingToolResult || out[4].Text() != "next" {
		t.Fatalf("unexpected completion: %+v", out)
	}
	if len(out[5].Parts) != 1 || out[5].Text() != "partial" {
		t.Fatalf("incomplete tool call kept: %+v", out[5])
	}
}

func TestDecodeMessagesRejectsProtocolItems(t *testing.T) {
	t.Parallel()
	for _, data := range []string{
		`[{"role":"user","content":"old"}]`,
		`[{"type":"function_call_output","call_id":"c","output":"x"}]`,
		`[{"role":"tool","parts":[{"type":"text","text":"x"}]}]`,
		`[{"role":"user","parts":[{"type":"tool_call","toolCall":{"id":"c","name":"n","arguments":{}}}]}]`,
	} {
		if _, err := DecodeMessages([]byte(data)); err == nil {
			t.Fatalf("legacy or invalid content accepted: %s", data)
		}
	}
	ref := MediaRef{Media: base.Media{Type: base.MediaTypeImage, URL: "media://file/a"}}
	raw, err := json.Marshal([]Message{UserMessage("look", []MediaRef{ref}), {Role: RoleAssistant, Origin: &Origin{Protocol: "openai-responses"}, Parts: []Part{{Type: PartReasoning, Native: jsontext.Value(`{"type":"reasoning"}`)}}}})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeMessages(raw)
	if err != nil || len(decoded) != 2 || decoded[0].Parts[1].Media.Media.URL != "media://file/a" || string(decoded[1].Parts[0].Native) != `{"type":"reasoning"}` {
		t.Fatal("neutral messages did not round-trip", err)
	}
}

// Unread attachments retain their reasons in request records; successfully read attachments have no explanation.
func TestPrepareMediaRecordsUnreadReason(t *testing.T) {
	t.Parallel()
	m := testModel("https://example.test")
	m.Info.InputModalities = []string{ModalityText, ModalityImage}
	image := MediaRef{Media: base.Media{Type: base.MediaTypeImage, URL: "media://file/a"}}
	voice := MediaRef{Media: base.Media{Type: base.MediaTypeVoice, URL: "media://file/b"}}
	wire, record, err := PrepareMedia(t.Context(), Request{Model: m, Messages: []Message{UserMessage("look", []MediaRef{image, voice})}}, func(context.Context, MediaRef) (MediaData, error) {
		return MediaData{URL: "https://cdn.example.test/a"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	parts := record.Messages[0].Parts
	if parts[1].Unread != "" || parts[2].Unread == "" || record.Media[0].Transport != "url" || record.Media[1].Transport != "unread" {
		t.Fatalf("unread state not recorded: %+v %+v", parts, record.Media)
	}
	body, err := RequestBody(wire)
	if err != nil || !strings.Contains(string(body), "https://cdn.example.test/a") || !strings.Contains(string(body), parts[2].Unread) {
		t.Fatal("wire request lost media or unread note", err)
	}
	raw, _ := json.Marshal(record.Messages)
	if decoded, err := DecodeMessages(raw); err != nil || decoded[0].Parts[2].Unread != parts[2].Unread {
		t.Fatal("unread state not persisted", err)
	}
}
