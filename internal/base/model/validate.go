package model

import (
	"bytes"
	"encoding/json/jsontext"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// ValidKey checks shared source key boundaries; it preserves case, leading zeros, and native separators without rewriting identities.
func ValidKey(v string) bool {
	return len(v) <= 512 && strings.TrimSpace(v) != "" && utf8.ValidString(v) && !strings.ContainsRune(v, 0)
}

// ValidateAccount checks a source identity without granting it permissions.
func ValidateAccount(channelType, accountID string) error {
	if !ValidKey(channelType) || !ValidKey(accountID) {
		return errors.ErrInvalidArgument.New("channelType and accountID must be nonempty valid source keys")
	}
	return nil
}

// MaxPayloadBytes is the byte limit for source extension payloads; nested structures such as merged forwards must fit complete records.
const MaxPayloadBytes = 512 << 10

// ValidateObject rejects non-object payloads and preserves original JSON number values.
func ValidateObject(v []byte) error {
	if len(v) == 0 {
		return nil
	}
	v = bytes.TrimSpace(v)
	if len(v) > MaxPayloadBytes || !jsontext.Value(v).IsValid() || v[0] != '{' {
		return errors.ErrInvalidArgument.Newf("payload must be a JSON object of at most %d KiB", MaxPayloadBytes>>10)
	}
	return nil
}

// ValidateTime checks the time range representable across databases; nil means unknown.
func ValidateTime(t *time.Time) error {
	if t != nil && (t.Year() < 1 || t.Year() > 9999) {
		return errors.ErrInvalidArgument.New("time must have a year between 1 and 9999")
	}
	return nil
}

// ValidateMediaURL accepts media:// references or stable public HTTP(S) absolute URLs; the latter require a host and must not contain credentials or a fragment.
// The source is responsible for URL stability and anonymous access; this only checks syntax without network access.
func ValidateMediaURL(raw string) error {
	if strings.HasPrefix(raw, "media://") {
		if _, err := mediaref.Parse(raw); err != nil {
			return errors.ErrInvalidArgument.New("invalid media reference")
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 4096 || !utf8.ValidString(raw) || strings.ContainsFunc(raw, func(r rune) bool { return r < 32 || r == 127 }) ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.ErrInvalidArgument.New("invalid media reference")
	}
	return nil
}

// Validate checks media references and known sizes.
// Sending and persistence require a valid thumbnail reference. Source conversion drops invalid thumbnails before validation.
func (m Media) Validate() error {
	if err := ValidateMediaURL(m.URL); err != nil {
		return err
	}
	if !slices.Contains([]string{MediaTypeImage, MediaTypeVoice, MediaTypeVideo, MediaTypeFile, MediaTypeSticker}, m.Type) || m.Size < 0 {
		return errors.ErrInvalidArgument.New("invalid media type or size")
	}
	if m.Width < 0 || m.Height < 0 || m.DurationMilliseconds < 0 || (m.Width == 0) != (m.Height == 0) {
		return errors.ErrInvalidArgument.New("invalid media dimensions or duration")
	}
	if m.Thumbnail != "" {
		if err := ValidateMediaURL(m.Thumbnail); err != nil {
			return errors.ErrInvalidArgument.New("invalid media thumbnail reference")
		}
	}
	return nil
}

// ValidateContent checks the shared content contract for sending and receiving without inferring native capabilities from the body.
func ValidateContent(kind, content string, media []Media, mentions []Mention) error {
	if !slices.Contains([]string{MessageTypeText, MessageTypeImage, MessageTypeVoice, MessageTypeVideo, MessageTypeFile, MessageTypeSticker, MessageTypeLink, MessageTypeLocation, MessageTypeContact, MessageTypeForward, MessageTypeMixed, MessageTypeSystem, MessageTypeRecall, MessageTypeOther}, kind) {
		return errors.ErrInvalidArgument.New("unsupported message type")
	}
	if len(content) > 262144 || len(media) > 100 || len(mentions) > 1000 {
		return errors.ErrInvalidArgument.New("message exceeds its limits")
	}
	for _, m := range media {
		if err := m.Validate(); err != nil {
			return err
		}
	}
	for _, m := range mentions {
		if m.ContactID != "" && !ValidKey(m.ContactID) {
			return errors.ErrInvalidArgument.New("invalid mention contactID")
		}
		if m.ContactID == "" && m.Name == "" && !m.All && !m.IsSelf {
			return errors.ErrInvalidArgument.New("mention must identify a target")
		}
	}
	return nil
}
