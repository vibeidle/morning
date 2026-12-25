package db_test

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestDirectoryDisplayAndContactGroups(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch1, err := s.EnsureChannel(ctx, "discord", "display-ch1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := s.EnsureChannel(ctx, "discord", "display-ch2")
		if err != nil {
			t.Fatal(err)
		}
		channel, other := ch1.ID, ch2.ID

		contact := model.Contact{ChannelID: channel, ID: "alice", Name: "Alice", Remark: "Preferred"}
		if err := s.SaveContact(ctx, contact); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: other, ID: "alice", Name: "Other Alice"}); err != nil {
			t.Fatal(err)
		}
		for _, g := range []model.Group{
			{ChannelID: channel, ID: "a", Name: "Group A", Remark: "Project A", DisplayName: "Project A", SortName: "project a"},
			{ChannelID: channel, ID: "b", Name: "Group B", DisplayName: "Group B", SortName: "group b"},
			{ChannelID: other, ID: "a", Name: "Wrong group"},
		} {
			members := []model.GroupMember{
				{ChannelID: g.ChannelID, GroupID: g.ID, ContactID: "alice", NickName: g.ID + " nickname"},
				{ChannelID: g.ChannelID, GroupID: g.ID, ContactID: "bob", NickName: "Bob"},
			}
			if err := s.SaveGroup(ctx, g, members); err != nil {
				t.Fatal(err)
			}
		}

		personURI := uri.FormatIdentityURI(string(channel), model.IdentityKindContact, "alice")
		groupURI := uri.FormatIdentityURI(string(channel), model.IdentityKindGroup, "a")
		missingURI := uri.FormatIdentityURI(string(channel), model.IdentityKindContact, "missing")

		person, err := s.Identity(ctx, personURI)
		if err != nil || person.Name != "Preferred" {
			t.Fatal(person, err)
		}
		group, err := s.Identity(ctx, groupURI)
		if err != nil || group.Name != "Project A" {
			t.Fatal(group, err)
		}
		missing, err := s.Identity(ctx, missingURI)
		if err != nil || missing.Name != "missing" {
			t.Fatal(missing, err)
		}

		groups, err := s.ContactGroups(ctx, string(channel), "alice")
		if err != nil || len(groups) != 2 || groups[0].GroupName != "Project A" || groups[1].GroupName != "Group B" || groups[0].NickName != "a nickname" {
			t.Fatal(groups, err)
		}
		bobGroups, err := s.ContactGroups(ctx, string(channel), "bob")
		if err != nil || len(bobGroups) != 2 || bobGroups[0].NickName != "Bob" {
			t.Fatal("other member nickname", bobGroups, err)
		}

		contact.Remark = ""
		if err := s.SaveContact(ctx, contact); err != nil {
			t.Fatal(err)
		}
		person, err = s.Identity(ctx, personURI)
		if err != nil || person.Name != "Alice" {
			t.Fatal(person, err)
		}
		if err := s.SaveGroup(ctx, model.Group{ChannelID: channel, ID: "a", Name: "Renamed"}, nil); err != nil {
			t.Fatal(err)
		}
		groups, err = s.ContactGroups(ctx, string(channel), "alice")
		if err != nil || len(groups) != 1 || groups[0].GroupID != "b" {
			t.Fatal("replaced membership remained", groups, err)
		}
		group, err = s.Identity(ctx, groupURI)
		if err != nil || group.Name != "Renamed" {
			t.Fatal(group, err)
		}

		if err := h.Write().Where("channel_id = ?", channel).Delete(&model.Contact{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Where("channel_id = ? AND id = ?", channel, "a").Delete(&model.Group{}).Error; err != nil {
			t.Fatal(err)
		}
		group, err = s.Identity(ctx, groupURI)
		if err != nil || group.Name != "Renamed" {
			t.Fatal("missing group should fall back to last_name", group, err)
		}
		person, err = s.Identity(ctx, personURI)
		if err != nil || person.Name != "b nickname" {
			t.Fatal("deleted contact should fall back to remaining group member name", person, err)
		}
		if err := h.Write().Where("channel_id = ?", channel).Delete(&model.GroupMember{}).Error; err != nil {
			t.Fatal(err)
		}
		person, err = s.Identity(ctx, personURI)
		if err != nil || person.Name != "Alice" {
			t.Fatal("missing directory should fall back to last_name without using another channel", person, err)
		}
	})
}

func TestGroupStrangerIdentityNameAndKeywordSearch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "discord", "stranger-ch")
		if err != nil {
			t.Fatal(err)
		}
		channel := ch.ID
		groups := []struct {
			id      string
			members []model.GroupMember
		}{
			{
				id: "grp-a",
				members: []model.GroupMember{
					{ChannelID: channel, GroupID: "grp-a", ContactID: "stranger-1"},
					{ChannelID: channel, GroupID: "grp-a", ContactID: "stranger-2", NickName: "AlphaNick"},
				},
			},
			{
				id: "grp-b",
				members: []model.GroupMember{
					{ChannelID: channel, GroupID: "grp-b", ContactID: "stranger-1", DisplayName: "BetaDisplay", Name: "BetaName"},
					{ChannelID: channel, GroupID: "grp-b", ContactID: "stranger-2", DisplayName: "LaterGroupDisplay"},
				},
			},
			{
				id: "grp-c",
				members: []model.GroupMember{
					{ChannelID: channel, GroupID: "grp-c", ContactID: "stranger-1", DisplayName: "GammaDisplay"},
				},
			},
		}
		for _, g := range groups {
			if err := s.SaveGroup(ctx, model.Group{ChannelID: channel, ID: g.id, Name: g.id}, g.members); err != nil {
				t.Fatal(err)
			}
		}

		s1URI := uri.FormatIdentityURI(string(channel), model.IdentityKindContact, "stranger-1")
		s2URI := uri.FormatIdentityURI(string(channel), model.IdentityKindContact, "stranger-2")

		e1, err := s.Identity(ctx, s1URI)
		if err != nil {
			t.Fatal(err)
		}
		if e1.Name != "BetaDisplay" {
			t.Fatalf("stranger-1 name = %q, want %q (first nonempty by group_id order)", e1.Name, "BetaDisplay")
		}

		e2, err := s.Identity(ctx, s2URI)
		if err != nil {
			t.Fatal(err)
		}
		if e2.Name != "AlphaNick" {
			t.Fatalf("stranger-2 name = %q, want %q (grp-a precedes grp-b)", e2.Name, "AlphaNick")
		}

		channels := []base.ChannelID{channel}
		found, err := s.SearchDirectory(ctx, model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Keyword: "betadisplay", MatchNote: true}, model.Page{})
		if err != nil || len(found) != 1 || found[0].IdentityURI != s1URI || found[0].Name != "BetaDisplay" {
			t.Fatalf("keyword search for group stranger failed: rows=%+v err=%v", found, err)
		}

		foundNick, err := s.SearchDirectory(ctx, model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Keyword: "alphanick", MatchNote: true}, model.Page{})
		if err != nil || len(foundNick) != 1 || foundNick[0].IdentityURI != s2URI {
			t.Fatalf("keyword search for group nickname failed: rows=%+v err=%v", foundNick, err)
		}
	})
}

func TestIdentityNoteAndFilters(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "discord", "note-ch")
		if err != nil {
			t.Fatal(err)
		}
		channel := ch.ID
		if err := s.SaveContact(ctx, model.Contact{ChannelID: channel, ID: "alice", Name: "Alice_100%", Remark: "Partner Alice"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{ChannelID: channel, ID: "grp", Name: "Design Ops"}, nil); err != nil {
			t.Fatal(err)
		}
		personURI := uri.FormatIdentityURI(string(channel), model.IdentityKindContact, "alice")
		groupURI := uri.FormatIdentityURI(string(channel), model.IdentityKindGroup, "grp")

		person, err := s.Identity(ctx, personURI)
		if err != nil {
			t.Fatal(err)
		}
		group, err := s.Identity(ctx, groupURI)
		if err != nil {
			t.Fatal(err)
		}
		if person.Kind != model.IdentityKindContact || group.Kind != model.IdentityKindGroup {
			t.Fatalf("resolved kinds = %+v / %+v", person, group)
		}
		updated, err := s.UpsertIdentityNote(ctx, personURI, "Key stakeholder for Q4_100%", model.IdentityNoteSourceHuman)
		if err != nil || updated.Note != "Key stakeholder for Q4_100%" || updated.NoteSource != model.IdentityNoteSourceHuman || updated.NoteUpdatedAt == nil {
			t.Fatalf("UpsertIdentityNote = %+v %v", updated, err)
		}

		channels := []base.ChannelID{channel}
		contacts, err := s.SearchDirectory(ctx, model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Kind: model.IdentityKindContact, MatchNote: true}, model.Page{})
		if err != nil || len(contacts) != 1 || contacts[0].IdentityURI != personURI {
			t.Fatalf("kind=contact = %+v err=%v", contacts, err)
		}
		groups, err := s.SearchDirectory(ctx, model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Kind: model.IdentityKindGroup, MatchNote: true}, model.Page{})
		if err != nil || len(groups) != 1 || groups[0].IdentityURI != groupURI {
			t.Fatalf("kind=group = %+v err=%v", groups, err)
		}
		byNote, err := s.SearchDirectory(ctx, model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Keyword: "q4_100%", MatchNote: true}, model.Page{})
		if err != nil || len(byNote) != 1 || byNote[0].IdentityURI != personURI {
			t.Fatalf("keyword by note = %+v err=%v", byNote, err)
		}
		byGroup, err := s.SearchDirectory(ctx, model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Keyword: "design ops", MatchNote: true}, model.Page{})
		if err != nil || len(byGroup) != 1 || byGroup[0].IdentityURI != groupURI {
			t.Fatalf("keyword by group name = %+v err=%v", byGroup, err)
		}
		cleared, err := s.UpsertIdentityNote(ctx, personURI, "", model.IdentityNoteSourceHuman)
		if err != nil || cleared.Note != "" || cleared.NoteSource != "" {
			t.Fatalf("clear note = %+v %v", cleared, err)
		}
	})
}
