package channel

import (
	"encoding/json/v2"
	"net/url"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/pkg/database"
)

func TestIdentityHTTP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		instance, err := store.EnsureMorning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f := newKeyFixture(t, store)
		admin, limited := f.key(t, true), f.key(t, false)
		request := func(key, method, path, body string, status int) []byte {
			return keyRequest(t, f.server.Client(), f.server.URL, key, "", "", method, path, body, status)
		}
		raw := request(admin.Key, "GET", "/api/v1/morning", "", 200)
		var identity struct {
			Data struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &identity); err != nil || identity.Data.ID != string(instance.ID) || identity.Data.Name != instance.Name {
			t.Fatalf("identity %s %v", raw, err)
		}
		request(admin.Key, "PUT", "/api/v1/morning", `{"name":"laptop"}`, 200)
		request(limited.Key, "PUT", "/api/v1/morning", `{"name":"intruder"}`, 403)
		request(admin.Key, "PUT", "/api/v1/morning", `{"name":"x/y"}`, 400)
		request(admin.Key, "PUT", "/api/v1/morning", `{"name":null}`, 400)
		register := func(kind string) string {
			raw := request(admin.Key, "POST", "/api/channel", `{"protocolVersion":1,"finger":"fixture","channelType":"`+kind+`","accountID":"bob","displayName":"Bob"}`, 200)
			var response struct {
				Data struct {
					ChannelID string `json:"channelID"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &response); err != nil || base.ChannelID(response.Data.ChannelID).Validate() != nil {
				t.Fatalf("registration %s %v", raw, err)
			}
			return response.Data.ChannelID
		}
		x, y := register("a"), register("b")
		request(admin.Key, "PUT", "/api/v1/channels/"+x, `{"name":"alice","alias":"bj","comment":"owner note"}`, 200)
		request(admin.Key, "PUT", "/api/v1/channels/"+y, `{"name":"alice"}`, 409)
		for _, alias := range []string{"x/y", x, string(instance.ID)} {
			request(admin.Key, "PUT", "/api/v1/channels/"+y, `{"alias":"`+alias+`"}`, 400)
		}
		request(limited.Key, "PUT", "/api/v1/channels/"+x, `{"name":"intruder"}`, 403)
		keyRequest(t, f.server.Client(), f.server.URL, admin.Key, x, "fixture", "POST", "/api/channel/events", `{"events":[{"type":"channel.updated","data":{"displayName":"Robert","name":"evil","alias":"evil","comment":"evil"}}]}`, 200)
		row, err := store.Channel(t.Context(), x)
		if err != nil || row.DisplayName != "Robert" || row.Name != "alice" || row.Alias != "bj" || row.Comment != "owner note" {
			t.Fatalf("event %+v %v", row, err)
		}
		if register("a") != x {
			t.Fatal("reregistration changed ID")
		}
		row, err = store.Channel(t.Context(), x)
		if err != nil || row.Name != "alice" || row.Alias != "bj" || row.Comment != "owner note" {
			t.Fatalf("reregistration %+v %v", row, err)
		}
		for _, field := range []string{"name", "alias"} {
			accepted := strings.Repeat("界", 341) + "a"
			request(admin.Key, "PUT", "/api/v1/channels/"+y, `{"`+field+`":"`+accepted+`"}`, 200)
			request(admin.Key, "PUT", "/api/v1/channels/"+y, `{"`+field+`":"`+accepted+`b"}`, 400)
		}
		request(admin.Key, "PUT", "/api/v1/morning", `{"name":"`+strings.Repeat("a", 1024)+`"}`, 200)
		request(admin.Key, "PUT", "/api/v1/morning", `{"name":"`+strings.Repeat("a", 1025)+`"}`, 400)
		request(admin.Key, "PUT", "/api/v1/morning", `{"name":"laptop"}`, 200)
		request(admin.Key, "PUT", "/api/v1/channels/"+y, `{"name":"bj"}`, 200)
		for _, ref := range []string{"bj", "alice", x, "laptop/alice", string(instance.ID) + "/" + x, string(instance.ID) + "/bj"} {
			raw := request(admin.Key, "GET", "/api/v1/resolve?ref="+url.QueryEscape(ref), "", 200)
			var response struct {
				Data struct {
					MorningID string `json:"morningID"`
					ChannelID string `json:"channelID"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &response); err != nil || response.Data.MorningID != string(instance.ID) || response.Data.ChannelID != x {
				t.Fatalf("resolve %s = %s %v", ref, raw, err)
			}
		}
		request(admin.Key, "GET", "/api/v1/resolve?ref=unknown", "", 404)
		request(limited.Key, "GET", "/api/v1/resolve?ref=bj", "", 404)
		f.manager.mu.Lock()
		f.manager.tools[base.ChannelID(x)] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: "custom.read", ReadOnly: true}}}}
		f.manager.mu.Unlock()
		limited.ChannelPermissions = permissionJSON(t, true, x)
		if _, err := f.keys.Update(t.Context(), limited); err != nil {
			t.Fatal(err)
		}
		request(limited.Key, "GET", "/api/v1/resolve?ref=bj", "", 200)
		request(limited.Key, "GET", "/api/v1/resolve?ref="+y, "", 404)
		request(admin.Key, "GET", "/api/v1/channels/alice", "", 400)
		if err := f.manager.Close(); err != nil {
			t.Fatal(err)
		}
		f.assemble(t)
		raw = request(admin.Key, "GET", "/api/v1/morning", "", 200)
		if err := json.Unmarshal(raw, &identity); err != nil || identity.Data.ID != string(instance.ID) || identity.Data.Name != "laptop" {
			t.Fatalf("restart %s %v", raw, err)
		}
	})
}
