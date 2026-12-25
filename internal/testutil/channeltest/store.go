package channeltest

import (
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/pkg/database"
)

// Store opens an isolated SQLite store for transport/lifecycle tests.
func Store(t *testing.T) *db.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database")
	}
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "morning.db")
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	s := db.New(h)
	if err := s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}
