package plugin

import (
	"bytes"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

//go:embed workspace-target.schema.json
var workspaceTargetSchema string

var standardTarget = sync.OnceValues(func() (any, error) { return jsonschema.UnmarshalJSON(strings.NewReader(workspaceTargetSchema)) })

func workspaceTool(t model.PluginTool) (model.PluginTool, error) {
	var err error
	t.InputSchema, _, err = workspaceInputSchema(t)
	t.OutputSchema = slices.Clone(t.OutputSchema)
	t.Parameters = maps.Clone(t.Parameters)
	return t, err
}

func workspaceInputSchema(t model.PluginTool) (schema jsontext.Value, patternProperties map[string]any, err error) {
	if len(t.Parameters) == 0 {
		return slices.Clone(t.InputSchema), nil, nil
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(t.InputSchema))
	if err != nil {
		return nil, nil, errors.ErrInvalidArgument.Wrap(err, "inputSchema: invalid tool input schema")
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return nil, nil, errors.ErrInvalidArgument.New("inputSchema: workspace parameters require a plain object schema")
	}
	for _, keyword := range []string{"$ref", "$dynamicRef", "$recursiveRef"} {
		if _, exists := root[keyword]; exists {
			return nil, nil, errors.ErrInvalidArgument.New("inputSchema/" + keyword + ": workspace parameters require a plain object schema, not a root reference")
		}
	}
	props, ok := root["properties"].(map[string]any)
	if !ok {
		if _, exists := root["properties"]; exists {
			return nil, nil, errors.ErrInvalidArgument.New("inputSchema/properties: expected an object")
		}
		props = map[string]any{}
		root["properties"] = props
	}
	standard, err := standardTarget()
	if err != nil {
		return nil, nil, err
	}
	var mismatch error
	for name := range t.Parameters {
		if member, exists := props[name]; exists && !reflect.DeepEqual(member, standard) && mismatch == nil {
			mismatch = workspaceMemberError(jsontext.Pointer("/properties").AppendToken(name), name)
		}
		props[name] = jsontext.Value(workspaceTargetSchema)
	}
	schema, err = json.Marshal(root, json.Deterministic(true))
	if err != nil {
		return nil, nil, err
	}
	patternProperties, _ = root["patternProperties"].(map[string]any)
	return schema, patternProperties, mismatch
}

func workspaceMemberError(at jsontext.Pointer, name string) error {
	return errors.ErrInvalidArgument.New("inputSchema" + string(at) + ": omit the workspace parameter " + name + " or use the exact host workspace target schema")
}

func declarationInput(t model.PluginTool) (*jsonschema.Schema, error) {
	raw, patterns, memberErr := workspaceInputSchema(t)
	if raw == nil && memberErr != nil {
		return nil, memberErr
	}
	input, err := agenttool.CompileSchema(raw)
	if err != nil {
		if memberErr != nil {
			return nil, memberErr
		}
		return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid tool input schema")
	}
	for name := range t.Parameters {
		if name == "" {
			return nil, errors.ErrInvalidArgument.New("parameters: workspace parameter name cannot be empty")
		}
		if err := validateHostMember(input, "inputSchema", name); err != nil {
			return nil, err
		}
		for pattern := range input.PatternProperties {
			if !pattern.MatchString(name) {
				continue
			}
			standard, err := standardTarget()
			if err != nil {
				return nil, err
			}
			if !reflect.DeepEqual(patterns[pattern.String()], standard) {
				return nil, workspaceMemberError(jsontext.Pointer("/patternProperties").AppendToken(pattern.String()), name)
			}
		}
	}
	return input, memberErr
}
