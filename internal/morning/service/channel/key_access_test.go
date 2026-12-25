package channel

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

type keyChannelAuthorizer struct {
	verify auth.VerifyFunc
}

func (a keyChannelAuthorizer) ChannelAccess(ctx context.Context, authorization string) (*auth.Principal, error) {
	token, ok := auth.ParseBearer([]string{authorization}, false)
	if !ok {
		return nil, errors.ErrUnauthenticated
	}
	p, err := a.verify(ctx, token)
	if err != nil {
		return nil, err
	}
	if p.IsAdmin() || p.Kind == auth.APIKey && p.APIKeyID != "" && p.ChannelAccess {
		return p, nil
	}
	return nil, errors.ErrPermissionDenied
}

type keyFixture struct {
	store          *db.Store
	keys           *apikey.Service
	manager        *Service
	http           *morninghttp.Service
	server         *httptest.Server
	handler        atomic.Value
	permissions    ChannelAuthorizer
	authentication *auth.Service
	logs           *xlog.Loggers
}

func newKeyFixture(t *testing.T, store *db.Store) *keyFixture {
	t.Helper()
	f := &keyFixture{store: store, keys: apikey.New(store)}
	verify := func(ctx context.Context, raw string) (*auth.Principal, error) {
		k, err := f.keys.Verify(ctx, raw)
		if err != nil {
			return nil, err
		}
		grants, err := k.ChannelPermissions.Decode[[]base.ChannelPermission]()
		if err != nil {
			return nil, err
		}
		return auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                  string(k.ID),
			Admin:               k.Admin,
			AllChannels:         k.AllChannels,
			AllChannelsReadOnly: k.AllChannelsReadOnly,
			ChannelAccess:       k.ChannelAccess,
			MorningAccess:       k.MorningAccess,
			WorkspaceRead:       k.WorkspaceRead,
			ChannelPermissions:  grants,
		}), nil
	}
	var err error
	f.authentication, err = auth.New(baseconf.AuthConfig{CookieName: "key-test"}, "", auth.Verifiers{Bearer: verify})
	if err != nil {
		t.Fatal(err)
	}
	f.permissions = keyChannelAuthorizer{verify: verify}
	f.logs, err = xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.logs.Close() })
	f.assemble(t)
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.handler.Load().(http.Handler).ServeHTTP(w, r) }))
	t.Cleanup(f.server.Close)
	t.Cleanup(func() { f.manager.Close() })
	return f
}

func (f *keyFixture) assemble(t *testing.T) {
	t.Helper()
	manager, err := newConnections(16, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, f.store.Channel, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	manager.store, manager.access = f.store, f.permissions
	f.manager = manager
	f.http, err = morninghttp.New(morninghttp.Deps{Config: baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576}, Logs: f.logs, Auth: f.authentication, Channels: manager, CallTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	f.handler.Store(f.http.Handler())
}

func (f *keyFixture) key(t *testing.T, admin bool) *model.APIKey {
	t.Helper()
	k, err := f.keys.Create(t.Context(), &model.APIKey{Admin: admin, ChannelAccess: !admin})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func waitKeyState(t *testing.T, predicate func() bool) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !predicate() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("Channel did not reach the required state")
		}
	}
}

func (f *keyFixture) run(t *testing.T, config sdk.Config) (*sdk.Service, func()) {
	t.Helper()
	source, err := sdk.New(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("Channel Run did not stop")
		}
	}
	t.Cleanup(stop)
	waitKeyState(t, func() bool { return f.manager.IsOnline(base.ChannelID(source.ChannelID())) })
	return source, stop
}

func keyRequest(t *testing.T, client *http.Client, origin, key, id, finger, method, path, body string, want int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("X-Channel-ID", id)
	req.Header.Set("X-Finger", finger)
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != want {
		t.Fatalf("%s %s: status=%d want=%d body=%s error=%v", method, path, response.StatusCode, want, raw, err)
	}
	return raw
}

func TestChannelKeyOwnershipAndImpersonation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newKeyFixture(t, store)
		a, b, admin := f.key(t, false), f.key(t, false), f.key(t, true)
		config := sdk.Config{MorningURL: f.server.URL, Key: a.Key, Finger: "installation", Info: channelmodel.Info{ChannelType: "test", AccountID: "x", DisplayName: "original"}}
		source, stop := f.run(t, config)
		id := source.ChannelID()
		original, err := store.Channel(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		register := `{"protocolVersion":1,"finger":"intruder","channelType":"test","accountID":"x","displayName":"changed"}`
		request := func(key, method, path, body string, want int) []byte {
			return keyRequest(t, f.server.Client(), f.server.URL, key, id, config.Finger, method, path, body, want)
		}
		request(a.Key, "POST", "/api/channel/heartbeat", `{}`, 200)
		request(a.Key, "POST", "/api/channel/tasks", `{"items":[]}`, 200)
		request(a.Key, "POST", "/api/channel/events", `{"events":[{"type":"channel.updated","data":{"displayName":"original"}}]}`, 200)
		for _, route := range []struct{ method, path, body string }{{"POST", "/api/channel/heartbeat", `{}`}, {"GET", "/api/channel/tunnel", ``}, {"POST", "/api/channel/events", `{"events":[{"type":"channel.updated","data":{"displayName":"stolen"}}]}`}, {"POST", "/api/channel/tasks", `{"items":[]}`}} {
			request(b.Key, route.method, route.path, route.body, 403)
		}
		request(b.Key, "POST", "/api/channel", register, 403)
		current, err := store.Channel(t.Context(), id)
		if err != nil || current.Accessor != a.ID || current.Finger != original.Finger || current.DisplayName != original.DisplayName || !f.manager.IsOnline(current.ID) {
			t.Fatalf("rejected key changed live Channel: %+v %v", current, err)
		}
		request(a.Key, "POST", "/api/channel", register, 409)
		stop()
		waitKeyState(t, func() bool { return !f.manager.IsOnline(original.ID) })
		request(b.Key, "POST", "/api/channel", register, 403)
		current, err = store.Channel(t.Context(), id)
		if err != nil || current.Accessor != a.ID || current.Finger != original.Finger || current.DisplayName != original.DisplayName {
			t.Fatalf("rejected key changed offline Channel: %+v %v", current, err)
		}
		_, stop = f.run(t, config)
		raw := request(admin.Key, "POST", "/api/channel", register, 200)
		if strings.Contains(string(raw), "sessionToken") {
			t.Fatal("registration exposed a credential")
		}
		current, err = store.Channel(t.Context(), id)
		if err != nil || current.Accessor != admin.ID || current.Finger != "intruder" || current.DisplayName != "changed" {
			t.Fatalf("admin did not acquire Channel: %+v %v", current, err)
		}
		stop()
		config.Key, config.Finger = admin.Key, "intruder"
		_, stop = f.run(t, config)
		dir, err := os.MkdirTemp("", "channel-key-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		path := filepath.Join(dir, "channel.sock")
		if err := f.http.ListenChannel(t.Context(), path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.http.CloseChannel() })
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}
		defer transport.CloseIdleConnections()
		keyRequest(t, &http.Client{Transport: transport}, "http://socket", "", id, "", "POST", "/api/channel", register, 200)
		current, err = store.Channel(t.Context(), id)
		if err != nil || current.Accessor != "" {
			t.Fatalf("socket did not acquire Channel: %+v %v", current, err)
		}
		stop()
		request(admin.Key, "POST", "/api/channel", register, 200)
		current, err = store.Channel(t.Context(), id)
		if err != nil || current.Accessor != admin.ID {
			t.Fatalf("offline admin acquisition: %+v %v", current, err)
		}
		keyRequest(t, &http.Client{Transport: transport}, "http://socket", "", id, "", "POST", "/api/channel", register, 200)
		current, err = store.Channel(t.Context(), id)
		if err != nil || current.Accessor != "" {
			t.Fatalf("offline socket acquisition: %+v %v", current, err)
		}
	})
}

func TestChannelKeyRevocation(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"disable", "delete", "rotate", "remove-access"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				f := newKeyFixture(t, store)
				a, c := f.key(t, false), f.key(t, false)
				config := sdk.Config{MorningURL: f.server.URL, Key: a.Key, Finger: "x-installation", Info: channelmodel.Info{ChannelType: "test", AccountID: "x"}}
				x, _ := f.run(t, config)
				y, _ := f.run(t, sdk.Config{MorningURL: f.server.URL, Key: c.Key, Finger: "y-installation", Info: channelmodel.Info{ChannelType: "test", AccountID: "y"}})
				var err error
				switch change {
				case "disable":
					a.Status = model.APIKeyStatusDisabled
					_, err = f.keys.Update(t.Context(), a)
				case "delete":
					err = f.keys.Delete(t.Context(), a.ID)
				case "rotate":
					_, err = f.keys.UpdateKey(t.Context(), a.ID, "sk-rotated-synthetic-key")
				case "remove-access":
					a.ChannelAccess = false
					_, err = f.keys.Update(t.Context(), a)
				}
				if err != nil {
					t.Fatal(err)
				}
				waitKeyState(t, func() bool {
					return !f.manager.IsOnline(base.ChannelID(x.ChannelID())) && x.State().Phase != sdk.PhaseOnline
				})
				status := 401
				if change == "remove-access" {
					status = 403
				}
				for _, route := range []struct{ method, path string }{{"POST", "/api/channel/heartbeat"}, {"GET", "/api/channel/tunnel"}} {
					keyRequest(t, f.server.Client(), f.server.URL, config.Key, x.ChannelID(), config.Finger, route.method, route.path, `{}`, status)
				}
				waitKeyState(t, func() bool { return x.State().Phase == sdk.PhaseAuthFailed })
				if !f.manager.IsOnline(base.ChannelID(y.ChannelID())) || y.State().Phase != sdk.PhaseOnline {
					t.Fatal("revoking A disconnected unrelated Channel Y")
				}
				keyRequest(t, f.server.Client(), f.server.URL, c.Key, y.ChannelID(), "y-installation", "POST", "/api/channel/heartbeat", `{}`, 200)
			})
		})
	}
}

func TestChannelKeyReconnectAfterServerAndProcessRestart(t *testing.T) {
	t.Parallel()
	for _, persist := range []bool{false, true} {
		t.Run(map[bool]string{false: "memory", true: "StateDir"}[persist], func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				f := newKeyFixture(t, store)
				key := f.key(t, false)
				config := sdk.Config{MorningURL: f.server.URL, Key: key.Key, Info: channelmodel.Info{ChannelType: "test", AccountID: "restart"}}
				if persist {
					config.StateDir = t.TempDir()
				}
				source, stop := f.run(t, config)
				id := source.ChannelID()
				if err := f.manager.Close(); err != nil {
					t.Fatal(err)
				}
				f.assemble(t)
				waitKeyState(t, func() bool { return f.manager.IsOnline(base.ChannelID(id)) })
				stop()
				waitKeyState(t, func() bool { return !f.manager.IsOnline(base.ChannelID(id)) })
				source, _ = f.run(t, config)
				if source.ChannelID() != id {
					t.Fatal("restart changed Channel identity")
				}
				if persist {
					entries, err := os.ReadDir(config.StateDir)
					if err != nil || len(entries) != 1 {
						t.Fatal(entries, err)
					}
					raw, err := os.ReadFile(filepath.Join(config.StateDir, entries[0].Name()))
					if err != nil || strings.Contains(string(raw), key.Key) || strings.Contains(string(raw), "sessionToken") {
						t.Fatalf("state retained a credential: %s %v", raw, err)
					}
					var state map[string]any
					if err := json.Unmarshal(raw, &state); err != nil {
						t.Fatal(err)
					}
				}
			})
		})
	}
}
