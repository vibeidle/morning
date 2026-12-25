package http

import (
	"encoding/json/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestRemoteL1DirectorySyncHubRelayAndTombstoneHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x := attachLinkedSource(t, a, "sales-a")
		if err := a.store.SaveContact(t.Context(), model.Contact{
			ChannelID:   x.ID,
			ID:          "u-alice",
			Name:        "Alice Origin",
			DisplayName: "Alice Origin",
			SortName:    "alice",
			IsContact:   true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := a.store.SaveGroup(t.Context(), model.Group{
			ChannelID:   x.ID,
			ID:          "g-core",
			Name:        "Core Group",
			DisplayName: "Core Group",
			SortName:    "core",
		}, []model.GroupMember{
			{ChannelID: x.ID, GroupID: "g-core", ContactID: "u-alice", Name: "Alice Origin", NickName: "Ali"},
		}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(x.ID), model.IdentityKindContact, "u-alice")
		if _, err := a.store.UpsertIdentityNote(t.Context(), aliceURI, "OWNER-A-PRIVATE-L2-NOTE", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		ka := fixtureReadKey(t, a, x.ID)
		baRef := addHop(t, b, a, ka.Key)
		awaitRemoteChannel(t, b, x.ID, true)

		awaitLink(t, func() bool {
			raw := b.request(t, http.MethodGet, "/api/v1/channels/"+string(x.ID)+"/directory", b.admin, "", http.StatusOK)
			var env struct {
				Data DirectoryStateResp `json:"data"`
			}
			return json.Unmarshal(raw, &env) == nil && env.Data.Status == model.DirectorySyncStatusSynced && env.Data.ContactsCount == 1 && env.Data.GroupsCount == 1 && env.Data.MembersCount == 1
		})

		kb := allReadKey(t, b)
		addHop(t, c, b, kb.Key)
		awaitRemoteChannel(t, c, x.ID, true)

		syncRaw := c.request(t, http.MethodPost, "/api/v1/channels/"+string(x.ID)+"/directory/sync", c.admin, "", http.StatusOK)
		var syncEnv struct {
			Data DirectoryStateResp `json:"data"`
		}
		if err := json.Unmarshal(syncRaw, &syncEnv); err != nil {
			t.Fatal(err)
		}
		if syncEnv.Data.Status != model.DirectorySyncStatusSynced || syncEnv.Data.OwnerMorningID != string(x.MorningID) || syncEnv.Data.ContactsCount != 1 || syncEnv.Data.GroupsCount != 1 || syncEnv.Data.MembersCount != 1 {
			t.Fatalf("reader C synced directory state = %+v, want owner=%s and 1/1/1", syncEnv.Data, x.MorningID)
		}

		peerOffersRaw := b.request(t, http.MethodGet, "/api/v1/remotes/"+baRef+"/channels", b.admin, "", http.StatusOK)
		var peerOffersEnv struct {
			Data RemoteChannelsResp `json:"data"`
		}
		if err := json.Unmarshal(peerOffersRaw, &peerOffersEnv); err != nil {
			t.Fatal(err)
		}
		if len(peerOffersEnv.Data.Items) != 1 || peerOffersEnv.Data.Items[0].DirectoryState == nil || peerOffersEnv.Data.Items[0].DirectoryState.Status != model.DirectorySyncStatusSynced {
			t.Fatalf("peer offers directoryState = %+v", peerOffersEnv.Data.Items)
		}

		dirRaw := c.request(t, http.MethodGet, "/api/v1/directory?morningID="+url.QueryEscape(string(x.MorningID)), c.admin, "", http.StatusOK)
		if strings.Contains(string(dirRaw), "OWNER-A-PRIVATE-L2-NOTE") {
			t.Fatalf("L2 note leaked across link directory export: %s", dirRaw)
		}
		var dirEnv struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(dirRaw, &dirEnv); err != nil {
			t.Fatal(err)
		}
		if len(dirEnv.Data.Coverage.ExcludedChannels) != 0 {
			t.Fatalf("synced remote channel should not be excluded: %+v", dirEnv.Data.Coverage.ExcludedChannels)
		}
		if len(dirEnv.Data.Items) != 2 {
			t.Fatalf("directory items = %+v, want 2 (1 contact + 1 group)", dirEnv.Data.Items)
		}
		for _, item := range dirEnv.Data.Items {
			if !item.Remote || item.OriginMorningID != string(x.MorningID) || item.OriginMorningName != "owner-A" || item.DirectoryStatus != model.DirectorySyncStatusSynced {
				t.Fatalf("directory item metadata = %+v", item)
			}
		}

		sumRaw := c.request(t, http.MethodGet, "/api/v1/directory/summary", c.admin, "", http.StatusOK)
		var sumEnv struct {
			Data DirectorySummaryResp `json:"data"`
		}
		if err := json.Unmarshal(sumRaw, &sumEnv); err != nil {
			t.Fatal(err)
		}
		if len(sumEnv.Data.Channels) != 1 || !sumEnv.Data.Channels[0].Remote || sumEnv.Data.Channels[0].OriginMorningID != string(x.MorningID) || sumEnv.Data.Channels[0].DirectoryStatus != model.DirectorySyncStatusSynced {
			t.Fatalf("directory summary channels = %+v", sumEnv.Data.Channels)
		}

		b.request(t, http.MethodPost, "/api/v1/identities/annotate", b.admin, `{"uris":[`+`"`+aliceURI+`"`+`],"note":"Hub B local note","addLabels":["VIP"],"pinned":true}`, http.StatusOK)
		b.request(t, http.MethodDelete, "/api/v1/channels/"+string(x.ID)+"/directory/cache", b.admin, "", http.StatusConflict)
		b.request(t, http.MethodPatch, "/api/v1/remotes/"+baRef+"/channels", b.admin, `{"updates":[{"channelID":"`+string(x.ID)+`","state":"disabled"}]}`, http.StatusOK)
		b.request(t, http.MethodDelete, "/api/v1/channels/"+string(x.ID)+"/directory/cache", b.admin, "", http.StatusOK)

		archRaw := b.request(t, http.MethodGet, "/api/v1/directory?archived=true&archiveReason=channel_disabled", b.admin, "", http.StatusOK)
		var archEnv struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(archRaw, &archEnv); err != nil {
			t.Fatal(err)
		}
		if len(archEnv.Data.Items) != 1 || archEnv.Data.Items[0].IdentityURI != aliceURI || archEnv.Data.Items[0].ArchiveReason != model.ArchiveReasonChannelDisabled {
			t.Fatalf("archived directory items = %+v", archEnv.Data.Items)
		}

		b.request(t, http.MethodPost, "/api/v1/identities/annotate", b.admin, `{"uris":["`+aliceURI+`"],"note":"Edited while archived"}`, http.StatusOK)
		detailRaw := b.request(t, http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(aliceURI)+"&scope=account", b.admin, "", http.StatusOK)
		var detailEnv struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(detailRaw, &detailEnv); err != nil {
			t.Fatal(err)
		}
		if !detailEnv.Data.Orphaned || detailEnv.Data.ArchiveReason != model.ArchiveReasonChannelDisabled || !detailEnv.Data.ChannelRemote || detailEnv.Data.OriginMorningName != "owner-A" || detailEnv.Data.Note != "Edited while archived" {
			t.Fatalf("archived identity detail = %+v", detailEnv.Data)
		}
		_ = time.Second
	})
}
