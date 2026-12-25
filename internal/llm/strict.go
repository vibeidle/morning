package llm

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

// strictMaxDepth and strictMaxProperties are the OpenAI strict subset's nesting and total property limits.
const (
	strictMaxDepth      = 10
	strictMaxProperties = 5000
)

// strictFormats lists formats supported by the OpenAI strict subset; other formats are dropped, with the host rechecking the original schema.
var strictFormats = []string{"date-time", "time", "date", "duration", "email", "hostname", "ipv4", "ipv6", "uuid"}

// strictKept lists constraint and description keywords preserved unchanged.
var strictKept = []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf", "minLength", "maxLength", "pattern", "minItems", "maxItems", "description", "title"}

// strictDropped lists keywords unsupported by the strict subset whose removal does not change result structure; the host still validates against the original schema.
var strictDropped = []string{"uniqueItems", "$schema", "$id", "id", "$comment", "examples", "default"}

// StrictSchema converts JSON Schema to the OpenAI strict subset: all object properties become required and additional properties are forbidden,
// originally optional properties that reject null become nullable, and declaration order is preserved. It returns ErrInvalidArgument when equivalent expression is impossible;
// Detail contains only keywords and JSON Pointers, never business values.
func StrictSchema(raw jsontext.Value) (jsontext.Value, error) {
	if !raw.IsValid() {
		return nil, errors.ErrInvalidArgument.New("invalid JSON Schema document")
	}
	c := &strictConverter{defs: map[string]jsontext.Value{}}
	if raw.Kind() == '{' {
		root, err := members(raw)
		if err != nil {
			return nil, errors.ErrInvalidArgument.New("invalid JSON Schema document")
		}
		for _, m := range root {
			if m.name != "$defs" {
				continue
			}
			defs, err := members(m.value)
			if err != nil {
				return nil, errors.ErrInvalidArgument.New("$defs must be an object at the root")
			}
			for _, d := range defs {
				c.defs[d.name] = d.value
			}
		}
	}
	out, err := c.node(raw, "", 0)
	if err != nil {
		return nil, err
	}
	if out["type"] != "object" {
		return nil, errors.ErrInvalidArgument.New("root schema must be an object")
	}
	return json.Marshal(out, json.Deterministic(true))
}

// strictConverter retains raw root $defs and the total number of converted properties.
type strictConverter struct {
	defs       map[string]jsontext.Value
	properties int
}

// resolve returns the original schema node for a #/$defs reference.
func (c *strictConverter) resolve(ref string) (jsontext.Value, bool) {
	name, ok := defName(ref)
	if !ok {
		return nil, false
	}
	target, ok := c.defs[name]
	return target, ok
}

// node converts a schema node; ptr is its JSON Pointer in the original schema.
func (c *strictConverter) node(raw jsontext.Value, ptr string, depth int) (map[string]any, error) {
	switch raw.Kind() {
	case 't', 'f':
		return nil, strictError("boolean schema is not supported", ptr)
	case '{':
	default:
		return nil, strictError("schema must be an object", ptr)
	}
	if depth > strictMaxDepth {
		return nil, strictError("nesting deeper than 10 levels is not supported", ptr)
	}
	list, err := members(raw)
	if err != nil {
		return nil, strictError("invalid schema object", ptr)
	}
	if len(list) == 0 {
		return nil, strictError("empty schema is not supported", ptr)
	}
	out := map[string]any{}
	object := map[string]jsontext.Value{}
	for _, m := range list {
		switch key, v := m.name, m.value; {
		case key == "type":
			var one string
			if json.Unmarshal(v, &one) == nil {
				out["type"] = one
				continue
			}
			var many []string
			if json.Unmarshal(v, &many) != nil || len(many) == 0 {
				return nil, strictError("type must be a string or string array", ptr)
			}
			out["type"] = many
		case key == "enum":
			var values []jsontext.Value
			if json.Unmarshal(v, &values) != nil || len(values) == 0 {
				return nil, strictError("enum must be a non-empty array", ptr)
			}
			out["enum"] = values
		case key == "const":
			out["const"] = v
		case key == "anyOf":
			var branches []jsontext.Value
			if json.Unmarshal(v, &branches) != nil || len(branches) == 0 {
				return nil, strictError("anyOf must be a non-empty array", ptr)
			}
			converted := make([]any, 0, len(branches))
			for i, branch := range branches {
				at := ptr + "/anyOf/" + strconv.Itoa(i)
				if err := c.anyOfOptional(branch, at, map[string]bool{}); err != nil {
					return nil, err
				}
				node, err := c.node(branch, at, depth+1)
				if err != nil {
					return nil, err
				}
				converted = append(converted, node)
			}
			out["anyOf"] = converted
		case key == "$ref":
			var ref string
			if json.Unmarshal(v, &ref) != nil {
				return nil, strictError("$ref must be a string", ptr)
			}
			name, ok := defName(ref)
			if !ok {
				return nil, strictError("$ref outside #/$defs is not supported", ptr)
			}
			if _, ok := c.defs[name]; !ok {
				return nil, strictError("$ref target is missing", ptr)
			}
			out["$ref"] = ref
		case key == "$defs":
			if ptr != "" {
				return nil, strictError("$defs is only supported at the root", ptr)
			}
			defs, err := members(v)
			if err != nil {
				return nil, strictError("$defs must be an object", ptr)
			}
			converted := make(map[string]any, len(defs))
			for _, d := range defs {
				node, err := c.node(d.value, "/$defs/"+pointerToken(d.name), 1)
				if err != nil {
					return nil, err
				}
				converted[d.name] = node
			}
			out["$defs"] = converted
		case key == "items":
			if v.Kind() == '[' {
				return nil, strictError("items must be a single schema", ptr)
			}
			node, err := c.node(v, ptr+"/items", depth+1)
			if err != nil {
				return nil, err
			}
			out["items"] = node
		case key == "format":
			var format string
			if json.Unmarshal(v, &format) == nil && slices.Contains(strictFormats, format) {
				out["format"] = format
			}
		case key == "properties", key == "required", key == "additionalProperties":
			object[key] = v
		case slices.Contains(strictKept, key):
			out[key] = v
		case slices.Contains(strictDropped, key):
		default:
			return nil, strictError(key+" is not supported", ptr)
		}
	}
	props, hasProps := object["properties"]
	extra, hasExtra := object["additionalProperties"]
	if typeHas(out["type"], "object") || out["type"] == nil && (hasProps || hasExtra) {
		out["type"] = cmpType(out["type"], "object")
		if hasExtra && extra.Kind() != 'f' {
			return nil, strictError("additionalProperties must be false", ptr)
		}
		if !hasProps {
			if !hasExtra {
				return nil, strictError("object without properties is not supported", ptr)
			}
			out["properties"], out["required"] = orderedProps{}, []string{}
		} else {
			list, err := members(props)
			if err != nil {
				return nil, strictError("properties must be an object", ptr)
			}
			var required []string
			if raw, ok := object["required"]; ok && json.Unmarshal(raw, &required) != nil {
				return nil, strictError("required must be a string array", ptr)
			}
			ordered := make(orderedProps, 0, len(list))
			names := make([]string, 0, len(list))
			for _, m := range list {
				c.properties++
				if c.properties > strictMaxProperties {
					return nil, errors.ErrInvalidArgument.New("more than 5000 properties are not supported")
				}
				child, err := c.node(m.value, ptr+"/properties/"+pointerToken(m.name), depth+1)
				if err != nil {
					return nil, err
				}
				var schema any = child
				if !slices.Contains(required, m.name) && !acceptsNull(m.value, c.resolve, 0) {
					schema = nullable(child)
				}
				ordered = append(ordered, prop{name: m.name, schema: schema})
				names = append(names, m.name)
			}
			out["properties"], out["required"] = ordered, names
		}
		out["additionalProperties"] = false
	}
	if out["type"] == nil && out["anyOf"] == nil && out["$ref"] == nil {
		values, key := []jsontext.Value(nil), "enum"
		if enum, ok := out["enum"].([]jsontext.Value); ok {
			values = enum
		} else if value, ok := out["const"].(jsontext.Value); ok {
			values, key = []jsontext.Value{value}, "const"
		} else {
			return nil, strictError("schema without type is not supported", ptr)
		}
		inferred, ok := inferType(values)
		if !ok {
			return nil, strictError(key+" without type mixes value types", ptr)
		}
		out["type"] = inferred
	}
	return out, nil
}

// anyOfOptional rejects properties originally optional within anyOf branches, including definitions reached through $ref.
// Output normalization preserves nulls within anyOf and cannot restore those properties to their original optional form.
func (c *strictConverter) anyOfOptional(raw jsontext.Value, ptr string, seen map[string]bool) error {
	list, err := members(raw)
	if err != nil {
		return nil
	}
	var props []member
	var required []string
	for _, m := range list {
		switch m.name {
		case "properties":
			props, _ = members(m.value)
		case "required":
			_ = json.Unmarshal(m.value, &required)
		case "items":
			if err := c.anyOfOptional(m.value, ptr+"/items", seen); err != nil {
				return err
			}
		case "anyOf":
			var branches []jsontext.Value
			_ = json.Unmarshal(m.value, &branches)
			for i, branch := range branches {
				if err := c.anyOfOptional(branch, ptr+"/anyOf/"+strconv.Itoa(i), seen); err != nil {
					return err
				}
			}
		case "$ref":
			var ref string
			_ = json.Unmarshal(m.value, &ref)
			if name, ok := defName(ref); ok && !seen[name] {
				seen[name] = true
				if def, ok := c.defs[name]; ok {
					if err := c.anyOfOptional(def, "/$defs/"+pointerToken(name), seen); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, p := range props {
		at := ptr + "/properties/" + pointerToken(p.name)
		if !slices.Contains(required, p.name) {
			return strictError("optional property inside anyOf is not supported", at)
		}
		if err := c.anyOfOptional(p.value, at, seen); err != nil {
			return err
		}
	}
	return nil
}

// nullable additionally accepts null for a converted node; combination and constant nodes use anyOf wrappers to preserve branch semantics.
// Objects and arrays also use anyOf wrappers: some providers, such as DeepSeek, accept only scalar types in type arrays,
// so ["object","null"] rejects the whole request, while anyOf is equivalent in the OpenAI strict subset.
func nullable(node map[string]any) any {
	_, anyOf := node["anyOf"]
	_, ref := node["$ref"]
	_, constant := node["const"]
	composite := node["type"] == "object" || node["type"] == "array"
	if anyOf || ref || constant || composite {
		return map[string]any{"anyOf": []any{node, map[string]any{"type": "null"}}}
	}
	switch t := node["type"].(type) {
	case string:
		if t != "null" {
			node["type"] = []string{t, "null"}
		}
	case []string:
		if !slices.Contains(t, "null") {
			node["type"] = append(t, "null")
		}
	}
	if enum, ok := node["enum"].([]jsontext.Value); ok && !slices.ContainsFunc(enum, isNull) {
		node["enum"] = append(enum, jsontext.Value("null"))
	}
	return node
}

// inferType infers type from enum/const values, accepting only one value category; mixed integers and decimals become number.
func inferType(values []jsontext.Value) (string, bool) {
	kind := ""
	for _, v := range values {
		current := ""
		switch v.Kind() {
		case '"':
			current = "string"
		case '0':
			current = "integer"
			if bytes.ContainsAny(v, ".eE") {
				current = "number"
			}
		case 't', 'f':
			current = "boolean"
		default:
			return "", false
		}
		switch {
		case kind == "" || kind == current:
			kind = current
		case kind == "integer" && current == "number", kind == "number" && current == "integer":
			kind = "number"
		default:
			return "", false
		}
	}
	return kind, kind != ""
}

// cmpType supplies a default type when type is absent.
func cmpType(t any, fallback string) any {
	if t == nil {
		return fallback
	}
	return t
}

// typeHas reports whether a parsed type includes name.
func typeHas(t any, name string) bool {
	switch t := t.(type) {
	case string:
		return t == name
	case []string:
		return slices.Contains(t, name)
	}
	return false
}

func isNull(v jsontext.Value) bool { return string(v) == "null" }

// strictError produces a conversion failure reason containing only keywords and locations.
func strictError(reason, ptr string) error {
	if ptr == "" {
		return errors.ErrInvalidArgument.New(reason + " at the root")
	}
	return errors.ErrInvalidArgument.New(reason + " at " + ptr)
}

// pointerToken escapes JSON Pointer segments per RFC 6901.
func pointerToken(name string) string {
	return strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

// defName parses #/$defs/<name> references; deeper paths are unsupported.
func defName(ref string) (string, bool) {
	name, ok := strings.CutPrefix(ref, "#/$defs/")
	if !ok || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return strings.ReplaceAll(strings.ReplaceAll(name, "~1", "/"), "~0", "~"), true
}

// member is an object member preserving declaration order.
type member struct {
	name  string
	value jsontext.Value
}

// members reads JSON object members in appearance order, treating duplicate members as invalid JSON.
func members(raw jsontext.Value) ([]member, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return nil, errors.ErrInvalidArgument.New("expected a JSON object")
	}
	var out []member
	for {
		switch dec.PeekKind() {
		case '}':
			return out, nil
		case 0:
			return nil, errors.ErrInvalidArgument.New("invalid JSON object")
		}
		token, err := dec.ReadToken()
		if err != nil {
			return nil, err
		}
		key := token.String()
		value, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		out = append(out, member{name: key, value: bytes.Clone(value)})
	}
}

// prop is a converted property.
type prop struct {
	name   string
	schema any
}

// orderedProps encodes properties in original declaration order; Deterministic sorts other object members.
type orderedProps []prop

// MarshalJSONTo writes properties in declaration order.
func (p orderedProps) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, item := range p {
		if err := enc.WriteToken(jsontext.String(item.name)); err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, item.schema, json.Deterministic(true)); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

// acceptsNull checks whether the original schema node already accepts null through type, enum, const, or an anyOf branch.
// When resolve is non-nil, it follows #/$defs references.
func acceptsNull(raw jsontext.Value, resolve func(string) (jsontext.Value, bool), depth int) bool {
	if depth > 32 {
		return false
	}
	var node map[string]jsontext.Value
	if json.Unmarshal(raw, &node) != nil {
		return false
	}
	var one string
	var many []string
	if json.Unmarshal(node["type"], &one) == nil && one == "null" || json.Unmarshal(node["type"], &many) == nil && slices.Contains(many, "null") {
		return true
	}
	var enum []jsontext.Value
	if json.Unmarshal(node["enum"], &enum) == nil && slices.ContainsFunc(enum, isNull) || isNull(node["const"]) {
		return true
	}
	var branches []jsontext.Value
	if json.Unmarshal(node["anyOf"], &branches) == nil && slices.ContainsFunc(branches, func(b jsontext.Value) bool { return acceptsNull(b, resolve, depth+1) }) {
		return true
	}
	var ref string
	if resolve != nil && json.Unmarshal(node["$ref"], &ref) == nil {
		if target, ok := resolve(ref); ok {
			return acceptsNull(target, resolve, depth+1)
		}
	}
	return false
}

// DropOptionalNulls removes object members whose property is not required, whose original schema rejects null, and whose value is null,
// restoring optional fields after strict nullability causes models to add null. It recurses through properties, items, and #/$defs references, but not anyOf;
// mismatched types are unchanged. Token-by-token rewriting preserves number text and member order; invalid JSON or schemas are returned unchanged.
func DropOptionalNulls(schema jsontext.Value, text string) string {
	if !schema.IsValid() || schema.Kind() != '{' {
		return text
	}
	var root struct {
		Defs map[string]jsontext.Value `json:"$defs"`
	}
	_ = json.Unmarshal(schema, &root)
	d := dropper{defs: root.Defs}
	var out bytes.Buffer
	dec := jsontext.NewDecoder(strings.NewReader(text))
	enc := jsontext.NewEncoder(&out)
	if err := d.value(dec, enc, schema); err != nil {
		return text
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return text
	}
	if !d.changed {
		return text
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// dropper stores root definitions and whether any deletion occurred; no deletion returns the original text.
type dropper struct {
	defs    map[string]jsontext.Value
	changed bool
}

// resolve follows #/$defs references and returns the original schema node.
func (d *dropper) resolve(ref string) (jsontext.Value, bool) {
	name, ok := defName(ref)
	if !ok {
		return nil, false
	}
	target, ok := d.defs[name]
	return target, ok
}

// node parses nodes and follows references; unparseable nodes return nil and their values are copied unchanged.
func (d *dropper) node(schema jsontext.Value) map[string]jsontext.Value {
	for range 32 {
		var node map[string]jsontext.Value
		if json.Unmarshal(schema, &node) != nil {
			return nil
		}
		var ref string
		if json.Unmarshal(node["$ref"], &ref) != nil {
			return node
		}
		target, ok := d.resolve(ref)
		if !ok {
			return nil
		}
		schema = target
	}
	return nil
}

func (d *dropper) value(dec *jsontext.Decoder, enc *jsontext.Encoder, schema jsontext.Value) error {
	node := d.node(schema)
	if _, anyOf := node["anyOf"]; node == nil || anyOf {
		return copyValue(dec, enc)
	}
	switch dec.PeekKind() {
	case '{':
		var props map[string]jsontext.Value
		if !schemaAllows(node, "object") || json.Unmarshal(node["properties"], &props) != nil || props == nil {
			return copyValue(dec, enc)
		}
		var required []string
		_ = json.Unmarshal(node["required"], &required)
		if err := copyToken(dec, enc); err != nil {
			return err
		}
		for dec.PeekKind() != '}' {
			token, err := dec.ReadToken()
			if err != nil {
				return err
			}
			key := []byte(token.String())
			sub, declared := props[string(key)]
			if declared && dec.PeekKind() == 'n' && !slices.Contains(required, string(key)) && !acceptsNull(sub, d.resolve, 0) {
				if err := dec.SkipValue(); err != nil {
					return err
				}
				d.changed = true
				continue
			}
			if err := enc.WriteToken(jsontext.String(string(key))); err != nil {
				return err
			}
			if !declared {
				err = copyValue(dec, enc)
			} else {
				err = d.value(dec, enc, sub)
			}
			if err != nil {
				return err
			}
		}
		return copyToken(dec, enc)
	case '[':
		items, ok := node["items"]
		if !ok || !schemaAllows(node, "array") {
			return copyValue(dec, enc)
		}
		if err := copyToken(dec, enc); err != nil {
			return err
		}
		for dec.PeekKind() != ']' {
			if err := d.value(dec, enc, items); err != nil {
				return err
			}
		}
		return copyToken(dec, enc)
	}
	return copyValue(dec, enc)
}

// schemaAllows checks whether a node's type permits kind; an undeclared type permits it.
func schemaAllows(node map[string]jsontext.Value, kind string) bool {
	raw, ok := node["type"]
	if !ok {
		return true
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == kind
	}
	var many []string
	return json.Unmarshal(raw, &many) == nil && slices.Contains(many, kind)
}

func copyValue(dec *jsontext.Decoder, enc *jsontext.Encoder) error {
	v, err := dec.ReadValue()
	if err != nil {
		return err
	}
	return enc.WriteValue(v)
}

func copyToken(dec *jsontext.Decoder, enc *jsontext.Encoder) error {
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	return enc.WriteToken(tok)
}
