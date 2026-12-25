package llm

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

// TestStrictSchemaConverts covers each convertible construct: optional property nullability, order preservation, enum type inference, and retained/dropped keywords.
func TestStrictSchemaConverts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, in, want string
	}{
		{"optional becomes nullable and required keeps order",
			`{"type":"object","required":["b"],"properties":{"z":{"type":"string"},"b":{"type":"integer"},"a":{"type":"boolean"}}}`,
			`{"additionalProperties":false,"properties":{"z":{"type":["string","null"]},"b":{"type":"integer"},"a":{"type":["boolean","null"]}},"required":["z","b","a"],"type":"object"}`},
		{"already nullable only becomes required",
			`{"type":"object","properties":{"a":{"type":["string","null"]},"b":{"type":["string","null"],"enum":["x",null]},"c":{"anyOf":[{"type":"string"},{"type":"null"}]}}}`,
			`{"additionalProperties":false,"properties":{"a":{"type":["string","null"]},"b":{"enum":["x",null],"type":["string","null"]},"c":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["a","b","c"],"type":"object"}`},
		{"enum gets null appended",
			`{"type":"object","properties":{"k":{"enum":["a","b"]}}}`,
			`{"additionalProperties":false,"properties":{"k":{"enum":["a","b",null],"type":["string","null"]}},"required":["k"],"type":"object"}`},
		{"enum type inference",
			`{"type":"object","required":["s","i","n","b"],"properties":{"s":{"enum":["a"]},"i":{"enum":[1,2]},"n":{"enum":[1,2.5]},"b":{"enum":[true,false]}}}`,
			`{"additionalProperties":false,"properties":{"s":{"enum":["a"],"type":"string"},"i":{"enum":[1,2],"type":"integer"},"n":{"enum":[1,2.5],"type":"number"},"b":{"enum":[true,false],"type":"boolean"}},"required":["s","i","n","b"],"type":"object"}`},
		{"optional anyOf and ref get anyOf null",
			`{"type":"object","$defs":{"d":{"type":"object","required":["x"],"properties":{"x":{"type":"string"}}}},"properties":{"r":{"$ref":"#/$defs/d"},"o":{"anyOf":[{"type":"string"},{"type":"integer"}]}}}`,
			`{"$defs":{"d":{"additionalProperties":false,"properties":{"x":{"type":"string"}},"required":["x"],"type":"object"}},"additionalProperties":false,"properties":{"r":{"anyOf":[{"$ref":"#/$defs/d"},{"type":"null"}]},"o":{"anyOf":[{"anyOf":[{"type":"string"},{"type":"integer"}]},{"type":"null"}]}},"required":["r","o"],"type":"object"}`},
		{"optional object and array get anyOf null",
			`{"type":"object","properties":{"o":{"type":"object","properties":{"x":{"type":"string"}},"required":["x"]},"a":{"type":"array","items":{"type":"integer"}}}}`,
			`{"additionalProperties":false,"properties":{"o":{"anyOf":[{"additionalProperties":false,"properties":{"x":{"type":"string"}},"required":["x"],"type":"object"},{"type":"null"}]},"a":{"anyOf":[{"items":{"type":"integer"},"type":"array"},{"type":"null"}]}},"required":["o","a"],"type":"object"}`},
		{"empty object with additionalProperties false",
			`{"type":"object","additionalProperties":false}`,
			`{"additionalProperties":false,"properties":{},"required":[],"type":"object"}`},
		{"kept constraints and format whitelist, dropped keywords",
			`{"$schema":"x","$id":"y","type":"object","required":["a","t","u"],"properties":{"a":{"type":"array","items":{"type":"string","minLength":1,"maxLength":5,"pattern":"^a"},"minItems":1,"maxItems":3,"uniqueItems":true,"default":[],"examples":[[]],"$comment":"c","description":"d","title":"T"},"t":{"type":"string","format":"date-time"},"u":{"type":"string","format":"regex"}}}`,
			`{"additionalProperties":false,"properties":{"a":{"description":"d","items":{"maxLength":5,"minLength":1,"pattern":"^a","type":"string"},"maxItems":3,"minItems":1,"title":"T","type":"array"},"t":{"format":"date-time","type":"string"},"u":{"type":"string"}},"required":["a","t","u"],"type":"object"}`},
		{"numeric constraints kept",
			`{"type":"object","required":["n"],"properties":{"n":{"type":"number","minimum":0,"maximum":1,"exclusiveMinimum":-1,"exclusiveMaximum":2,"multipleOf":0.5}}}`,
			`{"additionalProperties":false,"properties":{"n":{"exclusiveMaximum":2,"exclusiveMinimum":-1,"maximum":1,"minimum":0,"multipleOf":0.5,"type":"number"}},"required":["n"],"type":"object"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StrictSchema(jsontext.Value(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// TestStrictSchemaRejects covers every conversion failure reason; Detail contains only keywords and JSON Pointers.
func TestStrictSchemaRejects(t *testing.T) {
	t.Parallel()
	deep := `{"type":"string"}`
	for range 11 {
		deep = `{"type":"object","required":["a"],"properties":{"a":` + deep + `}}`
	}
	many := make([]string, 5001)
	for i := range many {
		many[i] = `"p` + strings.Repeat("x", 0) + string(rune('a'+i%26)) + strings.Repeat("y", i/26) + `":{"type":"string"}`
	}
	for _, tc := range []struct {
		name, in, want string
	}{
		{"empty schema", `{"type":"object","properties":{"a":{}}}`, "empty schema is not supported at /properties/a"},
		{"true schema", `{"type":"object","properties":{"a":true}}`, "boolean schema is not supported at /properties/a"},
		{"false schema", `{"type":"object","properties":{"a":false}}`, "boolean schema is not supported at /properties/a"},
		{"allOf", `{"type":"object","properties":{"data":{"allOf":[{"type":"string"}]}}}`, "allOf is not supported at /properties/data"},
		{"oneOf", `{"type":"object","properties":{"a":{"oneOf":[{"type":"string"}]}}}`, "oneOf is not supported at /properties/a"},
		{"not", `{"type":"object","properties":{"a":{"not":{"type":"string"}}}}`, "not is not supported at /properties/a"},
		{"if", `{"type":"object","properties":{"a":{"if":{"type":"string"}}}}`, "if is not supported at /properties/a"},
		{"dependentRequired", `{"type":"object","dependentRequired":{"a":["b"]},"properties":{"a":{"type":"string"}}}`, "dependentRequired is not supported at the root"},
		{"patternProperties", `{"type":"object","patternProperties":{"^a":{"type":"string"}}}`, "patternProperties is not supported at the root"},
		{"propertyNames", `{"type":"object","propertyNames":{"pattern":"a"},"properties":{}}`, "propertyNames is not supported at the root"},
		{"minProperties", `{"type":"object","minProperties":1,"properties":{}}`, "minProperties is not supported at the root"},
		{"unevaluatedProperties", `{"type":"object","unevaluatedProperties":false,"properties":{}}`, "unevaluatedProperties is not supported at the root"},
		{"unlisted keyword", `{"type":"object","properties":{"a":{"type":"string","contentEncoding":"base64"}}}`, "contentEncoding is not supported at /properties/a"},
		{"external ref", `{"type":"object","properties":{"a":{"$ref":"http://x/y"}}}`, "$ref outside #/$defs is not supported at /properties/a"},
		{"root ref", `{"type":"object","properties":{"a":{"$ref":"#"}}}`, "$ref outside #/$defs is not supported at /properties/a"},
		{"additionalProperties true", `{"type":"object","additionalProperties":true,"properties":{}}`, "additionalProperties must be false at the root"},
		{"additionalProperties schema", `{"type":"object","additionalProperties":{"type":"string"}}`, "additionalProperties must be false at the root"},
		{"free object", `{"type":"object","properties":{"m":{"type":"object"}}}`, "object without properties is not supported at /properties/m"},
		{"mixed enum without type", `{"type":"object","properties":{"a":{"enum":["x",1]}}}`, "enum without type mixes value types at /properties/a"},
		{"root not object", `{"type":"array","items":{"type":"string"}}`, "root schema must be an object"},
		{"optional inside anyOf", `{"type":"object","required":["d"],"properties":{"d":{"anyOf":[{"type":"object","required":["k"],"properties":{"k":{"type":"string"},"o":{"type":"string"}}}]}}}`, "optional property inside anyOf is not supported at /properties/d/anyOf/0/properties/o"},
		{"depth", deep, "nesting deeper than 10 levels is not supported at "},
		{"properties limit", `{"type":"object","properties":{` + strings.Join(many, ",") + `}}`, "more than 5000 properties are not supported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := StrictSchema(jsontext.Value(tc.in))
			if err == nil || !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("expected invalid argument, got %v", err)
			}
			detail := errors.Describe(err).Detail
			if !strings.HasPrefix(detail, tc.want) {
				t.Fatalf("detail = %q, want prefix %q", detail, tc.want)
			}
		})
	}
}

// TestDropOptionalNulls removes only nulls that are optional and disallowed by the original schema, preserving number text, member order, and values with mismatched types.
func TestDropOptionalNulls(t *testing.T) {
	t.Parallel()
	const schema = `{"type":"object","required":["req","items"],"$defs":{"d":{"type":"object","required":["x"],"properties":{"x":{"type":"string"},"y":{"type":"string"}}}},"properties":{"req":{"type":["string","null"]},"opt":{"type":"string"},"nullok":{"type":["string","null"]},"enumnull":{"enum":["a",null]},"any":{"anyOf":[{"type":"string"}]},"items":{"type":"array","items":{"$ref":"#/$defs/d"}},"n":{"type":"number"}}}`
	for _, tc := range []struct {
		name, in, want string
	}{
		{"optional null deleted, order kept", `{"req":null,"opt":null,"nullok":null,"items":[]}`, `{"req":null,"nullok":null,"items":[]}`},
		{"enum with null kept", `{"req":"x","enumnull":null,"items":[]}`, `{"req":"x","enumnull":null,"items":[]}`},
		{"optional anyOf property null dropped", `{"req":"x","any":null,"items":[]}`, `{"req":"x","items":[]}`},
		{"items and defs recursed", `{"req":"x","items":[{"x":"a","y":null},{"x":"b"}]}`, `{"req":"x","items":[{"x":"a"},{"x":"b"}]}`},
		{"required null kept even if invalid", `{"req":"x","items":[{"x":null,"y":null}]}`, `{"req":"x","items":[{"x":null}]}`},
		{"type mismatch untouched", `{"req":"x","items":{"y":null},"opt":null}`, `{"req":"x","items":{"y":null}}`},
		{"number text and spacing preserved", `{"req":"x", "n":1.0000000000000001,"opt":null,"items":[],"extra":1e400}`, `{"req":"x","n":1.0000000000000001,"items":[],"extra":1e400}`},
		{"unchanged returns original text", `{ "req": "x",  "items": [] }`, `{ "req": "x",  "items": [] }`},
		{"invalid json returned as is", `{"req":null,`, `{"req":null,`},
		{"trailing value returned as is", `{"opt":null} {}`, `{"opt":null} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DropOptionalNulls(jsontext.Value(schema), tc.in); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
	if got := DropOptionalNulls(jsontext.Value(`not json`), `{"a":null}`); got != `{"a":null}` {
		t.Fatal("invalid schema must return text unchanged", got)
	}
}
