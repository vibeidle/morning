package db_test

import (
	"io"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSyncEpochMonotonicAndRemoteStaleGuardR5(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		local, err := store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		localCh, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "acc-local", DisplayName: "Local DC"})
		if err != nil {
			t.Fatal(err)
		}
		applyLocal := func(seq int64, contactName string) {
			t.Helper()
			sent := false
			err := store.ApplySyncStream(ctx, localCh.ID, db.SyncCommit{
				Full:   true,
				Seq:    seq,
				Scopes: []string{"contacts", "groups", "members"},
				Count:  1,
			}, func() (db.SyncChange, error) {
				if sent {
					return db.SyncChange{}, io.EOF
				}
				sent = true
				return db.SyncChange{
					Kind:    "contacts",
					ID:      "u1",
					Contact: model.Contact{ChannelID: localCh.ID, ID: "u1", Name: contactName, DisplayName: contactName, SortName: "u1"},
				}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}

		applyLocal(10, "Alice v1")
		st1, err := store.SyncState(ctx, localCh.ID)
		if err != nil {
			t.Fatal(err)
		}
		if st1.OwnerMorningID != local.ID || st1.SyncEpoch != 1 || st1.LastAppliedSeq != 10 {
			t.Fatalf("first local sync state = %+v, want owner=%s epoch=1 seq=10", st1, local.ID)
		}

		applyLocal(2, "Alice v2")
		st2, err := store.SyncState(ctx, localCh.ID)
		if err != nil {
			t.Fatal(err)
		}
		if st2.OwnerMorningID != local.ID || st2.SyncEpoch != 2 || st2.LastAppliedSeq != 2 {
			t.Fatalf("second local sync state = %+v, want owner=%s epoch=2 seq=2", st2, local.ID)
		}

		ownerA := base.NewMorningID()
		ownerB := base.NewMorningID()
		remoteChID := base.ChannelID("ch_r5tst2")
		if _, err := store.SaveRemoteChannelsV2(ctx, ownerA, []model.RemoteChannel{{
			Channel:     model.Channel{ID: remoteChID, MorningID: ownerA, ChannelType: "discord", AccountID: "dc-a", Name: "dc-a"},
			MorningName: "owner-A",
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, remoteChID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}

		applyRemote := func(owner base.MorningID, epoch, seq int64, name string) error {
			sent := false
			return store.ApplySyncStream(ctx, remoteChID, db.SyncCommit{
				Full:           true,
				Seq:            seq,
				Scopes:         []string{"contacts", "groups", "members"},
				Count:          1,
				Remote:         true,
				OwnerMorningID: owner,
				SyncEpoch:      epoch,
			}, func() (db.SyncChange, error) {
				if sent {
					return db.SyncChange{}, io.EOF
				}
				sent = true
				return db.SyncChange{
					Kind:    "contacts",
					ID:      "c1",
					Contact: model.Contact{ChannelID: remoteChID, ID: "c1", Name: name, DisplayName: name, SortName: "c1"},
				}, nil
			})
		}

		if err := applyRemote(ownerA, 3, 50, "Fresh A"); err != nil {
			t.Fatalf("initial remote sync failed: %v", err)
		}
		if err := applyRemote(ownerA, 2, 999, "Stale Epoch A"); !errors.Is(err, model.ErrDirectoryStaleSnapshot) {
			t.Fatalf("stale epoch err = %v, want ErrDirectoryStaleSnapshot", err)
		}
		if err := applyRemote(ownerA, 3, 49, "Stale Seq A"); !errors.Is(err, model.ErrDirectoryStaleSnapshot) {
			t.Fatalf("stale seq err = %v, want ErrDirectoryStaleSnapshot", err)
		}
		gotContact, err := store.Contact(ctx, string(remoteChID), "c1")
		if err != nil || gotContact.Name != "Fresh A" {
			t.Fatalf("stale snapshot overwrote contact: %+v err=%v", gotContact, err)
		}
		if err := applyRemote(ownerA, 3, 51, "Newer Seq A"); err != nil {
			t.Fatalf("newer seq failed: %v", err)
		}
		if err := applyRemote(ownerB, 1, 1, "Unconfirmed B"); !errors.Is(err, model.ErrDirectorySyncAborted) {
			t.Fatalf("unconfirmed owner sync err = %v, want ErrDirectorySyncAborted", err)
		}
		if _, err := store.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{{
			Channel:     model.Channel{ID: remoteChID, MorningID: ownerB, ChannelType: "discord", AccountID: "acc-r", Name: "Remote DC"},
			MorningName: "Peer-B",
		}}, nil); err != nil {
			t.Fatal(err)
		}
		claims, err := store.ListOwnershipClaims(ctx, model.ClaimStatusPending)
		if err != nil || len(claims) != 1 {
			t.Fatalf("expected 1 pending takeover claim, got %+v err=%v", claims, err)
		}
		if _, err := store.ResolveOwnershipClaim(ctx, claims[0].ID, model.ClaimActionTakeOver, claims[0].Revision); err != nil {
			t.Fatal(err)
		}
		if err := applyRemote(ownerB, 1, 1, "Takeover B"); err != nil {
			t.Fatalf("new owner takeover failed: %v", err)
		}
		stRemote, err := store.SyncState(ctx, remoteChID)
		if err != nil {
			t.Fatal(err)
		}
		if stRemote.OwnerMorningID != ownerB || stRemote.SyncEpoch != 1 || stRemote.LastAppliedSeq != 1 {
			t.Fatalf("post-takeover sync state = %+v", stRemote)
		}
	})
}

func TestExportChannelDirectoryStrictlyL1AndPurgeDisabledCache(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		local, err := store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		localCh, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "acc-exp", DisplayName: "Export DC"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: localCh.ID, ID: "u1", Name: "Alice", DisplayName: "Alice", SortName: "alice"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: localCh.ID, ID: "g1", Name: "Team", DisplayName: "Team", SortName: "team"}, []model.GroupMember{
			{ChannelID: localCh.ID, GroupID: "g1", ContactID: "u1", Name: "Alice", NickName: "Ali"},
		}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(localCh.ID), model.IdentityKindContact, "u1")
		if _, err := store.UpsertIdentityNote(ctx, aliceURI, "TOP-SECRET-L2-NOTE", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		var records []model.DirectoryExportRecord
		hdr, err := store.ExportChannelDirectory(ctx, localCh.ID, func(rec model.DirectoryExportRecord) error {
			records = append(records, rec)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !hdr.HasBaseline || hdr.OwnerMorningID != local.ID || hdr.SyncEpoch < 1 || hdr.Seq < 1 {
			t.Fatalf("export header = %+v", hdr)
		}
		if len(records) != 3 {
			t.Fatalf("exported %d records, want 3 (1 contact + 1 group + 1 member)", len(records))
		}
		counts, err := store.ChannelDirectoryCounts(ctx, localCh.ID)
		if err != nil || counts.Contacts != 1 || counts.Groups != 1 || counts.Members != 1 {
			t.Fatalf("counts = %+v err=%v", counts, err)
		}

		if err := store.PurgeDisabledRemoteChannelDirectory(ctx, localCh.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("purge local channel err = %v, want ErrConflict", err)
		}

		peerID := base.NewMorningID()
		remoteChID := base.ChannelID("ch_prg123")
		if _, err := store.SaveRemoteChannelsV2(ctx, peerID, []model.RemoteChannel{{
			Channel:     model.Channel{ID: remoteChID, MorningID: peerID, ChannelType: "discord", AccountID: "dc-p", Name: "dc-p"},
			MorningName: "peer-P",
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, remoteChID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: remoteChID, ID: "rc1", Name: "Remote Bob", DisplayName: "Remote Bob", SortName: "rb"}); err != nil {
			t.Fatal(err)
		}
		bobURI := uri.FormatIdentityURI(string(remoteChID), model.IdentityKindContact, "rc1")
		if _, err := store.UpsertIdentityNote(ctx, bobURI, "Important remote note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := store.PurgeDisabledRemoteChannelDirectory(ctx, remoteChID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("purge enabled remote channel err = %v, want ErrConflict", err)
		}

		if err := store.SetChannelEnablement(ctx, remoteChID, model.ChannelEnablementDisabled); err != nil {
			t.Fatal(err)
		}
		if err := store.PurgeDisabledRemoteChannelDirectory(ctx, remoteChID); err != nil {
			t.Fatalf("purge disabled remote channel failed: %v", err)
		}
		counts, err = store.ChannelDirectoryCounts(ctx, remoteChID)
		if err != nil || counts.Contacts != 0 || counts.Groups != 0 || counts.Members != 0 {
			t.Fatalf("post-purge counts = %+v err=%v", counts, err)
		}
		tomb, err := store.ChannelTombstone(ctx, remoteChID)
		if err != nil || tomb.ArchiveReason != model.ArchiveReasonChannelDisabled {
			t.Fatalf("tombstone = %+v err=%v", tomb, err)
		}
		bob, err := store.Identity(ctx, bobURI)
		if err != nil || !bob.Orphaned || bob.Note != "Important remote note" {
			t.Fatalf("archived identity after purge = %+v err=%v", bob, err)
		}
	})
}
