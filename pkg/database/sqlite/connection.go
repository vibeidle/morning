package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	stderrors "errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/pkg/errors"
)

// ErrMigrationInTransaction means SQLite foreign key settings must be managed outside an external transaction.
var ErrMigrationInTransaction = errors.Define("sqlite.migration_in_transaction", errors.InvalidArgument, "Schema migration requires a connection outside a transaction", "Run schema migration before opening the application transaction.")

func quoteIdentifier(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func onConnection(db *gorm.DB, fn func(*gorm.DB) error) error {
	if _, ok := db.Statement.ConnPool.(*sql.Conn); ok {
		return fn(db)
	}
	if _, ok := db.Statement.ConnPool.(gorm.TxCommitter); ok {
		return fn(db)
	}
	return db.Connection(fn)
}

// withoutForeignKeys restores enforcement even after cancellation and discards the pooled connection if restoration fails.
func withoutForeignKeys(db *gorm.DB, fn func(*gorm.DB) error) error {
	return onConnection(db, func(db *gorm.DB) (err error) {
		var enabled int
		if err := db.Raw("PRAGMA foreign_keys").Scan(&enabled).Error; err != nil {
			return err
		}
		if enabled == 0 {
			return fn(db)
		}
		if _, ok := db.Statement.ConnPool.(gorm.TxCommitter); ok {
			return ErrMigrationInTransaction
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(db.Statement.Context), 5*time.Second)
			defer cancel()
			clean := db.WithContext(ctx)
			restoreErr := clean.Exec("PRAGMA foreign_keys = ON").Error
			if restoreErr == nil {
				var restored int
				restoreErr = clean.Raw("PRAGMA foreign_keys").Scan(&restored).Error
				if restoreErr == nil && restored != 1 {
					restoreErr = errors.ErrInternal.New("sqlite: failed to restore foreign keys")
				}
			}
			if restoreErr != nil {
				if conn, ok := db.Statement.ConnPool.(*sql.Conn); ok {
					_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				}
				err = stderrors.Join(err, restoreErr)
			}
		}()
		if err := db.Exec("PRAGMA foreign_keys = OFF").Error; err != nil {
			return err
		}
		return fn(db)
	})
}

func checkForeignKeys(db *gorm.DB) (err error) {
	rows, err := db.Raw("PRAGMA foreign_key_check").Rows()
	if err != nil {
		return err
	}
	defer func() { err = stderrors.Join(err, rows.Close()) }()
	if rows.Next() {
		return errors.Wrap(gorm.ErrForeignKeyViolated, "sqlite: foreign key check failed")
	}
	return rows.Err()
}
