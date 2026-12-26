package schema

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqlite"
	"github.com/vibeidle/morning/pkg/errors"
)

func openRawTestSQLite(t *testing.T, path string, wal bool) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sqlite.RegisterScalarFunctions(); err != nil {
		t.Fatal(err)
	}
	q := url.Values{}
	q.Set("mode", "rwc")
	if wal {
		q.Add("_pragma", "journal_mode(WAL)")
	}
	dsn, err := sqlite.FileURI(path, q)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestInspectSQLiteStates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	st, err := InspectSQLite(t.Context(), SQLiteTarget{Name: "morning.db", Path: filepath.Join(dir, "missing.db")})
	if err != nil || st.Version != 0 {
		t.Fatalf("missing file: state=%+v err=%v, want version 0", st, err)
	}

	emptyPath := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = InspectSQLite(t.Context(), SQLiteTarget{Name: "morning.db", Path: emptyPath})
	if err != nil || st.Version != 0 {
		t.Fatalf("empty file: state=%+v err=%v, want version 0", st, err)
	}

	badPath := filepath.Join(dir, "not-sqlite.db")
	if err := os.WriteFile(badPath, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectSQLite(t.Context(), SQLiteTarget{Name: "morning.db", Path: badPath}); !errors.Is(err, ErrInvalidSchemaState) {
		t.Fatalf("non-sqlite file err = %v, want ErrInvalidSchemaState", err)
	}

	emptyTablesPath := filepath.Join(dir, "legacy-empty-tables.db")
	conn := openRawTestSQLite(t, emptyTablesPath, false)
	if _, err := conn.ExecContext(t.Context(), "CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT);"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	st, err = InspectSQLite(t.Context(), SQLiteTarget{Name: "morning.db", Path: emptyTablesPath})
	if err != nil || st.Version != 1 || st.ObjectCount == 0 {
		t.Fatalf("legacy empty tables: state=%+v err=%v, want version 1 and objects > 0", st, err)
	}

	invalidVerPath := filepath.Join(dir, "invalid-ver.db")
	conn2 := openRawTestSQLite(t, invalidVerPath, false)
	if _, err := conn2.ExecContext(t.Context(), `
		CREATE TABLE schema_meta (id bigint PRIMARY KEY, version bigint NOT NULL, app_version text NOT NULL, schema_hash text NOT NULL, updated_at datetime NOT NULL);
		INSERT INTO schema_meta VALUES (1, 0, 'v0.0.2', 'h', '2026-12-26 00:00:00');
	`); err != nil {
		t.Fatal(err)
	}
	_ = conn2.Close()
	if _, err := InspectSQLite(t.Context(), SQLiteTarget{Name: "morning.db", Path: invalidVerPath}); !errors.Is(err, ErrInvalidSchemaState) {
		t.Fatalf("version 0 row err = %v, want ErrInvalidSchemaState", err)
	}
}

func TestInspectSQLiteReadsUncheckpointedWALVersionWithoutMutation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "morning.db")
	conn := openRawTestSQLite(t, dbPath, true)
	if _, err := conn.ExecContext(t.Context(), "PRAGMA wal_autocheckpoint = 0;"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `
		CREATE TABLE sample (id TEXT PRIMARY KEY);
		CREATE TABLE schema_meta (
			id bigint PRIMARY KEY,
			version bigint NOT NULL,
			app_version text NOT NULL,
			schema_hash text NOT NULL,
			updated_at datetime NOT NULL
		);
		INSERT INTO schema_meta VALUES (1, 99, 'v9.9.9', 'wal-hash', '2026-12-26 00:00:00');
	`); err != nil {
		t.Fatal(err)
	}
	walPath := dbPath + "-wal"
	if info, err := os.Stat(walPath); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty WAL file before simulated crash: info=%v err=%v", info, err)
	}
	mainCopy := filepath.Join(dir, "crashed.db")
	walCopy := mainCopy + "-wal"
	rawMain, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	rawWAL, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainCopy, rawMain, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(walCopy, rawWAL, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	beforeMain := fileSHA256(t, mainCopy)
	beforeWAL := fileSHA256(t, walCopy)

	_, err = PrepareSQLite(
		t.Context(),
		dir,
		[]SQLiteTarget{{Name: "morning.db", Path: mainCopy}},
		CurrentVersion,
		"v0.0.2",
		CurrentHash(database.SQLite),
		zerolog.Nop(),
	)
	if !errors.Is(err, ErrDatabaseTooNew) {
		t.Fatalf("PrepareSQLite() error = %v, want ErrDatabaseTooNew", err)
	}
	report := errors.Describe(err)
	for _, want := range []string{"morning.db", "99", "v9.9.9"} {
		if !strings.Contains(report.Detail, want) {
			t.Fatalf("detail = %q, want %q", report.Detail, want)
		}
	}
	if got := fileSHA256(t, mainCopy); got != beforeMain {
		t.Fatalf("main db mutated on refused downgrade")
	}
	if got := fileSHA256(t, walCopy); got != beforeWAL {
		t.Fatalf("existing -wal mutated on refused downgrade")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "backups")); !os.IsNotExist(statErr) {
		t.Fatalf("backups dir created on refused downgrade: %v", statErr)
	}
}

func TestBackupFailureOnSecondDatabaseCleansUpAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	morningPath := filepath.Join(dir, "db", "morning.db")
	workflowPath := filepath.Join(dir, "db", "workflow.db")
	c1 := openRawTestSQLite(t, morningPath, false)
	if _, err := c1.ExecContext(t.Context(), "CREATE TABLE t1 (id TEXT PRIMARY KEY);"); err != nil {
		t.Fatal(err)
	}
	_ = c1.Close()
	c2 := openRawTestSQLite(t, workflowPath, false)
	if _, err := c2.ExecContext(t.Context(), "CREATE TABLE t2 (id TEXT PRIMARY KEY);"); err != nil {
		t.Fatal(err)
	}
	_ = c2.Close()

	prev := vacuumSQLite
	t.Cleanup(func() { vacuumSQLite = prev })
	calls := 0
	vacuumSQLite = func(ctx context.Context, conn *sql.DB, destPath string) error {
		calls++
		if calls == 2 {
			return fmt.Errorf("simulated disk full on second database")
		}
		return prev(ctx, conn, destPath)
	}

	_, err := PrepareSQLite(
		t.Context(),
		dir,
		[]SQLiteTarget{
			{Name: "morning.db", Path: morningPath},
			{Name: "workflow.db", Path: workflowPath},
		},
		CurrentVersion,
		"v0.0.2",
		CurrentHash(database.SQLite),
		zerolog.Nop(),
	)
	if !errors.Is(err, ErrBackupFailed) {
		t.Fatalf("PrepareSQLite() error = %v, want ErrBackupFailed", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected backups directory to have no final or .tmp entries after second DB failure, got %d", len(entries))
	}
}

func TestRetentionKeepsEarliestAndLatestPerGroupAndProtectsUserFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db", "morning.db")
	c := openRawTestSQLite(t, dbPath, false)
	if _, err := c.ExecContext(t.Context(), "CREATE TABLE items (id TEXT PRIMARY KEY); INSERT INTO items VALUES ('a');"); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	backupsDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	userDir := filepath.Join(backupsDir, "my-manual-backup")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "note.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	noManifestDir := filepath.Join(backupsDir, "schema-v1-to-v2-20250101T000000.000Z")
	if err := os.MkdirAll(noManifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkTarget := filepath.Join(dir, "external-target")
	if err := os.MkdirAll(symlinkTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symlinkTarget, "manifest.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(backupsDir, "schema-v1-to-v2-20250102T000000.000Z")
	if err := os.Symlink(symlinkTarget, symlinkPath); err != nil {
		t.Fatal(err)
	}

	baseTime := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	created := make([]string, 0, 5)
	for i := range 5 {
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		res, err := prepareSQLiteWithClock(
			t.Context(),
			dir,
			[]SQLiteTarget{{Name: "morning.db", Path: dbPath}},
			CurrentVersion,
			"v0.0.2",
			CurrentHash(database.SQLite),
			zerolog.Nop(),
			func() time.Time { return ts },
		)
		if err != nil {
			t.Fatalf("backup %d failed: %v", i, err)
		}
		if !res.Created {
			t.Fatalf("backup %d did not create directory", i)
		}
		created = append(created, filepath.Base(res.Path))
	}

	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	var managed []string
	for _, n := range names {
		if backupDirPattern.MatchString(n) {
			if info, lErr := os.Lstat(filepath.Join(backupsDir, n)); lErr == nil && info.Mode()&os.ModeSymlink == 0 {
				if _, mErr := os.Stat(filepath.Join(backupsDir, n, "manifest.json")); mErr == nil {
					managed = append(managed, n)
				}
			}
		}
	}
	if len(managed) != 2 || managed[0] != created[0] || managed[1] != created[4] {
		t.Fatalf("managed backups = %v, want earliest=%s and latest=%s", managed, created[0], created[4])
	}
	if _, err := os.Stat(filepath.Join(userDir, "note.txt")); err != nil {
		t.Fatalf("user directory was touched: %v", err)
	}
	if _, err := os.Stat(noManifestDir); err != nil {
		t.Fatalf("directory without manifest.json was deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(symlinkTarget, "manifest.json")); err != nil {
		t.Fatalf("symlink target was deleted: %v", err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(backupsDir, created[4], "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mf Manifest
	if err := json.Unmarshal(manifestBytes, &mf); err != nil {
		t.Fatal(err)
	}
	if mf.Format != ManifestFormat || mf.FromVersion != 1 || mf.ToVersion != CurrentVersion || len(mf.Files) != 1 || mf.Files[0].Name != "morning.db" {
		t.Fatalf("unexpected manifest: %+v", mf)
	}
}

func TestRetentionAcrossMoreThanThreeGroups(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	backupsDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mkBackup := func(name string) {
		p := filepath.Join(backupsDir, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "manifest.json"), []byte(`{"format":"morning-schema-backup/v1"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mkBackup("schema-v1-to-v2-20260101T000000.000Z")
	mkBackup("schema-v2-to-v3-20260201T000000.000Z")
	mkBackup("schema-v3-to-v4-20260301T000000.000Z")
	newest := "schema-v4-to-v5-20260401T000000.000Z"
	mkBackup(newest)

	if err := pruneBackups(backupsDir, newest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(backupsDir, "schema-v1-to-v2-20260101T000000.000Z")); !os.IsNotExist(err) {
		t.Fatalf("expected oldest group outside newest 3 to be pruned")
	}
	for _, kept := range []string{
		"schema-v2-to-v3-20260201T000000.000Z",
		"schema-v3-to-v4-20260301T000000.000Z",
		newest,
	} {
		if _, err := os.Stat(filepath.Join(backupsDir, kept)); err != nil {
			t.Fatalf("expected recent group %s to remain: %v", kept, err)
		}
	}
}

func TestStampMonotonicPreventsRegression(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(dir, "morning.db")
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	if err := Stamp(t.Context(), h, 3, "v0.0.3", "hash-3"); err != nil {
		t.Fatalf("first Stamp(3): %v", err)
	}
	if err := Stamp(t.Context(), h, 3, "v0.0.3", "hash-3b"); err != nil {
		t.Fatalf("same-version Stamp(3): %v", err)
	}
	if err := Stamp(t.Context(), h, 2, "v0.0.2", "hash-2"); !errors.Is(err, ErrVersionRegression) {
		t.Fatalf("regression Stamp(2) err = %v, want ErrVersionRegression", err)
	}
}

func TestSameVersionHashMismatchWarnsWithoutBackup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db", "morning.db")
	c := openRawTestSQLite(t, dbPath, false)
	if _, err := c.ExecContext(t.Context(), `
		CREATE TABLE schema_meta (
			id bigint PRIMARY KEY,
			version bigint NOT NULL,
			app_version text NOT NULL,
			schema_hash text NOT NULL,
			updated_at datetime NOT NULL
		);
		INSERT INTO schema_meta VALUES (1, ?, 'dev', 'old-dev-hash', '2026-12-26 00:00:00');
	`, CurrentVersion); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	var logBuf bytes.Buffer
	logger := zerolog.New(&logBuf)
	res, err := PrepareSQLite(
		t.Context(),
		dir,
		[]SQLiteTarget{{Name: "morning.db", Path: dbPath}},
		CurrentVersion,
		"dev",
		"new-dev-hash",
		logger,
	)
	if err != nil {
		t.Fatalf("PrepareSQLite() error = %v", err)
	}
	if res.Created {
		t.Fatal("same-version hash mismatch must not create backup")
	}
	if !strings.Contains(logBuf.String(), "old-dev-hash") || !strings.Contains(logBuf.String(), "new-dev-hash") {
		t.Fatalf("expected warning log with recorded and expected hashes, got: %s", logBuf.String())
	}
}

func TestPostgresPrepareWarnsWithoutDSNAndMonotonicStamp(t *testing.T) {
	t.Parallel()
	dsn := databasetest.PostgresSchema(t)
	cfg := database.DefaultConfig(database.PostgreSQL)
	cfg.Postgres.DSN = dsn
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	if err := h.Write().WithContext(t.Context()).Exec(`
		CREATE TABLE channels (id text PRIMARY KEY);
		CREATE TABLE settings (key text PRIMARY KEY);
	`).Error; err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	logger := zerolog.New(&logBuf)
	st, release, err := PreparePostgres(t.Context(), h, CurrentVersion, "v0.0.2", CurrentHash(database.PostgreSQL), logger)
	if err != nil {
		t.Fatalf("PreparePostgres() error = %v", err)
	}
	if st.Version != 1 {
		t.Fatalf("legacy PG state version = %d, want 1", st.Version)
	}
	if err := Stamp(t.Context(), h, CurrentVersion, "v0.0.2", CurrentHash(database.PostgreSQL)); err != nil {
		_ = release()
		t.Fatalf("Stamp() error = %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release() error = %v", err)
	}

	logged := logBuf.String()
	if !strings.Contains(logged, `"backup":"none"`) || !strings.Contains(logged, "pg_dump") {
		t.Fatalf("expected PG upgrade warning with backup=none and pg_dump hint, got: %s", logged)
	}
	if strings.Contains(logged, "morning-test-only") || strings.Contains(logged, "postgres://") {
		t.Fatalf("PG warning log leaked DSN: %s", logged)
	}
	if err := Stamp(t.Context(), h, 1, "v0.0.1", "old"); !errors.Is(err, ErrVersionRegression) {
		t.Fatalf("PG regression Stamp(1) err = %v, want ErrVersionRegression", err)
	}
}

func TestPrepareSQLiteExpressionIndexFreshProcess(t *testing.T) {
	const sentinelEnv = "MORNING_TEST_PREPARE_SQLITE_EXPRESSION_INDEX"
	if os.Getenv(sentinelEnv) == "1" {
		home := os.Getenv("MORNING_TEST_HOME")
		dbPath := os.Getenv("MORNING_TEST_DB")
		res, err := PrepareSQLite(
			t.Context(),
			home,
			[]SQLiteTarget{{Name: "morning.db", Path: dbPath}},
			CurrentVersion,
			"v0.0.2",
			CurrentHash(database.SQLite),
			zerolog.Nop(),
		)
		if err != nil {
			t.Fatalf("PrepareSQLite() in fresh process failed: %v", err)
		}
		if !res.Created || res.Path == "" {
			t.Fatalf("PrepareSQLite() = %+v, want Created=true with backup path", res)
		}
		if _, err := os.Stat(filepath.Join(res.Path, "morning.db")); err != nil {
			t.Fatalf("backup morning.db missing: %v", err)
		}
		return
	}

	t.Parallel()
	home := t.TempDir()
	dbPath := filepath.Join(home, "db", "morning.db")
	conn := openRawTestSQLite(t, dbPath, false)
	if _, err := conn.ExecContext(t.Context(), `
		CREATE TABLE items (id TEXT PRIMARY KEY, name TEXT NOT NULL);
		CREATE INDEX idx_items_name_lower ON items(unicode_lower(name));
		INSERT INTO items (id, name) VALUES ('1', 'Alice');
	`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestPrepareSQLiteExpressionIndexFreshProcess$", "-test.v")
	cmd.Env = append(
		os.Environ(),
		sentinelEnv+"=1",
		"MORNING_TEST_HOME="+home,
		"MORNING_TEST_DB="+dbPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fresh-process PrepareSQLite failed: %v\n%s", err, out)
	}

	entries, err := os.ReadDir(filepath.Join(home, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 backup directory, got %d", len(entries))
	}
	backupDBPath := filepath.Join(home, "backups", entries[0].Name(), "morning.db")
	backupConn, err := openSQLiteRO(backupDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backupConn.Close()
	var name string
	if err := backupConn.QueryRowContext(t.Context(), "SELECT name FROM items WHERE unicode_lower(name) = 'alice'").Scan(&name); err != nil {
		t.Fatalf("querying backed-up expression index failed: %v", err)
	}
	if name != "Alice" {
		t.Fatalf("backed-up name = %q, want Alice", name)
	}
}

func TestBackupFailureOnSyncDirFailsClosed(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db", "morning.db")
	c := openRawTestSQLite(t, dbPath, false)
	if _, err := c.ExecContext(t.Context(), "CREATE TABLE items (id TEXT PRIMARY KEY);"); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	prev := syncBackupDir
	t.Cleanup(func() { syncBackupDir = prev })
	syncBackupDir = func(string) error {
		return fmt.Errorf("simulated parent directory fsync I/O error")
	}

	if runtime.GOOS == "windows" {
		res, err := PrepareSQLite(
			t.Context(),
			dir,
			[]SQLiteTarget{{Name: "morning.db", Path: dbPath}},
			CurrentVersion,
			"v0.0.2",
			CurrentHash(database.SQLite),
			zerolog.Nop(),
		)
		if err != nil || !res.Created {
			t.Fatalf("windows PrepareSQLite() = (%+v, %v), want Created=true without parent dir fsync", res, err)
		}
		return
	}

	_, err := PrepareSQLite(
		t.Context(),
		dir,
		[]SQLiteTarget{{Name: "morning.db", Path: dbPath}},
		CurrentVersion,
		"v0.0.2",
		CurrentHash(database.SQLite),
		zerolog.Nop(),
	)
	if !errors.Is(err, ErrBackupFailed) {
		t.Fatalf("PrepareSQLite() error = %v, want ErrBackupFailed", err)
	}
	report := errors.Describe(err)
	backupsDir := filepath.Join(dir, "backups")
	for _, want := range []string{backupsDir, "simulated parent directory fsync I/O error", "No database changes were made."} {
		if !strings.Contains(report.Detail, want) {
			t.Fatalf("detail = %q, want %q", report.Detail, want)
		}
	}
}
