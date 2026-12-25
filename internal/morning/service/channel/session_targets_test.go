package channel_test

import (
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
)

func TestStartBackupsProtectsPausedBackupAcrossRestart(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		ch, err := store.SaveInfo(ctx, model.Channel{
			ChannelType: "mock",
			AccountID:   "paused-restart",
			SelfID:      "self",
			Finger:      "fixture",
		})
		if err != nil {
			t.Fatal(err)
		}

		st1 := model.NewSessionTargets()
		s1, err := channel.New(2, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		s1.SetSessionTargets(st1)
		if err := s1.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := s1.UpdateMessageBackup(ctx, ch.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := s1.UpdateMessageBackup(ctx, ch.ID, false); err != nil {
			t.Fatal(err)
		}
		if err := s1.Close(); err != nil {
			t.Fatal(err)
		}

		st2 := model.NewSessionTargets()
		s2, err := channel.New(2, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s2.Close() }()
		s2.SetSessionTargets(st2)
		if err := s2.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}

		snap := st2.Lookup(ch.ID, "s")
		if snap.State != model.SessionTargetUnconfirmed || !snap.BackupEnabled {
			t.Fatalf("expected unconfirmed backup-protected state after restart with paused backup, got %+v", snap)
		}
		collidingURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "s")
		labels := model.MatchLabelSnapshot(map[string]map[string]struct{}{
			collidingURI: {"vip": {}},
		})
		rule := model.SessionRules{ChannelID: ch.ID, SessionIDs: []string{"s"}, Labels: []string{"vip"}}
		if st2.MatchesRule(rule, ch.ID, "s", labels) {
			t.Fatalf("M8 violation: restarted paused backup must reject colliding sessionID fallback before live confirmation")
		}
	})
}
