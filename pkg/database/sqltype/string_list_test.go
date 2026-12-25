package sqltype

import (
	"slices"
	"testing"
)

func TestStringListSQL(t *testing.T) {
	t.Parallel()
	for _, value := range []StringList{nil, {}, {"00123", "中文", "comma,quote\"", ""}} {
		encoded, err := value.Value()
		if err != nil {
			t.Fatal(err)
		}
		var got StringList
		if err := got.Scan(encoded); err != nil || !slices.Equal(got, value) {
			t.Fatalf("round trip %v: %v %v", value, got, err)
		}
		if len(value) == 0 && encoded != "[]" {
			t.Fatalf("empty list encoded as %v", encoded)
		}
	}
	var got StringList
	raw := []byte(`["kept"]`)
	if err := got.Scan(raw); err != nil {
		t.Fatal(err)
	}
	raw[2] = 'x'
	if got[0] != "kept" {
		t.Fatal("retained driver buffer")
	}
	for _, empty := range []any{nil, "null", "[]"} {
		got = StringList{"stale"}
		if err := got.Scan(empty); err != nil || len(got) != 0 {
			t.Fatalf("empty did not reset: %v %v", got, err)
		}
	}
	for _, invalid := range []any{1, "", `{}`, `[1]`, `[null]`, `["a",null]`, `["\u0000"]`, `["a"] trailing`, []byte{'[', '"', 0xff, '"', ']'}} {
		got = StringList{"stale"}
		if err := got.Scan(invalid); err == nil || len(got) != 0 {
			t.Fatalf("invalid input retained data: %v %v", got, err)
		}
	}
	for _, invalid := range []StringList{{"\x00"}, {string([]byte{0xff})}} {
		if _, err := invalid.Value(); err == nil {
			t.Fatal("accepted invalid SQL JSON string")
		}
	}
}
