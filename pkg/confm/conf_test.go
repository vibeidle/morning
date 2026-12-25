package confm_test

import (
	"encoding/json"
	stderrors "errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestDecodeTypedDurationAndUntypedJSONNumbers(t *testing.T) {
	t.Parallel()
	type config struct {
		Timeout time.Duration
		Data    map[string]any
		Float   float64
	}
	cfg, err := confm.Decode[config](confm.WithEnvFiles(), confm.WithDisableEnv(true), confm.WithSetDefault(func(v *viper.Viper) {
		v.SetDefault("timeout", time.Second)
		v.SetDefault("data", `{"number":9007199254740993}`)
		v.SetDefault("float", float32(0.1))
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Timeout != time.Second || cfg.Data["number"] != json.Number("9007199254740993") {
		t.Fatalf("lost typed values: %+v", cfg)
	}
	if cfg.Float != float64(float32(0.1)) {
		t.Fatalf("changed float32 value during widening: %.20f", cfg.Float)
	}
}

func TestDecodeNumericDefaultsCheckRange(t *testing.T) {
	t.Parallel()
	overflow := int64(128)
	valid := int64(127)
	for _, tc := range []struct {
		name  string
		value any
		valid bool
	}{
		{"max", int64(127), true}, {"overflow", int64(128), false},
		{"pointer overflow", &overflow, false}, {"pointer max", &valid, true},
		{"unsigned overflow", uint64(math.MaxUint64), false},
		{"integral float", float64(127), true}, {"fraction", 1.5, false},
		{"float overflow", 128.0, false}, {"infinity", math.Inf(1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := confm.Decode[struct{ Small int8 }](confm.WithEnvFiles(), confm.WithDisableEnv(true), confm.WithSetDefault(func(v *viper.Viper) { v.SetDefault("small", tc.value) }))
			if (err == nil) != tc.valid {
				t.Fatalf("decoded=%v error=%v", cfg, err)
			}
			if tc.valid && cfg.Small != 127 {
				t.Fatalf("small=%d", cfg.Small)
			}
		})
	}
	_, err := confm.Decode[struct{ Small uint8 }](confm.WithEnvFiles(), confm.WithDisableEnv(true), confm.WithSetDefault(func(v *viper.Viper) { v.SetDefault("small", -1) }))
	if err == nil {
		t.Fatal("negative default accepted for unsigned field")
	}
	_, err = confm.Decode[struct{ Small float32 }](confm.WithEnvFiles(), confm.WithDisableEnv(true), confm.WithSetDefault(func(v *viper.Viper) { v.SetDefault("small", math.MaxFloat64) }))
	if err == nil {
		t.Fatal("overflow accepted for float32 field")
	}
}

func TestDecodeCopiesDefaultsInsideInterfaces(t *testing.T) {
	t.Parallel()
	type node struct {
		Values []string
		Next   *node
	}
	base := &node{Values: []string{"original"}}
	base.Next = base
	type numberPointer *int
	number := 7
	defaults := map[string]any{"nested": []string{"original"}, "node": base, "number": numberPointer(&number)}
	opts := []confm.Option{confm.WithEnvFiles(), confm.WithDisableEnv(true), confm.WithSetDefault(func(v *viper.Viper) { v.SetDefault("data", defaults) })}
	type config struct{ Data map[string]any }
	first, err := confm.Decode[config](opts...)
	if err != nil {
		t.Fatal(err)
	}
	first.Data["nested"].([]string)[0] = "changed"
	*first.Data["number"].(numberPointer) = 8
	if number != 7 {
		t.Fatal("named pointer shared with default")
	}
	firstNode := first.Data["node"].(*node)
	firstNode.Values[0] = "changed"
	if firstNode.Next != firstNode {
		t.Fatal("cycle was not preserved")
	}
	second, err := confm.Decode[config](opts...)
	if err != nil {
		t.Fatal(err)
	}
	if defaults["nested"].([]string)[0] != "original" || base.Values[0] != "original" || second.Data["nested"].([]string)[0] != "original" || second.Data["node"].(*node).Values[0] != "original" {
		t.Fatal("mutable defaults shared across loads")
	}
}

type ServerConfig struct {
	Host string `mapstructure:"host"`
	Port int    `mapstructure:"port"`
}

type richConfig struct {
	Server  ServerConfig      `mapstructure:"server"`
	Timeout time.Duration     `mapstructure:"timeout"`
	When    time.Time         `mapstructure:"when"`
	Tags    []string          `mapstructure:"tags"`
	Headers map[string]string `mapstructure:"headers"`
	Counts  map[string]int64  `mapstructure:"counts"`
	Enabled *bool             `mapstructure:"enabled"`
	Name    string            `mapstructure:"name"`
}

func defaults(v *viper.Viper) {
	v.SetDefault("server.host", "default-host")
	v.SetDefault("server.port", 8080)
	v.SetDefault("timeout", "1s")
	v.SetDefault("tags", []string{"default"})
	v.SetDefault("headers", map[string]string{"default": "yes"})
	v.SetDefault("name", "default")
}

// TestDecodeDefaultsFilesAndNestedEnvironment runs serially because it sets CFGM_SERVER_PORT.
func TestDecodeDefaultsFilesAndNestedEnvironment(t *testing.T) {
	first := filepath.Join(t.TempDir(), "first.env")
	second := filepath.Join(t.TempDir(), "second.env")
	writeFile(t, first, "CFGM_SERVER='{"+`"host":"file-host","port":7070`+"}'\nCFGM_TAGS='[\"file\"]'\nCFGM_NAME=first\n")
	writeFile(t, second, "CFGM_NAME=second\nCFGM_TIMEOUT=3s\n")
	t.Setenv("CFGM_SERVER_PORT", "9090")
	t.Setenv("CFGM_TIMEOUT", "250ms")
	t.Setenv("CFGM_HEADERS", "X-Token=synthetic=value,Locale=zh")
	t.Setenv("CFGM_COUNTS", `{"large":9007199254740993}`)
	t.Setenv("CFGM_ENABLED", "false")
	t.Setenv("CFGM_WHEN", "2026-09-19T12:00:00Z")
	before := os.Environ()
	cfg, err := confm.Decode[richConfig](confm.WithEnvFiles(first, second), confm.WithEnvPrefix("CFGM"), confm.WithSetDefault(defaults))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "file-host" || cfg.Server.Port != 9090 || cfg.Name != "second" || cfg.Timeout != 250*time.Millisecond {
		t.Fatalf("wrong precedence: %+v", cfg)
	}
	if !slices.Equal(cfg.Tags, []string{"file"}) || !reflect.DeepEqual(cfg.Headers, map[string]string{"X-Token": "synthetic=value", "Locale": "zh"}) {
		t.Fatalf("composite decoding lost values: %+v", cfg)
	}
	if cfg.Counts["large"] != 9007199254740993 || cfg.Enabled == nil || *cfg.Enabled || cfg.When.IsZero() {
		t.Fatalf("typed values lost: %+v", cfg)
	}
	if !slices.Equal(before, os.Environ()) {
		t.Fatal("process environment changed")
	}
}

// TestDecodeCompositeClearingAndStrictFailures runs serially because it sets CFGE_* and CFGB_* decoding inputs.
func TestDecodeCompositeClearingAndStrictFailures(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"CFGE_TAGS", ""}, {"CFGE_HEADERS", ""}, {"CFGE_NAME", ""},
	} {
		t.Setenv(tc.key, tc.value)
	}
	cfg, err := confm.Decode[richConfig](confm.WithEnvFiles(), confm.WithEnvPrefix("CFGE"), confm.WithSetDefault(defaults))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tags) != 0 || len(cfg.Headers) != 0 || cfg.Name != "" {
		t.Fatalf("empty did not replace defaults: %+v", cfg)
	}
	for _, tc := range []struct{ key, value string }{
		{"SERVER_PORT", ""}, {"SERVER_PORT", "synthetic-secret"}, {"TIMEOUT", "bad"},
		{"TAGS", "null"}, {"TAGS", "{}"}, {"TAGS", `["incomplete"`},
		{"HEADERS", "synthetic-secret"}, {"HEADERS", "a=1,a=2"}, {"HEADERS", "=value"},
		{"COUNTS", "a=1"}, {"COUNTS", `{"overflow":9223372036854775808}`},
		{"SERVER", "null"}, {"SERVER", "[]"}, {"SERVER", "{"}, {"SERVER", `{"unknown":"synthetic-secret"}`}, {"SERVER", `{"HOST":"a","host":"b"}`}, {"SERVER", `{"host.name":"invalid"}`},
	} {
		t.Run(tc.key+"/"+tc.value, func(t *testing.T) {
			t.Setenv("CFGB_"+tc.key, tc.value)
			cfg, err := confm.Decode[richConfig](confm.WithEnvFiles(), confm.WithEnvPrefix("CFGB"), confm.WithSetDefault(defaults))
			if err == nil || cfg != nil {
				t.Fatalf("accepted invalid input: %+v", cfg)
			}
			for cause := err; cause != nil; cause = stderrors.Unwrap(cause) {
				if strings.Contains(cause.Error(), "synthetic-secret") {
					t.Fatal("configuration value leaked")
				}
			}
		})
	}
}

// TestDecodeParentObjectsAndSnapshots runs serially because it sets CFGP_SERVER.
func TestDecodeParentObjectsAndSnapshots(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	writeFile(t, path, "CFGP_SERVER_HOST=file\n")
	t.Setenv("CFGP_SERVER", `{"port":9001}`)
	t.Setenv("CFGP_SERVER_PORT", "9002")
	opts := []confm.Option{confm.WithEnvFiles(path), confm.WithEnvPrefix("CFGP"), confm.WithSetDefault(defaults)}
	cfg, err := confm.Decode[richConfig](opts...)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "file" || cfg.Server.Port != 9002 {
		t.Fatalf("parent/child merge: %+v", cfg.Server)
	}
	cfg.Headers["default"] = "changed"
	cfg.Tags[0] = "changed"
	t.Setenv("CFGP_SERVER_PORT", "9003")
	next, err := confm.Decode[richConfig](opts...)
	if err != nil {
		t.Fatal(err)
	}
	if next.Headers["default"] != "yes" || next.Tags[0] != "default" || next.Server.Port != 9003 || cfg.Server.Port != 9002 {
		t.Fatal("loads shared mutable state")
	}
	t.Setenv("CFGP_SERVER", "")
	t.Setenv("CFGP_SERVER_PORT", "9004")
	cleared, err := confm.Decode[richConfig](opts...)
	if err != nil || cleared.Server.Host != "" || cleared.Server.Port != 9004 {
		t.Fatalf("empty parent then child override: %+v, %v", cleared, err)
	}
}

// TestDecodeSquashedPointersAndMissingDefaults runs serially because it sets CFGS_HOST.
func TestDecodeSquashedPointersAndMissingDefaults(t *testing.T) {
	type config struct {
		CommonFields `mapstructure:",squash"`
		Server       *ServerConfig `mapstructure:"server"`
		Name         string        `mapstructure:",omitempty"`
		Ignored      string        `mapstructure:"-"`
	}
	t.Setenv("CFGS_HOST", "embedded")
	t.Setenv("CFGS_SERVER_PORT", "8010")
	t.Setenv("CFGS_NAME", "no-default-needed")
	t.Setenv("CFGS_IGNORED", "ignored")
	cfg, err := confm.Decode[config](confm.WithEnvFiles(), confm.WithEnvPrefix("CFGS"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "embedded" || cfg.Server == nil || cfg.Server.Port != 8010 || cfg.Name != "no-default-needed" || cfg.Ignored != "" {
		t.Fatalf("field discovery failed: %+v", cfg)
	}
	cfg, err = confm.Decode[config](confm.WithEnvFiles(), confm.WithEnvPrefix("CFGS"), confm.WithDisableEnv(true))
	if err != nil || cfg.Host != "" || cfg.Server != nil {
		t.Fatalf("environment not disabled: %+v, %v", cfg, err)
	}
}

func TestDecodeRejectsEnvironmentKeyCollision(t *testing.T) {
	t.Parallel()
	type config struct {
		Flat   string       `mapstructure:"server_host"`
		Server ServerConfig `mapstructure:"server"`
	}
	if _, err := confm.Decode[config](confm.WithEnvFiles()); err == nil {
		t.Fatal("ambiguous environment mapping accepted")
	}
	if _, err := confm.Decode[int](confm.WithEnvFiles()); err == nil {
		t.Fatal("non-struct target accepted")
	}
}

func ExampleDecode() {
	cfg, err := confm.Decode[struct{ Port int }](
		confm.WithEnvFiles(),
		confm.WithDisableEnv(true),
		confm.WithSetDefault(func(v *viper.Viper) { v.SetDefault("port", 8080) }),
	)
	if err != nil {
		panic(err)
	}
	fmt.Println(cfg.Port)
	// Output: 8080
}

// TestExplicitEmptyObjectStillValidatesRequiredChildren runs serially because it sets CFGC_CREDENTIAL.
func TestExplicitEmptyObjectStillValidatesRequiredChildren(t *testing.T) {
	type credential struct {
		Token string `mapstructure:"token" validate:"required"`
	}
	type config struct {
		Credential *credential `mapstructure:"credential"`
	}
	opts := []confm.Option{confm.WithEnvFiles(), confm.WithEnvPrefix("CFGC")}
	cfg, err := confm.Decode[config](opts...)
	if err != nil || cfg.Credential != nil {
		t.Fatalf("optional pointer: %+v, %v", cfg, err)
	}
	t.Setenv("CFGC_CREDENTIAL", "{}")
	if cfg, err := confm.Decode[config](opts...); err == nil || cfg != nil {
		t.Fatal("provided empty object bypassed required child")
	}
}

// TestDecodePreservesStructDefaultsOnPartialOverride runs serially because it sets CFGD_SERVER and CFGD_SERVER_PORT.
func TestDecodePreservesStructDefaultsOnPartialOverride(t *testing.T) {
	for _, input := range []struct{ key, value string }{
		{"CFGD_SERVER_PORT", "8081"},
		{"CFGD_SERVER", `{"port":8081}`},
	} {
		t.Run(input.key, func(t *testing.T) {
			t.Setenv(input.key, input.value)
			cfg, err := confm.Decode[richConfig](confm.WithEnvFiles(), confm.WithEnvPrefix("CFGD"),
				confm.WithSetDefault(func(v *viper.Viper) {
					v.SetDefault("server", &ServerConfig{Host: "default", Port: 8080})
				}))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.Host != "default" || cfg.Server.Port != 8081 {
				t.Fatalf("partial override lost defaults: %+v", cfg.Server)
			}
		})
	}
}

func TestDecodeRejectsUnexportedSquashedPointer(t *testing.T) {
	t.Parallel()
	type hidden struct{ Key string }
	type config struct {
		*hidden `mapstructure:",squash"`
		Name    string
	}
	if _, err := confm.Decode[config](confm.WithEnvFiles()); err == nil {
		t.Fatal("unsafe squash field accepted")
	}
	type ignored struct {
		*hidden `mapstructure:"-,squash"`
	}
	if _, err := confm.Decode[ignored](confm.WithEnvFiles()); err == nil {
		t.Fatal("ignored tag bypassed squash validation")
	}
}

func TestDecodeStructDefaultsAreIndependent(t *testing.T) {
	t.Parallel()
	type item struct {
		Values map[string]string
		Tags   []string
	}
	type config struct {
		Item  item
		Items []item
	}
	base := item{Values: map[string]string{"key": "original"}, Tags: []string{"original"}}
	opts := []confm.Option{confm.WithEnvFiles(), confm.WithDisableEnv(true), confm.WithSetDefault(func(v *viper.Viper) {
		v.SetDefault("item", base)
		v.SetDefault("items", []item{base})
	})}
	first, err := confm.Decode[config](opts...)
	if err != nil {
		t.Fatal(err)
	}
	first.Item.Values["key"] = "changed"
	first.Item.Tags[0] = "changed"
	first.Items[0].Values["key"] = "changed"
	first.Items[0].Tags[0] = "changed"
	second, err := confm.Decode[config](opts...)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []item{base, second.Item, second.Items[0]} {
		if got.Values["key"] != "original" || got.Tags[0] != "original" {
			t.Fatalf("loads shared caller defaults: %+v", got)
		}
	}
}

// TestDecodeNestedDefaultsPreserveOpaqueValues runs serially because it sets CFGN_GROUP_SERVER_PORT.
func TestDecodeNestedDefaultsPreserveOpaqueValues(t *testing.T) {
	type group struct {
		*CommonFields `mapstructure:",squash"`
		Server        *ServerConfig     `mapstructure:"server"`
		When          time.Time         `mapstructure:"when"`
		Headers       map[string]string `mapstructure:"headers"`
	}
	type config struct {
		Group group `mapstructure:"group"`
	}
	when := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	base := group{&CommonFields{Host: "outer"}, &ServerConfig{Host: "inner", Port: 8080}, when, map[string]string{"X-Key": "value"}}
	t.Setenv("CFGN_GROUP_SERVER_PORT", "8081")
	cfg, err := confm.Decode[config](confm.WithEnvFiles(), confm.WithEnvPrefix("CFGN"), confm.WithSetDefault(func(v *viper.Viper) {
		v.SetDefault("group", base)
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Group.Host != "outer" || cfg.Group.Server.Host != "inner" || cfg.Group.Server.Port != 8081 || !cfg.Group.When.Equal(when) || cfg.Group.Headers["X-Key"] != "value" {
		t.Fatalf("nested defaults lost: %+v", cfg.Group)
	}
	if base.Server.Port != 8080 {
		t.Fatal("caller defaults mutated")
	}
}

// TestDecodeReadOnlyJSONInput runs serially because it sets CFGJ_SERVER_PORT.
func TestDecodeReadOnlyJSONInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	const content = `{"server":{"port":8081},"name":"json","counts":{"large":9007199254740993}}`
	writeFile(t, path, content)
	env := filepath.Join(t.TempDir(), ".env")
	writeFile(t, env, "CFGJ_NAME=file\n")
	t.Setenv("CFGJ_SERVER_PORT", "8082")
	opts := []confm.Option{confm.WithConfigFile(path), confm.WithEnvFiles(env), confm.WithEnvPrefix("CFGJ"), confm.WithSetDefault(defaults)}
	cfg, err := confm.Decode[richConfig](opts...)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "default-host" || cfg.Server.Port != 8082 || cfg.Name != "file" || cfg.Counts["large"] != 9007199254740993 {
		t.Fatalf("JSON precedence or precision: %+v", cfg)
	}
	cfg.Name = "changed"
	data, err := os.ReadFile(path)
	if err != nil || string(data) != content {
		t.Fatal("input file modified")
	}
	for _, input := range []string{"null", "[]", "{", `{"unknown":"synthetic-secret"}`, `{"server":{"port":"synthetic-secret"}}`} {
		writeFile(t, path, input)
		_, err := confm.Decode[richConfig](confm.WithConfigFile(path), confm.WithEnvFiles(), confm.WithDisableEnv(true))
		if err == nil || strings.Contains(err.Error(), "synthetic-secret") {
			t.Fatalf("invalid JSON input: %v", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := confm.Decode[richConfig](opts...); !stderrors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing explicit file: %v", err)
	}
	if _, err := os.Stat(path); !stderrors.Is(err, os.ErrNotExist) {
		t.Fatal("missing file created")
	}
}

func TestRequiredFieldsHaveActionableSafeReport(t *testing.T) {
	t.Parallel()
	type requiredConfig struct {
		Port int `mapstructure:"port" validate:"required"`
	}
	_, err := confm.Decode[requiredConfig](confm.WithDisableEnv(true), confm.WithEnvFiles())
	if err == nil {
		t.Fatal("missing field accepted")
	}
	r := errors.Describe(err)
	if len(r.Violations) != 1 || r.Violations[0].Path != "port" || r.Violations[0].Code != "required" || !strings.Contains(r.Text(), "nonzero") {
		t.Fatalf("report=%+v", r)
	}
}

func TestDecodeReportNamesSchemaFieldsWithoutValues(t *testing.T) {
	t.Parallel()
	type config struct {
		Port   int            `mapstructure:"port"`
		Counts map[string]int `mapstructure:"counts"`
	}
	const secret = "synthetic-secret"
	_, err := confm.Decode[config](confm.WithEnvFiles(), confm.WithDisableEnv(true), confm.WithSetDefault(func(v *viper.Viper) {
		v.Set("port", secret)
		v.Set("counts", map[string]any{secret: secret})
	}))
	if err == nil {
		t.Fatal("accepted invalid values")
	}
	r := errors.Describe(err)
	paths := map[string]bool{}
	for _, v := range r.Violations {
		paths[v.Path] = true
	}
	if !paths["port"] || !paths["counts"] || strings.Contains(r.Text(), secret) || strings.Contains(err.Error(), secret) {
		t.Fatalf("unsafe or unhelpful report: %+v", r)
	}
}
