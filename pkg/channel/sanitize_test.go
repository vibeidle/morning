package channel

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func repeatA(n int) string { return strings.Repeat("a", n) }

func decodeFields(t *testing.T, raw jsontext.Value) map[string]jsontext.Value {
	t.Helper()
	fields := make(map[string]jsontext.Value)
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return fields
}

func isTrue(raw jsontext.Value) bool {
	return raw != nil && raw.Kind() == 't'
}

func TestSanitizeMessageSubsessions(t *testing.T) {
	t.Parallel()
	t.Run("G01 sorts by createdAt then id and keeps unknown last", func(t *testing.T) {
		t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		t2 := t1.Add(time.Second)
		message := &channelmodel.Message{Subsessions: []channelmodel.SubsessionSummary{
			{ID: "b", CreatedAt: t2},
			{ID: "c", CreatedAt: t1},
			{ID: "a", CreatedAt: t1},
			{ID: "z"},
			{ID: "y"},
		}}
		if _, err := SanitizeMessage(message); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, item := range message.Subsessions {
			ids = append(ids, item.ID)
		}
		if strings.Join(ids, ",") != "a,c,b,y,z" {
			t.Fatalf("order = %v", ids)
		}
	})

	t.Run("G03 caps at 64 and marks the payload", func(t *testing.T) {
		items := make([]channelmodel.SubsessionSummary, MaxSubsessions+1)
		for i := range items {
			items[i] = channelmodel.SubsessionSummary{ID: fmt.Sprintf("%03d", i), CreatedAt: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC)}
		}
		message := &channelmodel.Message{Subsessions: items, Payload: jsontext.Value(`{"vendor":7}`)}
		if _, err := SanitizeMessage(message); err != nil {
			t.Fatal(err)
		}
		if len(message.Subsessions) != MaxSubsessions || message.Subsessions[0].ID != "000" || message.Subsessions[MaxSubsessions-1].ID != "063" {
			t.Fatalf("capped array = %d", len(message.Subsessions))
		}
		fields := decodeFields(t, message.Payload)
		if string(fields["vendor"]) != "7" || !isTrue(fields["subsessionsTruncated"]) {
			t.Fatalf("payload = %s", message.Payload)
		}
		first, err := SanitizeMessage(message)
		if err != nil {
			t.Fatal(err)
		}
		second, err := SanitizeMessage(message)
		if err != nil {
			t.Fatal(err)
		}
		if first || second || len(message.Subsessions) != MaxSubsessions || !isTrue(decodeFields(t, message.Payload)["subsessionsTruncated"]) {
			t.Fatal("subsession sanitize is not idempotent")
		}
	})

	t.Run("G04 truncates names on a UTF-8 boundary", func(t *testing.T) {
		for _, test := range []struct {
			name string
			want string
		}{
			{repeatA(MaxSubsessionNameBytes), repeatA(MaxSubsessionNameBytes)},
			{repeatA(MaxSubsessionNameBytes + 1), repeatA(MaxSubsessionNameBytes)},
			{strings.Repeat("界", 85) + "a", strings.Repeat("界", 85) + "a"},
			{strings.Repeat("界", 85) + "ab", strings.Repeat("界", 85) + "a"},
		} {
			original := test.name
			message := &channelmodel.Message{Subsessions: []channelmodel.SubsessionSummary{{ID: "t", Name: test.name}}}
			if _, err := SanitizeMessage(message); err != nil {
				t.Fatal(err)
			}
			if message.Subsessions[0].Name != test.want || len(message.Subsessions[0].Name) > MaxSubsessionNameBytes {
				t.Fatalf("name %d bytes = %q", len(original), message.Subsessions[0].Name)
			}
			if !utf8.ValidString(message.Subsessions[0].Name) {
				t.Fatalf("name is not valid UTF-8: %q", message.Subsessions[0].Name)
			}
		}
	})
}

func TestSanitizeSubmessageJSON(t *testing.T) {
	t.Run("NUL_in_text_keys_and_arrays", func(t *testing.T) {
		sub := &channelmodel.Submessage{
			Type: "tool", Content: "a\x00b",
			Data:    jsontext.Value(`{"output":"x\u0000y","arguments":{"k":"z\u0000w"},"extra":{"a\u0000b":["v\u0000",{"k":"\u0000"}]}}`),
			Payload: jsontext.Value(`{"vendor":{"k\u0000":["first","\u0000"]}}`),
		}
		truncated, err := SanitizeSubmessage(sub)
		if err != nil {
			t.Fatal(err)
		}
		if truncated || sub.Truncated || sub.Content != "a�b" {
			t.Fatalf("content=%q truncated=%t/%t", sub.Content, truncated, sub.Truncated)
		}
		want := map[string]string{
			"output": `"x�y"`, "arguments": `{"k":"z�w"}`,
			"extra": `{"a�b":["v�",{"k":"�"}]}`,
		}
		fields := decodeFields(t, sub.Data)
		if len(fields) != len(want) {
			t.Fatalf("unexpected fields or truncation flags: %s", sub.Data)
		}
		for key, value := range want {
			if string(fields[key]) != value {
				t.Errorf("%s = %s, want %s", key, fields[key], value)
			}
		}
		if string(sub.Payload) != `{"vendor":{"k�":["first","�"]}}` {
			t.Fatalf("payload = %s", sub.Payload)
		}
	})

	t.Run("number_literals_and_extensions", func(t *testing.T) {
		sub := &channelmodel.Submessage{
			Data:    jsontext.Value(`{"arguments":{"n":9007199254740993,"s":"a\u0000"},"big":18446744073709551615,"ratio":1.00e+2,"vendor":{"enabled":false,"n":0,"items":[],"value":null},"newField":"keep"}`),
			Payload: jsontext.Value(`{"big":9007199254740993,"ratio":1.00e+2,"unknown":null}`),
		}
		truncated, err := SanitizeSubmessage(sub)
		if err != nil {
			t.Fatal(err)
		}
		if truncated || sub.Truncated {
			t.Fatal("small JSON was marked truncated")
		}
		fields := decodeFields(t, sub.Data)
		for key, want := range map[string]string{
			"arguments": `{"n":9007199254740993,"s":"a�"}`,
			"big":       "18446744073709551615", "ratio": "1.00e+2",
			"vendor": `{"enabled":false,"n":0,"items":[],"value":null}`, "newField": `"keep"`,
		} {
			if string(fields[key]) != want {
				t.Errorf("%s = %s, want %s", key, fields[key], want)
			}
		}
		if string(sub.Payload) != `{"big":9007199254740993,"ratio":1.00e+2,"unknown":null}` {
			t.Fatalf("payload = %s", sub.Payload)
		}
	})

	t.Run("normalized_key_collision", func(t *testing.T) {
		for _, test := range []struct {
			name      string
			raw       string
			collision bool
		}{
			{"distinct", `{"extra":{"a\u0000":1,"b\uFFFD":2}}`, false},
			{"NUL_first", `{"extra":{"a\u0000":1,"a\uFFFD":2}}`, true},
			{"replacement_first", `{"extra":{"a\uFFFD":2,"a\u0000":1}}`, true},
		} {
			t.Run(test.name, func(t *testing.T) {
				sub := &channelmodel.Submessage{Data: jsontext.Value(test.raw)}
				_, err := SanitizeSubmessage(sub)
				if test.collision {
					if !errors.Is(err, errors.ErrInvalidArgument) {
						t.Fatalf("normalized key collision error = %v, want InvalidArgument", err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					if string(sub.Data) != `{"extra":{"a�":1,"b�":2}}` {
						t.Fatalf("distinct keys changed: %s", sub.Data)
					}
				}
			})
		}
	})
}

func TestSanitizeSubmessageOutputBoundary(t *testing.T) {
	const limit = 256 << 10
	for _, test := range []struct {
		name      string
		input     string
		want      string
		truncated bool
	}{
		{"exact", repeatA(limit), repeatA(limit), false},
		{"over", repeatA(limit + 1), repeatA(limit), true},
		{"UTF8_exact", repeatA(limit-3) + "界", repeatA(limit-3) + "界", false},
		{"UTF8_crossing", repeatA(limit-2) + "界", repeatA(limit - 2), true},
		{"NUL_growth", repeatA(limit-1) + "\x00", repeatA(limit - 1), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, err := json.Marshal(map[string]string{"output": test.input})
			if err != nil {
				t.Fatal(err)
			}
			sub := &channelmodel.Submessage{Type: "tool", Data: data}
			truncated, err := SanitizeSubmessage(sub)
			if err != nil {
				t.Fatal(err)
			}
			fields := decodeFields(t, sub.Data)
			var output string
			if err := json.Unmarshal(fields["output"], &output); err != nil {
				t.Fatal(err)
			}
			if output != test.want || !utf8.ValidString(output) {
				t.Fatalf("output prefix mismatch: bytes=%d, want %d valid UTF-8 bytes", len(output), len(test.want))
			}
			if truncated != test.truncated || sub.Truncated != test.truncated || isTrue(fields["outputTruncated"]) != test.truncated {
				t.Fatalf("truncation=%t/%t/%s, want %t", truncated, sub.Truncated, fields["outputTruncated"], test.truncated)
			}
			if !test.truncated && fields["outputTruncated"] != nil {
				t.Fatal("exact output gained a truncation flag")
			}
		})
	}
}

func TestSanitizeSubmessageArgumentsBoundary(t *testing.T) {
	const limit = 256 << 10
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprintf("limit_plus_%d", extra), func(t *testing.T) {
			input := `{"x":"` + repeatA(limit-8+extra) + `"}`
			sub := &channelmodel.Submessage{Data: jsontext.Value(`{"arguments":` + input + `}`)}
			truncated, err := SanitizeSubmessage(sub)
			if err != nil {
				t.Fatal(err)
			}
			fields := decodeFields(t, sub.Data)
			arguments := fields["arguments"]
			if extra == 0 {
				if string(arguments) != input || truncated || sub.Truncated || fields["argumentsTruncated"] != nil {
					t.Fatal("exact JSON arguments must remain an unmarked object")
				}
				return
			}
			var prefix string
			if err := json.Unmarshal(arguments, &prefix); err != nil {
				t.Fatalf("oversized arguments must become a JSON string: %v", err)
			}
			if prefix != input[:limit-5] || len(arguments) != limit {
				t.Fatalf("arguments prefix/encoded budget mismatch: prefix=%d bytes, JSON=%d bytes", len(prefix), len(arguments))
			}
			if !truncated || !sub.Truncated || !isTrue(fields["argumentsTruncated"]) {
				t.Fatal("oversized arguments lost truncation markers")
			}
		})
	}
}

func TestSanitizeMessageContentBoundary(t *testing.T) {
	const limit = 256 << 10
	for _, test := range []struct {
		name      string
		input     string
		want      string
		truncated bool
	}{
		{"exact", repeatA(limit), repeatA(limit), false},
		{"over", repeatA(limit + 1), repeatA(limit), true},
		{"UTF8_crossing", repeatA(limit-2) + "界", repeatA(limit - 2), true},
		{"NUL_growth", repeatA(limit-1) + "\x00", repeatA(limit - 1), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := &channelmodel.Message{
				Content: test.input,
				Payload: jsontext.Value(`{"vendor":7,"unknown":{"a":0,"b":false,"c":null}}`),
			}
			truncated, err := SanitizeMessage(message)
			if err != nil {
				t.Fatal(err)
			}
			if message.Content != test.want || !utf8.ValidString(message.Content) || truncated != test.truncated {
				t.Fatalf("message prefix/truncation mismatch: bytes=%d truncated=%t, want %d/%t", len(message.Content), truncated, len(test.want), test.truncated)
			}
			fields := decodeFields(t, message.Payload)
			if string(fields["vendor"]) != "7" || string(fields["unknown"]) != `{"a":0,"b":false,"c":null}` || isTrue(fields["truncated"]) != test.truncated {
				t.Fatalf("payload = %s", message.Payload)
			}
			if !test.truncated && fields["truncated"] != nil {
				t.Fatal("exact content gained a truncation flag")
			}
		})
	}
}

func TestSanitizeSubmessageEscapedOutputBudget(t *testing.T) {
	const limit = 960 << 10
	const envelope = `{"position":0,"type":"tool","content":"","media":[],"mentions":[],"data":{"output":""}}`
	output := strings.Repeat("\n", 32)
	content := repeatA(limit + 1 - len(envelope) - 2*32)
	sub := &channelmodel.Submessage{
		Type: "tool", Content: content,
		Data: jsontext.Value(`{"output":"` + strings.Repeat(`\n`, 32) + `"}`),
	}
	before, err := json.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != limit+1 {
		t.Fatalf("fixture bytes=%d, want %d", len(before), limit+1)
	}
	truncated, err := SanitizeSubmessage(sub)
	if err != nil {
		t.Fatal(err)
	}
	fields := decodeFields(t, sub.Data)
	var prefix string
	if err := json.Unmarshal(fields["output"], &prefix); err != nil {
		t.Fatal(err)
	}
	if prefix == "" || len(prefix) >= len(output) || !strings.HasPrefix(output, prefix) || sub.Content != content {
		t.Fatalf("escaped output lost its usable prefix or changed content: output bytes=%d content bytes=%d", len(prefix), len(sub.Content))
	}
	after, err := json.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) > limit || !truncated || !sub.Truncated || !isTrue(fields["outputTruncated"]) {
		t.Fatalf("escaped output budget/flags: bytes=%d truncated=%t/%t/%s", len(after), truncated, sub.Truncated, fields["outputTruncated"])
	}
}

func TestSanitizeSubmessageWithoutDataBudget(t *testing.T) {
	const limit = 960 << 10
	for _, test := range []struct {
		name string
		data jsontext.Value
	}{
		{"absent", nil},
		{"null", jsontext.Value("null")},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := repeatA(limit + 1)
			sub := &channelmodel.Submessage{Type: "text", Content: original, Data: test.data}
			truncated, err := SanitizeSubmessage(sub)
			if err != nil {
				t.Fatal(err)
			}
			if !truncated || !sub.Truncated || sub.Content == "" || len(sub.Content) >= len(original) || !strings.HasPrefix(original, sub.Content) {
				t.Fatalf("body without data was not clipped to a nonempty prefix: bytes=%d truncated=%t/%t", len(sub.Content), truncated, sub.Truncated)
			}
			if string(sub.Data) != string(test.data) || (sub.Data == nil) != (test.data == nil) {
				t.Fatalf("data presence/null changed: %s", sub.Data)
			}
			raw, err := json.Marshal(sub)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) > limit {
				t.Fatalf("body without data exceeds block budget: %d bytes", len(raw))
			}
		})
	}
}

func TestSanitizeSubmessageUnclippableExtension(t *testing.T) {
	const limit = 960 << 10
	for _, withFields := range []bool{false, true} {
		t.Run(fmt.Sprintf("clippable_fields_%t", withFields), func(t *testing.T) {
			for _, size := range []int{1, limit} {
				t.Run(fmt.Sprintf("vendor_bytes_%d", size), func(t *testing.T) {
					vendor := repeatA(size)
					data := `{"vendor":"` + vendor + `"}`
					sub := &channelmodel.Submessage{Type: "tool"}
					if withFields {
						data = `{"vendor":"` + vendor + `","output":"result","arguments":{"k":"v"}}`
						sub.Content = "body"
					}
					sub.Data = jsontext.Value(data)
					truncated, err := SanitizeSubmessage(sub)
					if size == limit {
						if !errors.Is(err, errors.ErrInvalidArgument) {
							t.Fatalf("unclippable extension error = %v, want InvalidArgument", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if truncated || sub.Truncated || string(decodeFields(t, sub.Data)["vendor"]) != `"a"` {
						t.Fatal("small extension must survive without truncation")
					}
				})
			}
		})
	}
}

func TestSanitizeSubmessageBlockBoundary(t *testing.T) {
	const limit = 960 << 10
	const envelope = `{"position":0,"type":"text","content":"","media":[],"mentions":[],"data":{"vendor":0}}`
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprintf("limit_plus_%d", extra), func(t *testing.T) {
			original := repeatA(limit + extra - len(envelope))
			sub := &channelmodel.Submessage{Type: "text", Content: original, Data: jsontext.Value(`{"vendor":0}`)}
			before, err := json.Marshal(sub)
			if err != nil {
				t.Fatal(err)
			}
			if len(before) != limit+extra {
				t.Fatalf("fixture bytes=%d, want %d", len(before), limit+extra)
			}
			truncated, err := SanitizeSubmessage(sub)
			if err != nil {
				t.Fatal(err)
			}
			after, err := json.Marshal(sub)
			if err != nil {
				t.Fatal(err)
			}
			if extra == 0 {
				if truncated || sub.Truncated || string(after) != string(before) {
					t.Fatal("exact block budget must preserve the whole message without a truncation marker")
				}
				return
			}
			if !truncated || !sub.Truncated || len(after) > limit || sub.Content == "" || len(sub.Content) >= len(original) || !strings.HasPrefix(original, sub.Content) {
				t.Fatalf("over-budget block not clipped: bytes=%d truncated=%t/%t", len(after), truncated, sub.Truncated)
			}
			if string(sub.Data) != `{"vendor":0}` {
				t.Fatalf("data changed: %s", sub.Data)
			}
		})
	}
}

func TestSanitizeIdempotence(t *testing.T) {
	t.Run("submessage", func(t *testing.T) {
		for _, test := range []struct {
			name  string
			input channelmodel.Submessage
			want  channelmodel.Submessage
		}{
			{"NUL", channelmodel.Submessage{Content: "a\x00b", Data: jsontext.Value(`{"output":"x\u0000y"}`), Payload: jsontext.Value(`{"vendor":0}`)}, channelmodel.Submessage{Content: "a�b", Data: jsontext.Value(`{"output":"x�y"}`), Payload: jsontext.Value(`{"vendor":0}`)}},
			{"already_truncated", channelmodel.Submessage{Content: "prefix", Data: jsontext.Value(`{"argumentsTruncated":true,"output":"prefix","outputTruncated":true}`), Payload: jsontext.Value(`{"vendor":null}`), Truncated: true}, channelmodel.Submessage{Content: "prefix", Data: jsontext.Value(`{"argumentsTruncated":true,"output":"prefix","outputTruncated":true}`), Payload: jsontext.Value(`{"vendor":null}`), Truncated: true}},
		} {
			t.Run(test.name, func(t *testing.T) {
				sub := test.input
				for pass := range 2 {
					if _, err := SanitizeSubmessage(&sub); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(sub, test.want) {
						t.Fatalf("pass %d changed normalized submessage: got %+v, want %+v", pass+1, sub, test.want)
					}
				}
			})
		}
	})
	t.Run("message", func(t *testing.T) {
		message := channelmodel.Message{Content: "prefix", Payload: jsontext.Value(`{"truncated":true,"unknown":false,"vendor":7}`)}
		want := channelmodel.Message{Content: "prefix", Payload: jsontext.Value(`{"truncated":true,"unknown":false,"vendor":7}`)}
		for pass := range 2 {
			if _, err := SanitizeMessage(&message); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(message, want) {
				t.Fatalf("pass %d changed normalized message: got %+v, want %+v", pass+1, message, want)
			}
		}
	})
}

// Prefix concatenation must preserve JSON escapes and whole UTF-8 characters.
func TestJSONStringPrefixBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text  string
		limit int
		want  string
	}{
		{"a\n\"\\bc", 3, `"a"`},
		{"a\n\"\\bc", 4, `"a"`},
		{"a\n\"\\bc", 5, `"a\n"`},
		{"a\n\"\\bc", 7, `"a\n\""`},
		{"a\n\"\\bc", 9, `"a\n\"\\"`},
		{"a\n\"\\bc", 10, `"a\n\"\\b"`},
		{"a\n\"\\bc", 11, `"a\n\"\\bc"`},
		{"界界", 4, `""`},
		{"界界", 5, `"界"`},
		{"界界", 7, `"界"`},
		{"界界", 8, `"界界"`},
	} {
		if got := string(fitJSONString(tc.text, tc.limit)); got != tc.want {
			t.Errorf("prefix of %q at %d bytes = %s, want %s", tc.text, tc.limit, got, tc.want)
		}
	}
}
