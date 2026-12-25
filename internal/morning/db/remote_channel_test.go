package db_test

import (
	"reflect"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRemoteChannelOwnershipAndLocalEdits(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		local, err := s.EnsureChannel(t.Context(), "fixture", "local")
		if err != nil {
			t.Fatal(err)
		}
		owner := base.NewMorningID()
		row := model.Channel{ID: base.NewChannelID(), MorningID: owner, ChannelType: "fixture", AccountID: "remote", Name: "alice", DisplayName: "Original", AvatarURL: "https://example.test/avatar"}
		if err := s.SaveRemoteChannels(t.Context(), remoteItems(row)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateChannelNames(t.Context(), row.ID, model.ChannelChanges{Alias: new("home"), Comment: new("local note")}); err != nil {
			t.Fatal(err)
		}
		row.Name = "renamed"
		row.DisplayName = ""
		row.AvatarURL = ""
		row.Alias = "forged"
		row.Comment = "forged"
		row.MessageBackupEnabled = true
		if err := s.SaveRemoteChannels(t.Context(), remoteItems(row)); err != nil {
			t.Fatal(err)
		}
		saved, err := s.Channel(t.Context(), string(row.ID))
		if err != nil {
			t.Fatal(err)
		}
		if saved.Alias != "home" || saved.Comment != "local note" || saved.DisplayName != "" || saved.AvatarURL != "" || saved.Name != "renamed" || saved.MessageBackupEnabled {
			t.Fatalf("remote update: %+v", saved)
		}
		if err := s.SaveRemoteChannels(t.Context(), remoteItems(model.Channel{ID: row.ID, MorningID: base.NewMorningID(), ChannelType: row.ChannelType, AccountID: row.AccountID, Name: row.Name})); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("foreign claim: %v", err)
		}
		typeConflict := row
		typeConflict.ChannelType = "other"
		if err := s.SaveRemoteChannels(t.Context(), remoteItems(typeConflict)); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("changed type identity accepted: %v", err)
		}
		acctUpdated := row
		acctUpdated.AccountID = "remote_v2"
		if err := s.SaveRemoteChannels(t.Context(), remoteItems(acctUpdated)); err != nil {
			t.Fatalf("mutable accountID rejected: %v", err)
		}
		row.AccountID = "remote_v2"
		fresh := model.Channel{ID: base.NewChannelID(), MorningID: base.NewMorningID(), ChannelType: "fixture", AccountID: "fresh", Name: "fresh"}
		row.Name = "must roll back"
		if err := s.SaveRemoteChannels(t.Context(), remoteItems(fresh, row, local)); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("local conflict: %v", err)
		}
		if _, err := s.Channel(t.Context(), string(fresh.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("partial snapshot committed: %v", err)
		}
		identities, err := s.Mornings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, identity := range identities {
			if identity.ID == fresh.MorningID {
				t.Fatal("refused snapshot committed owner metadata")
			}
		}
		if got, err := s.Channel(t.Context(), string(row.ID)); err != nil || got.Name != "renamed" || got.ChannelType != "fixture" || got.AccountID != "remote_v2" || got.MorningID != owner {
			t.Fatalf("refused snapshot changed existing remote: %+v %v", got, err)
		}
		if got, err := s.Channel(t.Context(), string(local.ID)); err != nil || got.MorningID != local.MorningID || got.Name != local.Name {
			t.Fatalf("local row changed: %+v %v", got, err)
		}
	})
}

func TestRemoteChannelNameSnapshots(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"swap", "withdraw-renamed", "withdraw-deleted"} {
		t.Run(change, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, a *db.Store, h *database.Handle) {
				if _, err := a.EnsureMorning(t.Context()); err != nil {
					t.Fatal(err)
				}
				bh := databasetest.Open(t, h.Backend())
				b := db.New(bh)
				x, err := b.EnsureChannel(t.Context(), "fixture", "alice")
				if err != nil {
					t.Fatal(err)
				}
				y, err := b.EnsureChannel(t.Context(), "fixture", "bob")
				if err != nil {
					t.Fatal(err)
				}
				initial := []model.Channel{x}
				if change == "swap" {
					initial = append(initial, y)
				}
				if err := a.SaveRemoteChannels(t.Context(), remoteItems(initial...)); err != nil {
					t.Fatal(err)
				}
				if _, err := a.UpdateChannelNames(t.Context(), x.ID, model.ChannelChanges{Alias: new("home"), Comment: new("local note")}); err != nil {
					t.Fatal(err)
				}
				if change == "withdraw-deleted" {
					if err := bh.Write().WithContext(t.Context()).Delete(&x).Error; err != nil {
						t.Fatal(err)
					}
				} else {
					if _, err := b.UpdateChannelNames(t.Context(), x.ID, model.ChannelChanges{Name: new("temporary")}); err != nil {
						t.Fatal(err)
					}
				}
				y, err = b.UpdateChannelNames(t.Context(), y.ID, model.ChannelChanges{Name: new("alice")})
				if err != nil {
					t.Fatal(err)
				}
				snapshot := []model.Channel{y}
				wantX := "alice"
				if change == "swap" {
					x, err = b.UpdateChannelNames(t.Context(), x.ID, model.ChannelChanges{Name: new("bob")})
					if err != nil {
						t.Fatal(err)
					}
					snapshot = []model.Channel{x, y}
					wantX = "bob"
				}
				if err := a.SaveRemoteChannels(t.Context(), remoteItems(snapshot...)); err != nil {
					t.Fatalf("valid owner %s snapshot rejected: %v", change, err)
				}
				for _, want := range []struct {
					row  model.Channel
					name string
				}{{x, wantX}, {y, "alice"}} {
					got, err := a.Channel(t.Context(), string(want.row.ID))
					if err != nil {
						t.Fatal(err)
					}
					if got.Name != want.name || got.MorningID != want.row.MorningID || got.ChannelType != want.row.ChannelType || got.AccountID != want.row.AccountID {
						t.Fatalf("snapshot identity/name: got %+v, want ID=%s name=%s owner=%s", got, want.row.ID, want.name, want.row.MorningID)
					}
					if got.ID == x.ID && (got.Alias != "home" || got.Comment != "local note") {
						t.Fatalf("local edits lost: %+v", got)
					}
				}
			})
		})
	}
}

func remoteItems(rows ...model.Channel) []model.RemoteChannel {
	items := make([]model.RemoteChannel, len(rows))
	for i, row := range rows {
		items[i] = model.RemoteChannel{Channel: row, MorningName: "Synthetic owner"}
	}
	return items
}

func TestRemoteSnapshotOwnerMetadata(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		if _, err := s.EnsureMorning(t.Context()); err != nil {
			t.Fatal(err)
		}
		owners := []base.MorningID{base.NewMorningID(), base.NewMorningID()}
		items := remoteItems(
			model.Channel{ID: base.NewChannelID(), MorningID: owners[0], ChannelType: "fixture", AccountID: "a", Name: "a"},
			model.Channel{ID: base.NewChannelID(), MorningID: owners[1], ChannelType: "fixture", AccountID: "b", Name: "b"},
		)
		items[0].MorningName, items[1].MorningName = "A", "B"
		if err := s.SaveRemoteChannels(t.Context(), items); err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			row, err := s.Channel(t.Context(), string(item.Channel.ID))
			if err != nil || row.MorningID != item.Channel.MorningID {
				t.Fatalf("mixed snapshot: %+v %v", row, err)
			}
		}
		if err := s.SetMorningAlias(t.Context(), owners[0], "local-alias"); err != nil {
			t.Fatal(err)
		}
		linked := model.Morning{ID: owners[1], Name: "direct-B", URL: "https://synthetic.invalid", Key: "synthetic-key", Enabled: true, Alias: "linked-alias", Accessor: base.NewAPIKeyID()}
		if err := s.SaveRemote(t.Context(), linked, true); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveRemote(t.Context(), linked, false); err != nil {
			t.Fatal(err)
		}
		before, err := s.Mornings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		items[0].MorningName, items[1].MorningName = "renamed-A", "untrusted-B"
		if err := s.SaveRemoteChannels(t.Context(), items); err != nil {
			t.Fatal(err)
		}
		after, err := s.Mornings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for i, row := range after {
			if row.ID == owners[0] {
				if row.Name != "renamed-A" || row.Alias != "local-alias" || row.URL != "" || row.Accessor != "" || row.Key != "" || row.Local || row.Enabled {
					t.Fatalf("identity-only metadata: %+v", row)
				}
			} else if !reflect.DeepEqual(before[i], row) {
				t.Fatalf("advertisement changed linked/local identity: before=%+v after=%+v", before[i], row)
			}
		}
		if err := s.DeleteRemote(t.Context(), owners[0]); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("owner with retained Channel deleted: %v", err)
		}
	})
}
