package db_test

import (
	"testing"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// runBackupStore exercises Channel storage in its owning backup schema, independently of morning chat tables.
func runBackupStore(t *testing.T, test func(*testing.T, *db.Store, *database.Handle)) {
	t.Helper()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := db.InitBackup(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		test(t, db.New(h), h)
	})
}
