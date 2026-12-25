package db_test

import (
	"slices"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRemoteInstanceStorage(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		local, err := store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		a := model.Morning{ID: base.NewMorningID(), Name: "remote-a", Alias: "nas", URL: "http://127.0.0.1:18001", Key: "synthetic-key", Enabled: true}
		b := model.Morning{ID: base.NewMorningID(), Name: "remote-b", URL: "http://127.0.0.1:18002", Enabled: true}
		for _, row := range []model.Morning{a, b} {
			if err := store.SaveRemote(ctx, row, true); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.Write().Create(&model.Morning{ID: base.NewMorningID(), Local: true, Name: "duplicate"}).Error; database.Classify(err) != database.Unique {
			t.Fatalf("second local: %v", err)
		}
		if err := store.SetMorningAlias(ctx, b.ID, "nas"); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("alias conflict: %v", err)
		}
		if err := store.SetMorningAlias(ctx, a.ID, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.SetMorningAlias(ctx, local.ID, "nas"); err != nil {
			t.Fatal(err)
		}
		shared := []base.ChannelPermission{{ChannelID: string(base.NewChannelID()), ReadOnly: true}, {ChannelID: string(base.NewChannelID())}}
		if err := store.SetRemoteShares(ctx, a.ID, shared); err != nil {
			t.Fatal(err)
		}
		if !h.Read().Migrator().HasColumn(&model.APIKey{}, "morning_access") {
			t.Fatal("missing morning access column")
		}
		if !h.Read().Migrator().HasColumn(&model.Morning{}, "shared_channel_permissions") {
			t.Fatal("missing share column")
		}
		accessor := base.NewAPIKeyID()
		if err := store.SaveRemote(ctx, model.Morning{ID: a.ID, Name: "renamed", Accessor: accessor}, false); err != nil {
			t.Fatal(err)
		}
		if err := store.SetRemoteState(ctx, a.ID, false, "HTTP 401", "common.unauthenticated"); err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := store.Mornings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 3 {
			t.Fatalf("instances: %d", len(rows))
		}
		for _, row := range rows {
			grants, err := row.SharedChannelPermissions.Decode[[]base.ChannelPermission]()
			if err != nil {
				t.Fatal(err)
			}
			if row.ID == a.ID && (!slices.Equal(grants, shared) || row.Key != a.Key || row.URL != a.URL || row.Accessor != accessor || row.Name != "renamed" || row.Alias != "" || row.Enabled || row.LastError != "HTTP 401" || row.LastErrorCode != "common.unauthenticated") {
				t.Fatalf("direction overwrite: %+v", row)
			}
		}
		if err := store.RemoveRemote(ctx, a.ID); err != nil {
			t.Fatal(err)
		}
		rows, err = store.Mornings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			grants, err := row.SharedChannelPermissions.Decode[[]base.ChannelPermission]()
			if err != nil {
				t.Fatal(err)
			}
			if row.ID == a.ID && (row.Key != "" || len(grants) != 0 || row.URL != "" || row.Enabled || row.LastError != "" || row.LastErrorCode != "" || row.Accessor != accessor) {
				t.Fatalf("remove: %+v", row)
			}
		}
	})
}
