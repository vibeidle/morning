package provider

import (
	"encoding/base64"
	"strconv"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

// NativeKey preserves valid native bytes and reserves the entire escape namespace.
func NativeKey(native string) string {
	if base.ValidKey(native) && !strings.HasPrefix(native, "~") {
		return native
	}
	return "~b." + base64.RawURLEncoding.EncodeToString([]byte(native))
}

// ScopedKey identifies a record whose native key is unique only within its thread.
func ScopedKey(thread, key string) string {
	return "~s." + base64.RawURLEncoding.EncodeToString([]byte(thread)) + "." + base64.RawURLEncoding.EncodeToString([]byte(key))
}

// ContentKey identifies a content position in a native record, before filtering blocks.
func ContentKey(record string, index int) string {
	return "~c." + base64.RawURLEncoding.EncodeToString([]byte(record)) + "." + strconv.Itoa(index)
}

// PositionKey identifies a nonempty complete JSONL record in its logical segment.
func PositionKey(segment string, ordinal int) string {
	return "~p." + base64.RawURLEncoding.EncodeToString([]byte(segment)) + "." + strconv.Itoa(ordinal)
}

// RecordKey uses a source position only when a JSONL record lacks a native key.
func RecordKey(native, segment string, ordinal int) string {
	if native == "" {
		return PositionKey(segment, ordinal)
	}
	return NativeKey(native)
}

func checkedSourceID(key string) (string, error) {
	if !base.ValidKey(key) {
		return "", ErrUnsupportedFormat.New("The source identity exceeds the 512-byte key limit or has no usable native key")
	}
	return key, nil
}

func sourceID(prefix, key string, refs []store.SourceRef) (string, error) {
	if id, err := checkedSourceID(prefix + key); err == nil {
		return id, nil
	}
	for _, ref := range refs {
		if ref.Ordinal > 0 && ref.Table == "" {
			position := PositionKey(ref.FileID, ref.Ordinal)
			if strings.HasPrefix(key, "~t.") {
				position = "~t." + base64.RawURLEncoding.EncodeToString([]byte(position))
			}
			return checkedSourceID(prefix + position)
		}
	}
	return checkedSourceID(prefix + key)
}

func sourceBlockID(key string, refs []store.SourceRef) (string, error) {
	if id, err := checkedSourceID(key); err == nil {
		return id, nil
	}
	for _, ref := range refs {
		if ref.Ordinal > 0 && ref.Table == "" {
			return checkedSourceID(ContentKey(PositionKey(ref.FileID, ref.Ordinal), ref.Selector))
		}
	}
	return checkedSourceID(key)
}

func identityReferences(anchor *store.SourceRef, refs []store.SourceRef) []store.SourceRef {
	if anchor != nil {
		return []store.SourceRef{*anchor}
	}
	return refs
}
