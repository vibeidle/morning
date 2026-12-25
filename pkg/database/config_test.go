package database

import (
	"bytes"
	"context"
	stderrors "errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestConfigAndZeroValues(t *testing.T) {
	t.Parallel()
	base := DefaultConfig(SQLite)
	base.SQLite.Path = filepath.Join(t.TempDir(), "test.db")
	for _, test := range []struct {
		name   string
		change func(*Config)
	}{
		{"backend", func(c *Config) { c.Backend = "mysql" }},
		{"path", func(c *Config) { c.SQLite.Path = "" }},
		{"memory", func(c *Config) { c.SQLite.Path = ":memory:" }},
		{"URI", func(c *Config) { c.SQLite.Path = "file:test?mode=memory" }},
		{"writers", func(c *Config) { c.Pool.MaxOpen = 2 }},
		{"idle", func(c *Config) { c.Pool.MaxIdle = 2 }},
		{"negative", func(c *Config) { c.Pool.MaxLifetime = -1 }},
		{"timeout", func(c *Config) { c.OpenTimeout = 0 }},
		{"busy", func(c *Config) { c.SQLite.BusyTimeout = 0 }},
		{"reader", func(c *Config) { c.SQLite.Reader.MaxOpen = -1 }},
		{"disabled-reader", func(c *Config) { c.SQLite.Reader.MaxIdle = 1 }},
		{"mixed", func(c *Config) { c.Postgres.DSN = "secret" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := base
			test.change(&c)
			if _, err := Open(t.Context(), c, zerolog.Nop()); err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
	base.Pool.MaxIdle = 0
	base.SlowThreshold = 0
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	pg := DefaultConfig(PostgreSQL)
	if pg.Validate() == nil {
		t.Fatal("missing DSN accepted")
	}
	pg.Postgres.DSN = "postgres://host/test"
	pg.Pool.MaxIdle = 0
	pg.Pool.MaxLifetime = 0
	if err := pg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCanceledOpenAndNoFallback(t *testing.T) {
	t.Parallel()
	c := DefaultConfig(SQLite)
	c.SQLite.Path = filepath.Join(t.TempDir(), "test.db")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Open(ctx, c, zerolog.Nop()); !stderrors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	c = DefaultConfig(PostgreSQL)
	c.Postgres.DSN = "postgres://postgres:test@127.0.0.1:1/morning_test?sslmode=disable"
	c.OpenTimeout = 100 * time.Millisecond
	if h, err := Open(t.Context(), c, zerolog.Nop()); err == nil || h != nil {
		t.Fatalf("fallback handle=%v err=%v", h, err)
	}
}

func TestLoggerRedactionAndContext(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	base := zerolog.New(&output)
	request := base.With().Str("reqID", "test-request").Logger()
	ctx := request.WithContext(t.Context())
	log := newLogger(base, PostgreSQL, time.Millisecond)
	query, vars := log.ParamsFilter(ctx, "SELECT * FROM test WHERE value = $1", "secret-value")
	if len(vars) != 0 {
		t.Fatal("parameters retained")
	}
	log.Trace(ctx, time.Now(), func() (string, int64) { return query, 0 }, &pgconn.PgError{Code: "23505", Message: "secret-value", Detail: "secret-password"})
	log.Error(ctx, "dsn %s", "secret-dsn")
	text := output.String()
	for _, secret := range []string{"secret-value", "secret-password", "secret-dsn"} {
		if strings.Contains(text, secret) {
			t.Fatalf("leaked %s", secret)
		}
	}
	for _, field := range []string{"test-request", "23505", "unique", "elapsed", "rows"} {
		if !strings.Contains(text, field) {
			t.Fatalf("missing %s: %s", field, text)
		}
	}
	output.Reset()
	log.Trace(ctx, time.Now().Add(-time.Second), func() (string, int64) { return "SELECT 'secret-slow'", 1 }, nil)
	if !strings.Contains(output.String(), `"level":"warn"`) || strings.Contains(output.String(), "secret-slow") {
		t.Fatal(output.String())
	}
	output.Reset()
	log.Trace(ctx, time.Now(), func() (string, int64) { return "SELECT", 0 }, gorm.ErrRecordNotFound)
	log.LogMode(logger.Silent).Trace(ctx, time.Now(), func() (string, int64) { return "SELECT secret", 0 }, stderrors.New("secret"))
	if output.Len() != 0 {
		t.Fatal(output.String())
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]ErrorKind{"23505": Unique, "23503": ForeignKey, "23001": ForeignKey, "23502": NotNull, "23514": Check, "40001": Serialization, "40P01": Deadlock, "55P03": Busy, "08006": Connection, "42601": Unknown} {
		cause := &pgconn.PgError{Code: code}
		wrapped := stderrors.Join(stderrors.New("context"), cause)
		if got := Classify(wrapped); got != want {
			t.Fatalf("%s = %s", code, got)
		}
		if err, ok := stderrors.AsType[*pgconn.PgError](wrapped); !ok || err != cause {
			t.Fatal("lost cause")
		}
	}
	if Classify(context.Canceled) != Canceled || Classify(context.DeadlineExceeded) != Deadline || Classify(nil) != NoError {
		t.Fatal("sentinel classification")
	}
}

func TestLoggerCanceledDebugAndDeadlineError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	for _, tc := range []struct {
		name         string
		mode         logger.LogLevel
		expectLogged bool
	}{
		{name: "silent", mode: logger.Silent, expectLogged: false},
		{name: "error", mode: logger.Error, expectLogged: false},
		{name: "warn_default", mode: logger.Warn, expectLogged: false},
		{name: "info", mode: logger.Info, expectLogged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			base := zerolog.New(&output).Level(zerolog.DebugLevel)
			log := newLogger(base, SQLite, time.Millisecond).LogMode(tc.mode)

			for _, errCase := range []struct {
				label string
				begin time.Time
				err   error
			}{
				{label: "slow_canceled", begin: time.Now().Add(-time.Second), err: context.Canceled},
				{label: "wrapped_canceled", begin: time.Now(), err: stderrors.Join(stderrors.New("driver"), context.Canceled)},
			} {
				output.Reset()
				queryCalled := false
				log.Trace(ctx, errCase.begin, func() (string, int64) {
					queryCalled = true
					return "SELECT 1", 0
				}, errCase.err)
				line := output.String()
				if tc.expectLogged {
					if !queryCalled {
						t.Fatalf("%s/%s: expected query() to be called in Info mode", tc.name, errCase.label)
					}
					if !strings.Contains(line, `"level":"debug"`) || !strings.Contains(line, `"errorKind":"canceled"`) {
						t.Fatalf("%s/%s: expected context.Canceled at debug level, got: %s", tc.name, errCase.label, line)
					}
					if strings.Contains(line, `"level":"error"`) || strings.Contains(line, `"level":"warn"`) {
						t.Fatalf("%s/%s: context.Canceled must not log at error or warn: %s", tc.name, errCase.label, line)
					}
				} else {
					if queryCalled {
						t.Fatalf("%s/%s: query() must not be called when Canceled is suppressed", tc.name, errCase.label)
					}
					if output.Len() != 0 {
						t.Fatalf("%s/%s: expected no log output for Canceled, got: %s", tc.name, errCase.label, line)
					}
				}
			}

			for _, errCase := range []struct {
				label string
				err   error
				kind  string
			}{
				{label: "deadline", err: context.DeadlineExceeded, kind: "deadline"},
				{label: "sql_error", err: stderrors.New("boom"), kind: "unknown"},
			} {
				output.Reset()
				log.Trace(ctx, time.Now(), func() (string, int64) { return "SELECT 1", 0 }, errCase.err)
				line := output.String()
				if tc.mode >= logger.Error {
					if !strings.Contains(line, `"level":"error"`) || !strings.Contains(line, `"errorKind":"`+errCase.kind+`"`) {
						t.Fatalf("%s/%s: expected error log with kind=%s, got: %s", tc.name, errCase.label, errCase.kind, line)
					}
				} else if output.Len() != 0 {
					t.Fatalf("%s/%s: expected silent suppression, got: %s", tc.name, errCase.label, line)
				}
			}
		})
	}

	var output bytes.Buffer
	infoLog := newLogger(zerolog.New(&output).Level(zerolog.InfoLevel), SQLite, time.Millisecond).LogMode(logger.Info)
	infoLog.Trace(ctx, time.Now().Add(-time.Second), func() (string, int64) { return "SELECT 1", 0 }, context.Canceled)
	if output.Len() != 0 {
		t.Fatalf("expected context.Canceled suppressed at zerolog Info level, got: %s", output.String())
	}
	infoLog.Trace(ctx, time.Now(), func() (string, int64) { return "SELECT 1", 0 }, context.DeadlineExceeded)
	if !strings.Contains(output.String(), `"level":"error"`) || !strings.Contains(output.String(), `"errorKind":"deadline"`) {
		t.Fatalf("expected context.DeadlineExceeded logged at zerolog Info level, got: %s", output.String())
	}
}
