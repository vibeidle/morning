package http

import (
	"context"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/morning/service/events"
	fileservice "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
	"github.com/vibeidle/morning/pkg/xlog"
)

const linkScan = 15 * time.Millisecond
const linkRetry = 40 * time.Millisecond

type linkInstance struct {
	files    *fileservice.Service
	objects  *storage.Service
	store    *db.Store
	keys     *apikey.Service
	links    *link.Service
	api      *Service
	server   *httptest.Server
	admin    string
	home     string
	scan     time.Duration
	events   *events.Hub
	channels *channelservice.Service
	entities *entityservice.Service
}

func newLinkInstance(t *testing.T, h *database.Handle) *linkInstance {
	return newLinkInstanceWithScan(t, h, linkScan)
}

func newLinkInstanceWithScan(t *testing.T, h *database.Handle, scan time.Duration) *linkInstance {
	t.Helper()
	home, err := os.MkdirTemp("", "mlink-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	f := &linkInstance{store: db.New(h), home: home, scan: scan}
	f.events, err = events.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.events.Close(); err != nil {
			t.Error(err)
		}
	})
	f.keys = apikey.New(f.store)
	t.Cleanup(func() {
		if err := f.keys.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	accounts, err := admin.New(t.Context(), f.store, nil, f.keys, "", "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := f.keys.Create(t.Context(), &model.APIKey{Name: "link test admin", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	f.admin = key.Key
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "link-test"}, "", auth.Verifiers{Bearer: accounts.VerifyKey})
	if err != nil {
		t.Fatal(err)
	}
	channels, err := channelservice.New(8, channelservice.ToolConfig{Timeout: 10 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, f.store, accounts, f.events)
	if err != nil {
		t.Fatal(err)
	}
	f.channels = channels
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	jwt, err := auth.NewJWT(accounttest.JWT(t))
	if err != nil {
		t.Fatal(err)
	}
	f.entities = entityservice.New(f.store)
	f.entities.SetChannelReader(channels)
	f.api, err = New(Deps{Config: baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576}, Logs: logs, Auth: authentication, Channels: channels, Entities: f.entities, Events: f.events, CallTimeout: 10 * time.Second, Accounts: accounts, Keys: f.keys, JWT: jwt})
	if err != nil {
		t.Fatal(err)
	}
	f.start(t, "")
	t.Cleanup(func() { f.stop() })
	return f
}
func (f *linkInstance) start(t *testing.T, address string) {
	t.Helper()
	var err error
	f.links, err = link.New(f.store, f.keys, link.Config{CheckInterval: f.scan, RetryMin: 10 * time.Millisecond, RetryMax: linkRetry})
	if err != nil {
		t.Fatal(err)
	}
	f.links.SetChannels(f.channels, f.api.LinkHandler())
	f.links.SetEvents(f.events)
	f.links.SetDirectorySyncTrigger(f.channels.TriggerRemoteDirectorySync)
	f.links.SetDirectoryWatermarkTrigger(f.channels.TriggerRemoteDirectorySyncWatermark)
	f.channels.SetDirectorySyncedHook(f.links.NotifyDirectoryUpdated)
	f.channels.SetRemotes(f.links)
	if err = f.links.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.api.SetLinks(f.links)
	if err := f.api.ListenChannel(t.Context(), filepath.Join(f.home, "run", "channel.sock")); err != nil {
		t.Fatal(err)
	}
	f.server = httptest.NewUnstartedServer(f.api.Handler())
	if address != "" {
		f.server.Listener.Close()
		f.server.Listener, err = net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
	}
	f.server.Start()
}
func (f *linkInstance) stop() { _ = f.links.Close(); _ = f.api.CloseChannel(); f.server.Close() }
func (f *linkInstance) request(t *testing.T, method, path, key, body string, want int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != want {
		t.Fatalf("%s %s = %d: %s", method, path, response.StatusCode, data)
	}
	return data
}
func (f *linkInstance) list(t *testing.T) []RemoteResp {
	t.Helper()
	raw := f.request(t, "GET", "/api/v1/remotes", f.admin, "", 200)
	var result struct {
		Data RemotesResp `json:"data"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result.Data.Items
}
func (f *linkInstance) add(t *testing.T, b *linkInstance, key string) RemoteResp {
	t.Helper()
	raw, _ := json.Marshal(AddRemoteReq{URL: b.server.URL, Key: key, Alias: new("nas")})
	body := f.request(t, "POST", "/api/v1/remotes", f.admin, string(raw), 200)
	if strings.Contains(string(body), key) {
		t.Fatal("outbound secret returned")
	}
	var result struct {
		Data RemoteResp `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	awaitInbound(t, f, b)
	policy := model.NewChannelPolicyEnable
	_, _ = f.links.PatchPeerChannels(t.Context(), result.Data.ID, model.RemoteChannelsPatchRequest{NewChannelPolicy: &policy})
	if localFrom, err := f.store.Morning(t.Context()); err == nil {
		_, _ = b.links.PatchPeerChannels(t.Context(), string(localFrom.ID), model.RemoteChannelsPatchRequest{NewChannelPolicy: &policy})
	}
	return result.Data
}
func awaitInbound(t *testing.T, from, to *linkInstance) {
	t.Helper()
	local, err := from.store.Morning(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	awaitLink(t, func() bool {
		rows, err := to.links.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Instance.ID == local.ID {
				return row.InboundConnected
			}
		}
		return false
	})
}
func remoteRow(rows []RemoteResp, id string) RemoteResp {
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	return RemoteResp{}
}
func awaitLink(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("link state did not converge within 5 seconds")
		case <-ticker.C:
		}
	}
}
func linkPair(t *testing.T, h *database.Handle) (*linkInstance, *linkInstance) {
	return newLinkInstance(t, h), newLinkInstance(t, databasetest.Open(t, h.Backend()))
}

func TestInstanceLinkLifecycle(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		if _, err := b.store.RenameMorning(t.Context(), "fixture-B"); err != nil {
			t.Fatal(err)
		}
		key, err := b.keys.Create(t.Context(), &model.APIKey{Name: "link only"})
		if err != nil {
			t.Fatal(err)
		}
		row := a.add(t, b, key.Key)
		if row.Name != "fixture-B" || row.Alias != "nas" || !row.OutboundConnected || row.ID == "" {
			t.Fatalf("add: %+v", row)
		}
		localClient := platform.NewLocal(filepath.Join(a.home, "run", "channel.sock"))
		defer localClient.Close()
		listed, err := localClient.Remotes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, v := range listed {
			if v.ID == row.ID && v.Alias == "nas" && v.OutboundConnected {
				found = true
			}
		}
		if !found {
			t.Fatal("local CLI client did not read the linked instance")
		}
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool {
			in := remoteRow(b.list(t), string(local.ID))
			return in.InboundConnected && in.Accessor == string(key.ID)
		})
		if _, err := b.store.RenameMorning(t.Context(), "renamed-B"); err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool { return remoteRow(a.list(t), row.ID).Name == "renamed-B" })
		addr := b.server.Listener.Addr().String()
		b.stop()
		awaitLink(t, func() bool {
			v := remoteRow(a.list(t), row.ID)
			return !v.OutboundConnected && v.LastError != "" && v.Enabled
		})
		b.start(t, addr)
		awaitLink(t, func() bool { return remoteRow(a.list(t), row.ID).OutboundConnected })
		addr = a.server.Listener.Addr().String()
		a.stop()
		a.start(t, addr)
		awaitLink(t, func() bool { return remoteRow(a.list(t), row.ID).OutboundConnected })
		a.request(t, "DELETE", "/api/v1/remotes/nas", a.admin, "", 200)
		awaitLink(t, func() bool {
			return !remoteRow(a.list(t), row.ID).OutboundConnected && !remoteRow(b.list(t), string(local.ID)).InboundConnected
		})
		saved, err := a.store.Mornings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range saved {
			if string(v.ID) == row.ID && (v.Key != "" || v.URL != "" || v.Enabled) {
				t.Fatal("remove retained outbound configuration")
			}
		}
	})
}

func TestInstanceLinkAccessorAndLiveConflict(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		key, err := b.keys.Create(t.Context(), &model.APIKey{Name: "original accessor"})
		if err != nil {
			t.Fatal(err)
		}
		other, err := b.keys.Create(t.Context(), &model.APIKey{Name: "unrelated key"})
		if err != nil {
			t.Fatal(err)
		}
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		id := string(local.ID)
		connected := func(accessor base.APIKeyID) {
			t.Helper()
			awaitLink(t, func() bool {
				row := remoteRow(b.list(t), id)
				return row.InboundConnected && row.Accessor == string(accessor) && row.Name == local.Name
			})
		}
		disconnect := func() {
			t.Helper()
			a.request(t, "DELETE", "/api/v1/remotes/nas", a.admin, "", 200)
			awaitLink(t, func() bool { return !remoteRow(b.list(t), id).InboundConnected })
		}
		reject := func(secret string) {
			t.Helper()
			before := b.list(t)
			stored, err := b.store.Mornings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(t.Context(), "GET", b.server.URL+link.Path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+secret)
			req.Header.Set(link.IdentityHeader, link.EncodeIdentity(link.Identity{ID: local.ID, Name: "duplicate-owner", Version: link.Version}))
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Sec-WebSocket-Version", "13")
			req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			response, err := b.server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusConflict {
				t.Fatalf("live identity conflict: want 409 before upgrade, got %d", response.StatusCode)
			}
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{id, "held by a connected link", "copied configuration"} {
				if !strings.Contains(string(body), text) {
					t.Fatalf("live conflict missing %q: %s", text, body)
				}
			}
			for _, text := range []string{secret, b.server.URL, a.server.URL, "duplicate-owner"} {
				if strings.Contains(string(body), text) {
					t.Fatalf("live conflict disclosed credential or location: %s", body)
				}
			}
			if after := b.list(t); !reflect.DeepEqual(before, after) {
				t.Fatalf("rejected live conflict changed B's list: before=%+v after=%+v", before, after)
			}
			after, err := b.store.Mornings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, after) {
				t.Fatal("rejected live conflict wrote stored instance data")
			}
		}
		a.add(t, b, key.Key)
		connected(key.ID)
		local.Name = "connected-owner"
		if _, err := a.store.RenameMorning(t.Context(), local.Name); err != nil {
			t.Fatal(err)
		}
		connected(key.ID)
		b.request(t, "PUT", "/api/v1/remotes/"+id, b.admin, `{"alias":"laptop"}`, 200)

		reject(other.Key)
		reject(b.admin)
		disconnect()
		a.add(t, b, other.Key)
		connected(other.ID)
		disconnect()
		a.add(t, b, key.Key)
		connected(key.ID)
		disconnect()
		rotated, err := b.keys.UpdateKey(t.Context(), key.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		a.add(t, b, rotated.Key)
		connected(key.ID)
		disconnect()
		administrator, err := b.keys.Verify(t.Context(), b.admin)
		if err != nil {
			t.Fatal(err)
		}
		a.add(t, b, b.admin)
		connected(administrator.ID)
		b.request(t, "POST", "/api/v1/remotes/"+id+"/disconnect", b.admin, `{"direction":"inbound"}`, 200)
		b.request(t, "POST", "/api/v1/remotes/"+id+"/connect", b.admin, `{"direction":"inbound"}`, 200)
		disconnect()
		a.add(t, b, rotated.Key)
		connected(key.ID)
		disconnect()
		b.request(t, "DELETE", "/api/v1/remotes/laptop", b.admin, "", 200)
		if rows := b.list(t); len(rows) != 0 {
			t.Fatalf("inbound record not removed: %+v", rows)
		}
		a.add(t, b, other.Key)
		connected(other.ID)
	})
}

func TestInstanceLinkMutualKeysAndAccessorChange(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		x, y := attachLinkedSource(t, a, "from-a"), attachLinkedSource(t, b, "from-b")
		ka, kb := fixtureReadKey(t, a, x.ID), fixtureReadKey(t, b, y.ID)
		outbound := a.add(t, b, kb.Key)
		awaitRemoteChannel(t, a, y.ID, true)
		reverse := b.add(t, a, ka.Key)
		awaitRemoteChannel(t, b, x.ID, true)
		for _, side := range []struct {
			instance *linkInstance
			id       string
		}{{a, outbound.ID}, {b, reverse.ID}} {
			awaitLink(t, func() bool {
				row := remoteRow(side.instance.list(t), side.id)
				return row.InboundConnected && row.OutboundConnected
			})
		}
		for _, read := range []struct {
			instance *linkInstance
			id       base.ChannelID
		}{{a, y.ID}, {b, x.ID}} {
			body := read.instance.request(t, "GET", remotePathForTest(read.id, "sessions"), read.instance.admin, "", 200)
			if !strings.Contains(string(body), "Fixture session") {
				t.Fatalf("mutual Channel read: %s", body)
			}
		}
		before := remoteRow(a.list(t), outbound.ID)
		if before.URL != outbound.URL || before.Alias != outbound.Alias || !before.OutboundConnected {
			t.Fatalf("reverse handshake changed original outbound: before=%+v after=%+v", outbound, before)
		}
		awaitLink(t, func() bool {
			for _, ch := range listedChannels(t, a, a.admin) {
				if ch.ID == string(y.ID) {
					return ch.DirectoryState != nil && (ch.DirectoryState.Status == "waiting_owner" || ch.DirectoryState.Status == "synced")
				}
			}
			return false
		})
		normalizeLearnedChannels := func(rows []ChannelResp) []ChannelResp {
			t.Helper()
			out := make([]ChannelResp, len(rows))
			for i, row := range rows {
				if row.DirectoryState == nil {
					t.Fatalf("channel %s missing DirectoryState: %+v", row.ID, row)
				}
				ds := *row.DirectoryState
				ds.Status = ""
				ds.ReceivedCount = 0
				ds.ContactsCount = 0
				ds.GroupsCount = 0
				ds.MembersCount = 0
				ds.LastSyncedAt = nil
				ds.SyncEpoch = 0
				ds.Seq = 0
				row.DirectoryState = &ds
				out[i] = row
			}
			return out
		}
		learned := listedChannels(t, a, a.admin)
		learnedNormalized := normalizeLearnedChannels(learned)
		b.request(t, "DELETE", "/api/v1/remotes/nas", b.admin, "", 200)
		awaitLink(t, func() bool { return !remoteRow(a.list(t), outbound.ID).InboundConnected })
		replacement := fixtureReadKey(t, a, x.ID)
		b.add(t, a, replacement.Key)
		awaitLink(t, func() bool {
			row := remoteRow(a.list(t), outbound.ID)
			return row.InboundConnected && row.OutboundConnected && row.Accessor == string(replacement.ID)
		})
		awaitRemoteChannel(t, a, y.ID, true)
		awaitLink(t, func() bool {
			for _, ch := range listedChannels(t, a, a.admin) {
				if ch.ID == string(y.ID) {
					return ch.DirectoryState != nil && (ch.DirectoryState.Status == "waiting_owner" || ch.DirectoryState.Status == "synced")
				}
			}
			return false
		})
		before.Accessor = string(replacement.ID)
		if after := remoteRow(a.list(t), outbound.ID); !reflect.DeepEqual(before, after) {
			t.Fatalf("accessor change affected other link state: before=%+v after=%+v", before, after)
		}
		if after := listedChannels(t, a, a.admin); !reflect.DeepEqual(learnedNormalized, normalizeLearnedChannels(after)) {
			t.Fatalf("accessor change affected learned Channels: before=%+v after=%+v", learned, after)
		}
		a.request(t, "PUT", "/api/v1/apikeys/"+string(replacement.ID), a.admin, `{"status":2}`, 200)
		awaitLink(t, func() bool { return !remoteRow(a.list(t), outbound.ID).InboundConnected })
		row := remoteRow(a.list(t), outbound.ID)
		if row.Accessor != string(replacement.ID) || !row.OutboundConnected || row.Alias != before.Alias || row.URL != before.URL {
			t.Fatalf("revoking latest accessor affected the independent direction: %+v", row)
		}
		a.request(t, "GET", remotePathForTest(y.ID, "sessions"), a.admin, "", 200)
	})
}

func TestInstanceLinkDuplicateOutboundError(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		key := allReadKey(t, b)
		remote := a.add(t, b, key.Key)
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool { return remoteRow(b.list(t), string(local.ID)).InboundConnected })
		for _, secret := range []string{allReadKey(t, b).Key, b.admin} {
			copyDB := databasetest.Open(t, h.Backend())
			copy := newLinkInstance(t, copyDB)
			copy.stop()
			if err := copyDB.Write().Model(&model.Morning{}).Where("local = ?", true).Update("id", local.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := copy.store.SaveRemote(t.Context(), model.Morning{ID: base.MorningID(remote.ID), Name: remote.Name, URL: b.server.URL, Key: secret, Enabled: true}, true); err != nil {
				t.Fatal(err)
			}
			copy.start(t, "")
			awaitLink(t, func() bool {
				row := remoteRow(copy.list(t), remote.ID)
				return strings.Contains(row.LastError, "409")
			})
			row := remoteRow(copy.list(t), remote.ID)
			for _, text := range []string{string(local.ID), "held by a connected link", "copied configuration"} {
				if !strings.Contains(row.LastError, text) {
					t.Fatalf("outbound conflict missing %q: %+v", text, row)
				}
			}
			if row.OutboundConnected || !row.Enabled || strings.Contains(row.LastError, secret) || strings.Contains(row.LastError, b.server.URL) {
				t.Fatalf("unsafe or incorrect outbound conflict: %+v", row)
			}
			copy.stop()
			if row := remoteRow(b.list(t), string(local.ID)); !row.InboundConnected || row.Accessor != string(key.ID) {
				t.Fatalf("duplicate replaced the live inbound link: %+v", row)
			}
			if !remoteRow(a.list(t), remote.ID).OutboundConnected {
				t.Fatal("duplicate disconnected the original opener")
			}
		}
	})
}

func assertLinkStopped(t *testing.T, a *linkInstance, id, status string) {
	t.Helper()
	until := time.NewTimer(3 * linkRetry)
	defer until.Stop()
	ticker := time.NewTicker(linkScan)
	defer ticker.Stop()
	for {
		v := remoteRow(a.list(t), id)
		if v.OutboundConnected || v.Enabled || !strings.Contains(v.LastError, status) {
			t.Fatalf("revoked direction retried without administrative update after %s: %+v", status, v)
		}
		select {
		case <-until.C:
			return
		case <-ticker.C:
		}
	}
}

func TestInstanceLinkRevocation(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"disable", "delete", "rotate"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a, b := linkPair(t, h)
				key, err := b.keys.Create(t.Context(), &model.APIKey{Name: action})
				if err != nil {
					t.Fatal(err)
				}
				row := a.add(t, b, key.Key)
				if _, err := b.store.RenameMorning(t.Context(), "ready-"+action); err != nil {
					t.Fatal(err)
				}
				awaitLink(t, func() bool { return remoteRow(a.list(t), row.ID).Name == "ready-"+action })
				local, err := a.store.RenameMorning(t.Context(), "ready-A-"+action)
				if err != nil {
					t.Fatal(err)
				}
				awaitLink(t, func() bool { return remoteRow(b.list(t), string(local.ID)).Name == "ready-A-"+action })
				switch action {
				case "disable":
					key.Status = model.APIKeyStatusDisabled
					_, err = b.keys.Update(t.Context(), key)
				case "delete":
					err = b.keys.Delete(t.Context(), key.ID)
				case "rotate":
					_, err = b.keys.UpdateKey(t.Context(), key.ID, "")
				}
				if err != nil {
					t.Fatal(err)
				}
				awaitLink(t, func() bool {
					v := remoteRow(a.list(t), row.ID)
					return !v.OutboundConnected && !v.Enabled && strings.Contains(v.LastError, "401")
				})
				// Restore the exact secret to detect retries after rejection without counting calls.
				var valid *model.APIKey
				if action == "delete" {
					valid, err = b.keys.Create(t.Context(), &model.APIKey{Name: "replacement", Admin: true})
				} else {
					valid, err = b.keys.Get(t.Context(), key.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				valid.Status = model.APIKeyStatusActive
				if _, err = b.keys.Update(t.Context(), valid); err != nil {
					t.Fatal(err)
				}
				if _, err = b.keys.UpdateKey(t.Context(), valid.ID, key.Key); err != nil {
					t.Fatal(err)
				}
				assertLinkStopped(t, a, row.ID, "401")
				address := a.server.Listener.Addr().String()
				a.stop()
				a.start(t, address)
				assertLinkStopped(t, a, row.ID, "401")
				resumed := a.add(t, b, key.Key)
				if !resumed.OutboundConnected {
					t.Fatal("key update did not reconnect")
				}
			})
		})
	}
}

func TestInstanceLinkRulesAndAliases(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		row := a.add(t, b, b.admin)
		raw, _ := json.Marshal(AddRemoteReq{URL: b.server.URL, Key: b.admin})
		a.request(t, "POST", "/api/v1/remotes", a.admin, string(raw), 409)
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		header := link.EncodeIdentity(link.Identity{ID: local.ID, Name: local.Name, Version: link.Version})
		duplicate, err := tunnel.Dial(t.Context(), b.server.URL+link.Path, http.Header{"Authorization": {"Bearer " + b.admin}, link.IdentityHeader: {header}})
		if duplicate != nil {
			duplicate.Close()
			t.Fatal("duplicate inbound accepted")
		}
		conflict, ok := errors.AsType[*tunnel.HandshakeError](err)
		if !ok || conflict.StatusCode != 409 {
			t.Fatalf("inbound duplicate: %v", err)
		}
		reverse := b.add(t, a, a.admin)
		if reverse.ID != string(local.ID) {
			t.Fatal("wrong reverse identity")
		}
		awaitLink(t, func() bool {
			x := remoteRow(a.list(t), row.ID)
			y := remoteRow(b.list(t), string(local.ID))
			return x.InboundConnected && x.OutboundConnected && y.InboundConnected && y.OutboundConnected
		})
		raw, _ = json.Marshal(AddRemoteReq{URL: a.server.URL, Key: a.admin})
		a.request(t, "POST", "/api/v1/remotes", a.admin, string(raw), 409)
		header = link.EncodeIdentity(link.Identity{ID: base.NewMorningID(), Name: "other", Version: "morning-link/999"})
		req, _ := http.NewRequestWithContext(t.Context(), "GET", b.server.URL+link.Path, nil)
		req.Header.Set("Authorization", "Bearer "+b.admin)
		req.Header.Set(link.IdentityHeader, header)
		response, err := b.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 409 || !strings.Contains(string(body), link.Version) || !strings.Contains(string(body), "morning-link/999") {
			t.Fatalf("version response: %d %s", response.StatusCode, body)
		}
		for _, alias := range []string{"second", ""} {
			raw, _ = json.Marshal(RemoteAliasReq{Alias: new(alias)})
			a.request(t, "PUT", "/api/v1/remotes/"+row.ID, a.admin, string(raw), 200)
			if remoteRow(a.list(t), row.ID).Alias != alias {
				t.Fatal("alias not updated")
			}
		}
		a.request(t, "PUT", "/api/v1/remotes/"+row.ID, a.admin, `{"alias":"nas"}`, 200)
		a.request(t, "PUT", "/api/v1/remotes/"+string(local.ID), a.admin, `{"alias":"nas"}`, 409)
		for _, alias := range []string{"a/b", row.ID, string(base.NewChannelID())} {
			raw, _ = json.Marshal(RemoteAliasReq{Alias: new(alias)})
			a.request(t, "PUT", "/api/v1/remotes/"+row.ID, a.admin, string(raw), 400)
		}
		for _, body := range []string{`{}`, `{"alias":null}`, `{"alias":"x"}{}`, `{"alias":"x"} garbage`} {
			a.request(t, "PUT", "/api/v1/remotes/"+row.ID, a.admin, body, 400)
		}
		user, err := a.keys.Create(t.Context(), &model.APIKey{Name: "non-admin"})
		if err != nil {
			t.Fatal(err)
		}
		for _, operation := range []struct{ method, path, body string }{{"GET", "/api/v1/remotes", ""}, {"POST", "/api/v1/remotes", string(raw)}, {"PUT", "/api/v1/remotes/" + row.ID, `{"alias":"x"}`}, {"DELETE", "/api/v1/remotes/" + row.ID, ""}} {
			a.request(t, operation.method, operation.path, user.Key, operation.body, 403)
		}
		for _, f := range []*linkInstance{a, b} {
			body := f.request(t, "GET", "/api/v1/remotes", f.admin, "", 200)
			if strings.Contains(string(body), a.admin) || strings.Contains(string(body), b.admin) {
				t.Fatal("credential leaked in list")
			}
		}
	})
}

func TestInstanceLinkRejectsSecondOutboundURL(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		key := allReadKey(t, b)
		original := a.add(t, b, key.Key)
		key.Status = model.APIKeyStatusDisabled
		if _, err := b.keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool {
			row := remoteRow(a.list(t), original.ID)
			return !row.OutboundConnected && !row.Enabled
		})
		otherURL := httptest.NewServer(b.api.Handler())
		defer otherURL.Close()
		raw, err := json.Marshal(AddRemoteReq{URL: otherURL.URL, Key: allReadKey(t, b).Key})
		if err != nil {
			t.Fatal(err)
		}
		body := a.request(t, "POST", "/api/v1/remotes", a.admin, string(raw), 409)
		if !strings.Contains(string(body), "already has an outbound URL") {
			t.Fatalf("second outbound URL: %s", body)
		}
		if row := remoteRow(a.list(t), original.ID); row.URL != original.URL || row.Alias != original.Alias {
			t.Fatalf("second outbound URL replaced configuration: %+v", row)
		}
	})
}

func TestInstanceLinkRejectsChangedURLIdentity(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		row := a.add(t, b, b.admin)
		address := b.server.Listener.Addr().String()
		b.stop()
		awaitLink(t, func() bool { return !remoteRow(a.list(t), row.ID).OutboundConnected })
		replacement := newLinkInstance(t, databasetest.Open(t, h.Backend()))
		replacement.stop()
		replacement.start(t, address)
		awaitLink(t, func() bool {
			v := remoteRow(a.list(t), row.ID)
			return !v.Enabled && strings.Contains(v.LastError, "different instance")
		})
		if v := remoteRow(a.list(t), row.ID); v.OutboundConnected {
			t.Fatal("reconnected to changed identity")
		}
		rows := a.list(t)
		if len(rows) != 1 || rows[0].ID != row.ID {
			t.Fatalf("failed handshake saved new identity: %+v", rows)
		}
	})
}

func TestInstanceLinkStopsAfterForbidden(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		row := a.add(t, b, b.admin)
		address := b.server.Listener.Addr().String()
		b.stop()
		listener, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		gate := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "Forbidden", http.StatusForbidden) })}
		done := make(chan error, 1)
		go func() { done <- gate.Serve(listener) }()
		defer func() { gate.Close(); <-done }()
		awaitLink(t, func() bool {
			v := remoteRow(a.list(t), row.ID)
			return !v.Enabled && !v.OutboundConnected && strings.Contains(v.LastError, "403")
		})
		gate.Close()
		b.start(t, address)
		assertLinkStopped(t, a, row.ID, "403")
		if resumed := a.add(t, b, b.admin); !resumed.OutboundConnected {
			t.Fatal("administrative update did not reconnect after 403")
		}
	})
}

func TestInstanceLinkRejectedCredentials(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		body, _ := json.Marshal(AddRemoteReq{URL: b.server.URL, Key: "synthetic-invalid-key"})
		result := a.request(t, "POST", "/api/v1/remotes", a.admin, string(body), 502)
		if !strings.Contains(string(result), "401") || strings.Contains(string(result), "synthetic-invalid-key") {
			t.Fatalf("unsafe or missing upstream reason: %s", result)
		}
		if len(a.list(t)) != 0 || len(b.list(t)) != 0 {
			t.Fatal("failed handshake persisted a remote row")
		}
	})
}
