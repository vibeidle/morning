package confm

import (
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"

	"github.com/vibeidle/morning/pkg/errors"
)

type options struct {
	configFile string
	envPrefix  string
	envFiles   []string
	setDefault func(*viper.Viper)
	disableEnv bool
}

// Option sets read-only configuration loading options.
type Option func(*options)

// WithConfigFile selects a read-only JSON configuration file loaded after defaults and before environment input.
// A nonempty path must exist; by default no JSON file is read, created, or saved.
func WithConfigFile(path string) Option {
	return func(o *options) { o.configFile = path }
}

// WithEnvPrefix sets the environment variable prefix, replacing dots in nested paths with underscores.
func WithEnvPrefix(prefix string) Option {
	return func(o *options) { o.envPrefix = prefix }
}

// WithEnvFiles selects required .env files; later files override earlier values with the same name.
// Without this option, the default optional file is read; empty arguments disable file reading.
func WithEnvFiles(files ...string) Option {
	paths := append([]string{}, files...)
	return func(o *options) { o.envFiles = slices.Clone(paths) }
}

// WithSetDefault sets the defaults callback, using an independent Viper without accessing global configuration.
// Defaults may use dotted nested keys and are subsequently overridden by files and the process environment.
// This option replaces Load's Configurable.SetDefaults instead of stacking callbacks; the last option wins.
func WithSetDefault(fn func(*viper.Viper)) Option {
	return func(o *options) { o.setDefault = fn }
}

// WithDisableEnv disables process environment overrides for fields while still reading specified .env files.
// It does not affect Load's HOME resolution from the process environment before decoding.
func WithDisableEnv(disabled bool) Option {
	return func(o *options) { o.disableEnv = disabled }
}

// Decode loads struct configuration without a HOME lifecycle, reading an optional .env in the current directory by default.
// The order is defaults, optional JSON file, .env files, then process environment; explicit empty values override earlier values.
// Maps and slices are replaced in full; JSON struct objects override fields. Within one source, nested fields take precedence over parent objects.
// Application configuration normally uses Load. This function retains no mutable Manager and provides no Save.
func Decode[T any](opts ...Option) (*T, error) {
	o := options{}
	for _, option := range opts {
		option(&o)
	}
	cfg := new(T)
	if err := decode(cfg, o, ".env"); err != nil {
		return nil, err
	}
	if err := validate(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func decode[T any](cfg *T, o options, defaultFile string) error {
	fields, err := collectFields(reflect.TypeFor[T](), "mapstructure", "squash")
	if err != nil {
		return err
	}
	containers := make(map[string]bool)
	envKeys := make(map[string]string)
	for _, field := range fields {
		key := strings.ToLower(field.key)
		containers[key] = field.container
		envKey := strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
		if o.envPrefix != "" {
			envKey = strings.ToUpper(o.envPrefix) + "_" + envKey
		}
		if _, exists := envKeys[envKey]; exists {
			return errors.ErrInvalidArgument.New("confm: ambiguous environment key mapping")
		}
		envKeys[envKey] = key
	}
	v := viper.New()
	if o.setDefault != nil {
		o.setDefault(v)
	}
	provided := make(map[string]bool)
	settings := copyDefaults(reflect.ValueOf(v.AllSettings()), make(map[defaultRef]reflect.Value)).Interface().(map[string]any)
	if o.configFile != "" {
		data, err := os.ReadFile(o.configFile)
		if err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "confm: read JSON configuration file")
		}
		object, err := jsonObject(string(data))
		if err != nil {
			return err
		}
		if err := mergeObject(settings, "", object, containers, provided); err != nil {
			return err
		}
	}
	apply := func(source map[string]string) error {
		for _, field := range fields {
			key := strings.ToLower(field.key)
			envKey := strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
			if o.envPrefix != "" {
				envKey = strings.ToUpper(o.envPrefix) + "_" + envKey
			}
			raw, ok := source[envKey]
			if !ok {
				continue
			}
			var value any = raw
			if field.container {
				if strings.TrimSpace(raw) == "" {
					value = map[string]any{}
				} else {
					object, err := jsonObject(raw)
					if err != nil {
						return errors.ErrInvalidArgument.Newf("confm: invalid JSON object for %s", key)
					}
					if err := mergeObject(settings, key, object, containers, provided); err != nil {
						return err
					}
					continue
				}
			}
			setPath(settings, key, value)
			provided[key] = true
		}
		return nil
	}
	paths := o.envFiles
	if paths == nil {
		paths = []string{defaultFile}
	}
	for _, path := range paths {
		values, err := readEnvFile(path, o.envFiles == nil)
		if err != nil {
			return err
		}
		if err := apply(values); err != nil {
			return err
		}
	}
	if !o.disableEnv {
		if err := apply(processEnv()); err != nil {
			return err
		}
	}
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:      cfg,
		TagName:     "mapstructure",
		DecodeHook:  CompositeDecodeHook(),
		ZeroFields:  true,
		ErrorUnused: true,
	})
	if err != nil {
		return errors.ErrInvalidArgument.New("confm: invalid configuration target")
	}
	if err := decoder.Decode(settings); err != nil {
		return errors.WithViolations(errors.ErrInvalidArgument.New("confm: configuration values do not match the target fields"), decodeViolations(err, fields)...)
	}
	if receiver, ok := any(cfg).(interface{ FieldsProvided([]string) }); ok {
		receiver.FieldsProvided(slices.Sorted(maps.Keys(provided)))
	}
	return nil
}

// decodeViolations reports each failing schema-known field, including siblings in joined errors.
// Dynamic map keys and decoder cause chains may contain credentials and stay private.
func decodeViolations(err error, fields []configField) []errors.Violation {
	var out []errors.Violation
	seen := make(map[string]bool)
	var visit func(error)
	visit = func(err error) {
		if e, ok := err.(*mapstructure.DecodeError); ok {
			path := ""
			for _, field := range fields {
				if name := e.Name(); len(field.key) > len(path) && (name == field.key || strings.HasPrefix(name, field.key+".") || strings.HasPrefix(name, field.key+"[")) {
					path = field.key
				}
			}
			if path != "" && !seen[path] {
				seen[path] = true
				out = append(out, errors.Violation{Path: path, Code: "invalid_value", Message: "Use a value matching the field's declared type and range."})
			}
		}
		switch e := err.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range e.Unwrap() {
				visit(child)
			}
		case interface{ Unwrap() error }:
			visit(e.Unwrap())
		}
	}
	visit(err)
	return out
}

type defaultRef struct {
	typ reflect.Type
	ptr uintptr
	len int
}

// copyDefaults isolates mutable data inside interfaces; previously seen references reuse copies to preserve sharing and cycles.
// Unexported fields in opaque structs are copied by value; their types must guarantee immutability.
func copyDefaults(v reflect.Value, seen map[defaultRef]reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	var out reflect.Value
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out = reflect.New(v.Type()).Elem()
		out.Set(copyDefaults(v.Elem(), seen))
		return out
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return v
		}
		key := defaultRef{typ: v.Type(), ptr: v.Pointer()}
		if v.Kind() == reflect.Slice {
			key.len = v.Len()
		}
		if previous, ok := seen[key]; ok {
			return previous
		}
		switch v.Kind() {
		case reflect.Pointer:
			out = reflect.New(v.Type().Elem()).Convert(v.Type())
		case reflect.Map:
			out = reflect.MakeMapWithSize(v.Type(), v.Len())
		case reflect.Slice:
			out = reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		}
		seen[key] = out
		switch v.Kind() {
		case reflect.Pointer:
			out.Elem().Set(copyDefaults(v.Elem(), seen))
		case reflect.Map:
			iter := v.MapRange()
			for iter.Next() {
				out.SetMapIndex(copyDefaults(iter.Key(), seen), copyDefaults(iter.Value(), seen))
			}
		case reflect.Slice:
			for i := range v.Len() {
				out.Index(i).Set(copyDefaults(v.Index(i), seen))
			}
		}
		return out
	case reflect.Struct, reflect.Array:
		out = reflect.New(v.Type()).Elem()
		out.Set(v)
		if v.Kind() == reflect.Array {
			for i := range v.Len() {
				out.Index(i).Set(copyDefaults(v.Index(i), seen))
			}
		} else {
			for i := range v.NumField() {
				if out.Field(i).CanSet() {
					out.Field(i).Set(copyDefaults(v.Field(i), seen))
				}
			}
		}
		return out
	default:
		return v
	}
}

func objectPath(root map[string]any, parts []string) map[string]any {
	for _, part := range parts {
		next, ok := root[part].(map[string]any)
		if !ok {
			next = defaultObject(reflect.ValueOf(root[part]))
			root[part] = next
		}
		root = next
	}
	return root
}

// defaultObject expands only overridden configuration objects, preserving opaque field values such as times.
func defaultObject(value reflect.Value) map[string]any {
	result := make(map[string]any)
	for value.IsValid() && (value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface) {
		value = value.Elem()
	}
	if !value.IsValid() {
		return result
	}
	switch value.Kind() {
	case reflect.Struct:
		for i := range value.NumField() {
			name, squash, skip := fieldTag(value.Type().Field(i), "mapstructure", "squash")
			if skip {
				continue
			}
			if squash {
				maps.Copy(result, defaultObject(value.Field(i)))
			} else {
				result[strings.ToLower(name)] = value.Field(i).Interface()
			}
		}
	case reflect.Map:
		if value.Type().Key().Kind() == reflect.String {
			iter := value.MapRange()
			for iter.Next() {
				result[strings.ToLower(iter.Key().String())] = iter.Value().Interface()
			}
		}
	}
	return result
}

func setPath(root map[string]any, key string, value any) {
	parts := strings.Split(key, ".")
	node := objectPath(root, parts[:len(parts)-1])
	node[parts[len(parts)-1]] = value
}

// mergeObject marks even empty objects as supplied for pointer fields and required-field validation.
func mergeObject(root map[string]any, prefix string, object map[string]any, containers, provided map[string]bool) error {
	if prefix != "" {
		objectPath(root, strings.Split(prefix, "."))
	}
	seen := make(map[string]bool)
	for name, value := range object {
		name = strings.ToLower(name)
		if seen[name] || strings.Contains(name, ".") {
			return errors.ErrInvalidArgument.New("confm: ambiguous JSON configuration key")
		}
		seen[name] = true
		key := joinKey(prefix, name)
		if nested, ok := value.(map[string]any); ok && containers[key] {
			if err := mergeObject(root, key, nested, containers, provided); err != nil {
				return err
			}
		} else {
			setPath(root, key, value)
			provided[key] = true
		}
	}
	return nil
}

func validate[T any](cfg *T) error {
	if missing := ValidateMissingRequiredKeys(cfg, "mapstructure", "squash"); len(missing) != 0 {
		violations := make([]errors.Violation, len(missing))
		for i, key := range missing {
			violations[i] = errors.Violation{Path: key, Code: "required", Message: "Provide a nonzero value; use a pointer field when an explicit zero is valid."}
		}
		return errors.WithViolations(errors.ErrInvalidArgument.Newf("confm: missing required fields: %s", strings.Join(missing, ", ")), violations...)
	}
	if validator, ok := any(cfg).(interface{ Validate() error }); ok {
		return validator.Validate()
	}
	return nil
}
