package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestMessageResponseNullableCollections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, media, mentions string
		wantMedia             []base.Media
		wantMentions          []base.Mention
	}{
		{name: "SQL NULL", wantMedia: []base.Media{}, wantMentions: []base.Mention{}},
		{name: "JSON null", media: "null", mentions: "null"},
		{name: "empty", media: "[]", mentions: "[]", wantMedia: []base.Media{}, wantMentions: []base.Mention{}},
		{name: "media only", media: `[{"type":"image","url":"https://example.com/image.png"}]`, wantMedia: []base.Media{{Type: "image", URL: "https://example.com/image.png"}}, wantMentions: []base.Mention{}},
		{name: "mention only", mentions: `[{"contactID":"alice","name":"Alice"}]`, wantMedia: []base.Media{}, wantMentions: []base.Mention{{ContactID: "alice", Name: "Alice"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := model.Message{ID: "message", Type: "text", Content: "正文"}
			for field, raw := range map[*sqltype.JSON]string{&message.Media: tc.media, &message.Mentions: tc.mentions} {
				if raw != "" {
					var err error
					*field, err = sqltype.ParseJSON([]byte(raw))
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			response, err := NewMessageResp(message)
			if err != nil {
				t.Fatalf("message response rejected %s: %v", tc.name, err)
			}
			if response.ID != "message" || response.Content != "正文" || !reflect.DeepEqual(response.Media, tc.wantMedia) || !reflect.DeepEqual(response.Mentions, tc.wantMentions) {
				t.Fatalf("message response lost fields: %+v", response)
			}
			raw, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]jsontext.Value
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			for name, empty := range map[string]bool{"media": len(tc.wantMedia) == 0, "mentions": len(tc.wantMentions) == 0} {
				if empty && string(fields[name]) != "[]" {
					t.Fatalf("%s = %s, want []", name, fields[name])
				}
			}
		})
	}
}
