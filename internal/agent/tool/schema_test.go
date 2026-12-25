package tool

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
)

func TestSchemaDiagnosticIdentifiesRepairWithoutValues(t *testing.T) {
	t.Parallel()
	schema, err := CompileSchema(jsontext.Value(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","properties":{"id":{"enum":[""]}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	err = ValidateJSON(schema, jsontext.Value(`{"items":[{"id":"private-invented-id"}]}`))
	if err == nil || !strings.Contains(err.Error(), "/items/0/id") || !strings.Contains(err.Error(), "enum") || strings.Contains(err.Error(), "private-invented-id") {
		t.Fatal("missing safe actionable diagnostic", err)
	}
}

func TestReferencedSchemaDiagnostic(t *testing.T) {
	t.Parallel()
	schema, err := CompileSchema(jsontext.Value(`{"$defs":{"row":{"type":"object","properties":{"facts":{}},"additionalProperties":false}},"properties":{"a/b~":{"type":"array","items":{"$ref":"#/$defs/row"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	err = ValidateJSON(schema, jsontext.Value(`{"a/b~":[{"expertise":"private-value"}]}`))
	if err == nil || !strings.Contains(err.Error(), "/a~1b~0/0 (additionalProperties: unexpected expertise; allowed: facts)") || strings.Contains(err.Error(), "private-value") {
		t.Fatal(err)
	}
}

func TestInvalidJSONDiagnosticGivesOffsetWithoutSource(t *testing.T) {
	t.Parallel()
	schema, err := CompileSchema(jsontext.Value(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	err = ValidateJSON(schema, jsontext.Value("{\"note\":\"private\nvalue\"}"))
	if err == nil || !strings.Contains(err.Error(), "at byte") || strings.Contains(err.Error(), "private") {
		t.Fatal("missing safe syntax position", err)
	}
}

func TestTrailingJSONDiagnosticLocatesPrematureClosing(t *testing.T) {
	t.Parallel()
	schema, err := CompileSchema(jsontext.Value(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{`{"history":{"topics":[]}},"issues":[{"title":"private"}]}`, `{} {"private":true}`, `{"history":`} {
		err := ValidateJSON(schema, jsontext.Value(input))
		if err == nil || !strings.Contains(err.Error(), "at byte") || !strings.Contains(err.Error(), "one complete value") || strings.Contains(err.Error(), "private") {
			t.Fatal("unusable or leaking correction diagnostic", err)
		}
	}
}

func TestSchemaDiagnosticNamesMissingFieldsAndArrayShape(t *testing.T) {
	t.Parallel()
	schema, err := CompileSchema(jsontext.Value(`{"type":"object","required":["segments"],"properties":{"segments":{"type":"array","minItems":1,"items":{"type":"array"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ input, want string }{
		{`{}`, "missing segments"},
		{`{"segments":[]}`, "expected at least 1 items"},
		{`{"segments":[{"secret":"private"}]}`, "/segments/0 (type: expected array)"},
	} {
		err := ValidateJSON(schema, jsontext.Value(tc.input))
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
			t.Fatalf("unusable structural feedback for %s: %v", tc.input, err)
		}
	}
}

func TestSchemaDiagnosticNamesExtraFieldsWithoutValues(t *testing.T) {
	t.Parallel()
	schema, err := CompileSchema(jsontext.Value(`{"type":"object","properties":{"issue":{"type":"object","properties":{"title":{"type":"string"}},"additionalProperties":false}},"additionalProperties":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSON(schema, jsontext.Value(`{"issue":{"title":"Kept"}}`)); err != nil {
		t.Fatal(err)
	}
	err = ValidateJSON(schema, jsontext.Value(`{"issue":{"title":"Kept","confidence":0.9,"status":"private-status"}}`))
	if err == nil || !strings.Contains(err.Error(), "/issue") || !strings.Contains(err.Error(), "unexpected confidence, status") || strings.Contains(err.Error(), "private-status") {
		t.Fatal("extra fields cannot be located safely", err)
	}
	err = ValidateJSON(schema, jsontext.Value(`{"extra":"private-root"}`))
	if err == nil || !strings.Contains(err.Error(), "at / (additionalProperties:") || strings.Contains(err.Error(), "  ") || strings.Contains(err.Error(), "private-root") {
		t.Fatalf("root extra field diagnostic malformed: %v", err)
	}
}

func TestSchemaAssertsDateTimeFormats(t *testing.T) {
	t.Parallel()
	schema, err := CompileSchema(jsontext.Value(`{"type":"object","properties":{"start":{"type":"string","format":"date-time"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{`"2026-10-10T09:37:15Z"`, `"2026-10-10T09:37:15.123456789+08:00"`, `"2026-10-10T09:37:15-05:00"`} {
		if err := ValidateJSON(schema, jsontext.Value(`{"start":`+value+`}`)); err != nil {
			t.Fatal("valid timestamp rejected", err)
		}
	}
	for _, value := range []string{`"2026-10-10T09:37:15"`, `"2026-02-30T09:37:15Z"`, `"private-value"`} {
		err := ValidateJSON(schema, jsontext.Value(`{"start":`+value+`}`))
		if err == nil || !strings.Contains(err.Error(), "/start") || !strings.Contains(err.Error(), "RFC3339") || !strings.Contains(err.Error(), "timezone") || strings.Contains(err.Error(), value[1:len(value)-1]) {
			t.Fatal("date-time validation lacks safe repair guidance", err)
		}
	}
}
