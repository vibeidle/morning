package provider_test

import (
	"bufio"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/pkg/database/sqlite"
)

func openWAL(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn, err := sqlite.FileURI(path, url.Values{
		"_pragma": {"journal_mode(WAL)", "busy_timeout(3000)"},
	})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

type entrySnap struct {
	name  string
	size  int64
	mtime int64
	data  string
}

func directoryState(t *testing.T, dir string) []entrySnap {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]entrySnap, 0, len(entries))
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		raw, _ := os.ReadFile(p)
		out = append(out, entrySnap{name: e.Name(), size: info.Size(), mtime: info.ModTime().UnixNano(), data: string(raw)})
	}
	slices.SortFunc(out, func(a, b entrySnap) int { return strings.Compare(a.name, b.name) })
	return out
}

func equalState(a, b []entrySnap) bool {
	return slices.Equal(a, b)
}

// TestReadOnlyWriterLifecycle verifies M4 across all 3 SQLite states:
// closed DB (no -wal -> immutable=1), active WAL (via morning_source_readonly VFS), and post-exit.
// Zero sidecar files may ever be created or modified in the source directory!
func TestReadOnlyWriterLifecycle(t *testing.T) {
	if path := os.Getenv("MORNING_SOURCE_WRITER_TEST"); path != "" {
		db := openWAL(t, path)
		if _, err := db.Exec("CREATE TABLE IF NOT EXISTS value(text); INSERT INTO value VALUES ('committed')"); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("MORNING_SOURCE_WRITER_HANDSHAKE") == "1" {
			fmt.Println("ready")
			input := bufio.NewScanner(os.Stdin)
			if !input.Scan() {
				t.Fatal("writer handshake missing")
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	root := t.TempDir()
	path := filepath.Join(root, "source.sqlite")
	writer := func() *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestReadOnlyWriterLifecycle$")
		cmd.Env = append(os.Environ(), "MORNING_SOURCE_WRITER_TEST="+path)
		return cmd
	}
	if out, err := writer().CombinedOutput(); err != nil {
		t.Fatalf("writer: %s %v", out, err)
	}

	for range 4 {
		before := directoryState(t, root)
		dbClosed, done, err := provider.OpenReadOnly(t.Context(), path)
		if err != nil {
			t.Fatalf("closed DB immutable=1 read failed: %v", err)
		}
		var nClosed int
		if err := dbClosed.QueryRow("SELECT count(*) FROM value").Scan(&nClosed); err != nil || nClosed == 0 {
			done()
			t.Fatalf("closed DB query: n=%d err=%v", nClosed, err)
		}
		done()
		if got := directoryState(t, root); !equalState(before, got) {
			t.Fatal("reader created or modified a sidecar on closed DB")
		}

		cmd := writer()
		cmd.Env = append(cmd.Env, "MORNING_SOURCE_WRITER_HANDSHAKE=1")
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(out)
		if !lines.Scan() || strings.TrimSpace(lines.Text()) != "ready" {
			t.Fatal("writer did not become ready")
		}
		active := directoryState(t, root)
		db, done, err := provider.OpenReadOnly(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow("SELECT count(*) FROM value").Scan(&n); err != nil || n == 0 {
			done()
			t.Fatalf("active read: %d %v", n, err)
		}
		done()
		if got := directoryState(t, root); !equalState(active, got) {
			t.Fatal("reader changed active source identity, mtime or bytes")
		}
		_, _ = fmt.Fprintln(in, "close")
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}

		afterWriter := directoryState(t, root)
		dbPost, done, err := provider.OpenReadOnly(t.Context(), path)
		if err != nil {
			t.Fatalf("post-exit read: %v", err)
		}
		_ = dbPost.QueryRow("SELECT count(*) FROM value").Scan(&n)
		done()
		if got := directoryState(t, root); !equalState(afterWriter, got) {
			t.Fatal("reader created or modified sidecars after writer exit")
		}
	}
}

func TestReadOnlyRejectsSourceWrites(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "source.sqlite")
	writer := openWAL(t, path)
	defer writer.Close()
	if _, err := writer.Exec("CREATE TABLE value(text); INSERT INTO value VALUES ('old')"); err != nil {
		t.Fatal(err)
	}
	before := directoryState(t, filepath.Dir(path))
	db, cleanup, err := provider.OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	var seq int
	var name, actual string
	if err := db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &actual); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if actual != want {
		t.Fatalf("source reader opened %q instead of live source %q", actual, path)
	}
	for _, q := range []string{"INSERT INTO value VALUES ('bad')", "PRAGMA query_only=0; INSERT INTO value VALUES ('bad')", "PRAGMA wal_checkpoint(TRUNCATE)"} {
		_, _ = db.Exec(q)
	}
	var text string
	if err := db.QueryRow("SELECT text FROM value").Scan(&text); err != nil || text != "old" {
		t.Fatalf("source=%q %v", text, err)
	}
	cleanup()
	if after := directoryState(t, filepath.Dir(path)); !equalState(before, after) {
		t.Fatalf("read boundary wrote source: %v -> %v", before, after)
	}
}

func TestReadOnlyOrphanWALTempCopy(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	livePath := filepath.Join(t.TempDir(), "live.sqlite")
	writer := openWAL(t, livePath)
	if _, err := writer.Exec("CREATE TABLE items(val TEXT); INSERT INTO items VALUES ('from-wal')"); err != nil {
		t.Fatal(err)
	}
	orphanPath := filepath.Join(srcDir, "orphan.sqlite")
	for _, suf := range []string{"", "-wal"} {
		raw, err := os.ReadFile(livePath + suf)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(orphanPath+suf, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = writer.Close()

	before := directoryState(t, srcDir)
	db, cleanup, err := provider.OpenReadOnly(t.Context(), orphanPath)
	if err != nil {
		t.Fatalf("OpenReadOnly orphan WAL: %v", err)
	}
	var val string
	if err := db.QueryRow("SELECT val FROM items").Scan(&val); err != nil || val != "from-wal" {
		cleanup()
		t.Fatalf("orphan WAL query got %q, err=%v", val, err)
	}
	var seq int
	var name, actual string
	_ = db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &actual)
	tmpDir := filepath.Dir(actual)
	cleanup()

	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Fatalf("orphan WAL temp dir %s was not cleaned up", tmpDir)
	}
	if after := directoryState(t, srcDir); !equalState(before, after) {
		t.Fatalf("orphan WAL read mutated source directory")
	}
}
