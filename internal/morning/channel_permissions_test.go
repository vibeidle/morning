package morning

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestPerChannelPermissionsAndFutureChannels(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		decode := func(raw []byte, target any) {
			t.Helper()
			if err := json.Unmarshal(raw, target); err != nil {
				t.Fatal(err)
			}
		}
		add := func(name string) string {
			t.Helper()
			channeltest.Connect(t, app.channels, scopedSource{name}, nil)
			rows, err := app.channels.ListChannels(t.Context(), model.Page{})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.AccountID == name {
					return string(row.ID)
				}
			}
			t.Fatalf("missing Channel %s", name)
			return ""
		}
		x, y, z := add("X"), add("Y"), add("Z")
		create := func(body string) morninghttp.APIKeyResp {
			t.Helper()
			var key morninghttp.APIKeyResp
			decode(apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", body, 201), &key)
			return key
		}
		key := create(fmt.Sprintf(`{"channelPermissions":[{"channelID":%q},{"channelID":%q,"readOnly":true}]}`, x, y))
		if len(key.ChannelPermissions) != 2 || key.ChannelPermissions[0].ChannelID != x || key.ChannelPermissions[0].ReadOnly || key.ChannelPermissions[1].ChannelID != y || !key.ChannelPermissions[1].ReadOnly {
			t.Fatalf("grant defaults/round-trip: %+v", key)
		}
		var channels morninghttp.ChannelsResp
		decode(apiCall(t, server.URL, key.Key, "GET", "/api/v1/channels", "", 200), &channels)
		if len(channels.Items) != 2 {
			t.Fatalf("visible Channels: %+v", channels.Items)
		}
		for _, row := range channels.Items {
			if row.ID != x && row.ID != y {
				t.Fatalf("ungranted Channel: %s", row.ID)
			}
		}
		var tools morninghttp.ChannelToolsResp
		decode(apiCall(t, server.URL, key.Key, "GET", "/api/v1/channeltools", "", 200), &tools)
		if !slices.ContainsFunc(tools.Items, func(tool morninghttp.ChannelToolResp) bool { return tool.ChannelID == x && tool.Name == "message.send" }) {
			t.Fatal("X send tool missing")
		}
		for _, tool := range tools.Items {
			if tool.ChannelID != x && tool.ChannelID != y || tool.ChannelID == y && !tool.ReadOnly {
				t.Fatalf("tool leaked: %+v", tool)
			}
		}
		for _, id := range []string{x, y} {
			root := "/api/v1/channels/" + id
			apiCall(t, server.URL, key.Key, "POST", root+"/call", `{"name":"message.list","arguments":{"sessionID":"session"}}`, 200)
			status := 200
			if id == y {
				status = 403
			}
			apiCall(t, server.URL, key.Key, "POST", root+"/call", `{"name":"message.send","arguments":{"sessionID":"session","contents":[{"type":"text","content":"synthetic"}]}}`, status)
		}
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/channels/"+z+"/sessions", "", 403)
		response, err := http.Post(server.URL+"/api/v1/login", "application/json", strings.NewReader(fmt.Sprintf(`{"key":%q}`, key.Key)))
		if err != nil {
			t.Fatal(err)
		}
		cookies := response.Cookies()
		response.Body.Close()
		if response.StatusCode != 200 || len(cookies) == 0 {
			t.Fatalf("login: %d", response.StatusCode)
		}
		for _, path := range []string{"/api/v1/me", "/api/v1/channels", "/api/v1/channels/" + z + "/sessions", "/api/v1/chat/sessions"} {
			request, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, cookie := range cookies {
				request.AddCookie(cookie)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			want := 200
			if strings.Contains(path, z) || path == "/api/v1/chat/sessions" {
				want = 403
			}
			if response.StatusCode != want {
				t.Fatalf("cookie %s: %d %s", path, response.StatusCode, raw)
			}
			if path == "/api/v1/me" {
				var result struct {
					Data morninghttp.PrincipalResp `json:"data"`
				}
				decode(raw, &result)
				if !slices.Equal(result.Data.ChannelPermissions, key.ChannelPermissions) || result.Data.AllChannels || result.Data.Admin {
					t.Fatalf("cookie grants: %+v", result)
				}
			}
			if path == "/api/v1/channels" && (strings.Contains(string(raw), z) || !strings.Contains(string(raw), x) || !strings.Contains(string(raw), y)) {
				t.Fatalf("cookie Channel scope: %s", raw)
			}
		}
		all := create(`{"allChannels":true,"allChannelsReadOnly":true}`)
		w := add("W")
		for _, id := range []string{x, y, z, w} {
			apiCall(t, server.URL, all.Key, "POST", "/api/v1/channels/"+id+"/call", `{"name":"message.list","arguments":{"sessionID":"session"}}`, 200)
			apiCall(t, server.URL, all.Key, "POST", "/api/v1/channels/"+id+"/call", `{"name":"message.send","arguments":{"sessionID":"session","contents":[{"type":"text","content":"synthetic"}]}}`, 403)
		}

		var updated morninghttp.APIKeyResp
		decode(apiCall(t, server.URL, "test-admin-key", "PUT", "/api/v1/apikeys/"+all.ID, `{"allChannelsReadOnly":false}`, 200), &updated)
		if !updated.AllChannels || updated.AllChannelsReadOnly {
			t.Fatalf("all-Channels false overwrite: %+v", updated)
		}
		apiCall(t, server.URL, all.Key, "POST", "/api/v1/channels/"+w+"/call", `{"name":"message.send","arguments":{"sessionID":"session","contents":[{"type":"text","content":"synthetic"}]}}`, 200)
		apiCall(t, server.URL, "test-admin-key", "PUT", "/api/v1/apikeys/"+all.ID, `{"allChannels":false,"channelPermissions":[]}`, 200)
		apiCall(t, server.URL, all.Key, "GET", "/api/v1/channels/"+w+"/sessions", "", 403)
		for _, body := range []string{`{"allChannelsReadOnly":true}`, fmt.Sprintf(`{"allChannels":true,"channelPermissions":[{"channelID":%q}]}`, x), fmt.Sprintf(`{"channelPermissions":[{"channelID":%q},{"channelID":%q,"readOnly":true}]}`, x, x)} {
			apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", body, 400)
		}
	})
}
