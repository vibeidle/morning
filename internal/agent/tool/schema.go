package tool

import (
	"bytes"
	"encoding/json/jsontext"
	stderrors "errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/vibeidle/morning/pkg/errors"
)

// ErrSchemaMismatch identifies schema validation failure for complete JSON without retaining business values in the error chain.
var ErrSchemaMismatch = stderrors.New("JSON schema validation failed")

// CompileSchema compiles a self-contained JSON Schema; references resolve only within this document without reading files or remote URLs.
func CompileSchema(raw jsontext.Value) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid JSON Schema document")
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	c.UseLoader(localSchemaLoader{})
	const location = "https://morning.invalid/schema"
	if err := c.AddResource(location, doc); err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid JSON Schema resource")
	}
	s, err := c.Compile(location)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("JSON Schema cannot be compiled; use local references")
	}
	return s, nil
}

// ValidateJSON validates arguments or output while preserving numeric precision; raw content is excluded from error descriptions.
// Syntax errors include the byte offset even for trailing input. Schema errors report paths and requirements without disclosing enum values.
func ValidateJSON(schema *jsonschema.Schema, raw jsontext.Value) error {
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		decoder := jsontext.NewDecoder(bytes.NewReader(raw))
		_, parseErr := decoder.ReadValue()
		if parseErr == nil {
			_, parseErr = decoder.ReadToken()
		}
		offset := decoder.InputOffset()
		if syntax, ok := stderrors.AsType[*jsontext.SyntacticError](parseErr); ok {
			offset = syntax.ByteOffset
		}
		return errors.ErrInvalidArgument.Newf("Expected valid JSON at byte %d; return one complete value, check commas, matching braces/brackets and string escaping", offset)
	}
	if err := schema.Validate(v); err != nil {
		if failure, ok := stderrors.AsType[*jsonschema.ValidationError](err); ok {
			paths := []string{}
			var visit func(*jsonschema.ValidationError)
			visit = func(item *jsonschema.ValidationError) {
				if len(item.Causes) > 0 {
					for _, cause := range item.Causes {
						visit(cause)
					}
					return
				}
				rule := strings.Join(item.ErrorKind.KeywordPath(), "/")
				if rule == "" {
					return
				}
				switch k := item.ErrorKind.(type) {
				case *kind.Format:
					rule += ": expected " + k.Want
					if k.Want == "date-time" {
						rule += " (RFC3339 with an explicit timezone: Z or +/-HH:MM)"
					}
				case *kind.AdditionalProperties:
					names := slices.Clone(k.Properties)
					slices.Sort(names)
					rule += ": unexpected " + strings.Join(names, ", ")
					if allowed := allowedProperties(schema, item); len(allowed) > 0 {
						rule += "; allowed: " + strings.Join(allowed, ", ")
					}
				case *kind.Required:
					rule += ": missing " + strings.Join(k.Missing, ", ")
				case *kind.Type:
					rule += ": expected " + strings.Join(k.Want, " or ")
				case *kind.MinLength:
					rule += fmt.Sprintf(": expected at least %d characters", k.Want)
				case *kind.MaxLength:
					rule += fmt.Sprintf(": expected at most %d characters", k.Want)
				case *kind.MinItems:
					rule += fmt.Sprintf(": expected at least %d items", k.Want)
				case *kind.MaxItems:
					rule += fmt.Sprintf(": expected at most %d items", k.Want)
				}
				var path jsontext.Pointer
				for _, token := range item.InstanceLocation {
					path = path.AppendToken(token)
				}
				loc := string(path)
				if loc == "" {
					loc = "/"
				}
				paths = append(paths, loc+" ("+rule+")")
			}
			visit(failure)
			return errors.ErrInvalidArgument.Wrap(ErrSchemaMismatch, fmt.Sprintf("JSON does not match the configured schema at %s", strings.Join(paths, "; ")))
		}
		return errors.ErrInvalidArgument.Wrap(ErrSchemaMismatch, "JSON does not match the configured schema")
	}
	return nil
}

func allowedProperties(schema *jsonschema.Schema, failure *jsonschema.ValidationError) []string {
	type position struct {
		schema *jsonschema.Schema
		depth  int
	}
	seen := map[position]bool{}
	var find func(*jsonschema.Schema, int) *jsonschema.Schema
	find = func(node *jsonschema.Schema, depth int) *jsonschema.Schema {
		if node == nil || seen[position{node, depth}] {
			return nil
		}
		seen[position{node, depth}] = true
		if depth == len(failure.InstanceLocation) && node.Location == failure.SchemaURL {
			return node
		}
		if depth < len(failure.InstanceLocation) {
			key := failure.InstanceLocation[depth]
			if found := find(node.Properties[key], depth+1); found != nil {
				return found
			}
			if index, err := strconv.Atoi(key); err == nil && index >= 0 {
				items := node.Items2020
				if index < len(node.PrefixItems) {
					items = node.PrefixItems[index]
				} else if items == nil {
					items, _ = node.Items.(*jsonschema.Schema)
				}
				if found := find(items, depth+1); found != nil {
					return found
				}
			}
		}
		for _, branches := range [][]*jsonschema.Schema{{node.Ref, node.Then, node.Else}, node.AllOf, node.AnyOf, node.OneOf} {
			for _, branch := range branches {
				if found := find(branch, depth); found != nil {
					return found
				}
			}
		}
		return nil
	}
	if found := find(schema, 0); found != nil && len(found.PatternProperties) == 0 {
		return slices.Sorted(maps.Keys(found.Properties))
	}
	return nil
}

type localSchemaLoader struct{}

func (localSchemaLoader) Load(string) (any, error) {
	return nil, errors.ErrInvalidArgument.New("External schema references are not supported")
}
