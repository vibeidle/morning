package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/vibeidle/morning/pkg/database/sqlite"
)

type snapshot struct {
	Schema map[string]string `json:"schema"`
	Counts map[string]int64  `json:"counts"`
	Busy   map[string]int64  `json:"busy"`
}

func quoteID(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// sqliteDB opens cold copies in query-only mode so integrity checks include CHECK expressions that SQLite skips in read-only mode.
func sqliteDB(path string) (*sql.DB, error) {
	q := url.Values{"mode": {"rw"}, "_pragma": {"busy_timeout(5000)", "query_only(ON)"}}
	dsn, err := sqlite.FileURI(path, q)
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", dsn)
}

func sqliteSnapshot(ctx context.Context, home string, paths ...string) (snapshot, error) {
	s := snapshot{Schema: map[string]string{}, Counts: map[string]int64{}, Busy: map[string]int64{}}
	for _, rel := range paths {
		if err := sqliteFileSnapshot(ctx, filepath.Join(home, rel), rel, &s); err != nil {
			return s, err
		}
	}
	return s, nil
}

// sqliteFileSnapshot records the original DDL so comparisons include defaults, constraints, and partial or expression indexes.
func sqliteFileSnapshot(ctx context.Context, path, rel string, s *snapshot) error {
	db, err := sqliteDB(path)
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("SQLite integrity check failed: %s", path)
	}
	rows, err := db.QueryContext(ctx, "SELECT type,name,coalesce(sql,'') FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%' ORDER BY type,name")
	if err != nil {
		return err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var kind, name, ddl string
		if err := rows.Scan(&kind, &name, &ddl); err != nil {
			return err
		}
		s.Schema[rel+":"+kind+":"+name] = ddl
		if kind == "table" {
			tables = append(tables, name)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return tableCounts(ctx, db, rel, tables, s)
}

// sqlitePaths includes existing Channel backup files on either backend, even when new backups are disabled.
func (o *operation) sqlitePaths(ctx context.Context, home string) ([]string, error) {
	var paths []string
	var db *sql.DB
	var err error
	if o.cfg.Backend == "sqlite" {
		paths = []string{o.cfg.SQLitePath, "db/workflow.db"}
		for _, path := range paths {
			if _, err := os.Stat(filepath.Join(home, path)); err != nil {
				return nil, fmt.Errorf("required database missing: %s", path)
			}
		}
		db, err = sqliteDB(filepath.Join(home, o.cfg.SQLitePath))
	} else {
		db, err = sql.Open("pgx", os.Getenv(o.cfg.PostgresEnv))
		if err != nil {
			return nil, errorsSafePG(err)
		}
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT id FROM channels ORDER BY id")
	if err != nil {
		if o.cfg.Backend == "postgres" {
			return nil, errorsSafePG(err)
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			if o.cfg.Backend == "postgres" {
				return nil, errorsSafePG(err)
			}
			return nil, err
		}
		path := filepath.Join("backup", id, "db", "backup.db")
		if _, err := os.Stat(filepath.Join(home, path)); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		if o.cfg.Backend == "postgres" {
			return nil, errorsSafePG(err)
		}
		return nil, err
	}
	return paths, nil
}

func tableCounts(ctx context.Context, db *sql.DB, prefix string, tables []string, s *snapshot) error {
	for _, table := range tables {
		if err := tableCount(ctx, db, prefix, table, quoteID(table), s); err != nil {
			return err
		}
	}
	return nil
}

func tableCount(ctx context.Context, db *sql.DB, prefix, table, qualified string, s *snapshot) error {
	var count int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+qualified).Scan(&count); err != nil {
		return err
	}
	key := prefix + ":" + table
	s.Counts[key] = count
	return tableBusy(ctx, db, prefix, table, qualified, s)
}

// tableBusy excludes pending outbox targets because drafts can hold them before they become claimable.
func tableBusy(ctx context.Context, db *sql.DB, prefix, table, qualified string, s *snapshot) error {
	key := prefix + ":" + table
	predicate := ""
	switch table {
	case "outbox":
		predicate = "status IN ('pending','running','scheduled')"
	case "outbox_targets":
		predicate = "status = 'running'"
	case "runs", "tool_calls":
		predicate = "status = 'running'"
	case "step_runs":
		predicate = "status IN ('pending','running')"
	case "agent_session_entries":
		predicate = "status IN ('pending','running') OR execution ->> 'status' = 'running'"
	}
	if predicate != "" {
		var count int64
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+qualified+" WHERE "+predicate).Scan(&count); err != nil {
			return err
		}
		s.Busy[key] = count
	}
	return nil
}

func sqliteIdle(ctx context.Context, home string, paths []string) error {
	s := snapshot{Busy: map[string]int64{}}
	for _, path := range paths {
		dsn, err := sqlite.FileURI(filepath.Join(home, path), url.Values{"mode": {"ro"}})
		if err != nil {
			return err
		}
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			return err
		}
		defer db.Close()
		rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_schema WHERE type='table'")
		if err != nil {
			return err
		}
		var tables []string
		for rows.Next() {
			var table string
			if err := rows.Scan(&table); err != nil {
				rows.Close()
				return err
			}
			tables = append(tables, table)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, table := range tables {
			if err := tableBusy(ctx, db, path, table, quoteID(table), &s); err != nil {
				return err
			}
		}
	}
	return s.quiet()
}

func postgresSnapshot(ctx context.Context, dsn string) (snapshot, error) {
	namespace, err := postgresCurrentSchema(ctx, dsn)
	if err != nil {
		return snapshot{}, err
	}
	return postgresSchemaSnapshot(ctx, dsn, namespace)
}

func postgresCurrentSchema(ctx context.Context, dsn string) (string, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return "", errorsSafePG(err)
	}
	defer db.Close()
	var namespace sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&namespace); err != nil {
		return "", errorsSafePG(err)
	}
	if !namespace.Valid {
		return "", fmt.Errorf("PostgreSQL search_path has no effective schema")
	}
	return namespace.String, nil
}

// emptyPostgres rejects restore targets containing user objects, including standalone types and functions.
func emptyPostgres(ctx context.Context, dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return errorsSafePG(err)
	}
	defer db.Close()
	var populated bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT FROM pg_namespace n WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		AND (n.nspname <> 'public' OR EXISTS (
			SELECT FROM pg_depend d WHERE d.refclassid='pg_namespace'::regclass AND d.refobjid=n.oid)))`).Scan(&populated)
	if err != nil {
		return errorsSafePG(err)
	}
	if populated {
		return fmt.Errorf("restore database is not empty; refusing to modify it")
	}
	return nil
}

// postgresSchemaSnapshot reads catalog definitions with a fixed search path so source and restore agree on column types, defaults, and index expressions and predicates.
func postgresSchemaSnapshot(ctx context.Context, dsn, namespace string) (snapshot, error) {
	s := snapshot{Schema: map[string]string{}, Counts: map[string]int64{}, Busy: map[string]int64{}}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return s, errorsSafePG(err)
	}
	cfg.RuntimeParams["search_path"] = quoteID(namespace)
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	queries := []string{
		`SELECT 'relation:'||n.nspname||'.'||c.relname, json_build_array(c.relkind,c.relpersistence,c.reloptions,c.relrowsecurity,c.relforcerowsecurity)::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' AND c.relkind IN ('r','p','v','m','S','f')`,
		`SELECT 'column:'||n.nspname||'.'||c.relname||'.'||a.attname, json_build_array(a.attnum,format_type(a.atttypid,a.atttypmod),a.attnotnull,pg_get_expr(d.adbin,d.adrelid),a.attidentity,a.attgenerated,a.attcollation::regcollation::text)::text FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid JOIN pg_namespace n ON n.oid=c.relnamespace LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum WHERE a.attnum>0 AND NOT a.attisdropped AND c.relkind IN ('r','p','v','m','f') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`,
		`SELECT 'index:'||n.nspname||'.'||c.relname, json_build_array(pg_get_indexdef(i.indexrelid),i.indisvalid,i.indisready)::text FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`,
		`SELECT 'constraint:'||n.nspname||'.'||coalesce(c.conrelid::regclass::text,'')||'.'||c.conname, json_build_array(pg_get_constraintdef(c.oid),c.convalidated)::text FROM pg_constraint c JOIN pg_namespace n ON n.oid=c.connamespace WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`,
		`SELECT 'view:'||n.nspname||'.'||c.relname, pg_get_viewdef(c.oid) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('v','m') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`,
		`SELECT 'trigger:'||n.nspname||'.'||c.relname||'.'||t.tgname, pg_get_triggerdef(t.oid) FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE NOT t.tgisinternal AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`,
	}
	for _, query := range queries {
		rows, err := db.QueryContext(ctx, query+" AND n.nspname=$1", namespace)
		if err != nil {
			return s, errorsSafePG(err)
		}
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				rows.Close()
				return s, errorsSafePG(err)
			}
			s.Schema["postgres:"+key] = value
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return s, errorsSafePG(err)
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT n.nspname,c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' AND n.nspname=$1 ORDER BY 1,2`, namespace)
	if err != nil {
		return s, errorsSafePG(err)
	}
	defer rows.Close()
	for rows.Next() {
		var schema, table string
		if err := rows.Scan(&schema, &table); err != nil {
			return s, errorsSafePG(err)
		}
		if err := tableCount(ctx, db, "postgres:"+schema, table, quoteID(schema)+"."+quoteID(table), &s); err != nil {
			return s, errorsSafePG(err)
		}
	}
	return s, errorsSafePG(rows.Err())
}

func errorsSafePG(err error) error {
	if err == nil {
		return nil
	}
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		return fmt.Errorf("PostgreSQL query failed (SQLSTATE %s): %s", pg.Code, pg.Message)
	}
	return fmt.Errorf("PostgreSQL connection/catalog query failed (DSN withheld)")
}

func (o *operation) snapshot(ctx context.Context, home string) (snapshot, error) {
	paths, err := o.sqlitePaths(ctx, home)
	if err != nil {
		return snapshot{}, err
	}
	s, err := sqliteSnapshot(ctx, home, paths...)
	if err != nil {
		return s, err
	}
	if o.cfg.Backend == "postgres" {
		pg, err := postgresSnapshot(ctx, os.Getenv(o.cfg.PostgresEnv))
		if err != nil {
			return s, err
		}
		maps.Copy(s.Schema, pg.Schema)
		maps.Copy(s.Counts, pg.Counts)
		maps.Copy(s.Busy, pg.Busy)
	}
	if len(s.Schema) == 0 {
		return s, fmt.Errorf("empty schema; refusing to upgrade an unverified database")
	}
	return s, nil
}

func (s snapshot) quiet() error {
	for _, key := range slices.Sorted(maps.Keys(s.Busy)) {
		if s.Busy[key] != 0 {
			return fmt.Errorf("in-flight work / queue backlog: %s=%d; drain before upgrading", key, s.Busy[key])
		}
	}
	return nil
}

func compatible(before, after snapshot) error {
	keys := map[string]bool{}
	for k := range before.Schema {
		keys[k] = true
	}
	for k := range after.Schema {
		keys[k] = true
	}
	var changed []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if before.Schema[k] != after.Schema[k] {
			changed = append(changed, k)
		}
	}
	if len(changed) != 0 {
		return fmt.Errorf("rollback refused: schema changed (%s); version rollback is not data rollback", strings.Join(changed, ", "))
	}
	return nil
}
