// Package databasetest provides neutral SQLite/PostgreSQL test templates and empty databases.
// Consumers declare all migrations and seeds in Main; RunConfig always starts with an empty database.
// PostgreSQL accepts only explicitly configured *_test DSNs; tests skip when unconfigured and not required.
// This package is for tests and test helpers only, never application runtime paths, and reads no application configuration.
package databasetest

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// EnvDSN names the environment variable holding the test-only PostgreSQL connection string in URL or key=value form.
	EnvDSN = "MORNING_TEST_POSTGRES_DSN"
	// EnvRequire set to 1 makes a missing DSN fail instead of skip; otherwise a missing DSN skips by default.
	EnvRequire = "MORNING_TEST_REQUIRE_POSTGRES"
)

// Decision is the test helper's handling of the current PostgreSQL test configuration.
type Decision uint8

const (
	// Run means configuration is valid and the test should connect to PostgreSQL.
	Run Decision = iota
	// Skip means no DSN is configured and execution is not required, so the test should skip.
	Skip
	// Fail means the test must fail: required execution lacks a DSN, or the DSN is unusable.
	Fail
)

// String makes test failure messages state the decision directly.
func (d Decision) String() string {
	switch d {
	case Run:
		return "run"
	case Skip:
		return "skip"
	case Fail:
		return "fail"
	}
	return "unknown"
}

// Resolve determines whether the PostgreSQL test DSN is usable without connecting. The returned DSN is for connecting only;
// errors omit the original DSN, which may contain passwords, and are safe to print:
//   - Empty DSN: Fail when required, otherwise Skip.
//   - Unparseable as URL or key=value: Fail.
//   - Database name without the _test suffix: Fail, preventing tests from creating tables in shared databases.
func Resolve(dsn string, require bool) (string, Decision, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		if require {
			return "", Fail, errors.New(EnvDSN + " is required but empty: point it at an isolated *_test database")
		}
		return "", Skip, nil
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return "", Fail, errors.New(EnvDSN + " is not a valid PostgreSQL URL or key=value connection string")
	}
	if !strings.HasSuffix(cfg.Database, "_test") {
		return "", Fail, errors.New("PostgreSQL test database name must end in _test")
	}
	return dsn, Run, nil
}

// PostgresDSN returns a usable PostgreSQL test DSN; it skips the test when unconfigured and not required,
// and fails when required but missing or unusable. Errors omit the original DSN.
func PostgresDSN(t testing.TB) string {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	dsn, decision, err := Resolve(os.Getenv(EnvDSN), os.Getenv(EnvRequire) == "1")
	switch decision {
	case Skip:
		t.Skipf("%s not configured; set it to an isolated *_test database, or set %s=1 to require PostgreSQL", EnvDSN, EnvRequire)
	case Fail:
		t.Fatal(err)
	}
	return dsn
}

// PostgresSchema creates a random schema in the *_test database selected by PostgresDSN,
// returns a DSN with search_path pointing to it, and deletes the schema when the test ends.
func PostgresSchema(t testing.TB) string {
	t.Helper()
	return schemaFor(t, PostgresDSN(t))
}

// schemaFor creates a random schema in the *_test database at dsn and returns an isolated DSN;
// each test has its own schema, and cleanup failures are reported through t.Error rather than silently ignored.
// It is unexported: database name validation lives only in Resolve, so callers must obtain a validated DSN through PostgresDSN,
// preventing arbitrary external DSNs from bypassing the *_test check to create schemas.
func schemaFor(t testing.TB, dsn string) string {
	t.Helper()
	schema := "morningtest_" + strings.ToLower(rand.Text())
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatalf("connect to PostgreSQL test database: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `CREATE SCHEMA "`+schema+`"`); err != nil {
		_ = conn.Close(context.Background())
		t.Fatalf("create PostgreSQL test schema: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, `DROP SCHEMA "`+schema+`" CASCADE`); err != nil {
			t.Error("drop PostgreSQL test schema:", err)
		}
		if err := conn.Close(context.Background()); err != nil {
			t.Error("close PostgreSQL test connection:", err)
		}
	})
	isolated, err := withSearchPath(dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	return isolated
}

// withSearchPath returns a DSN that defaults to schema after connecting, preserving existing parameters in both URL and key=value forms.
// Only postgres:// and postgresql:// prefixes select URL handling; key=value input containing :// in a parameter value
// (such as application_name=https://example) must still append in key=value form instead of being rewritten as a URL.
func withSearchPath(dsn, schema string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", errors.New(EnvDSN + " is not a valid PostgreSQL URL")
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	return dsn + " search_path=" + schema, nil
}
