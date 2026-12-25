package db_test

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestAccountProjectionPayloadDirectoryAndProfileParity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "discord", "proj-payload")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{
			ChannelID:   ch.ID,
			ID:          "c_pay",
			DisplayName: "Payload User",
			Name:        "Payload Raw",
			IsContact:   true,
			Payload:     mustJSON(t, `{"handle":"h_proj_42","corpName":"Morning Labs","description":1e400,"remarkDesc":"overflow safe desc","gender":1e400,"sex":2}`),
		}); err != nil {
			t.Fatal(err)
		}

		chs := []base.ChannelID{ch.ID}
		hitHandle, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "h_proj_42",
			MatchNote:        false,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(hitHandle) != 1 || hitHandle[0].SourceID != "c_pay" || hitHandle[0].MatchField != "alias" {
			t.Fatalf("directory handle search = %+v, want single c_pay matchField=alias", hitHandle)
		}

		hitCorp, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "Morning Labs",
			MatchNote:        false,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(hitCorp) != 1 || hitCorp[0].SourceID != "c_pay" || hitCorp[0].MatchField != "enterpriseName" {
			t.Fatalf("directory corpName search = %+v, want single c_pay matchField=enterpriseName", hitCorp)
		}

		contactURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c_pay")
		profiles, err := s.IdentityAccountProfilesForViewer(ctx, []string{contactURI}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(profiles) != 1 {
			t.Fatalf("profiles len = %d, want 1", len(profiles))
		}
		p := profiles[0]
		if p.Alias != "h_proj_42" || p.EnterpriseName != "Morning Labs" || p.RemarkDescription != "overflow safe desc" || p.Gender != "female" {
			t.Fatalf("profile payload fields = {alias:%q enterprise:%q desc:%q gender:%q}, want {h_proj_42 Morning Labs overflow safe desc female}",
				p.Alias, p.EnterpriseName, p.RemarkDescription, p.Gender)
		}
	})
}

func TestAccountProjectionGroupMemberNamePriorityAndBlankRowSkipping(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "discord", "proj-member")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_01", Name: "Group 1"}, []model.GroupMember{
			{ChannelID: ch.ID, GroupID: "g_01", ContactID: "gm_drift", DisplayName: "   ", Remark: "", Name: "", NickName: ""},
			{ChannelID: ch.ID, GroupID: "g_01", ContactID: "gm_remark", DisplayName: " ", Remark: "Remark Wins", Name: "Name Loses", NickName: "Nick Loses"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_02", Name: "Group 2"}, []model.GroupMember{
			{ChannelID: ch.ID, GroupID: "g_02", ContactID: "gm_drift", DisplayName: "", Remark: "", Name: "Canonical Name", NickName: "Alias Nick"},
		}); err != nil {
			t.Fatal(err)
		}

		memberURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "gm_drift")
		remarkURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "gm_remark")
		detail, err := s.IdentityForViewer(ctx, memberURI, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Name != "Canonical Name" {
			t.Fatalf("IdentityForViewer Name = %q, want %q", detail.Name, "Canonical Name")
		}

		detailsMap, err := s.IdentityDetailsByURIsForViewer(ctx, []string{memberURI, remarkURI}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if detailsMap[memberURI].Name != "Canonical Name" || detailsMap[remarkURI].Name != "Remark Wins" {
			t.Fatalf("IdentityDetailsByURIsForViewer = %+v", detailsMap)
		}

		profiles, err := s.IdentityAccountProfilesForViewer(ctx, []string{memberURI, remarkURI}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(profiles) != 2 || profiles[0].Name != "Canonical Name" || profiles[0].NickName != "Alias Nick" || profiles[1].Name != "Remark Wins" {
			t.Fatalf("IdentityAccountProfilesForViewer = %+v", profiles)
		}

		chs := []base.ChannelID{ch.ID}
		dirRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "Canonical Name",
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(dirRows) != 1 || dirRows[0].Name != "Canonical Name" || dirRows[0].NickName != "Alias Nick" {
			t.Fatalf("SearchDirectory = %+v, want single Name=%q NickName=%q", dirRows, "Canonical Name", "Alias Nick")
		}
	})
}

func TestAccountProjectionSuppressedOnlyOrphanNonAdminConsistency(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "discord", "proj-suppressed")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{
			ChannelID:   ch.ID,
			ID:          "c_sup_ghost",
			DisplayName: "Suppressed Ghost",
			IsContact:   true,
			Labels:      sqltype.StringList{"ChannelTag"},
		}); err != nil {
			t.Fatal(err)
		}
		ghostURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c_sup_ghost")
		if _, err := s.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs:         []string{ghostURI},
			RemoveLabels: []string{"ChannelTag"},
			Source:       model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{
			ChannelID:   ch.ID,
			ID:          "c_note_ghost",
			DisplayName: "Note Only Ghost",
			IsContact:   true,
		}); err != nil {
			t.Fatal(err)
		}
		noteGhostURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c_note_ghost")
		if _, err := s.UpsertIdentityNote(ctx, noteGhostURI, "private admin note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Delete(&model.Contact{}, "channel_id = ? AND id = ?", ch.ID, "c_sup_ghost").Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Delete(&model.Contact{}, "channel_id = ? AND id = ?", ch.ID, "c_note_ghost").Error; err != nil {
			t.Fatal(err)
		}
		s.PatchDirectoryIdentities(ctx, []string{ghostURI, noteGhostURI})

		canRead := func(id string) bool { return id == string(ch.ID) }

		detail, err := s.IdentityForViewer(ctx, ghostURI, false, canRead)
		if err != nil {
			t.Fatal(err)
		}
		if !detail.Orphaned || detail.Name != "Suppressed Ghost" || detail.FirstSeen == nil {
			t.Fatalf("non-admin IdentityForViewer = %+v, want Orphaned=true Name=%q FirstSeen!=nil", detail, "Suppressed Ghost")
		}

		profiles, err := s.IdentityAccountProfilesForViewer(ctx, []string{ghostURI}, false, canRead)
		if err != nil {
			t.Fatal(err)
		}
		if len(profiles) != 1 || !profiles[0].Orphaned || profiles[0].Name != "Suppressed Ghost" {
			t.Fatalf("non-admin IdentityAccountProfilesForViewer = %+v, want Orphaned=true Name=%q", profiles, "Suppressed Ghost")
		}

		chs := []base.ChannelID{ch.ID}
		dirRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			Keyword:          "Suppressed Ghost",
			MatchNote:        false,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(dirRows) != 1 || dirRows[0].SourceID != "c_sup_ghost" || !dirRows[0].Orphaned || dirRows[0].Name != "Suppressed Ghost" {
			t.Fatalf("non-admin SearchDirectory for suppressed-only orphan = %+v, want single c_sup_ghost", dirRows)
		}

		defaultRows, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  chs,
			OrphanChannelIDs: chs,
			MatchNote:        false,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(defaultRows) != 1 || defaultRows[0].SourceID != "c_sup_ghost" || !defaultRows[0].Orphaned || defaultRows[0].Name != "Suppressed Ghost" {
			t.Fatalf("non-admin default SearchDirectory for suppressed-only orphan = %+v, want single c_sup_ghost (and exclude note-only orphan)", defaultRows)
		}
	})
}

func TestAccountProjectionViewerScopedLinkedPersonIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		chVis, err := s.EnsureChannel(ctx, "discord", "proj-vis")
		if err != nil {
			t.Fatal(err)
		}
		chHid, err := s.EnsureChannel(ctx, "feishu", "proj-hid")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{
			ChannelID:   chVis.ID,
			ID:          "c_link_orphan",
			DisplayName: "Linked Ghost",
			IsContact:   true,
		}); err != nil {
			t.Fatal(err)
		}
		orphanURI := uri.FormatIdentityURI(string(chVis.ID), model.IdentityKindContact, "c_link_orphan")
		if _, err := s.UpsertIdentityNote(ctx, orphanURI, "admin secret note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Delete(&model.Contact{}, "channel_id = ? AND id = ?", chVis.ID, "c_link_orphan").Error; err != nil {
			t.Fatal(err)
		}
		s.PatchDirectoryIdentities(ctx, []string{orphanURI})

		if err := s.SaveContact(ctx, model.Contact{
			ChannelID:   chHid.ID,
			ID:          "c_hid_peer",
			DisplayName: "Hidden Peer",
			IsContact:   true,
		}); err != nil {
			t.Fatal(err)
		}
		hidURI := uri.FormatIdentityURI(string(chHid.ID), model.IdentityKindContact, "c_hid_peer")
		if _, _, err := s.LinkPersonAccounts(ctx, []string{orphanURI, hidURI}, "Linked Person"); err != nil {
			t.Fatal(err)
		}

		canVisOnly := func(id string) bool { return id == string(chVis.ID) }
		dVisOnly, err := s.IdentityForViewer(ctx, orphanURI, false, canVisOnly)
		if err != nil {
			t.Fatal(err)
		}
		if dVisOnly.FirstSeen != nil || dVisOnly.Name != "c_link_orphan" || dVisOnly.Note != "" {
			t.Fatalf("vis-only IdentityForViewer leaked note-only orphan linked to hidden channel: %+v", dVisOnly)
		}
		pVisOnly, err := s.IdentityAccountProfilesForViewer(ctx, []string{orphanURI}, false, canVisOnly)
		if err != nil {
			t.Fatal(err)
		}
		if len(pVisOnly) != 1 || pVisOnly[0].Name != "c_link_orphan" {
			t.Fatalf("vis-only IdentityAccountProfilesForViewer leaked note-only orphan: %+v", pVisOnly)
		}

		canBoth := func(id string) bool { return id == string(chVis.ID) || id == string(chHid.ID) }
		dBoth, err := s.IdentityForViewer(ctx, orphanURI, false, canBoth)
		if err != nil {
			t.Fatal(err)
		}
		if dBoth.FirstSeen == nil || dBoth.Name != "Linked Ghost" {
			t.Fatalf("both-channel IdentityForViewer = %+v, want FirstSeen!=nil Name=%q", dBoth, "Linked Ghost")
		}
		pBoth, err := s.IdentityAccountProfilesForViewer(ctx, []string{orphanURI}, false, canBoth)
		if err != nil {
			t.Fatal(err)
		}
		if len(pBoth) != 1 || pBoth[0].Name != "Linked Ghost" {
			t.Fatalf("both-channel IdentityAccountProfilesForViewer = %+v, want Name=%q", pBoth, "Linked Ghost")
		}

		visChs := []base.ChannelID{chVis.ID}
		dirVisOnly, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  visChs,
			OrphanChannelIDs: visChs,
			Keyword:          "c_link_orphan",
			CollapsePersons:  true,
			MatchNote:        false,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(dirVisOnly) != 0 {
			t.Fatalf("vis-only SearchDirectory leaked note-only orphan via directory snapshot: %+v", dirVisOnly)
		}
	})
}
