package transcript

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestBuildChunkTranscriptOutOfPageReplyPreservesIDAndQuote(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	payload, err := sqltype.ParseJSON([]byte(`{"quote":{"senderName":"Bob","content":"original point"},"telegram":{"secret":"ignored"}}`))
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := BuildChunkTranscript(TranscriptInput{
		ChannelID: base.ChannelID("ch_1"),
		SessionID: "sess_1",
		Messages: []model.Message{
			{
				ID:         "m_10",
				SenderID:   "u1",
				SenderName: "Alice",
				Time:       t0,
				Type:       "text",
				ReplyTo:    "m_old",
				Content:    "Agreed with that",
				Payload:    payload,
			},
		},
		Location: time.UTC,
	})
	if !strings.Contains(tr, "↩m_old") {
		t.Fatalf("missing out-of-page ↩m_old:\n%s", tr)
	}
	if !strings.Contains(tr, "[quote Bob: original point]") {
		t.Fatalf("missing fallback quote alongside out-of-page ↩m_old:\n%s", tr)
	}
	if strings.Contains(tr, "ignored") {
		t.Fatalf("private payload key leaked into transcript:\n%s", tr)
	}
}

func TestBuildChunkTranscriptInlineAndProjectedSubmessagesTruncation(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	longArgs := `{"cmd":"` + strings.Repeat("x", 900) + `"}`
	longOut := "START_OUT\n" + strings.Repeat("middle line\n", 400) + "\nEND_OUT"
	toolData, err := model.EncodeSubmessageData(model.SubmessageData{
		Name:      "exec",
		Arguments: jsontext.Value(longArgs),
		Output:    longOut,
		Error:     "exit 2",
	})
	if err != nil {
		t.Fatal(err)
	}
	inlineRaw, err := sqltype.EncodeJSON([]map[string]any{
		{"id": "s1", "position": 0, "type": "reasoning", "content": "Thinking about root cause"},
		{"id": "s2", "position": 1, "type": "tool", "status": "failed", "data": jsontext.Value(toolData.Bytes())},
	})
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := BuildChunkTranscript(TranscriptInput{
		ChannelID: base.ChannelID("ch_1"),
		SessionID: "agent_1",
		Messages: []model.Message{
			{
				ID:              "m1",
				SenderID:        "assistant",
				SenderName:      "Agent",
				Time:            t0,
				Type:            "text",
				Content:         "Found the failure.",
				SubmessageCount: 3, // > 2 inline items -> truncated flag
				Submessages:     inlineRaw,
			},
			{
				ID:              "m2",
				SenderID:        "assistant",
				SenderName:      "Agent",
				Time:            t0.Add(30 * time.Second),
				Type:            "text",
				Content:         "Follow-up message",
				SubmessageCount: 4, // on-demand only
			},
		},
		Location: time.UTC,
	})
	for _, want := range []string{
		"  [reasoning] Thinking about root cause",
		"  [tool exec failed] args: ",
		"START_OUT",
		"END_OUT",
		"[tool body folded]",
		"    error: exit 2",
		"  [submessages truncated]",
		"  [submessages: 4 blocks]",
	} {
		if !strings.Contains(tr, want) {
			t.Fatalf("transcript missing %q:\n%s", want, tr)
		}
	}
	if strings.Contains(tr, strings.Repeat("x", 600)) {
		t.Fatalf("inline submessage args not truncated to 512:\n%s", tr)
	}
	// Ensure m2 did NOT burst-fold onto m1 after m1 emitted submessages.
	if strings.Contains(tr, "m2 ··") {
		t.Fatalf("message after submessages must not burst-fold:\n%s", tr)
	}
}

func TestBuildMultiSessionTranscriptSegmentsAndReverseOrderNoFold(t *testing.T) {
	t.Parallel()
	chID := base.ChannelID("ch_multi")
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ChannelID: chID, SessionID: "s_1", SessionName: "Room One", ID: "m2", SenderID: "u1", SenderName: "Alice", Time: t0.Add(3 * time.Hour), Type: "text", Content: "newer hit"},
		{ChannelID: chID, SessionID: "s_2", SessionName: "Room Two", ID: "m3", SenderID: "u2", SenderName: "Bob", Time: t0.Add(2 * time.Hour), Type: "text", Content: "other session hit", ReplyTo: "m_older"},
		{ChannelID: chID, SessionID: "s_1", SessionName: "Room One", ID: "m1", SenderID: "u1", SenderName: "Alice", Time: t0, Type: "text", Content: "older hit"},
	}
	tr := BuildMultiSessionTranscript(MultiSessionTranscriptInput{
		ChannelID: chID,
		Messages:  msgs,
		Location:  time.UTC,
	})
	for _, want := range []string{
		"<transcript v=2>",
		"== session: s_1 · Room One ==",
		"uri_base: " + uri.FormatMessageURI(string(chID), "s_1", ""),
		"== session: s_2 · Room Two ==",
		"uri_base: " + uri.FormatMessageURI(string(chID), "s_2", ""),
		"↩m_older",
	} {
		if !strings.Contains(tr, want) {
			t.Fatalf("multi-session transcript missing %q:\n%s", want, tr)
		}
	}
	// Reverse-chronological hits 3 hours apart must NOT burst-fold!
	if strings.Contains(tr, "m1 ··") {
		t.Fatalf("reverse-chronological message must not burst-fold:\n%s", tr)
	}
}

func TestSanitizeStandardPayloadWhitelist(t *testing.T) {
	t.Parallel()
	raw := jsontext.Value(`{"quote":{"content":"q"},"link":{"url":"https://a.test"},"location":{"name":"loc"},"contact":{"name":"c"},"forward":{"title":"f"},"transcript":"t","turn":{"id":"1"},"telegram":{"raw":123},"discord":{"guild":"g"}}`)
	got := SanitizeStandardPayload(raw)
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(got, &obj); err != nil {
		t.Fatalf("unmarshal sanitized payload: %v (%s)", err, got)
	}
	if len(obj) != 7 {
		t.Fatalf("expected exactly 7 standard keys, got %d: %s", len(obj), got)
	}
	for _, k := range []string{"quote", "link", "location", "contact", "forward", "transcript", "turn"} {
		if _, ok := obj[k]; !ok {
			t.Fatalf("missing standard key %q in %s", k, got)
		}
	}
	if empty := SanitizeStandardPayload(jsontext.Value(`{"telegram":{"only":"private"}}`)); empty != nil {
		t.Fatalf("expected nil when only private keys exist, got %s", empty)
	}
	if empty := SanitizeStandardPayload(nil); empty != nil {
		t.Fatalf("expected nil for nil input, got %s", empty)
	}
}

func TestSanitizeSubmessagesPayloadRecursiveAndFormatMessageSubmessages(t *testing.T) {
	t.Parallel()
	raw := jsontext.Value(`[{"id":"n1","type":"forward","payload":{"telegram":{"raw":"p1"}},"submessages":[{"id":"n2","type":"text","content":"hello sub","payload":{"telegram":{"raw":"p2"},"link":{"title":"ok"}}}]}]`)
	sanitized := SanitizeSubmessagesPayload(raw)
	s := string(sanitized)
	if strings.Contains(s, "p1") || strings.Contains(s, "p2") || strings.Contains(s, "telegram") {
		t.Fatalf("recursive submessage sanitization leaked private keys: %s", s)
	}
	if !strings.Contains(s, `"ok"`) || !strings.Contains(s, `"n1"`) || !strings.Contains(s, `"n2"`) {
		t.Fatalf("recursive submessage sanitization lost structure or standard key: %s", s)
	}
	if got := SanitizeSubmessagesPayload(jsontext.Value(`[]`)); string(got) != `[]` {
		t.Fatalf("empty array should stay []: %s", got)
	}

	subField, err := sqltype.ParseJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	rendered := FormatMessageSubmessages(model.Message{
		ID:              "m1",
		SenderID:        "u1",
		SubmessageCount: 1,
		Submessages:     subField,
	})
	if !strings.Contains(rendered, "hello sub") {
		t.Fatalf("FormatMessageSubmessages missing inline submessage text: %q", rendered)
	}
	if empty := FormatMessageSubmessages(model.Message{ID: "m2"}); empty != "" {
		t.Fatalf("FormatMessageSubmessages on plain message should be empty, got %q", empty)
	}
}
