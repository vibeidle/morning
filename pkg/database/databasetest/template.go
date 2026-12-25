package databasetest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database"
)

type templates struct {
	initialize func(context.Context, *database.Handle) error
	tempRoot   string
	mu         sync.Mutex
	entries    map[string]func() (*snapshot, error)
}

type snapshot struct {
	config   database.Config
	name     string
	dsn      string
	fallback bool
	remove   func() error
	admin    *pgx.Conn
	adminMu  sync.Mutex
}

func newTemplates(initialize func(context.Context, *database.Handle) error) *templates {
	return &templates{initialize: initialize, tempRoot: os.TempDir(), entries: make(map[string]func() (*snapshot, error))}
}

func (s *templates) get(backend database.Backend, dsn string) (*snapshot, error) {
	key := string(backend) + dsn
	s.mu.Lock()
	get, ok := s.entries[key]
	if !ok {
		get = sync.OnceValues(func() (*snapshot, error) { return s.create(backend, dsn) })
		s.entries[key] = get
	}
	s.mu.Unlock()
	return get()
}

// close runs after all test cleanups, never in the first test that used a template.
func (s *templates) close() error {
	var errs []error
	for _, get := range s.entries {
		snapshot, _ := get()
		if snapshot != nil && snapshot.remove != nil {
			errs = append(errs, snapshot.remove())
		}
	}
	return errors.Join(errs...)
}

func testConfig(backend database.Backend) database.Config {
	cfg := database.DefaultConfig(backend)
	if backend == database.PostgreSQL {
		cfg.Pool.MaxOpen, cfg.Pool.MaxIdle = 10, 5
	}
	return cfg
}

func (s *templates) create(backend database.Backend, dsn string) (*snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	snap := &snapshot{config: testConfig(backend), dsn: dsn}
	var namespace string
	if backend == database.SQLite {
		dir, err := os.MkdirTemp(s.tempRoot, "morningtest_template_")
		if err != nil {
			return snap, err
		}
		snap.name = dir
		snap.remove = func() error { return os.RemoveAll(dir) }
		snap.config.SQLite.Path = filepath.Join(dir, "template.db")
	} else {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return snap, err
		}
		snap.admin = conn
		snap.remove = func() error { return snap.admin.Close(context.Background()) }
		var canCreate bool
		if err := conn.QueryRow(ctx, "SELECT rolcreatedb OR rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&canCreate); err != nil {
			return snap, err
		}
		if !canCreate {
			snap.fallback = true
			return snap, nil
		}
		snap.name = databaseName("template")
		// Match the selected test database, not the server's potentially different template1 locale.
		var encoding, provider, collate, ctype, locale, rules string
		if err := conn.QueryRow(ctx, "SELECT pg_encoding_to_char(encoding), datlocprovider::text, datcollate, datctype, COALESCE(datlocale, ''), COALESCE(daticurules, ''), COALESCE(current_schema(), 'public') FROM pg_database WHERE datname = current_database()").Scan(&encoding, &provider, &collate, &ctype, &locale, &rules, &namespace); err != nil {
			return snap, err
		}
		options := " ENCODING " + sqlLiteral(encoding) + " LC_COLLATE " + sqlLiteral(collate) + " LC_CTYPE " + sqlLiteral(ctype)
		switch provider {
		case "c":
			options += " LOCALE_PROVIDER libc"
		case "i":
			options += " LOCALE_PROVIDER icu ICU_LOCALE " + sqlLiteral(locale) + " ICU_RULES " + sqlLiteral(rules)
		case "b":
			options += " LOCALE_PROVIDER builtin BUILTIN_LOCALE " + sqlLiteral(locale)
		default:
			return snap, fmt.Errorf("unsupported PostgreSQL locale provider %q", provider)
		}
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{snap.name}.Sanitize()+" TEMPLATE template0"+options); err != nil {
			return snap, err
		}
		snap.remove = func() error {
			err := snap.drop(snap.name)
			return errors.Join(err, snap.admin.Close(context.Background()))
		}
		snap.config.Postgres.DSN, err = withDatabase(dsn, snap.name)
		if err != nil {
			return snap, err
		}
	}
	h, err := database.Open(ctx, snap.config, zerolog.Nop())
	if err != nil {
		return snap, err
	}
	if backend == database.PostgreSQL && namespace != "public" {
		err = h.Write().WithContext(ctx).Exec("CREATE SCHEMA IF NOT EXISTS " + pgx.Identifier{namespace}.Sanitize()).Error
	}
	if err == nil && s.initialize != nil {
		err = s.initialize(ctx, h)
	}
	if err == nil && backend == database.SQLite {
		var busy, log, checkpointed int
		err = h.Write().WithContext(ctx).Raw("PRAGMA wal_checkpoint(TRUNCATE)").Row().Scan(&busy, &log, &checkpointed)
		if err == nil && busy != 0 {
			err = fmt.Errorf("checkpoint template %s is busy", snap.name)
		}
	}
	return snap, errors.Join(err, h.Close())
}

func databaseName(kind string) string {
	return "morningtest_" + kind + "_" + strings.ToLower(rand.Text()) + "_test"
}

func sqlLiteral(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

// Only the database changes: preserve credentials, multi-host, TLS and runtime parameters.
func withDatabase(dsn, name string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		u.Path, u.RawPath = "/"+name, ""
		q := u.Query()
		if q.Has("dbname") {
			q.Set("dbname", name)
		}
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	return dsn + " dbname=" + name, nil
}

func (s *snapshot) copy(ctx context.Context, path string) (database.Config, func() error, error) {
	cfg := s.config
	if cfg.Backend == database.SQLite {
		cfg.SQLite.Path = path
		src, err := os.Open(s.config.SQLite.Path)
		if err != nil {
			return cfg, nil, err
		}
		defer src.Close()
		dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return cfg, nil, err
		}
		_, err = io.Copy(dst, src)
		return cfg, func() error { return os.Remove(path) }, errors.Join(err, dst.Close())
	}
	name := databaseName("copy")
	dsn, err := withDatabase(s.dsn, name)
	if err != nil {
		return cfg, nil, err
	}
	stmt := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize() + " TEMPLATE " + pgx.Identifier{s.name}.Sanitize()
	err = s.exec(ctx, stmt)
	if isObjectInUse(err) && ctx.Err() == nil {
		err = s.exec(ctx, stmt)
	}
	if err != nil {
		return cfg, nil, fmt.Errorf("clone %s: %w", name, err)
	}
	cfg.Postgres.DSN = dsn
	return cfg, func() error { return s.drop(name) }, nil
}

// One serialized management connection avoids per-copy authentication and competing DDL.
// It connects to the configured test database, never to the template.
// After cancellation closes the connection, the next statement reconnects. The failed statement is never replayed.
func (s *snapshot) exec(ctx context.Context, statement string) error {
	s.adminMu.Lock()
	defer s.adminMu.Unlock()
	if s.admin.IsClosed() {
		conn, err := pgx.Connect(ctx, s.dsn)
		if err != nil {
			return err
		}
		s.admin = conn
	}
	_, err := s.admin.Exec(ctx, statement)
	return err
}

// drop lets PostgreSQL wait for sessions after acquiring the management connection. A leaked session fails cleanup and identifies the copy.
func (s *snapshot) drop(name string) error {
	stmt := "DROP DATABASE " + pgx.Identifier{name}.Sanitize()
	err := s.exec(context.Background(), stmt)
	if isObjectInUse(err) {
		err = s.exec(context.Background(), stmt)
	}
	if err != nil {
		return fmt.Errorf("cleanup %s: %w", name, err)
	}
	return nil
}

func isObjectInUse(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "55006"
}
