package main

import (
	"bytes"
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage/local"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func makeSQLite(t *testing.T, path, ddl string) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), ddl); err != nil {
		t.Fatal(err)
	}
}

func uploadSQLite(t *testing.T, home string) string {
	t.Helper()
	attachment := fixtureDB(t, "CREATE TABLE notes(id INTEGER PRIMARY KEY, content TEXT); INSERT INTO notes VALUES(1, 'ordinary note')")
	content, err := os.ReadFile(filepath.Join(attachment, "morning.db"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := local.New("local", conf.LocalConfig{BasePath: filepath.Join(home, "files")})
	if err != nil {
		t.Fatal(err)
	}
	f := model.File{ID: base.NewFileID(), Name: "notes.sqlite3", Ext: ".sqlite3"}
	if err := store.Upload(t.Context(), f.ObjectID(), "application/octet-stream", bytes.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	return filepath.Join("files", f.ObjectID())
}

func TestUploadedSQLiteIsNotApplicationSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	home := fixtureDB(t, "CREATE TABLE channels(id TEXT); CREATE TABLE messages(id TEXT PRIMARY KEY)")
	if err := os.Mkdir(filepath.Join(home, "db"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "db", "workflow.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE runs(status TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	o := operation{cfg: config{Backend: "sqlite", SQLitePath: "morning.db"}}
	before, err := o.snapshot(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}

	uploadSQLite(t, home)
	after, err := o.snapshot(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	if err := compatible(before, after); err != nil {
		t.Fatalf("ordinary attachment changed application schema despite unchanged morning databases: %v", err)
	}
}

// TestManagedDatabaseScope runs serially because it sets UPGRADE_SCOPE_PG.
func TestManagedDatabaseScope(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			home := t.TempDir()
			o := operation{cfg: config{Backend: backend, SQLitePath: "custom/main.data", PostgresEnv: "UPGRADE_SCOPE_PG"}, dir: t.TempDir()}
			channel, disabled, absent, unrelated := base.NewChannelID(), base.NewChannelID(), base.NewChannelID(), base.NewChannelID()
			ddl := "CREATE TABLE channels(id TEXT, message_backup_enabled BOOLEAN); INSERT INTO channels VALUES('" + string(channel) + "', true), ('" + string(disabled) + "', false), ('" + string(absent) + "', false)"
			if backend == "sqlite" {
				makeSQLite(t, filepath.Join(home, o.cfg.SQLitePath), ddl)
				makeSQLite(t, filepath.Join(home, "db/workflow.db"), "CREATE TABLE runs(status TEXT)")
			} else {
				dsn := databasetest.PostgresSchema(t)
				t.Setenv(o.cfg.PostgresEnv, dsn)
				db, err := sql.Open("pgx", dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err := db.ExecContext(t.Context(), ddl); err != nil {
					t.Fatal(err)
				}
				makeSQLite(t, filepath.Join(home, "db/workflow.db"), "CREATE TABLE runs(status TEXT); INSERT INTO runs VALUES('running')")
			}
			for _, id := range []base.ChannelID{channel, disabled} {
				makeSQLite(t, filepath.Join(home, "backup", string(id), "db/backup.db"), "CREATE TABLE messages(content TEXT); INSERT INTO messages VALUES('saved message')")
			}
			before, err := o.snapshot(t.Context(), home)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []base.ChannelID{channel, disabled} {
				if before.Counts[filepath.Join("backup", string(id), "db/backup.db")+":messages"] != 1 {
					t.Fatalf("managed Channel backup omitted: %s", id)
				}
			}
			uploadSQLite(t, home)
			writeTest(t, filepath.Join(home, "files", "opaque.db"), "not a database")
			makeSQLite(t, filepath.Join(home, "backup", string(channel), "files", "notes.data"), "CREATE TABLE runs(status TEXT); INSERT INTO runs VALUES('running')")
			makeSQLite(t, filepath.Join(home, "backup", string(unrelated), "db/backup.db"), "CREATE TABLE runs(status TEXT); INSERT INTO runs VALUES('running')")
			after, err := o.snapshot(t.Context(), home)
			if err != nil {
				t.Fatalf("opaque attachment was inspected as a database: %v", err)
			}
			if err := compatible(before, after); err != nil || !maps.Equal(before.Counts, after.Counts) || after.quiet() != nil {
				t.Fatalf("attachment or unregistered directory entered application state: %v counts=%v busy=%v", err, after.Counts, after.Busy)
			}
			paths, err := o.sqlitePaths(t.Context(), home)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				t.Run(path, func(t *testing.T) {
					makeSQLite(t, filepath.Join(home, path), "CREATE TABLE incompatible(id TEXT)")
					changed, err := o.snapshot(t.Context(), home)
					if err != nil {
						t.Fatal(err)
					}
					if err := compatible(before, changed); err == nil || !strings.Contains(err.Error(), path+":table:incompatible") {
						t.Fatalf("real managed schema change was accepted: %v", err)
					}
					makeSQLite(t, filepath.Join(home, path), "DROP TABLE incompatible")
				})
			}
			if backend == "sqlite" {
				if err := o.backupVerify(t.Context(), home); err != nil {
					t.Fatalf("opaque .db attachment blocked full restore verification: %v", err)
				}
				original, err := hashes(home)
				if err != nil {
					t.Fatal(err)
				}
				restored, err := hashes(filepath.Join(o.dir, "restore-check"))
				if err != nil || !maps.Equal(original, restored) {
					t.Fatalf("full file restore omitted opaque files: %v", err)
				}
			}
		})
	}
}
