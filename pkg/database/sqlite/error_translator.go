package sqlite

import (
	stderrors "errors"
	"strings"

	"gorm.io/gorm"
	modernc "modernc.org/sqlite"
)

// ErrorKind classifies SQLite driver failures using modernc extended and primary result codes.
type ErrorKind int

const (
	ErrorUnknown ErrorKind = iota
	ErrorUnique
	ErrorForeignKey
	ErrorNotNull
	ErrorCheck
	ErrorBusy
	ErrorConnection
)

// ClassifyError maps modernc SQLite errors to a normalized ErrorKind.
// For SQLite trigger failures (1811), only RESTRICT's foreign-key diagnostic qualifies as ErrorForeignKey.
func ClassifyError(err error) ErrorKind {
	sqliteErr, ok := stderrors.AsType[*modernc.Error](err)
	if !ok || sqliteErr == nil {
		return ErrorUnknown
	}
	switch sqliteErr.Code() {
	case 1555, 2067:
		return ErrorUnique
	case 787:
		return ErrorForeignKey
	case 1811:
		if strings.HasSuffix(sqliteErr.Error(), ": FOREIGN KEY constraint failed (1811)") {
			return ErrorForeignKey
		}
	case 1299:
		return ErrorNotNull
	case 275:
		return ErrorCheck
	}
	switch sqliteErr.Code() & 255 {
	case 5, 6:
		return ErrorBusy
	case 10, 14:
		return ErrorConnection
	}
	return ErrorUnknown
}

// Translate implements GORM's optional error translation using ClassifyError.
// database.Open preserves raw driver errors by default; direct Dialector users may explicitly enable TranslateError.
func (Dialector) Translate(err error) error {
	var target error
	switch ClassifyError(err) {
	case ErrorUnique:
		target = gorm.ErrDuplicatedKey
	case ErrorForeignKey:
		target = gorm.ErrForeignKeyViolated
	case ErrorCheck:
		target = gorm.ErrCheckConstraintViolated
	}
	if target != nil {
		return stderrors.Join(target, err)
	}
	return err
}
