package http

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func shareChannels(t *testing.T, a *linkInstance, ref string, ids ...base.ChannelID) {
	t.Helper()
	values := make([]base.ChannelPermission, len(ids))
	for i, id := range ids {
		values[i] = base.ChannelPermission{ChannelID: string(id)}
	}
	raw, err := json.Marshal(RemoteSharesReq{ChannelPermissions: &values})
	if err != nil {
		t.Fatal(err)
	}
	a.request(t, "PUT", "/api/v1/remotes/"+ref+"/shares", a.admin, string(raw), 200)
}

func TestLinkSharingReads(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		x := attachLinkedSource(t, a, "shared")
		y := attachLinkedSource(t, a, "hidden")
		own := attachLinkedSource(t, b, "private")
		if err := a.store.SaveContact(t.Context(), model.Contact{ChannelID: x.ID, ID: "c1", Name: "Synthetic contact", DisplayName: "Synthetic contact", SortName: "c1"}); err != nil {
			t.Fatal(err)
		}
		if err := a.store.SaveGroup(t.Context(), model.Group{ChannelID: x.ID, ID: "g1", Name: "Synthetic group", DisplayName: "Synthetic group", SortName: "g1"}, nil); err != nil {
			t.Fatal(err)
		}
		raw := b.request(t, "POST", "/api/v1/apikeys", b.admin, `{"name":"sharing only","morningAccess":true}`, 201)
		var created struct {
			Data APIKeyResp `json:"data"`
		}
		if err := json.Unmarshal(raw, &created); err != nil {
			t.Fatal(err)
		}
		k := created.Data
		if !k.MorningAccess || k.AllChannels || len(k.ChannelPermissions) > 0 {
			t.Fatalf("permissions: %+v", k)
		}
		remote := a.add(t, b, k.Key)
		if rows := listedChannels(t, b, b.admin); len(rows) != 1 || rows[0].ID != string(own.ID) {
			t.Fatalf("default share: %+v", rows)
		}
		if rows := listedChannels(t, b, k.Key); len(rows) != 0 {
			t.Fatalf("morning access granted reads: %+v", rows)
		}
		b.request(t, "GET", remotePathForTest(own.ID, "sessions"), k.Key, "", 403)
		denied := fixtureReadKey(t, a, x.ID)
		a.request(t, "PUT", "/api/v1/remotes/"+remote.ID+"/shares", denied.Key, `{"channelPermissions":[]}`, 403)
		for _, body := range []string{`{}`, `{"channelPermissions":null}`, `{"channelPermissions":["invalid"]}`, `{"channelPermissions":[]} {}`} {
			a.request(t, "PUT", "/api/v1/remotes/"+remote.ID+"/shares", a.admin, body, 400)
		}
		cli := platform.NewLocal(filepath.Join(a.home, "run", "channel.sock"))
		defer cli.Close()
		shared, err := cli.ShareRemote(t.Context(), remote.ID, []base.ChannelPermission{{ChannelID: string(x.ID), ReadOnly: true}})
		if err != nil || !reflect.DeepEqual(shared.SharedChannelPermissions, []base.ChannelPermission{{ChannelID: string(x.ID), ReadOnly: true}}) {
			t.Fatalf("CLI share: %+v %v", shared, err)
		}
		awaitRemoteChannel(t, b, x.ID, true)
		rows := listedChannels(t, b, b.admin)
		count := 0
		local, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if received := remoteRow(b.list(t), string(local.ID)).ReceivedChannelIDs; !reflect.DeepEqual(received, []string{string(x.ID)}) {
			t.Fatalf("received selection: %v", received)
		}
		for _, row := range rows {
			if row.ID == string(y.ID) {
				t.Fatal("unselected Channel shared")
			}
			if row.ID == string(x.ID) {
				count++
				if !row.Remote || row.MorningID != string(local.ID) {
					t.Fatalf("owner: %+v", row)
				}
			}
		}
		if count != 1 {
			t.Fatalf("merged rows=%d", count)
		}
		tools := b.request(t, "GET", remotePathForTest(x.ID, "tools"), b.admin, "", 200)
		if strings.Contains(string(tools), "message.send") || !strings.Contains(string(tools), "message.list") {
			t.Fatalf("tools: %s", tools)
		}
		b.request(t, "POST", remotePathForTest(x.ID, "call"), b.admin, `{"name":"message.send","arguments":{}}`, 403)
		b.request(t, "POST", remotePathForTest(x.ID, "call"), b.admin, `{"name":"message.list","arguments":{"sessionID":"s1"}}`, 200)
		for _, path := range []string{"sessions", "sessions/s1/messages", "contacts", "groups"} {
			want := a.request(t, "GET", remotePathForTest(x.ID, path), a.admin, "", 200)
			got := b.request(t, "GET", remotePathForTest(x.ID, path), b.admin, "", 200)
			var w, g any
			if json.Unmarshal(want, &w) != nil || json.Unmarshal(got, &g) != nil || !reflect.DeepEqual(w, g) {
				t.Fatalf("%s: A=%s B=%s", path, want, got)
			}
		}
		nonreader, err := b.keys.Create(t.Context(), &model.APIKey{Name: "unprivileged"})
		if err != nil {
			t.Fatal(err)
		}
		b.request(t, "GET", remotePathForTest(x.ID, "sessions"), nonreader.Key, "", 403)
		b.request(t, "POST", remotePathForTest(x.ID, "call"), nonreader.Key, `{"name":"message.list","arguments":{"sessionID":"s1"}}`, 403)
		for _, path := range []string{remotePathForTest(x.ID, "contacts"), remotePathForTest(y.ID, "contacts"), "/api/v1/apikeys", "/api/v1/chat/sessions"} {
			req, err := http.NewRequestWithContext(t.Context(), "GET", "http://link"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := b.links.RemoteRequest(t.Context(), x.ID, "", req)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			want := 404
			if strings.HasSuffix(path, "/contacts") {
				want = 403
				if path == remotePathForTest(x.ID, "contacts") {
					want = 200
				}
			}
			if response.StatusCode != want {
				t.Fatalf("reverse %s=%d: %s", path, response.StatusCode, data)
			}
		}
		a.request(t, "DELETE", "/api/v1/remotes/"+remote.ID, a.admin, "", 200)
		awaitRemoteChannel(t, b, x.ID, false)
		listed, err := cli.Remotes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range listed {
			if row.ID == remote.ID && len(row.SharedChannelPermissions) != 0 {
				t.Fatal("removal retained shares")
			}
		}
	})
}

func TestLinkSharingPermissionAndSources(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unshare", "permission", "invalid-key", "restart", "merged"} {
		t.Run(change, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a, b := linkPair(t, h)
				x := attachLinkedSource(t, a, "shared")
				y := attachLinkedSource(t, a, "hidden")
				k, err := b.keys.Create(t.Context(), &model.APIKey{Name: "sharing"})
				if err != nil {
					t.Fatal(err)
				}
				remote := a.add(t, b, k.Key)
				shareChannels(t, a, remote.ID, x.ID)
				awaitLink(t, func() bool {
					if len(listedChannels(t, b, b.admin)) != 0 {
						t.Fatal("share admitted without morning access")
					}
					return strings.Contains(remoteRow(a.list(t), remote.ID).ShareError, "403")
				})
				if len(listedChannels(t, b, b.admin)) != 0 {
					t.Fatal("share admitted without morning access")
				}
				b.request(t, "PUT", "/api/v1/apikeys/"+string(k.ID), b.admin, `{"morningAccess":true}`, 200)
				awaitRemoteChannel(t, b, x.ID, true)
				awaitLink(t, func() bool { return remoteRow(a.list(t), remote.ID).ShareError == "" })
				var reverse *model.APIKey
				if change == "merged" {
					b.request(t, "GET", remotePathForTest(x.ID, "sessions"), b.admin, "", 200)
					reverse, err = a.keys.Create(t.Context(), &model.APIKey{Name: "reverse", Admin: true})
					if err != nil {
						t.Fatal(err)
					}
					b.add(t, a, reverse.Key)
					reverse.Admin = false
					reverse.ChannelPermissions = permissionJSON(t, true, string(x.ID), string(y.ID))
					if _, err := a.keys.Update(t.Context(), reverse); err != nil {
						t.Fatal(err)
					}
					awaitRemoteChannel(t, b, y.ID, true)
					body, _ := json.Marshal(RemoteSharesReq{ChannelPermissions: new([]base.ChannelPermission{{ChannelID: string(x.ID)}})})
					b.request(t, "PUT", "/api/v1/remotes/nas/shares", b.admin, string(body), 400)

				}
				switch change {
				case "restart":
					address := a.server.Listener.Addr().String()
					a.stop()
					awaitRemoteChannel(t, b, x.ID, false)
					a.start(t, address)
					awaitRemoteChannel(t, b, x.ID, true)
					b.request(t, "GET", remotePathForTest(x.ID, "sessions"), b.admin, "", 200)
					shareChannels(t, a, remote.ID)
				case "unshare", "merged":
					shareChannels(t, a, remote.ID)
				case "permission":
					b.request(t, "PUT", "/api/v1/apikeys/"+string(k.ID), b.admin, `{"morningAccess":false}`, 200)
				case "invalid-key":
					b.request(t, "PUT", "/api/v1/apikeys/"+string(k.ID), b.admin, `{"status":2}`, 200)
				}
				if change == "merged" {
					awaitLink(t, func() bool {
						req, err := http.NewRequestWithContext(t.Context(), "GET", b.server.URL+remotePathForTest(x.ID, "sessions"), nil)
						if err != nil {
							t.Fatal(err)
						}
						req.Header.Set("Authorization", "Bearer "+b.admin)
						res, err := b.server.Client().Do(req)
						if err != nil {
							t.Fatal(err)
						}
						body, err := io.ReadAll(res.Body)
						res.Body.Close()
						if err != nil {
							t.Fatal(err)
						}
						return res.StatusCode == 200 && strings.Contains(string(body), "Fixture session")
					})
					rows := listedChannels(t, b, b.admin)
					count := 0
					for _, row := range rows {
						if row.ID == string(x.ID) {
							count++
							if !row.Online {
								t.Fatal("remaining source offline")
							}
						}
					}
					if count != 1 {
						t.Fatalf("merged rows: %+v", rows)
					}
					reverse.ChannelPermissions = permissionJSON(t, true, string(y.ID))
					if _, err := a.keys.Update(t.Context(), reverse); err != nil {
						t.Fatal(err)
					}
				}
				awaitRemoteChannel(t, b, x.ID, false)
				b.request(t, "GET", remotePathForTest(x.ID, "sessions"), b.admin, "", 503)
			})
		})
	}
}

// Retain the actual accepted transport to test A's authorization after unsharing,
// independently of whether B has already processed the withdrawing snapshot.
func TestLinkShareSelectionRecheckedOnStream(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		x := attachLinkedSource(t, a, "shared")
		accepted := make(chan *tunnel.Session, 1)
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header, err := b.links.IdentityHeader(r.Context())
			if err != nil {
				http.Error(w, "identity", 500)
				return
			}
			w.Header().Set(link.IdentityHeader, header)
			err = b.links.Accept(r.Context(), r.Header.Get(link.IdentityHeader), b.admin, func() (*tunnel.Session, error) {
				s, err := tunnel.Upgrade(w, r)
				if err == nil {
					accepted <- s
				}
				return s, err
			})
			if err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		defer endpoint.Close()
		remote, err := a.links.Add(t.Context(), endpoint.URL, b.admin, nil)
		if err != nil {
			t.Fatal(err)
		}
		var session *tunnel.Session
		select {
		case session = <-accepted:
		case <-time.After(5 * time.Second):
			t.Fatal("no accepted link")
		}
		client := &http.Client{Transport: session.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		check := func(want int) {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), "GET", "http://link"+remotePathForTest(x.ID, "contacts"), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+a.admin)
			req.Header.Set("Cookie", "synthetic-admin-cookie")
			ancestry, err := json.Marshal([]base.MorningID{remote.Instance.ID})
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Morning-Visited", string(ancestry))
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != want {
				t.Fatalf("share read=%d want=%d: %s", response.StatusCode, want, body)
			}
		}
		shareChannels(t, a, string(remote.Instance.ID), x.ID)
		check(200)
		shareChannels(t, a, string(remote.Instance.ID))
		check(403)
	})
}

func TestMixedPermissionsAcrossLinks(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		x, y, z := attachLinkedSource(t, b, "X"), attachLinkedSource(t, b, "Y"), attachLinkedSource(t, b, "Z")
		grants := []base.ChannelPermission{{ChannelID: string(x.ID)}, {ChannelID: string(y.ID), ReadOnly: true}}
		value, err := sqltype.EncodeJSON(grants)
		if err != nil {
			t.Fatal(err)
		}
		key, err := b.keys.Create(t.Context(), &model.APIKey{ChannelPermissions: value})
		if err != nil {
			t.Fatal(err)
		}
		remote := a.add(t, b, key.Key)
		awaitRemoteChannel(t, a, x.ID, true)
		awaitRemoteChannel(t, a, y.ID, true)
		for _, row := range listedChannels(t, a, a.admin) {
			if row.ID == string(z.ID) {
				t.Fatal("ungranted Channel advertised")
			}
		}
		for _, id := range []base.ChannelID{x.ID, y.ID} {
			raw := a.request(t, "GET", remotePathForTest(id, "tools"), a.admin, "", 200)
			var result struct {
				Data ChannelToolSpecsResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Data.Items) == 0 {
				t.Fatal("missing read tools")
			}
			write := false
			for _, tool := range result.Data.Items {
				write = write || !tool.ReadOnly
			}
			if write != (id == x.ID) {
				t.Fatalf("link write grant for %s = %t", id, write)
			}
			a.request(t, "GET", remotePathForTest(id, "sessions"), a.admin, "", 200)
			want := 403
			if id == x.ID {
				want = 400
			}
			a.request(t, "POST", remotePathForTest(id, "call"), a.admin, `{"name":"message.send","arguments":{}}`, want)
		}
		localX, localY := attachLinkedSource(t, a, "local-X"), attachLinkedSource(t, a, "local-Y")
		selected := []base.ChannelPermission{{ChannelID: string(localX.ID)}, {ChannelID: string(localY.ID), ReadOnly: true}}
		body, err := json.Marshal(RemoteSharesReq{ChannelPermissions: &selected})
		if err != nil {
			t.Fatal(err)
		}
		raw := a.request(t, "PUT", "/api/v1/remotes/"+remote.ID+"/shares", a.admin, string(body), 200)
		var result struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(result.Data.SharedChannelPermissions, selected) {
			t.Fatalf("mixed share round-trip: %+v", result)
		}
		for _, invalid := range []string{`{"channelPermissions":[],"allChannels":true}`, fmt.Sprintf(`{"channelPermissions":[{"channelID":%q}]}`, x.ID)} {
			a.request(t, "PUT", "/api/v1/remotes/"+remote.ID+"/shares", a.admin, invalid, 400)
		}
	})
}
