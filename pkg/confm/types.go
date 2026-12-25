package confm

import (
	"encoding/json"
	stderrors "errors"
	"io"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/vibeidle/morning/pkg/errors"
)

// DecodeStringToMap supports JSON objects; map[string]string also supports comma-separated k=v pairs.
// An empty string clears the map; invalid input returns an error instead of falling back to defaults.
func DecodeStringToMap() mapstructure.DecodeHookFunc {
	return mapstructure.DecodeHookFuncType(func(f, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String || t.Kind() != reflect.Map {
			return data, nil
		}
		raw := strings.TrimSpace(reflect.ValueOf(data).String())
		if raw == "" {
			return reflect.MakeMap(t).Interface(), nil
		}
		if strings.HasPrefix(raw, "{") {
			return jsonObject(raw)
		}
		if t.Key().Kind() != reflect.String || t.Elem().Kind() != reflect.String {
			return nil, errors.ErrInvalidArgument.New("confm: map requires a JSON object")
		}
		result := make(map[string]string)
		for pair := range strings.SplitSeq(raw, ",") {
			key, value, found := strings.Cut(pair, "=")
			key = strings.TrimSpace(key)
			if !found || key == "" {
				return nil, errors.ErrInvalidArgument.New("confm: invalid map entry")
			}
			if _, exists := result[key]; exists {
				return nil, errors.ErrInvalidArgument.New("confm: duplicate map key")
			}
			result[key] = strings.TrimSpace(value)
		}
		return result, nil
	})
}

// StringToSliceWithBracketHookFunc decodes JSON arrays into slices; an empty string clears the slice.
// It rejects comma splitting and JSON null to prevent silent conversion of invalid input.
func StringToSliceWithBracketHookFunc() mapstructure.DecodeHookFunc {
	return mapstructure.DecodeHookFuncType(func(f, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String || t.Kind() != reflect.Slice {
			return data, nil
		}
		raw := strings.TrimSpace(reflect.ValueOf(data).String())
		if raw == "" {
			return reflect.MakeSlice(t, 0, 0).Interface(), nil
		}
		value, err := jsonValue(raw)
		if err != nil {
			return nil, err
		}
		if values, ok := value.([]any); ok {
			return values, nil
		}
		return nil, errors.ErrInvalidArgument.New("confm: slice requires a JSON array")
	})
}

// StringToStructHookFunc supports JSON object input for structs and struct pointers, decoding with mapstructure tags.
// An empty string clears the struct; TextUnmarshaler types use their corresponding hook.
func StringToStructHookFunc() mapstructure.DecodeHookFunc {
	return mapstructure.DecodeHookFuncType(func(f, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String {
			return data, nil
		}
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || textType(t) {
			return data, nil
		}
		raw := reflect.ValueOf(data).String()
		if strings.TrimSpace(raw) == "" {
			return reflect.Zero(t).Interface(), nil
		}
		return jsonObject(raw)
	})
}

// CompositeDecodeHook combines duration, TextUnmarshaler, map, struct, slice, and primitive type conversions.
// Numeric conversions check target ranges without truncating fractions to integers; interfaces retain the concrete input type.
// Struct elements inside collections undergo the same schema checks as top-level structs.
// Using this hook alone does not copy defaults; Load and Decode own independent configuration snapshots.
func CompositeDecodeHook() mapstructure.DecodeHookFunc {
	return mapstructure.ComposeDecodeHookFunc(
		mapstructure.DecodeHookFuncType(func(f, t reflect.Type, data any) (any, error) {
			if t.Kind() == reflect.Interface {
				return data, nil
			}
			if t.Kind() == reflect.Struct && !textType(t) {
				if _, err := collectFields(t, "mapstructure", "squash"); err != nil {
					return nil, err
				}
			}
			value := reflect.Indirect(reflect.ValueOf(data))
			if value.IsValid() && value.Kind() == reflect.Struct && !textType(value.Type()) {
				return defaultObject(value), nil
			}
			if f.Kind() == reflect.String {
				return reflect.ValueOf(data).String(), nil
			}

			return data, nil
		}),
		mapstructure.StringToTimeDurationHookFunc(),
		mapstructure.TextUnmarshallerHookFunc(),
		DecodeStringToMap(),
		StringToStructHookFunc(),
		StringToSliceWithBracketHookFunc(),
		mapstructure.DecodeHookFuncType(func(f, t reflect.Type, data any) (any, error) {
			if t.Kind() >= reflect.Int && t.Kind() <= reflect.Float64 {
				value := reflect.ValueOf(data)
				seen := make(map[reflect.Value]bool)
				for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
					if value.IsNil() {
						return data, nil
					}
					if seen[value] {
						return nil, errors.ErrInvalidArgument.New("confm: cyclic numeric value")
					}
					seen[value] = true
					value = value.Elem()
				}
				switch value.Kind() {
				case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
					return strconv.FormatInt(value.Int(), 10), nil
				case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
					return strconv.FormatUint(value.Uint(), 10), nil
				case reflect.Float32, reflect.Float64:
					return strconv.FormatFloat(value.Float(), 'f', -1, 64), nil
				}
			}
			return data, nil
		}),
		mapstructure.StringToBasicTypeHookFunc(),
	)
}

func jsonObject(raw string) (map[string]any, error) {
	value, err := jsonValue(raw)
	if err != nil {
		return nil, err
	}
	if object, ok := value.(map[string]any); ok {
		return object, nil
	}
	return nil, errors.ErrInvalidArgument.New("confm: struct or map requires a JSON object")
}

// jsonValue preserves numeric precision until the destination field's range is known.
func jsonValue(raw string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, errors.ErrInvalidArgument.New("confm: invalid JSON value")
	}
	if err := decoder.Decode(new(any)); !stderrors.Is(err, io.EOF) {
		return nil, errors.ErrInvalidArgument.New("confm: invalid trailing JSON data")
	}
	return value, nil
}
