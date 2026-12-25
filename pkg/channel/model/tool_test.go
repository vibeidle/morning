package model

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestCompileTool(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, schema string
		timeout      int
		valid        bool
	}{
		{"group.rename", `{"type":"object"}`, 0, true},
		{"a_b.c2", `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"x":{"$ref":"#/$defs/value"}},"$defs":{"value":{"type":"string"}}}`, 1, true},
		{"Upper.case", `{"type":"object"}`, 0, false},
		{"has-hyphen", `{"type":"object"}`, 0, false},
		{"double..dot", `{"type":"object"}`, 0, false},
		{"bad.timeout", `{"type":"object"}`, -1, false},
		{"bad.schema", `{"type":"array"}`, 0, false},
		{"missing.schema", ``, 0, false},
		{"old.draft", `{"$schema":"http://json-schema.org/draft-07/schema#","type":"object"}`, 0, false},
		{"external.ref", `{"type":"object","properties":{"x":{"$ref":"https://example.com/schema"}}}`, 0, false},
		{"duplicate.schema", `{"type":"object","type":"array"}`, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := CompileTool(ToolSpec{Name: test.name, InputSchema: []byte(test.schema), TimeoutSeconds: test.timeout})
			if (err == nil) != test.valid {
				t.Fatal(err)
			}
		})
	}
	for _, name := range []string{ToolChannelInfo, ToolContactGet, ToolGroupGet, ToolSessionList, ToolSessionGet, ToolSessionCreate, ToolSessionCancel, ToolMessageList, ToolMessageEstimate, ToolMessageSearch, ToolMessageGet, ToolMessageSend, ToolSubmessageList, ToolSubsessionGet, ToolSyncPull, ToolFileResolve} {
		spec, schema, err := CompileTool(ToolSpec{Name: name, TimeoutSeconds: 120})
		if err != nil || schema == nil || spec.Name != name || spec.TimeoutSeconds != 120 {
			t.Fatal(name, err)
		}
		if spec.Stream != (name == ToolMessageSend || name == ToolSyncPull) {
			t.Fatal("standard stream metadata", name)
		}
		if spec.ReadOnly == (name == ToolMessageSend || name == ToolSessionCreate || name == ToolSessionCancel) {
			t.Fatal("standard readOnly metadata", name)
		}
	}
	if _, ok := StandardTool("ui.manifest"); ok {
		t.Fatal("ui.manifest must not be a standard tool after hard-cut to resources")
	}
}

func TestSessionListFilterDeclaration(t *testing.T) {
	t.Parallel()
	spec, schema, err := CompileTool(ToolSpec{Name: ToolSessionList})
	if err != nil {
		t.Fatal(err)
	}
	for _, arguments := range []string{`{}`, `{"filter":{}}`, `{"filter":{ }}`} {
		if err := validateToolArguments(t, schema, arguments); err != nil {
			t.Fatalf("default filter rejected %s: %v", arguments, err)
		}
	}
	for _, arguments := range []string{`{"filter":{"agent":"codex"}}`, `{"filter":[]}`, `{"filter":null}`} {
		if err := validateToolArguments(t, schema, arguments); err == nil {
			t.Fatalf("default filter accepted %s", arguments)
		}
	}
	if !strings.Contains(string(spec.InputSchema), `"maxProperties":0`) {
		t.Fatal("default filter schema", string(spec.InputSchema))
	}
}

func TestSessionListFilterDeclarationMerge(t *testing.T) {
	t.Parallel()
	declared := `{"type":"object","properties":{"limit":{"type":"integer","maximum":10},"filter":{"type":"object","properties":{"agent":{"enum":["claude","codex"]}},"additionalProperties":false}},"required":["filter"]}`
	spec, schema, err := CompileTool(ToolSpec{Name: ToolSessionList, Title: "Custom", ReadOnly: false, InputSchema: jsontext.Value(declared), TimeoutSeconds: 30})
	if err != nil || spec.Title != ToolSessionList || !spec.ReadOnly || spec.TimeoutSeconds != 30 {
		t.Fatalf("standard metadata not preserved: %+v %v", spec, err)
	}
	for _, arguments := range []string{`{"filter":{}}`, `{"filter":{"agent":"codex"}}`, `{"limit":50}`} {
		if err := validateToolArguments(t, schema, arguments); err != nil {
			t.Fatalf("specialized filter rejected %s: %v", arguments, err)
		}
	}
	for _, arguments := range []string{`{"filter":{"agent":"unknown"}}`, `{"filter":[]}`, `{"filter":{"extra":true}}`} {
		if err := validateToolArguments(t, schema, arguments); err == nil {
			t.Fatalf("specialized filter accepted %s", arguments)
		}
	}
	if strings.Contains(string(spec.InputSchema), `"maximum":10`) {
		t.Fatal("source changed the fixed limit maximum")
	}
}

func TestSessionListFilterDeclarationRejected(t *testing.T) {
	t.Parallel()
	for name, filter := range map[string]string{
		"ref":             `{"type":"object","properties":{"x":{"$ref":"#/$defs/x"}},"$defs":{"x":{"type":"string"}}}`,
		"deep-defs":       `{"type":"object","properties":{"a":{"type":"object","$defs":{"s":{"type":"string"}}}}}`,
		"dynamic-ref":     `{"type":"object","properties":{"x":{"$dynamicRef":"#meta"}}}`,
		"required":        `{"type":"object","required":["agent"]}`,
		"min-properties":  `{"type":"object","minProperties":1}`,
		"all-of-required": `{"type":"object","allOf":[{"required":["agent"]}]}`,
		"not-empty":       `{"type":"object","not":{"maxProperties":0}}`,
		"boolean-schema":  `false`,
		"uncompilable":    `{"type":"object","properties":{"x":{"type":"bogus"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			schema := `{"type":"object","properties":{"filter":` + filter + `}}`
			_, _, err := CompileTool(ToolSpec{Name: ToolSessionList, InputSchema: jsontext.Value(schema)})
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("accepted filter declaration: %v", err)
			}
		})
	}
}

func validateToolArguments(t *testing.T, schema *jsonschema.Schema, raw string) error {
	t.Helper()
	var value any
	if err := json.Unmarshal(jsontext.Value(raw), &value); err != nil {
		t.Fatal(err)
	}
	return schema.Validate(value)
}

func TestMessageListDeclarationRejectsKeyword(t *testing.T) {
	t.Parallel()
	spec, schema, err := CompileTool(ToolSpec{Name: ToolMessageList, InputSchema: jsontext.Value(`{"type":"object","properties":{"keyword":{"type":"string"}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := validateToolArguments(t, schema, `{"sessionID":"s","type":"text","senderID":"alice"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(spec.InputSchema), `"keyword"`) {
		t.Fatalf("message.list advertises keyword: %s", spec.InputSchema)
	}
	if err := validateToolArguments(t, schema, `{"sessionID":"s","keyword":"needle"}`); err == nil {
		t.Fatal("message.list accepted keyword")
	}
}

func TestMessageSearchDeclaration(t *testing.T) {
	t.Parallel()
	spec, ok := StandardTool("message.search")
	if !ok {
		t.Fatal("message.search is not registered as a standard tool")
	}
	if !spec.ReadOnly || spec.Stream || spec.Name != "message.search" {
		t.Fatalf("unexpected metadata: %+v", spec)
	}
	compiled, schema, err := CompileTool(ToolSpec{
		Name:        "message.search",
		ReadOnly:    false,
		Stream:      true,
		InputSchema: jsontext.Value(`{"type":"object","properties":{"custom":{"type":"string"}}}`),
	})
	if err != nil || !compiled.ReadOnly || compiled.Stream {
		t.Fatalf("compile standard message.search: %+v %v", compiled, err)
	}
	for _, valid := range []string{
		`{"keyword":"hello"}`,
		`{"keyword":"hello","sessionID":"s1","subsessionID":"sub1","senderID":"u1","start":"2026-01-01T00:00:00Z","end":"2026-01-02T00:00:00Z","type":"text","after":"c1","limit":50}`,
		`{"keyword":"hello","before":"END","limit":500}`,
	} {
		if err := validateToolArguments(t, schema, valid); err != nil {
			t.Fatalf("valid message.search args rejected %s: %v", valid, err)
		}
	}
	for _, invalid := range []string{
		`{}`,
		`{"keyword":""}`,
		`{"keyword":"` + strings.Repeat("a", 4097) + `"}`,
		`{"keyword":"ok","sessionID":""}`,
		`{"keyword":"ok","subsessionID":""}`,
		`{"keyword":"ok","senderID":""}`,
		`{"keyword":"ok","start":""}`,
		`{"keyword":"ok","end":""}`,
		`{"keyword":"ok","type":""}`,
		`{"keyword":"ok","after":""}`,
		`{"keyword":"ok","before":""}`,
		`{"keyword":"ok","limit":0}`,
		`{"keyword":"ok","limit":501}`,
		`{"keyword":"ok","extra":"nope"}`,
	} {
		if err := validateToolArguments(t, schema, invalid); err == nil {
			t.Fatalf("invalid message.search args accepted: %s", invalid)
		}
	}
}
