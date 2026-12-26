package schema

import (
	"context"
	"database/sql/driver"
	"fmt"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const pgUnlockTimeout = 5 * time.Second

// PreparePostgres acquires a schema-scoped session advisory lock on a pinned connection,
// inspects the current schema, refuses downgrades, logs upgrade warnings without leaking DSN,
// and returns a release function that unlocks and closes the pinned connection.
func PreparePostgres(
	ctx context.Context,
	h *database.Handle,
	targetVersion int64,
	appVersion string,
	expectedHash string,
	logger zerolog.Logger,
) (State, func() error, error) {
	sqlDB, err := h.Write().DB()
	if err != nil {
		return State{}, nil, errors.Wrap(err, "schema: postgres sql db")
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return State{}, nil, errors.Wrap(err, "schema: pin postgres connection")
	}
	closeBad := func() {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
	}
	schemaName, err := currentPostgresSchema(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return State{}, nil, err
	}
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock(hashtextextended('morning.schema:' || current_schema(), 0))"); err != nil {
		_ = conn.Close()
		return State{}, nil, errors.Wrap(err, fmt.Sprintf("schema: acquire advisory lock for %q", schemaName))
	}
	release := func() error {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgUnlockTimeout)
		defer cancel()
		var unlocked bool
		unlockErr := conn.QueryRowContext(unlockCtx, "SELECT pg_advisory_unlock(hashtextextended('morning.schema:' || current_schema(), 0))").Scan(&unlocked)
		if unlockErr != nil || !unlocked {
			closeBad()
			if unlockErr != nil {
				return errors.Wrap(unlockErr, "schema: release postgres advisory lock")
			}
			return errors.ErrInternal.New("schema: postgres advisory lock was not held on release")
		}
		return conn.Close()
	}

	state, err := InspectPostgres(ctx, conn)
	if err != nil {
		if relErr := release(); relErr != nil {
			xlog.WithError(logger.Warn(), relErr).Str("schema", schemaName).Msg("Failed to release PostgreSQL advisory lock after inspection error")
		}
		return State{}, nil, err
	}
	if err := CheckDowngrade([]State{state}, targetVersion, appVersion); err != nil {
		if relErr := release(); relErr != nil {
			xlog.WithError(logger.Warn(), relErr).Str("schema", schemaName).Msg("Failed to release PostgreSQL advisory lock after downgrade refusal")
		}
		return State{}, nil, err
	}
	WarnHashMismatch([]State{state}, targetVersion, expectedHash, logger)
	if state.Version >= 1 && state.Version < targetVersion {
		logger.Warn().
			Int64("from", state.Version).
			Int64("to", targetVersion).
			Str("schema", state.Name).
			Str("backup", "none").
			Msg("Upgrading PostgreSQL schema without automatic backup; back up first with pg_dump or scripts/upgrade")
	} else if state.Version == 0 {
		logger.Info().
			Int64("to", targetVersion).
			Str("schema", state.Name).
			Msg("Initializing fresh PostgreSQL schema")
	}
	return state, release, nil
}

// Stamp ensures schema_meta exists and records targetVersion monotonically without allowing regression.
func Stamp(ctx context.Context, h *database.Handle, targetVersion int64, appVersion, schemaHash string) error {
	if err := h.AutoMigrate(ctx, &Meta{}); err != nil {
		return err
	}
	now := sqltype.NormalizeTime(time.Now())
	res := h.Write().WithContext(ctx).Exec(
		`INSERT INTO schema_meta (id, version, app_version, schema_hash, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET
			version = excluded.version,
			app_version = excluded.app_version,
			schema_hash = excluded.schema_hash,
			updated_at = excluded.updated_at
		 WHERE schema_meta.version <= excluded.version`,
		int64(1), targetVersion, appVersion, schemaHash, now,
	)
	if res.Error != nil {
		return errors.Wrap(res.Error, "schema: stamp version")
	}
	if res.RowsAffected == 0 {
		return ErrVersionRegression.Newf("Recorded schema version is newer than target version %d", targetVersion)
	}
	return nil
}
