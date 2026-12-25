package provider

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/store"
)

func TestNativeKeyEncoding(t *testing.T) {
	for _, raw := range []string{"", "x", "a:b/c.turn", "\x00", "\xff", "\u2003", "~", "~b.AA", strings.Repeat("a", 512)} {
		key := NativeKey(raw)
		if !strings.HasPrefix(key, "~b.") {
			if key != raw {
				t.Fatalf("native key changed: %q -> %q", raw, key)
			}
			continue
		}
		decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(key, "~b."))
		if err != nil || string(decoded) != raw {
			t.Fatalf("not reversible: %q -> %q: %v", raw, key, err)
		}
	}
	if NativeKey("\x00") != "~b.AA" || NativeKey("~b.AA") == NativeKey("\x00") {
		t.Fatal("reserved marker merged native identities")
	}
	if NativeKey("x") != "x" {
		t.Fatal("valid native key was replaced")
	}
}

func TestSourceIDLengthIncludesPrefix(t *testing.T) {
	for _, size := range []int{511, 512, 513} {
		key := "claude:" + NativeKey(strings.Repeat("a", size-len("claude:")))
		_, err := checkedSourceID(key)
		if (err == nil) != (size <= 512) {
			t.Fatalf("%d-byte source ID: %v", size, err)
		}
	}
	if ScopedKey("a:b", "c") == ScopedKey("a", "b:c") {
		t.Fatal("thread keys merged")
	}
	if ContentKey("a", 0) == NativeKey("~c.YQ.0") {
		t.Fatal("content key merged with native text")
	}
}

func TestPositionFallbackRetainsScopes(t *testing.T) {
	refs := []store.SourceRef{{FileID: "segment", Ordinal: 7, Role: "block", Selector: 2}}
	long := strings.Repeat("a", 513)
	input, err := sourceID("", NativeKey(long), refs)
	if err != nil || input != "~p.c2VnbWVudA.7" {
		t.Fatalf("position=%q %v", input, err)
	}
	block, err := sourceBlockID(ContentKey(long, 2), refs)
	if err != nil || block != "~c.fnAuYzJWbmJXVnVkQS43.2" {
		t.Fatalf("content position=%q %v", block, err)
	}
	turn, err := sourceID("", "~t."+long, refs)
	if err != nil || turn == input {
		t.Fatalf("fallback merged turn with input: %s %v", turn, err)
	}
	if _, err := sourceID("", long, []store.SourceRef{{FileID: "database", Table: "message", Keys: []string{long}}}); err == nil {
		t.Fatal("database identity was silently shortened")
	}
}
