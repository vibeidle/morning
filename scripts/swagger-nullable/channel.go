package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"slices"
	"strings"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// channelTasks copies the task report and its referenced schemas from the application
// contract and the message.list arguments from the SDK fixed declaration.
func channelTasks(applicationPath, channelPath string) error {
	data, err := os.ReadFile(applicationPath)
	if err != nil {
		return err
	}
	var application struct {
		Paths      map[string]jsontext.Value `json:"paths"`
		Components struct {
			Schemas         map[string]jsontext.Value `json:"schemas"`
			SecuritySchemes map[string]jsontext.Value `json:"securitySchemes"`
		} `json:"components"`
	}
	if err := json.Unmarshal(data, &application); err != nil {
		return err
	}
	operation := application.Paths["/api/channel/tasks"]
	if operation == nil {
		return fmt.Errorf("missing generated Channel task operation")
	}
	spec, _, err := channelmodel.CompileTool(channelmodel.ToolSpec{Name: channelmodel.ToolMessageList})
	if err != nil {
		return err
	}
	var arguments map[string]any
	if err := json.Unmarshal(spec.InputSchema, &arguments); err != nil {
		return err
	}
	// Keep the published pagination metadata alongside the SDK's fixed argument list.
	properties := arguments["properties"].(map[string]any)
	for _, key := range []string{"after", "before"} {
		properties[key].(map[string]any)["maxLength"] = 4096
	}
	properties["limit"].(map[string]any)["default"] = 100
	messageList, err := json.Marshal(arguments, json.Deterministic(true))
	if err != nil {
		return err
	}
	definitions := map[string]jsontext.Value{"MessageListArguments": messageList}
	var copyRefs func(jsontext.Value) error
	copyRefs = func(raw jsontext.Value) error {
		var object map[string]jsontext.Value
		if raw.Kind() == '{' {
			if err := json.Unmarshal(raw, &object); err != nil {
				return err
			}
			if ref := object["$ref"]; ref != nil {
				var name string
				if err := json.Unmarshal(ref, &name); err != nil {
					return err
				}
				if name, ok := strings.CutPrefix(name, "#/components/schemas/"); ok && definitions[name] == nil {
					value := application.Components.Schemas[name]
					if value == nil {
						return fmt.Errorf("missing generated schema %s", name)
					}
					definitions[name] = value
					if err := copyRefs(value); err != nil {
						return err
					}
				}
			}
			for _, child := range object {
				if err := copyRefs(child); err != nil {
					return err
				}
			}
		} else if raw.Kind() == '[' {
			var values []jsontext.Value
			if err := json.Unmarshal(raw, &values); err != nil {
				return err
			}
			for _, value := range values {
				if err := copyRefs(value); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := copyRefs(operation); err != nil {
		return err
	}
	data, err = os.ReadFile(channelPath)
	if err != nil {
		return err
	}
	var channel map[string]jsontext.Value
	if err := json.Unmarshal(data, &channel); err != nil {
		return err
	}
	var components map[string]jsontext.Value
	if err := json.Unmarshal(channel["components"], &components); err != nil {
		return err
	}
	schemas, err := replaceMembers(components["schemas"], definitions)
	if err != nil {
		return err
	}
	security, err := replaceMembers(nil, map[string]jsontext.Value{"BearerAuth": application.Components.SecuritySchemes["BearerAuth"]})
	if err != nil {
		return err
	}
	updatedComponents, err := replaceMembers(channel["components"], map[string]jsontext.Value{"schemas": schemas, "securitySchemes": security})
	if err != nil {
		return err
	}
	paths, err := replaceMembers(channel["paths"], map[string]jsontext.Value{"/api/channel/tasks": operation})
	if err != nil {
		return err
	}
	output, err := replaceMembers(data, map[string]jsontext.Value{"paths": paths, "components": updatedComponents})
	if err != nil {
		return err
	}
	if err := output.Indent(jsontext.WithIndent("  ")); err != nil {
		return err
	}
	return os.WriteFile(channelPath, append(output, '\n'), 0644)
}

// replaceMembers retains existing member order, so generation changes only the owned contract.
func replaceMembers(raw jsontext.Value, changes map[string]jsontext.Value) (jsontext.Value, error) {
	if len(raw) == 0 {
		raw = jsontext.Value(`{}`)
	}
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.ReadToken()
	if err != nil {
		return nil, err
	}
	if token.Kind() != '{' {
		return nil, fmt.Errorf("expected OpenAPI object")
	}
	output := []byte{'{'}
	seen := map[string]bool{}
	appendMember := func(name string, value jsontext.Value) error {
		key, err := json.Marshal(name)
		if err != nil {
			return err
		}
		if value == nil {
			return fmt.Errorf("missing generated value for %s", name)
		}
		if len(output) > 1 {
			output = append(output, ',')
		}
		output = append(output, key...)
		output = append(output, ':')
		output = append(output, value...)
		return nil
	}
	for decoder.PeekKind() != '}' {
		key, err := decoder.ReadToken()
		if err != nil {
			return nil, err
		}
		name := key.String()
		value, err := decoder.ReadValue()
		if err != nil {
			return nil, err
		}
		seen[name] = true
		if replacement, ok := changes[name]; ok {
			value = replacement
		}
		if err := appendMember(name, value); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(changes))
	for name := range changes {
		if !seen[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if err := appendMember(name, changes[name]); err != nil {
			return nil, err
		}
	}
	return append(output, '}'), nil
}
