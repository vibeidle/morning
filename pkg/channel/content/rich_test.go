package content

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/channel/model"
)

func int64Ptr(v int64) *int64 {
	return &v
}

func TestUTF16Range(t *testing.T) {
	t.Parallel()
	text := "hi \U0001F680 \U00020000 测!"
	rocketStart := strings.Index(text, "\U0001F680")
	rocketEnd := rocketStart + len("\U0001F680")
	off, length := UTF16Range(text, rocketStart, rocketEnd)
	if off != 3 || length != 2 {
		t.Fatalf("rocket range = (%d, %d), want (3, 2)", off, length)
	}
	cjkExtStart := strings.Index(text, "\U00020000")
	cjkExtEnd := cjkExtStart + len("\U00020000")
	off, length = UTF16Range(text, cjkExtStart, cjkExtEnd)
	if off != 6 || length != 2 {
		t.Fatalf("CJK ext B range = (%d, %d), want (6, 2)", off, length)
	}
	bmpStart := strings.Index(text, "测")
	bmpEnd := bmpStart + len("测")
	off, length = UTF16Range(text, bmpStart, bmpEnd)
	if off != 9 || length != 1 {
		t.Fatalf("BMP range = (%d, %d), want (9, 1)", off, length)
	}
	for _, tc := range [][2]int{
		{-1, 2},
		{2, 2},
		{3, 1},
		{0, len(text) + 1},
		{rocketStart + 1, rocketEnd},
		{rocketStart, rocketEnd - 1},
	} {
		o, l := UTF16Range(text, tc[0], tc[1])
		if o != 0 || l != 0 {
			t.Fatalf("invalid range %v = (%d, %d), want (0, 0)", tc, o, l)
		}
	}
}

func TestPayloadMarshalTags(t *testing.T) {
	t.Parallel()
	nilEntities, err := json.Marshal(Payload{
		Quote: &Quote{MessageID: "m1"},
	})
	if err != nil {
		t.Fatalf("marshal nil entities: %v", err)
	}
	if strings.Contains(string(nilEntities), "entities") || strings.Contains(string(nilEntities), "excerpt") || strings.Contains(string(nilEntities), "deleted") {
		t.Fatalf("unexpected zero fields in %s", string(nilEntities))
	}

	emptyEntities, err := json.Marshal(Payload{
		Entities: []Entity{},
		Poll: &Poll{
			Question:    "Pick",
			Options:     []PollOption{{ID: "a", Text: "A", Votes: int64Ptr(0)}},
			TotalVoters: int64Ptr(0),
		},
	})
	if err != nil {
		t.Fatalf("marshal empty entities: %v", err)
	}
	raw := string(emptyEntities)
	if !strings.Contains(raw, `"entities":[]`) {
		t.Fatalf("expected empty entities array in %s", raw)
	}
	if !strings.Contains(raw, `"votes":0`) || !strings.Contains(raw, `"totalVoters":0`) {
		t.Fatalf("expected explicit zero pointer counts in %s", raw)
	}
	if strings.Contains(raw, `"multiple":false`) || strings.Contains(raw, `"closed":false`) {
		t.Fatalf("unexpected omitted bools in %s", raw)
	}
}

func TestDecodePayloadToleratesMalformedSiblings(t *testing.T) {
	t.Parallel()
	raw := jsontext.Value(`{
		"quote": {"messageID": "m1", "senderName": "Alice", "content": "hello"},
		"link": {"url": "https://example.com", "title": "Spec", "kind": "video"},
		"transcript": "spoken words",
		"poll": {"question": "broken", "options": "not-an-array"},
		"meta": "not-an-object",
		"event": 123,
		"entities": []
	}`)
	p := DecodePayload(raw)
	if p == nil {
		t.Fatal("DecodePayload returned nil")
	}
	if p.Quote == nil || p.Quote.MessageID != "m1" {
		t.Fatalf("lost valid quote: %+v", p.Quote)
	}
	if p.Link == nil || p.Link.Kind != "video" {
		t.Fatalf("lost valid link: %+v", p.Link)
	}
	if p.Transcript != "spoken words" {
		t.Fatalf("lost valid transcript: %q", p.Transcript)
	}
	if p.Entities == nil || len(p.Entities) != 0 {
		t.Fatalf("expected non-nil empty entities slice, got %#v", p.Entities)
	}
	if p.Poll != nil {
		t.Fatalf("expected malformed poll to be dropped without partial struct, got %+v", p.Poll)
	}
	if p.Meta != nil || p.Event != nil {
		t.Fatalf("expected malformed meta/event to be dropped, got meta=%+v event=%+v", p.Meta, p.Event)
	}
	if DecodePayload(jsontext.Value(`[]`)) != nil {
		t.Fatal("expected nil for array payload")
	}
}

func TestRenderRichCardsAndEvents(t *testing.T) {
	t.Parallel()
	msg := model.Message{Type: model.MessageTypeOther, Content: "fallback"}
	payload := &Payload{
		Poll: &Poll{
			Question: "Release tag?",
			Options: []PollOption{
				{ID: "1", Text: "Today"},
				{ID: "2", Text: "Tomorrow"},
			},
		},
		Call: &Call{Kind: "video", Status: "completed", DurationMs: 90_000},
		Payment: &Payment{
			Kind:     "transfer",
			Amount:   "128.00",
			Currency: "CNY",
			Note:     "Dinner",
		},
	}
	en := Render(msg, payload)
	for _, want := range []string{"[Poll|Release tag?]", "1. Today", "2. Tomorrow", "[Video call|completed 1:30]", "[Transfer|128.00 CNY Dinner]"} {
		if !strings.Contains(en, want) {
			t.Fatalf("EN render missing %q:\n%s", want, en)
		}
	}
	zh := RenderWithLanguage(msg, payload, Chinese)
	for _, want := range []string{"[投票|Release tag?]", "[视频通话|已结束 1:30]", "[转账|128.00 CNY Dinner]"} {
		if !strings.Contains(zh, want) {
			t.Fatalf("ZH render missing %q:\n%s", want, zh)
		}
	}

	noticeMsg := model.Message{Type: model.MessageTypeOther}
	noticeOut := Render(noticeMsg, &Payload{
		Notice: &Notice{
			AppName: "CI",
			Title:   "Build passed",
			Body:    "All suites green.",
			Fields:  []NoticeField{{Label: "Cases", Value: "2184"}},
			URL:     "https://ci.example.com/1",
		},
		Announcement: &Announcement{Title: "Schedule", Content: "Meet at 06:20"},
	})
	if !strings.Contains(noticeOut, "[CI|Build passed](https://ci.example.com/1)") || !strings.Contains(noticeOut, "Cases: 2184") || !strings.Contains(noticeOut, "[Announcement|Schedule]") {
		t.Fatalf("unexpected notice/announcement render:\n%s", noticeOut)
	}

	sysKnown := RenderWithLanguage(
		model.Message{Type: model.MessageTypeSystem, Content: "raw fallback"},
		&Payload{Event: &Event{Kind: "title_changed", Actor: &EventActor{Name: "Alice"}, Title: "Release"}},
		Chinese,
	)
	if sysKnown != "Alice 将群名称修改为「Release」" {
		t.Fatalf("known event render = %q", sysKnown)
	}
	sysUnknown := Render(
		model.Message{Type: model.MessageTypeSystem, Content: "Custom server notice"},
		&Payload{Event: &Event{Kind: "unknown_future_event"}},
	)
	if sysUnknown != "Custom server notice" {
		t.Fatalf("unknown event render = %q, want fallback content", sysUnknown)
	}

	for _, unsafeURL := range []string{"file:///tmp/readme", "//example.invalid/1", "javascript:void(0)"} {
		rendered := Render(
			model.Message{Type: model.MessageTypeOther},
			&Payload{Notice: &Notice{Title: "Help", URL: unsafeURL}},
		)
		if rendered != "[Notice|Help]" {
			t.Fatalf("unsafe notice url %q rendered = %q, want [Notice|Help]", unsafeURL, rendered)
		}
	}
	safeNotice := Render(
		model.Message{Type: model.MessageTypeOther},
		&Payload{Notice: &Notice{Title: "Help", URL: "https://example.com/docs"}},
	)
	if safeNotice != "[Notice|Help](https://example.com/docs)" {
		t.Fatalf("safe notice render = %q", safeNotice)
	}
}
