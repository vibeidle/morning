package databasetest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database"
)

var processTemplates *templates

// Main owns a test process's templates; TestMain delegates with os.Exit(databasetest.Main(m, initialize)).
// The consumer initializer explicitly supplies all schema migrations and seeds; templates are created lazily by backend and DSN.
// SQLite copies a checkpointed, closed file; PostgreSQL uses CREATE DATABASE TEMPLATE
// without retaining template connections. Without CREATEDB permission, the same initializer runs in each test's isolated schema.
// RunConfig never initializes. Main deletes templates after all test cleanup; cleanup failures fail the process.
// Register service cleanup after Open so services stop before Handle closes and the copy is deleted.
func Main(m *testing.M, initializers ...func(context.Context, *database.Handle) error) int {
	processTemplates = newTemplates(func(ctx context.Context, handle *database.Handle) error {
		for _, initialize := range initializers {
			if err := initialize(ctx, handle); err != nil {
				return err
			}
		}
		return nil
	})
	code := m.Run()
	if err := processTemplates.close(); err != nil {
		fmt.Fprintln(os.Stderr, "databasetest: remove process templates:", err)
		return 1
	}
	return code
}

// Serial marks a top-level test that cannot run in parallel; Go already runs it serially, and the repository guard requires a reason.
func Serial(reason string) {
	if strings.TrimSpace(reason) == "" {
		panic("databasetest.Serial requires a reason")
	}
}

// RunBackends runs the same scenario on SQLite and PostgreSQL, explicitly skipping unconfigured PostgreSQL.
func RunBackends(t *testing.T, test func(*testing.T, *database.Handle)) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	for _, backend := range []database.Backend{database.SQLite, database.PostgreSQL} {
		runOn(t, backend, test)
	}
}

// RunSQLite runs a scenario only on SQLite, for cases that cannot run on PostgreSQL
// (such as synctest bubbles that cannot contain PostgreSQL connections), or confirmed dialect-independent behavior whose domain persistence
// contract has separate tests for both databases. It creates no postgres subtest and is not PostgreSQL coverage evidence;
// transactions, locks, persisted JSON, zero-value replacement, ordering, and restart recovery still use RunBackends.
func RunSQLite(t *testing.T, test func(*testing.T, *database.Handle)) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	runOn(t, database.SQLite, test)
}

// RunEmpty runs Main's declared migrations and seeds in an empty database for each migration test.
func RunEmpty(t *testing.T, test func(*testing.T, *database.Handle)) {
	t.Helper()
	RunConfig(t, func(t *testing.T, cfg database.Config) {
		runHandle(t, cfg, true, test)
	})
}

// RunConfig always provides an empty isolated backend without templates, letting applications open, initialize, and restart it themselves.
func RunConfig(t *testing.T, test func(*testing.T, database.Config)) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	for _, backend := range []database.Backend{database.SQLite, database.PostgreSQL} {
		t.Run(string(backend), func(t *testing.T) {
			test(t, backendConfig(t, backend))
		})
	}
}

// runOn creates a subtest named after a backend and opens an isolated Handle.
func runOn(t *testing.T, backend database.Backend, test func(*testing.T, *database.Handle)) {
	t.Helper()
	t.Run(string(backend), func(t *testing.T) {
		test(t, Open(t, backend))
	})
}

// Open returns an independent template copy owned by t without creating a subtest, for fixtures returning a Store or service.
// Main must declare all migrations needed by the package; register service cleanup after Open.
func Open(t *testing.T, backend database.Backend) *database.Handle {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	if processTemplates == nil {
		t.Fatal("databasetest: add func TestMain(m *testing.M) { os.Exit(databasetest.Main(m)) }")
	}
	var dsn string
	if backend == database.PostgreSQL {
		dsn = PostgresDSN(t)
	}
	snapshot, err := processTemplates.get(backend, dsn)
	if err != nil {
		t.Fatal("initialize database template:", err)
	}
	if snapshot.fallback {
		t.Log("PostgreSQL role lacks CREATEDB; falling back to per-test schema + Migrate")
		return openHandle(t, backendConfig(t, backend), true)
	}
	var path string
	if backend == database.SQLite {
		path = filepath.Join(t.TempDir(), "morning.db")
	}
	cfg, remove, err := snapshot.copy(t.Context(), path)
	if remove != nil {
		t.Cleanup(func() {
			if err := remove(); err != nil {
				t.Error("remove database copy:", err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	return openHandle(t, cfg, false)
}

// backendConfig returns default backend configuration; SQLite uses a temporary test directory and PostgreSQL an isolated schema.
func backendConfig(t *testing.T, backend database.Backend) database.Config {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	cfg := testConfig(backend)
	if backend == database.SQLite {
		cfg.SQLite.Path = filepath.Join(t.TempDir(), "morning.db")
	} else {
		cfg.Postgres.DSN = PostgresSchema(t)
	}
	return cfg
}

// runHandle opens the backend, migrates as needed, and passes it to the test; connections close when the test ends.
func runHandle(t *testing.T, cfg database.Config, migrate bool, test func(*testing.T, *database.Handle)) {
	t.Helper()
	h := openHandle(t, cfg, migrate)
	test(t, h)
}

func openHandle(t *testing.T, cfg database.Config, migrate bool) *database.Handle {
	t.Helper()
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	name := cfg.SQLite.Path
	if cfg.Backend == database.PostgreSQL {
		pg, err := pgx.ParseConfig(cfg.Postgres.DSN)
		if err != nil {
			t.Fatal(err)
		}
		name = pg.Database + "/" + pg.RuntimeParams["search_path"]
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Errorf("close database %s: %v", name, err)
		}
	})
	if migrate {
		if processTemplates == nil {
			t.Fatal("databasetest: RunEmpty requires Main with explicit schema initializers")
		}
		if err := processTemplates.initialize(t.Context(), h); err != nil {
			t.Fatal(err)
		}
	}
	return h
}
