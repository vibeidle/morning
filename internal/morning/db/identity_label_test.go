package db_test

import (
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestIdentityLabelsCRUDWithoutCreatingIdentities(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "acct-labels")
		if err != nil {
			t.Fatal(err)
		}
		grpID := "12345@group/v2"
		groupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, grpID)
		contactURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")

		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: grpID, Name: "Presales Alpha"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "alice", Name: "Alice"}); err != nil {
			t.Fatal(err)
		}

		if err := store.AddIdentityLabels(ctx, []string{groupURI}, []string{"   "}, "human"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("empty label err = %v, want ErrInvalidArgument", err)
		}
		if err := store.AddIdentityLabels(ctx, []string{groupURI}, []string{strings.Repeat("a", model.MaxIdentityLabelRunes+1)}, "human"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("oversized label err = %v, want ErrInvalidArgument", err)
		}
		if err := store.AddIdentityLabels(ctx, []string{"not-a-uri"}, []string{"售前"}, "human"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid uri err = %v, want ErrInvalidArgument", err)
		}

		unobservedURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "unobserved@group")
		var beforeCount int64
		if err := handle.Read().Model(&model.Identity{}).Where("channel_id = ?", ch.ID).Count(&beforeCount).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.AddIdentityLabels(ctx, []string{groupURI, contactURI, unobservedURI, groupURI}, []string{" 售前 ", "重点", "售前"}, "human"); err != nil {
			t.Fatalf("AddIdentityLabels: %v", err)
		}
		var afterCount int64
		if err := handle.Read().Model(&model.Identity{}).Where("channel_id = ?", ch.ID).Count(&afterCount).Error; err != nil {
			t.Fatal(err)
		}
		if afterCount != beforeCount {
			t.Fatalf("AddIdentityLabels must not create identities rows: before=%d after=%d", beforeCount, afterCount)
		}

		gotMap, err := store.ListIdentityLabels(ctx, []string{groupURI, contactURI, unobservedURI})
		if err != nil {
			t.Fatal(err)
		}
		wantLabels := []string{"售前", "重点"}
		slices.Sort(wantLabels)
		if !slices.Equal(gotMap[groupURI], wantLabels) || !slices.Equal(gotMap[contactURI], wantLabels) || !slices.Equal(gotMap[unobservedURI], wantLabels) {
			t.Fatalf("ListIdentityLabels = %+v, want %v", gotMap, wantLabels)
		}
		detail, err := store.Identity(ctx, groupURI)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(detail.Labels, wantLabels) {
			t.Fatalf("Identity().Labels = %v, want %v", detail.Labels, wantLabels)
		}

		allLabels, err := store.ListAllLabels(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(allLabels) != 2 || allLabels[0].Count != 3 || allLabels[1].Count != 3 {
			t.Fatalf("ListAllLabels(nil) = %+v", allLabels)
		}
		otherCh, err := store.EnsureChannel(ctx, "slack", "other")
		if err != nil {
			t.Fatal(err)
		}
		emptyLabels, err := store.ListAllLabels(ctx, []base.ChannelID{otherCh.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(emptyLabels) != 0 {
			t.Fatalf("ListAllLabels(otherCh) = %+v, want empty", emptyLabels)
		}

		mappings, err := store.LoadAllLabelMappings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := mappings[groupURI]["售前"]; !ok {
			t.Fatalf("LoadAllLabelMappings missing 售前 for %s: %+v", groupURI, mappings)
		}
		if err := store.RemoveIdentityLabels(ctx, []string{contactURI, unobservedURI}, []string{"重点"}); err != nil {
			t.Fatal(err)
		}
		both, err := store.ListURIsByLabels(ctx, []string{"售前", "重点"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(both, []string{groupURI}) {
			t.Fatalf("ListURIsByLabels([售前, 重点]) = %v, want [%s]", both, groupURI)
		}
	})
}

func TestDirectoryLabelTier0AndANDFiltering(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "dir-labels")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "room1@group", Name: "Presales Room 1"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "room2@group", Name: "Casual Room 2"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "alice/vip", Name: "Alice VIP", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "nonfriend", Name: "NonFriend", IsContact: false}); err != nil {
			t.Fatal(err)
		}

		room1URI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "room1@group")
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice/vip")
		nonfriendURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "nonfriend")

		if err := store.AddIdentityLabels(ctx, []string{room1URI}, []string{"售前", "重点"}, "human"); err != nil {
			t.Fatal(err)
		}
		if err := store.AddIdentityLabels(ctx, []string{aliceURI, nonfriendURI}, []string{"售前"}, "human"); err != nil {
			t.Fatal(err)
		}

		entries, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			MatchNote:        true,
		}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		byURI := map[string]model.DirectoryEntry{}
		for _, e := range entries {
			byURI[e.IdentityURI] = e
		}
		if byURI[room1URI].Tier != 0 || !slices.Equal(byURI[room1URI].Labels, []string{"售前", "重点"}) {
			t.Fatalf("room1 should be Tier 0 with labels, got %+v", byURI[room1URI])
		}
		if byURI[nonfriendURI].Tier != 0 {
			t.Fatalf("labeled non-friend should be elevated to Tier 0 and visible by default, got %+v", byURI[nonfriendURI])
		}
		room2URI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "room2@group")
		if byURI[room2URI].Tier != 2 {
			t.Fatalf("unlabeled room2 should stay Tier 2, got %+v", byURI[room2URI])
		}

		recorded, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			Recorded:         true,
			MatchNote:        true,
		}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(recorded) != 3 {
			t.Fatalf("recorded count = %d, want 3 (all labeled entries): %+v", len(recorded), recorded)
		}

		presales, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			Labels:           []string{"售前"},
			MatchNote:        true,
		}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(presales) != 3 {
			t.Fatalf("labels=[售前] count = %d, want 3", len(presales))
		}

		vipPresales, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			Labels:           []string{"售前", "重点"},
			MatchNote:        true,
		}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(vipPresales) != 1 || vipPresales[0].IdentityURI != room1URI {
			t.Fatalf("labels=[售前, 重点] = %+v, want only %s", vipPresales, room1URI)
		}
	})
}
