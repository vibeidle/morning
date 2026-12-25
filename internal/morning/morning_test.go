package morning

import (
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func loadConfig(t *testing.T) *conf.Config {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	defaults := &conf.Config{Home: t.TempDir()}
	cfg, err := confm.Decode[conf.Config](confm.WithEnvPrefix(defaults.EnvPrefix()), confm.WithSetDefault(defaults.SetDefaults), confm.WithEnvFiles())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Home = defaults.Home
	cfg.PluginAutoApprove = true
	accounttest.Configure(t, cfg)
	return cfg
}

func TestRunValidationAndBindFailure(t *testing.T) {
	t.Parallel()
	cfg := loadConfig(t)
	logs := filepath.Join(t.TempDir(), "logs")
	cfg.Log.Dir = logs
	cfg.HTTP.Addr = "invalid"
	if err := Run(t.Context(), *cfg); err == nil {
		t.Fatal("accepted invalid configuration")
	}
	if _, err := os.Stat(logs); !os.IsNotExist(err) {
		t.Fatal("created logs before validation")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg.HTTP.Addr = ln.Addr().String()
	if err := Run(t.Context(), *cfg); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("bind failure: %v", err)
	}
}

// TestHomeRuntimeFiles verifies that the default databases, service logs, and actual HTTP access logs use the prescribed directories.
func TestHomeRuntimeFiles(t *testing.T) {
	t.Parallel()
	cfg := loadConfig(t)
	logs, err := xlog.Open(cfg.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	logs.Service.Info().Msg("home-path-test")
	w := httptest.NewRecorder()
	app.http.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if w.Code != 200 {
		t.Fatalf("health response: %d %s", w.Code, w.Body)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join("db", "morning.db"):    "SQLite format 3",
		filepath.Join("logs", "service.log"): "home-path-test",
		filepath.Join("logs", "api.log"):     "/health",
	} {
		raw, err := os.ReadFile(filepath.Join(cfg.Home, path))
		if err != nil || !strings.Contains(string(raw), content) {
			t.Fatalf("missing runtime data in %s: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.Home, "morning.db")); !os.IsNotExist(err) {
		t.Fatalf("database still created in HOME root: %v", err)
	}
}
