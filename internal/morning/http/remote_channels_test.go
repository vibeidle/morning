package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/link"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type linkedSource struct {
	account  string
	narrowed *atomic.Bool
}

func (s linkedSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "link-fixture", AccountID: s.account, DisplayName: "Synthetic Alice"}, nil
}
func (s linkedSource) ToolNames() []string {
	return []string{"session.list", "session.get", "message.list", "message.get", "message.send", "contact.get", "group.get"}
}
func (s linkedSource) ToolSpecs() []channelclient.ToolSpec {
	specs := []channelclient.ToolSpec{}
	for _, name := range s.ToolNames() {
		if s.narrowed != nil && s.narrowed.Load() && name == "message.get" {
			continue
		}
		spec, _ := channelclient.StandardTool(name)
		specs = append(specs, spec)
	}
	return specs
}
func (s linkedSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _ := channeltest.Call(r)
	var data string
	switch name {
	case "session.list":
		data = `{"items":[{"id":"s1","name":"Fixture session"}],"pagination":{"has_more_before":false,"has_more_after":false}}`
	case "session.get":
		data = `{"id":"s1","name":"Fixture session"}`
	case "message.list":
		data = `{"items":[{"id":"m1","sessionID":"s1","type":"text","content":"fixture message"}],"pagination":{"has_more_before":false,"has_more_after":false}}`
	case "message.get":
		data = `{"id":"m1","sessionID":"s1","type":"text","content":"fixture message"}`
	case "contact.get":
		data = `{"id":"c1","name":"Fixture contact","displayName":"Fixture contact","sortName":"c1"}`
	case "group.get":
		data = `{"id":"g1","name":"Fixture group","displayName":"Fixture group","sortName":"g1","members":[{"contactID":"c1","displayName":"Fixture member"}]}`
	default:
		http.Error(w, "Unexpected tool", 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
}
func attachLinkedSource(t *testing.T, f *linkInstance, account string) model.Channel {
	t.Helper()
	var row model.Channel
	channeltest.Connect(t, f.channels, linkedSource{account: account}, func(_ context.Context, v model.Channel) (model.Channel, error) { row = v; return v, nil })
	return row
}
func listedChannels(t *testing.T, f *linkInstance, key string) []ChannelResp {
	t.Helper()
	raw := f.request(t, "GET", "/api/v1/channels", key, "", 200)
	var result struct {
		Data ChannelsResp `json:"data"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result.Data.Items
}
func awaitRemoteChannel(t *testing.T, f *linkInstance, id base.ChannelID, online bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var last *ChannelResp
	for {
		for _, row := range listedChannels(t, f, f.admin) {
			if row.ID == string(id) {
				last = &row
				if row.Online == online {
					return
				}
			}
		}
		select {
		case <-deadline.C:
			if last == nil {
				t.Fatalf("remote Channel %s missing, want online=%t; link state=%+v", id, online, f.list(t))
			}
			t.Fatalf("remote Channel %s online=%t, want %t; link state=%+v", id, last.Online, online, f.list(t))
		case <-ticker.C:
		}
	}
}
func fixtureReadKey(t *testing.T, f *linkInstance, ids ...base.ChannelID) *model.APIKey {
	t.Helper()
	values := make([]string, len(ids))
	for i, id := range ids {
		values[i] = string(id)
	}
	key := &model.APIKey{Name: "fixture reader", ChannelPermissions: permissionJSON(t, true, values...)}
	value, err := f.keys.Create(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestRemoteChannelReadsAndReferences(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		local := attachLinkedSource(t, a, "alice")
		x := attachLinkedSource(t, b, "alice")
		y := attachLinkedSource(t, b, "hidden")
		if _, err := b.store.RenameMorning(t.Context(), "fixture-B"); err != nil {
			t.Fatal(err)
		}
		for _, c := range []model.Contact{{ChannelID: x.ID, ID: "c1", Name: "Fixture contact", DisplayName: "Fixture contact", SortName: "c1"}, {ChannelID: x.ID, ID: "c2", Name: "Second", DisplayName: "Second", SortName: "c2"}} {
			if err := b.store.SaveContact(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.store.SaveGroup(t.Context(), model.Group{ChannelID: x.ID, ID: "g1", Name: "Fixture group", DisplayName: "Fixture group", SortName: "g1"}, []model.GroupMember{{ChannelID: x.ID, GroupID: "g1", ContactID: "c1", DisplayName: "Fixture member", SortName: "c1"}}); err != nil {
			t.Fatal(err)
		}
		k := fixtureReadKey(t, b, x.ID)
		remote := a.add(t, b, k.Key)
		awaitRemoteChannel(t, a, x.ID, true)
		rows := listedChannels(t, a, a.admin)
		if len(rows) != 2 {
			t.Fatalf("channels: %+v", rows)
		}
		for _, row := range rows {
			if row.ID == string(y.ID) {
				t.Fatal("excluded Channel advertised")
			}
			if row.ID == string(x.ID) && (!row.Remote || row.MorningID != remote.ID || row.MorningName != "fixture-B") {
				t.Fatalf("remote metadata: %+v", row)
			}
		}
		for _, ref := range []string{"nas/alice", remote.ID + "/alice", "fixture-B/alice"} {
			body := a.request(t, "GET", "/api/v1/resolve?ref="+ref, a.admin, "", 200)
			if !strings.Contains(string(body), string(x.ID)) {
				t.Fatalf("resolve %s: %s", ref, body)
			}
		}
		cli := platform.NewLocal(filepath.Join(a.home, "run", "channel.sock"))
		defer cli.Close()
		resolved, err := cli.ResolveChannel(t.Context(), "nas/alice")
		if err != nil || resolved != string(x.ID) {
			t.Fatalf("CLI resolution: %s %v", resolved, err)
		}
		cliSessions, err := cli.Sessions(t.Context(), resolved, platform.PageOptions{Limit: 1}, "")
		if err != nil || len(cliSessions.Items) != 1 || cliSessions.Items[0].ID != "s1" {
			t.Fatalf("CLI read: %+v %v", cliSessions, err)
		}
		accounts := morningtool.WithChannelResolver(a.api.accounts.(morningtool.Accounts), a.channels)
		found := false
		for _, entry := range morningtool.ChannelEntries(accounts, a.channels, &morningtool.Late[morningtool.LocalAgents]{}) {
			if entry.Definition.ID == "channel.sessions" {
				result, err := entry.Execute(morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: "fixture-run"}), agenttool.ResolvedTool{}, []byte(`{"channelID":"nas/alice","limit":1}`))
				if err != nil || !strings.Contains(result, `"id":"s1"`) {
					t.Fatalf("Agent remote reference: %s %v", result, err)
				}
				found = true
			}
		}
		if !found {
			t.Fatal("Agent discovery tool missing")
		}
		ambiguous := a.request(t, "GET", "/api/v1/resolve?ref=alice", a.admin, "", 409)
		if !strings.Contains(string(ambiguous), string(local.ID)) || !strings.Contains(string(ambiguous), string(x.ID)) {
			t.Fatalf("ambiguous: %s", ambiguous)
		}
		prefix := "/api/v1/channels/" + string(x.ID)
		tools := a.request(t, "GET", prefix+"/tools", a.admin, "", 200)
		if strings.Contains(string(tools), "message.send") || !strings.Contains(string(tools), "message.list") {
			t.Fatalf("tools: %s", tools)
		}
		for _, path := range []string{"/sessions", "/sessions/s1", "/sessions/s1/messages", "/sessions/s1/messages/m1", "/contacts", "/contacts/c1", "/groups", "/groups/g1", "/groups/g1/members"} {
			expected := b.request(t, "GET", prefix+path, k.Key, "", 200)
			actual := a.request(t, "GET", prefix+path, a.admin, "", 200)
			var want, got any
			if json.Unmarshal(expected, &want) != nil || json.Unmarshal(actual, &got) != nil {
				t.Fatal("invalid JSON")
			}
			w, _ := json.Marshal(want)
			g, _ := json.Marshal(got)
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("%s\nB: %s\nA: %s", path, w, g)
			}
		}
		a.request(t, "POST", prefix+"/call", a.admin, `{"name":"message.list","arguments":{"sessionID":"s1"}}`, 200)
		a.request(t, "POST", prefix+"/call", a.admin, `{"name":"message.send","arguments":{}}`, 403)
		reader, err := a.keys.Create(t.Context(), &model.APIKey{Name: "all read", AllChannels: true, AllChannelsReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(listedChannels(t, a, reader.Key)) != 2 {
			t.Fatal("allChannels omitted remote")
		}
		a.request(t, "GET", prefix+"/sessions", reader.Key, "", 200)
		denied, err := a.keys.Create(t.Context(), &model.APIKey{Name: "no grants"})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range listedChannels(t, a, denied.Key) {
			if row.ID == string(x.ID) {
				t.Fatal("ungranted caller sees remote")
			}
		}
		a.request(t, "GET", prefix+"/sessions", denied.Key, "", 403)
		a.request(t, "GET", prefix+"/contacts", denied.Key, "", 403)
		a.request(t, "POST", prefix+"/call", denied.Key, `{"name":"message.list","arguments":{"sessionID":"s1"}}`, 403)
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.APIKey, APIKeyID: string(denied.ID), ChannelAccess: true})
		if _, err := a.channels.ListMessages(ctx, x.ID, model.MessageQuery{SessionID: "s1"}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("direct caller check: %v", err)
		}
		if _, _, err := a.channels.ListContacts(t.Context(), string(x.ID), model.ContactFilter{Limit: -1}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("remote directory limit: %v", err)
		}
		first, _, err := a.channels.ListContacts(t.Context(), string(x.ID), model.ContactFilter{Limit: 1})
		if err != nil || len(first) != 1 || first[0].ID != "c1" {
			t.Fatalf("first page: %+v %v", first, err)
		}
		second, _, err := a.channels.ListContacts(t.Context(), string(x.ID), model.ContactFilter{After: model.DirectoryPosition("c1", "c1"), Limit: 1})
		if err != nil || len(second) != 1 || second[0].ID != "c2" {
			t.Fatalf("second page: %+v %v", second, err)
		}
		if _, err := a.channels.GetClient(x.ID); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("remote entered source clients: %v", err)
		}
		a.request(t, "PUT", prefix, a.admin, `{"messageBackupEnabled":true}`, 403)
		a.request(t, "POST", prefix+"/sync", a.admin, `{"refresh":true}`, 503)
		awaitLink(t, func() bool {
			contacts, _, cErr := a.store.Contacts(t.Context(), string(x.ID), model.ContactFilter{})
			groups, _, gErr := a.store.Groups(t.Context(), string(x.ID), model.GroupFilter{})
			members, _, mErr := a.store.Members(t.Context(), string(x.ID), "g1", "", model.Page{})
			return cErr == nil && len(contacts) == 2 && gErr == nil && len(groups) == 1 && mErr == nil && len(members) == 1
		})
		if h.Read().Migrator().HasTable("sessions") || h.Read().Migrator().HasTable("messages") {
			t.Fatal("remote reads created source data tables in business store")
		}
		if _, err := os.Stat(filepath.Join(a.home, "backup", string(x.ID))); !os.IsNotExist(err) {
			t.Fatalf("unexpected remote backup directory: %v", err)
		}
		var fileCount int64
		if err := h.Read().Model(&model.File{}).Where("channel_id = ?", x.ID).Count(&fileCount).Error; err != nil || fileCount != 0 {
			t.Fatalf("copied files: %d %v", fileCount, err)
		}

	})
}

func TestRemoteChannelChanges(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"rename", "scope", "read", "disabled", "restart", "remove", "both"} {
		t.Run(change, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a, b := linkPair(t, h)
				x := attachLinkedSource(t, b, "alice")
				k := fixtureReadKey(t, b, x.ID)
				a.add(t, b, k.Key)
				awaitRemoteChannel(t, a, x.ID, true)
				prefix := "/api/v1/channels/" + string(x.ID)
				switch change {
				case "rename":
					b.request(t, "PUT", prefix, b.admin, `{"name":"renamed"}`, 200)
					awaitLink(t, func() bool {
						for _, row := range listedChannels(t, a, a.admin) {
							if row.ID == string(x.ID) {
								return row.Name == "renamed"
							}
						}
						return false
					})
				case "scope", "read", "disabled":
					if change == "scope" {
						other, err := b.store.EnsureChannel(t.Context(), "fixture", "other")
						if err != nil {
							t.Fatal(err)
						}
						k.ChannelPermissions = permissionJSON(t, true, string(other.ID))
					} else if change == "read" {
						k.ChannelPermissions = permissionJSON(t, false)
					} else {
						k.Status = model.APIKeyStatusDisabled
					}
					if _, err := b.keys.Update(t.Context(), k); err != nil {
						t.Fatal(err)
					}
					awaitRemoteChannel(t, a, x.ID, false)
					a.request(t, "GET", prefix+"/contacts", a.admin, "", 503)
				case "restart":
					address := b.server.Listener.Addr().String()
					b.stop()
					awaitRemoteChannel(t, a, x.ID, false)
					b.start(t, address)
					awaitRemoteChannel(t, a, x.ID, true)
				case "remove":
					a.request(t, "DELETE", "/api/v1/remotes/nas", a.admin, "", 200)
					if _, err := a.store.Channel(t.Context(), string(x.ID)); !errors.Is(err, errors.ErrNotFound) {
						t.Fatalf("one-step remote removal kept exclusive Channel: %v", err)
					}
					if _, err := a.store.ChannelTombstone(t.Context(), x.ID); err != nil {
						t.Fatalf("one-step remote removal missing tombstone: %v", err)
					}
				case "both":
					own := attachLinkedSource(t, a, "own")

					b.add(t, a, a.admin)
					awaitRemoteChannel(t, b, own.ID, true)
					if len(listedChannels(t, a, a.admin)) != 2 || len(listedChannels(t, b, b.admin)) != 2 {
						t.Fatal("two directions duplicated/re-shared Channels")
					}
				}
			})
		})
	}
}

func TestRemoteChannelAdminKeyAndClaims(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		x := attachLinkedSource(t, b, "alice")
		a.add(t, b, b.admin)
		awaitRemoteChannel(t, a, x.ID, true)
		for _, path := range []string{remotePathForTest(x.ID, "contacts"), "/api/v1/apikeys", "/api/v1/chat/sessions"} {
			req, err := http.NewRequestWithContext(t.Context(), "GET", "http://link"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := a.links.RemoteRequest(t.Context(), x.ID, "", req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			want := 404
			if strings.HasSuffix(path, "/contacts") {
				want = 200
			}
			if response.StatusCode != want {
				t.Fatalf("link %s = %d: %s", path, response.StatusCode, body)
			}
		}
		a.request(t, "DELETE", "/api/v1/remotes/nas", a.admin, "", 200)
		localIdentity, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool { return !remoteRow(b.list(t), string(localIdentity.ID)).InboundConnected })
		if err := a.store.DeleteRemoteChannel(t.Context(), x.ID); err != nil {
			t.Fatal(err)
		}
		own, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		claimed := x
		claimed.MorningID = own.ID
		claimed.Name = "local-wins"
		if err := h.Write().Create(&claimed).Error; err != nil {
			t.Fatal(err)
		}
		a.add(t, b, b.admin)
		awaitLink(t, func() bool {
			claims, err := a.store.ListOwnershipClaims(t.Context(), model.ClaimStatusPending)
			if err != nil {
				return false
			}
			for _, cl := range claims {
				if cl.ChannelID == x.ID {
					return true
				}
			}
			return false
		})
		saved, err := a.store.Channel(t.Context(), string(x.ID))
		if err != nil || saved.MorningID != own.ID || saved.Name != "local-wins" {
			t.Fatalf("local claim replaced: %+v %v", saved, err)
		}
	})
}
func remotePathForTest(id base.ChannelID, part string) string {
	return "/api/v1/channels/" + string(id) + "/" + part
}

// This pins the raw link stream so withdrawal on A cannot mask a missing live verifier on B.
func TestRemoteChannelRechecksScopeOnEveryRequest(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		x := attachLinkedSource(t, b, "alice")
		k := fixtureReadKey(t, b, x.ID)
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		session, err := tunnel.Dial(t.Context(), b.server.URL+link.Path, http.Header{"Authorization": {"Bearer " + k.Key}, link.IdentityHeader: {link.EncodeIdentity(link.Identity{ID: local.ID, Name: local.Name, Version: link.Version})}})
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}
		done := make(chan struct{})
		go func() { defer close(done); _ = session.Serve(server) }()
		defer func() { server.Close(); session.Close(); <-done }()
		client := &http.Client{Transport: session.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		check := func(want int) {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), "GET", "http://link"+remotePathForTest(x.ID, "contacts"), nil)
			if err != nil {
				t.Fatal(err)
			}
			ancestry, err := json.Marshal([]base.MorningID{local.ID})
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Morning-Visited", string(ancestry))
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != want {
				t.Fatalf("live key request = %d, want %d: %s", res.StatusCode, want, body)
			}
		}
		check(200)
		k.ChannelPermissions = permissionJSON(t, false)
		if _, err := b.keys.Update(t.Context(), k); err != nil {
			t.Fatal(err)
		}
		check(403)
	})
}

// TestRemoteChannelAdvertisementUpdates uses a name change to identify a snapshot sent after deletion on the still-live link.
func TestRemoteChannelAdvertisementUpdates(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		if _, err := b.store.RenameMorning(t.Context(), "fixture-B"); err != nil {
			t.Fatal(err)
		}
		var narrowed atomic.Bool
		var x model.Channel
		source := channeltest.Connect(t, b.channels, linkedSource{account: "alice", narrowed: &narrowed}, func(_ context.Context, row model.Channel) (model.Channel, error) { x = row; return row, nil })
		gate := &gatedAdvertisements{Channels: b.channels}
		b.links.SetChannels(gate, b.api.LinkHandler())
		y := attachLinkedSource(t, b, "bob")
		key := fixtureReadKey(t, b, x.ID, y.ID)
		remote := a.add(t, b, key.Key)
		awaitRemoteChannel(t, a, x.ID, true)
		awaitRemoteChannel(t, a, y.ID, true)
		xPath := "/api/v1/channels/" + string(x.ID)
		yPath := "/api/v1/channels/" + string(y.ID)
		a.request(t, "DELETE", xPath, a.admin, "", 409)
		b.request(t, "DELETE", xPath, b.admin, "", 400)
		a.request(t, "PUT", yPath, a.admin, `{"alias":"other-alias","comment":"other comment"}`, 200)
		other := a.request(t, "GET", yPath, a.admin, "", 200)
		path := remotePathForTest(x.ID, "tools")
		if body := a.request(t, "GET", path, a.admin, "", 200); !strings.Contains(string(body), "message.get") {
			t.Fatalf("missing initial tool: %s", body)
		}
		a.request(t, "PUT", "/api/v1/channels/"+string(x.ID), a.admin, `{"alias":"local-alias","comment":"local comment"}`, 200)
		narrowed.Store(true)
		client := &http.Client{Transport: source.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		req, err := http.NewRequestWithContext(t.Context(), "POST", "http://morning/api/channel/events", strings.NewReader(`{"events":[{"type":"tools.changed","data":{}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("tool change: %s %v", body, err)
		}
		awaitLink(t, func() bool {
			for _, row := range a.links.RemoteCatalog() {
				if row.Channel.ID == x.ID {
					for _, tool := range row.Tools {
						if tool.Name == "message.get" {
							return false
						}
					}
					return true
				}
			}
			return false
		})
		if body := a.request(t, "GET", path, a.admin, "", 200); strings.Contains(string(body), "message.get") {
			t.Fatalf("stale tool: %s", body)
		}
		search := a.request(t, "GET", "/api/v1/channeltools?channelID="+string(x.ID)+"&q=message.list", a.admin, "", 200)
		if !strings.Contains(string(search), "message.list") || strings.Contains(string(search), "message.get") {
			t.Fatalf("remote search: %s", search)
		}
		b.request(t, "PUT", "/api/v1/channels/"+string(x.ID), b.admin, `{"name":"new-owner-name"}`, 200)
		awaitLink(t, func() bool {
			row, err := a.store.Channel(t.Context(), string(x.ID))
			if err != nil {
				t.Fatal(err)
			}
			return row.Name == "new-owner-name"
		})
		saved, err := a.store.Channel(t.Context(), string(x.ID))
		if err != nil || saved.Alias != "local-alias" || saved.Comment != "local comment" {
			t.Fatalf("local edits overwritten: %+v %v", saved, err)
		}
		if err := source.Close(); err != nil {
			t.Fatal(err)
		}
		awaitRemoteChannel(t, a, x.ID, false)
		a.request(t, "GET", remotePathForTest(x.ID, "contacts"), a.admin, "", 200)
		func() {
			gate.mu.Lock()
			defer gate.mu.Unlock()
			a.request(t, "DELETE", "/api/v1/channels/"+string(x.ID), a.admin, "", 200)
			b.request(t, "PUT", "/api/v1/channels/"+string(x.ID), b.admin, `{"name":"readmitted-owner-name"}`, 200)
		}()
		awaitLink(t, func() bool {
			row, err := a.store.Channel(t.Context(), string(x.ID))
			return err == nil && row.Name == "readmitted-owner-name"
		})
		rows := listedChannels(t, a, a.admin)
		if len(rows) != 2 {
			t.Fatalf("re-admission duplicated or removed Channels: %+v", rows)
		}
		for _, row := range rows {
			if row.ID == string(x.ID) && (row.MorningID != remote.ID || row.MorningName != "fixture-B" || row.Name != "readmitted-owner-name" || row.Alias != "" || row.Comment != "" || row.Online) {
				t.Fatalf("re-admission did not use fresh owner metadata: %+v", row)
			}
		}
		if got := a.request(t, "GET", yPath, a.admin, "", 200); string(got) != string(other) {
			t.Fatalf("re-admission changed another Channel: before=%s after=%s", other, got)
		}
		var wantTools, gotTools any
		if err := json.Unmarshal(b.request(t, "GET", path, key.Key, "", 200), &wantTools); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(a.request(t, "GET", path, a.admin, "", 200), &gotTools); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotTools, wantTools) {
			t.Fatalf("re-admitted declarations: got=%+v want=%+v", gotTools, wantTools)
		}
		catalogPath := "/api/v1/channeltools?channelID=" + string(x.ID)
		if catalog := a.request(t, "GET", catalogPath, a.admin, "", 200); !strings.Contains(string(catalog), "message.list") || strings.Contains(string(catalog), "message.get") {
			t.Fatalf("re-admitted tool catalog: %s", catalog)
		}

		key.ChannelPermissions = permissionJSON(t, true, string(y.ID))
		if _, err := b.keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool {
			for _, row := range a.links.RemoteCatalog() {
				if row.Channel.ID == x.ID {
					return false
				}
			}
			return true
		})
		a.request(t, "GET", xPath, a.admin, "", 200)
		a.request(t, "DELETE", xPath, a.admin, "", 200)
		assertDeleted := func() {
			t.Helper()
			a.request(t, "GET", xPath, a.admin, "", 404)
			var catalog struct {
				Data ChannelToolsResp `json:"data"`
			}
			body := a.request(t, "GET", catalogPath, a.admin, "", 200)
			if err := json.Unmarshal(body, &catalog); err != nil {
				t.Fatal(err)
			}
			if len(catalog.Data.Items) != 0 {
				t.Fatalf("deleted Channel remains in tool catalog: %s", body)
			}
		}
		assertDeleted()
		for _, name := range []string{"later-snapshot", "last-snapshot"} {
			b.request(t, "PUT", yPath, b.admin, `{"name":"`+name+`"}`, 200)
			awaitLink(t, func() bool {
				row, err := a.store.Channel(t.Context(), string(y.ID))
				return err == nil && row.Name == name
			})
			assertDeleted()
		}
	})
}

// gatedAdvertisements keeps owner edits between two complete advertisement scans.
type gatedAdvertisements struct {
	link.Channels
	mu sync.Mutex
}

func (g *gatedAdvertisements) Advertisements(ctx context.Context) ([]model.RemoteChannel, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Channels.Advertisements(ctx)
}

func TestRemoteChannelNameSnapshots(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"swap", "withdraw"} {
		t.Run(change, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a, b := linkPair(t, h)
				x := attachLinkedSource(t, b, "alice")
				y := attachLinkedSource(t, b, "bob")
				gate := &gatedAdvertisements{Channels: b.channels}
				b.links.SetChannels(gate, b.api.LinkHandler())
				k := fixtureReadKey(t, b, x.ID, y.ID)
				remote := a.add(t, b, k.Key)
				awaitRemoteChannel(t, a, x.ID, true)
				awaitRemoteChannel(t, a, y.ID, true)
				a.request(t, "PUT", "/api/v1/channels/"+string(x.ID), a.admin, `{"alias":"home","comment":"local note"}`, 200)
				if change == "withdraw" {
					k.ChannelPermissions = permissionJSON(t, true, string(y.ID))
					if _, err := b.keys.Update(t.Context(), k); err != nil {
						t.Fatal(err)
					}
					awaitRemoteChannel(t, a, x.ID, false)
				}
				func() {
					gate.mu.Lock()
					defer gate.mu.Unlock()
					b.request(t, "PUT", "/api/v1/channels/"+string(x.ID), b.admin, `{"name":"temporary"}`, 200)
					b.request(t, "PUT", "/api/v1/channels/"+string(y.ID), b.admin, `{"name":"alice"}`, 200)
					if change == "swap" {
						b.request(t, "PUT", "/api/v1/channels/"+string(x.ID), b.admin, `{"name":"bob"}`, 200)
					}
				}()
				wantX := "bob"
				if change == "withdraw" {
					wantX = "alice"
				}
				deadline := time.NewTimer(5 * time.Second)
				defer deadline.Stop()
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				var gotX, gotY ChannelResp
				for {
					for _, row := range listedChannels(t, a, a.admin) {
						if row.ID == string(x.ID) {
							gotX = row
						}
						if row.ID == string(y.ID) {
							gotY = row
						}
					}
					if gotX.Name == wantX && gotX.Online == (change == "swap") && gotY.Name == "alice" && gotY.Online {
						break
					}
					state := remoteRow(a.list(t), remote.ID)
					if state.LastError != "" {
						t.Fatalf("valid owner %s snapshot refused: X=%+v Y=%+v link state=%+v", change, gotX, gotY, state)
					}
					select {
					case <-deadline.C:
						t.Fatalf("owner %s snapshot not reflected: X=%+v Y=%+v link state=%+v", change, gotX, gotY, state)
					case <-ticker.C:
					}
				}
				if gotX.Alias != "home" || gotX.Comment != "local note" {
					t.Fatalf("local edits lost: %+v", gotX)
				}
				body := a.request(t, "GET", remotePathForTest(y.ID, "sessions"), a.admin, "", 200)
				if !strings.Contains(string(body), "Fixture session") {
					t.Fatalf("Y read: %s", body)
				}
				if change == "swap" {
					body = a.request(t, "GET", remotePathForTest(x.ID, "sessions"), a.admin, "", 200)
					if !strings.Contains(string(body), "Fixture session") {
						t.Fatalf("X read: %s", body)
					}
				} else {
					a.request(t, "GET", remotePathForTest(x.ID, "sessions"), a.admin, "", 503)
					for _, ref := range []string{"alice", "nas/alice"} {
						body = a.request(t, "GET", "/api/v1/resolve?ref="+ref, a.admin, "", 409)
						if !strings.Contains(string(body), string(x.ID)) || !strings.Contains(string(body), string(y.ID)) {
							t.Fatalf("ambiguous %s: %s", ref, body)
						}
					}
				}
			})
		})
	}
}
