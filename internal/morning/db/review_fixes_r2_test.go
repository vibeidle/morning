package db_test

import (
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestR2LargeRemoval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}

		seedLargePeer := func(t *testing.T, peerName string, contactCount int, viaSyncStream bool) (base.MorningID, base.ChannelID) {
			t.Helper()
			peerID := base.NewMorningID()
			if err := store.SaveRemote(ctx, model.Morning{ID: peerID, Name: peerName, URL: "http://127.0.0.1:9", Key: "secret-key", Enabled: true, DirectLink: true}, true); err != nil {
				t.Fatal(err)
			}
			chID := base.NewChannelID()
			if _, err := store.SaveRemoteChannelsV2(ctx, peerID, []model.RemoteChannel{{
				Channel:     model.Channel{ID: chID, MorningID: peerID, ChannelType: "fixture", AccountID: peerName, Name: peerName + "-ch"},
				MorningName: peerName,
				Online:      true,
			}}, nil); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if err := store.UpsertPeerChannelOffers(ctx, peerID, []model.PeerChannelOffer{{
				PeerDeviceID: peerID, ChannelID: chID, OriginMorningID: peerID, OriginMorningName: peerName,
				ChannelType: "fixture", Name: peerName + "-ch", Online: true, Hops: 1, FirstSeenAt: now, LastSeenAt: now,
			}}, true, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
			if viaSyncStream {
				idx := 0
				commit := db.SyncCommit{
					Seq:            1,
					PreviousSeq:    0,
					Full:           true,
					Count:          int64(contactCount),
					Scopes:         []string{"contacts"},
					Remote:         true,
					OwnerMorningID: peerID,
					SyncEpoch:      1,
				}
				if err := store.ApplySyncStream(ctx, chID, commit, func() (db.SyncChange, error) {
					if idx >= contactCount {
						return db.SyncChange{}, io.EOF
					}
					id := fmt.Sprintf("u%06d", idx)
					idx++
					return db.SyncChange{
						Kind: "contacts",
						ID:   id,
						Contact: model.Contact{
							ChannelID:   chID,
							ID:          id,
							Name:        "User " + id,
							DisplayName: "User " + id,
							SortName:    id,
							IsContact:   true,
						},
					}, nil
				}); err != nil {
					t.Fatalf("ApplySyncStream(%d): %v", contactCount, err)
				}
			} else {
				idents := make([]model.Identity, 0, contactCount)
				for i := range contactCount {
					id := fmt.Sprintf("u%06d", i)
					idents = append(idents, model.Identity{
						IdentityURI: fmt.Sprintf("morning://channels/%s/contacts/%s", chID, id),
						ChannelID:   chID,
						Kind:        model.IdentityKindContact,
						SourceID:    id,
						LastName:    "User " + id,
						FirstSeen:   now,
						CreatedAt:   now,
						UpdatedAt:   now,
					})
				}
				if err := h.Write().CreateInBatches(idents, 500).Error; err != nil {
					t.Fatal(err)
				}
			}
			var identCount int64
			if err := h.Read().Model(&model.Identity{}).Where("channel_id = ?", chID).Count(&identCount).Error; err != nil {
				t.Fatal(err)
			}
			if identCount != int64(contactCount) {
				t.Fatalf("identities count = %d, want %d", identCount, contactCount)
			}
			return peerID, chID
		}

		totalContacts := 32768
		if raceDetectorEnabled {
			totalContacts = 1200
		}
		peerStd, chStd := seedLargePeer(t, "large-std", totalContacts, true)
		noteURI := fmt.Sprintf("morning://channels/%s/contacts/u000001", chStd)
		labelURI := fmt.Sprintf("morning://channels/%s/contacts/u000002", chStd)
		relA := fmt.Sprintf("morning://channels/%s/contacts/u000003", chStd)
		relB := fmt.Sprintf("morning://channels/%s/contacts/u000004", chStd)
		if _, err := store.UpsertIdentityNote(ctx, noteURI, "keep on standard removal", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := store.AddIdentityLabels(ctx, []string{labelURI}, []string{"vip"}, model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateEntityRelation(ctx, model.EntityRelationCreateInput{
			SourceURI: relA, TargetURI: relB, Category: model.RelationCategoryColleague, CreatedBy: model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}

		prevStd, err := store.RemoteRemovalPreview(ctx, peerStd, nil, nil)
		if err != nil {
			t.Fatalf("RemoteRemovalPreview(32768) failed: %v", err)
		}
		if len(prevStd.ExclusiveChannels) != 1 || prevStd.DirectoryCacheCount != int64(totalContacts) || prevStd.ArchivedEntitiesCount != 4 {
			t.Fatalf("unexpected large preview: excl=%d cache=%d archived=%d", len(prevStd.ExclusiveChannels), prevStd.DirectoryCacheCount, prevStd.ArchivedEntitiesCount)
		}
		if err := store.RemoveRemoteDevice(ctx, peerStd, model.RemoteRemovalOptions{Mode: model.RemoveModeStandard, Revision: prevStd.Revision}); err != nil {
			t.Fatalf("standard RemoveRemoteDevice(32768) failed: %v", err)
		}
		ident, err := store.Identity(ctx, noteURI)
		if err != nil || ident.Note != "keep on standard removal" {
			t.Fatalf("standard removal must retain valued note: ident=%+v err=%v", ident, err)
		}

		peerDeep, chDeep := seedLargePeer(t, "large-deep", totalContacts, false)
		deepNoteURI := fmt.Sprintf("morning://channels/%s/contacts/u000010", chDeep)
		deepRelA := fmt.Sprintf("morning://channels/%s/contacts/u000011", chDeep)
		deepRelB := fmt.Sprintf("morning://channels/%s/contacts/u000012", chDeep)
		if _, err := store.UpsertIdentityNote(ctx, deepNoteURI, "purge on deep removal", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateEntityRelation(ctx, model.EntityRelationCreateInput{
			SourceURI: deepRelA, TargetURI: deepRelB, Category: model.RelationCategoryColleague, CreatedBy: model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		prevDeep, err := store.RemoteRemovalPreview(ctx, peerDeep, nil, nil)
		if err != nil {
			t.Fatalf("deep RemoteRemovalPreview(32768) failed: %v", err)
		}
		if err := store.RemoveRemoteDevice(ctx, peerDeep, model.RemoteRemovalOptions{Mode: model.RemoveModeDeep, Revision: prevDeep.Revision}); err != nil {
			t.Fatalf("deep RemoveRemoteDevice(32768) failed: %v", err)
		}
		var remIdent, remRel int64
		if err := h.Read().Model(&model.Identity{}).Where("channel_id = ?", chDeep).Count(&remIdent).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Read().Model(&model.EntityRelation{}).Where("source_uri = ? OR target_uri = ?", deepRelA, deepRelB).Count(&remRel).Error; err != nil {
			t.Fatal(err)
		}
		if remIdent != 0 || remRel != 0 {
			t.Fatalf("deep removal left L2 rows behind: identities=%d relations=%d", remIdent, remRel)
		}
	})
}

func TestR2DeepConcurrent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}

		setupPeer := func(t *testing.T, name string) (base.MorningID, base.ChannelID, string) {
			t.Helper()
			peerID := base.NewMorningID()
			if err := store.SaveRemote(ctx, model.Morning{ID: peerID, Name: name, URL: "http://127.0.0.1:9", Key: "secret-key", Enabled: true, DirectLink: true}, true); err != nil {
				t.Fatal(err)
			}
			chID := base.NewChannelID()
			if _, err := store.SaveRemoteChannelsV2(ctx, peerID, []model.RemoteChannel{{
				Channel:     model.Channel{ID: chID, MorningID: peerID, ChannelType: "fixture", AccountID: name, Name: name + "-ch"},
				MorningName: name,
				Online:      true,
			}}, nil); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if err := store.UpsertPeerChannelOffers(ctx, peerID, []model.PeerChannelOffer{{
				PeerDeviceID: peerID, ChannelID: chID, OriginMorningID: peerID, OriginMorningName: name,
				ChannelType: "fixture", Name: name + "-ch", Online: true, Hops: 1, FirstSeenAt: now, LastSeenAt: now,
			}}, true, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "c1", Name: "Alice", DisplayName: "Alice", SortName: "alice"}); err != nil {
				t.Fatal(err)
			}
			return peerID, chID, fmt.Sprintf("morning://channels/%s/contacts/c1", chID)
		}

		peerID, chID, noteURI := setupPeer(t, "deep-race")
		prev, err := store.RemoteRemovalPreview(ctx, peerID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if prev.ArchivedEntitiesCount != 0 {
			t.Fatalf("expected 0 valued entities before concurrent note, got %d", prev.ArchivedEntitiesCount)
		}

		paused, release := make(chan struct{}), make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOnce)
		var armed atomic.Bool
		var pauseOnce sync.Once
		hook := "test:r2_deep_concurrent_delete_contacts"
		if err := h.Write().Callback().Delete().Before("gorm:delete").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "contacts" && armed.Load() && armed.CompareAndSwap(true, false) {
				pauseOnce.Do(func() { close(paused) })
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Delete().Remove(hook) })

		armed.Store(true)
		removeErrCh := make(chan error, 1)
		go func() {
			removeErrCh <- store.RemoveRemoteDevice(ctx, peerID, model.RemoteRemovalOptions{Mode: model.RemoveModeDeep, Revision: prev.Revision})
		}()

		select {
		case <-paused:
		case <-time.After(5 * time.Second):
			t.Fatal("deep removal did not reach contacts delete pause point")
		}

		noteErrCh := make(chan error, 1)
		go func() {
			_, uErr := store.UpsertIdentityNote(ctx, noteURI, "concurrent committed note", model.IdentityNoteSourceHuman)
			noteErrCh <- uErr
		}()

		select {
		case uErr := <-noteErrCh:
			releaseOnce()
			t.Fatalf("UpsertIdentityNote returned (%v) while deep removal held channel lock", uErr)
		case <-time.After(150 * time.Millisecond):
		}

		releaseOnce()
		remErr := <-removeErrCh
		noteErr := <-noteErrCh
		if noteErr != nil {
			t.Fatalf("UpsertIdentityNote failed after deep removal: %v", noteErr)
		}
		if remErr != nil && !errors.Is(remErr, errors.ErrConflict) {
			t.Fatalf("unexpected RemoveRemoteDevice error: %v", remErr)
		}

		var remaining int64
		if err := h.Read().Model(&model.Identity{}).Where("channel_id = ? AND note = ?", chID, "concurrent committed note").Count(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		if remaining != 1 {
			t.Fatalf("committed note was silently lost during deep removal: remaining=%d", remaining)
		}

		peer2, ch2, noteURI2 := setupPeer(t, "deep-race-prelock")
		prev2, err := store.RemoteRemovalPreview(ctx, peer2, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpsertIdentityNote(ctx, noteURI2, "pre-removal committed note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := store.RemoveRemoteDevice(ctx, peer2, model.RemoteRemovalOptions{Mode: model.RemoveModeDeep, Revision: prev2.Revision}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("expected 409 conflict when note was committed after preview, got %v", err)
		}
		var rem2 int64
		if err := h.Read().Model(&model.Identity{}).Where("channel_id = ? AND note = ?", ch2, "pre-removal committed note").Count(&rem2).Error; err != nil {
			t.Fatal(err)
		}
		if rem2 != 1 {
			t.Fatalf("pre-removal committed note was lost on 409: remaining=%d", rem2)
		}
	})
}

func TestR2MovedToLocalWatermark(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		local, err := store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}

		ownerA := base.NewMorningID()
		if err := store.SaveRemote(ctx, model.Morning{ID: ownerA, Name: "PeerA", URL: "http://127.0.0.1:9", Key: "secret-key", Enabled: true, DirectLink: true}, true); err != nil {
			t.Fatal(err)
		}
		chID := base.NewChannelID()
		if _, err := store.SaveRemoteChannelsV2(ctx, ownerA, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chID, MorningID: ownerA, ChannelType: "fixture", AccountID: "acct-a", SelfID: "uid_shared", Name: "shared"},
			MorningName: "PeerA",
			Online:      true,
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		emittedAlice := false
		if err := store.ApplySyncStream(ctx, chID, db.SyncCommit{
			Seq: 5, PreviousSeq: 0, Full: true, Count: 1, Scopes: []string{"contacts"},
			Remote: true, OwnerMorningID: ownerA, SyncEpoch: 2,
		}, func() (db.SyncChange, error) {
			if emittedAlice {
				return db.SyncChange{}, io.EOF
			}
			emittedAlice = true
			return db.SyncChange{
				Kind: "contacts", ID: "c1",
				Contact: model.Contact{ChannelID: chID, ID: "c1", Name: "Alice", DisplayName: "Alice", SortName: "alice", IsContact: true},
			}, nil
		}); err != nil {
			t.Fatal(err)
		}

		_, err = store.SaveInfo(ctx, model.Channel{
			RequestedChannelID: chID,
			ChannelType:        "fixture",
			AccountID:          "acct-local",
			SelfID:             "uid_shared",
			DisplayName:        "Moved Local",
			Finger:             "f-local",
		})
		if !errors.Is(err, model.ErrChannelOwnershipClaimPending) {
			t.Fatalf("expected moved_to_local claim pending, got %v", err)
		}
		claims, err := store.ListOwnershipClaims(ctx, model.ClaimStatusPending)
		if err != nil || len(claims) != 1 || claims[0].Kind != model.ClaimKindMovedToLocal {
			t.Fatalf("expected moved_to_local claim, got %+v err=%v", claims, err)
		}
		if _, err := store.ResolveOwnershipClaim(ctx, claims[0].ID, model.ClaimActionTakeOver, claims[0].Revision); err != nil {
			t.Fatal(err)
		}

		chAfterTakeover, err := store.Channel(ctx, string(chID))
		if err != nil || !chAfterTakeover.DirectoryReconcileRequired {
			t.Fatalf("moved_to_local takeover must set DirectoryReconcileRequired=true: ch=%+v err=%v", chAfterTakeover, err)
		}

		alice, err := store.LocalContact(ctx, chID, "c1")
		if err != nil || alice.DisplayName != "Alice" {
			t.Fatalf("old local directory must remain readable before local baseline: alice=%+v err=%v", alice, err)
		}

		var beforeRecords []model.DirectoryExportRecord
		beforeHdr, err := store.ExportChannelDirectory(ctx, chID, func(rec model.DirectoryExportRecord) error {
			beforeRecords = append(beforeRecords, rec)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if beforeHdr.HasBaseline || beforeHdr.SyncEpoch != 0 || beforeHdr.Seq != 0 || len(beforeRecords) != 0 {
			t.Fatalf("moved_to_local fabricated local watermark before local baseline: hdr=%+v records=%d", beforeHdr, len(beforeRecords))
		}

		emittedBob := false
		if err := store.ApplySyncStream(ctx, chID, db.SyncCommit{
			Seq: 1, PreviousSeq: 0, Full: true, Count: 1, Scopes: []string{"contacts"},
		}, func() (db.SyncChange, error) {
			if emittedBob {
				return db.SyncChange{}, io.EOF
			}
			emittedBob = true
			return db.SyncChange{
				Kind: "contacts", ID: "c2",
				Contact: model.Contact{ChannelID: chID, ID: "c2", Name: "Bob", DisplayName: "Bob", SortName: "bob", IsContact: true},
			}, nil
		}); err != nil {
			t.Fatal(err)
		}

		var afterRecords []model.DirectoryExportRecord
		afterHdr, err := store.ExportChannelDirectory(ctx, chID, func(rec model.DirectoryExportRecord) error {
			afterRecords = append(afterRecords, rec)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !afterHdr.HasBaseline || afterHdr.OwnerMorningID != local.ID || afterHdr.SyncEpoch != 1 || afterHdr.Seq != 1 || len(afterRecords) != 1 || afterRecords[0].Contact == nil || afterRecords[0].Contact.ID != "c2" {
			t.Fatalf("expected fresh local baseline export after local sync: hdr=%+v records=%+v", afterHdr, afterRecords)
		}
		chAfterSync, err := store.Channel(ctx, string(chID))
		if err != nil || chAfterSync.DirectoryReconcileRequired {
			t.Fatalf("local full sync must clear DirectoryReconcileRequired: ch=%+v err=%v", chAfterSync, err)
		}
	})
}
