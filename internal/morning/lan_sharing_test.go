package morning

import (
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/conf"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/update"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/version"
)

type stubUpdateChecker struct {
	release *update.Release
	err     error
}

func (s *stubUpdateChecker) Check(context.Context) (*update.Release, error) {
	return s.release, s.err
}

func TestLANSharingAdministratorAPI(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection, func(cfg *conf.Config) {
			cfg.HTTP.Addr = "0.0.0.0:5031"
			cfg.HTTPAddrExplicit = true
			cfg.PublicURL = "https://console.example"
			cfg.AdminKey = "synthetic-lan-key"
		})
		call := func(method, path, body, key string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, "https://console.example"+path, strings.NewReader(body))
			r.RemoteAddr = "192.0.2.10:40000"
			r.Header.Set("Content-Type", "application/json")
			if key != "" {
				r.Header.Set("Authorization", "Bearer "+key)
			}
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body)
			}
			return w.Body.Bytes()
		}
		call("GET", "/api/v1/lan-sharing", "", "", 401)
		var keyResponse morninghttp.SuccessResp[morninghttp.APIKeyResp]
		raw := call("POST", "/api/v1/apikeys", `{"name":"lan fixture","allChannels":true,"channelAccess":true}`, "synthetic-lan-key", 201)
		if err := json.Unmarshal(raw, &keyResponse); err != nil {
			t.Fatal(err)
		}
		call("GET", "/api/v1/lan-sharing", "", keyResponse.Data.Key, 403)
		call("PUT", "/api/v1/lan-sharing", `{"enabled":true}`, keyResponse.Data.Key, 403)
		var response morninghttp.SuccessResp[morninghttp.LANSharingResp]
		if err := json.Unmarshal(call("GET", "/api/v1/lan-sharing", "", "synthetic-lan-key", 200), &response); err != nil {
			t.Fatal(err)
		}
		if !response.Data.Enabled || !response.Data.HTTPEnabled || response.Data.CanToggleHTTP || response.Data.Port != 5031 || !response.Data.ReadOnly || !strings.Contains(response.Data.Reason, "MORNING_HTTP_ADDR") || response.Data.PublicURL != "https://console.example" || !slices.Equal(response.Data.LANURLs, []string{"https://console.example"}) {
			t.Fatalf("state: %+v", response.Data)
		}
		for _, body := range []string{
			`null`,
			`{}`,
			`{"enabled":null}`,
			`{"httpEnabled":null}`,
			`{"port":null}`,
			`{"port":0}`,
			`{"port":65536}`,
			`{"enabled":"true"}`,
			`{"enabled":true,"extra":1}`,
			`{"enabled":true} {}`,
			`{"enabled":true}garbage`,
			`{"enabled":true}` + strings.Repeat(" ", 1<<20),
		} {
			call("PUT", "/api/v1/lan-sharing", body, "synthetic-lan-key", 400)
		}
		for _, body := range []string{`{"enabled":true}`, `{"enabled":false}`, `{"httpEnabled":false}`, `{"port":5032}`} {
			if raw := call("PUT", "/api/v1/lan-sharing", body, "synthetic-lan-key", 409); !strings.Contains(string(raw), "MORNING_HTTP_ADDR") {
				t.Fatalf("missing reason: %s", raw)
			}
		}
	})

	t.Run("server mode rejects disabling HTTP with 409", func(t *testing.T) {
		t.Parallel()
		databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
			app := startAssembledApp(t, connection, func(cfg *conf.Config) {
				cfg.HTTP.Addr = "127.0.0.1:5031"
				cfg.HTTPAddrExplicit = false
				cfg.PublicURL = "https://console.example"
				cfg.AdminKey = "synthetic-server-key"
			})
			call := func(method, path, body string, want int) []byte {
				t.Helper()
				r := httptest.NewRequest(method, "https://console.example"+path, strings.NewReader(body))
				r.RemoteAddr = "192.0.2.10:40000"
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer synthetic-server-key")
				w := httptest.NewRecorder()
				app.http.Handler().ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body)
				}
				return w.Body.Bytes()
			}
			var response morninghttp.SuccessResp[morninghttp.LANSharingResp]
			if err := json.Unmarshal(call("GET", "/api/v1/lan-sharing", "", 200), &response); err != nil {
				t.Fatal(err)
			}
			if response.Data.Enabled || !response.Data.HTTPEnabled || response.Data.CanToggleHTTP || response.Data.Port != 5031 || response.Data.ReadOnly {
				t.Fatalf("server default state: %+v", response.Data)
			}
			if raw := call("PUT", "/api/v1/lan-sharing", `{"httpEnabled":false}`, 409); !strings.Contains(string(raw), "server mode") {
				t.Fatalf("expected server mode conflict, got: %s", raw)
			}
		})
	})
}

func TestSystemUpdateCheckAdministratorAPI(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection, func(cfg *conf.Config) {
			cfg.HTTP.Addr = "127.0.0.1:5031"
			cfg.HTTPAddrExplicit = true
			cfg.PublicURL = "https://console.example"
			cfg.AdminKey = "synthetic-update-key"
		})
		checker := &stubUpdateChecker{}
		app.http.SetUpdateChecker(checker)

		call := func(method, path, body, key string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, "https://console.example"+path, strings.NewReader(body))
			r.RemoteAddr = "192.0.2.10:40000"
			if body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			if key != "" {
				r.Header.Set("Authorization", "Bearer "+key)
			}
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body)
			}
			return w.Body.Bytes()
		}

		call("POST", "/api/v1/system/update-check", "", "", 401)
		var keyResponse morninghttp.SuccessResp[morninghttp.APIKeyResp]
		raw := call("POST", "/api/v1/apikeys", `{"name":"update fixture","allChannels":true}`, "synthetic-update-key", 201)
		if err := json.Unmarshal(raw, &keyResponse); err != nil {
			t.Fatal(err)
		}
		call("POST", "/api/v1/system/update-check", "", keyResponse.Data.Key, 403)

		var resp morninghttp.SuccessResp[morninghttp.SystemUpdateCheckResp]
		if err := json.Unmarshal(call("POST", "/api/v1/system/update-check", "", "synthetic-update-key", 200), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.UpdateAvailable || resp.Data.CurrentVersion != version.Current() || resp.Data.LatestVersion != "" || resp.Data.ReleaseURL != "" || resp.Data.CheckedAt.IsZero() {
			t.Fatalf("up-to-date response: %+v", resp.Data)
		}

		checker.release = &update.Release{Version: "v9.9.9", HTMLURL: "https://github.com/vibeidle/morning/releases/tag/v9.9.9"}
		resp = morninghttp.SuccessResp[morninghttp.SystemUpdateCheckResp]{}
		if err := json.Unmarshal(call("POST", "/api/v1/system/update-check", "", "synthetic-update-key", 200), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.Data.UpdateAvailable || resp.Data.LatestVersion != "v9.9.9" || resp.Data.ReleaseURL != "https://github.com/vibeidle/morning/releases/tag/v9.9.9" || resp.Data.CheckedAt.IsZero() {
			t.Fatalf("update-available response: %+v", resp.Data)
		}

		checker.release = &update.Release{Version: "v9.9.10"}
		resp = morninghttp.SuccessResp[morninghttp.SystemUpdateCheckResp]{}
		if err := json.Unmarshal(call("POST", "/api/v1/system/update-check", "", "synthetic-update-key", 200), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.Data.UpdateAvailable || resp.Data.ReleaseURL != "https://github.com/vibeidle/morning/releases/tag/v9.9.10" {
			t.Fatalf("fallback releaseURL response: %+v", resp.Data)
		}

		checker.release = nil
		checker.err = stderrors.New("synthetic release fetch failed")
		call("POST", "/api/v1/system/update-check", "", "synthetic-update-key", 503)
	})
}
