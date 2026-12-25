package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureDB(t *testing.T, ddl string) string {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	home := filepath.Join(t.TempDir(), "a b#c%")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "morning.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), ddl); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestSchemaCompatibility(t *testing.T) {
	t.Parallel()
	base := `CREATE TABLE messages(id INTEGER PRIMARY KEY, body TEXT NOT NULL DEFAULT '', n INTEGER CHECK(n>0)); CREATE INDEX partial ON messages(lower(body)) WHERE n>1;`
	before, err := sqliteSnapshot(t.Context(), fixtureDB(t, base), "morning.db")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, ddl string }{
		{"identical", base},
		{"column", strings.ReplaceAll(base, "body TEXT", "body BLOB")},
		{"nullable", strings.ReplaceAll(base, " NOT NULL", "")},
		{"default", strings.ReplaceAll(base, "DEFAULT ''", "DEFAULT 'x'")},
		{"constraint", strings.ReplaceAll(base, "CHECK(n>0)", "CHECK(n>2)")},
		{"partial", strings.ReplaceAll(base, "WHERE n>1", "WHERE n>2")},
		{"expression", strings.ReplaceAll(base, "lower(body)", "upper(body)")},
		{"table", base + " CREATE TABLE extra(id TEXT);"},
	} {
		t.Run(change.name, func(t *testing.T) {
			after, err := sqliteSnapshot(t.Context(), fixtureDB(t, change.ddl), "morning.db")
			if err != nil {
				t.Fatal(err)
			}
			err = compatible(before, after)
			if (err == nil) != (change.name == "identical") {
				t.Fatalf("compatibility %s: %v", change.name, err)
			}
		})
	}
}

func TestBacklog(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"outbox", "outbox_targets", "runs", "step_runs", "tool_calls", "agent_session_entries"} {
		for _, state := range []string{"running", "pending", "scheduled", "draft", "done"} {
			t.Run(table+"/"+state, func(t *testing.T) {
				home := fixtureDB(t, "CREATE TABLE "+table+"(status TEXT, execution TEXT); INSERT INTO "+table+"(status) VALUES('"+state+"')")
				s, err := sqliteSnapshot(t.Context(), home, "morning.db")
				if err != nil {
					t.Fatal(err)
				}
				busy := state == "running" || state == "pending" && (table == "outbox" || table == "step_runs" || table == "agent_session_entries") || state == "scheduled" && table == "outbox"
				if (s.quiet() != nil) != busy {
					t.Fatalf("backlog decision %s/%s, want busy=%v", table, state, busy)
				}
			})
		}
	}
}

func TestLiveAgentReceipt(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"running", "canceled", "succeeded", "interrupted"} {
		t.Run(state, func(t *testing.T) {
			home := fixtureDB(t, `CREATE TABLE agent_session_entries(status TEXT,execution TEXT); INSERT INTO agent_session_entries VALUES('succeeded','{"status":"`+state+`"}')`)
			if err := sqliteIdle(t.Context(), home, []string{"morning.db"}); (err != nil) != (state == "running") {
				t.Fatalf("live receipt %s: %v", state, err)
			}
		})
	}
}

func TestCorruptDatabaseRefused(t *testing.T) {
	t.Parallel()
	requireIntegration(t)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "morning.db"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := sqliteSnapshot(t.Context(), home, "morning.db"); err == nil {
		t.Fatal("corrupt restore passed")
	}
}

func TestIntegrityViolation(t *testing.T) {
	t.Parallel()
	home := fixtureDB(t, "CREATE TABLE checked(n INTEGER CHECK(n>0)); PRAGMA ignore_check_constraints=ON; INSERT INTO checked VALUES(-1)")
	if _, err := sqliteSnapshot(t.Context(), home, "morning.db"); err == nil {
		t.Fatal("CHECK-violating restore accepted without integrity validation")
	}
}
