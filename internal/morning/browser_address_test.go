package morning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// The control socket gives the desktop app only the Web console's loopback
// address, never a credential; a cookie signed for the local administrator
// no longer authenticates over HTTP, while key login, its renewal and the
// socket's local administrator still work, and no TCP route issues a credential.
// The fixture signs a short-lived token with the server's key so the next request falls inside its renewal window.
func TestBrowserAddressControlSocket(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		home, err := os.MkdirTemp("", "m540-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(home)
		port, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := port.Addr().String()
		if err := port.Close(); err != nil {
			t.Fatal(err)
		}
		var cfg conf.Config
		app := startAssembledApp(t, connection, func(c *conf.Config) {
			c.Home, c.AdminKey = home, ""
			c.HTTP.Addr, c.HTTPAddrExplicit = address, false
			c.PublicURL = "https://console.example"
			cfg = *c
		})
		ctx, cancel := context.WithCancel(t.Context())
		ready := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- daemon.RunService(ctx, home, func(ctx context.Context, controlReady func()) error {
				return app.http.RunReady(ctx, func() { controlReady(); close(ready) })
			}, app.BrowserAddress)
		}()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		<-ready
		initial, err := db.New(app.database).SettingValue(t.Context(), "initialAPIKeyID")
		if err != nil {
			t.Fatal(err)
		}
		row, err := app.keys.Get(t.Context(), base.APIKeyID(initial))
		if err != nil {
			t.Fatal(err)
		}
		key := row.Key
		settings, err := app.settings.System(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		signing := cfg.SigningConfig(settings.JWTPrivateKey)
		signing.ExpirySeconds, signing.RenewBeforeSeconds = 3600, 0
		signer, err := auth.NewJWT(signing)
		if err != nil {
			t.Fatal(err)
		}
		tokenValue := regexp.MustCompile(`[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

		control := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", daemon.SocketPath(home))
		}}, Timeout: 3 * time.Second}
		defer control.CloseIdleConnections()
		readAddress := func() string {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), "GET", "http://unix/v1/browser-address", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(ipc.Header, ipc.Version)
			resp, err := control.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 200 || len(resp.Cookies()) != 0 || strings.Contains(string(raw), key) || strings.Contains(string(raw), cfg.Auth.CookieName+"=") {
				t.Fatalf("socket reply carries more than the address: %d %v %s", resp.StatusCode, resp.Header, raw)
			}
			var envelope struct {
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			url, _ := envelope.Data["url"].(string)
			if len(envelope.Data) != 1 || url != "http://127.0.0.1:"+strings.Split(address, ":")[1]+"/" {
				t.Fatalf("socket reply: %s", raw)
			}
			if client, err := daemon.BrowserAddress(t.Context(), home); err != nil || client != url {
				t.Fatalf("client address: %q %v", client, err)
			}
			return url
		}
		origin := readAddress()

		client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		defer client.CloseIdleConnections()
		for _, tc := range []struct {
			name, header, value string
		}{
			{name: "no credential"},
			{name: "protocol header", header: ipc.Header, value: ipc.Version},
			{name: "valid API key", header: "Authorization", value: "Bearer " + key},
		} {
			t.Run("TCP address isolation/"+tc.name, func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), "GET", origin+"v1/browser-address", nil)
				if err != nil {
					t.Fatal(err)
				}
				if tc.header != "" {
					req.Header.Set(tc.header, tc.value)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
					return
				}
				var envelope struct {
					Code string `json:"code"`
					Data struct {
						URL string `json:"url"`
					} `json:"data"`
				}
				if err := json.Unmarshal(raw, &envelope); err != nil {
					t.Fatalf("TCP address response: %v: %s", err, raw)
				}
				if envelope.Code == "ok" && envelope.Data.URL != "" {
					t.Fatalf("TCP exposes the browser address success envelope: %d %s", resp.StatusCode, raw)
				}
			})
		}
		call := func(method, path, body string, cookie *http.Cookie) *http.Response {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			if cookie != nil {
				req.AddCookie(cookie)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if _, err := io.Copy(io.Discard, resp.Body); err != nil {
				t.Fatal(err)
			}
			return resp
		}
		cookieNamed := func(resp *http.Response) *http.Cookie {
			for _, c := range resp.Cookies() {
				if c.Name == cfg.Auth.CookieName {
					return c
				}
			}
			return nil
		}

		cookieValue := regexp.MustCompile(regexp.QuoteMeta(cfg.Auth.CookieName) + `=([^;\s"\\]+)`)
		for _, route := range app.http.Handler().(*gin.Engine).Routes() {
			t.Run(route.Method+" "+route.Path, func(t *testing.T) {
				parts := strings.Split(route.Path, "/")
				for i, part := range parts {
					if strings.HasPrefix(part, ":") || strings.HasPrefix(part, "*") {
						parts[i] = "synthetic"
					}
				}
				req, err := http.NewRequestWithContext(t.Context(), route.Method, origin+strings.TrimPrefix(strings.Join(parts, "/"), "/"), nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				candidates := tokenValue.FindAllString(string(body), -1)
				if c := cookieNamed(resp); c != nil {
					t.Error("credential-free TCP response sets the session cookie")
					candidates = append(candidates, c.Value)
				}
				for _, match := range cookieValue.FindAllStringSubmatch(string(body), -1) {
					t.Error("credential-free TCP response contains a session cookie in its body")
					candidates = append(candidates, match[1])
				}
				for _, value := range candidates {
					if got := call("GET", "api/v1/me", "", &http.Cookie{Name: cfg.Auth.CookieName, Value: value}).StatusCode; got != http.StatusUnauthorized {
						t.Errorf("TCP response supplied a usable session: /api/v1/me = %d", got)
					}
				}
			})
		}
		if got := call("GET", "api/v1/me", "", nil).StatusCode; got != 401 {
			t.Fatalf("credential-free HTTP: %d", got)
		}

		localToken, err := signer.SignWithID(auth.LocalAdmin, "")
		if err != nil {
			t.Fatal(err)
		}
		local := &http.Cookie{Name: cfg.Auth.CookieName, Value: localToken}
		for _, path := range []string{"api/v1/me", "api/v1/system-settings"} {
			if got := call("GET", path, "", local).StatusCode; got != 401 {
				t.Fatalf("local administrator cookie: %s = %d", path, got)
			}
		}

		login := call("POST", "api/v1/login", `{"key":"`+key+`"}`, nil)
		session := cookieNamed(login)
		if login.StatusCode != 200 || session == nil {
			t.Fatalf("key login: %d", login.StatusCode)
		}
		if got := call("GET", "api/v1/system-settings", "", session).StatusCode; got != 200 {
			t.Fatalf("key login cookie: %d", got)
		}
		sum := sha256.Sum256([]byte(key))
		expiring, err := signer.SignWithID(initial, hex.EncodeToString(sum[:]))
		if err != nil {
			t.Fatal(err)
		}
		resp := call("GET", "api/v1/me", "", &http.Cookie{Name: cfg.Auth.CookieName, Value: expiring})
		renewed := cookieNamed(resp)
		if resp.StatusCode != 200 || renewed == nil || renewed.Value == expiring {
			t.Fatalf("key session renewal: %d %v", resp.StatusCode, renewed)
		}
		if got := call("GET", "api/v1/system-settings", "", renewed).StatusCode; got != 200 {
			t.Fatalf("renewed cookie: %d", got)
		}

		for _, enabled := range []bool{true, false} {
			if got := call("PUT", "api/v1/lan-sharing", `{"enabled":`+strconv.FormatBool(enabled)+`}`, session).StatusCode; got != http.StatusOK {
				t.Fatalf("administrator sharing=%v: %d", enabled, got)
			}
			if got := readAddress(); got != origin {
				t.Fatalf("address after sharing=%v: %q", enabled, got)
			}
			if got := call("GET", "api/v1/me", "", nil).StatusCode; got != 401 {
				t.Fatalf("sharing granted credential-free access: %d", got)
			}
		}

		rows, _, err := app.keys.List(t.Context(), model.Page{Limit: 100}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Admin && !row.ReadOnly {
				if err := app.keys.Delete(t.Context(), row.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		socket := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(home, "run", "channel.sock"))
		}}, Timeout: 3 * time.Second}
		defer socket.CloseIdleConnections()
		me, err := socket.Get("http://socket/api/v1/me")
		if err != nil {
			t.Fatal(err)
		}
		var principal struct {
			Data morninghttp.PrincipalResp `json:"data"`
		}
		err = json.UnmarshalRead(me.Body, &principal)
		me.Body.Close()
		if err != nil || me.StatusCode != 200 || principal.Data.Kind != auth.LocalAdmin || !principal.Data.Admin {
			t.Fatalf("socket local administrator: %d %+v %v", me.StatusCode, principal.Data, err)
		}
		if got := call("GET", "api/v1/me", "", local).StatusCode; got != 401 {
			t.Fatalf("local administrator cookie without keys: %d", got)
		}
	})
}
