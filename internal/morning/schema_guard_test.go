package morning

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
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/schema"
	"github.com/vibeidle/morning/internal/morning/service/library"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqlite"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
	"github.com/vibeidle/morning/pkg/xlog"
)

func newSchemaTestConfig(t *testing.T, home string) (*conf.Config, *xlog.Loggers) {
	t.Helper()
	defaults := &conf.Config{Home: home}
	cfg, err := confm.Decode[conf.Config](
		confm.WithEnvPrefix(defaults.EnvPrefix()),
		confm.WithSetDefault(defaults.SetDefaults),
		confm.WithEnvFiles(),
	)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Home = home
	cfg.Log.Level = "disabled"
	accounttest.Configure(t, cfg)
	logs, err := xlog.Open(cfg.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	return cfg, logs
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func openRawSQLiteRW(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sqlite.RegisterScalarFunctions(); err != nil {
		t.Fatal(err)
	}
	dsn, err := sqlite.FileURI(path, nil)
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

func openRawSQLiteWAL(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sqlite.RegisterScalarFunctions(); err != nil {
		t.Fatal(err)
	}
	q := url.Values{}
	q.Set("mode", "rwc")
	q.Add("_pragma", "journal_mode(WAL)")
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

func seedSQLiteDatabase(t *testing.T, path, sqlPath string) {
	t.Helper()
	raw, err := os.ReadFile(sqlPath)
	if err != nil {
		t.Fatalf("read sql fixture %s: %v", sqlPath, err)
	}
	conn := openRawSQLiteRW(t, path)
	if _, err := conn.ExecContext(t.Context(), string(raw)); err != nil {
		t.Fatalf("load sql fixture %s into %s: %v", sqlPath, path, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close seeded sqlite %s: %v", path, err)
	}
}

func seedV1Home(t *testing.T, home string) (string, string) {
	t.Helper()
	morningPath := filepath.Join(home, "db", "morning.db")
	workflowPath := filepath.Join(home, "db", "workflow.db")
	seedSQLiteDatabase(t, morningPath, filepath.Join("testdata", "schema-v1", "morning.sql"))
	seedSQLiteDatabase(t, workflowPath, filepath.Join("testdata", "schema-v1", "workflow.sql"))
	return morningPath, workflowPath
}

func createFutureVersionSQLite(t *testing.T, path string, ver int64, appVer string) {
	t.Helper()
	conn := openRawSQLiteRW(t, path)
	stmts := `
		CREATE TABLE sample_items (id TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO sample_items (id, value) VALUES ('k1', 'v1');
		CREATE TABLE schema_meta (
			id bigint PRIMARY KEY,
			version bigint NOT NULL,
			app_version text NOT NULL,
			schema_hash text NOT NULL,
			updated_at datetime NOT NULL
		);
	`
	if _, err := conn.ExecContext(t.Context(), stmts); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(
		t.Context(),
		`INSERT INTO schema_meta (id, version, app_version, schema_hash, updated_at) VALUES (1, ?, ?, 'future-hash', '2026-12-26 00:00:00')`,
		ver, appVer,
	); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}

func querySQLiteRowCount(t *testing.T, path, table string) int {
	t.Helper()
	q := url.Values{}
	q.Set("mode", "ro")
	dsn, err := sqlite.FileURI(path, q)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var count int
	if err := conn.QueryRowContext(t.Context(), fmt.Sprintf(`SELECT COUNT(*) FROM "%s"`, table)).Scan(&count); err != nil {
		t.Fatalf("count %s in %s: %v", table, path, err)
	}
	return count
}

func querySQLiteKVStore(t *testing.T, path string) map[[2]string]string {
	t.Helper()
	q := url.Values{}
	q.Set("mode", "ro")
	dsn, err := sqlite.FileURI(path, q)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rows, err := conn.QueryContext(t.Context(), `SELECT scope, key, value FROM kv_store ORDER BY scope, key`)
	if err != nil {
		t.Fatalf("query kv_store in %s: %v", path, err)
	}
	defer rows.Close()
	entries := make(map[[2]string]string)
	for rows.Next() {
		var scope, key, val string
		if err := rows.Scan(&scope, &key, &val); err != nil {
			t.Fatalf("scan kv_store in %s: %v", path, err)
		}
		entries[[2]string{scope, key}] = val
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate kv_store in %s: %v", path, err)
	}
	return entries
}

func sqliteHasTable(t *testing.T, path, table string) bool {
	t.Helper()
	q := url.Values{}
	q.Set("mode", "ro")
	dsn, err := sqlite.FileURI(path, q)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var count int
	if err := conn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil {
		t.Fatalf("check table %s in %s: %v", table, path, err)
	}
	return count > 0
}

func normalizeSchemaSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func collectSQLiteFingerprintLines(ctx context.Context, prefix string, h *database.Handle) ([]string, error) {
	sqlDB, err := h.Read().DB()
	if err != nil {
		return nil, err
	}
	var lines []string
	rows, err := sqlDB.QueryContext(ctx, `
		SELECT name FROM sqlite_schema
		WHERE type = 'table'
		  AND name NOT LIKE 'sqlite_%'
		  AND name NOT LIKE 'search_fts_%'
		ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return nil, err
		}
		tables = append(tables, name)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for _, table := range tables {
		lines = append(lines, fmt.Sprintf("%s|table|%s", prefix, table))
		colRows, err := sqlDB.QueryContext(ctx, `SELECT name, type, "notnull", COALESCE(dflt_value, '<NULL>'), pk, hidden FROM pragma_table_xinfo(?)`, table)
		if err != nil {
			return nil, err
		}
		for colRows.Next() {
			var name, colType, dflt string
			var notNull, pk, hidden int
			if err := colRows.Scan(&name, &colType, &notNull, &dflt, &pk, &hidden); err != nil {
				_ = colRows.Close()
				return nil, err
			}
			lines = append(lines, fmt.Sprintf(
				"%s|col|%s|%s|type=%s|notnull=%d|dflt=%s|pk=%d|hidden=%d",
				prefix, table, name, strings.ToLower(normalizeSchemaSpace(colType)), notNull, normalizeSchemaSpace(dflt), pk, hidden,
			))
		}
		if err := colRows.Close(); err != nil {
			return nil, err
		}
		if err := colRows.Err(); err != nil {
			return nil, err
		}

		idxRows, err := sqlDB.QueryContext(ctx, `SELECT name FROM pragma_index_list(?) WHERE origin = 'u'`, table)
		if err != nil {
			return nil, err
		}
		var autoIndexes []string
		for idxRows.Next() {
			var idxName string
			if err := idxRows.Scan(&idxName); err != nil {
				_ = idxRows.Close()
				return nil, err
			}
			autoIndexes = append(autoIndexes, idxName)
		}
		if err := idxRows.Close(); err != nil {
			return nil, err
		}
		if err := idxRows.Err(); err != nil {
			return nil, err
		}
		for _, idxName := range autoIndexes {
			infoRows, err := sqlDB.QueryContext(ctx, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, idxName)
			if err != nil {
				return nil, err
			}
			var cols []string
			for infoRows.Next() {
				var col string
				if err := infoRows.Scan(&col); err != nil {
					_ = infoRows.Close()
					return nil, err
				}
				cols = append(cols, col)
			}
			if err := infoRows.Close(); err != nil {
				return nil, err
			}
			if err := infoRows.Err(); err != nil {
				return nil, err
			}
			lines = append(lines, fmt.Sprintf("%s|unique|%s|%s", prefix, table, strings.Join(cols, ",")))
		}
	}

	objRows, err := sqlDB.QueryContext(ctx, `
		SELECT type, tbl_name, name, COALESCE(sql, '')
		FROM sqlite_schema
		WHERE type IN ('index', 'trigger', 'view')
		  AND name NOT LIKE 'sqlite_%'
		  AND tbl_name NOT LIKE 'sqlite_%'
		  AND name NOT LIKE 'search_fts_%'
		  AND tbl_name NOT LIKE 'search_fts_%'
		  AND name NOT LIKE 'libai_%'
		  AND sql IS NOT NULL
	`)
	if err != nil {
		return nil, err
	}
	for objRows.Next() {
		var objType, tblName, objName, ddl string
		if err := objRows.Scan(&objType, &tblName, &objName, &ddl); err != nil {
			_ = objRows.Close()
			return nil, err
		}
		if prefix == "morning" && objType == "index" && tblName == "channels" && objName == "idx_channels_name" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s|%s|%s|%s|%s", prefix, objType, tblName, objName, normalizeSchemaSpace(ddl)))
	}
	if err := objRows.Close(); err != nil {
		return nil, err
	}
	if err := objRows.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

func hashSchemaLines(lines []string) string {
	sorted := slices.Clone(lines)
	slices.Sort(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return hex.EncodeToString(sum[:])
}

func sqliteFingerprint(ctx context.Context, business, execution, channelBackup *database.Handle) (string, error) {
	bLines, err := collectSQLiteFingerprintLines(ctx, "morning", business)
	if err != nil {
		return "", err
	}
	eLines, err := collectSQLiteFingerprintLines(ctx, "workflow", execution)
	if err != nil {
		return "", err
	}
	cLines, err := collectSQLiteFingerprintLines(ctx, "channel-backup", channelBackup)
	if err != nil {
		return "", err
	}
	all := make([]string, 0, len(bLines)+len(eLines)+len(cLines))
	all = append(all, bLines...)
	all = append(all, eLines...)
	all = append(all, cLines...)
	return hashSchemaLines(all), nil
}

func normalizePostgresSchemaRefs(s, schemaName string) string {
	s = strings.ReplaceAll(s, `"`+schemaName+`".`, "<schema>.")
	s = strings.ReplaceAll(s, schemaName+".", "<schema>.")
	return normalizeSchemaSpace(s)
}

func postgresFingerprint(ctx context.Context, h *database.Handle) (string, error) {
	sqlDB, err := h.Read().DB()
	if err != nil {
		return "", err
	}
	var schemaName string
	if err := sqlDB.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schemaName); err != nil {
		return "", err
	}
	var lines []string

	tblRows, err := sqlDB.QueryContext(ctx, `
		SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relkind IN ('r', 'p')
		ORDER BY c.relname
	`)
	if err != nil {
		return "", err
	}
	for tblRows.Next() {
		var name string
		if err := tblRows.Scan(&name); err != nil {
			_ = tblRows.Close()
			return "", err
		}
		lines = append(lines, fmt.Sprintf("pg|table|%s", name))
	}
	if err := tblRows.Close(); err != nil {
		return "", err
	}
	if err := tblRows.Err(); err != nil {
		return "", err
	}

	colRows, err := sqlDB.QueryContext(ctx, `
		SELECT
			c.relname,
			a.attname,
			format_type(a.atttypid, a.atttypmod),
			a.attnotnull,
			COALESCE(pg_get_expr(d.adbin, d.adrelid), '<NULL>'),
			a.attidentity::text,
			a.attgenerated::text,
			COALESCE(coll.collname, '')
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		LEFT JOIN pg_collation coll ON coll.oid = a.attcollation
		WHERE n.nspname = current_schema()
		  AND c.relkind IN ('r', 'p')
		  AND a.attnum > 0
		  AND NOT a.attisdropped
	`)
	if err != nil {
		return "", err
	}
	for colRows.Next() {
		var tbl, col, fmtType, dflt, ident, gen, coll string
		var notNull bool
		if err := colRows.Scan(&tbl, &col, &fmtType, &notNull, &dflt, &ident, &gen, &coll); err != nil {
			_ = colRows.Close()
			return "", err
		}
		lines = append(lines, fmt.Sprintf(
			"pg|col|%s|%s|type=%s|notnull=%t|dflt=%s|ident=%s|gen=%s|coll=%s",
			tbl, col, normalizeSchemaSpace(fmtType), notNull, normalizePostgresSchemaRefs(dflt, schemaName), ident, gen, coll,
		))
	}
	if err := colRows.Close(); err != nil {
		return "", err
	}
	if err := colRows.Err(); err != nil {
		return "", err
	}

	idxRows, err := sqlDB.QueryContext(ctx, `
		SELECT c.relname, ic.relname, pg_get_indexdef(i.indexrelid)
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid
		JOIN pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relkind IN ('r', 'p')
		  AND ic.relname NOT LIKE 'libai_%'
	`)
	if err != nil {
		return "", err
	}
	for idxRows.Next() {
		var tbl, idxName, def string
		if err := idxRows.Scan(&tbl, &idxName, &def); err != nil {
			_ = idxRows.Close()
			return "", err
		}
		if tbl == "channels" && idxName == "idx_channels_name" {
			continue
		}
		lines = append(lines, fmt.Sprintf("pg|index|%s|%s|%s", tbl, idxName, normalizePostgresSchemaRefs(def, schemaName)))
	}
	if err := idxRows.Close(); err != nil {
		return "", err
	}
	if err := idxRows.Err(); err != nil {
		return "", err
	}

	conRows, err := sqlDB.QueryContext(ctx, `
		SELECT c.relname, con.conname, con.contype::text, pg_get_constraintdef(con.oid)
		FROM pg_constraint con
		JOIN pg_class c ON c.oid = con.conrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relkind IN ('r', 'p')
		  AND con.contype <> 'n'
	`)
	if err != nil {
		return "", err
	}
	for conRows.Next() {
		var tbl, conName, conType, def string
		if err := conRows.Scan(&tbl, &conName, &conType, &def); err != nil {
			_ = conRows.Close()
			return "", err
		}
		lines = append(lines, fmt.Sprintf("pg|constraint|%s|%s|%s|%s", tbl, conName, conType, normalizePostgresSchemaRefs(def, schemaName)))
	}
	if err := conRows.Close(); err != nil {
		return "", err
	}
	if err := conRows.Err(); err != nil {
		return "", err
	}

	viewRows, err := sqlDB.QueryContext(ctx, `
		SELECT c.relname, pg_get_viewdef(c.oid)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relkind = 'v'
	`)
	if err != nil {
		return "", err
	}
	for viewRows.Next() {
		var viewName, def string
		if err := viewRows.Scan(&viewName, &def); err != nil {
			_ = viewRows.Close()
			return "", err
		}
		lines = append(lines, fmt.Sprintf("pg|view|%s|%s", viewName, normalizePostgresSchemaRefs(def, schemaName)))
	}
	if err := viewRows.Close(); err != nil {
		return "", err
	}
	if err := viewRows.Err(); err != nil {
		return "", err
	}

	trigRows, err := sqlDB.QueryContext(ctx, `
		SELECT c.relname, t.tgname, pg_get_triggerdef(t.oid)
		FROM pg_trigger t
		JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relkind IN ('r', 'p')
		  AND NOT t.tgisinternal
	`)
	if err != nil {
		return "", err
	}
	for trigRows.Next() {
		var tbl, trigName, def string
		if err := trigRows.Scan(&tbl, &trigName, &def); err != nil {
			_ = trigRows.Close()
			return "", err
		}
		lines = append(lines, fmt.Sprintf("pg|trigger|%s|%s|%s", tbl, trigName, normalizePostgresSchemaRefs(def, schemaName)))
	}
	if err := trigRows.Close(); err != nil {
		return "", err
	}
	if err := trigRows.Err(); err != nil {
		return "", err
	}

	return hashSchemaLines(lines), nil
}

func formatFingerprintDriftError(backend, got, want string) string {
	return fmt.Sprintf(
		"%s schema fingerprint drift detected:\n  got:  %s\n  want: %s (schema.CurrentVersion=%d)\n"+
			"If schema.CurrentVersion=%d has already reached main, bump schema.CurrentVersion by 1 and append a new Revision in internal/morning/schema/version.go; never edit an existing revision.",
		backend, got, want, schema.CurrentVersion, schema.CurrentVersion,
	)
}

func openFreshSQLiteTriple(t *testing.T) (*database.Handle, *database.Handle, *database.Handle) {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) *database.Handle {
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(dir, name)
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h
	}
	bus := open("morning.db")
	exec := open("workflow.db")
	chanBak := open("backup.db")
	if _, err := migrateStores(t.Context(), bus, exec); err != nil {
		t.Fatal(err)
	}
	if err := schema.Stamp(t.Context(), exec, schema.CurrentVersion, version.Current(), schema.CurrentHash(database.SQLite)); err != nil {
		t.Fatal(err)
	}
	if err := schema.Stamp(t.Context(), bus, schema.CurrentVersion, version.Current(), schema.CurrentHash(database.SQLite)); err != nil {
		t.Fatal(err)
	}
	if err := db.InitBackup(t.Context(), chanBak); err != nil {
		t.Fatal(err)
	}
	return bus, exec, chanBak
}

func TestRevisionsAreContiguous(t *testing.T) {
	t.Parallel()
	revs := schema.Revisions()
	if len(revs) == 0 {
		t.Fatal("schema.Revisions() is empty")
	}
	for i, rev := range revs {
		wantVersion := int64(i + 1)
		if rev.Version != wantVersion {
			t.Fatalf("revisions[%d].Version = %d, want %d", i, rev.Version, wantVersion)
		}
		for label, hash := range map[string]string{"SQLite": rev.SQLite, "Postgres": rev.Postgres} {
			if len(hash) != 64 {
				t.Fatalf("revision %d %s hash %q is not 64-char sha256 hex", rev.Version, label, hash)
			}
			if _, err := hex.DecodeString(hash); err != nil {
				t.Fatalf("revision %d %s hash %q invalid hex: %v", rev.Version, label, hash, err)
			}
		}
		if i > 0 {
			prev := revs[i-1]
			if rev.SQLite == prev.SQLite && rev.Postgres == prev.Postgres && strings.TrimSpace(rev.DataOnlyReason) == "" {
				t.Fatalf("revision %d repeats both fingerprints of revision %d without DataOnlyReason", rev.Version, prev.Version)
			}
		}
	}
	if last := revs[len(revs)-1]; last.Version != schema.CurrentVersion {
		t.Fatalf("last revision version = %d, want CurrentVersion = %d", last.Version, schema.CurrentVersion)
	}
}

func TestSchemaFingerprintMatchesCurrentVersion(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) {
		bus, exec, chanBak := openFreshSQLiteTriple(t)
		got, err := sqliteFingerprint(t.Context(), bus, exec, chanBak)
		if err != nil {
			t.Fatal(err)
		}
		want := schema.CurrentHash(database.SQLite)
		if got != want {
			t.Fatal(formatFingerprintDriftError("SQLite", got, want))
		}
	})

	t.Run("sqlite_drift_detected_on_extra_column", func(t *testing.T) {
		bus, exec, chanBak := openFreshSQLiteTriple(t)
		if err := bus.Write().WithContext(t.Context()).Exec(`ALTER TABLE settings ADD COLUMN drift_probe_col text NOT NULL DEFAULT ''`).Error; err != nil {
			t.Fatal(err)
		}
		got, err := sqliteFingerprint(t.Context(), bus, exec, chanBak)
		if err != nil {
			t.Fatal(err)
		}
		want := schema.CurrentHash(database.SQLite)
		if got == want {
			t.Fatal("adding a column without bumping CurrentVersion must change SQLite fingerprint")
		}
		msg := formatFingerprintDriftError("SQLite", got, want)
		for _, fragment := range []string{got, "bump schema.CurrentVersion by 1", "never edit an existing revision"} {
			if !strings.Contains(msg, fragment) {
				t.Fatalf("drift error missing %q: %s", fragment, msg)
			}
		}
	})

	t.Run("postgres", func(t *testing.T) {
		openPG := func() *database.Handle {
			dsn := databasetest.PostgresSchema(t)
			cfg := database.DefaultConfig(database.PostgreSQL)
			cfg.Postgres.DSN = dsn
			h, err := database.Open(t.Context(), cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Close() })
			if _, err := migrateStores(t.Context(), h, h); err != nil {
				t.Fatal(err)
			}
			if err := schema.Stamp(t.Context(), h, schema.CurrentVersion, version.Current(), schema.CurrentHash(database.PostgreSQL)); err != nil {
				t.Fatal(err)
			}
			return h
		}
		pg1 := openPG()
		pg2 := openPG()
		got1, err := postgresFingerprint(t.Context(), pg1)
		if err != nil {
			t.Fatal(err)
		}
		got2, err := postgresFingerprint(t.Context(), pg2)
		if err != nil {
			t.Fatal(err)
		}
		if got1 != got2 {
			t.Fatalf("two random PostgreSQL schemas produced different fingerprints: %s vs %s", got1, got2)
		}
		want := schema.CurrentHash(database.PostgreSQL)
		if got1 != want {
			t.Fatal(formatFingerprintDriftError("PostgreSQL", got1, want))
		}
	})
}

func TestUpgradeFromV1MatchesFreshSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	morningPath, workflowPath := seedV1Home(t, home)

	origSettings := querySQLiteRowCount(t, morningPath, "settings")
	origKVEntries := querySQLiteKVStore(t, morningPath)
	origKV := len(origKVEntries)
	origChannels := querySQLiteRowCount(t, morningPath, "channels")
	origSessions := querySQLiteRowCount(t, workflowPath, "agent_sessions")
	origRuns := querySQLiteRowCount(t, workflowPath, "runs")
	origScripts := querySQLiteRowCount(t, workflowPath, "script_call_records")

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("upgrade from v1 failed: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatalf("close upgraded app: %v", err)
	}

	backupsDir := filepath.Join(home, "backups")
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		t.Fatalf("read backups dir: %v", err)
	}
	wantPrefix := fmt.Sprintf("schema-v1-to-v%d-", schema.CurrentVersion)
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), wantPrefix) {
		t.Fatalf("backups entries = %v, want exactly one %s* dir", entries, wantPrefix)
	}
	backupPath := filepath.Join(backupsDir, entries[0].Name())
	bakMorning := filepath.Join(backupPath, "morning.db")
	bakWorkflow := filepath.Join(backupPath, "workflow.db")
	if sqliteHasTable(t, bakMorning, "schema_meta") || sqliteHasTable(t, bakWorkflow, "schema_meta") {
		t.Fatal("pre-migration backup copies must not contain schema_meta")
	}
	if got := querySQLiteRowCount(t, bakMorning, "settings"); got != origSettings {
		t.Fatalf("backup settings count = %d, want %d", got, origSettings)
	}
	if got := querySQLiteRowCount(t, bakMorning, "kv_store"); got != origKV {
		t.Fatalf("backup kv_store count = %d, want %d", got, origKV)
	}
	if got := querySQLiteRowCount(t, bakWorkflow, "runs"); got != origRuns {
		t.Fatalf("backup runs count = %d, want %d", got, origRuns)
	}
	if got := querySQLiteRowCount(t, bakWorkflow, "script_call_records"); got != origScripts {
		t.Fatalf("backup script_call_records count = %d, want %d", got, origScripts)
	}
	rawManifest, err := os.ReadFile(filepath.Join(backupPath, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mf schema.Manifest
	if err := json.Unmarshal(rawManifest, &mf); err != nil {
		t.Fatal(err)
	}
	if mf.Format != schema.ManifestFormat || mf.FromVersion != 1 || mf.ToVersion != schema.CurrentVersion || len(mf.Files) != 2 {
		t.Fatalf("manifest = %+v", mf)
	}

	mState, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: "morning.db", Path: morningPath})
	if err != nil || mState.Version != schema.CurrentVersion {
		t.Fatalf("upgraded morning.db state = %+v err=%v", mState, err)
	}
	wState, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: "workflow.db", Path: workflowPath})
	if err != nil || wState.Version != schema.CurrentVersion {
		t.Fatalf("upgraded workflow.db state = %+v err=%v", wState, err)
	}
	upgradedKVEntries := querySQLiteKVStore(t, morningPath)
	oldRefsKey := [2]string{"internal:migration", "people_groups_workspace_refs_v1"}
	wantRenamedRefsKey := [2]string{"internal:migration", "people_groups_library_refs_v1"}
	wantBackfillKey := [2]string{"internal:migration", "v6_table_updated_at_backfilled"}
	wantV7Key := [2]string{"internal:migration", "v7_workspace_to_library_migrated"}

	expectedKV := make(map[[2]string]string, len(origKVEntries)+2)
	for k, v := range origKVEntries {
		if k == oldRefsKey {
			expectedKV[wantRenamedRefsKey] = v
			continue
		}
		expectedKV[k] = v
	}
	expectedKV[wantBackfillKey] = "1"
	expectedKV[wantV7Key] = "1"

	if _, stillOld := upgradedKVEntries[oldRefsKey]; stillOld {
		t.Fatalf("upgraded kv_store still contains legacy key %v", oldRefsKey)
	}
	for k, wantVal := range expectedKV {
		gotVal, ok := upgradedKVEntries[k]
		if !ok {
			t.Fatalf("upgraded kv_store missing expected entry %v", k)
		}
		if gotVal != wantVal {
			t.Fatalf("upgraded kv_store[%v] = %q, want %q", k, gotVal, wantVal)
		}
	}
	if len(upgradedKVEntries) != len(expectedKV) {
		t.Fatalf("upgraded kv_store keys = %v, want %v", upgradedKVEntries, expectedKV)
	}
	if got := querySQLiteRowCount(t, morningPath, "channels"); got != origChannels {
		t.Fatalf("upgraded channels count = %d, want %d", got, origChannels)
	}
	if got := querySQLiteRowCount(t, workflowPath, "agent_sessions"); got != origSessions {
		t.Fatalf("upgraded agent_sessions count = %d, want %d", got, origSessions)
	}
	if got := querySQLiteRowCount(t, workflowPath, "runs"); got != origRuns {
		t.Fatalf("upgraded runs count = %d, want %d", got, origRuns)
	}
	if got := querySQLiteRowCount(t, workflowPath, "script_call_records"); got != origScripts {
		t.Fatalf("upgraded script_call_records count = %d, want %d", got, origScripts)
	}

	openRO := func(path string) *database.Handle {
		c := database.DefaultConfig(database.SQLite)
		c.SQLite.Path = path
		h, openErr := database.Open(t.Context(), c, zerolog.Nop())
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h
	}
	upBus := openRO(morningPath)
	upExec := openRO(workflowPath)
	chanCfg := database.DefaultConfig(database.SQLite)
	chanCfg.SQLite.Path = filepath.Join(t.TempDir(), "backup.db")
	chanBak, err := database.Open(t.Context(), chanCfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chanBak.Close() })
	if err := db.InitBackup(t.Context(), chanBak); err != nil {
		t.Fatal(err)
	}
	upgradedHash, err := sqliteFingerprint(t.Context(), upBus, upExec, chanBak)
	if err != nil {
		t.Fatal(err)
	}
	if want := schema.CurrentHash(database.SQLite); upgradedHash != want {
		freshBus, freshExec, freshChan := openFreshSQLiteTriple(t)
		upLinesB, _ := collectSQLiteFingerprintLines(t.Context(), "morning", upBus)
		upLinesE, _ := collectSQLiteFingerprintLines(t.Context(), "workflow", upExec)
		upLinesC, _ := collectSQLiteFingerprintLines(t.Context(), "channel-backup", chanBak)
		frLinesB, _ := collectSQLiteFingerprintLines(t.Context(), "morning", freshBus)
		frLinesE, _ := collectSQLiteFingerprintLines(t.Context(), "workflow", freshExec)
		frLinesC, _ := collectSQLiteFingerprintLines(t.Context(), "channel-backup", freshChan)
		upAll := append(append(upLinesB, upLinesE...), upLinesC...)
		frAll := append(append(frLinesB, frLinesE...), frLinesC...)
		upSet := make(map[string]bool, len(upAll))
		for _, l := range upAll {
			upSet[l] = true
		}
		frSet := make(map[string]bool, len(frAll))
		for _, l := range frAll {
			frSet[l] = true
		}
		var onlyUp, onlyFr []string
		for _, l := range upAll {
			if !frSet[l] {
				onlyUp = append(onlyUp, l)
			}
		}
		for _, l := range frAll {
			if !upSet[l] {
				onlyFr = append(onlyFr, l)
			}
		}
		t.Fatalf("upgraded v1 schema fingerprint %s != fresh v2 fingerprint %s\nonly in upgraded:\n%s\nonly in fresh:\n%s",
			upgradedHash, want, strings.Join(onlyUp, "\n"), strings.Join(onlyFr, "\n"))
	}
	_ = upBus.Close()
	_ = upExec.Close()

	app2, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("second startup after v1 upgrade failed: %v", err)
	}
	if err := app2.Close(); err != nil {
		t.Fatal(err)
	}
	entriesAfter, err := os.ReadDir(backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != 1 {
		t.Fatalf("restarting at current version created extra backups: %v", entriesAfter)
	}
}

func TestA1FreshHomeStampsWithoutBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("fresh New() failed: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"morning.db", "workflow.db"} {
		st, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: name, Path: filepath.Join(home, "db", name)})
		if err != nil || st.Version != schema.CurrentVersion {
			t.Fatalf("fresh %s state = %+v err=%v, want version %d", name, st, err, schema.CurrentVersion)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "backups")); !os.IsNotExist(err) {
		t.Fatalf("fresh home must not create backups dir: %v", err)
	}
}

func TestA4EmptyTablesLegacyDBTreatedAsV1AndBackedUp(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	morningPath := filepath.Join(home, "db", "morning.db")
	conn := openRawSQLiteRW(t, morningPath)
	if _, err := conn.ExecContext(t.Context(), "CREATE TABLE legacy_empty (id TEXT PRIMARY KEY);"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("New() on empty-table legacy DB failed: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(home, "backups"))
	wantPrefix := fmt.Sprintf("schema-v1-to-v%d-", schema.CurrentVersion)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), wantPrefix) {
		t.Fatalf("expected 1 %s backup for empty-table legacy DB, got entries=%v err=%v", wantPrefix, entries, err)
	}
}

func TestA5RefuseDowngradeSQLiteWithoutMutation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	for _, futureDB := range []string{"morning.db", "workflow.db"} {
		t.Run(futureDB, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			morningPath := filepath.Join(home, "db", "morning.db")
			workflowPath := filepath.Join(home, "db", "workflow.db")
			if futureDB == "morning.db" {
				createFutureVersionSQLite(t, morningPath, 99, "v9.9.9")
				createFutureVersionSQLite(t, workflowPath, 1, "v0.0.1")
			} else {
				createFutureVersionSQLite(t, morningPath, 1, "v0.0.1")
				createFutureVersionSQLite(t, workflowPath, 99, "v9.9.9")
			}
			beforeMorning := sha256File(t, morningPath)
			beforeWorkflow := sha256File(t, workflowPath)

			cfg, logs := newSchemaTestConfig(t, home)
			app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
			if app != nil {
				_ = app.Close()
			}
			if !errors.Is(err, schema.ErrDatabaseTooNew) {
				t.Fatalf("New() error = %v, want schema.ErrDatabaseTooNew", err)
			}
			report := errors.Describe(err)
			if report.Code != "schema.database_too_new" || report.Kind != errors.Conflict {
				t.Fatalf("report = %+v, want code=schema.database_too_new kind=conflict", report)
			}
			for _, want := range []string{futureDB, "99", "v9.9.9", fmt.Sprintf("version %d", schema.CurrentVersion), "No database changes were made."} {
				if !strings.Contains(report.Detail, want) {
					t.Fatalf("detail = %q, want substring %q", report.Detail, want)
				}
			}
			if got := sha256File(t, morningPath); got != beforeMorning {
				t.Fatalf("morning.db hash changed on refused downgrade: before=%s after=%s", beforeMorning, got)
			}
			if got := sha256File(t, workflowPath); got != beforeWorkflow {
				t.Fatalf("workflow.db hash changed on refused downgrade: before=%s after=%s", beforeWorkflow, got)
			}
			if _, statErr := os.Stat(filepath.Join(home, "backups")); !os.IsNotExist(statErr) {
				t.Fatalf("backups dir must not be created on refused downgrade: %v", statErr)
			}
		})
	}
}

func TestA6RefuseDowngradeWhenVersion99OnlyInUncheckpointedWAL(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	stageDir := t.TempDir()
	stageDB := filepath.Join(stageDir, "stage.db")
	conn := openRawSQLiteWAL(t, stageDB)
	if _, err := conn.ExecContext(t.Context(), "PRAGMA wal_autocheckpoint = 0;"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `
		CREATE TABLE keep (id TEXT PRIMARY KEY);
		CREATE TABLE schema_meta (
			id bigint PRIMARY KEY,
			version bigint NOT NULL,
			app_version text NOT NULL,
			schema_hash text NOT NULL,
			updated_at datetime NOT NULL
		);
		INSERT INTO schema_meta VALUES (1, 99, 'v9.9.9', 'wal-future', '2026-12-26 00:00:00');
	`); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	morningPath := filepath.Join(home, "db", "morning.db")
	if err := os.MkdirAll(filepath.Dir(morningPath), 0o755); err != nil {
		t.Fatal(err)
	}
	rawMain, err := os.ReadFile(stageDB)
	if err != nil {
		t.Fatal(err)
	}
	rawWAL, err := os.ReadFile(stageDB + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if len(rawWAL) == 0 {
		t.Fatal("expected non-empty -wal bytes")
	}
	if err := os.WriteFile(morningPath, rawMain, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(morningPath+"-wal", rawWAL, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	beforeMain := sha256File(t, morningPath)
	beforeWAL := sha256File(t, morningPath+"-wal")

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if app != nil {
		_ = app.Close()
	}
	if !errors.Is(err, schema.ErrDatabaseTooNew) {
		t.Fatalf("New() error = %v, want schema.ErrDatabaseTooNew", err)
	}
	if got := sha256File(t, morningPath); got != beforeMain {
		t.Fatal("morning.db hash changed on WAL-only refused downgrade")
	}
	if got := sha256File(t, morningPath+"-wal"); got != beforeWAL {
		t.Fatal("morning.db-wal hash changed on WAL-only refused downgrade")
	}
	if _, statErr := os.Stat(filepath.Join(home, "backups")); !os.IsNotExist(statErr) {
		t.Fatalf("backups dir must not be created: %v", statErr)
	}
}

func TestA7BackupFailureBlocksMigrationAndLeavesDBUntouched(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	t.Run("backups_path_is_file", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		morningPath := filepath.Join(home, "db", "morning.db")
		workflowPath := filepath.Join(home, "db", "workflow.db")
		conn := openRawSQLiteRW(t, morningPath)
		if _, err := conn.ExecContext(t.Context(), "CREATE TABLE legacy_marker (id TEXT PRIMARY KEY); INSERT INTO legacy_marker VALUES ('m1');"); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		wconn := openRawSQLiteRW(t, workflowPath)
		if _, err := wconn.ExecContext(t.Context(), "CREATE TABLE legacy_exec (id TEXT PRIMARY KEY);"); err != nil {
			t.Fatal(err)
		}
		_ = wconn.Close()

		beforeMorning := sha256File(t, morningPath)
		beforeWorkflow := sha256File(t, workflowPath)
		if err := os.WriteFile(filepath.Join(home, "backups"), []byte("blocker"), 0o644); err != nil {
			t.Fatal(err)
		}

		cfg, logs := newSchemaTestConfig(t, home)
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if app != nil {
			_ = app.Close()
		}
		if !errors.Is(err, schema.ErrBackupFailed) {
			t.Fatalf("New() error = %v, want schema.ErrBackupFailed", err)
		}
		report := errors.Describe(err)
		if report.Code != "schema.backup_failed" {
			t.Fatalf("report.Code = %q, want schema.backup_failed", report.Code)
		}
		if !strings.Contains(report.Detail, filepath.Join(home, "backups")) || !strings.Contains(report.Detail, "No database changes were made.") {
			t.Fatalf("report.Detail = %q, want backups path and No database changes were made.", report.Detail)
		}
		if got := sha256File(t, morningPath); got != beforeMorning {
			t.Fatalf("morning.db hash changed after backup failure: before=%s after=%s", beforeMorning, got)
		}
		if got := sha256File(t, workflowPath); got != beforeWorkflow {
			t.Fatalf("workflow.db hash changed after backup failure: before=%s after=%s", beforeWorkflow, got)
		}
	})

	t.Run("backups_dir_read_only", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("POSIX read-only directory enforcement unavailable")
		}
		t.Parallel()
		home := t.TempDir()
		morningPath := filepath.Join(home, "db", "morning.db")
		conn := openRawSQLiteRW(t, morningPath)
		if _, err := conn.ExecContext(t.Context(), "CREATE TABLE legacy_ro (id TEXT PRIMARY KEY);"); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		beforeMorning := sha256File(t, morningPath)

		backupsDir := filepath.Join(home, "backups")
		if err := os.MkdirAll(backupsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(backupsDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(backupsDir, 0o755) })

		cfg, logs := newSchemaTestConfig(t, home)
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if app != nil {
			_ = app.Close()
		}
		if !errors.Is(err, schema.ErrBackupFailed) {
			t.Fatalf("New() error = %v, want schema.ErrBackupFailed", err)
		}
		if got := sha256File(t, morningPath); got != beforeMorning {
			t.Fatal("morning.db hash changed on read-only backups failure")
		}
		entries, err := os.ReadDir(backupsDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("read-only backups dir left entries behind: %v", entries)
		}
	})
}

func TestA8SecondDBBackupFailureAbortsMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	morningPath, workflowPath := seedV1Home(t, home)

	wconn := openRawSQLiteRW(t, workflowPath)
	var pageSize, rootPage int
	if err := wconn.QueryRowContext(t.Context(), `PRAGMA page_size`).Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	if err := wconn.QueryRowContext(t.Context(), `SELECT rootpage FROM sqlite_schema WHERE type = 'table' AND name = 'runs'`).Scan(&rootPage); err != nil {
		t.Fatal(err)
	}
	_ = wconn.Close()

	rawWF, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	start := (rootPage - 1) * pageSize
	end := rootPage * pageSize
	if rootPage <= 1 || end > len(rawWF) {
		t.Fatalf("unexpected runs rootpage=%d pageSize=%d len=%d", rootPage, pageSize, len(rawWF))
	}
	for i := start; i < end; i++ {
		rawWF[i] = 0xFF
	}
	if err := os.WriteFile(workflowPath, rawWF, 0o644); err != nil {
		t.Fatal(err)
	}
	beforeMorning := sha256File(t, morningPath)

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if app != nil {
		_ = app.Close()
	}
	if !errors.Is(err, schema.ErrBackupFailed) {
		t.Fatalf("New() error = %v, want schema.ErrBackupFailed", err)
	}
	if got := sha256File(t, morningPath); got != beforeMorning {
		t.Fatal("first database morning.db was modified despite second database backup failure")
	}
	entries, err := os.ReadDir(filepath.Join(home, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no final or .tmp backup entries after second DB failure, got %v", entries)
	}
}

func TestA9MidMigrationFailureLeavesVersionUnstampedAndRecovers(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	morningPath := filepath.Join(home, "db", "morning.db")
	workflowPath := filepath.Join(home, "db", "workflow.db")
	conn := openRawSQLiteRW(t, workflowPath)
	if _, err := conn.ExecContext(t.Context(), "CREATE VIEW script_call_records AS SELECT 1 AS id;"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if app != nil {
		_ = app.Close()
	}
	if err == nil {
		t.Fatal("expected New() to fail when script_call_records view blocks scriptdb.Migrate")
	}

	mState, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: "morning.db", Path: morningPath})
	if err != nil {
		t.Fatalf("InspectSQLite(morning.db): %v", err)
	}
	wState, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: "workflow.db", Path: workflowPath})
	if err != nil {
		t.Fatalf("InspectSQLite(workflow.db): %v", err)
	}
	if mState.Version >= schema.CurrentVersion {
		t.Fatalf("morning.db version advanced to %d despite scriptdb.Migrate failure", mState.Version)
	}
	if wState.Version >= schema.CurrentVersion {
		t.Fatalf("workflow.db version advanced to %d despite scriptdb.Migrate failure", wState.Version)
	}

	conn2 := openRawSQLiteRW(t, workflowPath)
	if _, err := conn2.ExecContext(t.Context(), "DROP VIEW script_call_records;"); err != nil {
		t.Fatal(err)
	}
	_ = conn2.Close()

	app2, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("second New() after removing blocker failed: %v", err)
	}
	t.Cleanup(func() { _ = app2.Close() })

	mState2, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: "morning.db", Path: morningPath})
	if err != nil || mState2.Version != schema.CurrentVersion {
		t.Fatalf("morning.db after recovery = %+v, err=%v; want version %d", mState2, err, schema.CurrentVersion)
	}
	wState2, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: "workflow.db", Path: workflowPath})
	if err != nil || wState2.Version != schema.CurrentVersion {
		t.Fatalf("workflow.db after recovery = %+v, err=%v; want version %d", wState2, err, schema.CurrentVersion)
	}
}

func TestA10MismatchedSQLiteVersionsUpgradeCleanly(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	morningPath, workflowPath := seedV1Home(t, home)

	wCfg := database.DefaultConfig(database.SQLite)
	wCfg.SQLite.Path = workflowPath
	wh, err := database.Open(t.Context(), wCfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Stamp(t.Context(), wh, schema.CurrentVersion, version.Current(), schema.CurrentHash(database.SQLite)); err != nil {
		_ = wh.Close()
		t.Fatal(err)
	}
	if err := wh.Close(); err != nil {
		t.Fatal(err)
	}

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("New() with workflow.db=v2 and morning.db=v1 failed: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct{ name, path string }{{"morning.db", morningPath}, {"workflow.db", workflowPath}} {
		st, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: pair.name, Path: pair.path})
		if err != nil || st.Version != schema.CurrentVersion {
			t.Fatalf("%s state = %+v err=%v, want version %d", pair.name, st, err, schema.CurrentVersion)
		}
	}
}

func TestA11ConsecutiveFailedUpgradesRetainEarliestAndLatest(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	workflowPath := filepath.Join(home, "db", "workflow.db")
	conn := openRawSQLiteRW(t, workflowPath)
	if _, err := conn.ExecContext(t.Context(), "CREATE VIEW script_call_records AS SELECT 1 AS id;"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	backupsDir := filepath.Join(home, "backups")
	if err := os.MkdirAll(filepath.Join(backupsDir, "user-keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	extTarget := filepath.Join(t.TempDir(), "symlink-target")
	if err := os.MkdirAll(extTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extTarget, "manifest.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantPrefix := fmt.Sprintf("schema-v1-to-v%d-", schema.CurrentVersion)
	if err := os.Symlink(extTarget, filepath.Join(backupsDir, wantPrefix+"20250101T000000.000Z")); err != nil {
		t.Fatal(err)
	}

	cfg, logs := newSchemaTestConfig(t, home)
	for range 5 {
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if app != nil {
			_ = app.Close()
		}
		if err == nil {
			t.Fatal("expected blocked migration to fail")
		}
	}

	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	var managed []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), wantPrefix) {
			continue
		}
		info, lErr := os.Lstat(filepath.Join(backupsDir, e.Name()))
		if lErr == nil && info.Mode()&os.ModeSymlink == 0 {
			managed = append(managed, e.Name())
		}
	}
	if len(managed) != 2 {
		t.Fatalf("expected earliest + latest (2) backups after 5 consecutive failures, got %v", managed)
	}
	if _, err := os.Stat(filepath.Join(backupsDir, "user-keep")); err != nil {
		t.Fatalf("user directory deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(extTarget, "manifest.json")); err != nil {
		t.Fatalf("symlink target deleted: %v", err)
	}
}

func TestA12CustomSQLitePathNamedWorkflowDBDoesNotCollideInBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	outsideDir := t.TempDir()
	customBusinessPath := filepath.Join(outsideDir, "workflow.db")
	execPath := filepath.Join(home, "db", "workflow.db")
	seedSQLiteDatabase(t, customBusinessPath, filepath.Join("testdata", "schema-v1", "morning.sql"))
	seedSQLiteDatabase(t, execPath, filepath.Join("testdata", "schema-v1", "workflow.sql"))

	cfg, logs := newSchemaTestConfig(t, home)
	cfg.Database.SQLitePath = customBusinessPath
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("New() with external workflow.db business path failed: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(filepath.Join(home, "backups"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 backup dir, got %v err=%v", entries, err)
	}
	bakDir := filepath.Join(home, "backups", entries[0].Name())
	bakMorning := filepath.Join(bakDir, "morning.db")
	bakWorkflow := filepath.Join(bakDir, "workflow.db")
	if !sqliteHasTable(t, bakMorning, "channels") || sqliteHasTable(t, bakMorning, "script_call_records") {
		t.Fatal("backup morning.db does not contain business schema")
	}
	if !sqliteHasTable(t, bakWorkflow, "script_call_records") || sqliteHasTable(t, bakWorkflow, "channels") {
		t.Fatal("backup workflow.db does not contain execution schema")
	}
	raw, err := os.ReadFile(filepath.Join(bakDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mf schema.Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatal(err)
	}
	if len(mf.Files) != 2 || mf.Files[0].Source != customBusinessPath || mf.Files[1].Source != execPath {
		t.Fatalf("manifest sources = %+v, want [%s, %s]", mf.Files, customBusinessPath, execPath)
	}
}

func TestA14ManualRestoreFromBackupRecoversPreUpgradeDataAndReupgrades(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home := t.TempDir()
	morningPath, workflowPath := seedV1Home(t, home)

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("initial v1 upgrade failed: %v", err)
	}
	now := sqltype.NormalizeTime(time.Now())
	if err := app.database.Write().WithContext(t.Context()).Create(&model.Setting{
		Key:         "post.upgrade.marker",
		Value:       "must-disappear-after-restore",
		Description: "added after v2 upgrade",
		UpdatedAt:   now,
	}).Error; err != nil {
		_ = app.Close()
		t.Fatal(err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(filepath.Join(home, "backups"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 backup dir, got %v err=%v", entries, err)
	}
	bakDir := filepath.Join(home, "backups", entries[0].Name())

	asideDir := filepath.Join(home, "moved-aside")
	if err := os.MkdirAll(asideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, basePath := range []string{morningPath, workflowPath} {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			src := basePath + suffix
			if _, statErr := os.Stat(src); statErr == nil {
				if err := os.Rename(src, filepath.Join(asideDir, filepath.Base(src))); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for _, pair := range []struct{ src, dst string }{
		{filepath.Join(bakDir, "morning.db"), morningPath},
		{filepath.Join(bakDir, "workflow.db"), workflowPath},
	} {
		raw, err := os.ReadFile(pair.src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair.dst, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	restoredConn := openRawSQLiteRW(t, morningPath)
	var postCount, preCount int
	if err := restoredConn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM settings WHERE key = 'post.upgrade.marker'`).Scan(&postCount); err != nil {
		t.Fatal(err)
	}
	if err := restoredConn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM settings WHERE key = 'v1.fixture.marker'`).Scan(&preCount); err != nil {
		t.Fatal(err)
	}
	_ = restoredConn.Close()
	if postCount != 0 || preCount != 1 {
		t.Fatalf("restored DB has postCount=%d preCount=%d, want 0 and 1", postCount, preCount)
	}

	app2, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("re-upgrade after manual restore failed: %v", err)
	}
	var postAfterReupgrade int
	if err := app2.database.Read().WithContext(t.Context()).Raw(`SELECT COUNT(*) FROM settings WHERE key = 'post.upgrade.marker'`).Scan(&postAfterReupgrade).Error; err != nil {
		_ = app2.Close()
		t.Fatal(err)
	}
	if err := app2.Close(); err != nil {
		t.Fatal(err)
	}
	if postAfterReupgrade != 0 {
		t.Fatalf("post-upgrade row reappeared after restore + re-upgrade")
	}
	entries2, err := os.ReadDir(filepath.Join(home, "backups"))
	if err != nil || len(entries2) != 2 {
		t.Fatalf("expected 2 backups after re-upgrade, got %v err=%v", entries2, err)
	}
}

func TestA15PostgresRestrictedRoleFreshAndLegacyUpgrade(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: postgres")
	}
	dsn := databasetest.PostgresDSN(t)
	ctx := t.Context()
	adminCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse admin DSN: %v", err)
	}
	adminConn, err := pgx.ConnectConfig(ctx, adminCfg)
	if err != nil {
		t.Fatalf("connect admin PG: %v", err)
	}
	t.Cleanup(func() { _ = adminConn.Close(context.Background()) })

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	roleName := "schema_p1_role_" + suffix
	freshSchema := "schema_p1_fresh_" + suffix
	legacySchema := "schema_p1_legacy_" + suffix
	dbName := adminCfg.Database
	const rolePassword = "schema_p1_test_password"

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		c, cErr := pgx.ConnectConfig(cleanCtx, adminCfg)
		if cErr != nil {
			return
		}
		defer func() { _ = c.Close(cleanCtx) }()
		_, _ = c.Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{freshSchema}.Sanitize()+" CASCADE")
		_, _ = c.Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{legacySchema}.Sanitize()+" CASCADE")
		_, _ = c.Exec(cleanCtx, "REVOKE ALL ON DATABASE "+pgx.Identifier{dbName}.Sanitize()+" FROM "+pgx.Identifier{roleName}.Sanitize())
		_, _ = c.Exec(cleanCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{roleName}.Sanitize())
	})

	for _, stmt := range []string{
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE", pgx.Identifier{roleName}.Sanitize(), rolePassword),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", pgx.Identifier{dbName}.Sanitize(), pgx.Identifier{roleName}.Sanitize()),
		fmt.Sprintf("REVOKE CREATE ON DATABASE %s FROM %s", pgx.Identifier{dbName}.Sanitize(), pgx.Identifier{roleName}.Sanitize()),
		fmt.Sprintf("CREATE SCHEMA %s AUTHORIZATION %s", pgx.Identifier{freshSchema}.Sanitize(), pgx.Identifier{roleName}.Sanitize()),
		fmt.Sprintf("CREATE SCHEMA %s AUTHORIZATION %s", pgx.Identifier{legacySchema}.Sanitize(), pgx.Identifier{roleName}.Sanitize()),
	} {
		if _, err := adminConn.Exec(ctx, stmt); err != nil {
			t.Fatalf("setup restricted role (%s): %v", stmt, err)
		}
	}

	buildRoleDSN := func(sch string) string {
		return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable&search_path=%s", roleName, rolePassword, adminCfg.Host, adminCfg.Port, dbName, sch)
	}

	freshHome := t.TempDir()
	freshCfg, freshLogs := newSchemaTestConfig(t, freshHome)
	freshCfg.Database.Backend = "postgres"
	freshCfg.Database.PostgresDSN = buildRoleDSN(freshSchema)
	freshApp, err := New(ctx, *freshCfg, freshLogs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("restricted role fresh PG New() failed: %v", err)
	}
	var hasDBCreate bool
	if err := freshApp.database.Read().WithContext(ctx).Raw("SELECT has_database_privilege(current_user, current_database(), 'CREATE')").Scan(&hasDBCreate).Error; err != nil {
		_ = freshApp.Close()
		t.Fatal(err)
	}
	if hasDBCreate {
		_ = freshApp.Close()
		t.Fatal("restricted role unexpectedly has database-level CREATE")
	}
	if err := freshApp.Close(); err != nil {
		t.Fatal(err)
	}

	legacyDSN := buildRoleDSN(legacySchema)
	preCfg := database.DefaultConfig(database.PostgreSQL)
	preCfg.Postgres.DSN = legacyDSN
	preH, err := database.Open(ctx, preCfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrateStores(ctx, preH, preH); err != nil {
		_ = preH.Close()
		t.Fatal(err)
	}
	if err := preH.Close(); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	legacyHome := t.TempDir()
	legacyCfg, legacyLogs := newSchemaTestConfig(t, legacyHome)
	legacyCfg.Database.Backend = "postgres"
	legacyCfg.Database.PostgresDSN = legacyDSN
	legacyLogs.Service = zerolog.New(zerolog.SyncWriter(&logBuf))
	legacyApp, err := New(ctx, *legacyCfg, legacyLogs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("restricted role legacy PG New() failed: %v", err)
	}
	if err := legacyApp.Close(); err != nil {
		t.Fatal(err)
	}
	logged := logBuf.String()
	if !strings.Contains(logged, `"backup":"none"`) || !strings.Contains(logged, legacySchema) {
		t.Fatalf("expected PG legacy upgrade warning with backup=none and schema name, got: %s", logged)
	}
	if strings.Contains(logged, rolePassword) || strings.Contains(logged, "postgres://") {
		t.Fatalf("PG warning log leaked DSN or password: %s", logged)
	}
}

func TestA16PostgresSearchPathIgnoresFutureSchemaMetaInFallbackSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: postgres")
	}
	dsn := databasetest.PostgresDSN(t)
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	primary := "schema_a16_primary_" + suffix
	fallback := "schema_a16_fallback_" + suffix
	for _, s := range []string{primary, fallback} {
		if _, err := conn.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{s}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = conn.Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{primary}.Sanitize()+" CASCADE")
		_, _ = conn.Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{fallback}.Sanitize()+" CASCADE")
	})

	fallbackMeta := pgx.Identifier{fallback, "schema_meta"}.Sanitize()
	if _, err := conn.Exec(ctx, `
		CREATE TABLE `+fallbackMeta+` (
			id bigint PRIMARY KEY,
			version bigint NOT NULL,
			app_version text NOT NULL,
			schema_hash text NOT NULL,
			updated_at timestamptz NOT NULL
		);
		INSERT INTO `+fallbackMeta+` VALUES (1, 99, 'v9.9.9', 'other-schema-hash', now());
	`); err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", primary+","+fallback)
	u.RawQuery = q.Encode()

	home := t.TempDir()
	cfg, logs := newSchemaTestConfig(t, home)
	cfg.Database.Backend = "postgres"
	cfg.Database.PostgresDSN = u.String()
	app, err := New(ctx, *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("New() failed due to fallback schema's schema_meta: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestA17PostgresConcurrentStartupAdvisoryLock(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: postgres")
	}
	dsn := databasetest.PostgresSchema(t)
	ctx := t.Context()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	apps := make([]*Service, 2)
	start := make(chan struct{})
	for i := range 2 {
		home := t.TempDir()
		cfg, logs := newSchemaTestConfig(t, home)
		cfg.Database.Backend = "postgres"
		cfg.Database.PostgresDSN = dsn
		wg.Go(func() {
			<-start
			app, err := New(ctx, *cfg, logs, auth.Verifiers{})
			apps[i] = app
			errs[i] = err
		})
	}
	close(start)
	wg.Wait()
	for _, app := range apps {
		if app != nil {
			_ = app.Close()
		}
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent PG startup %d failed: %v", i, err)
		}
	}

	verifyCfg := database.DefaultConfig(database.PostgreSQL)
	verifyCfg.Postgres.DSN = dsn
	h, err := database.Open(ctx, verifyCfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	var count int
	var ver int64
	if err := h.Read().WithContext(ctx).Raw("SELECT COUNT(*), MAX(version) FROM schema_meta").Row().Scan(&count, &ver); err != nil {
		t.Fatal(err)
	}
	if count != 1 || ver != schema.CurrentVersion {
		t.Fatalf("schema_meta after concurrent PG startups: count=%d version=%d, want 1 and %d", count, ver, schema.CurrentVersion)
	}
}

func TestUpgradeV7ToV8RebuildsSearchFragmentsWithBackupAndDowngradeGuard(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: v7 to v8 SQLite upgrade")
	}
	t.Parallel()
	home := t.TempDir()
	morningPath := filepath.Join(home, "db", "morning.db")
	workflowPath := filepath.Join(home, "db", "workflow.db")
	adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})

	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("seed New(): %v", err)
	}
	writeRes, err := library.New(db.New(app.database), nil).WriteFile(adminCtx, model.LibraryFileWrite{
		RequestID:   uuid.Must(uuid.NewV7()).String(),
		Path:        "/sample.md",
		IfNoneMatch: "*",
		Content:     "南京 Reviewtoken",
	})
	if err != nil || writeRes.Status != "committed" {
		t.Fatalf("seed WriteFile: %+v %v", writeRes, err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	const oldAnalyzer = "gse-v1.3.1/s_1-2b3063ec552327520bee3c0c5819d6e131ab3db50a60b94641ec90f611c24bcd/v1"
	v7Hash := schema.RegisteredHash(7, database.SQLite)
	for _, dbPath := range []string{morningPath, workflowPath} {
		conn := openRawSQLiteRW(t, dbPath)
		if _, err := conn.ExecContext(t.Context(), `UPDATE schema_meta SET version = 7, schema_hash = ? WHERE id = 1`, v7Hash); err != nil {
			t.Fatalf("downgrade schema_meta in %s: %v", dbPath, err)
		}
		if dbPath == morningPath {
			if _, err := conn.ExecContext(t.Context(), `UPDATE search_generation SET analyzer = ? WHERE id = 1`, oldAnalyzer); err != nil {
				t.Fatalf("seed old analyzer: %v", err)
			}
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}

	querySearchState := func() (analyzer string, revision int64, fragID int64) {
		t.Helper()
		q := url.Values{}
		q.Set("mode", "ro")
		dsn, err := sqlite.FileURI(morningPath, q)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := sql.Open(sqlite.DriverName, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.QueryRowContext(t.Context(), `SELECT analyzer, revision FROM search_generation WHERE id = 1`).Scan(&analyzer, &revision); err != nil {
			t.Fatalf("query search_generation: %v", err)
		}
		if err := conn.QueryRowContext(t.Context(), `SELECT id FROM search_fragments WHERE text LIKE '%Reviewtoken%' LIMIT 1`).Scan(&fragID); err != nil {
			t.Fatalf("query search_fragments: %v", err)
		}
		return analyzer, revision, fragID
	}

	_, _, beforeFragID := querySearchState()

	cfg1, logs1 := newSchemaTestConfig(t, home)
	app1, err := New(t.Context(), *cfg1, logs1, auth.Verifiers{})
	if err != nil {
		t.Fatalf("upgrade v7->v8 New(): %v", err)
	}
	searchRes, err := library.New(db.New(app1.database), nil).Search(adminCtx, model.ContentSearch{Query: "Reviewtoken"})
	if err != nil || len(searchRes.Items) != 1 {
		t.Fatalf("search after upgrade = %+v err=%v, want 1 hit", searchRes, err)
	}
	if err := app1.Close(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(filepath.Join(home, "backups"))
	wantPrefix := fmt.Sprintf("schema-v7-to-v%d-", schema.CurrentVersion)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), wantPrefix) {
		t.Fatalf("expected 1 %s* backup, got entries=%v err=%v", wantPrefix, entries, err)
	}
	for _, name := range []string{"morning.db", "workflow.db"} {
		st, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{Name: name, Path: filepath.Join(home, "db", name)})
		if err != nil || st.Version != schema.CurrentVersion {
			t.Fatalf("upgraded %s state = %+v err=%v, want version %d", name, st, err, schema.CurrentVersion)
		}
	}
	gotAnalyzer, afterRev, afterFragID := querySearchState()
	if gotAnalyzer != lexical.Version {
		t.Fatalf("analyzer = %q, want %q", gotAnalyzer, lexical.Version)
	}
	if afterFragID == beforeFragID {
		t.Fatalf("search_fragments row ID did not rebuild on analyzer bump: %d", afterFragID)
	}

	beforeMorningHash := sha256File(t, morningPath)
	beforeWorkflowHash := sha256File(t, workflowPath)
	_, err = schema.PrepareSQLite(t.Context(), home, []schema.SQLiteTarget{
		{Name: "morning.db", Path: morningPath},
		{Name: "workflow.db", Path: workflowPath},
	}, 7, "v0.0.8", v7Hash, zerolog.Nop())
	if !errors.Is(err, schema.ErrDatabaseTooNew) {
		t.Fatalf("old v7 PrepareSQLite on v8 DB error = %v, want schema.ErrDatabaseTooNew", err)
	}
	if sha256File(t, morningPath) != beforeMorningHash || sha256File(t, workflowPath) != beforeWorkflowHash {
		t.Fatal("refused downgrade mutated v8 database files")
	}

	cfg2, logs2 := newSchemaTestConfig(t, home)
	app2, err := New(t.Context(), *cfg2, logs2, auth.Verifiers{})
	if err != nil {
		t.Fatalf("second startup New(): %v", err)
	}
	if err := app2.Close(); err != nil {
		t.Fatal(err)
	}
	entries2, err := os.ReadDir(filepath.Join(home, "backups"))
	if err != nil || len(entries2) != 1 {
		t.Fatalf("second startup created extra backup: %v err=%v", entries2, err)
	}
	gotAnalyzer2, afterRev2, afterFragID2 := querySearchState()
	if gotAnalyzer2 != lexical.Version || afterRev2 != afterRev || afterFragID2 != afterFragID {
		t.Fatalf("second startup not idempotent: analyzer=%q rev=%d->%d fragID=%d->%d", gotAnalyzer2, afterRev, afterRev2, afterFragID, afterFragID2)
	}
}
