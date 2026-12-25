package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type detailProjectionSource struct {
	avatarURL string
	contacts  map[string]channelclient.ContactResp
	group     channelclient.GroupResp
}

func (s *detailProjectionSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{
		ChannelType: "detail-test",
		AccountID:   "acct-rich",
		DisplayName: "Rich Account",
		AvatarURL:   s.avatarURL,
	}, nil
}

func (s *detailProjectionSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	var data any
	switch name {
	case channelclient.ToolContactGet:
		contact, ok := s.contacts[args.Get("contactID")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data = contact
	case channelclient.ToolGroupGet:
		if args.Get("groupID") != s.group.ID {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data = s.group
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: data}); err != nil {
		panic(err)
	}
}

func mustParseJSON(t *testing.T, raw string) sqltype.JSON {
	t.Helper()
	parsed, err := sqltype.ParseJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseJSON(%q): %v", raw, err)
	}
	return parsed
}

func TestChannelDirectoryContactDetailProjection(t *testing.T) {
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
		source := &detailProjectionSource{
			contacts: map[string]channelclient.ContactResp{
				"c-rich": {
					ID:         "c-rich",
					Name:       "Alice Fresh",
					Remark:     "VIP Fresh",
					Company:    "Acme Corp",
					Department: "Platform",
					Job:        "Principal",
					IsContact:  true,
					AvatarURL:  "https://example.com/alice-fresh.png",
					Signature:  "Refreshed signature",
					Country:    "CN",
					Province:   "Zhejiang",
					City:       "Hangzhou",
					Labels:     []string{"Refreshed", "Tier1"},
					Phones:     []string{"+8613900001111"},
					Emails:     []string{"alice.fresh@example.com"},
					Payload:    jsontext.Value(`{"remarkDescription":"  Refreshed note  ","description":"ignored"}`),
				},
				"c-flush-large-first": {
					ID:      "c-flush-large-first",
					Name:    "Grace Fresh",
					Payload: jsontext.Value(`{"remarkDescription":1e400,"description":"  Refreshed note  "}`),
				},
				"c-flush-large-extra": {
					ID:      "c-flush-large-extra",
					Name:    "Heidi Fresh",
					Payload: jsontext.Value(`{"remarkDescription":"  Refreshed note  ","extra":1e400}`),
				},
			},
		}
		channeltest.Connect(t, channels, source, nil)
		rows, err := channels.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil || len(rows) != 1 {
			t.Fatalf("channels = %v, %v", rows, err)
		}
		id := rows[0].ID

		contacts := []model.Contact{
			{
				ChannelID:  id,
				ID:         "c-rich",
				Name:       "Alice",
				Remark:     "VIP",
				Company:    "Acme",
				Department: "R&D",
				Job:        "Staff",
				IsContact:  true,
				AvatarURL:  "https://example.com/alice.png",
				Signature:  "Keep shipping",
				Country:    "CN",
				Province:   "Shanghai",
				City:       "Pudong",
				Labels:     sqltype.StringList{"VIP", "Core"},
				Phones:     sqltype.StringList{"010-12345678", "+8613800000000"},
				Emails:     sqltype.StringList{"alice@example.com"},
				Payload:    mustParseJSON(t, `{"description":"  primary description  ","remarkDesc":"fallback"}`),
			},
			{
				ChannelID: id,
				ID:        "c-minimal",
				Name:      "Bob",
				Labels:    sqltype.StringList{},
				Phones:    sqltype.StringList{},
				Emails:    sqltype.StringList{},
			},
			{
				ChannelID: id,
				ID:        "c-remark-desc-priority",
				Name:      "Carol",
				Payload:   mustParseJSON(t, `{"remarkDescription":"  priority 1  ","description":"priority 2","remarkDesc":"priority 3"}`),
			},
			{
				ChannelID: id,
				ID:        "c-remark-desc-fallback",
				Name:      "Dave",
				Payload:   mustParseJSON(t, `{"remarkDescription":"   \t\n ","description":123,"remarkDesc":"  legacy fallback  "}`),
			},
			{
				ChannelID: id,
				ID:        "c-large-num-fallback",
				Name:      "Dave Large",
				Payload:   mustParseJSON(t, `{"remarkDescription":"   ","description":1e400,"remarkDesc":"legacy fallback"}`),
			},
			{
				ChannelID: id,
				ID:        "c-blank-payload",
				Name:      "Eve",
				Payload:   mustParseJSON(t, `{"remarkDescription":"   ","description":"","remarkDesc":"\n"}`),
			},
			{
				ChannelID: id,
				ID:        "c-null-payload",
				Name:      "Frank",
				Payload:   mustParseJSON(t, `null`),
			},
			{
				ChannelID: id,
				ID:        "c-flush-large-first",
				Name:      "Grace",
			},
			{
				ChannelID: id,
				ID:        "c-flush-large-extra",
				Name:      "Heidi",
			},
		}
		for _, c := range contacts {
			if err := store.SaveContact(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}

		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		registry, err := agenttool.NewRegistry(ChannelEntries(accounts, channels, &Late[LocalAgents]{}))
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithAccess(t.Context(), Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "contact-detail-test"})
		dirTool, err := registry.Resolve("channel.directory", "channel.directory", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		callRaw := func(params string) string {
			t.Helper()
			out, err := registry.Execute(ctx, dirTool, jsontext.Value(`{"channelID":"`+string(id)+`",`+params+`}`), true, true)
			if err != nil {
				t.Fatalf("channel.directory(%s) failed: %v", params, err)
			}
			return out
		}

		rawRich := callRaw(`"kind":"contacts","id":"c-rich"`)
		var rich struct {
			ID          string   `json:"id"`
			ChannelID   string   `json:"channelID"`
			Name        string   `json:"name"`
			Remark      string   `json:"remark"`
			Company     string   `json:"company"`
			Department  string   `json:"department"`
			Job         string   `json:"job"`
			IsContact   bool     `json:"isContact"`
			AvatarURL   string   `json:"avatarURL"`
			Signature   string   `json:"signature"`
			Country     string   `json:"country"`
			Province    string   `json:"province"`
			City        string   `json:"city"`
			Labels      []string `json:"labels"`
			Phones      []string `json:"phones"`
			Emails      []string `json:"emails"`
			Description string   `json:"description"`
		}
		if err := json.Unmarshal([]byte(rawRich), &rich); err != nil {
			t.Fatal(err)
		}
		if rich.ID != "c-rich" || rich.Name != "Alice" || rich.Remark != "VIP" || !rich.IsContact ||
			rich.AvatarURL != "https://example.com/alice.png" ||
			rich.Signature != "Keep shipping" ||
			rich.Country != "CN" || rich.Province != "Shanghai" || rich.City != "Pudong" ||
			!slices.Equal(rich.Labels, []string{"VIP", "Core"}) ||
			!slices.Equal(rich.Phones, []string{"010-12345678", "+8613800000000"}) ||
			!slices.Equal(rich.Emails, []string{"alice@example.com"}) ||
			rich.Description != "primary description" {
			t.Fatalf("unexpected rich contact detail: %+v (raw=%s)", rich, rawRich)
		}

		rawMinimal := callRaw(`"kind":"contacts","id":"c-minimal"`)
		var minimalMap map[string]any
		if err := json.Unmarshal([]byte(rawMinimal), &minimalMap); err != nil {
			t.Fatal(err)
		}
		detailKeys := []string{"avatarURL", "signature", "country", "province", "city", "labels", "phones", "emails", "description"}
		for _, k := range detailKeys {
			if _, exists := minimalMap[k]; exists {
				t.Errorf("minimal contact detail unexpectedly contained key %q: %s", k, rawMinimal)
			}
		}

		for _, tc := range []struct {
			contactID string
			want      string
			present   bool
		}{
			{"c-remark-desc-priority", "priority 1", true},
			{"c-remark-desc-fallback", "legacy fallback", true},
			{"c-large-num-fallback", "legacy fallback", true},
			{"c-blank-payload", "", false},
			{"c-null-payload", "", false},
		} {
			raw := callRaw(`"kind":"contacts","id":"` + tc.contactID + `"`)
			var m map[string]any
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				t.Fatal(err)
			}
			got, exists := m["description"]
			if exists != tc.present {
				t.Errorf("%s: description present=%v, want %v (raw=%s)", tc.contactID, exists, tc.present, raw)
				continue
			}
			if tc.present && got != tc.want {
				t.Errorf("%s: description=%q, want %q", tc.contactID, got, tc.want)
			}
		}

		rawList := callRaw(`"kind":"contacts"`)
		var listPage struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal([]byte(rawList), &listPage); err != nil {
			t.Fatal(err)
		}
		if len(listPage.Items) != len(contacts) {
			t.Fatalf("list count = %d, want %d", len(listPage.Items), len(contacts))
		}
		for _, item := range listPage.Items {
			for _, k := range detailKeys {
				if _, exists := item[k]; exists {
					t.Errorf("contact list item %v unexpectedly contained detail key %q", item["id"], k)
				}
			}
		}

		rawFlushed := callRaw(`"kind":"contacts","id":"c-rich","flush":true`)
		var flushed struct {
			Name        string   `json:"name"`
			AvatarURL   string   `json:"avatarURL"`
			Signature   string   `json:"signature"`
			Country     string   `json:"country"`
			Province    string   `json:"province"`
			City        string   `json:"city"`
			Labels      []string `json:"labels"`
			Phones      []string `json:"phones"`
			Emails      []string `json:"emails"`
			Description string   `json:"description"`
		}
		if err := json.Unmarshal([]byte(rawFlushed), &flushed); err != nil {
			t.Fatal(err)
		}
		if flushed.Name != "Alice Fresh" ||
			flushed.AvatarURL != "https://example.com/alice-fresh.png" ||
			flushed.Signature != "Refreshed signature" ||
			flushed.Country != "CN" ||
			flushed.Province != "Zhejiang" ||
			flushed.City != "Hangzhou" ||
			!slices.Equal(flushed.Labels, []string{"Refreshed", "Tier1"}) ||
			!slices.Equal(flushed.Phones, []string{"+8613900001111"}) ||
			!slices.Equal(flushed.Emails, []string{"alice.fresh@example.com"}) ||
			flushed.Description != "Refreshed note" {
			t.Fatalf("unexpected flushed contact detail: %s", rawFlushed)
		}

		for _, contactID := range []string{"c-flush-large-first", "c-flush-large-extra"} {
			for _, flush := range []bool{true, false} {
				params := `"kind":"contacts","id":"` + contactID + `"`
				if flush {
					params += `,"flush":true`
				}
				raw := callRaw(params)
				var m map[string]any
				if err := json.Unmarshal([]byte(raw), &m); err != nil {
					t.Fatal(err)
				}
				if m["description"] != "Refreshed note" {
					t.Errorf("%s (flush=%v): description=%v, want %q (raw=%s)", contactID, flush, m["description"], "Refreshed note", raw)
				}
			}
		}
	})
}

func TestChannelDirectoryGroupDetailProjection(t *testing.T) {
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
		flushedLongPrefix := strings.Repeat("新", 3999) + "🚀"
		source := &detailProjectionSource{
			group: channelclient.GroupResp{
				ID:           "g-normal",
				Name:         "Planning Fresh",
				Remark:       "Weekly Fresh",
				OwnerID:      "u-owner",
				AvatarURL:    "https://example.com/group-fresh.png",
				Announcement: flushedLongPrefix + "超出部分",
				Members:      []channelclient.GroupMemberResp{{ContactID: "u-owner", Name: "Owner"}},
			},
		}
		channeltest.Connect(t, channels, source, nil)
		rows, err := channels.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil || len(rows) != 1 {
			t.Fatalf("channels = %v, %v", rows, err)
		}
		id := rows[0].ID

		exact4000 := strings.Repeat("公", 4000)
		overPrefix := strings.Repeat("告", 3999) + "🎉"
		over4000 := overPrefix + "溢出内容"

		groups := []model.Group{
			{
				ChannelID:    id,
				ID:           "g-normal",
				Name:         "Planning",
				Remark:       "Weekly",
				OwnerID:      "u-owner",
				AvatarURL:    "https://example.com/group.png",
				Announcement: "Welcome to the team!",
			},
			{
				ChannelID:    id,
				ID:           "g-exact",
				Name:         "Exact 4000",
				Announcement: exact4000,
			},
			{
				ChannelID:    id,
				ID:           "g-over",
				Name:         "Over 4000",
				AvatarURL:    "https://example.com/group-over.png",
				Announcement: over4000,
			},
			{
				ChannelID: id,
				ID:        "g-minimal",
				Name:      "Minimal",
			},
		}
		for _, g := range groups {
			if err := store.SaveGroup(t.Context(), g, nil); err != nil {
				t.Fatal(err)
			}
		}

		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		registry, err := agenttool.NewRegistry(ChannelEntries(accounts, channels, &Late[LocalAgents]{}))
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithAccess(t.Context(), Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "group-detail-test"})
		dirTool, err := registry.Resolve("channel.directory", "channel.directory", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		callRaw := func(params string) string {
			t.Helper()
			out, err := registry.Execute(ctx, dirTool, jsontext.Value(`{"channelID":"`+string(id)+`",`+params+`}`), true, true)
			if err != nil {
				t.Fatalf("channel.directory(%s) failed: %v", params, err)
			}
			return out
		}

		rawNormal := callRaw(`"kind":"groups","id":"g-normal"`)
		var normalMap map[string]any
		if err := json.Unmarshal([]byte(rawNormal), &normalMap); err != nil {
			t.Fatal(err)
		}
		if normalMap["avatarURL"] != "https://example.com/group.png" || normalMap["announcement"] != "Welcome to the team!" {
			t.Fatalf("unexpected normal group detail: %s", rawNormal)
		}
		if _, exists := normalMap["announcementTruncated"]; exists {
			t.Errorf("normal group should omit announcementTruncated: %s", rawNormal)
		}

		rawExact := callRaw(`"kind":"groups","id":"g-exact"`)
		var exactMap map[string]any
		if err := json.Unmarshal([]byte(rawExact), &exactMap); err != nil {
			t.Fatal(err)
		}
		if exactMap["announcement"] != exact4000 {
			t.Fatalf("exact 4000 rune announcement altered (runeCount=%d)", utf8.RuneCountInString(exactMap["announcement"].(string)))
		}
		if _, exists := exactMap["announcementTruncated"]; exists {
			t.Errorf("exact 4000 rune group should omit announcementTruncated")
		}

		rawOver := callRaw(`"kind":"groups","id":"g-over"`)
		var over struct {
			AvatarURL             string `json:"avatarURL"`
			Announcement          string `json:"announcement"`
			AnnouncementTruncated bool   `json:"announcementTruncated"`
		}
		if err := json.Unmarshal([]byte(rawOver), &over); err != nil {
			t.Fatal(err)
		}
		if over.AvatarURL != "https://example.com/group-over.png" ||
			!over.AnnouncementTruncated ||
			!utf8.ValidString(over.Announcement) ||
			utf8.RuneCountInString(over.Announcement) != 4000 ||
			over.Announcement != overPrefix {
			t.Fatalf("unexpected truncated group detail: avatar=%q truncated=%v runes=%d", over.AvatarURL, over.AnnouncementTruncated, utf8.RuneCountInString(over.Announcement))
		}

		rawMinimal := callRaw(`"kind":"groups","id":"g-minimal"`)
		var minimalMap map[string]any
		if err := json.Unmarshal([]byte(rawMinimal), &minimalMap); err != nil {
			t.Fatal(err)
		}
		groupDetailKeys := []string{"avatarURL", "announcement", "announcementTruncated"}
		for _, k := range groupDetailKeys {
			if _, exists := minimalMap[k]; exists {
				t.Errorf("minimal group detail unexpectedly contained key %q: %s", k, rawMinimal)
			}
		}

		rawList := callRaw(`"kind":"groups"`)
		var listPage struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal([]byte(rawList), &listPage); err != nil {
			t.Fatal(err)
		}
		if len(listPage.Items) != len(groups) {
			t.Fatalf("group list count = %d, want %d", len(listPage.Items), len(groups))
		}
		for _, item := range listPage.Items {
			for _, k := range groupDetailKeys {
				if _, exists := item[k]; exists {
					t.Errorf("group list item %v unexpectedly contained detail key %q", item["id"], k)
				}
			}
		}

		rawFlushed := callRaw(`"kind":"groups","id":"g-normal","flush":true`)
		var flushed struct {
			AvatarURL             string `json:"avatarURL"`
			Announcement          string `json:"announcement"`
			AnnouncementTruncated bool   `json:"announcementTruncated"`
		}
		if err := json.Unmarshal([]byte(rawFlushed), &flushed); err != nil {
			t.Fatal(err)
		}
		if flushed.AvatarURL != "https://example.com/group-fresh.png" ||
			!flushed.AnnouncementTruncated ||
			flushed.Announcement != flushedLongPrefix {
			t.Fatalf("unexpected flushed group detail: avatar=%q truncated=%v runes=%d", flushed.AvatarURL, flushed.AnnouncementTruncated, utf8.RuneCountInString(flushed.Announcement))
		}
	})
}

func TestChannelListDetailAvatarURLProjection(t *testing.T) {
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
		source := &detailProjectionSource{avatarURL: "https://example.com/account-avatar.png"}
		channeltest.Connect(t, channels, source, nil)
		emptyCh, err := store.EnsureChannel(t.Context(), "detail-test", "acct-no-avatar")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := channels.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil || len(rows) != 2 {
			t.Fatalf("channels = %v, %v", rows, err)
		}
		var richChID string
		for _, r := range rows {
			if r.AccountID == "acct-rich" {
				richChID = string(r.ID)
			}
		}
		if richChID == "" {
			t.Fatal("missing acct-rich channel")
		}

		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		registry, err := agenttool.NewRegistry(ChannelEntries(accounts, channels, &Late[LocalAgents]{}))
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithAccess(t.Context(), Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "channel-list-detail-test"})
		listTool, err := registry.Resolve("channel.list", "channel.list", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}

		rawDetail, err := registry.Execute(ctx, listTool, jsontext.Value(`{"channelID":"`+richChID+`"}`), true, true)
		if err != nil {
			t.Fatal(err)
		}
		var detailMap map[string]any
		if err := json.Unmarshal([]byte(rawDetail), &detailMap); err != nil {
			t.Fatal(err)
		}
		if detailMap["avatarURL"] != "https://example.com/account-avatar.png" {
			t.Fatalf("channel.list single detail missing avatarURL: %s", rawDetail)
		}

		rawEmptyDetail, err := registry.Execute(ctx, listTool, jsontext.Value(`{"channelID":"`+string(emptyCh.ID)+`"}`), true, true)
		if err != nil {
			t.Fatal(err)
		}
		var emptyDetailMap map[string]any
		if err := json.Unmarshal([]byte(rawEmptyDetail), &emptyDetailMap); err != nil {
			t.Fatal(err)
		}
		if _, exists := emptyDetailMap["avatarURL"]; exists {
			t.Errorf("channel.list single detail should omit empty avatarURL: %s", rawEmptyDetail)
		}

		rawList, err := registry.Execute(ctx, listTool, jsontext.Value(`{}`), true, true)
		if err != nil {
			t.Fatal(err)
		}
		var listPage struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal([]byte(rawList), &listPage); err != nil {
			t.Fatal(err)
		}
		if len(listPage.Items) != 2 {
			t.Fatalf("channel list count = %d, want 2", len(listPage.Items))
		}
		for _, item := range listPage.Items {
			if _, exists := item["avatarURL"]; exists {
				t.Errorf("channel.list item %v unexpectedly contained avatarURL", item["id"])
			}
		}

		manageTool, err := registry.Resolve("channel.manage", "channel.manage", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		rawUpdated, err := registry.Execute(ctx, manageTool, jsontext.Value(`{"op":"update","channelID":"`+richChID+`","alias":"updated"}`), true, false)
		if err != nil {
			t.Fatal(err)
		}
		var updatedMap map[string]any
		if err := json.Unmarshal([]byte(rawUpdated), &updatedMap); err != nil {
			t.Fatal(err)
		}
		if updatedMap["alias"] != "updated" {
			t.Fatalf("channel.manage update alias = %v, want %q (raw=%s)", updatedMap["alias"], "updated", rawUpdated)
		}
		if _, exists := updatedMap["avatarURL"]; exists {
			t.Errorf("channel.manage update unexpectedly contained avatarURL: %s", rawUpdated)
		}
	})
}
