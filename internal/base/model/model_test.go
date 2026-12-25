package model

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/mediaref"
)

func TestMediaPublicURL(t *testing.T) {
	t.Parallel()
	ref := mediaref.Reference{FileID: string(NewFileID())}.String()
	for _, raw := range []string{"https://cdn.example.com/a.jpg", "http://example.com/a.png?x=1", "https://example.com:8443/p/%E5%9B%BE.png"} {
		if err := (Media{URL: raw, Type: "image", Thumbnail: raw}).Validate(); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if err := (Media{URL: ref, Type: "video", Thumbnail: raw}).Validate(); err != nil {
			t.Fatalf("thumbnail %s: %v", raw, err)
		}
	}
	for _, raw := range []string{"", "ftp://example.com/a", "file:///etc/passwd", "/files/a.jpg", "https://", "https:///a", "https://user:pw@example.com/a", "https://user@example.com/a", "https://example.com/a#x", "https://example.com/a#", "https:example.com", "https://example.com/\x00", "https://example.com/\n", "javascript:alert(1)", "media://bad", "https://example.com/" + strings.Repeat("a", 4096)} {
		if err := (Media{URL: raw, Type: "image"}).Validate(); err == nil {
			t.Fatalf("accepted %q", raw)
		}
		if err := (Media{URL: ref, Type: "video", Thumbnail: raw}).Validate(); raw != "" && err == nil {
			t.Fatalf("accepted thumbnail %q", raw)
		}
	}
}
