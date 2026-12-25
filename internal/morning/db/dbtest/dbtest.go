// Package dbtest provides morning Store fixtures; consumers explicitly declare initialization through databasetest.Main.
package dbtest

import (
	"database/sql"
	"net/url"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqlite"
)

// ReadConnection pins an independent observer without consuming the SQLite writer connection.
func ReadConnection(t *testing.T, handle *database.Handle) *sql.Conn {
	t.Helper()
	pool, err := handle.Read().DB()
	if err != nil {
		t.Fatal(err)
	}
	if handle.Backend() == database.SQLite {
		var path string
		if err := pool.QueryRowContext(t.Context(), `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
			t.Fatal(err)
		}
		dsn, err := sqlite.FileURI(path, url.Values{"mode": {"ro"}})
		if err != nil {
			t.Fatal(err)
		}
		pool, err = sql.Open(sqlite.DriverName, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := pool.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	conn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	return conn
}

// Run executes the same morning Store scenario on two isolated backends.
func Run(t *testing.T, test func(*testing.T, *db.Store, *database.Handle)) {
	t.Helper()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		store := db.New(h)
		SeedWorkspaceDirectories(t, store)
		test(t, store, h)
	})
}

// SeedWorkspaceDirectories creates the ordinary folders shared by existing workspace fixtures.
func SeedWorkspaceDirectories(t *testing.T, store *db.Store) {
	t.Helper()
	if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
		for _, name := range []string{"/data", "/topic", "/session"} {
			if _, err := tx.EnsureDirectory(name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal("seed ordinary workspace fixture directories:", err)
	}
}

// RunSQLite executes SQLite-only scenarios and provides no PostgreSQL coverage.
func RunSQLite(t *testing.T, test func(*testing.T, *db.Store, *database.Handle)) {
	t.Helper()
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		store := db.New(h)
		SeedWorkspaceDirectories(t, store)
		test(t, store, h)
	})
}

// RunEmpty executes consumer-declared migrations and seeds from an empty database before handing it to the scenario.
func RunEmpty(t *testing.T, test func(*testing.T, *db.Store, *database.Handle)) {
	t.Helper()
	databasetest.RunEmpty(t, func(t *testing.T, h *database.Handle) { test(t, db.New(h), h) })
}
