package morning

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// Only the Unix listener grants administrator access without a credential.
func TestAdministratorHTTPAndSocket(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		home, err := os.MkdirTemp("", "m387-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(home) })
		app := startAssembledApp(t, connection, func(cfg *conf.Config) {
			cfg.Home = home
			cfg.AdminKey = ""
			cfg.PublicURL = "https://console.example/"
		})
		store := db.New(app.database)
		initial, err := store.SettingValue(t.Context(), "initialAPIKeyID")
		if err != nil {
			t.Fatal(err)
		}
		defaultKey, err := store.APIKey(t.Context(), base.APIKeyID(initial))
		if err != nil {
			t.Fatal(err)
		}
		adminKey := defaultKey.Key

		var cookie *http.Cookie
		call := func(method, path, body, key string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
			r.RemoteAddr = "192.0.2.1:23456"
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "http://127.0.0.1")
			if key != "" {
				r.Header.Set("Authorization", "Bearer "+key)
			}
			if cookie != nil {
				r.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, want, w.Body)
			}
			if path == "/api/v1/login" && want == 200 {
				cookies := w.Result().Cookies()
				if len(cookies) != 1 {
					t.Fatal("missing cookie")
				}
				cookie = cookies[0]
			}
			var wire struct {
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil {
				t.Fatal(err)
			}
			return wire.Data
		}
		for _, tc := range []struct {
			name, peer, host, origin, header string
			want                             int
		}{
			{"direct loopback", "127.0.0.1:23456", "127.0.0.1:8080", "", "", 401},
			{"IPv6 loopback", "[::1]:23456", "[::1]:8080", "", "", 401},
			{"localhost", "127.0.0.1:23456", "localhost:8080", "http://localhost:8080", "", 401},
			{"wrong Host", "127.0.0.1:23456", "evil.example", "", "", 401},
			{"wrong Origin", "127.0.0.1:23456", "127.0.0.1:8080", "http://evil.example", "", 401},
			{"proxy", "127.0.0.1:23456", "127.0.0.1:8080", "", "X-Forwarded-For", 401},
			{"LAN", "192.0.2.1:23456", "127.0.0.1:8080", "", "", 401},
		} {
			r := httptest.NewRequest("GET", "http://"+tc.host+"/api/v1/system-settings", nil)
			r.RemoteAddr = tc.peer
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.header != "" {
				r.Header.Set(tc.header, "203.0.113.1")
			}
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("%s: %d want %d %s", tc.name, w.Code, tc.want, w.Body)
			}
		}
		call("GET", "/api/v1/channels", "", "", 401)
		call("GET", "/api/v1/channels", "", "wrong", 401)
		call("GET", "/api/v1/channels", "", adminKey, 200)
		call("GET", "/api/v1/system-settings", "", adminKey, 200)
		for _, path := range []string{"directory", "automations", "runs", "outbox"} {
			var list struct {
				Items []jsontext.Value `json:"items"`
			}
			if err := json.Unmarshal(call("GET", "/api/v1/"+path, "", adminKey, 200), &list); err != nil || list.Items == nil {
				t.Fatalf("%s did not return a list: %v", path, err)
			}
		}
		call("GET", "/api/v1/fixture-missing", "", adminKey, 404)
		call("POST", "/api/v1/runs", `{}`, adminKey, 405)
		var found morninghttp.CallFunctionResp
		if err := json.Unmarshal(call("POST", "/api/v1/call", `{"name":"search","args":{"q":"table"}}`, adminKey, 200), &found); err != nil {
			t.Fatal(err)
		}
		var discovered struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(found.Output), &discovered); err != nil || len(discovered.Items) == 0 {
			t.Fatalf("search output: %v %s", err, found.Output)
		}
		call("POST", "/api/v1/call", `{"name":"current_time","args":{}}`, adminKey, 404)
		call("POST", "/api/v1/call", `{"name":"fixture_missing","args":{}}`, adminKey, 404)
		call("POST", "/api/v1/login", `{"key":"wrong"}`, "", 401)
		call("POST", "/api/v1/login", `{"key":"`+adminKey+`"}`, "", 200)
		call("GET", "/api/v1/system-settings", "", "", 200)
		oldCookie := cookie
		for _, tc := range []struct {
			name, method, origin, site string
			bearer                     bool
			want                       int
		}{
			{name: "cross-site read", method: "GET", site: "cross-site", want: 403},
			{name: "same-site read", method: "GET", site: "same-site", want: 403},
			{name: "own page read", method: "GET", site: "same-origin", want: 200},
			{name: "cross-origin change", method: "POST", origin: "http://other.example", want: 403},
			{name: "own host change", method: "POST", origin: "http://127.0.0.1", want: 201},
			{name: "public origin change", method: "POST", origin: "https://console.example", want: 201},
			{name: "public origin cannot override metadata", method: "POST", origin: "https://console.example", site: "cross-site", want: 403},
			{name: "headerless change", method: "POST", want: 201},
			{name: "own page change", method: "POST", site: "same-origin", want: 201},
			{name: "bearer cross-origin change", method: "POST", origin: "http://other.example", site: "cross-site", bearer: true, want: 201},
		} {
			path := "/api/v1/system-settings"
			if tc.method == "POST" {
				path = "/api/v1/apikeys"
			}
			r := httptest.NewRequest(tc.method, "http://127.0.0.1"+path, strings.NewReader(`{"name":"same-origin test"}`))
			r.RemoteAddr = "192.0.2.1:23456"
			r.Header.Set("Content-Type", "application/json")
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.site != "" {
				r.Header.Set("Sec-Fetch-Site", tc.site)
			}
			if tc.bearer {
				r.Header.Set("Authorization", "Bearer "+adminKey)
			}
			r.AddCookie(cookie)
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Errorf("%s: %d want %d: %s", tc.name, w.Code, tc.want, w.Body)
			}
		}
		cookie = nil
		var key morninghttp.APIKeyResp
		if err := json.Unmarshal(call("POST", "/api/v1/apikeys", `{"name":"synthetic client"}`, adminKey, 201), &key); err != nil {
			t.Fatal(err)
		}
		call("GET", "/api/v1/channels", "", key.Key, 200)
		for _, p := range []string{"/api/v1/system-settings", "/api/v1/lan-sharing", "/api/v1/storages", "/api/v1/storage-settings", "/api/v1/apikeys", "/api/v1/apikeys/" + key.ID} {
			call("GET", p, "", key.Key, 403)
		}
		call("PUT", "/api/v1/apikeys/"+key.ID+"/key", `{"key":"replacement"}`, key.Key, 403)
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(home, "run", "channel.sock"))
		}}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport}
		resp, err := client.Get("http://socket/api/v1/system-settings")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("socket admin: %d %s", resp.StatusCode, raw)
		}
		cookie = nil
		var rotated morninghttp.APIKeyResp
		if err := json.Unmarshal(call("PUT", "/api/v1/apikeys/"+string(defaultKey.ID)+"/key", `{}`, adminKey, 200), &rotated); err != nil {
			t.Fatal(err)
		}
		if rotated.Key == adminKey || rotated.Key == "" {
			t.Fatal("key did not rotate")
		}
		call("GET", "/api/v1/system-settings", "", adminKey, 401)
		call("POST", "/api/v1/login", `{"key":"`+adminKey+`"}`, "", 401)
		cookie = oldCookie
		call("GET", "/api/v1/system-settings", "", "", 401)
		cookie = nil
		call("POST", "/api/v1/login", `{"key":"`+rotated.Key+`"}`, "", 200)
		call("GET", "/api/v1/system-settings", "", "", 200)
		call("GET", "/api/v1/system-settings", "", rotated.Key, 200)
		var principal morninghttp.PrincipalResp
		if err := json.Unmarshal(call("GET", "/api/v1/me", "", rotated.Key, 200), &principal); err != nil {
			t.Fatal(err)
		}
		if principal.Kind != "apikey" || principal.APIKeyID != string(defaultKey.ID) || !principal.Admin {
			t.Fatalf("admin identity: %+v", principal)
		}
		var second morninghttp.APIKeyResp
		if err := json.Unmarshal(call("POST", "/api/v1/apikeys", `{"admin":true,"name":"second"}`, rotated.Key, 201), &second); err != nil {
			t.Fatal(err)
		}
		call("POST", "/api/v1/login", `{"key":"`+second.Key+`"}`, "", 200)
		secondCookie := cookie
		cookie = nil
		call("DELETE", "/api/v1/apikeys/"+string(defaultKey.ID), "", second.Key, 200)
		call("GET", "/api/v1/me", "", rotated.Key, 401)
		call("DELETE", "/api/v1/apikeys/"+second.ID, "", second.Key, 200)
		cookie = secondCookie
		call("GET", "/api/v1/me", "", "", 401)
		cookie = nil
		local := platform.NewLocal(filepath.Join(home, "run", "channel.sock"))
		defer local.Close()
		recovered, err := local.CreateAPIKey(t.Context(), platform.CreateAPIKeyRequest{Name: "recovery", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		call("GET", "/api/v1/system-settings", "", recovered.Key, 200)

		if _, err := store.APIKey(t.Context(), base.APIKeyID(key.ID)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestKeyLogin(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		server := httptest.NewServer(startAssembledApp(t, connection).http.Handler())
		defer server.Close()
		var key morninghttp.APIKeyResp
		if err := json.Unmarshal(apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", `{"name":"login fixture"}`, 201), &key); err != nil {
			t.Fatal(err)
		}
		keyBody := fmt.Sprintf(`{"key":%q}`, key.Key)
		for _, tc := range []struct {
			name, origin, body string
			want               int
		}{
			{"same origin", server.URL, keyBody, 200},
			{"account and password", server.URL, `{"account":"fixture","password":"x"}`, 400},
			{"account", server.URL, `{"account":"fixture"}`, 400},
			{"password", server.URL, `{"password":"x"}`, 400},
			{"unknown field", server.URL, `{"unexpected":"x"}`, 400},
			{"key and password", server.URL, fmt.Sprintf(`{"key":%q,"password":"x"}`, key.Key), 400},
			{"key and unknown field", server.URL, fmt.Sprintf(`{"key":%q,"unexpected":"x"}`, key.Key), 400},
			{"invalid key", server.URL, `{"key":"sk-00000000000000000000SW1nTUNQ00000000000000000000"}`, 401},
			{"cross-site", "https://other.example", keyBody, 403},
			{"cross-site invalid body", "https://other.example", `{"password":"x"}`, 403},
			{"CLI without Origin", "", keyBody, 200},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/api/v1/login", strings.NewReader(tc.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				resp, err := server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != tc.want {
					t.Errorf("login status = %d, want %d", resp.StatusCode, tc.want)
				}
				if tc.want != 200 {
					if len(resp.Header.Values("Set-Cookie")) != 0 {
						t.Error("rejected login set a cookie")
					}
					return
				}
				cookies := resp.Cookies()
				if len(cookies) != 1 || !cookies[0].HttpOnly {
					t.Fatal("login did not issue one HttpOnly cookie")
				}
				var login morninghttp.SuccessResp[morninghttp.PrincipalResp]
				if err := json.UnmarshalRead(resp.Body, &login); err != nil {
					t.Fatal(err)
				}
				var me morninghttp.PrincipalResp
				if err := json.Unmarshal(cookieCallStatus(t, server, cookies, "GET", "/api/v1/me", "", 200), &me); err != nil {
					t.Fatal(err)
				}
				for source, principal := range map[string]morninghttp.PrincipalResp{"login": login.Data, "me": me} {
					if principal.Kind != "apikey" || principal.APIKeyID != key.ID || principal.Admin {
						t.Errorf("%s principal = %+v, want non-admin API key %s", source, principal, key.ID)
					}
				}
			})
		}
	})
}

func TestAPIKeyRevocationHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		const adminKey = "test-admin-key"
		const keys = "/api/v1/apikeys"
		const me = "/api/v1/me"
		for _, mutation := range []struct{ name, method, suffix, body string }{
			{"disable", "PUT", "", `{"status":2}`},
			{"delete", "DELETE", "", ""},
			{"replace", "PUT", "/key", `{"key":"rotated-reader"}`},
		} {
			t.Run(mutation.name, func(t *testing.T) {
				var key morninghttp.APIKeyResp
				created := apiCall(t, server.URL, adminKey, "POST", keys, `{"allChannels":true,"allChannelsReadOnly":true}`, 201)
				if err := json.Unmarshal(created, &key); err != nil {
					t.Fatal(err)
				}
				checkReader := func(data jsontext.Value) {
					t.Helper()
					var got morninghttp.PrincipalResp
					if err := json.Unmarshal(data, &got); err != nil {
						t.Fatal(err)
					}
					want := morninghttp.PrincipalResp{Kind: "apikey", APIKeyID: key.ID, AllChannels: true, AllChannelsReadOnly: true, ChannelPermissions: []base.ChannelPermission{}}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("current principal: got %+v, want %+v", got, want)
					}
				}
				cookies := chatAdminCookies(t, server, key.Key)
				checkReader(apiCall(t, server.URL, key.Key, "GET", me, "", 200))
				checkReader(cookieCallStatus(t, server, cookies, "GET", me, "", 200))

				path := keys + "/" + key.ID
				apiCall(t, server.URL, adminKey, mutation.method, path+mutation.suffix, mutation.body, 200)
				apiCall(t, server.URL, key.Key, "GET", me, "", 401)
				cookieCallStatus(t, server, cookies, "GET", me, "", 401)
				switch mutation.name {
				case "replace":
					checkReader(apiCall(t, server.URL, "rotated-reader", "GET", me, "", 200))
				case "disable":
					apiCall(t, server.URL, adminKey, "PUT", path+"/key", `{"key":"rotated-disabled-reader"}`, 200)
					apiCall(t, server.URL, "rotated-disabled-reader", "GET", me, "", 401)
				}
			})
		}
	})
}

// TestHTTPToolCannotReadAdministratorKey follows an API key through tool configuration,
// Channel chat and a synthetic model's tool call, observing HTTP results and model input.
func TestHTTPToolCannotReadAdministratorKey(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		server := httptest.NewUnstartedServer(nil)
		defer server.Close()
		app := startAssembledApp(t, connection, func(cfg *conf.Config) { cfg.HTTP.Addr = server.Listener.Addr().String() })
		toolStatus := make(chan int, 1)
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/system-settings" && r.Header.Get("Authorization") == "" {
				result := httptest.NewRecorder()
				app.http.Handler().ServeHTTP(result, r)
				toolStatus <- result.Code
				maps.Copy(w.Header(), result.Header())
				w.WriteHeader(result.Code)
				_, _ = w.Write(result.Body.Bytes())
				return
			}
			app.http.Handler().ServeHTTP(w, r)
		})
		server.Start()
		const adminKey = "test-admin-key"
		settings := apiCall(t, server.URL, adminKey, "GET", "/api/v1/apikeys", "", 200)
		if !strings.Contains(string(settings), adminKey) {
			t.Fatal("administrator positive control did not return the key")
		}
		call := func(method, path, body string) jsontext.Value {
			t.Helper()
			return apiCall(t, server.URL, adminKey, method, path, body, 200)
		}
		var mu sync.Mutex
		var requests []string
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			requests = append(requests, string(raw))
			first := len(requests) == 1
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			if first {
				fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"tool","status":"completed","output":[{"type":"function_call","name":"call","call_id":"admin","arguments":"{\"name\":\"read_admin\",\"args\":{}}"}]}}`+"\n\n")
				return
			}
			fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"final","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Synthetic check complete"}]}]}}`+"\n\n")
		}))
		defer provider.Close()
		call("POST", "/api/v1/tools", fmt.Sprintf(`{"id":"read_admin","template":"httptool","config":{"url":%q,"method":"GET","inputSchema":{"type":"object","additionalProperties":false},"readOnly":true}}`, server.URL+"/api/v1/system-settings"))
		call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"synthetic","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"test","kind":"llm","contextWindow":65536,"streaming":true,"toolCalling":true}]}`, provider.URL))
		root := "/api/v1/chat"
		call("PUT", root+"/config", `{"modelID":"synthetic/test","maxSteps":3,"timeoutSeconds":20}`)
		req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+root+"/messages", strings.NewReader(`{"sessionID":"","stream":true,"contents":[{"type":"text","content":"Call read_admin"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+adminKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		stream, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 || !strings.Contains(string(stream), `"type":"done"`) {
			t.Fatalf("chat stream did not finish: %d %s", resp.StatusCode, stream)
		}
		select {
		case status := <-toolStatus:
			if status != 401 {
				t.Errorf("HTTP tool received %d, want 401", status)
			}
		default:
			t.Error("model never called the HTTP tool")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(requests) == 0 {
			t.Fatal("model never received the Channel message")
		}
		if strings.Contains(string(stream)+strings.Join(requests, ""), adminKey) {
			t.Fatal("administrator key leaked into tool output or a model request")
		}
	})
}
