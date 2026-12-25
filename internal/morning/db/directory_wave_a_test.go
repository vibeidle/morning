package db_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestDirectoryWaveAPinyinCollapseSortAndCursors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chDC, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "dc-wa", DisplayName: "Discord"})
		if err != nil {
			t.Fatal(err)
		}
		chFS, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "fs-wa", DisplayName: "Feishu"})
		if err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chDC.ID,
			ID:        "lin-dc",
			Name:      "林疏影",
			Remark:    "Evelyn Lin",
			Phones:    sqltype.StringList{"13800138000"},
			Labels:    sqltype.StringList{" 客户 ", "VIP", "客户"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chFS.ID,
			ID:        "lin-fs",
			Name:      "林疏影",
			Phones:    sqltype.StringList{"13800138000"},
			Labels:    sqltype.StringList{"战略合作"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chDC.ID, ID: "grp-a", Name: "增长讨论群"}, []model.GroupMember{
			{ChannelID: chDC.ID, GroupID: "grp-a", ContactID: "stranger-1", NickName: "Alpha 别名"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chDC.ID, ID: "grp-b", Name: "研发讨论群"}, []model.GroupMember{
			{ChannelID: chDC.ID, GroupID: "grp-b", ContactID: "stranger-1", NickName: "Beta 别名"},
		}); err != nil {
			t.Fatal(err)
		}

		linDC := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "lin-dc")
		linFS := uri.FormatIdentityURI(string(chFS.ID), model.IdentityKindContact, "lin-fs")
		strangerURI := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "stranger-1")

		detail, err := store.Identity(ctx, linDC)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(detail.Labels, []string{"VIP", "客户"}) {
			t.Fatalf("expected cleaned channel labels [VIP 客户], got %v", detail.Labels)
		}

		for _, kw := range []string{"Alpha", "Beta"} {
			rows, err := store.SearchDirectory(ctx, model.DirectoryFilter{
				LocalChannelIDs:  []base.ChannelID{chDC.ID, chFS.ID},
				OrphanChannelIDs: []base.ChannelID{chDC.ID, chFS.ID},
				Keyword:          kw,
				MatchNote:        true,
			}, model.Page{Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].IdentityURI != strangerURI || rows[0].Name != "Alpha 别名" {
				t.Fatalf("kw=%q: expected 1 row for stranger-1 with rep name Alpha 别名, got %+v", kw, rows)
			}
		}

		if err := store.SaveGroup(ctx, model.Group{ChannelID: chDC.ID, ID: "grp-a", Name: "增长讨论群"}, nil); err != nil {
			t.Fatal(err)
		}
		rows, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{chDC.ID},
			OrphanChannelIDs: []base.ChannelID{chDC.ID},
			Keyword:          "Beta",
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Name != "Beta 别名" {
			t.Fatalf("after removing grp-a member, expected rep name Beta 别名, got %+v", rows)
		}

		sugs, err := store.SuggestPersonMergesFiltered(ctx, "", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(sugs) != 1 || sugs[0].Reason != model.PersonSuggestionReasonPhone {
			t.Fatalf("expected 1 phone merge suggestion, got %+v", sugs)
		}
		if _, err := store.DismissPersonPair(ctx, linDC, linFS, "different people", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		sugs, err = store.SuggestPersonMergesFiltered(ctx, "", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(sugs) != 0 {
			t.Fatalf("expected 0 suggestions after dismiss, got %+v", sugs)
		}
		if err := store.UndoDismissPersonPair(ctx, linFS, linDC); err != nil {
			t.Fatal(err)
		}
		sugs, err = store.SuggestPersonMergesFiltered(ctx, linDC, 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(sugs) != 1 {
			t.Fatalf("expected 1 suggestion after undo dismiss, got %+v", sugs)
		}

		person, _, err := store.LinkPersonAccounts(ctx, []string{linDC, linFS}, "林疏影 (主档)")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DismissPersonPair(ctx, linDC, linFS, "bad", model.IdentityNoteSourceHuman); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("expected ErrConflict when dismissing linked pair, got %v", err)
		}

		collapsed, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{chDC.ID, chFS.ID},
			OrphanChannelIDs: []base.ChannelID{chDC.ID, chFS.ID},
			Keyword:          "lsy",
			Labels:           []string{"VIP", "战略合作"},
			CollapsePersons:  true,
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(collapsed) != 1 || collapsed[0].PersonID != person.ID || collapsed[0].AccountCount != 2 {
			t.Fatalf("expected 1 collapsed person matching lsy + cross-account labels, got %+v", collapsed)
		}
		if collapsed[0].MatchKind != "initials" {
			t.Fatalf("expected initials match kind, got %+v", collapsed[0])
		}

		badPatch := &model.ProfileOverridesPatch{Company: new("Acme")}
		if _, err := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs:             []string{linDC},
			Scope:            "all",
			ProfileOverrides: badPatch,
			Source:           model.IdentityNoteSourceHuman,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected 400 for profileOverrides on scope=all multi-account Person, got %v", err)
		}

		pinned := true
		res, err := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs:         []string{linDC},
			Scope:        "all",
			AddLabels:    []string{"核心"},
			RemoveLabels: []string{"VIP", "战略合作"},
			Pinned:       &pinned,
			Source:       model.IdentityNoteSourceAI,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.WrittenURIs, []string{linDC}) {
			t.Fatalf("expected writtenURIs to echo primary URI %s, got %v", linDC, res.WrittenURIs)
		}
		dFS, err := store.Identity(ctx, linFS)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(dFS.Labels, "战略合作") {
			t.Fatalf("expected scope=all removal to suppress sibling channel label 战略合作 on linFS, got %v", dFS.Labels)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chDC.ID,
			ID:        "lin-dc",
			Name:      "林疏影",
			Phones:    sqltype.StringList{"13800138000"},
			Labels:    sqltype.StringList{"VIP", "客户"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		dDC, err := store.Identity(ctx, linDC)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(dDC.Labels, "VIP") || !slices.Contains(dDC.Labels, "核心") || !slices.Contains(dDC.Labels, "客户") {
			t.Fatalf("expected VIP suppressed and 核心+客户 present, got %v", dDC.Labels)
		}

		if _, err := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs:      []string{linDC},
			AddLabels: []string{"VIP"},
			Source:    model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		dDC, _ = store.Identity(ctx, linDC)
		if !slices.Contains(dDC.Labels, "VIP") {
			t.Fatalf("expected VIP restored after explicit add, got %v", dDC.Labels)
		}

		negTime := time.Date(1965, 5, 1, 12, 0, 0, 123000, time.UTC)
		posTime := time.Date(2026, 6, 1, 12, 0, 0, 456000, time.UTC)
		if err := store.RecordIdentityActivity(ctx, chDC.ID, []model.IdentityActivity{
			{Kind: model.IdentityKindContact, SourceID: "lin-dc", DirectSessionAt: &negTime},
			{Kind: model.IdentityKindGroup, SourceID: "grp-a", GroupMsgAt: &posTime},
		}); err != nil {
			t.Fatal(err)
		}
		actFilter := model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{chDC.ID, chFS.ID},
			OrphanChannelIDs: []base.ChannelID{chDC.ID, chFS.ID},
			Sort:             model.DirectorySortActivity,
			MatchNote:        true,
		}
		p1, err := store.SearchDirectory(ctx, actFilter, model.Page{Limit: 1})
		if err != nil || len(p1) != 1 || p1[0].SourceID != "grp-a" {
			t.Fatalf("activity page 1 = %+v, err=%v", p1, err)
		}
		c1 := model.CrossDirectoryPositionV2(actFilter, p1[0])
		p2, err := store.SearchDirectory(ctx, actFilter, model.Page{After: c1, Limit: 1})
		if err != nil || len(p2) != 1 || p2[0].SourceID != "lin-dc" {
			t.Fatalf("activity page 2 (negative 1965 ts) = %+v, err=%v", p2, err)
		}
		nameFilter := actFilter
		nameFilter.Sort = model.DirectorySortName
		if _, err := store.SearchDirectory(ctx, nameFilter, model.Page{After: c1, Limit: 1}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for mismatched cursor sort, got %v", err)
		}
	})
}

func TestDirectoryIndexConcurrentRebuildAndPointPatch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "dc-race", DisplayName: "Race"})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 20 {
			if err := store.SaveContact(ctx, model.Contact{
				ChannelID: ch.ID,
				ID:        fmt.Sprintf("u-%02d", i),
				Name:      fmt.Sprintf("用户%02d", i),
				IsContact: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		u0 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u-00")

		var wg sync.WaitGroup
		for r := range 4 {
			wg.Go(func() {
				for range 15 {
					_, _ = store.SearchDirectory(ctx, model.DirectoryFilter{
						LocalChannelIDs:  []base.ChannelID{ch.ID},
						OrphanChannelIDs: []base.ChannelID{ch.ID},
						Keyword:          "yh",
						MatchNote:        r%2 == 0,
					}, model.Page{Limit: 10})
				}
			})
		}
		wg.Go(func() {
			for i := range 10 {
				note := fmt.Sprintf("note-%d", i)
				_, _ = store.UpsertIdentityNote(ctx, u0, note, model.IdentityNoteSourceAI)
			}
		})
		wg.Go(func() {
			for i := range 5 {
				_ = store.SaveContact(ctx, model.Contact{
					ChannelID: ch.ID,
					ID:        "u-01",
					Name:      fmt.Sprintf("新名称%d", i),
					IsContact: true,
				})
			}
		})
		wg.Wait()

		finalNote := "final-verified-note"
		if _, err := store.UpsertIdentityNote(ctx, u0, finalNote, model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		rows, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			Keyword:          "final-verified-note",
			MatchNote:        true,
		}, model.Page{Limit: 5})
		if err != nil || len(rows) != 1 || rows[0].IdentityURI != u0 {
			t.Fatalf("expected u0 with final note after concurrent mutations, got %+v (err=%v)", rows, err)
		}
	})
}

func TestDirectoryWaveARegressions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "m1-6-ch1", DisplayName: "Ch1"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "m1-6-ch2", DisplayName: "Ch2"})
		if err != nil {
			t.Fatal(err)
		}

		onlyURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "only-label-acc")
		if _, err := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs:      []string{onlyURI},
			AddLabels: []string{"VIP"},
			Source:    model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		var idCount int64
		if err := handle.Read().WithContext(ctx).Model(&model.Identity{}).Where("identity_uri = ?", onlyURI).Count(&idCount).Error; err != nil {
			t.Fatal(err)
		}
		if idCount != 0 {
			t.Fatalf("expected zero identities rows for label-only annotate, got %d", idCount)
		}
		dirFilter := model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch1.ID, ch2.ID},
			OrphanChannelIDs: []base.ChannelID{ch1.ID, ch2.ID},
			Keyword:          "only-label-acc",
			MatchNote:        true,
		}
		rows, err := store.SearchDirectory(ctx, dirFilter, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 || rows[0].IdentityURI != onlyURI || !slices.Equal(rows[0].Labels, []string{"VIP"}) {
			t.Fatalf("M5 warm search failed: rows=%+v err=%v", rows, err)
		}
		rows[0].Labels[0] = "mutated-by-caller"
		rowsAgain, err := store.SearchDirectory(ctx, dirFilter, model.Page{Limit: 10})
		if err != nil || len(rowsAgain) != 1 || !slices.Equal(rowsAgain[0].Labels, []string{"VIP"}) {
			t.Fatalf("LRU deep-copy failed: rows=%+v err=%v", rowsAgain, err)
		}
		freshStore := db.New(handle)
		freshRows, err := freshStore.SearchDirectory(ctx, dirFilter, model.Page{Limit: 10})
		if err != nil || len(freshRows) != 1 || freshRows[0].IdentityURI != onlyURI {
			t.Fatalf("M5 cold search failed: rows=%+v err=%v", freshRows, err)
		}
		if _, err := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
			URIs:         []string{onlyURI},
			RemoveLabels: []string{"VIP"},
			Source:       model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		afterRm, err := store.SearchDirectory(ctx, dirFilter, model.Page{Limit: 10})
		if err != nil || len(afterRm) != 0 {
			t.Fatalf("M5 expected 0 rows after removing last manual label, got %+v err=%v", afterRm, err)
		}

		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch1.ID, ID: "dual", Name: "GroupDual"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: ch1.ID,
			ID:        "dual",
			Name:      "ContactDual",
			Labels:    sqltype.StringList{"Cold"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		dualGroupURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindGroup, "dual")
		dualDet, err := store.Identity(ctx, dualGroupURI)
		if err != nil || dualDet.Kind != model.IdentityKindGroup || len(dualDet.Labels) != 0 {
			t.Fatalf("M6 identity mismatch: %+v err=%v", dualDet, err)
		}
		dualRows, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch1.ID},
			OrphanChannelIDs: []base.ChannelID{ch1.ID},
			Keyword:          "dual",
			MatchNote:        true,
		}, model.Page{Limit: 10})
		if err != nil || len(dualRows) != 1 || dualRows[0].Kind != model.IdentityKindGroup || dualRows[0].Name != "GroupDual" || len(dualRows[0].Labels) != 0 {
			t.Fatalf("M6 directory mismatch: %+v err=%v", dualRows, err)
		}
		snap, err := store.LoadLabelStoreSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Channel[ch1.ID][dualGroupURI]) != 0 {
			t.Fatalf("M6 contact labels leaked onto frozen group URI in snapshot: %v", snap.Channel[ch1.ID])
		}
		singleMap, singleURI, err := store.LoadChannelContactLabels(ctx, ch1.ID, "dual")
		if err != nil || singleURI != "" || len(singleMap) != 0 {
			t.Fatalf("M6 LoadChannelContactLabels leaked frozen group: map=%v uri=%q err=%v", singleMap, singleURI, err)
		}

		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "p-a", Name: "PersonA", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "p-b", Name: "PersonB", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		uriA := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "p-a")
		uriB := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "p-b")
		for range 10 {
			if _, _, err := store.LinkPersonAccounts(ctx, []string{uriA, uriB}, "MergedAB"); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			errCh := make(chan error, 2)
			start := make(chan struct{})
			wg.Go(func() {
				<-start
				_, e := store.AnnotateIdentities(ctx, model.IdentityAnnotateInput{
					URIs:         []string{uriA},
					Scope:        "all",
					AddLabels:    []string{"TagA"},
					RemoveLabels: []string{"TagB"},
					Source:       model.IdentityNoteSourceHuman,
				})
				errCh <- e
			})
			wg.Go(func() {
				<-start
				_, e := store.UnlinkPersonAccount(ctx, uriB)
				errCh <- e
			})
			close(start)
			wg.Wait()
			close(errCh)
			for e := range errCh {
				if e != nil && !errors.Is(e, errors.ErrNotFound) {
					t.Fatalf("M2 concurrent annotate(scope=all) vs unlink failed (possible deadlock): %v", e)
				}
			}
			_, _ = store.UnlinkPersonAccount(ctx, uriA)
			_, _ = store.UnlinkPersonAccount(ctx, uriB)
		}

		chRev, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "m6-rev", DisplayName: "Rev"})
		if err != nil {
			t.Fatal(err)
		}
		revURI := uri.FormatIdentityURI(string(chRev.ID), model.IdentityKindContact, "dual-rev")
		if _, err := store.UpsertIdentityNote(ctx, revURI, "freeze-as-contact", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chRev.ID, ID: "dual-rev", Name: "CollidingGroup"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chRev.ID, ID: "alpha", Name: "AlphaGroup"}, []model.GroupMember{
			{ChannelID: chRev.ID, GroupID: "alpha", ContactID: "dual-rev", NickName: "Alpha"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chRev.ID, ID: "team", Name: "TeamGroup"}, []model.GroupMember{
			{ChannelID: chRev.ID, GroupID: "team", ContactID: "dual-rev", NickName: "Gamma"},
		}); err != nil {
			t.Fatal(err)
		}
		nonAdminGammaFilter := model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{chRev.ID},
			OrphanChannelIDs: []base.ChannelID{chRev.ID},
			Keyword:          "Gamma",
			MatchNote:        false,
		}
		r1, err := store.SearchDirectory(ctx, nonAdminGammaFilter, model.Page{Limit: 10})
		if err != nil || len(r1) != 1 || r1[0].IdentityURI != revURI || r1[0].Name != "Alpha" {
			t.Fatalf("M6 reverse-freeze first cold search failed: %+v err=%v", r1, err)
		}
		if _, err := store.UpsertIdentityNote(ctx, revURI, "updated-note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		r2, err := store.SearchDirectory(ctx, nonAdminGammaFilter, model.Page{Limit: 10})
		if err != nil || len(r2) != 1 || r2[0].IdentityURI != revURI || r2[0].Name != "Alpha" {
			t.Fatalf("M6 reverse-freeze warm search after note update failed: %+v err=%v", r2, err)
		}
		r3, err := db.New(handle).SearchDirectory(ctx, nonAdminGammaFilter, model.Page{Limit: 10})
		if err != nil || len(r3) != 1 || r3[0].IdentityURI != revURI || r3[0].Name != "Alpha" {
			t.Fatalf("M6 reverse-freeze fresh store cold search failed: %+v err=%v", r3, err)
		}
	})
}
