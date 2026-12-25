package sqltype

import (
	jsonv1 "encoding/json"
	stderrors "errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestJSONValues(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"null", "{}", "[]", `"hello"`, "true", "9223372036854775807", "1e131071", "1e-16383"} {
		t.Run(input[:min(40, len(input))], func(t *testing.T) {
			j, err := ParseJSON([]byte(input))
			if err != nil {
				t.Fatal(err)
			}
			if j.IsSQLNull() {
				t.Fatal("JSON value became SQL NULL")
			}
			v, err := j.Value()
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := v.(string); !ok {
				t.Fatalf("Value type %T", v)
			}
			for _, raw := range []any{v, []byte(v.(string))} {
				var scanned JSON
				if err := scanned.Scan(raw); err != nil {
					t.Fatal(err)
				}
				if string(scanned.Bytes()) != string(j.Bytes()) {
					t.Fatal("round trip changed value")
				}
			}
		})
	}
	var j JSON
	if v, err := j.Value(); v != nil || err != nil {
		t.Fatalf("SQL NULL value=%v error=%v", v, err)
	}
	if _, err := j.Decode[any](); !stderrors.Is(err, ErrSQLNull) {
		t.Fatal(err)
	}
}

func TestJSONNormalizationAndPrecision(t *testing.T) {
	t.Parallel()
	j, err := ParseJSON([]byte(`{"a":1,"a":2,"n":9223372036854775807,"s":"\ud800","nested":{"z":1.2000}}`))
	if err != nil {
		t.Fatal(err)
	}
	v, err := j.Decode[map[string]any]()
	if err != nil {
		t.Fatal(err)
	}
	if v["a"] != jsonv1.Number("2") || v["n"] != jsonv1.Number("9223372036854775807") || v["s"] != "�" {
		t.Fatalf("decoded %#v", v)
	}
	if string(j.Bytes()) != `{"a":2,"n":9223372036854775807,"nested":{"z":12e-1},"s":"�"}` {
		t.Fatalf("normalization %s", j.Bytes())
	}
	for _, input := range []string{"0e999999999999999999999999999999", "1.0000e-16383", "-0.0000"} {
		if _, err := ParseJSON([]byte(input)); err != nil {
			t.Fatalf("%s: %v", input, err)
		}
	}
}

func TestJSONRejectsNonPortableValues(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"", "{} {}", "null trailing", "[1,]", "NaN", `"\u0000"`, `{"\u0000":1}`, `{"n":1e131072}`, "1e-16384", "1e99999999999999999999", "1.01e-16383", "\"\xff\""} {
		t.Run(input, func(t *testing.T) {
			if _, err := ParseJSON([]byte(input)); err == nil {
				t.Fatal("accepted invalid input")
			}
		})
	}
	for _, input := range []any{math.NaN(), math.Inf(1), make(chan int), func() {}} {
		if _, err := EncodeJSON(input); err == nil {
			t.Fatalf("accepted %T", input)
		}
	}
}

func TestCanonicalJSONDoesNotAdmitStorage(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{
		{`{"n":9007199254740993.0,"\u0000":"x\u0000"}`, `{"\u0000":"x\u0000","n":9007199254740993}`},
		{`-10e` + strings.Repeat("9", 100000), `-1e1` + strings.Repeat("0", 100000)},
		{`10e-100000000000000000000`, `1e-99999999999999999999`},
		{`1.0e-131072`, `1e-131072`},
	} {
		for _, input := range pair {
			canonical, err := CanonicalJSON([]byte(input))
			if err != nil || string(canonical) != pair[1] {
				t.Fatalf("canonicalize %s: got %s, %v", input, canonical, err)
			}
			if _, err := ParseJSON([]byte(input)); err == nil {
				t.Fatalf("nonportable value admitted to SQL: %s", input)
			}
		}
	}
}

func TestJSONScanResetAndOwnership(t *testing.T) {
	t.Parallel()
	j, err := ParseJSON([]byte(`{"old":1}`))
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"new":2}`)
	if err := j.Scan(data); err != nil {
		t.Fatal(err)
	}
	data[2] = 'x'
	copy := j.Bytes()
	copy[2] = 'y'
	v, err := j.Decode[map[string]any]()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(v, map[string]any{"new": jsonv1.Number("2")}) {
		t.Fatalf("alias or residual: %#v", v)
	}
	for _, bad := range []any{false, []byte("broken"), nil} {
		err := j.Scan(bad)
		if bad != nil && err == nil {
			t.Fatal("missing scan error")
		}
		if !j.IsSQLNull() {
			t.Fatal("scan retained old value")
		}
	}
}

func TestJSONEncodeNilAndDecodeIsolation(t *testing.T) {
	t.Parallel()
	for _, v := range []any{nil, map[string]int(nil), []int(nil)} {
		j, err := EncodeJSON(v)
		if err != nil {
			t.Fatal(err)
		}
		if string(j.Bytes()) != "null" {
			t.Fatalf("nil -> %s", j.Bytes())
		}
	}
	j, err := EncodeJSON(map[string][]int{"items": {1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := j.Decode[map[string][]int]()
	if err != nil {
		t.Fatal(err)
	}
	a["items"][0] = 99
	b, err := j.Decode[map[string][]int]()
	if err != nil {
		t.Fatal(err)
	}
	if b["items"][0] != 1 {
		t.Fatal("decode shared memory")
	}
	if _, err := j.Decode[int](); err == nil {
		t.Fatal("type mismatch accepted")
	}
}

func TestJSONHugeExponentDoesNotExpand(t *testing.T) {
	t.Parallel()
	j, err := ParseJSON([]byte("1e131071"))
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Bytes()) > 16 {
		t.Fatal("expanded number")
	}
	if _, err := ParseJSON([]byte("1e" + strings.Repeat("9", 100000))); err == nil {
		t.Fatal("unbounded exponent accepted")
	}
}

func TestNormalizeTime(t *testing.T) {
	t.Parallel()
	v := time.Date(2026, 9, 20, 12, 3, 4, 123456789, time.FixedZone("offset", 8*3600))
	got := NormalizeTime(v)
	if got.Location() != time.UTC || got.Hour() != 4 || got.Nanosecond() != 123456000 {
		t.Fatal(got)
	}
	if !NormalizeTime(time.Time{}).IsZero() {
		t.Fatal("zero time changed")
	}
}

func TestJSONIntegerFieldsWithTrailingZeros(t *testing.T) {
	t.Parallel()
	input := struct {
		Count int64
		Limit uint64
	}{Count: -1200, Limit: 18446744073709551610}
	j, err := EncodeJSON(input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := j.Decode[struct {
		Count int64
		Limit uint64
	}]()
	if err != nil || got != input {
		t.Fatalf("round trip %+v %v", got, err)
	}
}
