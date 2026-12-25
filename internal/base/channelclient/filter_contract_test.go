package channelclient

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestFilterContractParity locks session.list filter canonicalization, hashing, and association
// validation between internal/base/channelclient and the standalone pkg/channel/model SDK.
func TestFilterContractParity(t *testing.T) {
	t.Parallel()
	if MaxFilterBytes != channelmodel.MaxFilterBytes {
		t.Fatalf("MaxFilterBytes drift: internal=%d sdk=%d", MaxFilterBytes, channelmodel.MaxFilterBytes)
	}
	if MaxFilterDepth != channelmodel.MaxFilterDepth {
		t.Fatalf("MaxFilterDepth drift: internal=%d sdk=%d", MaxFilterDepth, channelmodel.MaxFilterDepth)
	}

	exactLimit := `{"s":"` + strings.Repeat("A", MaxFilterBytes-8) + `"}`
	overLimit := `{"s":"` + strings.Repeat("A", MaxFilterBytes-7) + `"}`
	paddedExact := strings.Repeat(" ", MaxFilterBytes-7) + `{"a":1}`
	paddedOver := strings.Repeat(" ", MaxFilterBytes-6) + `{"a":1}`

	vectors := []struct {
		name      string
		input     string
		wantValid bool
	}{
		{"empty", `{}`, true},
		{"empty_spaced", `  {  }  `, true},
		{"sorted_nested", `{"b":2,"a":{"y":1,"x":0}}`, true},
		{"array_order_1", `{"a":[2,1]}`, true},
		{"array_order_2", `{"a":[1,2]}`, true},
		{"big_integer", `{"n":9007199254740993}`, true},
		{"num_int", `{"n":1}`, true},
		{"num_decimal", `{"n":1.0}`, true},
		{"num_exp_lower", `{"n":1e0}`, true},
		{"num_exp_upper", `{"n":1E+0}`, true},
		{"num_neg_zero", `{"n":-0}`, true},
		{"booleans_and_null", `{"z":null,"t":true,"f":false}`, true},
		{"unicode_escape", `{"s":"\u4e2d\u6587"}`, true},
		{"html_chars", `{"s":"<a&b>"}`, true},
		{"depth_3", `{"a":{"b":{"c":0}}}`, true},
		{"depth_4_obj", `{"a":{"b":{"c":{"d":0}}}}`, true},
		{"depth_4_arr", `{"a":{"b":{"c":[0]}}}`, true},
		{"exact_byte_limit", exactLimit, true},
		{"padded_exact_limit", paddedExact, true},
		{"over_byte_limit", overLimit, false},
		{"padded_over_limit", paddedOver, false},
		{"root_null", `null`, false},
		{"root_array", `[]`, false},
		{"root_string", `"x"`, false},
		{"root_number", `1`, false},
		{"root_bool", `true`, false},
		{"empty_raw", ``, false},
		{"whitespace_only", `   `, false},
		{"truncated", `{"a":`, false},
		{"two_values", `{}{}`, false},
		{"duplicate_top", `{"a":1,"a":2}`, false},
		{"duplicate_nested", `{"a":{"b":1,"b":2}}`, false},
		{"duplicate_unicode_key", `{"a":1,"\u0061":2}`, false},
		{"trailing_comma", `{"a":1,}`, false},
		{"missing_value", `{"a":}`, false},
		{"depth_5_obj", `{"a":{"b":{"c":{"d":{"e":0}}}}}`, false},
		{"depth_5_arr", `{"a":{"b":{"c":{"d":[0]}}}}`, false},
	}

	for _, tc := range vectors {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(tc.input)
			gotCanonical, gotErr := NormalizeFilter(in)
			sdkCanonical, sdkErr := channelmodel.NormalizeFilter(in)

			if (gotErr == nil) != tc.wantValid {
				t.Fatalf("channelclient.NormalizeFilter(%q): err=%v, wantValid=%v", tc.input, gotErr, tc.wantValid)
			}
			if (sdkErr == nil) != tc.wantValid {
				t.Fatalf("channelmodel.NormalizeFilter(%q): err=%v, wantValid=%v", tc.input, sdkErr, tc.wantValid)
			}
			if gotCanonical != sdkCanonical {
				t.Fatalf("canonical drift for %q: internal=%q sdk=%q", tc.input, gotCanonical, sdkCanonical)
			}
			if !tc.wantValid {
				if !errors.Is(gotErr, errors.ErrInvalidArgument) || !errors.Is(sdkErr, errors.ErrInvalidArgument) {
					t.Fatalf("error kind drift for %q: internal=%v sdk=%v", tc.input, gotErr, sdkErr)
				}
				if errors.Describe(gotErr).Detail != errors.Describe(sdkErr).Detail {
					t.Fatalf("error detail drift for %q: internal=%q sdk=%q", tc.input, errors.Describe(gotErr).Detail, errors.Describe(sdkErr).Detail)
				}
			}

			gotHash, gotHashErr := FilterHash(in)
			sdkHash, sdkHashErr := channelmodel.FilterHash(in)
			if (gotHashErr == nil) != (sdkHashErr == nil) || gotHash != sdkHash {
				t.Fatalf("FilterHash drift for %q: internal=(%q, %v) sdk=(%q, %v)", tc.input, gotHash, gotHashErr, sdkHash, sdkHashErr)
			}
		})
	}
}

func TestSessionAssociationContractParity(t *testing.T) {
	t.Parallel()
	compile := func(raw string) *jsonschema.Schema {
		t.Helper()
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		compiler := jsonschema.NewCompiler()
		if err := compiler.AddResource("schema.json", doc); err != nil {
			t.Fatal(err)
		}
		schema, err := compiler.Compile("schema.json")
		if err != nil {
			t.Fatal(err)
		}
		return schema
	}

	declaredBoth := compile(`{
		"type": "object",
		"properties": {
			"filter": {
				"type": "object",
				"properties": {
					"groupID": {"type": "string"},
					"contactID": {"type": "string"},
					"kind": {"type": "string"}
				}
			}
		}
	}`)
	declaredNone := compile(`{
		"type": "object",
		"properties": {
			"filter": {
				"type": "object",
				"properties": {
					"kind": {"type": "string"}
				}
			}
		}
	}`)

	cases := []struct {
		name      string
		schema    *jsonschema.Schema
		raw       string
		wantValid bool
	}{
		{"empty_filter", declaredNone, `{}`, true},
		{"ordinary_key", declaredNone, `{"kind":"dm"}`, true},
		{"declared_group", declaredBoth, `{"groupID":"g1"}`, true},
		{"declared_contact", declaredBoth, `{"contactID":"c1"}`, true},
		{"declared_both", declaredBoth, `{"groupID":"g1","contactID":"c1"}`, true},
		{"undeclared_group", declaredNone, `{"groupID":"g1"}`, false},
		{"undeclared_contact", declaredNone, `{"contactID":"c1"}`, false},
		{"empty_group_value", declaredBoth, `{"groupID":""}`, false},
		{"empty_contact_value", declaredBoth, `{"contactID":""}`, false},
		{"numeric_group_value", declaredBoth, `{"groupID":123}`, false},
		{"null_contact_value", declaredBoth, `{"contactID":null}`, false},
		{"array_group_value", declaredBoth, `{"groupID":["g1"]}`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := jsontext.Value(tc.raw)
			gotErr := ValidateSessionAssociations(tc.schema, raw)
			sdkErr := channelmodel.ValidateSessionFilter(tc.schema, raw)
			if (gotErr == nil) != tc.wantValid || (sdkErr == nil) != tc.wantValid {
				t.Fatalf("parity failure for %s: internal=%v sdk=%v wantValid=%v", tc.name, gotErr, sdkErr, tc.wantValid)
			}
			if !tc.wantValid {
				if !errors.Is(gotErr, errors.ErrInvalidArgument) || !errors.Is(sdkErr, errors.ErrInvalidArgument) {
					t.Fatalf("error kind drift for %s: internal=%v sdk=%v", tc.name, gotErr, sdkErr)
				}
				if errors.Describe(gotErr).Detail != errors.Describe(sdkErr).Detail {
					t.Fatalf("error detail drift for %s: internal=%q sdk=%q", tc.name, errors.Describe(gotErr).Detail, errors.Describe(sdkErr).Detail)
				}
			}
		})
	}
}
