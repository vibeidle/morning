package id

import (
	"math/big"
	"strings"
	"sync"
	"testing"
	"uuid"
)

func TestGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		newID func(Prefix) string
		valid func(string, Prefix) bool
	}{{New, ValidShort}, {NewTypeID, ValidTypeID}} {
		var wg sync.WaitGroup
		var seen sync.Map
		for range 8 {
			wg.Go(func() {
				for range 100 {
					raw := tc.newID("sample")
					if !tc.valid(raw, "sample") {
						t.Error("invalid generated ID")
					}
					if _, ok := seen.LoadOrStore(raw, true); ok {
						t.Error("duplicate ID")
					}
				}
			})
		}
		wg.Wait()
	}
}
func TestInvalidPrefix(t *testing.T) {
	t.Parallel()
	for _, prefix := range []Prefix{"", "Sample", "a_b", "a1", "é", "a\n", Prefix(strings.Repeat("a", 64))} {
		if ValidPrefix(prefix) {
			t.Errorf("accepted %q", prefix)
		}
		if _, err := NewSafe(prefix); err == nil {
			t.Error("accepted short prefix")
		}
		if _, err := NewTypeIDSafe(prefix); err == nil {
			t.Error("accepted type ID prefix")
		}
	}
	if !ValidPrefix(Prefix(strings.Repeat("a", 63))) {
		t.Fatal("rejected max prefix")
	}
}

func TestShortCanonicalEncoding(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"sample_0000000000000", "sample_zzzzzzzzzzzzy"} {
		if !ValidShort(raw, "sample") {
			t.Fatalf("rejected %s", raw)
		}
	}
	for _, raw := range []string{
		"", "sample", "other_0000000000000", "_0000000000000", "sample_",
		"sample_000000000000", "sample_00000000000000", "sample_0000000000001",
		"sample_zzzzzzzzzzzzz", "sample_ZZZZZZZZZZZZY", "sample_ooooooooooooo",
		"sample_iiiiiiiiiiiii", "sample_lllllllllllll", "sample_uuuuuuuuuuuuu",
		"sample_000000000000\n", "sample_000000000000é", "sample__0000000000000",
	} {
		if ValidShort(raw, "sample") {
			t.Errorf("accepted invalid ID %q", raw)
		}
	}
	raw := NewTypeID("sample")
	if ValidShort(raw, "sample") {
		t.Fatal("accepted other kind with same prefix")
	}
}

func TestUUIDBitsAndEncoding(t *testing.T) {
	t.Parallel()
	valid := uuid.MustParse("01890a5d-ac96-774b-bcce-b302c03083bc")
	if !ValidTypeID("sample_"+encode128(valid), "sample") {
		t.Fatal("rejected UUIDv7")
	}
	for _, version := range []byte{0, 1, 4, 6, 8, 15} {
		bad := valid
		bad[6] = version<<4 | bad[6]&15
		if ValidTypeID("sample_"+encode128(bad), "sample") {
			t.Errorf("accepted version %d", version)
		}
	}
	for _, variant := range []byte{0, 1, 3} {
		bad := valid
		bad[8] = variant<<6 | bad[8]&63
		if ValidTypeID("sample_"+encode128(bad), "sample") {
			t.Errorf("accepted variant %d", variant)
		}
	}
	for _, suffix := range []string{
		"", "0000000000000", "8zzzzzzzzzzzzzzzzzzzzzzzzz",
		"7Zzzzzzzzzzzzzzzzzzzzzzzzz", "7zZzzzzzzzzzzzzzzzzzzzzzzz",
		"7zzzzzzzzzzzzzzzzzzzzzzzz\n", "oooooooooooooooooooooooooo",
	} {
		if ValidTypeID("sample_"+suffix, "sample") {
			t.Errorf("accepted invalid suffix %q", suffix)
		}
	}
}

func TestEncodingVectors(t *testing.T) {
	t.Parallel()
	var ones [16]byte
	for i := range ones {
		ones[i] = 255
	}
	for _, tc := range []struct {
		data [16]byte
		want string
	}{
		{[16]byte{}, "00000000000000000000000000"},
		{ones, "7zzzzzzzzzzzzzzzzzzzzzzzzz"},
	} {
		if got := encode128(tc.data); got != tc.want {
			t.Fatalf("got %s, want %s", got, tc.want)
		}
	}
	if got := encoding.EncodeToString(ones[:8]); got != "zzzzzzzzzzzzy" {
		t.Fatalf("short encoding = %s", got)
	}
}

func FuzzEncoding128(f *testing.F) {
	f.Add(make([]byte, 16))
	f.Add([]byte("0123456789abcdef"))
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) != 16 {
			return
		}
		data := [16]byte(input)
		raw := encode128(data)
		digits := new(big.Int).SetBytes(input).Text(32)
		var expected strings.Builder
		expected.WriteString(strings.Repeat("0", 26-len(digits)))
		for _, digit := range digits {
			i := strings.IndexRune("0123456789abcdefghijklmnopqrstuv", digit)
			expected.WriteByte(alphabet[i])
		}
		if raw != expected.String() {
			t.Fatalf("encoding = %s, want %s", raw, expected.String())
		}
		decoded, err := decode128(raw)
		if err != nil || decoded != data {
			t.Fatalf("roundtrip = %x, %v", decoded, err)
		}
	})
}
