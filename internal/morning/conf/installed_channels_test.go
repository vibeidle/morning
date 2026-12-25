package conf

import (
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestInstalledChannelEnvironment runs serially because it sets MORNING_HOME and MORNING_INSTALLED_CHANNELS.
func TestInstalledChannelEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MORNING_HOME", home)
	command := filepath.Join(home, "example-channel")
	input, err := json.Marshal([]map[string]any{{"name": "Example", "command": command, "args": []string{"--foreground", "literal $HOME"}, "dir": home, "channelType": "example", "accountID": "A", "enabled": true, "env": map[string]string{"EXAMPLE_LICENSE": "secret-value", "EMPTY": ""}}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, ".env")
	content := []byte("MORNING_INSTALLED_CHANNELS='" + string(input) + "'\n")
	if err := os.WriteFile(file, content, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := confm.Load[Config]()
	if err != nil || len(cfg.InstalledChannels) != 1 {
		t.Fatalf("installed Channel configuration did not load: %v", err)
	}
	entry := cfg.InstalledChannels[0]
	if entry.Command != command || entry.Dir != home || entry.Name != "Example" || entry.ChannelType != "example" || entry.AccountID != "A" || !entry.Enabled || len(entry.Args) != 2 || entry.Args[1] != "literal $HOME" || entry.Env["EXAMPLE_LICENSE"] != "secret-value" {
		t.Fatal("installed Channel fields changed while loading")
	}
	for _, empty := range []string{"[]", ""} {
		t.Setenv("MORNING_INSTALLED_CHANNELS", empty)
		cfg, err = confm.Load[Config]()
		if err != nil || len(cfg.InstalledChannels) != 0 {
			t.Fatalf("process environment did not clear file input: %v", err)
		}
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != string(content) {
		t.Fatal("configuration file was changed", err)
	}
}

func TestInstalledChannelValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field string
		edit        func(*InstalledChannelConfig)
	}{
		{"relative executable", "command", func(c *InstalledChannelConfig) { c.Command = "example-channel" }},
		{"missing directory", "dir", func(c *InstalledChannelConfig) { c.Dir = "" }},
		{"missing name", "name", func(c *InstalledChannelConfig) { c.Name = "" }},
		{"missing identity", "channelType", func(c *InstalledChannelConfig) { c.AccountID = "" }},
		{"NUL argument", "args", func(c *InstalledChannelConfig) { c.Args = []string{"secret-value\x00"} }},
		{"invalid environment", "env", func(c *InstalledChannelConfig) { c.Env = map[string]string{"secret-value=bad": "secret-value"} }},
		{"NUL environment", "env", func(c *InstalledChannelConfig) { c.Env = map[string]string{"KEY": "secret-value\x00"} }},
		{"reserved environment", "env", func(c *InstalledChannelConfig) { c.Env = map[string]string{"MORNING_CHANNEL_ADDRESS": "secret-value"} }},
		{"invalid transport", "transport", func(c *InstalledChannelConfig) { c.Transport = "secret-value" }},
		{"relative fileRoot", "fileRoot", func(c *InstalledChannelConfig) { c.FileRoot = "relative/files" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := InstalledChannelConfig{Name: "Example", Command: filepath.Join(t.TempDir(), "channel"), Dir: t.TempDir(), ChannelType: "example", AccountID: "A"}
			tc.edit(&entry)
			err := validateInstalledChannels([]InstalledChannelConfig{entry})
			report := errors.Describe(err)
			if !errors.Is(err, errors.ErrInvalidArgument) || len(report.Violations) != 1 || report.Violations[0].Path != "installed_channels[0]."+tc.field {
				t.Fatalf("missing field diagnostic: %+v", report)
			}
			if strings.Contains(err.Error(), "secret-value") || strings.Contains(report.Violations[0].Message, "secret-value") {
				t.Fatal("configuration error exposed input")
			}
		})
	}
	entry := InstalledChannelConfig{Name: "Example", Command: filepath.Join(t.TempDir(), "channel"), Dir: t.TempDir(), ChannelType: "example", AccountID: "A"}
	if err := validateInstalledChannels([]InstalledChannelConfig{entry}); err != nil {
		t.Fatal("valid disabled entry rejected", err)
	}
	stdioEntry := entry
	stdioEntry.Transport = "stdio"
	if err := validateInstalledChannels([]InstalledChannelConfig{stdioEntry}); err != nil {
		t.Fatal("valid stdio entry rejected", err)
	}
	for _, sameName := range []bool{true, false} {
		other := entry
		if sameName {
			other.AccountID = "B"
		} else {
			other.Name = "Other"
		}
		if err := validateInstalledChannels([]InstalledChannelConfig{entry, other}); err == nil {
			t.Fatal("duplicate name or identity accepted")
		}
	}
}

// TestInstalledChannelDecodeErrorsAreSafe runs serially because it sets MORNING_HOME and MORNING_INSTALLED_CHANNELS.
func TestInstalledChannelDecodeErrorsAreSafe(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	for _, raw := range []string{`[{"env":"secret-value`, `[{"enabled":"secret-value"}]`, `[{"env":{"secret-value":{"nested":true}}}]`, `[{"secret-value":true}]`, `null`} {
		t.Setenv("MORNING_INSTALLED_CHANNELS", raw)
		_, err := confm.Load[Config]()
		if !errors.Is(err, errors.ErrInvalidArgument) || strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("invalid input accepted or exposed: %v", err)
		}
	}
}
