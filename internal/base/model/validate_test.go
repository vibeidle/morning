package model

import (
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestValidateReturnsInvalidArgument(t *testing.T) {
	t.Parallel()
	future := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := map[string]error{
		"account":              ValidateAccount("", "acct"),
		"object":               ValidateObject([]byte(`[]`)),
		"time":                 ValidateTime(&future),
		"media_ref_bad":        ValidateMediaURL("media://bad"),
		"media_url_bad":        ValidateMediaURL("ftp://example.com/a"),
		"media_type_bad":       (Media{URL: "https://example.com/a", Type: "unknown"}).Validate(),
		"media_dimensions_bad": (Media{URL: "https://example.com/a", Type: MediaTypeImage, Width: 10, Height: 0}).Validate(),
		"media_thumbnail_bad":  (Media{URL: "https://example.com/a", Type: MediaTypeImage, Thumbnail: "media://bad"}).Validate(),
		"content_type_bad":     ValidateContent("unknown", "hi", nil, nil),
		"content_mention_bad":  ValidateContent(MessageTypeText, "hi", nil, []Mention{{}}),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s returned %v (%T), want errors.ErrInvalidArgument", name, err, err)
			}
		})
	}
}
