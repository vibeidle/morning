package workspace

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type localLoader struct{}

func (localLoader) Load(string) (any, error) {
	return nil, fmt.Errorf("external schema resolution is not supported")
}

func localSchemaReferences(value any) bool {
	schema, ok := value.(map[string]any)
	if !ok {
		return true
	}
	for key, value := range schema {
		switch key {
		case "$id", "$dynamicRef":
			return false
		case "$ref":
			ref, ok := value.(string)
			if !ok || !strings.HasPrefix(ref, "#") {
				return false
			}
		case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas":
			children, _ := value.(map[string]any)
			for _, child := range children {
				if !localSchemaReferences(child) {
					return false
				}
			}
		case "allOf", "anyOf", "oneOf", "prefixItems":
			children, _ := value.([]any)
			for _, child := range children {
				if !localSchemaReferences(child) {
					return false
				}
			}
		case "additionalProperties", "unevaluatedProperties", "propertyNames", "items", "contains", "unevaluatedItems", "not", "if", "then", "else", "contentSchema":
			if !localSchemaReferences(value) {
				return false
			}
		}
	}
	return true
}

// CompileValueSchema compiles a Draft 2020-12 schema with morning reference formats and local-only refs.
func (s *Service) CompileValueSchema(raw jsontext.Value) (*jsonschema.Schema, error) {
	return CompileValueSchema(raw)
}

func CompileValueSchema(raw jsontext.Value) (*jsonschema.Schema, error) {
	syntax, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil || !raw.IsValid() {
		return nil, invalid("Invalid schema JSON")
	}
	if !localSchemaReferences(syntax) {
		return nil, invalid("Schema references must be document-local; nested resource IDs are unsupported")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	compiler.UseLoader(localLoader{})
	for _, format := range []string{"identity-ref", "session-ref", "message-ref", "file-ref", "row-ref"} {
		compiler.RegisterFormat(&jsonschema.Format{Name: format, Validate: func(value any) error {
			text, ok := value.(string)
			if !ok {
				return nil
			}
			_, err := parseReference(format, text)
			return err
		}})
	}
	if err := compiler.AddResource("https://morning.invalid/workspace", syntax); err != nil {
		return nil, invalid("Invalid schema resource")
	}
	schema, err := compiler.Compile("https://morning.invalid/workspace")
	if err != nil {
		return nil, invalid("Schema must compile as Draft 2020-12 with local references")
	}
	return schema, nil
}
