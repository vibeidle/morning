package entity_test

import (
	"context"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestLabelsZeroWindowAndSyncFailureRevocationC5(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "dc-labels", DisplayName: "DC"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: ch.ID,
			ID:        "c1",
			Name:      "Alice",
			Labels:    sqltype.StringList{"X", "Z"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: ch.ID,
			ID:        "c2",
			Name:      "Bob",
			Labels:    sqltype.StringList{"W"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}

		u1 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c1")
		u2 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c2")

		svc := entity.New(store)
		if err := svc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		lookup := svc.Labels().Lookup()

		if _, err := svc.AnnotateWithResult(ctx, model.IdentityAnnotateInput{
			URIs:      []string{u1},
			AddLabels: []string{"Y", "Z"},
			Source:    model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		if !lookup(u1, []string{"X"}) || !lookup(u1, []string{"Y"}) || !lookup(u1, []string{"Z"}) || !lookup(u2, []string{"W"}) {
			t.Fatalf("expected X,Y,Z on c1 and W on c2")
		}

		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		svc.Labels().HandleChannelChange(canceledCtx, db.ChannelLabelChange{
			Kind:      db.ChannelLabelChangeContact,
			ChannelID: ch.ID,
			ContactID: "c1",
		})
		if lookup(u1, []string{"X"}) {
			t.Fatalf("M4 violation: unconfirmed channel label X must be revoked on re-read failure")
		}
		if !lookup(u1, []string{"Y"}) || !lookup(u1, []string{"Z"}) {
			t.Fatalf("M4 violation: confirmed manual Y and shared Z must stay matched")
		}
		if !lookup(u2, []string{"W"}) {
			t.Fatalf("C5 violation: untouched contact c2's confirmed channel label W must stay matched")
		}

		if _, err := svc.AnnotateWithResult(ctx, model.IdentityAnnotateInput{
			URIs:         []string{u1},
			RemoveLabels: []string{"Y"},
			Source:       model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		if lookup(u1, []string{"Y"}) || !lookup(u2, []string{"W"}) {
			t.Fatalf("expected Y removed on c1 and W still intact on c2")
		}

		if err := svc.Labels().RecoverDirtyChannel(ctx, ch.ID); err != nil {
			t.Fatal(err)
		}
		if !lookup(u1, []string{"X"}) || !lookup(u1, []string{"Z"}) || !lookup(u2, []string{"W"}) {
			t.Fatalf("expected full union restored after RecoverDirtyChannel")
		}
	})
}

func TestSessionTargetsM5ArbitrationAndRestartSafety(t *testing.T) {
	t.Parallel()
	ch := base.NewChannelID()
	st := model.NewSessionTargets()

	uA := uri.FormatIdentityURI(string(ch), model.IdentityKindContact, "A")
	uS := uri.FormatIdentityURI(string(ch), model.IdentityKindContact, "s")
	labels := model.MatchLabelSnapshot(map[string]map[string]struct{}{
		uA: {"vip": {}},
		uS: {"vip": {}},
	})
	rule := model.SessionRules{ChannelID: ch, Labels: []string{"vip"}}

	st.SetBackupEnabled(ch, true)
	if st.MatchesRule(rule, ch, "s", labels) {
		t.Fatalf("M5 violation: unconfirmed backup-backed session must reject label match")
	}

	ep1, seq1 := st.BeginObservation(ch)
	ep2, seq2 := st.BeginObservation(ch)
	st.Observe(ch, "s", "", "B", true, ep2, seq2)
	snap := st.Observe(ch, "s", "", "A", true, ep1, seq1)
	if snap.ContactID != "B" || st.MatchesRule(rule, ch, "s", labels) {
		t.Fatalf("M5 violation: stale req1 reverted target from B to %+v", snap)
	}

	ep3, seq3 := st.BeginObservation(ch)
	snap = st.Observe(ch, "s", "", "", false, ep3, seq3)
	if snap.State != model.SessionTargetResolved || snap.ContactID != "B" {
		t.Fatalf("skeleton overwrote confirmed target: %+v", snap)
	}

	ep4, seq4 := st.BeginObservation(ch)
	snap = st.Observe(ch, "s", "", "", true, ep4, seq4)
	if snap.State != model.SessionTargetAuthoritativeUnknown {
		t.Fatalf("expected AuthoritativeUnknown, got %+v", snap)
	}
	st.SetBackupEnabled(ch, false)
	if st.MatchesRule(rule, ch, "s", labels) {
		t.Fatalf("AuthoritativeUnknown must reject fallback to colliding contact s")
	}

	epOld, seqOld := st.BeginObservation(ch)
	st.SetBackupEnabled(ch, true)
	st.InvalidateChannel(ch)
	snap = st.Observe(ch, "s", "", "A", true, epOld, seqOld)
	if snap.State != model.SessionTargetUnconfirmed || st.MatchesRule(rule, ch, "s", labels) {
		t.Fatalf("stale epoch observation must be rejected after InvalidateChannel: %+v", snap)
	}

	chLegacy := base.NewChannelID()
	uLegacy := uri.FormatIdentityURI(string(chLegacy), model.IdentityKindContact, "legacy-sess")
	legacyLabels := model.MatchLabelSnapshot(map[string]map[string]struct{}{
		uLegacy: {"vip": {}},
	})
	legacyRule := model.SessionRules{ChannelID: chLegacy, Labels: []string{"vip"}}
	if !st.MatchesRule(legacyRule, chLegacy, "legacy-sess", legacyLabels) {
		t.Fatalf("expected unbacked same-ID channel to retain fallback compatibility")
	}

	if st.MatchesRuleFromBackup(legacyRule, chLegacy, "legacy-sess", legacyLabels) {
		t.Fatalf("M8 violation: unconfirmed FromBackup session must never fall back to sessionID")
	}
	labelFreeRule := model.SessionRules{ChannelID: chLegacy}
	if !st.MatchesRuleFromBackup(labelFreeRule, chLegacy, "legacy-sess", legacyLabels) {
		t.Fatalf("expected label-free rule to still match FromBackup session")
	}
}

func TestProbeRemoveChannelLabelZeroWindow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "dc-zero-win", DisplayName: "DC"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: ch.ID,
			ID:        "c1",
			Name:      "Alice",
			Labels:    sqltype.StringList{"X"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		u1 := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c1")

		svc := entity.New(store)
		if err := svc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		lookup := svc.Labels().Lookup()
		if !lookup(u1, []string{"X"}) {
			t.Fatalf("expected initial channel label X to match")
		}

		if _, err := svc.AnnotateWithResult(ctx, model.IdentityAnnotateInput{
			URIs:         []string{u1},
			RemoveLabels: []string{"X"},
			Source:       model.IdentityNoteSourceHuman,
		}); err != nil {
			t.Fatal(err)
		}
		if lookup(u1, []string{"X"}) {
			t.Fatalf("M4 violation: explicitly removed channel label X must be rejected immediately with zero window")
		}

		restarted := entity.New(store)
		if err := restarted.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		restartedLookup := restarted.Labels().Lookup()
		if restartedLookup(u1, []string{"X"}) {
			t.Fatalf("M4 violation: suppressed channel label X must remain rejected after restart")
		}

		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: ch.ID,
			ID:        "c1",
			Name:      "Alice",
			Labels:    sqltype.StringList{"X"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		restarted.Labels().HandleChannelChange(ctx, db.ChannelLabelChange{
			Kind:      db.ChannelLabelChangeContact,
			ChannelID: ch.ID,
			ContactID: "c1",
		})
		if restartedLookup(u1, []string{"X"}) {
			t.Fatalf("M4 violation: channel resync carrying X must not resurrect suppressed label X")
		}
	})
}
