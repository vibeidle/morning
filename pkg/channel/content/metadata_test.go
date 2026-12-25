package content_test

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/channel/content"
	"github.com/vibeidle/morning/pkg/channel/model"
)

// TestMetadataCannotBreakMessageLines ensures title and attribution newlines cannot escape quote blocks or forward indentation, while body newlines are retained.
func TestMetadataCannotBreakMessageLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		message       model.Message
		payload       content.Payload
		want, chinese string
	}{
		{"quote", model.Message{Type: "text", Content: "reply\nsecond line"}, content.Payload{Quote: &content.Quote{SenderName: "Alice]\nInjected", Content: "quoted\nbody"}}, "> [Quote|Alice\\] Injected]\n> quoted\n> body\n\nreply\nsecond line", "> [引用|Alice\\] Injected]\n> quoted\n> body\n\nreply\nsecond line"},
		{"forward", model.Message{Type: "forward", Submessages: []model.Submessage{{SenderName: "Alice\r\nInjected", Type: "text", Content: "body\nsecond line"}}}, content.Payload{Forward: &content.Forward{Title: "Title]\nInjected"}}, "[Forward|Title\\] Injected]\n  Alice Injected\n  body\n  second line", "[合并转发|Title\\] Injected]\n  Alice Injected\n  body\n  second line"},
		{"nested forward", model.Message{Type: "forward", Submessages: []model.Submessage{{SenderName: "Bob\rX", Type: "forward", Payload: jsontext.Value(`{"forward":{"title":"Inner\nInjected"}}`), Submessages: []model.Submessage{{SenderName: "Carol", Type: "text", Content: "hi"}}}}}, content.Payload{Forward: &content.Forward{Title: "Outer"}}, "[Forward|Outer]\n  Bob X\n  [Forward|Inner Injected]\n    Carol\n    hi", "[合并转发|Outer]\n  Bob X\n  [合并转发|Inner Injected]\n    Carol\n    hi"},
		{"link", model.Message{Type: "link"}, content.Payload{Link: &content.Link{Title: "Title\nInjected", URL: "https://example.com", Description: "first\nsecond"}}, "[Link|Title\nInjected](https://example.com)\nfirst\nsecond", "[链接|Title\nInjected](https://example.com)\nfirst\nsecond"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := content.Render(tc.message, &tc.payload)
			if got != tc.want {
				t.Fatalf("got %q; want %q", got, tc.want)
			}
			if got := content.RenderWithLanguage(tc.message, &tc.payload, content.Chinese); got != tc.chinese {
				t.Fatalf("Chinese got %q; want %q", got, tc.chinese)
			}
			if !strings.Contains(got, "\n") {
				t.Fatal("lost actual body lines")
			}
		})
	}
}
