package sqlite

import (
	stderrors "errors"
	"testing"

	"gorm.io/gorm"
	modernc "modernc.org/sqlite"
)

func TestClassifyErrorAndTranslate(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db,
		`CREATE TABLE parents (id TEXT PRIMARY KEY, code TEXT NOT NULL UNIQUE)`,
		`CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES parents(id) ON DELETE RESTRICT, count INTEGER NOT NULL CHECK (count >= 0))`,
		`CREATE TRIGGER reject_children_abort BEFORE INSERT ON children WHEN NEW.id = 'trigger-abort' BEGIN SELECT RAISE(ABORT, 'custom trigger abort'); END`,
		`INSERT INTO parents VALUES ('p1', 'c1')`,
		`INSERT INTO children VALUES ('ch1', 'p1', 1)`,
	)

	for _, tc := range []struct {
		name       string
		sql        string
		wantKind   ErrorKind
		wantTarget error
	}{
		{name: "primary key unique", sql: `INSERT INTO parents VALUES ('p1', 'c2')`, wantKind: ErrorUnique, wantTarget: gorm.ErrDuplicatedKey},
		{name: "unique index", sql: `INSERT INTO parents VALUES ('p2', 'c1')`, wantKind: ErrorUnique, wantTarget: gorm.ErrDuplicatedKey},
		{name: "foreign key insert", sql: `INSERT INTO children VALUES ('ch2', 'missing', 1)`, wantKind: ErrorForeignKey, wantTarget: gorm.ErrForeignKeyViolated},
		{name: "foreign key delete restrict", sql: `DELETE FROM parents WHERE id = 'p1'`, wantKind: ErrorForeignKey, wantTarget: gorm.ErrForeignKeyViolated},
		{name: "non-fk trigger abort", sql: `INSERT INTO children VALUES ('trigger-abort', 'p1', 1)`, wantKind: ErrorUnknown},
		{name: "not null", sql: `INSERT INTO children VALUES ('ch3', 'p1', NULL)`, wantKind: ErrorNotNull},
		{name: "check constraint", sql: `UPDATE children SET count = -1 WHERE id = 'ch1'`, wantKind: ErrorCheck, wantTarget: gorm.ErrCheckConstraintViolated},
		{name: "syntax error", sql: `SELECT FROM`, wantKind: ErrorUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := db.Exec(tc.sql).Error
			if err == nil {
				t.Fatalf("expected error for %s", tc.sql)
			}
			if got := ClassifyError(err); got != tc.wantKind {
				t.Fatalf("ClassifyError(%v) = %v, want %v", err, got, tc.wantKind)
			}
			if tc.wantTarget != nil {
				if !stderrors.Is(err, tc.wantTarget) {
					t.Fatalf("translated error = %v, want %v", err, tc.wantTarget)
				}
			} else {
				for _, unexpected := range []error{gorm.ErrDuplicatedKey, gorm.ErrForeignKeyViolated, gorm.ErrCheckConstraintViolated} {
					if stderrors.Is(err, unexpected) {
						t.Fatalf("unexpected sentinel %v in %v", unexpected, err)
					}
				}
			}
			if _, ok := stderrors.AsType[*modernc.Error](err); !ok {
				t.Fatalf("lost modernc.Error cause: %v", err)
			}
		})
	}
	if ClassifyError(nil) != ErrorUnknown || ClassifyError(stderrors.New("plain")) != ErrorUnknown {
		t.Fatal("non-sqlite error misclassified")
	}
}
