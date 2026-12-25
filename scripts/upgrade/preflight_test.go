package main

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func databaseTar(t *testing.T, home string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "morning.db"))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range []string{"db/morning.db", "db/workflow.db", "files/large-upload"} {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestComposeIdleAndResume runs serially because it sets PATH.
func TestComposeIdleAndResume(t *testing.T) {
	requireUpgrade(t)
	for _, state := range []string{"running", "canceled", "interrupted", "copy-failure", "canceled-context"} {
		t.Run(state, func(t *testing.T) {
			home := fixtureDB(t, `CREATE TABLE agent_session_entries(status TEXT,execution TEXT); INSERT INTO agent_session_entries VALUES('succeeded','{"status":"`+state+`"}')`)
			dir := t.TempDir()
			archive := filepath.Join(dir, "db.tar")
			if err := os.WriteFile(archive, databaseTar(t, home), 0600); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "commands")
			writeTest(t, filepath.Join(dir, "docker"), `#!/bin/sh
set -eu
echo "$1" >> "$PREFLIGHT_LOG"
case "$1" in
compose) echo fixture-container;;
pause|unpause) ;;
cp) if [ "$PREFLIGHT_STATE" = copy-failure ]; then exit 9; fi
    if [ "$PREFLIGHT_STATE" = canceled-context ]; then touch "$PREFLIGHT_STARTED"; exec sleep 30; fi
    case "$2" in *-wal|*-shm) echo "Could not find the file ${2#*:} in container fixture-container" >&2; exit 1;; esac
    cat "$PREFLIGHT_TAR";;
*) exit 90;;
esac
`)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("PREFLIGHT_LOG", log)
			t.Setenv("PREFLIGHT_TAR", archive)
			t.Setenv("PREFLIGHT_STATE", state)
			t.Setenv("PREFLIGHT_STARTED", filepath.Join(dir, "started"))
			o := operation{cfg: config{Mode: "compose", Backend: "sqlite", SQLitePath: "db/morning.db", Home: "/data", State: dir, Project: "fixture", Service: "morning"}, dir: dir}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- o.liveQuiet(ctx) }()
			if state == "canceled-context" {
				ready, stop := context.WithTimeout(t.Context(), 5*time.Second)
				defer stop()
				if err := wait(ready, func() error { _, err := os.Stat(filepath.Join(dir, "started")); return err }); err != nil {
					t.Fatal(err)
				}
				cancel()
			}
			err := <-result
			busy := state == "running" || state == "copy-failure" || state == "canceled-context"
			if (err != nil) != busy {
				t.Fatalf("preflight %s: %v", state, err)
			}
			commands, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(commands), "pause\ncp\n") || !strings.HasSuffix(string(commands), "cp\nunpause\n") {
				t.Fatalf("paused service not resumed: %s", commands)
			}
		})
	}
}

func TestExtractOnlyDatabases(t *testing.T) {
	t.Parallel()
	home := fixtureDB(t, "CREATE TABLE data(id TEXT); INSERT INTO data VALUES('preflight-fixed')")
	dir := t.TempDir()
	if err := extractDatabases(bytes.NewReader(databaseTar(t, home)), dir, "morning.db", "workflow.db"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "morning.db")); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("copied non-database data: %v", files)
	}
	if files[0].Name() != "morning.db" || files[1].Name() != "workflow.db" {
		t.Fatalf("extracted database names = %q, %q, want morning.db, workflow.db", files[0].Name(), files[1].Name())
	}
	for _, name := range []string{"morning.db", "workflow.db"} {
		db, err := sqliteDB(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var id string
		if err := db.QueryRowContext(t.Context(), "SELECT id FROM data").Scan(&id); err != nil || id != "preflight-fixed" {
			t.Fatalf("extracted %s content = %q, want preflight-fixed: %v", name, id, err)
		}
	}
}

// TestCopyDatabaseWAL runs serially because it sets PATH.
func TestCopyDatabaseWAL(t *testing.T) {
	requireUpgrade(t)
	requireIntegration(t)
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	for _, name := range []string{"custom.sqlite3", "custom.sqlite3-wal", "custom.sqlite3-shm"} {
		body := []byte("synthetic bytes for " + name)
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tarFile := filepath.Join(dir, "files.tar")
	if err := os.WriteFile(tarFile, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	writeTest(t, filepath.Join(dir, "docker"), "#!/bin/sh\ncat \"$DATABASE_TAR\"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DATABASE_TAR", tarFile)
	dest := t.TempDir()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		name := "custom.sqlite3" + suffix
		if err := copyDatabase(t.Context(), "fixture", "/data/other/"+name, filepath.Join(dest, name), suffix != ""); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(b) != "synthetic bytes for "+name {
			t.Fatalf("lost %s: %s %v", name, b, err)
		}
	}
}
