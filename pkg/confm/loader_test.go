package confm_test

import (
	stderrors "errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"

	"github.com/vibeidle/morning/pkg/confm"
)

type appConfig struct {
	Home         string `mapstructure:"-"`
	Name         string `mapstructure:"name" validate:"required"`
	DatabasePath string `mapstructure:"database_path"`
	HTTP         struct {
		Port int `mapstructure:"port"`
	} `mapstructure:"http"`
}

func (*appConfig) ServiceName() string   { return "sample" }
func (*appConfig) EnvPrefix() string     { return "CONFM_APP_TEST" }
func (c *appConfig) SetHome(home string) { c.Home = home }
func (c *appConfig) SetDefaults(v *viper.Viper) {
	v.SetDefault("name", "default")
	v.SetDefault("database_path", filepath.Join(c.Home, "data", "sample.db"))
	v.SetDefault("http.port", 8080)
}
func (c *appConfig) Validate() error {
	if c.Home == "" || c.HTTP.Port < 1 || c.HTTP.Port > 65535 {
		return fmt.Errorf("invalid application configuration")
	}
	return nil
}

// TestLoadHomeBeforeDefaultsAndValidation runs serially because it sets CONFM_APP_TEST_HOME.
func TestLoadHomeBeforeDefaultsAndValidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CONFM_APP_TEST_HOME", home)
	t.Setenv("CONFM_APP_TEST_HTTP_PORT", "9090")
	t.Chdir(t.TempDir())
	writeFile(t, ".env", "CONFM_APP_TEST_NAME=wrong-cwd\n")
	path := filepath.Join(home, ".env")
	content := "CONFM_APP_TEST_NAME=home-file\nCONFM_APP_TEST_HTTP_PORT=7070\nCONFM_APP_TEST_HOME=/must-not-relocate\n"
	writeFile(t, path, content)
	cfg, err := confm.Load[appConfig]()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Home != home || cfg.DatabasePath != filepath.Join(home, "data", "sample.db") {
		t.Fatalf("HOME was not provided before defaults: %+v", cfg)
	}
	if cfg.Name != "home-file" || cfg.HTTP.Port != 9090 {
		t.Fatalf("unexpected application config: %+v", cfg)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != content {
		t.Fatal("configuration file modified")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 1 || entries[0].Name() != ".env" {
		t.Fatalf("load wrote runtime files: %v, %v", entries, err)
	}
}

// TestLoadMissingHomeAndExplicitEnvFiles runs serially because it sets CONFM_APP_TEST_HOME.
func TestLoadMissingHomeAndExplicitEnvFiles(t *testing.T) {
	home := filepath.Join(t.TempDir(), "not-created")
	t.Setenv("CONFM_APP_TEST_HOME", home)
	cfg, err := confm.Load[appConfig]()
	if err != nil || cfg.Home != home || cfg.Name != "default" {
		t.Fatalf("optional HOME/.env failed: %v, %v", cfg, err)
	}
	if _, err := os.Stat(home); !stderrors.Is(err, fs.ErrNotExist) {
		t.Fatal("Load created HOME")
	}
	path := filepath.Join(t.TempDir(), "explicit.env")
	writeFile(t, path, "CONFM_APP_TEST_NAME=explicit\n")
	cfg, err = confm.Load[appConfig](confm.WithEnvFiles(path))
	if err != nil || cfg.Name != "explicit" {
		t.Fatalf("explicit .env ignored: %v, %v", cfg, err)
	}
	if _, err := confm.Load[appConfig](confm.WithEnvFiles(path + ".missing")); !stderrors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing explicit file should fail: %v", err)
	}
	t.Setenv("CONFM_APP_TEST_NAME", "")
	if cfg, err := confm.Load[appConfig](); err == nil || cfg != nil {
		t.Fatal("required field not validated after empty override")
	}
	t.Setenv("CONFM_APP_TEST_NAME", "valid")
	t.Setenv("CONFM_APP_TEST_HTTP_PORT", "70000")
	if cfg, err := confm.Load[appConfig](); err == nil || cfg != nil {
		t.Fatal("application validator not called")
	}
}

// TestResolveHomeDir runs serially because it sets CONFM_RESOLVE_TEST_HOME.
func TestResolveHomeDir(t *testing.T) {
	const prefix = "CONFM_RESOLVE_TEST"
	t.Chdir(t.TempDir())
	t.Setenv(prefix+"_HOME", "relative-home")
	want, err := filepath.Abs("relative-home")
	if err != nil {
		t.Fatal(err)
	}
	got, err := confm.ResolveHomeDir(prefix, "sample")
	if err != nil || got != want {
		t.Fatalf("relative HOME = %q, %v", got, err)
	}
	t.Setenv(prefix+"_HOME", "")
	if _, err := confm.ResolveHomeDir(prefix, "sample"); err == nil {
		t.Fatal("empty HOME accepted")
	}
	for _, name := range []string{"", ".", "..", "../sample", `a\b`, "a/b"} {
		if _, err := confm.ResolveHomeDir(prefix, name); err == nil {
			t.Errorf("invalid service name %q accepted", name)
		}
	}
}

// TestResolveDefaultHomeDir runs serially because it sets HOME, USERPROFILE, home.
func TestResolveDefaultHomeDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("home", home)
	want := filepath.Join(home, ".sample")
	got, err := confm.ResolveHomeDir("", "sample")
	if err != nil || got != want {
		t.Fatalf("default HOME = %q, %v; want %q", got, err, want)
	}
	if _, err := os.Stat(want); !stderrors.Is(err, fs.ErrNotExist) {
		t.Fatalf("resolving HOME created the directory: %v", err)
	}
}

func TestEnsureDir(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	for range 2 {
		got, err := confm.EnsureDir(base, "data", "nested")
		if err != nil || got != filepath.Join(base, "data", "nested") {
			t.Fatalf("EnsureDir = %q, %v", got, err)
		}
		if info, err := os.Stat(got); err != nil || !info.IsDir() {
			t.Fatalf("runtime directory not created: %v, %v", info, err)
		}
	}
	file := filepath.Join(base, "file")
	writeFile(t, file, "keep")
	if _, err := confm.EnsureDir(file, "nested"); err == nil {
		t.Fatal("file treated as directory")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatal("existing file modified")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
