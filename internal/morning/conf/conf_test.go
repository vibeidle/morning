package conf

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestLoadDefaultsAndPrecedence runs serially because it sets MORNING_HOME.
func TestLoadDefaultsAndPrecedence(t *testing.T) {
	home := filepath.Join(t.TempDir(), "missing")
	t.Setenv("MORNING_HOME", home)
	cfg, err := confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Home != home || cfg.HTTP.Addr != "127.0.0.1:5031" || cfg.HTTP.ShutdownTimeoutSeconds != 10 || cfg.HTTP.WriteTimeoutSeconds != 40 || cfg.Channel.CallTimeoutSeconds != 30 || cfg.Execution.RunTimeoutSeconds != 0 || cfg.Log.Dir != filepath.Join(home, "logs") {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	t.Setenv("MORNING_EXECUTION_RUN_TIMEOUT_SECONDS", "60")
	if cfg, err = confm.Load[Config](); err != nil || cfg.Execution.RunTimeoutSeconds != 60 {
		t.Fatalf("run timeout override: %+v, %v", cfg.Execution, err)
	}
	t.Setenv("MORNING_EXECUTION_RUN_TIMEOUT_SECONDS", "1800")
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("loading created HOME: %v", err)
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, ".env")
	data := []byte("MORNING_HTTP_ADDR=127.0.0.1:8090\nMORNING_HTTP_SHUTDOWN_TIMEOUT_SECONDS=2\n")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MORNING_HTTP_ADDR", "[::1]:8091")
	cfg, err = confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.Addr != "[::1]:8091" || cfg.HTTP.ShutdownTimeoutSeconds != 2 {
		t.Fatalf("precedence: %+v", cfg.HTTP)
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != string(data) {
		t.Fatalf("configuration changed: %q, %v", after, err)
	}
	for _, dir := range []string{filepath.Join(t.TempDir(), "custom-logs"), ""} {
		t.Setenv("MORNING_LOG_DIR", dir)
		cfg, err = confm.Load[Config]()
		if err != nil || cfg.Log.Dir != dir {
			t.Fatalf("explicit log directory override: %v", err)
		}
	}
}

// TestRunTimeoutRejectsDurationOverflow verifies: Total timeout seconds must convert to time.Duration; reject overflow before startup.
func TestRunTimeoutRejectsDurationOverflow(t *testing.T) {
	t.Parallel()
	base := Config{}
	base.Execution.MaxConcurrent = 1
	base.Execution.MaxParallel = 1
	base.Database.Backend = "sqlite"
	base.HTTP = baseconf.HTTPConfig{Addr: "127.0.0.1:5031", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 40, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 10, MaxHeaderBytes: 1024}
	base.Auth = baseconf.AuthConfig{CookieName: "morning_session"}
	base.Channel = ChannelConfig{MaxConnections: 256, CallTimeoutSeconds: 30, ToolTimeoutMaxSeconds: 600, ToolCallRetentionDays: 7, ToolCallRetentionCount: 100000}
	base.Execution.RunTimeoutSeconds = maxRunTimeoutSeconds
	if err := base.Validate(); err != nil {
		t.Fatalf("maximum run timeout rejected: %v", err)
	}
	base.Execution.RunTimeoutSeconds = maxRunTimeoutSeconds + 1
	if err := base.Validate(); err == nil || !strings.Contains(err.Error(), "run timeout") {
		t.Fatalf("overflowing run timeout accepted: %v", err)
	}
	base.Execution.RunTimeoutSeconds = -1
	if err := base.Validate(); err == nil || !strings.Contains(err.Error(), "run timeout") {
		t.Fatalf("negative run timeout accepted: %v", err)
	}
}

// TestInvalidConfiguration runs serially because it sets MORNING_HOME.
func TestInvalidConfiguration(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	for _, tc := range []struct{ key, value, path string }{
		{"MORNING_HTTP_ADDR", "", "http.addr"},
		{"MORNING_HTTP_ADDR", "localhost:65536", "http.addr"},
		{"MORNING_HTTP_READ_HEADER_TIMEOUT_SECONDS", "0", "http.read_header_timeout_seconds"},
		{"MORNING_HTTP_SHUTDOWN_TIMEOUT_SECONDS", "-1", "http.shutdown_timeout_seconds"},
		{"MORNING_HTTP_IDLE_TIMEOUT_SECONDS", "secret-value", "http.idle_timeout_seconds"},
		{"MORNING_HTTP_IDLE_TIMEOUT_SECONDS", "5s", "http.idle_timeout_seconds"},
		{"MORNING_HTTP_IDLE_TIMEOUT_SECONDS", "2147483648", "http.idle_timeout_seconds"},
		{"MORNING_HTTP_MAX_HEADER_BYTES", "0", "http.max_header_bytes"},
		{"MORNING_AUTH_COOKIE_NAME", "invalid name", "auth.cookie_name"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := confm.Load[Config]()
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("expected invalid argument, got %v", err)
			}
			r := errors.Describe(err)
			if len(r.Violations) == 0 || r.Violations[0].Path != tc.path {
				t.Fatalf("missing field diagnostic: %+v", r)
			}
		})
	}
}

// TestExplicitEnvFile runs serially because it sets MORNING_HOME.
func TestExplicitEnvFile(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "runtime.env")
	if err := os.WriteFile(file, []byte("MORNING_HTTP_ADDR=127.0.0.1:0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := confm.Load[Config](confm.WithEnvFiles(file))
	if err != nil || cfg.HTTP.Addr != "127.0.0.1:0" {
		t.Fatalf("explicit file: %+v, %v", cfg, err)
	}
	for _, path := range []string{"", file + ".missing"} {
		if _, err := confm.Load[Config](confm.WithEnvFiles(path)); err == nil {
			t.Fatalf("accepted missing explicit file %q", path)
		}
	}
	if err := os.WriteFile(file, []byte("MORNING_HTTP_ADDR='unterminated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := confm.Load[Config](confm.WithEnvFiles(file)); err == nil {
		t.Fatal("accepted malformed file")
	}
}

// TestChannelToolConfiguration runs serially because it sets MORNING_HOME.
func TestChannelToolConfiguration(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	defaults, err := confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if defaults.Channel.ToolTimeoutMaxSeconds != 600 || defaults.Channel.ToolCallRetentionDays != 7 || defaults.Channel.ToolCallRetentionCount != 100000 {
		t.Fatalf("unexpected tool defaults: %+v", defaults.Channel)
	}
	for _, test := range []struct {
		name string
		edit func(*Config)
	}{
		{"default over 300", func(config *Config) { config.Channel.CallTimeoutSeconds = 301 }},
		{"maximum below default", func(config *Config) { config.Channel.ToolTimeoutMaxSeconds = 29 }},
		{"maximum over 3600", func(config *Config) { config.Channel.ToolTimeoutMaxSeconds = 3601 }},
		{"zero retention days", func(config *Config) { config.Channel.ToolCallRetentionDays = 0 }},
		{"retention days over 365", func(config *Config) { config.Channel.ToolCallRetentionDays = 366 }},
		{"retention count below 1000", func(config *Config) { config.Channel.ToolCallRetentionCount = 999 }},
		{"retention count over 10000000", func(config *Config) { config.Channel.ToolCallRetentionCount = 10000001 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := *defaults
			test.edit(&config)
			if err := config.Validate(); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("invalid configuration accepted: %v", err)
			}
		})
	}
	defaults.Channel.CallTimeoutSeconds = 300
	defaults.Channel.ToolTimeoutMaxSeconds = 3600
	if err := defaults.Validate(); err != nil {
		t.Fatalf("valid independent write and call timeouts rejected: %v", err)
	}
}

// TestGeneratedSigningDefaults verifies startup does not require manually supplied secrets.
// It runs serially because it sets MORNING_HOME.
func TestGeneratedSigningDefaults(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	cfg, err := confm.Load[Config]()
	if err != nil || cfg.JWT.PrivateKey != "" {
		t.Fatal("default configuration requires manually generated secrets", err)
	}
}

func TestJWTConfigurationInputs(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	t.Run("standalone", func(t *testing.T) {
		t.Setenv("MORNING_JWT_ISSUER", "fixture-issuer")
		cfg, err := confm.Load[Config]()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.JWT.Issuer != "fixture-issuer" {
			t.Fatalf("standalone issuer = %q", cfg.JWT.Issuer)
		}
		t.Setenv("MORNING_JWT_FIXTURE_UNKNOWN", "ignored")
		t.Setenv("MORNING_JWT_COOKIE_NAME", "ignored_cookie")
		t.Setenv("MORNING_JWT_PUBLIC_KEY", "ignored_key")
		withUnknown, err := confm.Load[Config]()
		if err != nil || !reflect.DeepEqual(withUnknown.JWT, cfg.JWT) {
			t.Fatalf("unknown standalone variable changed JWT configuration: %v", err)
		}
	})
	for _, source := range []string{"environment object", "file object"} {
		t.Run(source, func(t *testing.T) {
			load := func(object string) (*Config, error) {
				t.Helper()
				if source == "environment object" {
					t.Setenv("MORNING_JWT", object)
					return confm.Load[Config]()
				}
				path := filepath.Join(t.TempDir(), "config.json")
				if err := os.WriteFile(path, []byte(`{"jwt":`+object+`}`), 0o600); err != nil {
					t.Fatal(err)
				}
				return confm.Load[Config](confm.WithConfigFile(path))
			}
			cfg, err := load(`{"issuer":"fixture-issuer"}`)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.JWT.Issuer != "fixture-issuer" {
				t.Fatalf("object issuer = %q", cfg.JWT.Issuer)
			}
			for _, rejected := range []string{
				`{"issuer":"fixture-issuer","fixture_unknown":true}`,
				`{"issuer":"fixture-issuer","public_key":"abc"}`,
				`{"issuer":"fixture-issuer","cookie_name":"bad"}`,
			} {
				if _, err := load(rejected); !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("accepted rejected JWT field %s: %v", rejected, err)
				}
			}
		})
	}
}

// TestAdministratorKeyConfiguration runs serially because it sets MORNING_HOME and administrator credentials in the environment.
func TestAdministratorKeyConfiguration(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	t.Setenv("MORNING_ADMIN_KEY", "")
	cfg, err := confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminKey != "" {
		t.Fatal("administrator key must be empty by default")
	}
	t.Setenv("MORNING_ADMIN_KEY", "synthetic-admin-key")
	cfg, err = confm.Load[Config]()
	if err != nil || cfg.AdminKey != "synthetic-admin-key" {
		t.Fatalf("administrator override: %v", err)
	}
}

// TestLogConfigurationInputs runs serially because it sets MORNING_HOME and log environment variables.
func TestLogConfigurationInputs(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	t.Run("environment variables", func(t *testing.T) {
		customDir := filepath.Join(t.TempDir(), "custom-logs")
		t.Setenv("MORNING_LOG_DIR", customDir)
		t.Setenv("MORNING_LOG_MAX_SIZE_MB", "25")
		t.Setenv("MORNING_LOG_MAX_DAYS", "14")
		cfg, err := confm.Load[Config]()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Log.Dir != customDir || cfg.Log.MaxSizeMB != 25 || cfg.Log.MaxDays != 14 {
			t.Fatalf("unexpected log config from env: %+v", cfg.Log)
		}
		t.Setenv("MORNING_LOG_DIR", "")
		cfg, err = confm.Load[Config]()
		if err != nil || cfg.Log.Dir != "" {
			t.Fatalf("empty MORNING_LOG_DIR should keep stderr dual-stream mode: %+v, %v", cfg.Log, err)
		}
	})
	t.Run("config json", func(t *testing.T) {
		customDir := filepath.Join(t.TempDir(), "json-logs")
		path := filepath.Join(t.TempDir(), "config.json")
		raw := `{"log":{"dir":` + `"` + filepath.ToSlash(customDir) + `"` + `,"max_size_mb":32,"max_days":15}}`
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := confm.Load[Config](confm.WithConfigFile(path))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Log.Dir != filepath.ToSlash(customDir) || cfg.Log.MaxSizeMB != 32 || cfg.Log.MaxDays != 15 {
			t.Fatalf("unexpected log config from config.json: %+v", cfg.Log)
		}
		for _, rejected := range []string{
			`{"log":{"logDir":"/tmp"}}`,
			`{"log":{"maxSizeMB":10}}`,
			`{"log":{"maxDays":3}}`,
		} {
			badPath := filepath.Join(t.TempDir(), "bad.json")
			if err := os.WriteFile(badPath, []byte(rejected), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := confm.Load[Config](confm.WithConfigFile(badPath)); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("accepted legacy log key %s: %v", rejected, err)
			}
		}
	})
}

// An explicit default address still belongs to the deployment, including nested JSON input.
func TestHTTPAddressOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		explicit    bool
	}{
		{"default", "", false},
		{"env file default", "MORNING_HTTP_ADDR=127.0.0.1:5031\n", true},
		{"parent JSON", "MORNING_HTTP='{" + `"addr":"127.0.0.1:5031"` + "}'\n", true},
		{"other HTTP field", "MORNING_HTTP='{" + `"idle_timeout_seconds":20` + "}'\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input.env")
			if err := os.WriteFile(path, []byte(tc.input), 0600); err != nil {
				t.Fatal(err)
			}
			defaults := Config{}
			cfg, err := confm.Decode[Config](confm.WithEnvPrefix("MORNING"), confm.WithDisableEnv(true), confm.WithSetDefault(defaults.SetDefaults), confm.WithEnvFiles(path))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.HTTPAddrExplicit != tc.explicit {
				t.Fatalf("explicit = %v, want %v", cfg.HTTPAddrExplicit, tc.explicit)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			if cfg.HTTPAddrExplicit != tc.explicit {
				t.Fatal("validation changed ownership")
			}
		})
	}
}

// TestRemovedBudgetEnvVarIgnored verifies that removed execution.background_budget_tokens_per_hour
// env settings do not break config loading.
func TestRemovedBudgetEnvVarIgnored(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	t.Setenv("MORNING_EXECUTION_BACKGROUND_BUDGET_TOKENS_PER_HOUR", "500000")
	cfg, err := confm.Load[Config]()
	if err != nil {
		t.Fatalf("Load with removed budget env var failed: %v", err)
	}
	if cfg.Execution.MaxConcurrent <= 0 {
		t.Fatalf("unexpected defaults: %+v", cfg.Execution)
	}
}

func TestPluginAutoApproveStartupConfiguration(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	cfg, err := confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PluginAutoApprove {
		t.Fatal("PluginAutoApprove must default to false")
	}
	t.Setenv("MORNING_PLUGIN_AUTO_APPROVE", "1")
	cfg, err = confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PluginAutoApprove {
		t.Fatal("MORNING_PLUGIN_AUTO_APPROVE=1 did not enable PluginAutoApprove")
	}
	t.Setenv("MORNING_PLUGIN_AUTO_APPROVE", "false")
	cfg, err = confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PluginAutoApprove {
		t.Fatal("MORNING_PLUGIN_AUTO_APPROVE=false must disable PluginAutoApprove")
	}
}

func TestPluginCatalogConfiguration(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	t.Setenv("MORNING_PLUGIN_CATALOG", "off")
	cfg, err := confm.Load[Config]()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PluginCatalog != "off" {
		t.Fatalf("PluginCatalog=%q, want off", cfg.PluginCatalog)
	}
}
