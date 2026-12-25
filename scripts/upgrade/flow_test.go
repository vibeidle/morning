package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// postgresTestDatabase isolates restore tests from schemas that other packages use concurrently.
func postgresTestDatabase(t *testing.T) string {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	dsn := databasetest.PostgresDSN(t)
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	databaseName := "upgrade_" + strings.ToLower(rand.Text()) + "_test"
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+quoteID(databaseName)); err != nil {
		admin.Close()
		t.Fatalf("create isolated restore-check database in testenv: %v", err)
	}
	t.Cleanup(func() {
		defer admin.Close()
		if _, err := admin.Exec("DROP DATABASE " + quoteID(databaseName)); err != nil {
			t.Error(err)
		}
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + databaseName
		return u.String()
	}
	return dsn + " dbname=" + databaseName
}

func TestPostgresRestoreEmpty(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	dsn := postgresTestDatabase(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := emptyPostgres(t.Context(), dsn); err != nil {
		t.Fatalf("dedicated testenv database must start empty: %v", err)
	}
	name := quoteID("upgrade_empty_probe")
	for _, tc := range []struct{ name, create, drop string }{
		{"table", "CREATE TABLE public." + name + "(id text)", "DROP TABLE public." + name},
		{"type", "CREATE TYPE public." + name + " AS ENUM ('synthetic')", "DROP TYPE public." + name},
		{"function", "CREATE FUNCTION public." + name + "() RETURNS integer LANGUAGE sql AS 'SELECT 1'", "DROP FUNCTION public." + name + "()"},
		{"schema", "CREATE SCHEMA " + name, "DROP SCHEMA " + name},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(t.Context(), tc.create); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := db.Exec(tc.drop); err != nil {
					t.Error(err)
				}
			})
			if err := emptyPostgres(t.Context(), dsn); err == nil || !strings.Contains(err.Error(), "not empty") {
				t.Fatalf("nonempty scratch %s accepted: %v", tc.name, err)
			}
		})
	}
	if err := emptyPostgres(t.Context(), dsn); err != nil {
		t.Fatalf("scratch remained blocked after owned objects were removed: %v", err)
	}
}

// TestPostgresBackupRestore runs serially because it sets UPGRADE_RESTORE_SOURCE.
func TestPostgresBackupRestore(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	databasetest.PostgresDSN(t)
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("PostgreSQL backup/restore test requires %s from PostgreSQL 18 on PATH", tool)
		}
	}
	for _, namespace := range []string{"public", "Upgrade.*Scope"} {
		t.Run(namespace, func(t *testing.T) {
			source, scratch := postgresTestDatabase(t), postgresTestDatabase(t)
			source = postgresSearchPath(t, source, quoteID(namespace))
			t.Setenv("UPGRADE_RESTORE_SOURCE", source)
			t.Setenv("UPGRADE_RESTORE_SCRATCH", scratch)
			db, err := sql.Open("pgx", source)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if namespace != "public" {
				if _, err := db.ExecContext(t.Context(), "CREATE SCHEMA "+quoteID(namespace)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.ExecContext(t.Context(), `CREATE SCHEMA unrelated; CREATE TABLE unrelated.outbox(status text); INSERT INTO unrelated.outbox VALUES('running')`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), `CREATE TABLE channels(id TEXT); CREATE TABLE messages(id INTEGER PRIMARY KEY, content TEXT); INSERT INTO messages VALUES(7, 'synthetic restore content')`); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			uploadSQLite(t, home)
			writeTest(t, filepath.Join(home, "files", "opaque.db"), "ordinary attachment, not SQLite")
			o := operation{cfg: config{Backend: "postgres", PostgresEnv: "UPGRADE_RESTORE_SOURCE", RestoreEnv: "UPGRADE_RESTORE_SCRATCH"}, dir: t.TempDir()}
			if err := o.backupVerify(t.Context(), home); err != nil {
				t.Fatal(err)
			}
			restored, err := sql.Open("pgx", scratch)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			var content string
			if err := restored.QueryRowContext(t.Context(), "SELECT content FROM "+quoteID(namespace)+".messages WHERE id=7").Scan(&content); err != nil {
				t.Fatal(err)
			}
			var unrelated bool
			if err := restored.QueryRowContext(t.Context(), "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname='unrelated')").Scan(&unrelated); err != nil {
				t.Fatal(err)
			}
			if unrelated {
				t.Fatal("backup restored a schema outside the deployment")
			}
			if content != "synthetic restore content" {
				t.Fatalf("restored content differs from fixed source sample: %q", content)
			}
			if got := readEntryFile(t, filepath.Join(o.dir, "restore-check", "files", "opaque.db")); got != "ordinary attachment, not SQLite" {
				t.Fatalf("PG file restore lost opaque attachment: %q", got)
			}
			o.dir = t.TempDir()
			if err := o.backupVerify(t.Context(), home); err == nil || !strings.Contains(err.Error(), "not empty") {
				t.Fatalf("nonempty scratch accepted: %v", err)
			}
			t.Setenv(o.cfg.RestoreEnv, source)
			o.dir = t.TempDir()
			if err := o.backupVerify(t.Context(), home); err == nil || !strings.Contains(err.Error(), "production DSN") {
				t.Fatalf("same database accepted: %v", err)
			}
		})
	}
}

func TestPostgresSchema(t *testing.T) {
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
	base := `CREATE TABLE probe(id bigint PRIMARY KEY, body text NOT NULL DEFAULT '', n integer CHECK(n>0)); CREATE INDEX partial ON probe(lower(body)) WHERE n>1; INSERT INTO probe VALUES(1,'synthetic',2)`
	if _, err := db.ExecContext(t.Context(), base); err != nil {
		t.Fatal(err)
	}
	before, err := postgresSnapshot(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	identical, err := postgresSnapshot(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := compatible(before, identical); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, apply, undo string }{
		{"type", `ALTER TABLE probe ALTER COLUMN body TYPE varchar(50)`, `ALTER TABLE probe ALTER COLUMN body TYPE text`},
		{"nullable", `ALTER TABLE probe ALTER COLUMN body DROP NOT NULL`, `ALTER TABLE probe ALTER COLUMN body SET NOT NULL`},
		{"default", `ALTER TABLE probe ALTER COLUMN body SET DEFAULT 'changed'`, `ALTER TABLE probe ALTER COLUMN body SET DEFAULT ''`},
		{"constraint", `ALTER TABLE probe DROP CONSTRAINT probe_n_check`, `ALTER TABLE probe ADD CONSTRAINT probe_n_check CHECK(n>0)`},
		{"partial", `DROP INDEX partial; CREATE INDEX partial ON probe(lower(body)) WHERE n>2`, `DROP INDEX partial; CREATE INDEX partial ON probe(lower(body)) WHERE n>1`},
		{"expression", `DROP INDEX partial; CREATE INDEX partial ON probe(upper(body)) WHERE n>1`, `DROP INDEX partial; CREATE INDEX partial ON probe(lower(body)) WHERE n>1`},
		{"table", `CREATE TABLE extra(id text)`, `DROP TABLE extra`},
	} {
		t.Run(change.name, func(t *testing.T) {
			if _, err := db.ExecContext(t.Context(), change.apply); err != nil {
				t.Fatal(err)
			}
			after, err := postgresSnapshot(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			if err := compatible(before, after); err == nil {
				t.Fatalf("PostgreSQL %s schema change accepted", change.name)
			}
			if _, err := db.ExecContext(t.Context(), change.undo); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("agent-receipt", func(t *testing.T) {
		if _, err := db.ExecContext(t.Context(), `CREATE TABLE agent_session_entries(status text, execution json); INSERT INTO agent_session_entries VALUES('succeeded','{"status":"running"}')`); err != nil {
			t.Fatal(err)
		}
		s, err := postgresSnapshot(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.quiet(); err == nil {
			t.Fatal("PostgreSQL running execution receipt accepted")
		}
		if _, err := db.ExecContext(t.Context(), `UPDATE agent_session_entries SET execution='{"status":"canceled"}'`); err != nil {
			t.Fatal(err)
		}
		s, err = postgresSnapshot(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.quiet(); err != nil {
			t.Fatalf("canceled receipt blocked: %v", err)
		}
	})
}

func TestInstallAndStop(t *testing.T) {
	requireUpgrade(t)
	t.Parallel()
	requireIntegration(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "morning")
	writeTest(t, bin, "old binary")
	assets := releaseFixture(t, "v2.0.0")
	o := operation{cfg: config{Mode: "binary", Binary: bin, Stop: []string{"true"}}, dir: assets}
	if err := copyFile(bin, filepath.Join(assets, "previous-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := o.install(false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(bin); err != nil || !strings.Contains(string(b), "v2.0.0") {
		t.Fatalf("new binary not installed: %s %v", b, err)
	}
	if err := o.install(true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(bin); err != nil || string(b) != "old binary" {
		t.Fatalf("old binary not restored: %s %v", b, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"code":0,"data":{"status":"ok"}}`)) }))
	defer server.Close()
	a, err := newAPI(config{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	o.api = a
	if err := o.lifecycle(t.Context(), false); err == nil {
		t.Fatal("stop command returned success but running service accepted")
	}
	server.Close()
	if err := o.lifecycle(t.Context(), false); err != nil {
		t.Fatal(err)
	}
}

func TestRollbackCurrentSchema(t *testing.T) {
	requireUpgrade(t)
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "db"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"morning", "workflow"} {
		db, err := sql.Open("sqlite", filepath.Join(home, "db", name+".db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "CREATE TABLE channels(id TEXT); CREATE TABLE messages(id TEXT)"); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "morning")
	writeTest(t, bin, "#!/bin/sh\necho 'morning version v2.0.0 go1.27 test/test'")
	writeTest(t, filepath.Join(dir, "previous-binary"), "previous version must not be installed")
	o := operation{cfg: config{Mode: "binary", Binary: bin, Home: home, Backend: "sqlite", SQLitePath: "db/morning.db", Stop: []string{"true"}, Start: []string{"false"}, TimeoutSeconds: 10}, dir: dir}
	var err error
	o.rec.Before, err = o.snapshot(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	o.rec.After = o.rec.Before
	o.rec.NewVersion = "v2.0.0"
	o.rec.Phase = "upgraded"
	o.rec.OldBinaryHash, err = fileHash(filepath.Join(dir, "previous-binary"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "db", "morning.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "ALTER TABLE messages ADD COLUMN incompatible TEXT"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	a, err := newAPI(config{URL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	o.api = a
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = o.rollback(ctx)
	if err == nil || !strings.Contains(err.Error(), "rollback refused: schema changed") {
		t.Fatalf("live schema drift accepted: %v", err)
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "v2.0.0") {
		t.Fatal("incompatible rollback replaced the installed binary")
	}
}

func TestRollbackArtifactGuard(t *testing.T) {
	requireUpgrade(t)
	t.Parallel()
	requireIntegration(t)
	for _, kind := range []string{"valid", "wrong-version", "changed-backup"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "morning")
			version := "v2.0.0"
			if kind == "wrong-version" {
				version = "v3.0.0"
			}
			writeTest(t, bin, "#!/bin/sh\necho 'morning version "+version+" go1.27 test/test'")
			writeTest(t, filepath.Join(dir, "previous-binary"), "original")
			marker := filepath.Join(dir, "stopped")
			stop := filepath.Join(dir, "stop")
			writeTest(t, stop, "#!/bin/sh\ntouch '"+marker+"'\nexit 9\n")
			o := operation{cfg: config{Mode: "binary", Binary: bin, Stop: []string{stop}}, dir: dir, rec: record{Phase: "upgraded", NewVersion: "v2.0.0", Before: snapshot{Schema: map[string]string{"table": "original"}}}}
			var err error
			o.rec.OldBinaryHash, err = fileHash(filepath.Join(dir, "previous-binary"))
			if err != nil {
				t.Fatal(err)
			}
			if kind == "changed-backup" {
				writeTest(t, filepath.Join(dir, "previous-binary"), "modified")
			}
			o.api, err = newAPI(config{URL: "http://127.0.0.1:1"})
			if err != nil {
				t.Fatal(err)
			}
			if err := o.rollback(t.Context()); err == nil {
				t.Fatal("wrong artifact accepted")
			}
			if kind == "valid" {
				if _, err := os.Stat(marker); err != nil {
					t.Fatalf("valid artifact did not reach service stop: %v", err)
				}
				return
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("artifact guard allowed service stop: %v", err)
			}
		})
	}
}
