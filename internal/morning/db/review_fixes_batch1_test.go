package db_test

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestReviewM1RemovalRevisionCoversValuableL2AndTxCheck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if _, err := s.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		peerID := base.NewMorningID()
		if err := s.SaveRemote(ctx, model.Morning{ID: peerID, Name: "Peer-M1", DirectLink: true, Enabled: true, URL: "http://peer-m1.local"}, true); err != nil {
			t.Fatal(err)
		}
		chID := base.NewChannelID()
		if _, err := s.SaveRemoteChannelsV2(ctx, peerID, []model.RemoteChannel{{
			Channel: model.Channel{
				ID:          chID,
				MorningID:   peerID,
				ChannelType: "fixture",
				AccountID:   "acct-m1",
				Name:        "peer-ch",
			},
			MorningName: "Peer-M1",
			Online:      true,
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertPeerChannelOffers(ctx, peerID, []model.PeerChannelOffer{{
			PeerDeviceID:      peerID,
			ChannelID:         chID,
			OriginMorningID:   peerID,
			OriginMorningName: "Peer-M1",
			ChannelType:       "fixture",
			Name:              "peer-ch",
			Online:            true,
			Hops:              1,
		}}, true, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "c1", Name: "Alice", DisplayName: "Alice", SortName: "alice"}); err != nil {
			t.Fatal(err)
		}

		prev1, err := s.RemoteRemovalPreview(ctx, peerID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if prev1.ArchivedEntitiesCount != 0 {
			t.Fatalf("prev1 ArchivedEntitiesCount = %d, want 0", prev1.ArchivedEntitiesCount)
		}

		uri := "morning://channels/" + string(chID) + "/contacts/c1"
		note := "important client note"
		if _, err := s.UpsertIdentityNote(ctx, uri, note, model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		prev2, err := s.RemoteRemovalPreview(ctx, peerID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if prev2.ArchivedEntitiesCount != 1 {
			t.Fatalf("prev2 ArchivedEntitiesCount = %d, want 1", prev2.ArchivedEntitiesCount)
		}
		if prev2.Revision == prev1.Revision {
			t.Fatalf("expected revision to change after adding L2 note, both = %s", prev1.Revision)
		}

		err = s.RemoveRemoteDevice(ctx, peerID, model.RemoteRemovalOptions{
			Mode:     model.RemoveModeDeep,
			Revision: prev1.Revision,
		})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("stale deep removal err = %v, want ErrConflict", err)
		}
		ident, err := s.Identity(ctx, uri)
		if err != nil || ident.Note != note {
			t.Fatalf("note must survive rejected stale deep removal: ident=%+v err=%v", ident, err)
		}

		if err := s.RemoveRemoteDevice(ctx, peerID, model.RemoteRemovalOptions{
			Mode:     model.RemoveModeDeep,
			Revision: prev2.Revision,
		}); err != nil {
			t.Fatalf("fresh deep removal failed: %v", err)
		}
		var remaining int64
		if err := h.Read().WithContext(ctx).Model(&model.Identity{}).Where("identity_uri = ?", uri).Count(&remaining).Error; err != nil || remaining != 0 {
			t.Fatalf("expected identity purged after fresh deep removal, remaining=%d err=%v", remaining, err)
		}
	})
}

func TestReviewM6TakeoverHubDoesNotFabricateNewOwnerBaseline(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := s.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ownerA := base.NewMorningID()
		ownerB := base.NewMorningID()
		if err := s.SaveRemote(ctx, model.Morning{ID: ownerA, Name: "Owner-A", DirectLink: true, Enabled: true, URL: "http://owner-a.local"}, true); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveRemote(ctx, model.Morning{ID: ownerB, Name: "Owner-B", DirectLink: true, Enabled: true, URL: "http://owner-b.local"}, true); err != nil {
			t.Fatal(err)
		}

		chID := base.NewChannelID()
		if _, err := s.SaveRemoteChannelsV2(ctx, ownerA, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chID, MorningID: ownerA, ChannelType: "fixture", AccountID: "acct", SelfID: "self-1", Name: "work"},
			MorningName: "Owner-A",
			Online:      true,
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		prepA, err := s.PrepareSync(ctx, chID, []string{"contacts", "groups", "members"}, func(add func(db.SyncChange) error) (int64, error) {
			if err := add(db.SyncChange{
				Kind:    "contacts",
				ID:      "alice",
				Contact: model.Contact{ChannelID: chID, ID: "alice", Name: "Alice-From-A", DisplayName: "Alice-From-A", SortName: "alice"},
			}); err != nil {
				return 0, err
			}
			return 5, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		prepA.SetRemoteOrigin(ownerA, 2)
		if err := prepA.Apply(ctx); err != nil {
			prepA.Close()
			t.Fatal(err)
		}
		prepA.Close()

		res, err := s.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chID, MorningID: ownerB, ChannelType: "fixture", AccountID: "acct", SelfID: "self-1", Name: "work"},
			MorningName: "Owner-B",
			Online:      true,
		}}, func(base.ChannelID) bool { return false })
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Claims) != 1 {
			t.Fatalf("expected 1 claim, got %d", len(res.Claims))
		}
		if _, err := s.ResolveOwnershipClaim(ctx, res.Claims[0].ID, model.ClaimActionTakeOver, res.Claims[0].Revision); err != nil {
			t.Fatal(err)
		}

		localContacts, err := s.ContactsByIDs(ctx, chID, []string{"alice"})
		if err != nil || len(localContacts) != 1 || localContacts[0].Name != "Alice-From-A" {
			t.Fatalf("Hub local read should still see old directory before B reconciles: %+v err=%v", localContacts, err)
		}

		var emitted []model.DirectoryExportRecord
		hdr, err := s.ExportChannelDirectory(ctx, chID, func(rec model.DirectoryExportRecord) error {
			emitted = append(emitted, rec)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if hdr.HasBaseline || hdr.OwnerMorningID != "" || hdr.SyncEpoch != 0 || hdr.Seq != 0 || len(emitted) != 0 {
			t.Fatalf("Hub must NOT fabricate B baseline from A's directory: hdr=%+v emitted=%d", hdr, len(emitted))
		}

		prepB, err := s.PrepareSync(ctx, chID, []string{"contacts", "groups", "members"}, func(add func(db.SyncChange) error) (int64, error) {
			if err := add(db.SyncChange{
				Kind:    "contacts",
				ID:      "bob",
				Contact: model.Contact{ChannelID: chID, ID: "bob", Name: "Bob-From-B", DisplayName: "Bob-From-B", SortName: "bob"},
			}); err != nil {
				return 0, err
			}
			return 9, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		prepB.SetRemoteOrigin(ownerB, 3)
		if err := prepB.Apply(ctx); err != nil {
			prepB.Close()
			t.Fatal(err)
		}
		prepB.Close()

		emitted = nil
		hdr2, err := s.ExportChannelDirectory(ctx, chID, func(rec model.DirectoryExportRecord) error {
			emitted = append(emitted, rec)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !hdr2.HasBaseline || hdr2.OwnerMorningID != ownerB || hdr2.SyncEpoch != 3 || hdr2.Seq != 9 || len(emitted) != 1 {
			t.Fatalf("expected B baseline exported after B reconciliation: hdr=%+v emitted=%d", hdr2, len(emitted))
		}
	})
}

func TestReviewM11KeepRememberedAndCandidateChangeBumpsRevision(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := s.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ownerA := base.NewMorningID()
		ownerB := base.NewMorningID()
		chID := base.NewChannelID()
		if _, err := s.SaveRemoteChannelsV2(ctx, ownerA, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chID, MorningID: ownerA, ChannelType: "fixture", AccountID: "acct", SelfID: "self-1", Name: "orig"},
			MorningName: "Owner-A",
			Online:      true,
		}}, nil); err != nil {
			t.Fatal(err)
		}

		candidate := model.RemoteChannel{
			Channel:     model.Channel{ID: chID, MorningID: ownerB, ChannelType: "fixture", AccountID: "acct", SelfID: "self-1", Name: "cand-v1", DisplayName: "Cand V1"},
			MorningName: "Owner-B",
			Online:      true,
		}
		res1, err := s.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{candidate}, func(base.ChannelID) bool { return true })
		if err != nil || len(res1.Claims) != 1 || res1.Claims[0].Revision != 1 {
			t.Fatalf("initial claim: res=%+v err=%v", res1, err)
		}
		claimID := res1.Claims[0].ID

		resHB, err := s.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{candidate}, func(base.ChannelID) bool { return true })
		if err != nil || len(resHB.Claims) != 1 || resHB.Claims[0].Revision != 1 {
			t.Fatalf("pure heartbeat must not bump revision: res=%+v err=%v", resHB, err)
		}

		candidate.Channel.DisplayName = "Cand V2 Renamed"
		resRenamed, err := s.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{candidate}, func(base.ChannelID) bool { return true })
		if err != nil || len(resRenamed.Claims) != 1 || resRenamed.Claims[0].Revision != 2 {
			t.Fatalf("candidate rename must bump revision to 2: res=%+v err=%v", resRenamed, err)
		}

		if _, err := s.ResolveOwnershipClaim(ctx, claimID, model.ClaimActionKeep, 1); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("resolving with stale revision 1 must fail with ErrConflict, got %v", err)
		}
		if _, err := s.ResolveOwnershipClaim(ctx, claimID, model.ClaimActionKeep, 2); err != nil {
			t.Fatalf("resolving keep with revision 2 failed: %v", err)
		}

		resRepeat, err := s.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{candidate}, func(base.ChannelID) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		if resRepeat.Statuses[chID] != model.LinkChannelStatusRefused {
			t.Fatalf("repeated identical candidate after keep must be refused, got %q", resRepeat.Statuses[chID])
		}
		pending, err := s.ListOwnershipClaims(ctx, model.ClaimStatusPending)
		if err != nil || len(pending) != 0 {
			t.Fatalf("keep decision must not reopen pending claim on identical repeat: pending=%d err=%v", len(pending), err)
		}

		candidate.Channel.DisplayName = "Cand V3 Changed"
		resChanged, err := s.SaveRemoteChannelsV2(ctx, ownerB, []model.RemoteChannel{candidate}, func(base.ChannelID) bool { return true })
		if err != nil || resChanged.Statuses[chID] != model.LinkChannelStatusPending {
			t.Fatalf("materially changed candidate after keep should open a new pending claim: res=%+v err=%v", resChanged, err)
		}
		pending2, err := s.ListOwnershipClaims(ctx, model.ClaimStatusPending)
		if err != nil || len(pending2) != 1 {
			t.Fatalf("expected 1 new pending claim after material change, got %d (%v)", len(pending2), err)
		}
	})
}

func TestReviewM15ReenableClearsStaleTombstoneForSourceMissing(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := s.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		peerID := base.NewMorningID()
		if err := s.SaveRemote(ctx, model.Morning{ID: peerID, Name: "Peer-M15", DirectLink: true, Enabled: true, URL: "http://peer-m15.local"}, true); err != nil {
			t.Fatal(err)
		}
		chID := base.NewChannelID()
		savePeerChannel := func() {
			t.Helper()
			if _, err := s.SaveRemoteChannelsV2(ctx, peerID, []model.RemoteChannel{{
				Channel:     model.Channel{ID: chID, MorningID: peerID, ChannelType: "fixture", AccountID: "acct", Name: "team"},
				MorningName: "Peer-M15",
				Online:      true,
			}}, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
		}
		syncBaseline := func(epoch, seq int64, includeBob bool) {
			t.Helper()
			prep, err := s.PrepareSync(ctx, chID, []string{"contacts", "groups", "members"}, func(add func(db.SyncChange) error) (int64, error) {
				if includeBob {
					if err := add(db.SyncChange{
						Kind:    "contacts",
						ID:      "bob",
						Contact: model.Contact{ChannelID: chID, ID: "bob", Name: "Bob", DisplayName: "Bob", SortName: "bob"},
					}); err != nil {
						return 0, err
					}
				}
				return seq, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			prep.SetRemoteOrigin(peerID, epoch)
			if err := prep.Apply(ctx); err != nil {
				prep.Close()
				t.Fatal(err)
			}
			prep.Close()
		}

		savePeerChannel()
		syncBaseline(1, 1, true)
		bobURI := "morning://channels/" + string(chID) + "/contacts/bob"
		note := "bob local note"
		if _, err := s.UpsertIdentityNote(ctx, bobURI, note, model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		if err := s.RemoveRemoteDevice(ctx, peerID, model.RemoteRemovalOptions{Mode: model.RemoveModeStandard}); err != nil {
			t.Fatal(err)
		}
		tomb, err := s.ChannelTombstone(ctx, chID)
		if err != nil || tomb.ArchiveReason != model.ArchiveReasonChannelRemoved {
			t.Fatalf("expected channel_removed tombstone, got %+v err=%v", tomb, err)
		}

		if err := s.SaveRemote(ctx, model.Morning{ID: peerID, Name: "Peer-M15", DirectLink: true, Enabled: true, URL: "http://peer-m15.local"}, true); err != nil {
			t.Fatal(err)
		}
		savePeerChannel()
		syncBaseline(2, 1, true)

		if _, err := s.ChannelTombstone(ctx, chID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected stale tombstone cleared after recovery baseline, err=%v", err)
		}

		syncBaseline(2, 2, false)
		entries, err := s.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{chID},
			OrphanChannelIDs: []base.ChannelID{chID},
			Archived:         true,
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].IdentityURI != bobURI {
			t.Fatalf("expected archived Bob, got %+v", entries)
		}
		if entries[0].ArchiveReason != model.ArchiveReasonSourceMissing {
			t.Fatalf("archiveReason = %q, want %q", entries[0].ArchiveReason, model.ArchiveReasonSourceMissing)
		}
		if entries[0].NotePreview != note {
			t.Fatalf("expected Bob note preserved, got %q", entries[0].NotePreview)
		}
	})
}
