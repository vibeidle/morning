package entity_test

import (
	"io"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestUnifiedDirectoryIncludesSyncedRemoteAndTombstones(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		store := db.New(h)
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		svc := entity.New(store)
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}

		ownerA := base.NewMorningID()
		ownerB := base.NewMorningID()
		syncedCh := base.ChannelID("ch_rmsn12")
		unsyncedCh := base.ChannelID("ch_rmvn23")
		removedCh := base.ChannelID("ch_rmrm34")

		if _, err := store.SaveRemoteChannelsV2(ctx, ownerA, []model.RemoteChannel{
			{Channel: model.Channel{ID: syncedCh, MorningID: ownerA, ChannelType: "discord", AccountID: "a1", Name: "Sales A"}, MorningName: "Sales-PC"},
			{Channel: model.Channel{ID: unsyncedCh, MorningID: ownerA, ChannelType: "discord", AccountID: "a2", Name: "Support A"}, MorningName: "Sales-PC"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{
			{Channel: model.Channel{ID: removedCh, MorningID: ownerB, ChannelType: "discord", AccountID: "b1", Name: "Old B"}, MorningName: "Retired-PC"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		for _, id := range []base.ChannelID{syncedCh, unsyncedCh, removedCh} {
			if err := store.SetChannelEnablement(ctx, id, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
		}

		sent := false
		if err := store.ApplySyncStream(ctx, syncedCh, db.SyncCommit{
			Full:           true,
			Seq:            1,
			Scopes:         []string{"contacts", "groups", "members"},
			Count:          1,
			Remote:         true,
			OwnerMorningID: ownerA,
			SyncEpoch:      1,
		}, func() (db.SyncChange, error) {
			if sent {
				return db.SyncChange{}, io.EOF
			}
			sent = true
			return db.SyncChange{
				Kind:    "contacts",
				ID:      "alice",
				Contact: model.Contact{ChannelID: syncedCh, ID: "alice", Name: "Remote Alice", DisplayName: "Remote Alice", SortName: "alice", IsContact: true},
			}, nil
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{ChannelID: removedCh, ID: "bob", Name: "Archived Bob", DisplayName: "Archived Bob", SortName: "bob", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		bobURI := uri.FormatIdentityURI(string(removedCh), model.IdentityKindContact, "bob")
		if _, err := svc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:      []string{bobURI},
			Note:      new("VIP archived note"),
			AddLabels: []string{"VIP"},
			Pinned:    new(true),
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteRemoteChannel(ctx, removedCh); err != nil {
			t.Fatal(err)
		}

		res, err := svc.SearchDirectory(ctx, admin, model.DirectoryQuery{}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Coverage.ExcludedChannels) != 1 || res.Coverage.ExcludedChannels[0].ChannelID != unsyncedCh || res.Coverage.ExcludedChannels[0].Reason != model.DirectoryExcludedReasonRemote {
			t.Fatalf("excluded = %+v, want only unsyncedCh", res.Coverage.ExcludedChannels)
		}
		foundAlice := false
		for _, item := range res.Items {
			if item.ChannelID == syncedCh && item.SourceID == "alice" {
				foundAlice = true
				if !item.Remote || item.OriginMorningID != ownerA || item.OriginMorningName != "Sales-PC" || item.DirectoryStatus != model.DirectorySyncStatusSynced {
					t.Fatalf("remote directory entry metadata = %+v", item)
				}
			}
		}
		if !foundAlice {
			t.Fatalf("synced remote contact missing from unified directory: %+v", res.Items)
		}

		byOwnerA, err := svc.SearchDirectory(ctx, admin, model.DirectoryQuery{MorningID: ownerA}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(byOwnerA.Items) != 1 || byOwnerA.Items[0].ChannelID != syncedCh {
			t.Fatalf("morningID filter = %+v", byOwnerA.Items)
		}

		archived, err := svc.SearchDirectory(ctx, admin, model.DirectoryQuery{Archived: true, ArchiveReason: model.ArchiveReasonChannelRemoved}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(archived.Items) != 1 || archived.Items[0].IdentityURI != bobURI || archived.Items[0].ArchiveReason != model.ArchiveReasonChannelRemoved || archived.Items[0].OriginMorningName != "Retired-PC" {
			t.Fatalf("archived tombstone search = %+v", archived.Items)
		}

		summary, err := svc.DirectorySummary(ctx, admin, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Counts.Archived != 1 {
			t.Fatalf("summary archived count = %d, want 1", summary.Counts.Archived)
		}

		if _, err := svc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:      []string{bobURI},
			Note:      new("Edited after channel removal"),
			AddLabels: []string{"Kept"},
		}); err != nil {
			t.Fatalf("editing tombstoned archived identity failed: %v", err)
		}
		detail, err := svc.GetRichDetail(ctx, admin, bobURI, "account")
		if err != nil {
			t.Fatalf("GetRichDetail on tombstoned archived identity failed: %v", err)
		}
		if !detail.Details.Orphaned || detail.Details.ArchiveReason != model.ArchiveReasonChannelRemoved || !detail.Details.ChannelRemote || detail.Details.OriginMorningName != "Retired-PC" || detail.Details.Note != "Edited after channel removal" {
			t.Fatalf("tombstoned rich detail = %+v", detail.Details)
		}
	})
}
