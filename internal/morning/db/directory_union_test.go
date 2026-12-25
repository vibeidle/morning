package db_test

import (
	"slices"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestSearchDirectoryValueTiersNoiseSuppressionAndPagination(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch1, err := s.EnsureChannel(ctx, "discord", "dir-ch1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := s.EnsureChannel(ctx, "feishu", "dir-ch2")
		if err != nil {
			t.Fatal(err)
		}

		if err := s.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "c_alice", DisplayName: "Alice", SortName: "alice", Remark: "VIP Alice", Company: "Acme", Job: "PM"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "c_bob", DisplayName: "Bob", SortName: "bob"}); err != nil {
			t.Fatal(err)
		}
		for _, g := range []struct {
			id      string
			name    string
			members []model.GroupMember
		}{
			{
				id:   "g_1",
				name: "Group 1",
				members: []model.GroupMember{
					{ChannelID: ch1.ID, GroupID: "g_1", ContactID: "c_alice", DisplayName: "Alice In G1"},
					{ChannelID: ch1.ID, GroupID: "g_1", ContactID: "stranger_x", DisplayName: "Stranger Alpha", SortName: "stranger alpha"},
				},
			},
			{
				id:   "g_2",
				name: "Group 2",
				members: []model.GroupMember{
					{ChannelID: ch1.ID, GroupID: "g_2", ContactID: "stranger_x", DisplayName: "Stranger Beta", SortName: "stranger beta"},
				},
			},
			{
				id:   "g_3",
				name: "Group 3",
				members: []model.GroupMember{
					{ChannelID: ch1.ID, GroupID: "g_3", ContactID: "stranger_x", DisplayName: "Stranger Gamma", SortName: "stranger gamma"},
				},
			},
		} {
			if err := s.SaveGroup(ctx, model.Group{ChannelID: ch1.ID, ID: g.id, DisplayName: g.name, SortName: g.id, Announcement: "First line\nSecond"}, g.members); err != nil {
				t.Fatal(err)
			}
		}

		aliceURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "c_alice")
		if _, err := s.UpsertIdentityNote(ctx, aliceURI, "底价50万\n第二行", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		groupMsgAt := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		if err := s.RecordIdentityActivity(ctx, ch1.ID, []model.IdentityActivity{
			{Kind: model.IdentityKindContact, SourceID: "stranger_x", GroupMsgAt: &groupMsgAt},
		}); err != nil {
			t.Fatal(err)
		}

		if err := s.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "c_deleted_noted", DisplayName: "张三-已删好友", SortName: "zhangsan"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "c_deleted_plain", DisplayName: "李四-无记录已删", SortName: "lisi"}); err != nil {
			t.Fatal(err)
		}
		orphanNotedURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "c_deleted_noted")
		if _, err := s.UpsertIdentityNote(ctx, orphanNotedURI, "已离职但需保留档案", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Where("channel_id = ? AND id IN ?", ch1.ID, []string{"c_deleted_noted", "c_deleted_plain"}).Delete(&model.Contact{}).Error; err != nil {
			t.Fatal(err)
		}

		allChannels := []base.ChannelID{ch1.ID, ch2.ID}

		defaultRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  allChannels,
			OrphanChannelIDs: allChannels,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(defaultRows) != 6 {
			t.Fatalf("default rows = %d, want 6: %+v", len(defaultRows), defaultRows)
		}
		if defaultRows[0].Tier != 0 || defaultRows[1].Tier != 0 || defaultRows[2].Tier != 1 || defaultRows[2].SourceID != "c_bob" || defaultRows[3].Tier != 2 {
			t.Fatalf("unexpected tier ordering in default rows: %+v", defaultRows)
		}
		for _, r := range defaultRows {
			if r.SourceID == "stranger_x" {
				t.Fatalf("zero-value group member stranger_x leaked into default list despite last_group_msg_at: %+v", r)
			}
			if r.SourceID == "c_deleted_plain" {
				t.Fatalf("zero-value orphan c_deleted_plain leaked into default list: %+v", r)
			}
		}

		allRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  allChannels,
			OrphanChannelIDs: allChannels,
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(allRows) != 7 {
			t.Fatalf("includeMembers rows = %d, want 7: %+v", len(allRows), allRows)
		}

		var strangerCount int
		var foundOrphan, foundAlice *model.DirectoryEntry
		for i := range allRows {
			r := &allRows[i]
			if r.SourceID == "stranger_x" {
				strangerCount++
				if r.Name != "Stranger Alpha" || r.Tier != 3 {
					t.Fatalf("stranger_x = %+v, want Name=%q Tier=3", r, "Stranger Alpha")
				}
			}
			if r.SourceID == "c_deleted_noted" {
				foundOrphan = r
			}
			if r.SourceID == "c_alice" {
				foundAlice = r
			}
		}
		if strangerCount != 1 {
			t.Fatalf("stranger_x appeared %d times, want 1", strangerCount)
		}
		if foundOrphan == nil || !foundOrphan.Orphaned || foundOrphan.Name != "张三-已删好友" || foundOrphan.IdentityURI != orphanNotedURI || foundOrphan.Tier != 0 {
			t.Fatalf("orphan entry mismatch: %+v", foundOrphan)
		}
		if foundAlice == nil || foundAlice.IdentityURI != aliceURI || foundAlice.NotePreview != "底价50万" || foundAlice.Summary != "Acme · PM" || foundAlice.Tier != 0 {
			t.Fatalf("alice entry mismatch: %+v", foundAlice)
		}

		strangerSearch, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  allChannels,
			OrphanChannelIDs: allChannels,
			Keyword:          "Stranger Alpha",
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil || len(strangerSearch) != 1 || strangerSearch[0].SourceID != "stranger_x" {
			t.Fatalf("keyword search for stranger_x = %+v err=%v", strangerSearch, err)
		}

		nonAdminNoteSearch, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  allChannels,
			OrphanChannelIDs: allChannels,
			Keyword:          "底价50万",
			MatchNote:        false,
		}, model.Page{Limit: 100})
		if err != nil || len(nonAdminNoteSearch) != 0 {
			t.Fatalf("non-admin matched identity note: %+v err=%v", nonAdminNoteSearch, err)
		}
		nonAdminAll, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  allChannels,
			OrphanChannelIDs: allChannels,
			IncludeMembers:   true,
			MatchNote:        false,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range nonAdminAll {
			if r.NotePreview != "" {
				t.Fatalf("non-admin received NotePreview on %+v", r)
			}
			if r.SourceID == "c_deleted_noted" {
				t.Fatalf("non-admin saw note-only orphan: %+v", r)
			}
		}

		adminNoteSearch, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  allChannels,
			OrphanChannelIDs: allChannels,
			Keyword:          "底价50万",
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil || len(adminNoteSearch) != 1 || adminNoteSearch[0].SourceID != "c_alice" {
			t.Fatalf("admin note search = %+v err=%v", adminNoteSearch, err)
		}

		recordedRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  allChannels,
			OrphanChannelIDs: allChannels,
			Recorded:         true,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil || len(recordedRows) != 2 {
			t.Fatalf("recorded=true = %+v err=%v", recordedRows, err)
		}

		var paged []string
		after := ""
		for {
			pageRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
				LocalChannelIDs:  allChannels,
				OrphanChannelIDs: allChannels,
				IncludeMembers:   true,
				MatchNote:        true,
			}, model.Page{After: after, Limit: 2})
			if err != nil {
				t.Fatal(err)
			}
			if len(pageRows) == 0 {
				break
			}
			for _, r := range pageRows {
				paged = append(paged, string(r.ChannelID)+":"+r.Kind+":"+r.SourceID)
			}
			last := pageRows[len(pageRows)-1]
			after = model.CrossDirectoryPosition(last.Tier, last.InvActivityScore, last.SortName, last.ChannelID, last.Kind, last.SourceID)
		}
		var expected []string
		for _, r := range allRows {
			expected = append(expected, string(r.ChannelID)+":"+r.Kind+":"+r.SourceID)
		}
		if !slices.Equal(paged, expected) {
			t.Fatalf("forward pagination mismatch:\ngot  %v\nwant %v", paged, expected)
		}

		var revPages [][]string
		before := database.KeyPageEnd
		for {
			pageRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
				LocalChannelIDs:  allChannels,
				OrphanChannelIDs: allChannels,
				IncludeMembers:   true,
				MatchNote:        true,
			}, model.Page{Before: before, Limit: 2})
			if err != nil {
				t.Fatal(err)
			}
			if len(pageRows) == 0 {
				break
			}
			var chunk []string
			for _, r := range pageRows {
				chunk = append(chunk, string(r.ChannelID)+":"+r.Kind+":"+r.SourceID)
			}
			revPages = append(revPages, chunk)
			first := pageRows[0]
			before = model.CrossDirectoryPosition(first.Tier, first.InvActivityScore, first.SortName, first.ChannelID, first.Kind, first.SourceID)
		}
		slices.Reverse(revPages)
		var backward []string
		for _, chunk := range revPages {
			backward = append(backward, chunk...)
		}
		if !slices.Equal(backward, expected) {
			t.Fatalf("backward pagination mismatch:\ngot  %v\nwant %v", backward, expected)
		}
	})
}

// TestSearchDirectoryNotedGroupStrangerSingleRowAndOrphanTransition ensures a non-contact group member with a note
// appears exactly once in Tier 0 with Orphaned=false (never duplicated by the orphan segment) and transitions cleanly
// to Orphaned=true with last_name fallback after its group_members records are removed.
func TestSearchDirectoryNotedGroupStrangerSingleRowAndOrphanTransition(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "discord", "dir-stranger-ent")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_1", DisplayName: "Group One", SortName: "g_1"}, []model.GroupMember{
			{ChannelID: ch.ID, GroupID: "g_1", ContactID: "stranger_noted", DisplayName: "群路人甲", SortName: "qunluren"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_2", DisplayName: "Group Two", SortName: "g_2"}, []model.GroupMember{
			{ChannelID: ch.ID, GroupID: "g_2", ContactID: "stranger_noted", DisplayName: "群路人甲-二号群", SortName: "qunluren2"},
		}); err != nil {
			t.Fatal(err)
		}

		strangerURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "stranger_noted")
		noted, err := s.UpsertIdentityNote(ctx, strangerURI, "重要供应商联系人", model.IdentityNoteSourceHuman)
		if err != nil {
			t.Fatal(err)
		}
		if noted.Name != "群路人甲" {
			t.Fatalf("noted Name = %q, want %q", noted.Name, "群路人甲")
		}

		channels := []base.ChannelID{ch.ID}
		assertSingle := func(label string, filter model.DirectoryFilter, wantOrphaned bool) {
			t.Helper()
			rows, err := s.SearchDirectory(ctx, filter, model.Page{Limit: 100})
			if err != nil {
				t.Fatalf("%s: SearchDirectory failed: %v", label, err)
			}
			var matched []model.DirectoryEntry
			for _, r := range rows {
				if r.SourceID == "stranger_noted" {
					matched = append(matched, r)
				}
			}
			if len(matched) != 1 {
				t.Fatalf("%s: got %d rows for stranger_noted, want 1: %+v", label, len(matched), matched)
			}
			got := matched[0]
			if got.IdentityURI != strangerURI || got.Orphaned != wantOrphaned || got.Name != "群路人甲" || got.Kind != model.IdentityKindContact || got.Tier != 0 {
				t.Fatalf("%s: unexpected entry %+v (want uri=%s orphaned=%v name=%q tier=0)", label, got, strangerURI, wantOrphaned, "群路人甲")
			}
		}

		assertSingle("active/default", model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, MatchNote: true}, false)
		assertSingle("active/recorded", model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Recorded: true, MatchNote: true}, false)
		assertSingle("active/keyword", model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Keyword: "群路人甲", MatchNote: true}, false)

		if err := h.Write().WithContext(ctx).Where("channel_id = ? AND contact_id = ?", ch.ID, "stranger_noted").Delete(&model.GroupMember{}).Error; err != nil {
			t.Fatal(err)
		}
		s.InvalidateDirectoryIndex()

		assertSingle("orphan/default", model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, MatchNote: true}, true)
		assertSingle("orphan/recorded", model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Recorded: true, MatchNote: true}, true)
		assertSingle("orphan/keyword", model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Keyword: "群路人甲", MatchNote: true}, true)
	})
}

func TestSearchDirectorySuppressesNonContactRowsWhenChannelFlagsContacts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		dc, err := s.EnsureChannel(ctx, "discord", "dir-dc-flag")
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.EnsureChannel(ctx, "slack", "dir-unflagged")
		if err != nil {
			t.Fatal(err)
		}

		if err := s.SaveContact(ctx, model.Contact{ChannelID: dc.ID, ID: "c_friend", DisplayName: "Friend Alice", SortName: "friend", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: dc.ID, ID: "c_nonfriend", DisplayName: "NonFriend Member", SortName: "nonfriend", IsContact: false}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: dc.ID, ID: "c_nonfriend_noted", DisplayName: "Noted Stranger", SortName: "noted", IsContact: false}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: other.ID, ID: "c_unflagged", DisplayName: "Unflagged Contact", SortName: "unflagged", IsContact: false}); err != nil {
			t.Fatal(err)
		}
		notedURI := uri.FormatIdentityURI(string(dc.ID), model.IdentityKindContact, "c_nonfriend_noted")
		if _, err := s.UpsertIdentityNote(ctx, notedURI, "Important vendor", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		channels := []base.ChannelID{dc.ID, other.ID}

		defaultRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  channels,
			OrphanChannelIDs: channels,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(defaultRows) != 3 {
			t.Fatalf("default rows = %d, want 3 (c_nonfriend_noted, c_friend, c_unflagged): %+v", len(defaultRows), defaultRows)
		}
		if defaultRows[0].SourceID != "c_nonfriend_noted" || defaultRows[0].Tier != 0 {
			t.Fatalf("row[0] = %+v, want c_nonfriend_noted tier 0", defaultRows[0])
		}
		if defaultRows[1].SourceID != "c_friend" || defaultRows[1].Tier != 1 {
			t.Fatalf("row[1] = %+v, want c_friend tier 1", defaultRows[1])
		}
		if defaultRows[2].SourceID != "c_unflagged" || defaultRows[2].Tier != 1 {
			t.Fatalf("row[2] = %+v, want c_unflagged tier 1", defaultRows[2])
		}

		withMembers, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  channels,
			OrphanChannelIDs: channels,
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(withMembers) != 4 {
			t.Fatalf("includeMembers rows = %d, want 4: %+v", len(withMembers), withMembers)
		}
		if withMembers[3].SourceID != "c_nonfriend" || withMembers[3].Tier != 3 {
			t.Fatalf("row[3] = %+v, want c_nonfriend tier 3", withMembers[3])
		}

		searched, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  channels,
			OrphanChannelIDs: channels,
			Keyword:          "NonFriend Member",
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(searched) != 1 || searched[0].SourceID != "c_nonfriend" || searched[0].Tier != 3 {
			t.Fatalf("keyword search = %+v, want single c_nonfriend tier 3", searched)
		}
	})
}

func TestSearchDirectorySourceIDAndArchivedCountConsistency(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		dc, err := s.EnsureChannel(ctx, "discord", "dir-srcid-arch")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: dc.ID, ID: "user_alpha", DisplayName: "Display Only", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{ChannelID: dc.ID, ID: "room_core_01@group", Name: "Core Group"}, []model.GroupMember{
			{ChannelID: dc.ID, GroupID: "room_core_01@group", ContactID: "gm_stranger_42", DisplayName: "Stranger Display"},
		}); err != nil {
			t.Fatal(err)
		}
		noteOrphanURI := uri.FormatIdentityURI(string(dc.ID), model.IdentityKindContact, "orphan_note_only")
		if _, err := s.UpsertIdentityNote(ctx, noteOrphanURI, "admin private note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		groupOnlyTs := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
		if err := s.RecordIdentityActivity(ctx, dc.ID, []model.IdentityActivity{
			{Kind: model.IdentityKindContact, SourceID: "orphan_group_only", LastName: "Group Only Orphan", GroupMsgAt: &groupOnlyTs},
		}); err != nil {
			t.Fatal(err)
		}

		chs := []base.ChannelID{dc.ID}
		hitContact, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "user_alpha",
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(hitContact) != 1 || hitContact[0].SourceID != "user_alpha" || hitContact[0].MatchField != "sourceID" {
			t.Fatalf("sourceID contact search = %+v, want single user_alpha matchField=sourceID", hitContact)
		}

		hitGroup, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "room_core_01@group",
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(hitGroup) != 1 || hitGroup[0].SourceID != "room_core_01@group" {
			t.Fatalf("sourceID group search = %+v, want single group hit", hitGroup)
		}

		hitMember, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "gm_stranger_42",
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(hitMember) != 1 || hitMember[0].SourceID != "gm_stranger_42" {
			t.Fatalf("sourceID group member search = %+v, want single member hit", hitMember)
		}

		nonAdminNoteOrphan, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "orphan_note_only",
			MatchNote:        false,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(nonAdminNoteOrphan) != 0 {
			t.Fatalf("non-admin leaked noteOnlyOrphan via sourceID search: %+v", nonAdminNoteOrphan)
		}

		summary, err := s.DirectorySummary(ctx, chs, chs, true, true, true, map[base.ChannelID]bool{dc.ID: true})
		if err != nil {
			t.Fatal(err)
		}
		archivedRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Archived:         true,
			CollapsePersons:  true,
			MatchNote:        true,
		}, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if summary.Counts.Archived != len(archivedRows) || summary.Counts.Archived != 1 {
			t.Fatalf("archived count mismatch: summary=%d list=%d rows=%+v", summary.Counts.Archived, len(archivedRows), archivedRows)
		}
	})
}
