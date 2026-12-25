package id_test

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/id"
)

type testID string

func (testID) IDPrefix() id.Prefix { return "sample" }

func typedPrefix[T id.TypedID]() id.Prefix { var zero T; return zero.IDPrefix() }

func TestParsingAndTypedIDs(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"0000000000000", "OOOOOOOOOOOOO", "IIIIIIIIIIIII", "LLLLLLLLLLLLL", "ABCDEF0123456"} {
		prefix, got, err := id.ParseStrict("sample_"+suffix, typedPrefix[testID](), id.Short)
		if err != nil || prefix != "sample" || got != suffix {
			t.Fatalf("parse %s: %s %s %v", suffix, prefix, got, err)
		}
	}
	for _, raw := range []string{"", "_suffix", "sample", "other_0000000000000", "sample_000000000000!", "sample_short"} {
		if _, _, err := id.ParseStrict(raw, "sample", id.Short); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	p, s, err := id.Parse("sample_a_b")
	if err != nil || p != "sample" || s != "a_b" {
		t.Fatal("Parse did more than split")
	}
	if _, s, err := id.Parse("sample_"); err != nil || s != "" {
		t.Fatal("Parse rejected empty suffix")
	}
	if !id.HasPrefix("sample_", "sample") || id.HasPrefix("samplex_value", "sample") || id.HasPrefix("sample", "sample") {
		t.Fatal("prefix boundary")
	}
	if _, _, err := id.ParseStrict("sample_0000000000000", "sample", id.Kind(99)); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestPublicCrockfordEncoding(t *testing.T) {
	t.Parallel()
	for _, data := range [][16]byte{{}, {0x42, 0x01, 0xab}, {0xff, 0xff}} {
		encoded := id.Encode128(data)
		for _, raw := range []string{encoded, strings.ToUpper(encoded), strings.NewReplacer("0", "O", "1", "L").Replace(encoded), strings.ReplaceAll(encoded, "1", "I")} {
			got, err := id.Decode128(raw)
			if err != nil || got != data {
				t.Fatalf("round trip %s: %x %v", raw, got, err)
			}
		}
	}
	for _, raw := range []string{"short", "8" + strings.Repeat("0", 25), strings.Repeat("0", 25) + "!", strings.Repeat("0", 25) + "\n"} {
		if _, err := id.Decode128(raw); err == nil {
			t.Errorf("decoded %q", raw)
		}
	}
	if id.Encode(nil) != "" || id.Encode([]byte{255, 255, 255, 255, 255, 255, 255, 255}) != "zzzzzzzzzzzzy" {
		t.Fatal("short encoding changed")
	}
	raw := "sample_" + strings.Repeat("O", 26)
	if _, _, err := id.ParseStrict(raw, "sample", id.TypeID); err != nil {
		t.Fatal(err)
	}
	if id.ValidTypeID(raw, "sample") {
		t.Fatal("canonical validation accepted alias/non-v7")
	}
	if _, _, err := id.ParseStrict("sample_8"+strings.Repeat("0", 25), "sample", id.TypeID); err == nil {
		t.Fatal("overflow accepted")
	}
}
