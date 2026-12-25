package sqlite

import (
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type lockingTestRow struct {
	ID   string `gorm:"column:id;type:text;primaryKey"`
	Name string `gorm:"column:name;type:text;not null"`
}

func (lockingTestRow) TableName() string { return "locking_test_rows" }

func TestLockingClauseStrippedOnSQLite(t *testing.T) {
	t.Parallel()
	db, err := gorm.Open(
		New(Config{DriverName: DriverName, DSN: filepath.Join(t.TempDir(), "locking.db") + "?_pragma=foreign_keys(ON)"}),
		&gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)},
	)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	})
	db = db.WithContext(t.Context())
	if err := db.AutoMigrate(&lockingTestRow{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&lockingTestRow{ID: "row_1", Name: "alpha"}).Error; err != nil {
		t.Fatal(err)
	}

	for _, strength := range []string{"UPDATE", "SHARE"} {
		t.Run(strength, func(t *testing.T) {
			sqlText := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
				var row lockingTestRow
				return tx.Clauses(clause.Locking{Strength: strength}).First(&row, "id = ?", "row_1")
			})
			if strings.Contains(strings.ToUpper(sqlText), "FOR "+strength) {
				t.Fatalf("expected SQLite dialector to omit FOR %s clause, got SQL: %s", strength, sqlText)
			}
			var got lockingTestRow
			if err := db.Transaction(func(tx *gorm.DB) error {
				return tx.Clauses(clause.Locking{Strength: strength}).First(&got, "id = ?", "row_1").Error
			}); err != nil {
				t.Fatalf("query with clause.Locking{Strength: %q} failed on SQLite: %v", strength, err)
			}
			if got.ID != "row_1" || got.Name != "alpha" {
				t.Fatalf("unexpected row = %+v", got)
			}
		})
	}
}
