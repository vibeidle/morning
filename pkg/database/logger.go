package database

import (
	"context"
	stderrors "errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"
	"gorm.io/gorm/logger"
	modernc "modernc.org/sqlite"
)

// gormLogger records only duration, row counts, and safe error fields, never SQL, parameters, or driver diagnostic text.
type gormLogger struct {
	log     zerolog.Logger
	level   logger.LogLevel
	backend Backend
	slow    time.Duration
}

func newLogger(log zerolog.Logger, backend Backend, slow time.Duration) *gormLogger {
	return &gormLogger{log: log, level: logger.Warn, backend: backend, slow: slow}
}
func (l *gormLogger) LogMode(level logger.LogLevel) logger.Interface {
	copy := *l
	copy.level = level
	return &copy
}
func (l *gormLogger) ParamsFilter(_ context.Context, query string, _ ...any) (string, []any) {
	return query, nil
}

// Info records only the level event without formatting inputs, because GORM's generic messages may contain connection parameters or raw errors.
func (l *gormLogger) Info(ctx context.Context, _ string, _ ...any) {
	if l.level >= logger.Info {
		l.event(ctx, zerolog.InfoLevel).Msg("gorm diagnostic")
	}
}
func (l *gormLogger) Warn(ctx context.Context, _ string, _ ...any) {
	if l.level >= logger.Warn {
		l.event(ctx, zerolog.WarnLevel).Msg("gorm diagnostic")
	}
}
func (l *gormLogger) Error(ctx context.Context, _ string, _ ...any) {
	if l.level >= logger.Error {
		l.event(ctx, zerolog.ErrorLevel).Msg("gorm diagnostic")
	}
}

func (l *gormLogger) event(ctx context.Context, level zerolog.Level) *zerolog.Event {
	log := zerolog.Ctx(ctx)
	if log.GetLevel() == zerolog.Disabled {
		log = &l.log
	}
	return log.WithLevel(level).Str("component", "database").Str("backend", string(l.backend))
}

// Trace omits SQL because GORM's Scan recorder may bypass ParamsFilter and supply bound values.
func (l *gormLogger) Trace(ctx context.Context, begin time.Time, query func() (string, int64), err error) {
	if l.level == logger.Silent {
		return
	}
	elapsed := time.Since(begin)
	kind := Classify(err)
	level := zerolog.InfoLevel
	switch {
	case err != nil && kind == Canceled:
		if l.level < logger.Info {
			return
		}
		level = zerolog.DebugLevel
	case err != nil && kind != NotFound && l.level >= logger.Error:
		level = zerolog.ErrorLevel
	case l.slow > 0 && elapsed > l.slow && l.level >= logger.Warn:
		level = zerolog.WarnLevel
	case l.level < logger.Info:
		return
	}
	_, rows := query()
	e := l.event(ctx, level).Dur("elapsed", elapsed).Int64("rows", rows)
	if err != nil {
		WithErrorFields(e, err)
	}
	e.Msg("database query")
}

// WithErrorFields records a database failure without SQL, bound values or driver messages.
func WithErrorFields(event *zerolog.Event, err error) *zerolog.Event {
	event.Str("errorKind", string(Classify(err)))
	if pg, ok := stderrors.AsType[*pgconn.PgError](err); ok && pg != nil && len(pg.Code) == 5 && strings.Trim(pg.Code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == "" {
		event.Str("sqlState", pg.Code)
	}
	if sq, ok := stderrors.AsType[*modernc.Error](err); ok && sq != nil {
		event.Int("sqliteCode", sq.Code())
	}
	return event
}
