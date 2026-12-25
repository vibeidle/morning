package plugin

import (
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vibeidle/morning/pkg/errors"
)

type memberSchemas []*jsonschema.Schema

// hostMember selects only schemas that apply directly to this property, never a sample of the parent object.
func hostMember(root *jsonschema.Schema, at, name string) (memberSchemas, error) {
	var members memberSchemas
	evaluated := false
	seen := map[*jsonschema.Schema]bool{}
	var chain []*jsonschema.Schema
	for schema := root; schema != nil && !seen[schema]; schema = schema.Ref {
		seen[schema] = true
		chain = append(chain, schema)
	}
	for _, schema := range slices.Backward(chain) {
		location := at
		if _, fragment, ok := strings.Cut(schema.Location, "#"); ok {
			location += fragment
		}
		if err := validateHostMember(schema, location, name); err != nil {
			return nil, err
		}
		before := len(members)
		if member := schema.Properties[name]; member != nil {
			members = append(members, member)
		}
		for pattern, member := range schema.PatternProperties {
			if pattern.MatchString(name) {
				members = append(members, member)
			}
		}
		if len(members) > before {
			evaluated = true
		} else if extra := schema.AdditionalProperties; extra != nil {
			evaluated = true
			if extra == false {
				return nil, errors.ErrInvalidArgument.New(location + "/additionalProperties: object does not allow member " + name)
			}
			if member, ok := extra.(*jsonschema.Schema); ok {
				members = append(members, member)
			}
		}
		if !evaluated && schema.UnevaluatedProperties != nil {
			members = append(members, schema.UnevaluatedProperties)
			evaluated = true
		}
	}
	return members, nil
}

func validateHostMember(schema *jsonschema.Schema, location, name string) error {
	for _, branch := range rootBranches(schema) {
		if constrainsMember(branch.schema, name, map[*jsonschema.Schema]bool{}) {
			return errors.ErrInvalidArgument.New(location + "/" + branch.keyword + ": root composition constrains host member " + name + "; declare it in properties/" + name)
		}
	}
	if schema.Bool != nil && !*schema.Bool || schema.PropertyNames != nil && schema.PropertyNames.Validate(name) != nil {
		return errors.ErrInvalidArgument.New(location + ": object does not allow member " + name)
	}
	if schema.Types != nil && !slices.Contains(schema.Types.ToStrings(), "object") {
		return errors.ErrInvalidArgument.New(location + "/type: object does not allow member " + name)
	}
	return nil
}

type schemaBranch struct {
	keyword string
	schema  *jsonschema.Schema
}

func rootBranches(schema *jsonschema.Schema) []schemaBranch {
	branches := []schemaBranch{{"if", schema.If}, {"then", schema.Then}, {"else", schema.Else}}
	for _, group := range []struct {
		keyword  string
		branches []*jsonschema.Schema
	}{{"allOf", schema.AllOf}, {"anyOf", schema.AnyOf}, {"oneOf", schema.OneOf}} {
		for index, child := range group.branches {
			branches = append(branches, schemaBranch{group.keyword + "/" + strconv.Itoa(index), child})
		}
	}
	return branches
}

// constrainsMember inspects only constraints on the same object. A sibling's nested properties are unrelated.
func constrainsMember(schema *jsonschema.Schema, name string, seen map[*jsonschema.Schema]bool) bool {
	if schema == nil || seen[schema] {
		return false
	}
	seen[schema] = true
	if schema.Properties[name] != nil || slices.Contains(schema.Required, name) || schema.Const != nil || schema.Enum != nil || schema.MinProperties != nil || schema.MaxProperties != nil {
		return true
	}
	if schema.AdditionalProperties != nil && schema.AdditionalProperties != true || schema.UnevaluatedProperties != nil && (schema.UnevaluatedProperties.Bool == nil || !*schema.UnevaluatedProperties.Bool) || schema.PropertyNames != nil && schema.PropertyNames.Validate(name) != nil {
		return true
	}
	for pattern := range schema.PatternProperties {
		if pattern.MatchString(name) {
			return true
		}
	}
	for trigger, required := range schema.DependentRequired {
		if trigger == name || slices.Contains(required, name) {
			return true
		}
	}
	for trigger, dependency := range schema.Dependencies {
		if trigger == name {
			return true
		}
		switch dep := dependency.(type) {
		case []string:
			if slices.Contains(dep, name) {
				return true
			}
		case *jsonschema.Schema:
			if constrainsMember(dep, name, seen) {
				return true
			}
		}
	}
	for trigger, dep := range schema.DependentSchemas {
		if trigger == name || constrainsMember(dep, name, seen) {
			return true
		}
	}
	if constrainsMember(schema.Ref, name, seen) || constrainsMember(schema.Not, name, seen) || constrainsMember(schema.RecursiveRef, name, seen) || schema.DynamicRef != nil && constrainsMember(schema.DynamicRef.Ref, name, seen) {
		return true
	}
	return slices.ContainsFunc(rootBranches(schema), func(branch schemaBranch) bool { return constrainsMember(branch.schema, name, seen) })
}

func objectOutput(schema *jsonschema.Schema, seen map[*jsonschema.Schema]bool) bool {
	if schema == nil || seen[schema] {
		return false
	}
	seen[schema] = true
	defer delete(seen, schema)
	isObject := func(child *jsonschema.Schema) bool { return objectOutput(child, seen) }
	if schema.Types != nil && slices.Equal(schema.Types.ToStrings(), []string{"object"}) || isObject(schema.Ref) || slices.ContainsFunc(schema.AllOf, isObject) {
		return true
	}
	for _, options := range [][]*jsonschema.Schema{schema.AnyOf, schema.OneOf} {
		if len(options) > 0 && !slices.ContainsFunc(options, func(child *jsonschema.Schema) bool { return !isObject(child) }) {
			return true
		}
	}
	return false
}

func (members memberSchemas) accepts(value any) bool {
	return !slices.ContainsFunc(members, func(member *jsonschema.Schema) bool { return member.Validate(value) != nil })
}
