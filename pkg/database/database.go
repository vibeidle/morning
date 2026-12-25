package database

import (
	"context"
	"database/sql"
	stderrors "errors"
	"fmt"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	"github.com/vibeidle/morning/pkg/database/sqlite"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Handle owns a database's pools. Create it only with Open and never copy it; Read/Write do not transfer ownership of closing.
type Handle struct {
	backend        Backend
	read, write    *gorm.DB
	reader, writer *sql.DB
	closeOnce      sync.Once
	closeErr       error
}

// Open opens and probes a database without creating parent directories, migrating business tables, or switching backends on failure.
// ctx controls probing and queries; the SQLite driver's connection-opening PRAGMA phase is also bounded by BusyTimeout.
func Open(ctx context.Context, config Config, log zerolog.Logger) (*Handle, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, config.OpenTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h := &Handle{backend: config.Backend}
	var err error
	if config.Backend == SQLite {
		err = sqlite.RegisterScalarFunctions()
		var dsn string
		if err == nil {
			dsn, err = sqliteDSN(config.SQLite, false)
		}
		if err == nil {
			h.writer, err = sql.Open(sqlite.DriverName, dsn)
		}
	} else {
		var pg *pgx.ConnConfig
		pg, err = pgx.ParseConfig(config.Postgres.DSN)
		if err == nil {
			pg.RuntimeParams["timezone"] = "UTC"
			pg.RuntimeParams["client_encoding"] = "UTF8"
			if config.Postgres.PreferSimpleProtocol {
				pg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
			}
			h.writer = stdlib.OpenDB(*pg, stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
				conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC}})
				conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamp", OID: pgtype.TimestampOID, Codec: &pgtype.TimestampCodec{ScanLocation: time.UTC}})
				return nil
			}))
		}
	}
	if err != nil {
		return nil, errors.Wrap(err, "database: open connection")
	}
	fail := func(err error) (*Handle, error) {
		return nil, stderrors.Join(errors.Wrap(err, "database: initialize connection"), h.Close())
	}
	setPool(h.writer, config.Pool)
	if err = h.writer.PingContext(ctx); err != nil {
		return fail(err)
	}
	if err = verify(ctx, h.writer, config.Backend, false); err != nil {
		return fail(err)
	}
	h.write, err = newGORM(h.writer, config, log)
	if err != nil {
		return fail(err)
	}
	h.reader, h.read = h.writer, h.write
	if config.Backend == SQLite && config.SQLite.Reader.MaxOpen > 0 {
		dsn, dsnErr := sqliteDSN(config.SQLite, true)
		if dsnErr != nil {
			return fail(dsnErr)
		}
		h.reader, err = sql.Open(sqlite.DriverName, dsn)
		if err != nil {
			return fail(err)
		}
		setPool(h.reader, config.SQLite.Reader)
		if err = h.reader.PingContext(ctx); err != nil {
			return fail(err)
		}
		if err = verify(ctx, h.reader, SQLite, true); err != nil {
			return fail(err)
		}
		h.read, err = newGORM(h.reader, config, log)
		if err != nil {
			return fail(err)
		}
	}
	return h, nil
}

func newGORM(pool *sql.DB, c Config, log zerolog.Logger) (*gorm.DB, error) {
	var dialect gorm.Dialector = sqlite.New(sqlite.Config{Conn: pool})
	if c.Backend == PostgreSQL {
		dialect = postgres.New(postgres.Config{Conn: pool})
	}
	return gorm.Open(dialect, &gorm.Config{
		DisableAutomaticPing: true,
		TranslateError:       false,
		Logger:               newLogger(log, c.Backend, c.SlowThreshold),
		NowFunc:              func() time.Time { return sqltype.NormalizeTime(time.Now()) },
		NamingStrategy:       schema.NamingStrategy{IdentifierMaxLength: 63},
	})
}

func sqliteDSN(c SQLiteConfig, reader bool) (string, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout("+strconv.FormatInt(c.BusyTimeout.Milliseconds(), 10)+")")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Set("_timezone", "UTC")
	q.Set("_time_format", "sqlite")
	if reader {
		q.Set("mode", "ro")
		q.Set("_txlock", "deferred")
		q.Add("_pragma", "query_only(ON)")
	} else {
		q.Set("mode", "rwc")
		q.Set("_txlock", "immediate")
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(FULL)")
	}
	return sqlite.FileURI(c.Path, q)
}

func verify(ctx context.Context, pool *sql.DB, backend Backend, reader bool) error {
	if backend == PostgreSQL {
		var encoding string
		if err := pool.QueryRowContext(ctx, "SHOW server_encoding").Scan(&encoding); err != nil {
			return err
		}
		if encoding != "UTF8" {
			return configError("PostgreSQL requires UTF8 server encoding")
		}
		return nil
	}
	var mode string
	if err := pool.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return configError("SQLite WAL is unavailable")
	}
	var foreignKeys, jsonOK int
	if err := pool.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		return err
	}
	if foreignKeys != 1 {
		return configError("SQLite foreign keys are disabled")
	}
	if err := pool.QueryRowContext(ctx, "SELECT json_valid('{}')").Scan(&jsonOK); err != nil {
		return err
	}
	if jsonOK != 1 {
		return configError("SQLite JSON functions are unavailable")
	}
	if reader {
		var queryOnly int
		if err := pool.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly); err != nil {
			return err
		}
		if queryOnly != 1 {
			return configError("SQLite reader is not read-only")
		}
	}
	return nil
}

func setPool(db *sql.DB, c PoolConfig) {
	db.SetMaxOpenConns(c.MaxOpen)
	db.SetMaxIdleConns(c.MaxIdle)
	db.SetConnMaxLifetime(c.MaxLifetime)
	db.SetConnMaxIdleTime(c.MaxIdleTime)
}

// Read returns a root session for queries without write side effects. It shares Write's pool by default and does not guarantee permission isolation.
func (h *Handle) Read() *gorm.DB { return h.read }

// Write returns a root session for writes and transactions.
func (h *Handle) Write() *gorm.DB { return h.write }

// Backend returns the backend so business storage can select optimizations verified on both databases.
func (h *Handle) Backend() Backend { return h.backend }

// PoolStats contains statistics for both access paths; with SeparateReader=false, both come from the same pool.
type PoolStats struct {
	Writer, Reader sql.DBStats
	SeparateReader bool
}

// Stats returns a snapshot of native database/sql statistics without starting background monitoring.
func (h *Handle) Stats() PoolStats {
	return PoolStats{Writer: h.writer.Stats(), Reader: h.reader.Stats(), SeparateReader: h.reader != h.writer}
}

const closeWaitTimeout = 5 * time.Second

// Close waits for in-use read/write connections to reach zero, then closes all owned pools, closing shared pools only once.
// Callers must stop and join business work first; waiting covers connections still rolling back or being returned after cancellation, not a substitute for joining.
// Each Handle waits at most 5 seconds; a timeout returns ErrCloseTimeout with in-use counts and still closes the pools.
// Repeated calls return the same result, including wait timeouts and pool close errors.
func (h *Handle) Close() error {
	h.closeOnce.Do(func() {
		h.closeErr = h.waitIdle()
		if h.reader != nil && h.reader != h.writer {
			h.closeErr = stderrors.Join(h.closeErr, h.reader.Close())
		}
		if h.writer != nil {
			h.closeErr = stderrors.Join(h.closeErr, h.writer.Close())
		}
	})
	return h.closeErr
}

func (h *Handle) waitIdle() error {
	deadline := time.Now().Add(closeWaitTimeout)
	for {
		var writer, reader int
		if h.writer != nil {
			writer = h.writer.Stats().InUse
		}
		separateReader := h.reader != nil && h.reader != h.writer
		if separateReader {
			reader = h.reader.Stats().InUse
		}
		if writer == 0 && reader == 0 {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if separateReader {
				return fmt.Errorf("%w: writer=%d, reader=%d", ErrCloseTimeout, writer, reader)
			}
			return fmt.Errorf("%w: writer=%d", ErrCloseTimeout, writer)
		}
		time.Sleep(min(10*time.Millisecond, remaining))
	}
}

// AutoMigrate synchronously migrates the current models supplied by the caller. Call only before business startup; no versions are recorded.
// The entire call does not guarantee atomic rollback, so module initialization must be idempotent; the adapter pins a connection for SQLite rebuilds.
func (h *Handle) AutoMigrate(ctx context.Context, models ...any) error {
	return errors.Wrap(h.write.WithContext(ctx).AutoMigrate(models...), "database: auto migrate")
}
