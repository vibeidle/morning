package database

import (
	"context"
	"database/sql/driver"
	stderrors "errors"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/pkg/database/sqlite"
)

// ErrCloseTimeout means waiting for connections to return before pool closure exceeded 5 seconds; the pools still close.
var ErrCloseTimeout = stderrors.New("database: timed out waiting for connections to return")

// ErrorKind describes a database failure cause without deciding HTTP responses, business semantics, or retries.
type ErrorKind string

const (
	NoError       ErrorKind = "none"
	Unknown       ErrorKind = "unknown"
	Canceled      ErrorKind = "canceled"
	Deadline      ErrorKind = "deadline"
	NotFound      ErrorKind = "not_found"
	Unique        ErrorKind = "unique"
	ForeignKey    ErrorKind = "foreign_key"
	NotNull       ErrorKind = "not_null"
	Check         ErrorKind = "check"
	Busy          ErrorKind = "busy"
	Serialization ErrorKind = "serialization"
	Deadlock      ErrorKind = "deadlock"
	Connection    ErrorKind = "connection"
)

// Classify recognizes raw driver errors and GORM sentinels without replacing cause chains or retrying automatically.
// For SQLite trigger failures, only RESTRICT's foreign-key diagnostic qualifies as ForeignKey.
func Classify(err error) ErrorKind {
	switch {
	case err == nil:
		return NoError
	case stderrors.Is(err, context.Canceled):
		return Canceled
	case stderrors.Is(err, context.DeadlineExceeded):
		return Deadline
	case stderrors.Is(err, gorm.ErrRecordNotFound):
		return NotFound
	case stderrors.Is(err, gorm.ErrDuplicatedKey):
		return Unique
	case stderrors.Is(err, gorm.ErrForeignKeyViolated):
		return ForeignKey
	case stderrors.Is(err, gorm.ErrCheckConstraintViolated):
		return Check
	case stderrors.Is(err, driver.ErrBadConn):
		return Connection
	}
	if pg, ok := stderrors.AsType[*pgconn.PgError](err); ok && pg != nil {
		switch pg.Code {
		case "23505":
			return Unique
		case "23503", "23001":
			return ForeignKey
		case "23502":
			return NotNull
		case "23514":
			return Check
		case "40001":
			return Serialization
		case "40P01":
			return Deadlock
		case "55P03":
			return Busy
		case "57P01", "57P02", "57P03":
			return Connection
		}
		if strings.HasPrefix(pg.Code, "08") {
			return Connection
		}
	}
	switch sqlite.ClassifyError(err) {
	case sqlite.ErrorUnique:
		return Unique
	case sqlite.ErrorForeignKey:
		return ForeignKey
	case sqlite.ErrorNotNull:
		return NotNull
	case sqlite.ErrorCheck:
		return Check
	case sqlite.ErrorBusy:
		return Busy
	case sqlite.ErrorConnection:
		return Connection
	}
	if _, ok := stderrors.AsType[*pgconn.ConnectError](err); ok {
		return Connection
	}
	if _, ok := stderrors.AsType[net.Error](err); ok {
		return Connection
	}
	return Unknown
}
