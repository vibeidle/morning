package confm_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/confm"
)

type CommonFields struct {
	Host string `mapstructure:"host"`
}
type NestedFields struct {
	Port int `mapstructure:"port"`
}

func TestGetStructKeys(t *testing.T) {
	t.Parallel()
	type config struct {
		CommonFields `mapstructure:",squash"`
		Nested       *NestedFields `mapstructure:"nested"`
		Other        NestedFields  `mapstructure:"other"`
		Named        CommonFields  `mapstructure:"named,nosquash"`
		Name         string        `mapstructure:",omitempty"`
		Ignored      string        `mapstructure:"-"`
		//lint:ignore U1000 The unexported field verifies reflection traversal ignores it; retain this test input.
		private  string
		When     time.Time         `mapstructure:"when"`
		Headers  map[string]string `mapstructure:"headers"`
		Children []NestedFields    `mapstructure:"children"`
	}
	got, err := confm.GetStructKeys(reflect.TypeFor[*config](), "mapstructure", "squash")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"host", "nested.port", "other.port", "named.host", "name", "when", "headers", "children"}
	if !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

func TestGetStructKeysRejectsUnsafeSchemas(t *testing.T) {
	t.Parallel()
	type recursive struct {
		Next *recursive `mapstructure:"next"`
	}
	type pointer *pointer
	type duplicate struct {
		CommonFields `mapstructure:",squash"`
		Host         string `mapstructure:"host"`
	}
	type badSquash struct {
		Text string `mapstructure:",squash"`
	}
	type dotted struct {
		Text string `mapstructure:"a.b"`
	}
	for _, typ := range []reflect.Type{nil, reflect.TypeFor[int](), reflect.TypeFor[recursive](), reflect.TypeFor[pointer](), reflect.TypeFor[duplicate](), reflect.TypeFor[badSquash](), reflect.TypeFor[dotted]()} {
		if keys, err := confm.GetStructKeys(typ, "mapstructure", "squash"); err == nil {
			t.Errorf("accepted schema %v with keys %v", typ, keys)
		}
	}
}

func TestRequiredFields(t *testing.T) {
	t.Parallel()
	type credentials struct {
		Token string `mapstructure:"token" validate:"required"`
	}
	type config struct {
		Name     string       `mapstructure:"name" validate:"required"`
		Optional *credentials `mapstructure:"optional"`
		Required *credentials `mapstructure:"required" validate:"required"`
		Enabled  *bool        `mapstructure:"enabled" validate:"required"`
		Ignored  string       `mapstructure:"-" validate:"required"`
		//lint:ignore U1000 The unexported field verifies required checks do not access it; retain this test input.
		private string `validate:"required"`
	}
	cfg := config{Enabled: new(false)}
	if got := confm.ValidateMissingRequiredKeys(&cfg, "mapstructure", "squash"); !slices.Equal(got, []string{"name", "required"}) {
		t.Fatalf("missing = %v", got)
	}
	cfg.Name = "ok"
	cfg.Required = &credentials{Token: "synthetic"}
	cfg.Optional = &credentials{}
	if got := confm.ValidateMissingRequiredKeys(cfg, "mapstructure", "squash"); !slices.Equal(got, []string{"optional.token"}) {
		t.Fatalf("missing = %v", got)
	}
	if got := confm.ValidateMissingRequiredKeys(nil, "mapstructure", "squash"); len(got) != 0 {
		t.Fatal(got)
	}
	type node struct {
		Next *node
		Name string `validate:"required"`
	}
	cycle := &node{Name: "ok"}
	cycle.Next = cycle
	if got := confm.ValidateMissingRequiredKeys(cycle, "mapstructure", "squash"); len(got) != 0 {
		t.Fatal(got)
	}
}
