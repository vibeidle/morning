package main

import (
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
)

// TestNullableSchema verifies that enum constraints allow null and ordinary properties and references preserve their meaning.
func TestNullableSchema(t *testing.T) {
	t.Parallel()
	var doc any
	if err := json.Unmarshal([]byte(`{"properties":{"role":{"type":"string","enum":["user","admin"],"x-nullable":true},"config":{"$ref":"#/components/schemas/Config","x-nullable":true},"key":{"type":"string"},"content":{"type":"object","x-json-value":true,"description":"Any JSON value"}}}`), &doc); err != nil {
		t.Fatal(err)
	}
	normalize(doc)
	raw, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"properties":{"config":{"anyOf":[{"$ref":"#/components/schemas/Config"},{"type":"null"}]},"content":{"description":"Any JSON value"},"key":{"type":"string"},"role":{"anyOf":[{"enum":["user","admin"],"type":"string"},{"type":"null"}]}}}`
	if string(raw) != want {
		t.Fatalf("nullable schema: %s", raw)
	}
}

func TestMarkedObjectAndUnion(t *testing.T) {
	t.Parallel()
	var schema any
	input := `{"type":"object","properties":{"scalar":{"type":"string","x-one-of":true},"object":{"type":"object","x-one-of":true,"properties":{"key":{"type":"object","additionalProperties":{},"x-closed-parent":true,"x-exclusive":true},"id":{"type":"string","x-exclusive":true}}}}}`
	if err := json.Unmarshal([]byte(input), &schema); err != nil {
		t.Fatal(err)
	}
	normalize(schema)
	raw, err := json.Marshal(schema, json.Deterministic(true))
	want := `{"oneOf":[{"additionalProperties":false,"oneOf":[{"required":["id"]},{"required":["key"]}],"properties":{"id":{"type":"string"},"key":{"additionalProperties":{},"type":"object"}},"type":"object"},{"type":"string"}]}`
	if err != nil || string(raw) != want {
		t.Fatalf("union with closed object and open dictionary: %s, %v", raw, err)
	}
}

func TestRawUnionReference(t *testing.T) {
	property := map[string]any{"type": "object", "description": "Filter", "x-schema-ref": "#/components/schemas/Filter"}
	normalize(property)
	if len(property) != 2 || property["$ref"] != "#/components/schemas/Filter" || property["description"] != "Filter" {
		t.Fatal(property)
	}
}

func TestOpenObjectGetsAdditionalPropertiesTrue(t *testing.T) {
	t.Parallel()
	var doc any
	input := `{"type":"object","properties":{"open":{"type":"object","description":"Free object"},"nullableOpen":{"type":"object","x-nullable":true},"closed":{"type":"object","additionalProperties":false},"typed":{"type":"object","properties":{"id":{"type":"string"}}},"anyValue":{"type":"object","x-json-value":true}}}`
	if err := json.Unmarshal([]byte(input), &doc); err != nil {
		t.Fatal(err)
	}
	normalize(doc)
	raw, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"properties":{"anyValue":{},"closed":{"additionalProperties":false,"type":"object"},"nullableOpen":{"anyOf":[{"additionalProperties":true,"type":"object"},{"type":"null"}]},"open":{"additionalProperties":true,"description":"Free object","type":"object"},"typed":{"properties":{"id":{"type":"string"}},"type":"object"}},"type":"object"}`
	if string(raw) != want {
		t.Fatalf("open object normalization:\ngot:  %s\nwant: %s", raw, want)
	}
}

func TestChannelTaskContractGeneration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	application := filepath.Join(dir, "application.json")
	channel := filepath.Join(dir, "channel.json")
	source := `{"paths":{"/api/channel/tasks":{"post":{"requestBody":{"$ref":"#/components/schemas/Tasks"},"security":[{"BearerAuth":[]}]}}},"components":{"securitySchemes":{"BearerAuth":{"type":"http","scheme":"bearer"}},"schemas":{"Tasks":{"type":"object","properties":{"items":{"type":"array","items":{"$ref":"#/components/schemas/Task"}}}},"Task":{"type":"object","properties":{"state":{"enum":["pending","running"]}}}}}}`
	target := `{"paths":{"/tools":{"get":{"summary":"Existing"}}},"components":{"schemas":{"Message":{"type":"object"}}}}`
	for path, value := range map[string]string{application: source, channel: target} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := channelTasks(application, channel); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(channel)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["paths"].(map[string]any)["/tools"].(map[string]any)["get"].(map[string]any)["summary"] != "Existing" {
		t.Fatal("existing downstream operation changed")
	}
	schemas := got["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"Message", "Tasks", "Task", "MessageListArguments"} {
		if schemas[name] == nil {
			t.Fatalf("missing referenced schema %s", name)
		}
	}
	arguments := schemas["MessageListArguments"].(map[string]any)
	properties := arguments["properties"].(map[string]any)
	if properties["keyword"] != nil || properties["sessionID"] == nil || arguments["additionalProperties"] != false {
		t.Fatalf("message.list contract: %v", arguments)
	}
	for _, key := range []string{"after", "before"} {
		if properties[key].(map[string]any)["maxLength"] != float64(4096) {
			t.Errorf("%s cursor contract: %v; want maxLength=4096", key, properties[key])
		}
	}
	limit := properties["limit"].(map[string]any)
	for key, want := range map[string]float64{"minimum": 1, "maximum": 500, "default": 100} {
		if limit[key] != want {
			t.Errorf("limit %s: %v; want %v", key, limit[key], want)
		}
	}
	if got["components"].(map[string]any)["securitySchemes"].(map[string]any)["BearerAuth"] == nil {
		t.Fatal("missing Channel authentication")
	}
	if err := channelTasks(application, channel); err != nil {
		t.Fatal(err)
	}
	repeated, err := os.ReadFile(channel)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, repeated) {
		t.Fatal("generation is not deterministic")
	}
}
