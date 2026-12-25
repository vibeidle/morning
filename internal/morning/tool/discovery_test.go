package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
)

// TestChannelGuidanceInDescriptions keeps identity guidance in the tool descriptions now that schemas stay compact.
func TestChannelGuidanceInDescriptions(t *testing.T) {
	t.Parallel()
	registry, err := agenttool.NewRegistry(ChannelEntries(nil, nil, &Late[LocalAgents]{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool  string
		words []string
	}{
		{"channel.list", []string{"[morning/]channel", "alias", "returned id as channelID"}},
		{"channel.directory", []string{"not IDs", "never session IDs"}},
		{"channel.sessions", []string{"Never derive a sessionID", "contact or group ID"}},
	} {
		resolved, err := registry.Resolve(tc.tool, tc.tool, "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range tc.words {
			if !strings.Contains(resolved.Description, word) {
				t.Errorf("%s description lacks %q", tc.tool, word)
			}
		}
	}
}

// discoverySource serves source identities deliberately different from directory IDs.
type discoverySource struct{}

func (discoverySource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "discovery", AccountID: "owner"}, nil
}

func (discoverySource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	if name != channelclient.ToolSessionGet {
		http.NotFound(w, r)
		return
	}
	var session channelclient.SessionResp
	switch args.Get("sessionID") {
	case "conversation-group":
		session = channelclient.SessionResp{ID: "conversation-group", Name: "Planning", GroupID: "directory-group"}
	case "conversation-contact":
		session = channelclient.SessionResp{ID: "conversation-contact", Name: "Alice", ContactID: "directory-contact"}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.MarshalWrite(w, struct {
		Code string                    `json:"code"`
		Data channelclient.SessionResp `json:"data"`
	}{Code: "ok", Data: session}); err != nil {
		panic(err)
	}
}

func TestDiscoveryExactReadsAndKeyword(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		channeltest.Connect(t, channels, discoverySource{}, nil)
		rows, err := channels.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil || len(rows) != 1 {
			t.Fatalf("channels = %v, %v", rows, err)
		}
		id := rows[0].ID
		if err := store.SaveGroup(t.Context(), model.Group{ChannelID: id, ID: "directory-group", Name: "Planning", Remark: "Weekly", OwnerID: "directory-contact"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(t.Context(), model.Contact{ChannelID: id, ID: "directory-contact", Name: "Alice", Remark: "Engineer", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		other, err := store.EnsureChannel(t.Context(), "discovery", "other")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(t.Context(), model.Group{ChannelID: other.ID, ID: "other-only", Name: "Private"}, nil); err != nil {
			t.Fatal(err)
		}
		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		registry, err := agenttool.NewRegistry(ChannelEntries(accounts, channels, &Late[LocalAgents]{}))
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithAccess(t.Context(), Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "discovery-test"})
		execute := func(name, parameters string, out any) error {
			t.Helper()
			resolved, err := registry.Resolve(name, name, "", "", nil)
			if err != nil {
				return err
			}
			raw := jsontext.Value(`{"channelID":"` + string(id) + `",` + parameters + `}`)
			output, err := registry.Execute(ctx, resolved, raw, true, true)
			if err != nil {
				return err
			}
			return json.Unmarshal([]byte(output), out)
		}
		var group groupOutput
		if err := execute("channel.directory", `"kind":"groups","id":"directory-group"`, &group); err != nil || group.ID != "directory-group" || group.ChannelID != id || group.Name != "Planning" || group.Remark != "Weekly" || group.OwnerID != "directory-contact" {
			t.Fatalf("group = %+v, %v", group, err)
		}
		var contact contactOutput
		if err := execute("channel.directory", `"kind":"contacts","id":"directory-contact"`, &contact); err != nil || contact.ID != "directory-contact" || contact.ChannelID != id || contact.Name != "Alice" || !contact.IsContact {
			t.Fatalf("contact = %+v, %v", contact, err)
		}
		for _, want := range []sessionOutput{{ID: "conversation-group", Name: "Planning", GroupID: "directory-group"}, {ID: "conversation-contact", Name: "Alice", ContactID: "directory-contact"}} {
			var got sessionOutput
			if err := execute("channel.sessions", `"sessionID":"`+want.ID+`"`, &got); err != nil || got.ID != want.ID || got.ChannelID != id || got.Name != want.Name || got.GroupID != want.GroupID || got.ContactID != want.ContactID {
				t.Fatalf("session = %+v, %v; want %+v", got, err, want)
			}
		}
		for _, keyword := range []string{"Plan", "Weekly", "directory-group"} {
			var page discoveryPage[groupOutput]
			if err := execute("channel.directory", `"kind":"groups","keyword":"`+keyword+`"`, &page); err != nil {
				t.Fatal(err)
			}
			want := 1
			if keyword == "directory-group" {
				want = 0
			}
			if page.Items == nil || len(page.Items) != want || page.Total == nil || *page.Total != int64(want) {
				t.Fatalf("keyword %q: %+v", keyword, page)
			}
			if want == 1 && page.Items[0].ID != group.ID {
				t.Fatalf("wrong keyword result: %+v", page.Items)
			}
		}
		getGroup, err := registry.Resolve("channel.directory", "channel.directory", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := registry.Execute(ctx, getGroup, jsontext.Value(`{"channelID":"`+string(other.ID)+`","kind":"groups","id":"other-only"}`), true, true)
		var otherGroup groupOutput
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), &otherGroup); err != nil || otherGroup.ID != "other-only" || otherGroup.Name != "Private" || otherGroup.ChannelID != other.ID {
			t.Fatalf("other group = %s, %v", raw, err)
		}
		if err := execute("channel.directory", `"kind":"groups","id":"other-only"`, &group); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("another Channel's group = %v", err)
		}
		for _, name := range []string{"channel.directory", "channel.sessions"} {
			resolved, err := registry.Resolve(name, name, "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := registry.Execute(ctx, resolved, jsontext.Value(`{}`), false, true); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("ordinary execution reached %s: %v", name, err)
			}
		}
		for _, tc := range []struct{ name, parameters string }{{"channel.directory", `"kind":"groups","id":" "`}, {"channel.directory", `"kind":"contacts","id":" "`}, {"channel.sessions", `"sessionID":" "`}} {
			if err := execute(tc.name, tc.parameters, &group); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("blank %s = %v", tc.parameters, err)
			}
		}
		if err := channels.Close(); err != nil {
			t.Fatal(err)
		}
		group = groupOutput{}
		if err := execute("channel.directory", `"kind":"groups","id":"directory-group"`, &group); err != nil || group.ID != "directory-group" {
			t.Fatalf("offline group = %+v, %v", group, err)
		}
		if err := execute("channel.sessions", `"sessionID":"conversation-group"`, &sessionOutput{}); !errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("offline session = %v; want unavailable", err)
		}
	})
}
