package database

import (
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// Backend is a supported database backend. Connection failures do not switch backends.
type Backend string

const (
	// SQLite uses a local file.
	SQLite Backend = "sqlite"
	// PostgreSQL uses an explicitly configured server.
	PostgreSQL Backend = "postgres"
)

// PoolConfig configures the database/sql pool; zero lifetime/idle time disables proactive eviction.
type PoolConfig struct {
	MaxOpen     int
	MaxIdle     int
	MaxLifetime time.Duration
	MaxIdleTime time.Duration
}

// SQLiteConfig accepts only file paths; paths cannot override controlled PRAGMAs or create in-memory databases.
type SQLiteConfig struct {
	Path        string
	BusyTimeout time.Duration
	// Reader.MaxOpen=0 shares the main pool for reads and writes; it is not passed to sql.DB as unlimited connections.
	Reader PoolConfig
}

// PostgresConfig uses pgx's standard DSN parsing without concatenating passwords or implicitly disabling TLS.
type PostgresConfig struct {
	DSN                  string
	PreferSimpleProtocol bool
}

// Config is the connection configuration. Start with DefaultConfig and override explicit values; it reads no environment and owns no business tables.
type Config struct {
	Backend     Backend
	Pool        PoolConfig
	SQLite      SQLiteConfig
	Postgres    PostgresConfig
	OpenTimeout time.Duration
	// SlowThreshold=0 disables slow query logs without affecting error logs.
	SlowThreshold time.Duration
}

// DefaultConfig returns complete defaults; callers must still provide a SQLite path or PostgreSQL DSN.
// SQLite defaults to one read/write connection, a 5s busy timeout, and no separate reader; PostgreSQL defaults to 10/5
// maximum/idle connections and a 1h maximum lifetime. The open timeout is 10s and slow query threshold 200ms.
// An unknown backend produces configuration that fails Validate; a zero Config is not a substitute for defaults.
func DefaultConfig(backend Backend) Config {
	c := Config{Backend: backend, OpenTimeout: 10 * time.Second, SlowThreshold: 200 * time.Millisecond}
	if backend == SQLite {
		c.Pool = PoolConfig{MaxOpen: 1, MaxIdle: 1}
		c.SQLite.BusyTimeout = 5 * time.Second
	} else if backend == PostgreSQL {
		c.Pool = PoolConfig{MaxOpen: 10, MaxIdle: 5, MaxLifetime: time.Hour}
	}
	return c
}

// Validate rejects invalid or conflicting configuration without replacing explicit zero values with defaults.
func (c Config) Validate() error {
	if c.OpenTimeout <= 0 || c.SlowThreshold < 0 {
		return configError("invalid timeout")
	}
	if !validPool(c.Pool) {
		return configError("invalid connection pool")
	}
	switch c.Backend {
	case SQLite:
		if strings.TrimSpace(c.SQLite.Path) == "" || c.SQLite.Path == ":memory:" || strings.HasPrefix(c.SQLite.Path, "file:") || strings.ContainsRune(c.SQLite.Path, 0) {
			return configError("SQLite requires a file path")
		}
		if c.Pool.MaxOpen != 1 {
			return configError("SQLite requires one writer connection")
		}
		if c.SQLite.BusyTimeout < time.Millisecond || c.SQLite.BusyTimeout.Milliseconds() > 2147483647 {
			return configError("invalid SQLite busy timeout")
		}
		if c.SQLite.Reader.MaxOpen == 0 {
			if c.SQLite.Reader != (PoolConfig{}) {
				return configError("disabled reader must have zero pool settings")
			}
		} else if !validPool(c.SQLite.Reader) {
			return configError("invalid SQLite reader pool")
		}
		if c.Postgres != (PostgresConfig{}) {
			return configError("PostgreSQL options with SQLite backend")
		}
	case PostgreSQL:
		if strings.TrimSpace(c.Postgres.DSN) == "" {
			return configError("PostgreSQL requires a DSN")
		}
		if c.SQLite != (SQLiteConfig{}) {
			return configError("SQLite options with PostgreSQL backend")
		}
	default:
		return configError("unsupported database backend")
	}
	return nil
}

func validPool(c PoolConfig) bool {
	return c.MaxOpen > 0 && c.MaxIdle >= 0 && c.MaxIdle <= c.MaxOpen && c.MaxLifetime >= 0 && c.MaxIdleTime >= 0
}
func configError(message string) error {
	return errors.ErrInvalidArgument.New("database: " + message)
}
