package model

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestSubmessageSanitizeReplacesNUL(t *testing.T) {
	t.Parallel()
	prepared := SubmessageData{Output: "a\x00b", Arguments: jsontext.Value(`{"path":"x\u0000y"}`)}
	if _, err := SanitizeSubmessageData(&prepared); err != nil {
		t.Fatal(err)
	}
	data, err := EncodeSubmessageData(prepared)
	if err != nil {
		t.Fatal(err)
	}
	row := Submessage{Type: SubmessageTypeTool, Status: MessageStatusSucceeded, Content: "c\x00d", Data: data}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(row.Content, 0) || !strings.Contains(row.Content, "\uFFFD") {
		t.Fatalf("content NUL not replaced: %q", row.Content)
	}
	var value SubmessageData
	if err := json.Unmarshal(row.Data.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(value.Output, "\x00") || strings.Contains(string(value.Arguments), `\u0000`) || !strings.Contains(string(value.Arguments), "\uFFFD") {
		t.Fatalf("data NUL not replaced: %q %s", value.Output, value.Arguments)
	}
	if _, err := sqltype.ParseJSON(row.Data.Bytes()); err != nil {
		t.Fatal("sanitized data is not storable", err)
	}
}

func TestSubmessageSanitizeEscapedArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		text   string
		object bool
	}{
		{"object", strings.Repeat("<", 43689), true},
		{"string", strings.Repeat("<>&\u2028\u2029", 8739), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arguments, err := json.Marshal(tc.text)
			if err != nil {
				t.Fatal(err)
			}
			if tc.object {
				arguments = append(append([]byte(`{"html":`), arguments...), '}')
			}
			data := SubmessageData{Arguments: arguments}
			truncated, err := SanitizeSubmessageData(&data)
			if err != nil {
				t.Fatal(err)
			}
			if truncated {
				t.Fatal("below-budget arguments were truncated during preparation")
			}
			row := Submessage{Type: SubmessageTypeTool, Status: MessageStatusSucceeded}
			row.Data, err = EncodeSubmessageData(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := row.Sanitize(); err != nil {
				t.Fatal(err)
			}
			got, err := row.DecodeSubmessageData()
			if err != nil {
				t.Fatal(err)
			}
			if row.Truncated || got.ArgumentsTruncated || got.OutputTruncated || got.Arguments.Kind() != jsontext.Value(arguments).Kind() {
				t.Fatalf("below-budget arguments changed shape or received a truncation flag: kind=%c block=%t arguments=%t output=%t", got.Arguments.Kind(), row.Truncated, got.ArgumentsTruncated, got.OutputTruncated)
			}
			var text string
			if tc.object {
				var fields map[string]string
				if err := json.Unmarshal(got.Arguments, &fields); err != nil {
					t.Fatal(err)
				}
				text = fields["html"]
			} else if err := json.Unmarshal(got.Arguments, &text); err != nil {
				t.Fatal(err)
			}
			if text != tc.text {
				t.Fatal("escaped argument value changed")
			}
		})
	}
}

func TestSubmessageSanitizeTruncatesFields(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("界", MaxSubmessageFieldBytes/3+1)
	dense := `"` + strings.Repeat(`\"\\`+"\\n", MaxSubmessageFieldBytes/6+1) + `"`
	data, err := EncodeSubmessageData(SubmessageData{Output: large, Arguments: jsontext.Value(dense)})
	if err != nil {
		t.Fatal(err)
	}
	row := Submessage{Type: SubmessageTypeTool, Status: MessageStatusSucceeded, Data: data}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	var value SubmessageData
	if err := json.Unmarshal(row.Data.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if len(value.Output) > MaxSubmessageFieldBytes || !value.OutputTruncated || !row.Truncated {
		t.Fatal("output was not truncated", len(value.Output), value.OutputTruncated)
	}
	if !value.ArgumentsTruncated || len(value.Arguments) > MaxSubmessageFieldBytes {
		t.Fatal("arguments were not truncated", len(value.Arguments), value.ArgumentsTruncated)
	}
	if row.Size() > MaxSubmessageBytes {
		t.Fatalf("block size %d exceeds budget", row.Size())
	}
}

func TestSubmessageSanitizeKeepsLargeIntegers(t *testing.T) {
	t.Parallel()
	arguments := jsontext.Value(`{"id":9007199254740993,"nanos":18446744073709551615}`)
	data, err := EncodeSubmessageData(SubmessageData{Arguments: arguments})
	if err != nil {
		t.Fatal(err)
	}
	row := Submessage{Type: SubmessageTypeTool, Status: MessageStatusSucceeded, Data: data}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	var value SubmessageData
	if err := json.Unmarshal(row.Data.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if string(value.Arguments) != string(arguments) {
		t.Fatalf("arguments changed without NUL: %s", value.Arguments)
	}
}

func TestSubmessageSanitizeFitsEscapedContent(t *testing.T) {
	t.Parallel()
	data, err := EncodeSubmessageData(SubmessageData{})
	if err != nil {
		t.Fatal(err)
	}
	row := Submessage{Type: SubmessageTypeText, Status: MessageStatusSucceeded, Content: strings.Repeat(`"\`+"\n", MaxSubmessageBytes/6+1), Data: data}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	if !row.Truncated || row.Content == "" || row.Size() > MaxSubmessageBytes {
		t.Fatalf("escaped content not fitted: truncated=%t size=%d", row.Truncated, row.Size())
	}
	if !strings.HasPrefix(strings.Repeat(`"\`+"\n", MaxSubmessageBytes/6+1), row.Content) {
		t.Fatal("escaped content lost its original prefix")
	}
	encoded, err := json.Marshal(map[string]any{"position": 0, "type": "text", "status": "succeeded", "content": row.Content, "truncated": true})
	if err != nil || len(encoded) > 960<<10 {
		t.Fatalf("encoded escaped block size=%d err=%v", len(encoded), err)
	}
}

func TestSubmessageSanitizeCutsOutputBeforeContent(t *testing.T) {
	t.Parallel()
	data, err := EncodeSubmessageData(SubmessageData{Output: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	row := Submessage{Type: SubmessageTypeText, Status: MessageStatusSucceeded, Content: strings.Repeat("文", MaxSubmessageBytes/3+1), Data: data}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	if !row.Truncated || row.Size() > MaxSubmessageBytes {
		t.Fatalf("content not fitted: truncated=%t size=%d", row.Truncated, row.Size())
	}
	if row.Content == "" {
		t.Fatal("content should keep a prefix")
	}
	value, err := row.DecodeSubmessageData()
	if err != nil || value.Output != "" || !value.OutputTruncated {
		t.Fatalf("output must be exhausted before content is cut: %+v err=%v", value, err)
	}
}

func TestSubmessageSanitizeFitsEscapedOutput(t *testing.T) {
	t.Parallel()
	const budget = 960 << 10
	output := strings.Repeat("\n", 32)
	content := strings.Repeat("x", budget+1-147)
	data, err := EncodeSubmessageData(SubmessageData{Output: output})
	if err != nil {
		t.Fatal(err)
	}
	row := Submessage{Type: SubmessageTypeTool, Status: MessageStatusSucceeded, Content: content, Data: data}
	encode := func() []byte {
		t.Helper()
		value := map[string]any{"position": 0, "type": "tool", "status": "succeeded", "content": row.Content, "data": jsontext.Value(row.Data.Bytes())}
		if row.Truncated {
			value["truncated"] = true
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if size := len(encode()); size != budget+1 {
		t.Fatalf("fixture encoded size = %d, want %d", size, budget+1)
	}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	value, err := row.DecodeSubmessageData()
	if err != nil {
		t.Fatal(err)
	}
	if value.Output == "" || value.Output == output || !strings.HasPrefix(output, value.Output) {
		t.Fatalf("escaped output must retain a shorter nonempty prefix: %q", value.Output)
	}
	if !row.Truncated || !value.OutputTruncated || row.Content != content {
		t.Fatal("output clipping must mark truncation and preserve content")
	}
	if size := len(encode()); size > budget {
		t.Fatalf("encoded output block size = %d, budget = %d", size, budget)
	}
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
