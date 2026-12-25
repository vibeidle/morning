package db_test

import (
	"slices"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRequestedChannelIDRecoveryAndConflicts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		local, err := s.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}

		reqID := base.ChannelID("ch_a3k9m2")
		saved, err := s.SaveInfo(ctx, model.Channel{
			RequestedChannelID: reqID,
			ChannelType:        "discord",
			AccountID:          "dc_orig_1",
			SelfID:             "uid_alice",
			DisplayName:        "Alice",
			Finger:             "f1",
		})
		if err != nil {
			t.Fatalf("SaveInfo requested unoccupied: %v", err)
		}
		if saved.ID != reqID || saved.MorningID != local.ID || saved.AccountID != "dc_orig_1" {
			t.Fatalf("saved = %+v, want ID=%s local", saved, reqID)
		}

		updated, err := s.SaveInfo(ctx, model.Channel{
			RequestedChannelID: reqID,
			ChannelType:        "discord",
			AccountID:          "dc_new_suffix_2",
			SelfID:             "uid_alice",
			DisplayName:        "Alice Updated",
			Finger:             "f2",
		})
		if err != nil {
			t.Fatalf("SaveInfo requested same local mutable accountID: %v", err)
		}
		if updated.ID != reqID || updated.AccountID != "dc_new_suffix_2" || updated.DisplayName != "Alice Updated" {
			t.Fatalf("updated = %+v, want ID=%s accountID=dc_new_suffix_2", updated, reqID)
		}

		_, err = s.SaveInfo(ctx, model.Channel{
			RequestedChannelID: reqID,
			ChannelType:        "mattermost",
			AccountID:          "mattermost_1",
			SelfID:             "uid_alice",
			Finger:             "f3",
		})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("type mismatch err = %v, want ErrConflict", err)
		}

		remoteOwner := base.NewMorningID()
		remoteID := base.ChannelID("ch_r7m2p4")
		res, err := s.SaveRemoteChannelsV2(ctx, remoteOwner, []model.RemoteChannel{{
			Channel: model.Channel{
				ID:          remoteID,
				MorningID:   remoteOwner,
				ChannelType: "discord",
				AccountID:   "dc_mac_1",
				SelfID:      "uid_bob",
				Name:        "Bob",
			},
			MorningName: "Mac",
		}}, nil)
		if err != nil {
			t.Fatalf("SaveRemoteChannelsV2: %v", err)
		}
		if res.Statuses[remoteID] != model.LinkChannelStatusAccepted {
			t.Fatalf("remote status = %q, want accepted", res.Statuses[remoteID])
		}

		_, err = s.SaveInfo(ctx, model.Channel{
			RequestedChannelID: remoteID,
			ChannelType:        "discord",
			AccountID:          "dc_win_99",
			SelfID:             "uid_bob",
			DisplayName:        "Bob Local",
			Finger:             "f4",
		})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("moved_to_local err = %v, want ErrConflict", err)
		}
		claims, err := s.ListOwnershipClaims(ctx, model.ClaimStatusPending)
		if err != nil {
			t.Fatalf("ListOwnershipClaims: %v", err)
		}
		var movedClaim *model.ChannelOwnershipClaim
		var localMismatchClaim *model.ChannelOwnershipClaim
		for i := range claims {
			if claims[i].ChannelID == remoteID && claims[i].Kind == model.ClaimKindMovedToLocal {
				movedClaim = &claims[i]
			}
			if claims[i].ChannelID == reqID && claims[i].Kind == model.ClaimKindTypeMismatch {
				localMismatchClaim = &claims[i]
			}
		}
		if len(claims) != 2 || movedClaim == nil || movedClaim.IncomingMorningID != local.ID || localMismatchClaim == nil {
			t.Fatalf("claims = %+v, want moved_to_local for %s and type_mismatch for %s", claims, remoteID, reqID)
		}
	})
}

func TestPeerChannelOffersAndEnablementTriState(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		peerA := base.NewMorningID()
		origin := base.NewMorningID()
		ch1 := base.ChannelID("ch_a1f1a2")
		ch2 := base.ChannelID("ch_a2f2b4")

		now := time.Now().UTC().Truncate(time.Second)
		offer1 := model.PeerChannelOffer{
			PeerDeviceID:      peerA,
			ChannelID:         ch1,
			OriginMorningID:   origin,
			OriginMorningName: "Mac",
			ChannelType:       "discord",
			Name:              "Sales",
			HasOwnerBackup:    true,
			Permission:        3,
			Online:            true,
			Hops:              1,
			FirstSeenAt:       now,
			LastSeenAt:        now,
		}
		offer2 := offer1
		offer2.ChannelID = ch2
		offer2.Name = "Support"

		if err := s.UpsertPeerChannelOffers(ctx, peerA, []model.PeerChannelOffer{offer1, offer2}, true, nil); err != nil {
			t.Fatalf("UpsertPeerChannelOffers full: %v", err)
		}
		if err := s.MarkPeerChannelOffersSeen(ctx, peerA, []base.ChannelID{ch1}); err != nil {
			t.Fatalf("MarkPeerChannelOffersSeen: %v", err)
		}

		offer1Later := offer1
		offer1Later.Online = false
		offer1Later.OwnerOffline = true
		offer1Later.FirstSeenAt = now.Add(time.Hour)
		offer1Later.LastSeenAt = now.Add(time.Hour)
		if err := s.UpsertPeerChannelOffers(ctx, peerA, []model.PeerChannelOffer{offer1Later}, true, nil); err != nil {
			t.Fatalf("UpsertPeerChannelOffers second: %v", err)
		}
		active, err := s.PeerChannelOffers(ctx, peerA, false)
		if err != nil {
			t.Fatalf("PeerChannelOffers active: %v", err)
		}
		if len(active) != 1 || active[0].ChannelID != ch1 || !active[0].Seen || !active[0].OwnerOffline || !active[0].FirstSeenAt.Equal(now) {
			t.Fatalf("active offers = %+v", active)
		}
		offer2Re := offer2
		offer2Re.FirstSeenAt = now.Add(2 * time.Hour)
		offer2Re.LastSeenAt = now.Add(2 * time.Hour)
		if err := s.UpsertPeerChannelOffers(ctx, peerA, []model.PeerChannelOffer{offer2Re}, false, []base.ChannelID{ch2}); err != nil {
			t.Fatalf("UpsertPeerChannelOffers patch revive: %v", err)
		}
		active, err = s.PeerChannelOffers(ctx, peerA, false)
		if err != nil {
			t.Fatalf("PeerChannelOffers revived: %v", err)
		}
		if len(active) != 2 {
			t.Fatalf("revived active len = %d, want 2", len(active))
		}

		state, err := s.ChannelEnablementState(ctx, ch1)
		if err != nil || state != model.ChannelEnablementUndecided {
			t.Fatalf("initial state = %q, %v; want undecided", state, err)
		}
		if err := s.SetChannelEnablement(ctx, ch1, model.ChannelEnablementDisabled); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AutoEnableUndecidedChannel(ctx, ch1); err != nil {
			t.Fatal(err)
		}
		if state, _ := s.ChannelEnablementState(ctx, ch1); state != model.ChannelEnablementDisabled {
			t.Fatalf("disabled channel overridden to %q", state)
		}
		if changed, err := s.AutoEnableUndecidedChannel(ctx, ch2); err != nil || !changed {
			t.Fatalf("AutoEnableUndecidedChannel(ch2) = %v, %v; want true, nil", changed, err)
		}
		if state, _ := s.ChannelEnablementState(ctx, ch2); state != model.ChannelEnablementEnabled {
			t.Fatalf("ch2 state = %q, want enabled", state)
		}
	})
}

func TestPerChannelConflictIsolationPayloadAndM5Matrix(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ownerA := base.NewMorningID()
		ownerB := base.NewMorningID()
		peerB := ownerB

		chGood := base.ChannelID("ch_g00d12")
		chReplace := base.ChannelID("ch_rep112")
		chBothOnline := base.ChannelID("ch_b0th12")
		chAcctMismatch := base.ChannelID("ch_acct12")
		chTypeMismatch := base.ChannelID("ch_type12")
		chUnverifiable := base.ChannelID("ch_vnvf12")

		privPayload, err := sqltype.EncodeJSON(map[string]any{"privileged": true})
		if err != nil {
			t.Fatal(err)
		}
		seed := []model.RemoteChannel{
			{Channel: model.Channel{ID: chReplace, MorningID: ownerA, ChannelType: "discord", AccountID: "a1", SelfID: "dc_1", Name: "R1", Payload: privPayload}, MorningName: "OwnerA", HasOwnerBackup: true},
			{Channel: model.Channel{ID: chBothOnline, MorningID: ownerA, ChannelType: "discord", AccountID: "a2", SelfID: "dc_2", Name: "B1"}, MorningName: "OwnerA"},
			{Channel: model.Channel{ID: chAcctMismatch, MorningID: ownerA, ChannelType: "discord", AccountID: "a3", SelfID: "dc_3", Name: "A1"}, MorningName: "OwnerA"},
			{Channel: model.Channel{ID: chTypeMismatch, MorningID: ownerA, ChannelType: "discord", AccountID: "a4", SelfID: "dc_4", Name: "T1"}, MorningName: "OwnerA"},
			{Channel: model.Channel{ID: chUnverifiable, MorningID: ownerA, ChannelType: "discord", AccountID: "a5", SelfID: "", Name: "U1"}, MorningName: "OwnerA"},
		}
		res, err := s.SaveRemoteChannelsV2(ctx, ownerA, seed, nil)
		if err != nil {
			t.Fatalf("seed SaveRemoteChannelsV2: %v", err)
		}
		if len(res.Accepted) != 5 {
			t.Fatalf("accepted = %d, want 5", len(res.Accepted))
		}
		savedR, err := s.Channel(ctx, string(chReplace))
		if err != nil {
			t.Fatal(err)
		}
		if !savedR.HasOwnerBackup || string(savedR.Payload.Bytes()) == "" {
			t.Fatalf("payload/backup not persisted: backup=%v payload=%s", savedR.HasOwnerBackup, string(savedR.Payload.Bytes()))
		}

		incoming := []model.RemoteChannel{
			{Channel: model.Channel{ID: chGood, MorningID: ownerB, ChannelType: "discord", AccountID: "b0", SelfID: "dc_0", Name: "Good", Payload: privPayload}, MorningName: "OwnerB", Online: true},
			{Channel: model.Channel{ID: chReplace, MorningID: ownerB, ChannelType: "discord", AccountID: "different_acct_ok", SelfID: "dc_1", Name: "R1-new"}, MorningName: "OwnerB", Online: true},
			{Channel: model.Channel{ID: chBothOnline, MorningID: ownerB, ChannelType: "discord", AccountID: "b2", SelfID: "dc_2", Name: "B1-new"}, MorningName: "OwnerB", Online: true},
			{Channel: model.Channel{ID: chAcctMismatch, MorningID: ownerB, ChannelType: "discord", AccountID: "b3", SelfID: "dc_other", Name: "A1-new"}, MorningName: "OwnerB", Online: true},
			{Channel: model.Channel{ID: chTypeMismatch, MorningID: ownerB, ChannelType: "mattermost", AccountID: "b4", SelfID: "dc_4", Name: "T1-new"}, MorningName: "OwnerB", Online: true},
			{Channel: model.Channel{ID: chUnverifiable, MorningID: ownerB, ChannelType: "discord", AccountID: "b5", SelfID: "dc_5", Name: "U1-new"}, MorningName: "OwnerB", Online: true},
		}
		isOnline := func(id base.ChannelID) bool { return id == chBothOnline }
		res2, err := s.SaveRemoteChannelsV2(ctx, peerB, incoming, isOnline)
		if err != nil {
			t.Fatalf("batch SaveRemoteChannelsV2 failed instead of isolating conflicts: %v", err)
		}
		if !slices.Contains(res2.Accepted, chGood) {
			t.Fatalf("chGood should be accepted despite sibling conflicts: %+v", res2)
		}
		if res2.Statuses[chReplace] != model.LinkChannelStatusPending || res2.Statuses[chBothOnline] != model.LinkChannelStatusPending || res2.Statuses[chUnverifiable] != model.LinkChannelStatusPending {
			t.Fatalf("pending statuses wrong: %+v", res2.Statuses)
		}
		if res2.Statuses[chAcctMismatch] != model.LinkChannelStatusRefused || res2.Statuses[chTypeMismatch] != model.LinkChannelStatusRefused {
			t.Fatalf("refused statuses wrong: %+v", res2.Statuses)
		}

		claims, err := s.ListOwnershipClaims(ctx, model.ClaimStatusPending)
		if err != nil {
			t.Fatal(err)
		}
		byChannel := map[base.ChannelID]model.ChannelOwnershipClaim{}
		for _, c := range claims {
			byChannel[c.ChannelID] = c
		}
		if byChannel[chReplace].Kind != model.ClaimKindReplacement || byChannel[chReplace].SelfIDUnverifiable {
			t.Fatalf("chReplace claim = %+v", byChannel[chReplace])
		}
		if byChannel[chBothOnline].Kind != model.ClaimKindBothOnline {
			t.Fatalf("chBothOnline claim = %+v", byChannel[chBothOnline])
		}
		if byChannel[chAcctMismatch].Kind != model.ClaimKindAccountMismatch {
			t.Fatalf("chAcctMismatch claim = %+v", byChannel[chAcctMismatch])
		}
		if byChannel[chTypeMismatch].Kind != model.ClaimKindTypeMismatch {
			t.Fatalf("chTypeMismatch claim = %+v", byChannel[chTypeMismatch])
		}
		if byChannel[chUnverifiable].Kind != model.ClaimKindReplacement || !byChannel[chUnverifiable].SelfIDUnverifiable {
			t.Fatalf("chUnverifiable claim = %+v", byChannel[chUnverifiable])
		}

		if _, err := s.ResolveOwnershipClaim(ctx, byChannel[chReplace].ID, model.ClaimActionTakeOver, byChannel[chReplace].Revision+1); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("stale revision err = %v, want ErrConflict", err)
		}
		if _, err := s.ResolveOwnershipClaim(ctx, byChannel[chAcctMismatch].ID, model.ClaimActionTakeOver, byChannel[chAcctMismatch].Revision); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("account_mismatch take_over err = %v, want ErrConflict", err)
		}
		resolved, err := s.ResolveOwnershipClaim(ctx, byChannel[chReplace].ID, model.ClaimActionTakeOver, byChannel[chReplace].Revision)
		if err != nil {
			t.Fatalf("ResolveOwnershipClaim take_over: %v", err)
		}
		if resolved.Status != model.ClaimStatusResolved {
			t.Fatalf("resolved status = %q", resolved.Status)
		}
		taken, err := s.Channel(ctx, string(chReplace))
		if err != nil {
			t.Fatal(err)
		}
		if taken.MorningID != ownerB || taken.AccountID != "different_acct_ok" {
			t.Fatalf("taken channel = %+v, want owner=%s", taken, ownerB)
		}
	})
}

func TestChannelTombstoneAllowsEditingArchivedIdentitiesAndOneStepRemoval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		peerA := base.NewMorningID()
		peerB := base.NewMorningID()
		if err := s.SaveRemote(ctx, model.Morning{ID: peerA, Name: "PeerA", URL: "http://peer-a.test", Enabled: true, DirectLink: true}, true); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveRemote(ctx, model.Morning{ID: peerB, Name: "PeerB", URL: "http://peer-b.test", Enabled: true, DirectLink: true}, true); err != nil {
			t.Fatal(err)
		}

		chExcl := base.ChannelID("ch_exc112")
		chMulti := base.ChannelID("ch_mv1t12")
		_, err := s.SaveRemoteChannelsV2(ctx, peerA, []model.RemoteChannel{
			{Channel: model.Channel{ID: chExcl, MorningID: peerA, ChannelType: "discord", AccountID: "a1", Name: "Excl"}, MorningName: "PeerA"},
			{Channel: model.Channel{ID: chMulti, MorningID: peerA, ChannelType: "discord", AccountID: "a2", Name: "Multi"}, MorningName: "PeerA"},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := s.UpsertPeerChannelOffers(ctx, peerA, []model.PeerChannelOffer{
			{PeerDeviceID: peerA, ChannelID: chExcl, OriginMorningID: peerA, OriginMorningName: "PeerA", ChannelType: "discord", Name: "Excl", FirstSeenAt: now, LastSeenAt: now},
			{PeerDeviceID: peerA, ChannelID: chMulti, OriginMorningID: peerA, OriginMorningName: "PeerA", ChannelType: "discord", Name: "Multi", FirstSeenAt: now, LastSeenAt: now},
		}, true, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertPeerChannelOffers(ctx, peerB, []model.PeerChannelOffer{
			{PeerDeviceID: peerB, ChannelID: chMulti, OriginMorningID: peerA, OriginMorningName: "PeerA", ChannelType: "discord", Name: "Multi", FirstSeenAt: now, LastSeenAt: now},
		}, true, nil); err != nil {
			t.Fatal(err)
		}

		uri := "morning://channels/" + string(chExcl) + "/contacts/c1"
		if _, err := s.UpsertIdentityNote(ctx, uri, "VIP client", model.IdentityNoteSourceHuman); err != nil {
			t.Fatalf("UpsertIdentityNote before removal: %v", err)
		}

		if err := s.RemoveRemoteDevice(ctx, peerA, model.RemoteRemovalOptions{Mode: model.RemoveModeStandard}); err != nil {
			t.Fatalf("RemoveRemoteDevice: %v", err)
		}
		if _, err := s.Channel(ctx, string(chExcl)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("exclusive channel still exists: %v", err)
		}
		if _, err := s.Channel(ctx, string(chMulti)); err != nil {
			t.Fatalf("multi-path channel should be retained: %v", err)
		}
		tomb, err := s.ChannelTombstone(ctx, chExcl)
		if err != nil || tomb.ArchiveReason != model.ArchiveReasonChannelRemoved {
			t.Fatalf("tombstone = %+v, %v", tomb, err)
		}
		allowed, err := s.IdentityChannelAllowed(ctx, chExcl)
		if err != nil || !allowed {
			t.Fatalf("IdentityChannelAllowed on tombstoned channel = %v, %v; want true", allowed, err)
		}
		if _, err := s.UpsertIdentityNote(ctx, uri, "VIP client updated after archive", model.IdentityNoteSourceHuman); err != nil {
			t.Fatalf("UpsertIdentityNote after tombstone: %v", err)
		}
		direct, err := s.DirectLinkMornings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(direct) != 1 || direct[0].ID != peerB {
			t.Fatalf("DirectLinkMornings = %+v, want only peerB", direct)
		}
	})
}
