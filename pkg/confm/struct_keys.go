package confm

import (
	"encoding"
	"reflect"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

type configField struct {
	key       string
	container bool
}

// GetStructKeys returns leaf paths for exported fields, handling pointers, nested structs, and exact squash tags.
// Untagged fields use lowercase field names; mapstructure:"-" and unexported fields are ignored.
// Maps, slices, arrays, and TextUnmarshaler types are leaves; container elements are not expanded.
// Recursive types, conflicting paths, and unexported squash fields return errors.
func GetStructKeys(typ reflect.Type, tag, squashValue string) ([]string, error) {
	fields, err := collectFields(typ, tag, squashValue)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, field := range fields {
		if !field.container {
			keys = append(keys, field.key)
		}
	}
	return keys, nil
}

func collectFields(typ reflect.Type, tag, squashValue string) ([]configField, error) {
	var fields []configField
	active := make(map[reflect.Type]bool)
	keys := make(map[string]bool)
	var walk func(reflect.Type, string, bool) error
	walk = func(t reflect.Type, prefix string, addNode bool) error {
		if t == nil || active[t] {
			return errors.ErrInvalidArgument.New("confm: nil or recursive configuration type")
		}
		active[t] = true
		defer delete(active, t)
		if t.Kind() == reflect.Pointer {
			return walk(t.Elem(), prefix, addNode)
		}
		container := t.Kind() == reflect.Struct && !textType(t)
		if addNode {
			if keys[prefix] {
				return errors.ErrInvalidArgument.Newf("confm: duplicate configuration key %s", prefix)
			}
			keys[prefix] = true
			fields = append(fields, configField{prefix, container})
		}
		if !container {
			if !addNode {
				return errors.ErrInvalidArgument.New("confm: root and squashed fields must be structs")
			}
			return nil
		}
		for field := range t.Fields() {
			name, squash, skip := fieldTag(field, tag, squashValue)
			if squash && skip {
				return errors.ErrInvalidArgument.New("confm: squashed fields must be exported and cannot be ignored")
			}
			if skip {
				continue
			}
			if strings.Contains(name, ".") {
				return errors.ErrInvalidArgument.New("confm: field tags cannot contain path separators")
			}
			key := prefix
			if !squash {
				key = joinKey(prefix, name)
			}
			if err := walk(field.Type, key, !squash); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(typ, "", false); err != nil {
		return nil, err
	}
	return fields, nil
}

func fieldTag(field reflect.StructField, tag, squashValue string) (name string, squash, skip bool) {
	raw := field.Tag.Get(tag)
	name, opts, _ := strings.Cut(raw, ",")
	if name == "" {
		name = strings.ToLower(field.Name)
	}
	for option := range strings.SplitSeq(opts, ",") {
		if squashValue != "" && option == squashValue {
			squash = true
		}
	}
	return name, squash, name == "-" || !field.IsExported()
}

func textType(t reflect.Type) bool {
	iface := reflect.TypeFor[encoding.TextUnmarshaler]()
	return t.Implements(iface) || reflect.PointerTo(t).Implements(iface)
}

func joinKey(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

// ValidateMissingRequiredKeys returns paths of validate:"required" fields that remain zero-valued.
// Both false and 0 are zero values; use pointers to distinguish them from absent values.
// Optional nil pointers are not validated recursively, container elements are not traversed, and cyclic objects do not recurse indefinitely.
func ValidateMissingRequiredKeys(value any, tag, squashValue string) []string {
	var missing []string
	active := make(map[reflect.Value]bool)
	var walk func(reflect.Value, string)
	walk = func(v reflect.Value, prefix string) {
		if !v.IsValid() {
			return
		}
		if v.Kind() == reflect.Pointer {
			if v.IsNil() || active[v] {
				return
			}
			active[v] = true
			defer delete(active, v)
			walk(v.Elem(), prefix)
			return
		}
		if v.Kind() != reflect.Struct || textType(v.Type()) {
			return
		}
		for i := range v.NumField() {
			field := v.Type().Field(i)
			name, squash, skip := fieldTag(field, tag, squashValue)
			if skip {
				continue
			}
			key := joinKey(prefix, name)
			value := v.Field(i)
			required := false
			for rule := range strings.SplitSeq(field.Tag.Get("validate"), ",") {
				required = required || rule == "required"
			}
			if required && value.IsZero() {
				missing = append(missing, key)
				continue
			}
			if squash {
				key = prefix
			}
			walk(value, key)
		}
	}
	walk(reflect.ValueOf(value), "")
	return missing
}
