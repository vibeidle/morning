package db_test

import (
	"fmt"
	"slices"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestDirectoryMetadataFieldsRegionTripletAndMemberCount(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chDC, err := store.SaveInfo(ctx, model.Channel{RequestedChannelID: "ch_aaaa12", ChannelType: "discord", AccountID: "dc-meta", DisplayName: "Discord"})
		if err != nil {
			t.Fatal(err)
		}
		chFS, err := store.SaveInfo(ctx, model.Channel{RequestedChannelID: "ch_zzzz12", ChannelType: "feishu", AccountID: "fs-meta", DisplayName: "Feishu"})
		if err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chDC.ID,
			ID:        "alice-dc",
			Name:      "林小影",
			Remark:    "林疏影",
			Country:   "中国",
			Province:  "浙江",
			City:      "",
			Signature: "原生签名",
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chFS.ID,
			ID:        "alice-fs",
			Name:      "Alice FS",
			Country:   "美国",
			Province:  "纽约州",
			City:      "纽约",
			Signature: "飞书签名",
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chDC.ID,
			ID:        "bob-dc",
			Name:      "Bob Nick",
			Country:   "日本",
			Province:  "东京都",
			City:      "涩谷",
			Signature: "原始签名",
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{
			ChannelID:    chDC.ID,
			ID:           "grp-alpha",
			Name:         "产品共创群",
			Announcement: "第一行公告摘要\n第二行详细说明",
		}, []model.GroupMember{
			{ChannelID: chDC.ID, GroupID: "grp-alpha", ContactID: "alice-dc", NickName: "群内林疏影"},
			{ChannelID: chDC.ID, GroupID: "grp-alpha", ContactID: "bob-dc", NickName: "群内Bob"},
			{ChannelID: chDC.ID, GroupID: "grp-alpha", ContactID: "stranger-only", NickName: "陌生人昵称"},
		}); err != nil {
			t.Fatal(err)
		}

		aliceDC := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "alice-dc")
		aliceFS := uri.FormatIdentityURI(string(chFS.ID), model.IdentityKindContact, "alice-fs")
		bobDC := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "bob-dc")
		grpURI := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindGroup, "grp-alpha")

		if _, _, err := store.LinkPersonAccounts(ctx, []string{aliceDC, aliceFS}, "林疏影"); err != nil {
			t.Fatal(err)
		}
		newCity := "杭州"
		newSig := "覆盖后的签名"
		if _, err := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs: []string{bobDC},
			ProfileOverrides: &model.ProfileOverridesPatch{
				City:      &newCity,
				Signature: &newSig,
			},
			Source: model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}

		channels := []base.ChannelID{chDC.ID, chFS.ID}
		entries, total, err := store.SearchDirectoryWithTotal(ctx, model.DirectoryFilter{
			LocalChannelIDs:  channels,
			OrphanChannelIDs: channels,
			CollapsePersons:  true,
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if total != 4 || len(entries) != 2 {
			t.Fatalf("page1 len=%d total=%d, want len=2 total=4", len(entries), total)
		}

		allEntries, allTotal, err := store.SearchDirectoryWithTotal(ctx, model.DirectoryFilter{
			LocalChannelIDs:  channels,
			OrphanChannelIDs: channels,
			CollapsePersons:  true,
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if allTotal != 4 || len(allEntries) != 4 {
			t.Fatalf("all len=%d total=%d, want 4", len(allEntries), allTotal)
		}

		byURI := make(map[string]model.DirectoryEntry, len(allEntries))
		for _, e := range allEntries {
			byURI[e.IdentityURI] = e
		}

		alice := byURI[aliceDC]
		if alice.NickName != "林小影" || alice.Country != "中国" || alice.Province != "浙江" || alice.City != "" || alice.Signature != "原生签名" {
			t.Fatalf("collapsed alice metadata mismatch (must keep same-account region triplet): %+v", alice)
		}

		bob := byURI[bobDC]
		if bob.NickName != "Bob Nick" || bob.Country != "日本" || bob.Province != "东京都" || bob.City != "杭州" || bob.Signature != "覆盖后的签名" {
			t.Fatalf("overridden bob metadata mismatch: %+v", bob)
		}

		grp := byURI[grpURI]
		if grp.MemberCount != 3 || grp.Announcement != "第一行公告摘要" {
			t.Fatalf("group metadata mismatch: memberCount=%d announcement=%q, want 3 and first line", grp.MemberCount, grp.Announcement)
		}

		strangerURI := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "stranger-only")
		stranger := byURI[strangerURI]
		if stranger.NickName != "陌生人昵称" {
			t.Fatalf("group member stranger nickName = %q, want 陌生人昵称", stranger.NickName)
		}

		note := "群备注更新触发点刷新"
		if _, err := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs:   []string{grpURI},
			Note:   &note,
			Source: model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		afterPatch, _, err := store.SearchDirectoryWithTotal(ctx, model.DirectoryFilter{
			LocalChannelIDs:  channels,
			OrphanChannelIDs: channels,
			Kind:             model.IdentityKindGroup,
			MatchNote:        true,
		}, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(afterPatch) != 1 || afterPatch[0].MemberCount != 3 || afterPatch[0].Announcement != "第一行公告摘要" {
			t.Fatalf("group point patch lost memberCount or announcement: %+v", afterPatch)
		}
	})
}

func TestDirectoryFriendsFilterNonFlaggedChannelAndSummaryOptions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chDC, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "dc-fr", DisplayName: "Discord"})
		if err != nil {
			t.Fatal(err)
		}
		chEmail, err := store.SaveInfo(ctx, model.Channel{ChannelType: "email", AccountID: "mail-fr", DisplayName: "Email"})
		if err != nil {
			t.Fatal(err)
		}
		chCodex, err := store.SaveInfo(ctx, model.Channel{ChannelType: "codex", AccountID: "codex-fr", DisplayName: "Codex"})
		if err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{ChannelID: chDC.ID, ID: "dc-friend", Name: "好友甲", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chDC.ID, ID: "dc-nonfriend", Name: "非好友乙", IsContact: false}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chDC.ID, ID: "dc-grp", Name: "群聊丙"}, []model.GroupMember{
			{ChannelID: chDC.ID, GroupID: "dc-grp", ContactID: "dc-friend"},
			{ChannelID: chDC.ID, GroupID: "dc-grp", ContactID: "dc-stranger-1", NickName: "陌生人1"},
			{ChannelID: chDC.ID, GroupID: "dc-grp", ContactID: "dc-stranger-2", NickName: "陌生人2"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chEmail.ID, ID: "mail-user", Name: "邮箱联系人", IsContact: false}); err != nil {
			t.Fatal(err)
		}

		allChs := []base.ChannelID{chDC.ID, chEmail.ID, chCodex.ID}
		friendsFilter := model.DirectoryFilter{
			LocalChannelIDs:  allChs,
			OrphanChannelIDs: allChs,
			FriendsOnly:      true,
			CollapsePersons:  true,
			MatchNote:        true,
		}
		friendRows, friendTotal, err := store.SearchDirectoryWithTotal(ctx, friendsFilter, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if friendTotal != 2 || len(friendRows) != 2 {
			t.Fatalf("friendsOnly got len=%d total=%d (%+v), want 2 (dc-friend + non-flagged mail-user)", len(friendRows), friendTotal, friendRows)
		}
		gotIDs := []string{friendRows[0].SourceID, friendRows[1].SourceID}
		slices.Sort(gotIDs)
		if !slices.Equal(gotIDs, []string{"dc-friend", "mail-user"}) {
			t.Fatalf("friendsOnly sourceIDs = %v, want [dc-friend mail-user]", gotIDs)
		}

		friendCursor := model.CrossDirectoryPositionV2(friendsFilter, friendRows[0])
		nonFriendFilter := friendsFilter
		nonFriendFilter.FriendsOnly = false
		if _, err := store.SearchDirectory(ctx, nonFriendFilter, model.Page{After: friendCursor, Limit: 10}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected invalid argument when reusing friendsOnly cursor without friendsOnly, got %v", err)
		}

		onlineMap := map[base.ChannelID]bool{chDC.ID: true, chEmail.ID: true, chCodex.ID: true}
		sumDefault, err := store.DirectorySummary(ctx, allChs, allChs, true, true, false, onlineMap)
		if err != nil {
			t.Fatal(err)
		}
		if sumDefault.Counts.Friends != 2 || sumDefault.Counts.All != 3 || sumDefault.Counts.Contact != 2 || sumDefault.Counts.Group != 1 {
			t.Fatalf("summary(includeMembers=false) counts = %+v, want friends=2 all=3 contact=2 group=1", sumDefault.Counts)
		}
		for _, ch := range sumDefault.Channels {
			if ch.ChannelID == chCodex.ID {
				t.Fatalf("expected 0-count local agent channel codex to be omitted from summary channels, got %+v", sumDefault.Channels)
			}
		}

		sumWithMembers, err := store.DirectorySummary(ctx, allChs, allChs, true, true, true, onlineMap)
		if err != nil {
			t.Fatal(err)
		}
		if sumWithMembers.Counts.Friends != 2 || sumWithMembers.Counts.All != 6 || sumWithMembers.Counts.Contact != 5 || sumWithMembers.Counts.Group != 1 {
			t.Fatalf("summary(includeMembers=true) counts = %+v, want friends=2 all=6 contact=5 group=1", sumWithMembers.Counts)
		}
	})
}

func TestDirectorySummaryChannelsFoldSameChannelPersonWithMembers(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chDC, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "dc-fold", DisplayName: "Discord"})
		if err != nil {
			t.Fatal(err)
		}
		chFS, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "fs-fold", DisplayName: "Feishu"})
		if err != nil {
			t.Fatal(err)
		}

		for _, c := range []model.Contact{
			{ChannelID: chDC.ID, ID: "same-a", Name: "同通道主号", IsContact: true},
			{ChannelID: chDC.ID, ID: "same-b", Name: "同通道小号", IsContact: true},
			{ChannelID: chDC.ID, ID: "cross-dc", Name: "跨通道Discord", IsContact: true},
			{ChannelID: chFS.ID, ID: "cross-fs", Name: "跨通道飞书", IsContact: true},
		} {
			if err := store.SaveContact(ctx, c); err != nil {
				t.Fatal(err)
			}
		}

		members := []model.GroupMember{
			{ChannelID: chDC.ID, GroupID: "grp-fold", ContactID: "same-a"},
			{ChannelID: chDC.ID, GroupID: "grp-fold", ContactID: "same-b"},
		}
		for i := range 9 {
			members = append(members, model.GroupMember{
				ChannelID: chDC.ID,
				GroupID:   "grp-fold",
				ContactID: fmt.Sprintf("stranger-%d", i),
				NickName:  fmt.Sprintf("群友-%d", i),
			})
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chDC.ID, ID: "grp-fold", Name: "折叠测试群"}, members); err != nil {
			t.Fatal(err)
		}

		sameA := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "same-a")
		sameB := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "same-b")
		if _, _, err := store.LinkPersonAccounts(ctx, []string{sameA, sameB}, "同通道合并人"); err != nil {
			t.Fatal(err)
		}
		crossDC := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "cross-dc")
		crossFS := uri.FormatIdentityURI(string(chFS.ID), model.IdentityKindContact, "cross-fs")
		if _, _, err := store.LinkPersonAccounts(ctx, []string{crossDC, crossFS}, "跨通道合并人"); err != nil {
			t.Fatal(err)
		}

		allChs := []base.ChannelID{chDC.ID, chFS.ID}
		onlineMap := map[base.ChannelID]bool{chDC.ID: true, chFS.ID: true}

		sumCollapsed, err := store.DirectorySummary(ctx, allChs, allChs, true, true, true, onlineMap)
		if err != nil {
			t.Fatal(err)
		}
		dcCountCollapsed := -1
		fsCountCollapsed := -1
		for _, ch := range sumCollapsed.Channels {
			switch ch.ChannelID {
			case chDC.ID:
				dcCountCollapsed = ch.Count
			case chFS.ID:
				fsCountCollapsed = ch.Count
			}
		}
		_, dcTotalCollapsed, err := store.SearchDirectoryWithTotal(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{chDC.ID},
			OrphanChannelIDs: []base.ChannelID{chDC.ID},
			CollapsePersons:  true,
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if sumCollapsed.Counts.All != 12 || dcCountCollapsed != 12 || dcTotalCollapsed != 12 || fsCountCollapsed != 1 {
			t.Fatalf("collapsed summary mismatch: all=%d dcSummary=%d dcListTotal=%d fsSummary=%d, want 12/12/12/1", sumCollapsed.Counts.All, dcCountCollapsed, dcTotalCollapsed, fsCountCollapsed)
		}

		sumUncollapsed, err := store.DirectorySummary(ctx, allChs, allChs, true, false, true, onlineMap)
		if err != nil {
			t.Fatal(err)
		}
		dcCountUncollapsed := -1
		fsCountUncollapsed := -1
		for _, ch := range sumUncollapsed.Channels {
			switch ch.ChannelID {
			case chDC.ID:
				dcCountUncollapsed = ch.Count
			case chFS.ID:
				fsCountUncollapsed = ch.Count
			}
		}
		_, dcTotalUncollapsed, err := store.SearchDirectoryWithTotal(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{chDC.ID},
			OrphanChannelIDs: []base.ChannelID{chDC.ID},
			CollapsePersons:  false,
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if sumUncollapsed.Counts.All != 14 || dcCountUncollapsed != 13 || dcTotalUncollapsed != 13 || fsCountUncollapsed != 1 {
			t.Fatalf("uncollapsed summary mismatch: all=%d dcSummary=%d dcListTotal=%d fsSummary=%d, want 14/13/13/1", sumUncollapsed.Counts.All, dcCountUncollapsed, dcTotalUncollapsed, fsCountUncollapsed)
		}
	})
}
