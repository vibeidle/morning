package tool

import (
	"encoding/json/v2"
	"slices"
	"strings"
)

// maxCompactSchema bounds the hint attached to pre-write failures.
const maxCompactSchema = 600

// CompactSchema renders an input schema as a one-line shape: required properties end with *, enums list their values,
// arrays wrap their item shape. Nested shapes collapse to their type once the hint exceeds its budget.
func CompactSchema(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return ""
	}
	for depth := 4; depth >= 0; depth-- {
		var out strings.Builder
		compactNode(&out, root, root, depth)
		if text := out.String(); len(text) <= maxCompactSchema {
			return text
		}
	}
	return ""
}

func compactNode(out *strings.Builder, root, node map[string]any, depth int) {
	if ref, ok := node["$ref"].(string); ok {
		if name, found := strings.CutPrefix(ref, "#/$defs/"); found {
			if defs, ok := root["$defs"].(map[string]any); ok {
				if target, ok := defs[name].(map[string]any); ok && depth > 0 {
					compactNode(out, root, target, depth-1)
					return
				}
			}
		}
		out.WriteString("object")
		return
	}
	if values, ok := node["enum"].([]any); ok {
		parts := make([]string, 0, len(values))
		for _, value := range values {
			encoded, _ := json.Marshal(value)
			parts = append(parts, string(encoded))
		}
		out.WriteString(strings.Join(parts, "|"))
		return
	}
	if value, ok := node["const"]; ok {
		encoded, _ := json.Marshal(value)
		out.Write(encoded)
		return
	}
	kind, _ := node["type"].(string)
	properties, _ := node["properties"].(map[string]any)
	if kind == "" && properties != nil {
		kind = "object"
	}
	switch kind {
	case "object":
		if len(properties) == 0 || depth == 0 {
			out.WriteString("object")
			return
		}
		required := map[string]bool{}
		if names, ok := node["required"].([]any); ok {
			for _, name := range names {
				if text, ok := name.(string); ok {
					required[text] = true
				}
			}
		}
		keys := make([]string, 0, len(properties))
		for key := range properties {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(a, b string) int {
			if required[a] != required[b] {
				if required[a] {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			out.WriteString(key)
			if required[key] {
				out.WriteByte('*')
			}
			out.WriteByte(':')
			child, _ := properties[key].(map[string]any)
			compactNode(out, root, child, depth-1)
		}
		out.WriteByte('}')
	case "array":
		items, _ := node["items"].(map[string]any)
		out.WriteByte('[')
		if items != nil && depth > 0 {
			compactNode(out, root, items, depth-1)
		} else {
			out.WriteString("any")
		}
		out.WriteByte(']')
	case "":
		out.WriteString("any")
	default:
		out.WriteString(kind)
	}
}
