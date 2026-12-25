package main

import (
	"database/sql"
	"fmt"
	"maps"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// postgresSearchPath uses options because pgx and libpq both accept it, while libpq rejects a search_path key.
func postgresSearchPath(t *testing.T, dsn, path string) string {
	t.Helper()
	options := "-csearch_path=" + path
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("options", options)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " options='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(options) + "'"
}

// TestPostgresDeploymentScope runs serially because it sets UPGRADE_SCOPE_PG.
func TestPostgresDeploymentScope(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	dsn := databasetest.PostgresSchema(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var namespace string
	if err := db.QueryRowContext(t.Context(), "SELECT current_schema()").Scan(&namespace); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `CREATE TABLE channels(id text); CREATE TABLE messages(id integer); INSERT INTO messages VALUES(7); CREATE TABLE outbox(status text); INSERT INTO outbox VALUES('done')`); err != nil {
		t.Fatal(err)
	}
	o := operation{cfg: config{Backend: "postgres", PostgresEnv: "UPGRADE_SCOPE_PG"}}
	t.Setenv(o.cfg.PostgresEnv, dsn)
	home := t.TempDir()
	before, err := o.snapshot(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	key := "postgres:" + namespace + ":messages"
	if before.Counts[key] != 1 || before.Schema["postgres:relation:"+namespace+".messages"] == "" {
		t.Fatalf("deployment table missing from snapshot: %+v", before)
	}
	unrelated, err := sql.Open("pgx", databasetest.PostgresSchema(t))
	if err != nil {
		t.Fatal(err)
	}
	defer unrelated.Close()
	for _, change := range []struct{ name, sql string }{
		{"create", `CREATE TABLE messages(id integer); INSERT INTO messages VALUES(99); CREATE TABLE outbox(status text); INSERT INTO outbox VALUES('running')`},
		{"alter", `ALTER TABLE messages ADD COLUMN body text; INSERT INTO messages VALUES(100, 'unrelated')`},
		{"drop", `DROP TABLE messages; DROP TABLE outbox`},
	} {
		t.Run(change.name, func(t *testing.T) {
			if _, err := unrelated.ExecContext(t.Context(), change.sql); err != nil {
				t.Fatal(err)
			}
			after, err := o.snapshot(t.Context(), home)
			if err != nil {
				t.Fatal(err)
			}
			if err := compatible(before, after); err != nil || !maps.Equal(before.Counts, after.Counts) || !maps.Equal(before.Busy, after.Busy) {
				t.Fatalf("unrelated schema changed deployment snapshot: %v counts=%v busy=%v", err, after.Counts, after.Busy)
			}
			if err := o.liveQuiet(t.Context()); err != nil {
				t.Fatalf("unrelated work blocked deployment preflight: %v", err)
			}
		})
	}
	if _, err := db.ExecContext(t.Context(), `ALTER TABLE messages ADD COLUMN body text; INSERT INTO messages VALUES(8, 'owned'); UPDATE outbox SET status='running'`); err != nil {
		t.Fatal(err)
	}
	changed, err := o.snapshot(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	if err := compatible(before, changed); err == nil || !strings.Contains(err.Error(), namespace+".messages.body") {
		t.Fatalf("owned schema change accepted: %v", err)
	}
	if changed.Counts[key] != 2 || preservedCounts(before, changed) == nil {
		t.Fatalf("owned inventory change ignored: %v", changed.Counts)
	}
	if changed.Busy["postgres:"+namespace+":outbox"] != 1 || changed.quiet() == nil || o.liveQuiet(t.Context()) == nil {
		t.Fatalf("owned in-flight work accepted: %v", changed.Busy)
	}
}

func TestPostgresCurrentSchema(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDatabase(t)
	if got, err := postgresCurrentSchema(t.Context(), dsn); err != nil || got != "public" {
		t.Fatalf("default schema = %q, %v", got, err)
	}
	if got, err := postgresCurrentSchema(t.Context(), postgresSearchPath(t, dsn, "upgrade_missing_schema,public")); err != nil || got != "public" {
		t.Fatalf("effective schema with a missing search_path entry = %q, %v", got, err)
	}
	if _, err := postgresSnapshot(t.Context(), postgresSearchPath(t, dsn, "upgrade_missing_schema")); err == nil || !strings.Contains(err.Error(), "no effective schema") {
		t.Fatalf("missing schema accepted: %v", err)
	}
}

func TestPostgresQueryDiagnostic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	dsn := databasetest.PostgresSchema(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE outbox(id integer)"); err != nil {
		t.Fatal(err)
	}
	_, err = postgresSnapshot(t.Context(), dsn)
	if err == nil || err.Error() != `PostgreSQL query failed (SQLSTATE 42703): column "status" does not exist` {
		t.Fatalf("busy-query error lost its SQLSTATE/server message: %v", err)
	}
}

func TestPostgresErrorDiagnostic(t *testing.T) {
	t.Parallel()
	pg := &pgconn.PgError{Code: "42P01", Message: `relation "missing_table" does not exist`, Detail: "private detail"}
	err := errorsSafePG(fmt.Errorf("connection private-dsn: %w", pg))
	want := `PostgreSQL query failed (SQLSTATE 42P01): relation "missing_table" does not exist`
	if err == nil || err.Error() != want {
		t.Fatalf("lost PostgreSQL diagnostic or exposed connection detail: %v", err)
	}
	if err := errorsSafePG(fmt.Errorf("connection private-dsn")); err == nil || strings.Contains(err.Error(), "private-dsn") {
		t.Fatalf("connection diagnostic exposed DSN: %v", err)
	}
	if err := errorsSafePG(nil); err != nil {
		t.Fatalf("successful query became an error: %v", err)
	}
}
