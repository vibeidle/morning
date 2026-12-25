// Package sync_test verifies Channel sync commits and rollback through real SDK connections on both database backends.
package sync_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	channels "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestMain(m *testing.M) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return nil, fmt.Errorf("non-loopback HTTP address: %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	http.DefaultTransport = transport
	os.Exit(databasetest.Main(m, func(ctx context.Context, h *database.Handle) error { return db.New(h).Migrate(ctx) }))
}

type syncChannelAuthorizer struct{}

func (syncChannelAuthorizer) ChannelAccess(_ context.Context, authorization string) (*auth.Principal, error) {
	token, ok := auth.ParseBearer([]string{authorization}, false)
	if !ok || token != "sync-reader" {
		return nil, errors.ErrUnauthenticated
	}
	return &auth.Principal{Subject: "sync-user", Kind: auth.LocalAdmin}, nil
}

func syncServer(t *testing.T, store *db.Store, cooldown time.Duration) *httptest.Server {
	t.Helper()
	settings := setting.New(store)
	if _, err := settings.Initialize(t.Context(), model.SystemSettings{}); err != nil {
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
	service, err := channels.New(4, channels.ToolConfig{Timeout: time.Second, TimeoutMax: time.Second, SyncCooldown: cooldown}, store, syncChannelAuthorizer{}, hub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Error(err)
		}
	})
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "sync_test"}, "", auth.Verifiers{Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
		if token != "sync-reader" {
			return nil, errors.ErrUnauthenticated
		}
		return &auth.Principal{Subject: "sync-user", Kind: auth.LocalAdmin}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	var cfg conf.Config
	defaults := viper.New()
	cfg.SetDefaults(defaults)
	if err := defaults.Unmarshal(&cfg); err != nil {
		t.Fatal(err)
	}
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logs.Close(); err != nil {
			t.Error(err)
		}
	})
	api, err := morninghttp.New(morninghttp.Deps{Config: cfg.HTTP, Logs: logs, Auth: authentication, Channels: service, Events: hub, CallTimeout: time.Second, Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	return server
}

// syncSource waits for the initial sync to release its gate; committed contacts can become visible before then.
func syncSource(t *testing.T, server *httptest.Server, account string, fixture testsource.Fixture) (*channel.Service, *testsource.Source, string) {
	t.Helper()
	source := testsource.NewWithFixture(fixture)
	sdk, err := channel.New(channel.Config{MorningURL: server.URL, Key: "sync-reader", Info: channelmodel.Info{ChannelType: testsource.ChannelType, AccountID: account, DisplayName: account, SelfID: "self"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Register(sdk); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- sdk.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	var id string
	wait(t, func() bool {
		var page struct {
			Items []struct {
				ID        string `json:"id"`
				AccountID string `json:"accountID"`
				Online    bool   `json:"online"`
			} `json:"items"`
		}
		request(t, server, http.MethodGet, "/api/v1/channels", "", http.StatusOK, &page)
		for _, item := range page.Items {
			if item.AccountID == account && item.Online {
				id = item.ID
				return true
			}
		}
		return false
	})
	wait(t, func() bool {
		return len(readPage[channelmodel.Contact](t, server, id, "/contacts")) == len(fixture.Contacts)
	})
	request(t, server, http.MethodPost, "/api/v1/channels/"+id+"/sync", `{}`, http.StatusOK, nil)
	return sdk, source, id
}

func wait(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("directory did not reach the expected state")
		}
	}
}

func request(t *testing.T, server *httptest.Server, method, path, body string, wantStatus int, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer sync-reader")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, wantStatus, raw)
	}
	var envelope struct {
		Code string         `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if wantStatus == http.StatusOK && envelope.Code != "ok" {
		t.Fatalf("API error: %s", raw)
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
}

func readPage[T any](t *testing.T, server *httptest.Server, id, path string) []T {
	t.Helper()
	var page struct {
		Items []T `json:"items"`
	}
	request(t, server, http.MethodGet, "/api/v1/channels/"+id+path+"?limit=500", "", http.StatusOK, &page)
	return page.Items
}

func report(t *testing.T, sdk *channel.Service, delta channelmodel.SyncDelta) {
	t.Helper()
	status, err := sdk.ReportSyncDelta(t.Context(), delta)
	if err != nil || status != channelmodel.SyncAccepted {
		t.Fatalf("delta = %q, %v; want accepted", status, err)
	}
}

func TestSyncReplacesGroupFieldsAndMembers(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		server := syncServer(t, store, 0)
		fixture := testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
		for _, id := range []string{"g1", "g2"} {
			fixture.Groups = append(fixture.Groups, channelmodel.Group{ID: id, Name: "old", DisplayName: "display", SortName: "sort", Remark: "remark", AvatarURL: "https://example.test/avatar", Announcement: "notice", OwnerID: "a", Payload: jsontext.Value(`{"tag":"old"}`), Members: []channelmodel.GroupMember{{ContactID: "a", NickName: "first"}, {ContactID: "b", NickName: "second"}}})
		}
		sdk, _, id := syncSource(t, server, "replace", fixture)
		for _, group := range fixture.Groups {
			var before channelmodel.Group
			request(t, server, http.MethodGet, "/api/v1/channels/"+id+"/groups/"+group.ID, "", http.StatusOK, &before)
			want := group
			want.Members = nil
			if !reflect.DeepEqual(before, want) {
				t.Fatalf("baseline group = %+v, want %+v", before, want)
			}
			if got := readPage[channelmodel.GroupMember](t, server, id, "/groups/"+group.ID+"/members"); !reflect.DeepEqual(got, group.Members) {
				t.Fatalf("baseline members = %+v", got)
			}
		}
		replacement := channelmodel.GroupMember{ContactID: "c", NickName: "replacement"}
		report(t, sdk, channelmodel.SyncDelta{Seq: 2, Groups: []channelmodel.Group{{ID: "g1", Members: []channelmodel.GroupMember{replacement}}, {ID: "g2"}}})
		for _, groupID := range []string{"g1", "g2"} {
			var got channelmodel.Group
			request(t, server, http.MethodGet, "/api/v1/channels/"+id+"/groups/"+groupID, "", http.StatusOK, &got)
			if !reflect.DeepEqual(got, channelmodel.Group{ID: groupID}) {
				t.Fatalf("group source fields not cleared: %+v", got)
			}
			members := readPage[channelmodel.GroupMember](t, server, id, "/groups/"+groupID+"/members")
			if groupID == "g1" && !reflect.DeepEqual(members, []channelmodel.GroupMember{replacement}) || groupID == "g2" && len(members) != 0 {
				t.Fatalf("%s members were not replaced: %+v", groupID, members)
			}
		}
	})
}

func TestEmptySyncPreservesOtherChannelDirectory(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		server := syncServer(t, store, 0)
		fixture := testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "a", Name: "Alice"}}, Groups: []channelmodel.Group{{ID: "g", Name: "Group", Members: []channelmodel.GroupMember{{ContactID: "a", NickName: "member"}}}}}
		_, source, id := syncSource(t, server, "cleared", fixture)
		_, _, neighbor := syncSource(t, server, "neighbor", fixture)
		for _, channelID := range []string{id, neighbor} {
			if contacts := readPage[channelmodel.Contact](t, server, channelID, "/contacts"); len(contacts) != 1 || contacts[0].ID != "a" || contacts[0].Name != "Alice" {
				t.Fatalf("baseline contacts = %+v", contacts)
			}
			if groups := readPage[channelmodel.Group](t, server, channelID, "/groups"); len(groups) != 1 || groups[0].Name != "Group" {
				t.Fatalf("baseline groups = %+v", groups)
			}
			if members := readPage[channelmodel.GroupMember](t, server, channelID, "/groups/g/members"); !reflect.DeepEqual(members, fixture.Groups[0].Members) {
				t.Fatalf("baseline members = %+v", members)
			}
		}
		source.Replace(testsource.Fixture{})
		request(t, server, http.MethodPost, "/api/v1/channels/"+id+"/sync", `{}`, http.StatusOK, nil)
		if contacts := readPage[channelmodel.Contact](t, server, id, "/contacts"); len(contacts) != 0 {
			t.Fatalf("empty full retained contacts: %+v", contacts)
		}
		if groups := readPage[channelmodel.Group](t, server, id, "/groups"); len(groups) != 0 {
			t.Fatalf("empty full retained groups: %+v", groups)
		}
		if members := readPage[channelmodel.GroupMember](t, server, id, "/groups/g/members"); len(members) != 0 {
			t.Fatalf("empty full retained members: %+v", members)
		}
		if contacts := readPage[channelmodel.Contact](t, server, neighbor, "/contacts"); len(contacts) != 1 || contacts[0].ID != "a" || contacts[0].Name != "Alice" {
			t.Fatalf("neighbor contacts changed: %+v", contacts)
		}
		if groups := readPage[channelmodel.Group](t, server, neighbor, "/groups"); !reflect.DeepEqual(groups, []channelmodel.Group{{ID: "g", Name: "Group"}}) {
			t.Fatalf("neighbor groups changed: %+v", groups)
		}
		if members := readPage[channelmodel.GroupMember](t, server, neighbor, "/groups/g/members"); !reflect.DeepEqual(members, fixture.Groups[0].Members) {
			t.Fatalf("neighbor members changed: %+v", members)
		}
	})
}

func TestSyncDeltaRemovesGroupFromPublicDirectory(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		server := syncServer(t, store, 0)
		fixture := testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "a"}}, Groups: []channelmodel.Group{{ID: "g", Name: "Group", Members: []channelmodel.GroupMember{{ContactID: "a"}}}}}
		sdk, _, id := syncSource(t, server, "delete", fixture)
		path := "/api/v1/channels/" + id + "/groups/g"
		var group channelmodel.Group
		request(t, server, http.MethodGet, path, "", http.StatusOK, &group)
		if group.ID != "g" {
			t.Fatalf("baseline group = %+v", group)
		}
		if groups := readPage[channelmodel.Group](t, server, id, "/groups"); len(groups) != 1 || groups[0].ID != "g" {
			t.Fatalf("baseline list = %+v", groups)
		}
		report(t, sdk, channelmodel.SyncDelta{Seq: 2, RemovedGroupIDs: []string{"g"}})
		request(t, server, http.MethodGet, path, "", http.StatusNotFound, nil)
		if groups := readPage[channelmodel.Group](t, server, id, "/groups"); len(groups) != 0 {
			t.Fatalf("deleted group remains in directory: %+v", groups)
		}
	})
}

func TestSyncConflictAutomaticallyRestoresDirectory(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		server := syncServer(t, store, time.Millisecond)
		sdk, source, id := syncSource(t, server, "recovery", testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "old", Name: "Old"}}})
		source.Replace(testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "a", Name: "New Alice"}, {ID: "b", Name: "New Bob"}}})
		status, err := sdk.ReportSyncDelta(t.Context(), channelmodel.SyncDelta{Seq: 3})
		if err != nil || status != channelmodel.SyncConflict {
			t.Fatalf("jumped sequence = %q, %v; want conflict", status, err)
		}
		var contacts []channelmodel.Contact
		wait(t, func() bool {
			contacts = readPage[channelmodel.Contact](t, server, id, "/contacts")
			for _, contact := range contacts {
				if contact.ID == "a" {
					return true
				}
			}
			return false
		})
		if len(contacts) != 2 || contacts[0].ID != "a" || contacts[0].Name != "New Alice" || contacts[1].ID != "b" || contacts[1].Name != "New Bob" {
			t.Fatalf("automatic recovery directory = %+v", contacts)
		}
	})
}

// TestSyncDeltaSQLFailureRollsBackAndCanRetry crosses the 100-contact batch boundary before the group write fails.
func TestSyncDeltaSQLFailureRollsBackAndCanRetry(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		server := syncServer(t, store, 0)
		fixture := testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "old", Name: "Original"}}, Groups: []channelmodel.Group{{ID: "g", Name: "Original group", Members: []channelmodel.GroupMember{{ContactID: "old", NickName: "Original member"}}}}}
		sdk, _, id := syncSource(t, server, "rollback", fixture)
		delta := channelmodel.SyncDelta{Seq: 2, Contacts: []channelmodel.Contact{{ID: "old", Name: "Replaced"}}, Groups: []channelmodel.Group{{ID: "g", Name: "Replaced group", Members: []channelmodel.GroupMember{{ContactID: "new000", NickName: "Replacement"}}}}}
		for i := range 100 {
			delta.Contacts = append(delta.Contacts, channelmodel.Contact{ID: fmt.Sprintf("new%03d", i), Name: "Added"})
		}
		create := `CREATE TRIGGER sync_failure BEFORE INSERT ON groups WHEN NEW.name = 'Replaced group' BEGIN SELECT RAISE(ABORT, 'injected sync failure'); END`
		drop := "DROP TRIGGER sync_failure"
		if handle.Write().Dialector.Name() == "postgres" {
			create = "ALTER TABLE groups ADD CONSTRAINT sync_failure CHECK (name <> 'Replaced group')"
			drop = "ALTER TABLE groups DROP CONSTRAINT sync_failure"
		}
		if err := handle.Write().Exec(create).Error; err != nil {
			t.Fatal(err)
		}
		removeFault := sync.OnceFunc(func() {
			if err := handle.Write().Exec(drop).Error; err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(removeFault)
		if status, err := sdk.ReportSyncDelta(t.Context(), delta); err == nil {
			t.Fatalf("SQL failure was not reported: %q", status)
		}
		if got := readPage[channelmodel.Contact](t, server, id, "/contacts"); len(got) != 1 || got[0].ID != "old" || got[0].Name != "Original" {
			t.Fatalf("failed delta changed contacts: %+v", got)
		}
		if got := readPage[channelmodel.Group](t, server, id, "/groups"); !reflect.DeepEqual(got, []channelmodel.Group{{ID: "g", Name: "Original group"}}) {
			t.Fatalf("failed delta changed group: %+v", got)
		}
		if got := readPage[channelmodel.GroupMember](t, server, id, "/groups/g/members"); !reflect.DeepEqual(got, fixture.Groups[0].Members) {
			t.Fatalf("failed delta changed members: %+v", got)
		}
		state, err := store.SyncState(t.Context(), base.ChannelID(id))
		if err != nil || state.LastAppliedSeq != 1 {
			t.Fatalf("failed delta sequence = %d, %v; want 1", state.LastAppliedSeq, err)
		}
		removeFault()
		report(t, sdk, delta)
		contacts := readPage[channelmodel.Contact](t, server, id, "/contacts")
		if len(contacts) != 101 {
			t.Fatalf("retried contacts = %d, want 101", len(contacts))
		}
		for i, contact := range contacts {
			want := channelmodel.Contact{ID: fmt.Sprintf("new%03d", i), Name: "Added"}
			if i == 100 {
				want = channelmodel.Contact{ID: "old", Name: "Replaced"}
			}
			if contact.ID != want.ID || contact.Name != want.Name {
				t.Fatalf("retry contact = %+v, want %+v", contact, want)
			}
		}
		if got := readPage[channelmodel.Group](t, server, id, "/groups"); !reflect.DeepEqual(got, []channelmodel.Group{{ID: "g", Name: "Replaced group"}}) {
			t.Fatalf("retry group = %+v", got)
		}
		if got := readPage[channelmodel.GroupMember](t, server, id, "/groups/g/members"); !reflect.DeepEqual(got, delta.Groups[0].Members) {
			t.Fatalf("retry members = %+v", got)
		}
		state, err = store.SyncState(t.Context(), base.ChannelID(id))
		if err != nil || state.LastAppliedSeq != 2 {
			t.Fatalf("retry sequence = %d, %v; want 2", state.LastAppliedSeq, err)
		}
	})
}

func TestSyncSnapshotPaginationAndTruncatedStreamRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		server := syncServer(t, store, 0)
		fixture := testsource.Fixture{
			Contacts: []channelmodel.Contact{{ID: "a", Name: "Alice", DisplayName: "A", SortName: "1", Phones: []string{"0123"}, IsContact: true, Payload: jsontext.Value(`{"origin":"source"}`)}, {ID: "b", Name: "Bob", DisplayName: "B", SortName: "2"}},
			Groups:   []channelmodel.Group{{ID: "g", Name: "Group", Announcement: "Notice", Members: []channelmodel.GroupMember{{ContactID: "a", NickName: "Member"}}}},
		}
		_, source, id := syncSource(t, server, "pagination", fixture)
		var info struct {
			DisplayName string `json:"displayName"`
			Name        string `json:"name"`
			SelfID      string `json:"selfID"`
		}
		request(t, server, http.MethodGet, "/api/v1/channels/"+id, "", http.StatusOK, &info)
		if info.DisplayName != "Example Channel" || info.Name != "pagination" || info.SelfID != "testsource" {
			t.Fatalf("source info = %+v", info)
		}
		var contacts []channelmodel.Contact
		cursor := ""
		for range 2 {
			var page struct {
				Items      []channelmodel.Contact `json:"items"`
				ChannelID  string                 `json:"channelID"`
				Pagination struct {
					AfterCursor  string `json:"after_cursor"`
					HasMoreAfter bool   `json:"has_more_after"`
				} `json:"pagination"`
			}
			request(t, server, http.MethodGet, "/api/v1/channels/"+id+"/contacts?limit=1&after="+url.QueryEscape(cursor), "", http.StatusOK, &page)
			if page.ChannelID != id || len(page.Items) != 1 {
				t.Fatalf("contact page = %+v", page)
			}
			contacts = append(contacts, page.Items...)
			if len(contacts) == 1 {
				if !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" {
					t.Fatal("first page omitted continuation")
				}
				cursor = page.Pagination.AfterCursor
			} else if page.Pagination.HasMoreAfter {
				t.Fatal("last page has unexpected continuation")
			}
		}
		if len(contacts) != 2 || contacts[0].ID != "a" || contacts[0].Name != "Alice" || contacts[0].DisplayName != "A" || contacts[0].SortName != "1" || !contacts[0].IsContact || !reflect.DeepEqual(contacts[0].Phones, []string{"0123"}) || string(contacts[0].Payload) != `{"origin":"source"}` || contacts[1].ID != "b" || contacts[1].Name != "Bob" || contacts[1].DisplayName != "B" || contacts[1].SortName != "2" {
			t.Fatalf("paginated contacts = %+v, want %+v", contacts, fixture.Contacts)
		}
		var groups struct {
			Items []channelmodel.Group `json:"items"`
		}
		request(t, server, http.MethodGet, "/api/v1/channels/"+id+"/groups?limit=1", "", http.StatusOK, &groups)
		if !reflect.DeepEqual(groups.Items, []channelmodel.Group{{ID: "g", Name: "Group", Announcement: "Notice"}}) {
			t.Fatalf("wire group = %+v", groups.Items)
		}
		var members struct {
			Items []channelmodel.GroupMember `json:"items"`
		}
		request(t, server, http.MethodGet, "/api/v1/channels/"+id+"/groups/g/members?limit=1", "", http.StatusOK, &members)
		if !reflect.DeepEqual(members.Items, fixture.Groups[0].Members) {
			t.Fatalf("wire members = %+v", members.Items)
		}
		source.Replace(testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "recovered", Name: "Recovered"}}})
		source.SetSyncTruncated(true)
		request(t, server, http.MethodPost, "/api/v1/channels/"+id+"/sync", `{}`, http.StatusBadGateway, nil)
		source.SetSyncTruncated(false)
		request(t, server, http.MethodPost, "/api/v1/channels/"+id+"/sync", `{}`, http.StatusOK, nil)
		if got := readPage[channelmodel.Contact](t, server, id, "/contacts"); len(got) != 1 || got[0].ID != "recovered" || got[0].Name != "Recovered" {
			t.Fatalf("recovered snapshot = %+v", got)
		}
	})
}
