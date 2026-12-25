package model

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	sampleFieldBytes = MaxSubmessageFieldBytes
	sampleBlockBytes = MaxSubmessageBytes
)

func repeatA(n int) string { return strings.Repeat("a", n) }

func parseJSON(t *testing.T, raw string) sqltype.JSON {
	t.Helper()
	value, err := sqltype.ParseJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func dataFields(t *testing.T, row Submessage) map[string]jsontext.Value {
	t.Helper()
	fields := make(map[string]jsontext.Value)
	if row.Data.IsSQLNull() {
		return fields
	}
	if err := json.Unmarshal(row.Data.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestSubmessageSanitizeZ01(t *testing.T) {
	t.Parallel()
	row := Submessage{Type: SubmessageTypeTool, Content: "a\x00b", Data: parseJSON(t, `{"output":"xy"}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	if row.Content != "a\uFFFDb" {
		t.Fatalf("content = %q", row.Content)
	}
	data := SubmessageData{Output: "x\x00y", Arguments: jsontext.Value(`{"k":"z\u0000w"}`)}
	truncated, err := SanitizeSubmessageData(&data)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || strings.ContainsRune(data.Output, 0) || !strings.Contains(data.Output, "\uFFFD") {
		t.Fatalf("output = %q truncated=%t", data.Output, truncated)
	}
	if strings.Contains(string(data.Arguments), `\u0000`) || !strings.Contains(string(data.Arguments), "\uFFFD") {
		t.Fatalf("arguments = %s", data.Arguments)
	}
}

func TestSubmessageSanitizeZ02(t *testing.T) {
	t.Parallel()
	row := Submessage{Type: SubmessageTypeTool, Data: parseJSON(t, `{"extra":{"a":["v",{"k":"w"}]}}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields := dataFields(t, row)
	var extra map[string]any
	if err := json.Unmarshal(fields["extra"], &extra); err != nil {
		t.Fatal(err)
	}
	items, ok := extra["a"].([]any)
	if !ok || len(items) != 2 || items[0] != "v" {
		t.Fatalf("extension = %v", extra)
	}
	object, ok := items[1].(map[string]any)
	if !ok || object["k"] != "w" {
		t.Fatalf("nested object = %v", items[1])
	}
}

func TestSubmessageSanitizeZ03(t *testing.T) {
	t.Parallel()
	row := Submessage{Type: SubmessageTypeTool, Data: parseJSON(t, `{"output":"`+repeatA(sampleFieldBytes)+`"}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields := dataFields(t, row)
	if row.Truncated || fields["output"].Kind() != '"' || len(fields["output"]) != sampleFieldBytes+2 {
		t.Fatalf("exact field changed: truncated=%t len=%d", row.Truncated, len(fields["output"]))
	}
	if _, ok := fields[outputFlag]; ok {
		t.Fatal("exact field must not set outputTruncated")
	}

	row = Submessage{Type: SubmessageTypeTool, Data: parseJSON(t, `{"output":"`+repeatA(sampleFieldBytes+1)+`"}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields = dataFields(t, row)
	if !row.Truncated || !isTrueJSON(fields[outputFlag]) {
		t.Fatal("F+1 must truncate field and block")
	}
	var output string
	if err := json.Unmarshal(fields["output"], &output); err != nil || len(output) != sampleFieldBytes {
		t.Fatalf("output length = %d err=%v", len(output), err)
	}
}

func TestSubmessageSanitizeZ04(t *testing.T) {
	t.Parallel()
	row := Submessage{Type: SubmessageTypeTool, Data: parseJSON(t, `{"output":"`+repeatA(sampleFieldBytes-2)+`界"}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields := dataFields(t, row)
	var output string
	if err := json.Unmarshal(fields["output"], &output); err != nil {
		t.Fatal(err)
	}
	if output != repeatA(sampleFieldBytes-2) || !isTrueJSON(fields[outputFlag]) {
		t.Fatalf("UTF-8 cut length = %d", len(output))
	}

	row = Submessage{Type: SubmessageTypeTool, Data: parseJSON(t, `{"output":"`+repeatA(sampleFieldBytes-3)+`界"}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields = dataFields(t, row)
	var exact string
	if err := json.Unmarshal(fields["output"], &exact); err != nil {
		t.Fatal(err)
	}
	if row.Truncated || len(exact) != sampleFieldBytes || isTrueJSON(fields[outputFlag]) {
		t.Fatalf("exact UTF-8 output changed: truncated=%t len=%d", row.Truncated, len(exact))
	}
}

func TestSubmessageSanitizeZ05(t *testing.T) {
	t.Parallel()
	data := SubmessageData{Output: repeatA(sampleFieldBytes-1) + "\x00"}
	truncated, err := SanitizeSubmessageData(&data)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || !data.OutputTruncated || data.Output != repeatA(sampleFieldBytes-1) {
		t.Fatalf("output length=%d truncated=%t flag=%t", len(data.Output), truncated, data.OutputTruncated)
	}
}

func TestSubmessageSanitizeZ06(t *testing.T) {
	t.Parallel()
	exact := `{"x":"` + repeatA(sampleFieldBytes-8) + `"}`
	if len(exact) != sampleFieldBytes {
		t.Fatalf("fixture = %d", len(exact))
	}
	row := Submessage{Type: SubmessageTypeTool, Data: parseJSON(t, `{"arguments":`+exact+`}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields := dataFields(t, row)
	if len(fields["arguments"]) != sampleFieldBytes || isTrueJSON(fields[argumentsFlag]) {
		t.Fatalf("exact arguments changed: len=%d", len(fields["arguments"]))
	}

	larger := `{"x":"` + repeatA(sampleFieldBytes-7) + `"}`
	row = Submessage{Type: SubmessageTypeTool, Data: parseJSON(t, `{"arguments":`+larger+`}`)}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields = dataFields(t, row)
	if !row.Truncated || !isTrueJSON(fields[argumentsFlag]) {
		t.Fatal("oversized arguments must be marked")
	}
	if fields["arguments"].Kind() != '"' || len(fields["arguments"]) > sampleFieldBytes {
		t.Fatalf("arguments not converted: %s", fields["arguments"])
	}
	var text string
	if err := json.Unmarshal(fields["arguments"], &text); err != nil || text == "" {
		t.Fatalf("arguments text = %d err=%v", len(text), err)
	}
}

// TestSubmessageSanitizeZ08 expects 100 because sqltype.JSON normalizes 1.00e+2 on construction. Sanitize must still preserve large integers exactly.
func TestSubmessageSanitizeZ08(t *testing.T) {
	t.Parallel()
	row := Submessage{
		Type: SubmessageTypeTool,
		Data: parseJSON(t, `{"arguments":{"n":9007199254740993,"s":"a"},"big":18446744073709551615,"ratio":1.00e+2}`),
	}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields := dataFields(t, row)
	if string(fields["big"]) != "18446744073709551615" || string(fields["ratio"]) != "100" {
		t.Fatalf("numbers = %s %s", fields["big"], fields["ratio"])
	}
	if !strings.Contains(string(fields["arguments"]), "9007199254740993") {
		t.Fatalf("arguments = %s", fields["arguments"])
	}
}

func TestSubmessageSanitizeZ09(t *testing.T) {
	t.Parallel()
	row := Submessage{
		Type: SubmessageTypeTool,
		Data: parseJSON(t, `{"id":"x","vendor":{"enabled":false,"n":0,"items":[],"value":null},"newField":"keep"}`),
	}
	if err := row.Sanitize(); err != nil {
		t.Fatal(err)
	}
	fields := dataFields(t, row)
	var vendor map[string]any
	if err := json.Unmarshal(fields["vendor"], &vendor); err != nil {
		t.Fatal(err)
	}
	if vendor["enabled"] != false || vendor["n"] != float64(0) || vendor["value"] != nil {
		t.Fatalf("vendor = %v", vendor)
	}
	if items, ok := vendor["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("items = %v", vendor["items"])
	}
	if string(fields["newField"]) != `"keep"` || string(fields["id"]) != `"x"` {
		t.Fatalf("unknown fields lost: %v", fields)
	}
}

func TestSubmessageSanitizeZ10(t *testing.T) {
	t.Parallel()
	for _, raw := range []jsontext.Value{
		jsontext.Value(`{"extra":{"a\u0000":1,"a\uFFFD":2}}`),
		jsontext.Value(`{"extra":{"a\uFFFD":2,"a\u0000":1}}`),
	} {
		data := SubmessageData{Arguments: raw}
		if _, err := SanitizeSubmessageData(&data); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("collision = %v", err)
		}
	}
}

func TestSubmessageSanitizeZ11(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data sqltype.JSON
		null bool
	}{
		{name: "sql null", data: sqltype.JSON{}},
		{name: "json null", data: parseJSON(t, "null"), null: true},
	}
	for _, test := range cases {
		row := Submessage{Type: SubmessageTypeText, Content: repeatA(sampleBlockBytes + 1), Data: test.data}
		if err := row.Sanitize(); err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if !row.Truncated || len(row.Content) >= sampleBlockBytes+1 || row.Size() > sampleBlockBytes {
			t.Fatalf("%s: content not fitted: %d", test.name, len(row.Content))
		}
		if test.null && string(row.Data.Bytes()) != "null" {
			t.Fatalf("json null changed: %s", row.Data.Bytes())
		}
		if !test.null && !row.Data.IsSQLNull() {
			t.Fatalf("SQL NULL changed into JSON: %s", row.Data.Bytes())
		}
		body := map[string]any{"position": 0, "type": "text", "content": row.Content, "truncated": true}
		encoded, err := json.Marshal(body)
		if err != nil || len(encoded) > 960<<10 {
			t.Fatalf("%s: encoded block size=%d err=%v", test.name, len(encoded), err)
		}
	}
}

func TestSubmessageSanitizeZ12(t *testing.T) {
	t.Parallel()
	row := Submessage{Type: SubmessageTypeText, Data: parseJSON(t, `{"vendor":"`+repeatA(sampleBlockBytes)+`"}`)}
	if err := row.Sanitize(); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("unclippable block = %v", err)
	}
}

func TestSubmessageSanitizeZ13(t *testing.T) {
	t.Parallel()
	row := Submessage{
		Type:    SubmessageTypeTool,
		Content: "content",
		Data:    parseJSON(t, `{"vendor":"`+repeatA(sampleBlockBytes)+`","output":"output","arguments":{"k":"v"}}`),
	}
	if err := row.Sanitize(); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("clipped-but-oversized block = %v", err)
	}
}

func TestSubmessageSanitizeZ14(t *testing.T) {
	t.Parallel()
	baseSize := len(`{"position":0,"type":"text","content":""}`)
	exact := Submessage{Type: SubmessageTypeText, Content: repeatA(sampleBlockBytes - baseSize), Data: parseJSON(t, "{}")}
	if exact.Size() != sampleBlockBytes {
		t.Fatalf("exact fixture = %d, want %d", exact.Size(), sampleBlockBytes)
	}
	if err := exact.Sanitize(); err != nil {
		t.Fatal(err)
	}
	if exact.Truncated || exact.Size() != sampleBlockBytes {
		t.Fatalf("exact K changed: truncated=%t size=%d", exact.Truncated, exact.Size())
	}

	over := Submessage{Type: SubmessageTypeText, Content: repeatA(sampleBlockBytes + 1 - baseSize), Data: parseJSON(t, "{}")}
	if over.Size() != sampleBlockBytes+1 {
		t.Fatalf("K+1 fixture = %d, want %d", over.Size(), sampleBlockBytes+1)
	}
	if err := over.Sanitize(); err != nil {
		t.Fatal(err)
	}
	if !over.Truncated || over.Size() > sampleBlockBytes {
		t.Fatalf("K+1 not fitted: truncated=%t size=%d", over.Truncated, over.Size())
	}
	for _, row := range []Submessage{exact, over} {
		body := map[string]any{"position": 0, "type": "text", "content": row.Content}
		if row.Truncated {
			body["truncated"] = true
		}
		encoded, err := json.Marshal(body)
		if err != nil || len(encoded) != 960<<10 {
			t.Fatalf("encoded boundary block size=%d err=%v", len(encoded), err)
		}
	}
}

func TestSubmessageSanitizeZ17(t *testing.T) {
	t.Parallel()
	rows := []Submessage{
		{Type: SubmessageTypeTool, Content: "a\x00b", Data: parseJSON(t, `{"output":"xy","extra":{"n":0}}`)},
		{Type: SubmessageTypeTool, Data: parseJSON(t, `{"output":"`+repeatA(sampleFieldBytes+1)+`"}`)},
		{Type: SubmessageTypeText, Content: repeatA(sampleBlockBytes + 1)},
		{Type: SubmessageTypeTool, Data: parseJSON(t, `{"vendor":{"enabled":false,"n":0,"items":[],"value":null},"newField":"keep"}`)},
	}
	for index := range rows {
		if err := rows[index].Sanitize(); err != nil {
			t.Fatalf("row %d first: %v", index, err)
		}
		content, data, truncated, size := rows[index].Content, string(rows[index].Data.Bytes()), rows[index].Truncated, rows[index].Size()
		if err := rows[index].Sanitize(); err != nil {
			t.Fatalf("row %d second: %v", index, err)
		}
		if rows[index].Content != content || string(rows[index].Data.Bytes()) != data || rows[index].Truncated != truncated || rows[index].Size() != size {
			t.Fatalf("row %d is not idempotent", index)
		}
	}
}

func isTrueJSON(raw jsontext.Value) bool { return raw != nil && raw.Kind() == 't' }
