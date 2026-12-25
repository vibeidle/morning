package db_test

import (
	"reflect"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChannelSkillsSnapshotPersistenceAndCleanup(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "mock", "skills-snap")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}
		if got, err := ch.DecodeSkillsSnapshot(); err != nil || len(got) != 0 {
			t.Fatalf("initial skills snapshot = %+v, err=%v, want empty", got, err)
		}

		want := []model.ChannelSkillSnapshot{
			{ID: "triage", Name: "Triage", Description: "Sort messages", Content: "# Triage\nRule 1", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		}
		if err := s.SetChannelSkillsSnapshot(ctx, ch.ID, want); err != nil {
			t.Fatalf("SetChannelSkillsSnapshot: %v", err)
		}
		reloaded, err := s.Channel(ctx, string(ch.ID))
		if err != nil {
			t.Fatalf("Channel reload: %v", err)
		}
		got, err := reloaded.DecodeSkillsSnapshot()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded skills snapshot = %+v (err=%v), want %+v", got, err, want)
		}

		if _, err := s.SaveInfo(ctx, model.Channel{ChannelType: ch.ChannelType, AccountID: ch.AccountID, DisplayName: "Updated Name"}); err != nil {
			t.Fatalf("SaveInfo: %v", err)
		}
		afterInfo, err := s.Channel(ctx, string(ch.ID))
		if err != nil {
			t.Fatalf("Channel after SaveInfo: %v", err)
		}
		if gotAfter, err := afterInfo.DecodeSkillsSnapshot(); err != nil || !reflect.DeepEqual(gotAfter, want) {
			t.Fatalf("SaveInfo clobbered skills_snapshot: %+v (err=%v)", gotAfter, err)
		}

		if err := s.SetChannelSkillsSnapshot(ctx, ch.ID, nil); err != nil {
			t.Fatalf("clear skills snapshot: %v", err)
		}
		cleared, err := s.Channel(ctx, string(ch.ID))
		if err != nil {
			t.Fatalf("Channel after clear: %v", err)
		}
		if gotCleared, err := cleared.DecodeSkillsSnapshot(); err != nil || len(gotCleared) != 0 {
			t.Fatalf("cleared skills snapshot = %+v (err=%v), want empty", gotCleared, err)
		}

		if err := s.SetChannelSkillsSnapshot(ctx, base.NewChannelID(), want); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing Channel SetChannelSkillsSnapshot = %v, want ErrNotFound", err)
		}

		remoteID := base.NewChannelID()
		otherID := base.NewChannelID()
		remoteOwner := base.NewMorningID()
		if err := s.SaveRemoteChannels(ctx, []model.RemoteChannel{{
			MorningName: "Remote",
			Channel:     model.Channel{ID: remoteID, MorningID: remoteOwner, ChannelType: "mock", AccountID: "rem-1", Name: "Remote 1"},
		}}); err != nil {
			t.Fatalf("SaveRemoteChannels: %v", err)
		}
		remOverlay := model.Skill{ID: base.SkillID("channel." + string(remoteID) + ".triage"), Source: model.SkillSourceChannel, Disabled: true}
		otherOverlay := model.Skill{ID: base.SkillID("channel." + string(otherID) + ".triage"), Source: model.SkillSourceChannel, Disabled: true}
		if err := s.CreateSkill(ctx, &remOverlay); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateSkill(ctx, &otherOverlay); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteRemoteChannel(ctx, remoteID); err != nil {
			t.Fatalf("DeleteRemoteChannel: %v", err)
		}
		if _, err := s.Skill(ctx, remOverlay.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected deleted channel skill overlay removed, got err=%v", err)
		}
		if _, err := s.Skill(ctx, otherOverlay.ID); err != nil {
			t.Fatalf("expected other channel skill overlay preserved, got err=%v", err)
		}
	})
}

func TestDeleteSkillsByPrefixExactMatchNoWildcard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		seed := func(ids ...base.SkillID) {
			t.Helper()
			for _, id := range ids {
				row := model.Skill{ID: id, Source: model.SkillSourcePlugin, Disabled: true}
				if err := s.CreateSkill(ctx, &row); err != nil {
					t.Fatalf("CreateSkill(%s): %v", id, err)
				}
			}
		}

		seed("a_b.t", "a_b.other", "axb.t", "a-b.t")
		if err := s.DeleteSkillsByPrefix(ctx, model.SkillSourcePlugin, "a_b."); err != nil {
			t.Fatalf("DeleteSkillsByPrefix(a_b.): %v", err)
		}
		for _, deleted := range []base.SkillID{"a_b.t", "a_b.other"} {
			if _, err := s.Skill(ctx, deleted); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("expected %s deleted, got err=%v", deleted, err)
			}
		}
		for _, kept := range []base.SkillID{"axb.t", "a-b.t"} {
			if _, err := s.Skill(ctx, kept); err != nil {
				t.Fatalf("expected %s preserved against underscore wildcard, got err=%v", kept, err)
			}
		}

		seed("c_d.t", "c_d.other", "cxd.t", "c-d.t")
		if err := s.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			_, err := w.RemovePlugin("c_d")
			return err
		}); err != nil {
			t.Fatalf("RemovePlugin(c_d): %v", err)
		}
		for _, deleted := range []base.SkillID{"c_d.t", "c_d.other"} {
			if _, err := s.Skill(ctx, deleted); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("expected %s deleted by RemovePlugin, got err=%v", deleted, err)
			}
		}
		for _, kept := range []base.SkillID{"cxd.t", "c-d.t"} {
			if _, err := s.Skill(ctx, kept); err != nil {
				t.Fatalf("expected %s preserved by RemovePlugin(c_d), got err=%v", kept, err)
			}
		}

		seed("p%q.t", "pxxxq.t")
		if err := s.DeleteSkillsByPrefix(ctx, model.SkillSourcePlugin, "p%q."); err != nil {
			t.Fatalf("DeleteSkillsByPrefix(p%%q.): %v", err)
		}
		if _, err := s.Skill(ctx, "p%q.t"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected p%%q.t deleted, got err=%v", err)
		}
		if _, err := s.Skill(ctx, "pxxxq.t"); err != nil {
			t.Fatalf("expected pxxxq.t preserved against percent wildcard, got err=%v", err)
		}
	})
}
