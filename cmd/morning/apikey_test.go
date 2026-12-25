package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(databasetest.Main(m, func(ctx context.Context, h *database.Handle) error { return db.New(h).Migrate(ctx) }))
}

type apiKeyInstance struct {
	home     string
	server   *httptest.Server
	admin    string
	channels *channelservice.Service
}

func newAPIKeyInstance(t *testing.T, h *database.Handle) *apiKeyInstance {
	t.Helper()
	home, err := os.MkdirTemp("", "mkey-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	store := db.New(h)
	keys := apikey.New(store)
	t.Cleanup(func() {
		if err := keys.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	accounts, err := admin.New(t.Context(), store, nil, keys, "", "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := keys.Create(t.Context(), &model.APIKey{Name: "fixture admin", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "key-test"}, "", auth.Verifiers{Bearer: accounts.VerifyKey})
	if err != nil {
		t.Fatal(err)
	}
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := hub.Close(); err != nil {
			t.Error(err)
		}
	})
	channels, err := channelservice.New(8, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, accounts, hub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logs.Close(); err != nil {
			t.Error(err)
		}
	})
	jwt, err := auth.NewJWT(accounttest.JWT(t))
	if err != nil {
		t.Fatal(err)
	}
	api, err := morninghttp.New(morninghttp.Deps{Config: baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576}, Logs: logs, Auth: authentication, Channels: channels, Events: hub, CallTimeout: time.Second, Accounts: accounts, Keys: keys, JWT: jwt})
	if err != nil {
		t.Fatal(err)
	}
	links, err := link.New(store, keys, link.Config{})
	if err != nil {
		t.Fatal(err)
	}
	links.SetChannels(channels, api.LinkHandler())
	links.SetEvents(hub)
	channels.SetRemotes(links)
	api.SetLinks(links)
	if err := links.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := links.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := api.ListenChannel(t.Context(), filepath.Join(home, "run", "channel.sock")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := api.CloseChannel(); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	return &apiKeyInstance{home: home, server: server, admin: key.Key, channels: channels}
}

func (f *apiKeyInstance) request(t *testing.T, method, path, body string, want int, result any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.admin)
	req.Header.Set("Content-Type", "application/json")
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want {
		t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	if result != nil {
		if err := json.Unmarshal(raw, result); err != nil {
			t.Fatal(err)
		}
	}
}

type apiKeySource string

func (s apiKeySource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "key-fixture", AccountID: string(s)}, nil
}
func (apiKeySource) ToolNames() []string { return []string{"message.send"} }

// TestAPIKeyCreate runs serially because it sets MORNING_HOME.
func TestAPIKeyCreate(t *testing.T) {
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := newAPIKeyInstance(t, h)
		t.Setenv("MORNING_HOME", f.home)
		ids := make([]string, 3)
		for i, name := range []string{"X", "Y", "Z"} {
			channeltest.Connect(t, f.channels, apiKeySource(name), func(_ context.Context, row model.Channel) (model.Channel, error) {
				ids[i] = string(row.ID)
				return row, nil
			})
		}
		f.request(t, "PUT", "/api/v1/morning", `{"name":"workstation"}`, 200, nil)
		f.request(t, "PUT", "/api/v1/channels/"+ids[0], `{"name":"X","alias":"alias,x"}`, 200, nil)
		f.request(t, "PUT", "/api/v1/channels/"+ids[1], `{"name":"Y"}`, 200, nil)
		create := func(t *testing.T, args ...string) morninghttp.APIKeyResp {
			t.Helper()
			var out, diagnostic bytes.Buffer
			if code := execute(t.Context(), append([]string{"apikey", "create"}, args...), nil, &out, &diagnostic); code != 0 {
				t.Fatalf("create: exit %d: %s", code, &diagnostic)
			}
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if len(lines) != 2 || diagnostic.Len() != 0 {
				t.Fatalf("unexpected output: %q / %q", out.String(), diagnostic.String())
			}
			var result struct {
				Data morninghttp.APIKeyResp `json:"data"`
			}
			f.request(t, "GET", "/api/v1/apikeys/"+lines[0], "", 200, &result)
			if result.Data.ID != lines[0] || result.Data.Key != lines[1] || !strings.HasPrefix(lines[1], "sk-") {
				t.Fatal("ID/key output did not match API")
			}
			return result.Data
		}
		var scoped morninghttp.APIKeyResp
		for _, tc := range []struct {
			name                                                              string
			args                                                              []string
			grants                                                            []base.ChannelPermission
			admin, all, readOnly, channelAccess, morningAccess, workspaceRead bool
		}{
			{name: "scoped", args: []string{"--name", "link", "--channel", "X", "--read-only-channel", "Y"}, grants: []base.ChannelPermission{{ChannelID: ids[0]}, {ChannelID: ids[1], ReadOnly: true}}},
			{name: "references and repetition", args: []string{"--channel", "alias,x", "--channel", ids[2], "--read-only-channel", "workstation/Y"}, grants: []base.ChannelPermission{{ChannelID: ids[0]}, {ChannelID: ids[2]}, {ChannelID: ids[1], ReadOnly: true}}},
			{name: "read-only repetition", args: []string{"--read-only-channel", "X", "--read-only-channel", "Y"}, grants: []base.ChannelPermission{{ChannelID: ids[0], ReadOnly: true}, {ChannelID: ids[1], ReadOnly: true}}},
			{name: "all and access", args: []string{"--all-channels", "--all-channels-read-only", "--morning-access", "--channel-access", "--workspace-read"}, all: true, readOnly: true, channelAccess: true, morningAccess: true, workspaceRead: true},
			{name: "workspace read only", args: []string{"--name", "reader", "--workspace-read"}, workspaceRead: true},
			{name: "default", args: []string{"--name", "n"}},
			{name: "admin", args: []string{"--admin"}, admin: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				key := create(t, tc.args...)
				if len(key.ChannelPermissions) != len(tc.grants) || (len(tc.grants) > 0 && !reflect.DeepEqual(key.ChannelPermissions, tc.grants)) || key.Admin != tc.admin || key.AllChannels != tc.all || key.AllChannelsReadOnly != tc.readOnly || key.ChannelAccess != tc.channelAccess || key.MorningAccess != tc.morningAccess || key.WorkspaceRead != tc.workspaceRead {
					t.Fatalf("unexpected grants: %+v", key)
				}
				if tc.name == "scoped" {
					scoped = key
					if key.Name != "link" {
						t.Fatal("name not retained")
					}
				}
				if tc.name == "default" && key.Name != "n" {
					t.Fatal("name not retained")
				}
			})
		}
		keyIDs := func() []string {
			var result struct {
				Data morninghttp.APIKeysResp `json:"data"`
			}
			f.request(t, "GET", "/api/v1/apikeys?limit=100", "", 200, &result)
			var ids []string
			for _, key := range result.Data.Items {
				ids = append(ids, key.ID)
			}
			return ids
		}
		for _, tc := range []struct {
			name    string
			args    []string
			request string
		}{
			{"admin grants", []string{"--admin", "--channel", "X"}, fmt.Sprintf(`{"admin":true,"channelPermissions":[{"channelID":%q}]}`, ids[0])},
			{"admin workspace read", []string{"--admin", "--workspace-read"}, `{"admin":true,"workspaceRead":true}`},
			{"duplicate", []string{"--channel", "X", "--read-only-channel", "alias,x"}, fmt.Sprintf(`{"channelPermissions":[{"channelID":%q},{"channelID":%q,"readOnly":true}]}`, ids[0], ids[0])},
			{"all and entries", []string{"--all-channels", "--channel", "X"}, fmt.Sprintf(`{"allChannels":true,"channelPermissions":[{"channelID":%q}]}`, ids[0])},
			{"read only without all", []string{"--all-channels-read-only"}, `{"allChannelsReadOnly":true}`},
			{"unknown", []string{"--channel", "X", "--read-only-channel", "missing"}, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := keyIDs()
				var failure struct {
					Message string `json:"message"`
				}
				if tc.request != "" {
					f.request(t, "POST", "/api/v1/apikeys", tc.request, 400, &failure)
				}
				var out, diagnostic bytes.Buffer
				code := execute(t.Context(), append([]string{"apikey", "create"}, tc.args...), nil, &out, &diagnostic)
				if code != 1 || out.Len() != 0 || diagnostic.Len() == 0 {
					t.Fatalf("rejection: exit %d, %q / %q", code, out.String(), diagnostic.String())
				}
				if tc.request != "" && (failure.Message == "" || !strings.Contains(diagnostic.String(), failure.Message)) {
					t.Fatalf("server error lost: %s / %s", failure.Message, &diagnostic)
				}
				if !reflect.DeepEqual(before, keyIDs()) {
					t.Fatal("rejected command created a key")
				}
			})
		}
		peer := newAPIKeyInstance(t, databasetest.Open(t, h.Backend()))
		client := platform.NewLocal(filepath.Join(peer.home, "run", "channel.sock"))
		defer client.Close()
		remote, err := client.AddRemote(t.Context(), f.server.URL, scoped.Key, nil)
		if err != nil {
			t.Fatal(err)
		}
		peer.request(t, "PATCH", "/api/v1/remotes/"+remote.ID+"/channels", `{"newChannelPolicy":"enable"}`, 200, nil)
		deadline := time.NewTimer(time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			rows, err := client.Channels(t.Context(), platform.PageOptions{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows.Items) == 2 {
				break
			}
			select {
			case <-deadline.C:
				t.Fatal("scoped Channels were not advertised")
			case <-ticker.C:
			}
		}
		for i, id := range ids[:2] {
			var result struct {
				Data morninghttp.ChannelToolSpecsResp `json:"data"`
			}
			peer.request(t, "GET", "/api/v1/channels/"+id+"/tools", "", 200, &result)
			read, send := false, false
			for _, tool := range result.Data.Items {
				read = read || tool.Name == "channel.info"
				send = send || tool.Name == "message.send"
				if i == 1 && !tool.ReadOnly {
					t.Fatalf("Y advertised write tool %s", tool.Name)
				}
			}
			if !read || send != (i == 0) {
				t.Fatalf("Channel %s: read=%t send=%t", id, read, send)
			}
		}
		t.Run("ambiguous", func(t *testing.T) {
			var localID string
			channeltest.Connect(t, peer.channels, apiKeySource("other-X"), func(_ context.Context, row model.Channel) (model.Channel, error) {
				localID = string(row.ID)
				return row, nil
			})
			peer.request(t, "PUT", "/api/v1/channels/"+localID, `{"name":"X"}`, 200, nil)
			t.Setenv("MORNING_HOME", peer.home)
			var before, after struct {
				Data morninghttp.APIKeysResp `json:"data"`
			}
			peer.request(t, "GET", "/api/v1/apikeys", "", 200, &before)
			var out, diagnostic bytes.Buffer
			if code := execute(t.Context(), []string{"apikey", "create", "--channel", "X"}, nil, &out, &diagnostic); code != 1 || out.Len() != 0 {
				t.Fatalf("ambiguous reference: exit %d %s", code, &diagnostic)
			}
			for _, id := range []string{localID, ids[0]} {
				if !strings.Contains(diagnostic.String(), id) {
					t.Fatalf("candidate %s missing: %s", id, &diagnostic)
				}
			}
			peer.request(t, "GET", "/api/v1/apikeys", "", 200, &after)
			if len(before.Data.Items) != len(after.Data.Items) {
				t.Fatal("ambiguous reference created a key")
			}
		})

	})
}
