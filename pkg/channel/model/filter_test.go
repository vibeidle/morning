package model

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestNormalizeFilterCanonicalForm(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, input, canonical, hash string
	}{
		{"empty", `{}`, `{}`, "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},
		{"empty-spaced", `{ }`, `{}`, "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},
		{"sorted", `{"b":2,"a":{"y":1,"x":0}}`, `{"a":{"x":0,"y":1},"b":2}`, "befc3498e8e8668d0fd6ae00b6a747da1fbcb14c78550b490625c8841dc8a459"},
		{"sorted-spaced", `{ "a":{"x":0,"y":1},"b":2 }`, `{"a":{"x":0,"y":1},"b":2}`, "befc3498e8e8668d0fd6ae00b6a747da1fbcb14c78550b490625c8841dc8a459"},
		{"array-order", `{"a":[2,1]}`, `{"a":[2,1]}`, "439e3fbf35fa867d156db2626f94efbd435852a97bbe16660ee529d9bda0e502"},
		{"array-sorted", `{"a":[1,2]}`, `{"a":[1,2]}`, "01530d164d479cf08e26d3b1ad9bdba927120d97e2d057a6d792db778780d720"},
		{"big-integer", `{"n":9007199254740993}`, `{"n":9007199254740993}`, "4ac8309cc76123ef6c5325ef925fc873e9b5856ec4f844ef1462f9303960378a"},
		{"string", `{"s":"\u4e2d\u6587"}`, `{"s":"中文"}`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			canonical, err := NormalizeFilter([]byte(test.input))
			if err != nil || canonical != test.canonical {
				t.Fatalf("canonical=%q want %q err=%v", canonical, test.canonical, err)
			}
			if test.hash == "" {
				return
			}
			hash, err := FilterHash([]byte(test.input))
			if err != nil || hash != test.hash {
				t.Fatalf("hash=%q want %q err=%v", hash, test.hash, err)
			}
		})
	}
}

func TestNormalizeFilterNumberLiterals(t *testing.T) {
	t.Parallel()
	hashes := make(map[string]string, 5)
	for _, number := range []string{"1", "1.0", "1e0", "1E+0", "-0"} {
		input := `{"n":` + number + `}`
		canonical, err := NormalizeFilter([]byte(input))
		if err != nil || canonical != input {
			t.Fatalf("literal %q canonical=%q err=%v", number, canonical, err)
		}
		hash, err := FilterHash([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		if previous, exists := hashes[hash]; exists {
			t.Fatalf("literals %q and %q share hash", previous, number)
		}
		hashes[hash] = number
	}
}

func TestNormalizeFilterByteLimit(t *testing.T) {
	t.Parallel()
	exact := `{"s":"` + strings.Repeat("A", 4088) + `"}`
	over := `{"s":"` + strings.Repeat("A", 4089) + `"}`
	if len(exact) != 4096 || len(over) != 4097 {
		t.Fatal(len(exact), len(over))
	}
	if _, err := NormalizeFilter([]byte(exact)); err != nil {
		t.Fatal(err)
	}
	if _, err := NormalizeFilter([]byte(over)); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatal(err)
	}
	padded := func(size int) []byte {
		body := `{"a":1}`
		return []byte(strings.Repeat(" ", size-len(body)) + body)
	}
	if len(padded(4096)) != 4096 || len(padded(4097)) != 4097 {
		t.Fatal("padding")
	}
	canonical, err := NormalizeFilter(padded(4096))
	if err != nil || canonical != `{"a":1}` {
		t.Fatal(canonical, err)
	}
	if _, err := NormalizeFilter(padded(4097)); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatal("whitespace bypassed the byte limit")
	}
}

func TestNormalizeFilterRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	depth3 := `{"a":{"b":{"c":0}}}`
	depth4 := `{"a":{"b":{"c":{"d":0}}}}`
	depth5 := `{"a":{"b":{"c":{"d":{"e":0}}}}}`
	arrayDepth4 := `{"a":{"b":{"c":[0]}}}`
	arrayDepth5 := `{"a":{"b":{"c":{"d":[0]}}}}`
	for name, input := range map[string]string{
		"null":             `null`,
		"array":            `[]`,
		"string":           `"x"`,
		"number":           `1`,
		"truncated":        `{"a":`,
		"two-values":       `{}{}`,
		"empty":            ``,
		"whitespace":       `   `,
		"duplicate":        `{"a":1,"a":2}`,
		"nested-duplicate": `{"a":{"b":1,"b":2}}`,
		"escaped-name":     `{"a":1,"\u0061":2}`,
		"trailing-comma":   `{"a":1,}`,
		"missing-value":    `{"a":}`,
		"depth-5":          depth5,
		"array-depth-5":    arrayDepth5,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizeFilter([]byte(input)); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("accepted %q: %v", input, err)
			}
		})
	}
	for name, input := range map[string]string{"depth-3": depth3, "depth-4": depth4, "array-depth-4": arrayDepth4} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizeFilter([]byte(input)); err != nil {
				t.Fatalf("rejected %q: %v", input, err)
			}
		})
	}
}

func TestPageQueryFilterHash(t *testing.T) {
	t.Parallel()
	omitted, err := (PageQuery{}).FilterHash()
	if err != nil {
		t.Fatal(err)
	}
	empty, err := FilterHash([]byte(`{}`))
	if err != nil || omitted != empty {
		t.Fatal("omitted filter differs from empty object", omitted, empty)
	}
	agent, err := (PageQuery{Filter: jsontext.Value(`{"agent":"codex"}`)}).FilterHash()
	if err != nil || agent == empty {
		t.Fatal("distinct filters share a hash", agent, err)
	}
	if _, err := (PageQuery{Filter: jsontext.Value(`{"a":1,"a":2}`)}).FilterHash(); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatal(err)
	}
}
