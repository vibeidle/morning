package plugin

import (
	"encoding/json/jsontext"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestChatSchemaHiddenDependencies(t *testing.T) {
	t.Parallel()
	for name, constraint := range map[string]string{
		"conditional":  `"if":{"required":["destination"]},"then":{"required":["subject"]},"else":false`,
		"reference":    `"$defs":{"both":{"required":["subject","destination"]}},"dependentSchemas":{"subject":{"$ref":"#/$defs/both"}}`,
		"trigger":      `"dependentSchemas":{"destination":{"required":["subject"]}}`,
		"negative":     `"not":{"not":{"required":["destination","subject"]}}`,
		"count":        `"minProperties":2,"maxProperties":2`,
		"alternatives": `"oneOf":[{"properties":{"destination":{"type":"object"}}},{"properties":{"destination":{"type":"number"}}}]`,
		"literal":      `"enum":[{"subject":"ok","destination":{}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			fn := model.PluginTool{Parameters: map[string]string{"destination": "outputDir"}, InputSchema: jsontext.Value(`{"type":"object","properties":{"subject":{"enum":["ok"]},"destination":{"type":"object"}},` + constraint + `}`)}
			original, err := agenttool.CompileSchema(fn.InputSchema)
			if err != nil || agenttool.ValidateJSON(original, jsontext.Value(`{"subject":"ok","destination":{}}`)) != nil {
				t.Fatalf("invalid original fixture: %v", err)
			}
			projected := chatInputSchema(fn, fn.OutputDirectories())
			schema, err := agenttool.CompileSchema(projected)
			if err != nil {
				t.Fatal(err)
			}
			if err := agenttool.ValidateJSON(schema, jsontext.Value(`{"subject":"ok"}`)); err != nil {
				t.Fatalf("legal call rejected: %s: %v", projected, err)
			}
			if err := agenttool.ValidateJSON(schema, jsontext.Value(`{"subject":"other"}`)); err == nil {
				t.Fatalf("visible constraint lost: %s", projected)
			}
		})
	}
}

func TestPlainChatSchemaUsesDeclaredDialect(t *testing.T) {
	t.Parallel()
	display := plainChatSchema(map[string]any{"$schema": "http://json-schema.org/draft-04/schema#"}, map[string]any{
		"subject": map[string]any{"type": "string"},
		"source":  map[string]any{"$ref": "#/properties/destination", "title": "Source"},
		"flag":    false,
	})
	want := `{"$schema":"http://json-schema.org/draft-04/schema#","properties":{"flag":{},"source":{"title":"Source"},"subject":{"type":"string"}},"type":"object"}`
	if string(display) != want {
		t.Fatalf("plain declaration: %s", display)
	}
}
