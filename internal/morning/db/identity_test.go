package db_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestInstanceAndChannelIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		instance, err := store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		hostname, err := os.Hostname()
		if err != nil {
			t.Fatal(err)
		}
		if instance.ID.Validate() != nil || instance.Name != db.DefaultMorningName(hostname) || !instance.Local {
			t.Fatalf("instance = %+v, want name %q", instance, db.DefaultMorningName(hostname))
		}
		if _, err := store.RenameMorning(ctx, "fixture-host"); err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		restarted, err := db.New(handle).EnsureMorning(ctx)
		if err != nil || restarted.ID != instance.ID || restarted.Name != "fixture-host" {
			t.Fatalf("restart = %+v, %v", restarted, err)
		}
		x, err := store.SaveInfo(ctx, model.Channel{ChannelType: "a", AccountID: "bob", DisplayName: "Bob"})
		if err != nil {
			t.Fatal(err)
		}
		y, err := store.EnsureChannel(ctx, "b", "bob")
		if err != nil {
			t.Fatal(err)
		}
		if x.ID.Validate() != nil || y.ID.Validate() != nil || x.MorningID != instance.ID || y.MorningID != instance.ID || x.Name != "bob" || y.Name != "bob-2" {
			t.Fatalf("channels = %+v %+v", x, y)
		}
		if _, err := store.UpdateChannelNames(ctx, x.ID, model.ChannelChanges{Name: new("alice"), Alias: new("bj"), Comment: new("owner note")}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateChannelNames(ctx, y.ID, model.ChannelChanges{Name: new("alice")}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("duplicate name = %v", err)
		}
		if _, err := store.UpdateChannelNames(ctx, y.ID, model.ChannelChanges{Alias: new("bj")}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("duplicate alias = %v", err)
		}
		for _, display := range []string{"Robert", ""} {
			saved, err := store.SaveInfo(ctx, model.Channel{ChannelType: "a", AccountID: "bob", DisplayName: display, Name: "malicious", Alias: "malicious", Comment: "malicious"})
			if err != nil || saved.ID != x.ID || saved.Name != "alice" || saved.Alias != "bj" || saved.Comment != "owner note" || saved.DisplayName != display {
				t.Fatalf("source update = %+v %v", saved, err)
			}
		}
		for i, kind := range []string{"long-a", "long-b"} {
			account := strings.Repeat("a", 512)
			row, err := store.EnsureChannel(ctx, kind, account)
			want := account
			if i == 1 {
				want += "-2"
			}
			if err != nil || row.Name != want {
				t.Fatalf("long default = %+v %v", row, err)
			}
		}
		for i, account := range []string{"a/b", "a-b"} {
			row, err := store.EnsureChannel(ctx, "mapped", account)
			want := []string{"a-b", "a-b-2"}[i]
			if err != nil || row.AccountID != account || row.Name != want {
				t.Fatalf("default mapping = %+v %v", row, err)
			}
		}
		if _, err := store.UpdateChannelNames(ctx, y.ID, model.ChannelChanges{Alias: new(""), Comment: new("")}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDefaultMorningName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		input string
		want  string
	}{
		{"AlexMBP.local", "AlexMBP"},
		{"AlexMBP.LOCAL", "AlexMBP"},
		{"AlexMBP", "AlexMBP"},
		{"host.example.com", "host.example.com"},
		{".local", ".local"},
		{"  host.local  ", "host"},
	}
	for _, tc := range cases {
		if got := db.DefaultMorningName(tc.input); got != tc.want {
			t.Errorf("DefaultMorningName(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestUpdateExistingIdentityActivityNeverInserts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "existing-act")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "u_known", DisplayName: "Known", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_known", DisplayName: "Known Group"}, nil); err != nil {
			t.Fatal(err)
		}

		t1 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		t2 := t1.Add(5 * time.Minute)
		older := t1.Add(-5 * time.Minute)

		if err := store.UpdateExistingIdentityActivity(ctx, ch.ID, []model.IdentityActivity{
			{Kind: model.IdentityKindContact, SourceID: "u_known", LastName: "Known Updated", GroupMsgAt: &t1},
			{Kind: model.IdentityKindGroup, SourceID: "u_known", LastName: "Wrong Kind", GroupMsgAt: &t2},
			{Kind: model.IdentityKindContact, SourceID: "u_bystander", LastName: "Bystander", GroupMsgAt: &t2},
			{Kind: model.IdentityKindGroup, SourceID: "g_known", LastName: "Known Group Updated", GroupMsgAt: &t2},
		}); err != nil {
			t.Fatalf("UpdateExistingIdentityActivity: %v", err)
		}

		if err := store.UpdateExistingIdentityActivity(ctx, ch.ID, []model.IdentityActivity{
			{Kind: model.IdentityKindContact, SourceID: "u_known", GroupMsgAt: &older},
		}); err != nil {
			t.Fatalf("UpdateExistingIdentityActivity older: %v", err)
		}

		var rows []model.Identity
		if err := handle.Read().Where("channel_id = ?", ch.ID).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("expected exactly 2 identity rows (no lazy insert), got %d: %+v", len(rows), rows)
		}
		bySrc := make(map[string]model.Identity, len(rows))
		for _, r := range rows {
			bySrc[r.SourceID] = r
		}
		u := bySrc["u_known"]
		if u.Kind != model.IdentityKindContact || u.LastName != "Known Updated" || u.LastGroupMsgAt == nil || !u.LastGroupMsgAt.Equal(t1) {
			t.Fatalf("unexpected u_known row: %+v", u)
		}
		g := bySrc["g_known"]
		if g.Kind != model.IdentityKindGroup || g.LastName != "Known Group Updated" || g.LastGroupMsgAt == nil || !g.LastGroupMsgAt.Equal(t2) {
			t.Fatalf("unexpected g_known row: %+v", g)
		}
	})
}
