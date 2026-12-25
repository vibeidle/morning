// Package main implements swagger-nullable, converting DTO nullable markers and operation SSE markers to standard OpenAPI 3.1 schemas.
package main

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"slices"
)

// main handles only temporary generator output, without scanning models or changing runtime protocols.
func main() {
	if len(os.Args) != 2 && len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "Usage: swagger-nullable <openapi.json> [channel-openapi.json]")
		os.Exit(1)
	}
	if err := update(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) == 3 {
		if err := channelTasks(os.Args[1], os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

// update preserves generated document content, converting only explicitly marked nullable properties and SSE responses.
func update(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	normalize(doc)
	streamResponses(doc)
	data, err = json.Marshal(doc, json.Deterministic(true), jsontext.WithIndent("    "))
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// normalize uses anyOf to preserve enum, format, and reference constraints while additionally permitting null.
func normalize(value any) {
	switch value := value.(type) {
	case map[string]any:
		if ref, ok := value["x-schema-ref"].(string); ok {
			delete(value, "x-schema-ref")
			delete(value, "type")
			value["$ref"] = ref
		}
		properties, _ := value["properties"].(map[string]any)
		var alternatives, required []any
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			property, _ := properties[name].(map[string]any)
			if property["x-closed-parent"] == true {
				delete(property, "x-closed-parent")
				value["additionalProperties"] = false
			}
			if property["x-one-of"] == true {
				delete(property, "x-one-of")
				alternatives = append(alternatives, property)
			}
			if property["x-exclusive"] == true {
				delete(property, "x-exclusive")
				required = append(required, map[string]any{"required": []string{name}})
			}
		}
		if len(alternatives) != 0 {
			delete(value, "type")
			delete(value, "properties")
			value["oneOf"] = alternatives
		} else if len(required) != 0 {
			value["oneOf"] = required
		}
		if value["x-json-value"] == true {
			delete(value, "x-json-value")
			delete(value, "type")
		}
		if value["type"] == "object" {
			_, hasProperties := value["properties"]
			_, hasAdditional := value["additionalProperties"]
			_, hasAllOf := value["allOf"]
			_, hasOneOf := value["oneOf"]
			_, hasAnyOf := value["anyOf"]
			if !hasProperties && !hasAdditional && !hasAllOf && !hasOneOf && !hasAnyOf {
				value["additionalProperties"] = true
			}
		}
		for _, child := range value {
			normalize(child)
		}
		if value["x-nullable"] != true {
			return
		}
		delete(value, "x-nullable")
		original := make(map[string]any, len(value))
		for key, item := range value {
			if key != "description" {
				original[key] = item
				delete(value, key)
			}
		}
		value["anyOf"] = []any{original, map[string]any{"type": "null"}}
	case []any:
		for _, child := range value {
			normalize(child)
		}
	}
}

// streamResponses expands explicit per-operation SSE annotations. Swag otherwise
// applies one response schema to every media type, including JSON error bodies.
func streamResponses(doc map[string]any) {
	paths, _ := doc["paths"].(map[string]any)
	for _, path := range paths {
		operations, _ := path.(map[string]any)
		for _, operation := range operations {
			op, _ := operation.(map[string]any)
			responses, _ := op["responses"].(map[string]any)
			ref, _ := responses["x-sse-schema"].(string)
			if ref == "" {
				continue
			}
			success := responses["200"].(map[string]any)
			content := success["content"].(map[string]any)
			// Swag merges duplicate success annotations into oneOf. Separate the
			// event schema from the ordinary JSON response.
			media := content["application/json"].(map[string]any)
			schema := media["schema"].(map[string]any)
			choices, _ := schema["oneOf"].([]any)
			kept := []any{}
			for _, choice := range choices {
				if choice.(map[string]any)["$ref"] != ref {
					kept = append(kept, choice)
				}
			}
			if len(kept) == 1 {
				media["schema"] = kept[0]
			}
			content["text/event-stream"] = map[string]any{"schema": map[string]any{"$ref": ref}}
			delete(responses, "x-sse-schema")
		}
	}
}
