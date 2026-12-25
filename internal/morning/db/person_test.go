package db_test

import (
	"sync"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPersonLinkUnlinkConcurrencySafety(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()

		chDC, err := store.SaveInfo(ctx, model.Channel{
			ChannelType: "discord",
			AccountID:   "dc-person-c3",
			DisplayName: "Discord",
		})
		if err != nil {
			t.Fatal(err)
		}
		chTG, err := store.SaveInfo(ctx, model.Channel{
			ChannelType: "telegram",
			AccountID:   "tg-person-c3",
			DisplayName: "Telegram",
		})
		if err != nil {
			t.Fatal(err)
		}
		chSL, err := store.SaveInfo(ctx, model.Channel{
			ChannelType: "slack",
			AccountID:   "sl-person-c3",
			DisplayName: "Slack",
		})
		if err != nil {
			t.Fatal(err)
		}

		uriDC := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "alice-dc")
		uriTG := uri.FormatIdentityURI(string(chTG.ID), model.IdentityKindContact, "alice-tg")
		uriSL := uri.FormatIdentityURI(string(chSL.ID), model.IdentityKindContact, "alice-sl")

		assertNoOrphansOrSingletons := func(stage string) {
			t.Helper()
			var persons []model.Person
			if err := handle.Read().WithContext(ctx).Find(&persons).Error; err != nil {
				t.Fatalf("%s: load persons: %v", stage, err)
			}
			var accounts []model.PersonAccount
			if err := handle.Read().WithContext(ctx).Find(&accounts).Error; err != nil {
				t.Fatalf("%s: load person_accounts: %v", stage, err)
			}
			personSet := make(map[string]int, len(persons))
			for _, p := range persons {
				personSet[string(p.ID)] = 0
			}
			for _, acc := range accounts {
				count, exists := personSet[string(acc.PersonID)]
				if !exists {
					t.Fatalf("%s: orphan person_account %s references missing person %s", stage, acc.IdentityURI, acc.PersonID)
				}
				personSet[string(acc.PersonID)] = count + 1
			}
			for pid, count := range personSet {
				if count < 2 {
					t.Fatalf("%s: singleton/empty person %s has only %d linked account(s)", stage, pid, count)
				}
			}
		}

		const workers = 6
		startLink := make(chan struct{})
		linkErrs := make(chan error, workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				<-startLink
				_, _, linkErr := store.LinkPersonAccounts(ctx, []string{uriDC, uriTG}, "Alice")
				linkErrs <- linkErr
			})
		}
		close(startLink)
		wg.Wait()
		close(linkErrs)

		succeeded := 0
		for linkErr := range linkErrs {
			if linkErr == nil {
				succeeded++
				continue
			}
			if !errors.Is(linkErr, errors.ErrConflict) {
				t.Fatalf("concurrent LinkPersonAccounts returned non-conflict error: %v", linkErr)
			}
		}
		if succeeded == 0 {
			t.Fatalf("expected at least one concurrent LinkPersonAccounts to succeed")
		}
		assertNoOrphansOrSingletons("after concurrent link")

		startUnlink := make(chan struct{})
		unlinkErrs := make(chan error, 2)
		wg.Go(func() {
			<-startUnlink
			_, uErr := store.UnlinkPersonAccount(ctx, uriDC)
			unlinkErrs <- uErr
		})
		wg.Go(func() {
			<-startUnlink
			_, uErr := store.UnlinkPersonAccount(ctx, uriTG)
			unlinkErrs <- uErr
		})
		close(startUnlink)
		wg.Wait()
		close(unlinkErrs)

		for uErr := range unlinkErrs {
			if uErr != nil && !errors.Is(uErr, errors.ErrNotFound) {
				t.Fatalf("concurrent UnlinkPersonAccount returned unexpected error: %v", uErr)
			}
		}
		assertNoOrphansOrSingletons("after concurrent unlink")

		for i := range 10 {
			if _, _, err := store.LinkPersonAccounts(ctx, []string{uriDC, uriTG}, "Alice"); err != nil {
				t.Fatalf("iter %d setup link: %v", i, err)
			}
			startRace := make(chan struct{})
			raceErrs := make(chan error, 2)
			wg.Go(func() {
				<-startRace
				_, _, rErr := store.LinkPersonAccounts(ctx, []string{uriDC, uriSL}, "Alice")
				raceErrs <- rErr
			})
			wg.Go(func() {
				<-startRace
				_, rErr := store.UnlinkPersonAccount(ctx, uriTG)
				raceErrs <- rErr
			})
			close(startRace)
			wg.Wait()
			close(raceErrs)
			for rErr := range raceErrs {
				if rErr != nil && !errors.Is(rErr, errors.ErrConflict) && !errors.Is(rErr, errors.ErrNotFound) {
					t.Fatalf("iter %d link-vs-unlink race returned unexpected error: %v", i, rErr)
				}
			}
			assertNoOrphansOrSingletons("after link-vs-unlink race")
			for _, u := range []string{uriDC, uriTG, uriSL} {
				_, _ = store.UnlinkPersonAccount(ctx, u)
			}
		}
	})
}

func TestRetiredOpenCodeChannelExcludedLikeLocalAgent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		chOC, err := store.SaveInfo(ctx, model.Channel{
			ChannelType: base.ChannelTypeOpenCode,
			AccountID:   "alice@workstation",
			DisplayName: "OpenCode",
		})
		if err != nil {
			t.Fatal(err)
		}
		chDC, err := store.SaveInfo(ctx, model.Channel{
			ChannelType: "discord",
			AccountID:   "dc-m15",
			DisplayName: "Discord",
		})
		if err != nil {
			t.Fatal(err)
		}

		allowed, err := store.IdentityChannelAllowed(ctx, chOC.ID)
		if err != nil {
			t.Fatalf("IdentityChannelAllowed(opencode): %v", err)
		}
		if allowed {
			t.Fatal("IdentityChannelAllowed(opencode) = true, want false for retired local agent channel")
		}

		uriOC := uri.FormatIdentityURI(string(chOC.ID), model.IdentityKindContact, "oc-user")
		uriDC := uri.FormatIdentityURI(string(chDC.ID), model.IdentityKindContact, "dc-user")

		if _, _, err := store.LinkPersonAccounts(ctx, []string{uriOC, uriDC}, "Alice"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("LinkPersonAccounts with retired opencode channel = %v, want ErrInvalidArgument", err)
		}
		if _, err := store.DismissPersonPair(ctx, uriOC, uriDC, "distinct", "admin"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("DismissPersonPair with retired opencode channel = %v, want ErrInvalidArgument", err)
		}

		summary, err := store.DirectorySummary(ctx, []base.ChannelID{chOC.ID, chDC.ID}, nil, false, false, false, nil)
		if err != nil {
			t.Fatalf("DirectorySummary: %v", err)
		}
		for _, ch := range summary.Channels {
			if ch.ChannelID == chOC.ID {
				t.Fatalf("DirectorySummary included retired opencode channel %s: %+v", chOC.ID, summary.Channels)
			}
		}
	})
}
