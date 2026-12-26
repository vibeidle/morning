package schema

import (
	"context"
	"database/sql"
	stderrors "errors"
	"fmt"
	"net/url"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database/sqlite"
)

// SQLiteTarget identifies one SQLite database file checked before opening.
type SQLiteTarget struct {
	Name string
	Path string
}

// State captures the observed schema revision of a single SQLite file or PostgreSQL schema.
type State struct {
	Name        string
	Path        string
	Version     int64
	AppVersion  string
	SchemaHash  string
	ObjectCount int
}

// openSQLiteRO opens an existing SQLite file in read-only mode without immutable=1 or query_only(ON)
// so uncommitted WAL frames remain visible and VACUUM INTO can run on the same connection.
// Scalar functions must be registered before sql.Open because modernc.org/sqlite loads them at connect time.
func openSQLiteRO(path string) (*sql.DB, error) {
	if err := sqlite.RegisterScalarFunctions(); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Set("_timezone", "UTC")
	q.Set("_time_format", "sqlite")
	dsn, err := sqlite.FileURI(path, q)
	if err != nil {
		return nil, err
	}
	conn, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)
	return conn, nil
}

// InspectSQLite inspects one SQLite file using a separate read-only connection without mutating the file.
func InspectSQLite(ctx context.Context, target SQLiteTarget) (State, error) {
	st, conn, err := openAndInspectSQLite(ctx, target)
	if conn != nil {
		_ = conn.Close()
	}
	return st, err
}

func openAndInspectSQLite(ctx context.Context, target SQLiteTarget) (State, *sql.DB, error) {
	info, err := os.Stat(target.Path)
	if stderrors.Is(err, os.ErrNotExist) {
		return State{Name: target.Name, Path: target.Path, Version: 0}, nil, nil
	}
	if err != nil {
		return State{}, nil, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("Cannot inspect %s: %v", target.Name, err))
	}
	if info.IsDir() {
		return State{}, nil, ErrInvalidSchemaState.Newf("%s is a directory, not a SQLite database", target.Name)
	}
	if info.Size() == 0 {
		return State{Name: target.Name, Path: target.Path, Version: 0}, nil, nil
	}
	conn, err := openSQLiteRO(target.Path)
	if err != nil {
		return State{}, nil, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("Cannot open %s read-only: %v", target.Name, err))
	}
	st, err := inspectSQLiteConn(ctx, conn, target)
	if err != nil {
		_ = conn.Close()
		return State{}, nil, err
	}
	return st, conn, nil
}

func inspectSQLiteConn(ctx context.Context, conn *sql.DB, target SQLiteTarget) (State, error) {
	var objectCount int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'").Scan(&objectCount); err != nil {
		return State{}, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("%s is not a readable SQLite database: %v", target.Name, err))
	}
	if objectCount == 0 {
		return State{Name: target.Name, Path: target.Path, Version: 0, ObjectCount: 0}, nil
	}
	var hasMeta int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'schema_meta'").Scan(&hasMeta); err != nil {
		return State{}, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("Cannot inspect schema metadata in %s: %v", target.Name, err))
	}
	if hasMeta == 0 {
		return State{Name: target.Name, Path: target.Path, Version: 1, ObjectCount: objectCount}, nil
	}
	var version int64
	var appVersion, schemaHash string
	err := conn.QueryRowContext(ctx, "SELECT version, app_version, schema_hash FROM schema_meta WHERE id = 1").Scan(&version, &appVersion, &schemaHash)
	if stderrors.Is(err, sql.ErrNoRows) {
		var rowCount int
		if countErr := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_meta").Scan(&rowCount); countErr != nil {
			return State{}, ErrInvalidSchemaState.Wrap(countErr, fmt.Sprintf("Cannot count schema metadata rows in %s: %v", target.Name, countErr))
		}
		if rowCount == 0 {
			return State{Name: target.Name, Path: target.Path, Version: 1, ObjectCount: objectCount}, nil
		}
		return State{}, ErrInvalidSchemaState.Newf("%s has schema_meta rows without id = 1", target.Name)
	}
	if err != nil {
		return State{}, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("Cannot read schema_meta from %s: %v", target.Name, err))
	}
	if version < 1 {
		return State{}, ErrInvalidSchemaState.Newf("%s has invalid schema version %d", target.Name, version)
	}
	return State{
		Name:        target.Name,
		Path:        target.Path,
		Version:     version,
		AppVersion:  appVersion,
		SchemaHash:  schemaHash,
		ObjectCount: objectCount,
	}, nil
}

// InspectPostgres inspects schema_meta and legacy tables strictly within current_schema().
func InspectPostgres(ctx context.Context, conn *sql.Conn) (State, error) {
	schemaName, err := currentPostgresSchema(ctx, conn)
	if err != nil {
		return State{}, err
	}
	var hasMeta bool
	if err := conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema()
			  AND c.relname = 'schema_meta'
			  AND c.relkind IN ('r', 'p')
		)
	`).Scan(&hasMeta); err != nil {
		return State{}, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("Cannot inspect schema_meta in PostgreSQL schema %q", schemaName))
	}
	if hasMeta {
		metaTable := pgx.Identifier{schemaName, "schema_meta"}.Sanitize()
		var version int64
		var appVersion, schemaHash string
		err := conn.QueryRowContext(ctx, "SELECT version, app_version, schema_hash FROM "+metaTable+" WHERE id = 1").Scan(&version, &appVersion, &schemaHash)
		if err == nil {
			if version < 1 {
				return State{}, ErrInvalidSchemaState.Newf("PostgreSQL schema %q has invalid schema version %d", schemaName, version)
			}
			return State{
				Name:       schemaName,
				Version:    version,
				AppVersion: appVersion,
				SchemaHash: schemaHash,
			}, nil
		}
		if !stderrors.Is(err, sql.ErrNoRows) {
			return State{}, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("Cannot read schema_meta in PostgreSQL schema %q", schemaName))
		}
		var rowCount int
		if countErr := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+metaTable).Scan(&rowCount); countErr != nil {
			return State{}, ErrInvalidSchemaState.Wrap(countErr, fmt.Sprintf("Cannot count schema_meta rows in PostgreSQL schema %q", schemaName))
		}
		if rowCount > 0 {
			return State{}, ErrInvalidSchemaState.Newf("PostgreSQL schema %q has schema_meta rows without id = 1", schemaName)
		}
	}
	var legacyCount int
	if err := conn.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relname IN ('channels', 'settings')
		  AND c.relkind IN ('r', 'p')
	`).Scan(&legacyCount); err != nil {
		return State{}, ErrInvalidSchemaState.Wrap(err, fmt.Sprintf("Cannot inspect tables in PostgreSQL schema %q", schemaName))
	}
	if legacyCount == 2 {
		return State{Name: schemaName, Version: 1}, nil
	}
	return State{Name: schemaName, Version: 0}, nil
}

func currentPostgresSchema(ctx context.Context, conn *sql.Conn) (string, error) {
	var schemaName string
	if err := conn.QueryRowContext(ctx, "SELECT COALESCE(current_schema(), '')").Scan(&schemaName); err != nil {
		return "", ErrInvalidSchemaState.Wrap(err, "Cannot resolve PostgreSQL current_schema()")
	}
	if schemaName == "" {
		return "", ErrInvalidSchemaState.New("PostgreSQL current_schema() is empty; configure a valid search_path")
	}
	return schemaName, nil
}

// CheckDowngrade returns ErrDatabaseTooNew when any inspected state exceeds supportedVersion.
func CheckDowngrade(states []State, supportedVersion int64, currentAppVersion string) error {
	for _, st := range states {
		if st.Version <= supportedVersion {
			continue
		}
		migratedBy := ""
		if st.AppVersion != "" {
			migratedBy = fmt.Sprintf(" (last migrated by morning %s)", st.AppVersion)
		}
		detail := fmt.Sprintf(
			"%s is at schema version %d%s; this build (%s) supports up to version %d. No database changes were made.",
			st.Name, st.Version, migratedBy, currentAppVersion, supportedVersion,
		)
		return ErrDatabaseTooNew.New(detail)
	}
	return nil
}

// EffectiveFromVersion computes the minimum non-fresh schema version across states, or 0 if all are fresh.
func EffectiveFromVersion(states []State) int64 {
	var from int64
	for _, st := range states {
		if st.Version < 1 {
			continue
		}
		if from == 0 || st.Version < from {
			from = st.Version
		}
	}
	return from
}

// WarnHashMismatch logs a warning when a database is already at targetVersion with a different recorded fingerprint.
func WarnHashMismatch(states []State, targetVersion int64, expectedHash string, logger zerolog.Logger) {
	if expectedHash == "" {
		return
	}
	for _, st := range states {
		if st.Version == targetVersion && st.SchemaHash != "" && st.SchemaHash != expectedHash {
			logger.Warn().
				Str("database", st.Name).
				Int64("version", st.Version).
				Str("recordedHash", st.SchemaHash).
				Str("expectedHash", expectedHash).
				Msg("Database schema hash differs from this build at the same schema version; continuing migration without backup")
		}
	}
}
