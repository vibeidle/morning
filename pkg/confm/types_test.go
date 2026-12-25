package confm_test

import (
	"reflect"
	"testing"

	"github.com/go-viper/mapstructure/v2"

	"github.com/vibeidle/morning/pkg/confm"
)

func TestIndividualHooksAcceptNamedStrings(t *testing.T) {
	t.Parallel()
	type input string
	for _, tc := range []struct {
		name string
		hook mapstructure.DecodeHookFunc
		raw  input
		out  any
		want any
	}{
		{"map", confm.DecodeStringToMap(), `{"Key":"value"}`, new(map[string]string), map[string]string{"Key": "value"}},
		{"slice", confm.StringToSliceWithBracketHookFunc(), `["value"]`, new([]string), []string{"value"}},
		{"struct", confm.StringToStructHookFunc(), `{"host":"value"}`, new(ServerConfig), ServerConfig{Host: "value"}},
		{"empty struct", confm.StringToStructHookFunc(), "", &ServerConfig{Host: "old"}, ServerConfig{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{Result: tc.out, DecodeHook: tc.hook})
			if err != nil {
				t.Fatal(err)
			}
			if err := decoder.Decode(tc.raw); err != nil {
				t.Fatal(err)
			}
			if got := reflect.ValueOf(tc.out).Elem().Interface(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decoded = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestStructHookIgnoresRecursivePointerType(t *testing.T) {
	t.Parallel()
	type recursive *recursive
	got, err := mapstructure.DecodeHookExec(confm.StringToStructHookFunc(), reflect.ValueOf("{}"), reflect.ValueOf(new(recursive)).Elem())
	if err != nil || got != "{}" {
		t.Fatalf("unsupported pointer type: %v, %v", got, err)
	}
}
