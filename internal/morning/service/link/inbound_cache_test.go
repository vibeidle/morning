package link

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestInboundDisconnectRetainsDeclarations(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		b, key := newTeardownService(t, h, nil)
		owner := Identity{ID: base.NewMorningID(), Name: "synthetic-owner", Version: Version}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := b.Accept(r.Context(), r.Header.Get(IdentityHeader), key, func() (*tunnel.Session, error) {
				return tunnel.Upgrade(w, r)
			}); err != nil {
				t.Errorf("accept: %v", err)
			}
		}))
		t.Cleanup(server.Close)
		connect := func() (*http.Client, func()) {
			t.Helper()
			session, err := tunnel.Dial(t.Context(), server.URL+Path, http.Header{IdentityHeader: {EncodeIdentity(owner)}})
			if err != nil {
				t.Fatal(err)
			}
			peer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})}
			done := make(chan struct{})
			go func() { defer close(done); _ = session.Serve(peer) }()
			client := &http.Client{Transport: session.Transport()}
			t.Cleanup(func() { client.CloseIdleConnections(); _ = session.Close(); _ = peer.Close(); <-done })
			return client, func() {
				t.Helper()
				b.mu.Lock()
				c := b.inbound[owner.ID]
				b.mu.Unlock()
				if err := session.Close(); err != nil {
					t.Fatal(err)
				}
				<-c.done
				assertInboundListing(t, b, owner.ID, false)
			}
		}
		read, ok := channelclient.StandardTool("session.list")
		if !ok {
			t.Fatal("missing session.list declaration")
		}
		write, ok := channelclient.StandardTool("message.send")
		if !ok {
			t.Fatal("missing message.send declaration")
		}
		id := base.NewChannelID()
		item := advertisement{ID: id, MorningID: owner.ID, MorningName: owner.Name, Permission: permissionAll, OwnerTimestamp: time.Now().UTC(), Type: "fixture", AccountID: "shared", Name: "shared", Online: true, Tools: []channelclient.ToolSpec{read, write}}
		push := func(client *http.Client, items ...advertisement) error {
			t.Helper()
			data, err := json.Marshal(struct {
				Items []advertisement `json:"items"`
			}{Items: items})
			if err != nil {
				t.Fatal(err)
			}
			return pushAdvertisement(t.Context(), client, data)
		}
		assertCatalog := func(online bool, names ...string) {
			t.Helper()
			rows := b.RemoteCatalog()
			if len(names) == 0 {
				if len(rows) != 0 {
					t.Fatalf("withdrawn declarations remain: %+v", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].Channel.ID != id || rows[0].Online != online || len(rows[0].Tools) != len(names) {
				t.Fatalf("want online=%t tools=%v, got %+v", online, names, rows)
			}
			for i, name := range names {
				if tool := rows[0].Tools[i]; tool.Name != name || tool.Online != online {
					t.Fatalf("want %s online=%t, got %+v", name, online, tool)
				}
			}
		}
		client, disconnect := connect()
		if err := push(client, item); err != nil {
			t.Fatal(err)
		}
		assertCatalog(true, "message.send", "session.list")
		disconnect()
		if _, err := b.store.Channel(t.Context(), string(id)); err != nil {
			t.Fatalf("retained row missing: %v", err)
		}
		assertCatalog(false, "message.send", "session.list")
		request := httptest.NewRequest(http.MethodPost, "http://link/call", nil)
		response, err := b.RemoteRequest(t.Context(), id, "message.send", request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("offline call status = %d", response.StatusCode)
		}

		if err := b.Accept(t.Context(), EncodeIdentity(owner), key, func() (*tunnel.Session, error) {
			return nil, errors.ErrUnavailable
		}); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("failed upgrade: %v", err)
		}
		assertCatalog(false, "message.send", "session.list")
		client, disconnect = connect()
		assertCatalog(false, "message.send", "session.list")
		item.Tools = []channelclient.ToolSpec{read}
		if err := push(client, item); err != nil {
			t.Fatal(err)
		}
		assertCatalog(true, "session.list")
		if err := push(client); err != nil {
			t.Fatal(err)
		}
		assertCatalog(false)
		disconnect()
		assertCatalog(false)

		client, disconnect = connect()
		if err := push(client, item); err != nil {
			t.Fatal(err)
		}
		disconnect()
		assertCatalog(false, "session.list")
		if err := b.Remove(t.Context(), string(owner.ID)); err != nil {
			t.Fatalf("one-step remove with retained Channel: %v", err)
		}
		if _, err := b.store.ChannelTombstone(t.Context(), id); err != nil {
			t.Fatalf("missing tombstone after one-step removal: %v", err)
		}
		if _, err := b.get(t.Context(), owner.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("removed owner still listed: %v", err)
		}
	})
}
