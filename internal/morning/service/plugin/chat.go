package plugin

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
)

func ChatDeclaration(selected agenttool.ResolvedTool) (agenttool.ResolvedTool, error) {
	if selected.DefinitionID != "plugin" {
		return selected, nil
	}
	snapshot, err := functionSnapshot(selected)
	if err != nil {
		return selected, err
	}
	return chatDeclaration(selected, snapshot.Tool), nil
}

func chatDeclaration(selected agenttool.ResolvedTool, function model.PluginTool) agenttool.ResolvedTool {
	if hidden := function.OutputDirectories(); len(hidden) > 0 {
		selected.DisplaySchema = chatInputSchema(function, hidden)
		selected.InputSchema = jsontext.Value(`{"type":"object"}`)
	}
	return selected
}

func chatInputSchema(function model.PluginTool, hidden []string) jsontext.Value {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(function.InputSchema))
	root, ok := doc.(map[string]any)
	if err != nil || !ok {
		return jsontext.Value(`{"type":"object"}`)
	}
	props, _ := root["properties"].(map[string]any)
	for _, name := range hidden {
		delete(props, name)
	}
	definitions := map[string]any{}
	for _, keyword := range []string{"$defs", "definitions"} {
		entries, _ := root[keyword].(map[string]any)
		for name, sub := range entries {
			if !strings.ContainsAny(name, "/~%") {
				definitions["#/"+keyword+"/"+name] = sub
			}
		}
		delete(root, keyword)
	}
	used := map[string]any{}
	keep := func(value any, atRoot bool) bool {
		refs := map[string]any{}
		if !independentSchema(value, hidden, atRoot, definitions, refs) {
			return false
		}
		maps.Copy(used, refs)
		return true
	}
	for name, sub := range props {
		if function.Parameters[name] == "" && !keep(sub, false) {
			props[name] = propertyLabels(sub)
		}
	}
	if required, ok := root["required"].([]any); ok {
		names := slices.DeleteFunc(required, func(item any) bool { name, _ := item.(string); return slices.Contains(hidden, name) })
		if len(names) == 0 {
			delete(root, "required")
		} else {
			root["required"] = names
		}
	}
	complete := true
	for _, key := range []string{"dependentRequired", "dependentSchemas", "dependencies"} {
		entries, _ := root[key].(map[string]any)
		for name, sub := range entries {
			if slices.Contains(hidden, name) || !keep(sub, true) {
				delete(entries, name)
				complete = false
			}
		}
	}
	conditional := map[string]any{}
	for _, key := range []string{"if", "then", "else"} {
		conditional[key] = root[key]
	}
	if !keep(conditional, true) {
		for key := range conditional {
			delete(root, key)
		}
		complete = false
	}
	for key, value := range root {
		switch key {
		case "properties", "required", "dependencies", "dependentRequired", "dependentSchemas", "if", "then", "else", "$schema", "$id", "id", "additionalProperties", "unevaluatedProperties":
			continue
		}
		if !keep(map[string]any{key: value}, true) {
			delete(root, key)
			if key == "patternProperties" {
				delete(root, "additionalProperties")
			}
			complete = false
		}
	}
	if !keep(root["additionalProperties"], false) {
		delete(root, "additionalProperties")
		complete = false
	}
	if !complete || !keep(root["unevaluatedProperties"], false) {
		delete(root, "unevaluatedProperties")
	}
	for ref, sub := range used {
		keyword, name, _ := strings.Cut(ref[2:], "/")
		entries, ok := root[keyword].(map[string]any)
		if !ok {
			entries = map[string]any{}
			root[keyword] = entries
		}
		entries[name] = sub
	}
	if raw := compiledDisplay(root); raw != nil {
		return raw
	}
	return plainChatSchema(root, props)
}

// independentSchema checks a whole candidate without changing it. Only simple local definition references are retained.
func independentSchema(value any, hidden []string, atRoot bool, definitions, refs map[string]any) bool {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if slices.Contains(hidden, key) {
				return false
			}
			switch key {
			case "patternProperties":
				entries, _ := child.(map[string]any)
				for pattern, sub := range entries {
					re, err := regexp.Compile(pattern)
					if err != nil || atRoot && slices.ContainsFunc(hidden, re.MatchString) || !independentSchema(sub, hidden, false, definitions, refs) {
						return false
					}
				}
				continue
			case "properties", "dependencies", "dependentSchemas", "dependentRequired":
				entries, _ := child.(map[string]any)
				for name, sub := range entries {
					if slices.Contains(hidden, name) || !independentSchema(sub, hidden, atRoot && key != "properties", definitions, refs) {
						return false
					}
				}
				continue
			case "$id", "id", "$dynamicRef", "$recursiveRef", "$defs", "definitions":
				return false
			case "$ref":
				ref, _ := child.(string)
				target, known := definitions[ref]
				if atRoot || !known {
					return false
				}
				if _, seen := refs[ref]; !seen {
					refs[ref] = target
					if !independentSchema(target, hidden, false, definitions, refs) {
						return false
					}
				}
			case "minProperties", "maxProperties", "const", "enum", "propertyNames", "additionalProperties", "unevaluatedProperties":
				if atRoot {
					return false
				}
			}
			if !independentSchema(child, hidden, atRoot, definitions, refs) {
				return false
			}
		}
	case []any:
		for _, child := range node {
			if !independentSchema(child, hidden, atRoot, definitions, refs) {
				return false
			}
		}
	case string:
		return !slices.Contains(hidden, node)
	}
	return true
}

func propertyLabels(sub any) map[string]any {
	schema, _ := sub.(map[string]any)
	labels := map[string]any{}
	for _, name := range []string{"title", "description"} {
		if text, ok := schema[name].(string); ok {
			labels[name] = text
		}
	}
	return labels
}

func compiledDisplay(schema map[string]any) jsontext.Value {
	raw, err := json.Marshal(schema, json.Deterministic(true))
	if err == nil {
		if _, err := agenttool.CompileSchema(raw); err == nil {
			return raw
		}
	}
	return nil
}

func plainChatSchema(root, props map[string]any) jsontext.Value {
	plain := map[string]any{"type": "object"}
	if dialect, ok := root["$schema"]; ok {
		plain["$schema"] = dialect
	}
	for name, sub := range props {
		plain["properties"] = map[string]any{name: sub}
		if compiledDisplay(plain) == nil {
			props[name] = propertyLabels(sub)
		}
	}
	plain["properties"] = props
	if raw := compiledDisplay(plain); raw != nil {
		return raw
	}
	for name, sub := range props {
		props[name] = propertyLabels(sub)
	}
	delete(plain, "$schema")
	raw, _ := json.Marshal(plain, json.Deterministic(true))
	return raw
}
