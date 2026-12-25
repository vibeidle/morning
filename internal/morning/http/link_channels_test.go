package http

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestLinkAdminKeyRoutes(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		for _, admin := range []bool{true, false} {
			name := "all-channels"
			if admin {
				name = "admin"
			}
			t.Run(name, func(t *testing.T) {
				a, b := linkPair(t, databasetest.Open(t, h.Backend()))
				trace := &sendTrace{}
				x := linkedWriter(t, b, trace)
				y := attachLinkedSource(t, b, "alice")
				empty, err := b.store.EnsureChannel(t.Context(), "link-fixture", "empty")
				if err != nil {
					t.Fatal(err)
				}
				key := b.admin
				if !admin {
					k, err := b.keys.Create(t.Context(), &model.APIKey{Name: "all channels", AllChannels: true})
					if err != nil {
						t.Fatal(err)
					}
					key = k.Key
				}
				a.add(t, b, key)
				awaitRemoteChannel(t, a, x, true)
				awaitRemoteChannel(t, a, y.ID, true)
				for _, id := range []base.ChannelID{x, y.ID} {
					path := remotePathForTest(id, "tools")
					want := b.request(t, "GET", path, key, "", 200)
					got := a.request(t, "GET", path, a.admin, "", 200)
					var local, remote any
					if err := json.Unmarshal(want, &local); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(got, &remote); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(local, remote) {
						t.Fatalf("Channel %s tools = %s; want %s", id, got, want)
					}
				}
				info := a.request(t, "POST", remotePathForTest(x, "call"), a.admin, `{"name":"channel.info","arguments":{}}`, 200)
				if !strings.Contains(string(info), `"displayName":"writer"`) {
					t.Fatalf("Channel X read = %s", info)
				}
				sessions := a.request(t, "GET", remotePathForTest(y.ID, "sessions"), a.admin, "", 200)
				if !strings.Contains(string(sessions), `"id":"s1"`) || !strings.Contains(string(sessions), `"name":"Fixture session"`) {
					t.Fatalf("Channel Y read = %s", sessions)
				}
				requireLinkedSend(t, linkedSend(t.Context(), a, x, base.NewToolCallID(), "admin-link"), 200)
				assertSendOrder(t, trace, "admin-link")

				request := func(path string, want int) []byte {
					t.Helper()
					req := httptest.NewRequestWithContext(t.Context(), "GET", "http://link"+path, nil)
					res, err := a.links.RemoteRequest(t.Context(), x, "", req)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					body, err := io.ReadAll(res.Body)
					if err != nil {
						t.Fatal(err)
					}
					if res.StatusCode != want {
						t.Fatalf("link GET %s = %d: %s; want %d", path, res.StatusCode, body, want)
					}
					return body
				}
				request(remotePathForTest(y.ID, "sessions"), http.StatusOK)
				for _, path := range []string{"/api/v1/apikeys", "/api/v1/chat/sessions"} {
					request(path, http.StatusNotFound)
				}
				if admin {
					body := request(remotePathForTest(empty.ID, "tools"), http.StatusOK)
					if !strings.Contains(string(body), `"items":[]`) {
						t.Fatalf("empty Channel tools = %s", body)
					}
					awaitRemoteChannel(t, a, empty.ID, false)
				} else {
					request(remotePathForTest(empty.ID, "tools"), http.StatusForbidden)
				}
				rows := listedChannels(t, a, a.admin)
				if slices.ContainsFunc(rows, func(row ChannelResp) bool { return row.ID == string(empty.ID) }) != admin {
					t.Fatalf("empty Channel visibility for %s: %+v", name, rows)
				}
				missing := httptest.NewRecorder()
				b.api.LinkHandler().ServeHTTP(missing, httptest.NewRequestWithContext(t.Context(), "GET", remotePathForTest(y.ID, "tools"), nil))
				if missing.Code != http.StatusForbidden {
					t.Fatalf("missing link principal = %d; want 403", missing.Code)
				}
			})
		}
	})
}
