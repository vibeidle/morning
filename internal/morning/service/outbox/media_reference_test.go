package outbox

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// TestMediaReferencesPassThrough verifies that Channel and morning references and public URLs reach the target Channel unchanged for its OpenFile to read.
func TestMediaReferencesPassThrough(t *testing.T) {
	t.Parallel()
	s := &Service{}
	fid := string(base.NewFileID())
	qualified := "media://" + fid + "/thumb.jpg?quality=t"
	request, err := s.resolveMedia(t.Context(), model.OutboxContentItem{Type: "image", Content: qualified, Media: []base.Media{{URL: qualified, Type: "image"}}})
	if err != nil || request.Content != qualified || len(request.Media) != 1 || request.Media[0].URL != qualified {
		t.Fatal(request, err)
	}
	global := "media://" + fid + "/a.txt?x=1"
	request, err = s.resolveMedia(t.Context(), model.OutboxContentItem{Type: "file", Content: global})
	if err != nil || request.Content != global {
		t.Fatal(request, err)
	}
	const public = "https://cdn.example.com/a.png?x=1"
	request, err = s.resolveMedia(t.Context(), model.OutboxContentItem{Type: "text", Media: []base.Media{{URL: public, Type: "image"}}})
	if err != nil || len(request.Media) != 1 || request.Media[0].URL != public {
		t.Fatal(request, err)
	}
	for _, bad := range []string{"https://u@example.com/a", "media://not-a-file"} {
		if _, err = s.resolveMedia(t.Context(), model.OutboxContentItem{Type: "text", Media: []base.Media{{URL: bad, Type: "image"}}}); err == nil {
			t.Fatal("invalid media accepted", bad)
		}
	}
}
