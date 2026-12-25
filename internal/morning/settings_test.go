package morning

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/conf"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestGeneratedSettingsAndSigningRestart verifies default keys, cookies, Channel sessions, and which changes require restart.
func TestGeneratedSettingsAndSigningRestart(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		cfg := loadConfig(t)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		cfg.JWT.PrivateKey = ""
		cfg.Auth.CookieName = "operator_session"
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { app.Close() })
		var cookie *http.Cookie
		var reg morninghttp.RegistrationResp
		request := func(method, path, body, bearer, finger, origin string, want int) jsontext.Value {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			if origin != "" {
				r.Header.Set("Origin", origin)
			}
			if bearer != "" {
				r.Header.Set("Authorization", "Bearer "+bearer)
			}
			if finger != "" {
				r.Header.Set("X-Finger", finger)
				r.Header.Set("X-Channel-ID", reg.ChannelID)
			}
			if cookie != nil {
				r.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, want, w.Body)
			}
			if path == "/api/v1/login" && want == 200 {
				cookies := w.Result().Cookies()
				if len(cookies) != 1 || cookies[0].Name != "operator_session" {
					t.Fatal("login did not set the configured authentication cookie")
				}
				cookie = cookies[0]
			}
			if strings.HasPrefix(path, "/api/v1/system-settings") && want == 200 && w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("settings response is cacheable")
			}
			var envelope struct {
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			return envelope.Data
		}
		const origin = "http://example.com"
		request("POST", "/api/v1/login", `{"key":"test-admin-key"}`, "", "", origin, 200)
		var fixtureKey morninghttp.APIKeyResp
		if err := json.Unmarshal(request("POST", "/api/v1/apikeys", `{"name":"fixture"}`, "", "", origin, 201), &fixtureKey); err != nil {
			t.Fatal(err)
		}
		apiKey := fixtureKey.Key
		request("PUT", "/api/v1/system-settings", `null`, "", "", origin, 400)
		request("PUT", "/api/v1/system-settings", `{}`, "", "", origin, 200)
		var settings morninghttp.SettingsResp
		if err := json.Unmarshal(request("GET", "/api/v1/system-settings", "", "", "", origin, 200), &settings); err != nil {
			t.Fatal(err)
		}
		initial, err := app.settings.System(t.Context())
		if err != nil || settings.RestartRequired {
			t.Fatal("generated settings unavailable", err)
		}
		request("GET", "/api/v1/system-settings/unknown", "", "", "", origin, 404)
		request("GET", "/api/v1/system-settings/jwtPrivateKey", "", "", "", origin, 403)
		request("GET", "/api/v1/system-settings/channelSessionSecret", "", "", "", origin, 404)
		request("GET", "/api/v1/system-settings/unknown", "", "", "", origin, 404)
		body := `{"protocolVersion":1,"finger":"persistent-device","channelType":"mock","accountID":"settings"}`
		if err := json.Unmarshal(request("POST", "/api/channel", body, "test-admin-key", "", origin, 200), &reg); err != nil {
			t.Fatal(err)
		}
		request("POST", "/api/v1/system-settings/unknown/reset", "", "", "", "https://other.example", 403)
		request("POST", "/api/v1/system-settings/unknown/reset", "", "", "", "", 404)
		request("PUT", "/api/v1/system-settings", `{}`, "", "", "https://other.example", 403)
		request("POST", "/api/v1/system-settings/unknown/reset", "", "", "", origin, 404)
		request("POST", "/api/channel", body, "wrong", "", origin, 401)
		request("POST", "/api/channel", body, "test-admin-key", "", origin, 200)
		request("POST", "/api/channel/heartbeat", "", "test-admin-key", "persistent-device", origin, 200)
		request("POST", "/api/v1/system-settings/channelSessionSecret/reset", "", "", "", origin, 404)
		custom := accounttest.JWT(t).PrivateKey
		update, err := json.Marshal(map[string]string{"jwtPrivateKey": custom})
		if err != nil {
			t.Fatal(err)
		}
		updated := request("PUT", "/api/v1/system-settings", string(update), "", "", origin, 200)
		if !bytes.Contains(updated, []byte(`"restartRequired":true`)) || bytes.Contains(updated, []byte(custom)) {
			t.Fatal("pending restart missing or signing key exposed")
		}
		request("GET", "/api/v1/system-settings", "", "", "", origin, 200)
		request("POST", "/api/channel/heartbeat", "", "test-admin-key", "persistent-device", origin, 200)
		pending, err := app.settings.System(t.Context())
		if err != nil || pending.JWTPrivateKey != custom {
			t.Fatal("custom private key was not persisted", err)
		}
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
		cfg.JWT.PrivateKey = initial.JWTPrivateKey
		app, err = New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := app.settings.System(t.Context())
		if err != nil || loaded != pending {
			t.Fatal("restart changed persisted secrets", err)
		}
		request("GET", "/api/v1/system-settings", "", "", "", origin, 401)
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
		oldKey, err := auth.ParsePrivateKey(initial.JWTPrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(oldKey.Public())
		if err != nil {
			t.Fatal(err)
		}
		publicKey := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
		envFile := filepath.Join(cfg.Home, ".env")
		if err := os.WriteFile(envFile, []byte("MORNING_AUTH_COOKIE_NAME=operator_session\nMORNING_JWT_OLD_PUBLIC_KEYS='[\""+publicKey+"\"]'\n"), 0600); err != nil {
			t.Fatal(err)
		}
		restarted, err := confm.Decode[conf.Config](confm.WithEnvPrefix(cfg.EnvPrefix()), confm.WithSetDefault(cfg.SetDefaults), confm.WithEnvFiles(envFile), confm.WithDisableEnv(true))
		if err != nil {
			t.Fatal(err)
		}
		restarted.Home, restarted.Database, restarted.AdminKey = cfg.Home, cfg.Database, cfg.AdminKey
		app, err = New(t.Context(), *restarted, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		request("GET", "/api/v1/system-settings", "", "", "", origin, 200)
		request("POST", "/api/channel/heartbeat", "", "test-admin-key", "persistent-device", origin, 200)
		request("GET", "/api/v1/system-settings", "", apiKey, "", origin, 403)
		request("GET", "/api/v1/channels", "", apiKey, "", origin, 200)
		request("POST", "/api/v1/login", `{"key":"test-admin-key"}`, "", "", origin, 200)
		current := request("GET", "/api/v1/system-settings", "", "", "", origin, 200)
		if !bytes.Contains(current, []byte(`"restartRequired":false`)) {
			t.Fatal("restarted process still reports pending settings")
		}
		request("POST", "/api/channel", body, "test-admin-key", "", origin, 200)
		request("POST", "/api/v1/system-settings/jwtPrivateKey/reset", "", "", "", origin, 200)
		reset, err := app.settings.System(t.Context())
		if err != nil || reset.JWTPrivateKey == custom {
			t.Fatal("JWT reset did not generate a new private key", err)
		}
		if err := app.settings.Delete(t.Context(), "jwtPrivateKey"); err != nil {
			t.Fatal(err)
		}
		request("GET", "/api/v1/system-settings/unknown", "", "", "", origin, 404)
		request("GET", "/api/v1/system-settings", "", "", "", origin, 503)
	})
}
