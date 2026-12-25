package entity

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestGetAndUpdateNoteDeterministicIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channel, err := store.EnsureChannel(ctx, "test", "instance-identity")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: channel.ID, ID: "org/alice", Name: "Alice"}); err != nil {
			t.Fatal(err)
		}

		service := New(store)
		canonicalURI := uri.FormatIdentityURI(string(channel.ID), model.IdentityKindContact, "org/alice")
		lowerEncodedURI := strings.ReplaceAll(canonicalURI, "%2F", "%2f")

		got, err := service.Get(ctx, lowerEncodedURI)
		if err != nil {
			t.Fatal(err)
		}
		if got.IdentityURI != canonicalURI || got.Name != "Alice" {
			t.Fatalf("Get(%q) = %+v, want uri=%q name=Alice", lowerEncodedURI, got, canonicalURI)
		}

		updated, err := service.UpdateNote(ctx, lowerEncodedURI, "Core stakeholder")
		if err != nil {
			t.Fatal(err)
		}
		if updated.IdentityURI != canonicalURI || updated.Note != "Core stakeholder" || updated.NoteSource != model.IdentityNoteSourceHuman {
			t.Fatalf("UpdateNote = %+v", updated)
		}

		if _, err := service.Get(ctx, "not-a-uri"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid uri err = %v, want ErrInvalidArgument", err)
		}
	})
}

func TestSearchDirectoryPrincipalAccessAndCoverage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		localCh, err := store.EnsureChannel(ctx, "discord", "local-ch")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: localCh.ID, ID: "alice", DisplayName: "Alice"}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(localCh.ID), model.IdentityKindContact, "alice")
		service := New(store)
		if _, err := service.UpdateNote(ctx, aliceURI, "VIP secret note"); err != nil {
			t.Fatal(err)
		}

		if _, err := service.SearchDirectory(ctx, nil, model.DirectoryQuery{}, model.Page{}); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("nil principal err = %v, want ErrUnauthenticated", err)
		}
		linkPrincipal := &auth.Principal{Kind: auth.InstanceLink, Subject: "link_1"}
		if _, err := service.SearchDirectory(ctx, linkPrincipal, model.DirectoryQuery{}, model.Page{}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("instance link err = %v, want ErrPermissionDenied", err)
		}

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminRes, err := service.SearchDirectory(ctx, admin, model.DirectoryQuery{Keyword: "VIP secret"}, model.Page{})
		if err != nil || len(adminRes.Items) != 1 || adminRes.Items[0].NotePreview != "VIP secret note" {
			t.Fatalf("admin search = %+v err=%v", adminRes, err)
		}

		reader := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_1",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(localCh.ID), ReadOnly: true}},
		})
		nonAdminNoteRes, err := service.SearchDirectory(ctx, reader, model.DirectoryQuery{Keyword: "VIP secret"}, model.Page{})
		if err != nil || len(nonAdminNoteRes.Items) != 0 {
			t.Fatalf("non-admin matched note: %+v err=%v", nonAdminNoteRes, err)
		}
		nonAdminRes, err := service.SearchDirectory(ctx, reader, model.DirectoryQuery{}, model.Page{})
		if err != nil || len(nonAdminRes.Items) != 1 || nonAdminRes.Items[0].NotePreview != "" {
			t.Fatalf("non-admin search = %+v err=%v", nonAdminRes, err)
		}
	})
}

func TestGetRichDetailEmptyLiveNameFallsBackToPersistedLastName(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "empty-live-name")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "c_named", DisplayName: "Old Name", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_named", Name: "Old Group"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "c_named", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_named"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "c_never_named", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_never_named"}, nil); err != nil {
			t.Fatal(err)
		}

		svc := New(store)
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		contactURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c_named")
		groupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "g_named")
		neverContactURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c_never_named")
		neverGroupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "g_never_named")

		gotContact, err := svc.GetRichDetail(ctx, admin, contactURI, model.IdentityAnnotateScopeAccount)
		if err != nil {
			t.Fatal(err)
		}
		if gotContact.Details.Orphaned || gotContact.Details.Name != "Old Name" {
			t.Fatalf("contact GetRichDetail = {name:%q orphaned:%v}, want {Old Name false}", gotContact.Details.Name, gotContact.Details.Orphaned)
		}
		if len(gotContact.Accounts) != 1 || gotContact.Accounts[0].Name != "Old Name" {
			t.Fatalf("contact Accounts = %+v, want Name=%q", gotContact.Accounts, "Old Name")
		}

		gotGroup, err := svc.GetRichDetail(ctx, admin, groupURI, model.IdentityAnnotateScopeAccount)
		if err != nil {
			t.Fatal(err)
		}
		if gotGroup.Details.Orphaned || gotGroup.Details.Name != "Old Group" {
			t.Fatalf("group GetRichDetail = {name:%q orphaned:%v}, want {Old Group false}", gotGroup.Details.Name, gotGroup.Details.Orphaned)
		}
		if len(gotGroup.Accounts) != 1 || gotGroup.Accounts[0].Name != "Old Group" {
			t.Fatalf("group Accounts = %+v, want Name=%q", gotGroup.Accounts, "Old Group")
		}

		gotNeverContact, err := svc.GetRichDetail(ctx, admin, neverContactURI, model.IdentityAnnotateScopeAccount)
		if err != nil {
			t.Fatal(err)
		}
		if gotNeverContact.Details.Orphaned || gotNeverContact.Details.Name != "c_never_named" {
			t.Fatalf("never-named contact GetRichDetail = {name:%q orphaned:%v}, want {c_never_named false}", gotNeverContact.Details.Name, gotNeverContact.Details.Orphaned)
		}

		gotNeverGroup, err := svc.GetRichDetail(ctx, admin, neverGroupURI, model.IdentityAnnotateScopeAccount)
		if err != nil {
			t.Fatal(err)
		}
		if gotNeverGroup.Details.Orphaned || gotNeverGroup.Details.Name != "g_never_named" {
			t.Fatalf("never-named group GetRichDetail = {name:%q orphaned:%v}, want {g_never_named false}", gotNeverGroup.Details.Name, gotNeverGroup.Details.Orphaned)
		}

		overrideRemark := "Explicit Override"
		if _, err := svc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:             []string{contactURI},
			ProfileOverrides: &model.ProfileOverridesPatch{Remark: &overrideRemark},
		}); err != nil {
			t.Fatal(err)
		}
		gotOverridden, err := svc.GetRichDetail(ctx, admin, contactURI, model.IdentityAnnotateScopeAccount)
		if err != nil {
			t.Fatal(err)
		}
		if gotOverridden.Details.Name != overrideRemark || len(gotOverridden.Accounts) != 1 || gotOverridden.Accounts[0].Name != overrideRemark {
			t.Fatalf("overridden contact GetRichDetail = {name:%q accounts:%+v}, want %q", gotOverridden.Details.Name, gotOverridden.Accounts, overrideRemark)
		}
	})
}
