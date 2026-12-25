package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	stderrors "errors"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	modernc "modernc.org/sqlite"
)

func testDB(t *testing.T) *gorm.DB {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	db, err := gorm.Open(New(Config{DriverName: DriverName, DSN: filepath.Join(t.TempDir(), "adapter.db") + "?_pragma=foreign_keys(ON)"}), &gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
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
	return db.WithContext(t.Context())
}

func execSQL(t *testing.T, db *gorm.DB, queries ...string) {
	t.Helper()
	for _, query := range queries {
		if err := db.Exec(query).Error; err != nil {
			t.Fatal(query, err)
		}
	}
}

func TestRebuildTableOptionsAndSequence(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db,
		`CREATE TABLE records (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT DEFAULT 'a''b,"c', old TEXT) STRICT`,
		`INSERT INTO records(id) VALUES (100)`,
		`DELETE FROM records`,
	)
	if err := db.Migrator().DropColumn("records", "old"); err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasColumn("records", "old") {
		t.Fatal("column not removed")
	}
	execSQL(t, db, `INSERT INTO records DEFAULT VALUES`)
	var got struct {
		ID   int64
		Name string
	}
	if err := db.Table("records").First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.ID != 101 || got.Name != `a'b,"c` {
		t.Fatalf("sequence/default lost: %+v", got)
	}
	if err := db.Exec(`INSERT INTO records(id) VALUES ('bad')`).Error; err == nil {
		t.Fatal("STRICT lost")
	}
	var ddl string
	if err := db.Raw(`SELECT sql FROM sqlite_master WHERE name='records'`).Scan(&ddl).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(ddl, "STRICT") {
		t.Fatal(ddl)
	}
	execSQL(t, db, `CREATE TABLE keyed (id TEXT PRIMARY KEY, old TEXT) WITHOUT ROWID`, `INSERT INTO keyed VALUES ('keep', 'unused')`)
	if err := db.Migrator().DropColumn("keyed", "old"); err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT sql FROM sqlite_master WHERE name='keyed'`).Scan(&ddl).Error; err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasColumn("keyed", "old") {
		t.Fatal("column not removed")
	}
	if !strings.HasSuffix(ddl, "WITHOUT ROWID") {
		t.Fatal(ddl)
	}
}

func TestRenameIndexAtomicAndQuoted(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db, `CREATE TABLE entries (id TEXT PRIMARY KEY, value TEXT)`, `CREATE UNIQUE INDEX original ON entries(value)`, `CREATE INDEX occupied ON entries(id)`)
	if err := db.Migrator().RenameIndex("entries", "original", "occupied"); err == nil {
		t.Fatal("conflict accepted")
	}
	if !db.Migrator().HasIndex("entries", "original") {
		t.Fatal("failed rename dropped original")
	}
	name := `quoted"; index`
	if err := db.Migrator().RenameIndex("entries", "original", name); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().RenameIndex("entries", name, "renamed"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, db, `INSERT INTO entries VALUES ('a','same')`)
	if err := db.Exec(`INSERT INTO entries VALUES ('b','same')`).Error; !stderrors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatal(err)
	}
	indexes, err := db.Migrator().GetIndexes("entries")
	if err != nil || len(indexes) != 3 {
		t.Fatalf("indexes %v %v", indexes, err)
	}
	if err := db.Migrator().RenameIndex("entries", "missing", "unused"); err == nil {
		t.Fatal("missing index accepted")
	}
}

func TestForeignKeyRestoreAfterCancellation(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	err := withoutForeignKeys(db.WithContext(ctx), func(pinned *gorm.DB) error {
		var enabled int
		if err := pinned.Raw("PRAGMA foreign_keys").Scan(&enabled).Error; err != nil {
			return err
		}
		if enabled != 0 {
			t.Fatal("FK not disabled")
		}
		cancel()
		return ctx.Err()
	})
	if !stderrors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := db.Connection(func(pinned *gorm.DB) error {
		var enabled int
		if err := pinned.Raw("PRAGMA foreign_keys").Scan(&enabled).Error; err != nil {
			return err
		}
		if enabled != 1 {
			t.Fatal("FK not restored")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTranslationPreservesCauseAndSavepoint(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db, `CREATE TABLE parents (id TEXT PRIMARY KEY)`, `CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT REFERENCES parents(id) ON DELETE RESTRICT, count INTEGER CHECK (count>=0))`, `INSERT INTO parents VALUES ('p')`, `INSERT INTO children VALUES ('c','p',0)`)
	for _, item := range []struct {
		sql    string
		target error
	}{
		{`INSERT INTO parents VALUES ('p')`, gorm.ErrDuplicatedKey},
		{`INSERT INTO children VALUES ('bad','missing',0)`, gorm.ErrForeignKeyViolated},
		{`DELETE FROM parents`, gorm.ErrForeignKeyViolated},
		{`UPDATE children SET count=-1`, gorm.ErrCheckConstraintViolated},
	} {
		err := db.Exec(item.sql).Error
		if !stderrors.Is(err, item.target) {
			t.Fatal(err)
		}
		if _, ok := stderrors.AsType[*modernc.Error](err); !ok {
			t.Fatal("lost modernc cause", err)
		}
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		name := `a";b`
		if err := tx.SavePoint(name).Error; err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO parents VALUES ('rollback')`).Error; err != nil {
			return err
		}
		return tx.RollbackTo(name).Error
	}); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Table("parents").Count(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestCustomDriverAndInjectedConnection(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	name := "test_sqlite_" + rand.Text()
	sql.Register(name, &modernc.Driver{})
	pool, err := sql.Open(name, filepath.Join(t.TempDir(), "custom.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.ExecContext(t.Context(), "CREATE TABLE connection_marker (value TEXT NOT NULL); INSERT INTO connection_marker VALUES ('injected-pool')"); err != nil {
		t.Fatal(err)
	}
	for _, config := range []Config{{DriverName: name, DSN: filepath.Join(t.TempDir(), "named.db")}, {Conn: pool}} {
		db, err := gorm.Open(New(config), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.WithContext(t.Context()).Exec("SELECT 1").Error; err != nil {
			t.Fatal(err)
		}
		if config.Conn != nil {
			var marker string
			if err := db.WithContext(t.Context()).Raw("SELECT value FROM connection_marker").Scan(&marker).Error; err != nil || marker != "injected-pool" {
				t.Fatalf("injected connection marker = %q, %v", marker, err)
			}
		}
		if config.Conn == nil {
			owned, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := owned.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := gorm.Open(New(Config{DriverName: "missing-driver"}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}); err == nil {
		t.Fatal("unknown driver accepted")
	}
}

func TestRebuildForeignKeyViolationRollsBack(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db, `CREATE TABLE owners (id TEXT PRIMARY KEY, old TEXT)`, `CREATE TABLE refs (id TEXT PRIMARY KEY, owner_id TEXT REFERENCES owners(id))`)
	if err := withoutForeignKeys(db, func(pinned *gorm.DB) error { return pinned.Exec(`INSERT INTO refs VALUES ('ref','missing')`).Error }); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn("owners", "old"); !stderrors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn("owners", "old") {
		t.Fatal("failed FK check committed schema")
	}
	if db.Migrator().HasTable("owners__temp") {
		t.Fatal("temporary table left behind")
	}
	var enabled int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&enabled).Error; err != nil || enabled != 1 {
		t.Fatal(enabled, err)
	}
}

func TestConstraintInspectionUsesDefinition(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db, `CREATE TABLE checks (id INTEGER, note TEXT DEFAULT 'CONSTRAINT impostor CHECK', CONSTRAINT ck_actual CHECK (id >= 0))`)
	if !db.Migrator().HasConstraint("checks", "ck_actual") {
		t.Fatal("real constraint not found")
	}
	for _, name := range []string{"impostor", "ck_act_al", "missing"} {
		if db.Migrator().HasConstraint("checks", name) {
			t.Fatalf("false constraint match: %s", name)
		}
	}
}

func TestRebuildPreservesLiteralAndQuotedColumns(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db,
		`CREATE TABLE records (id INTEGER PRIMARY KEY, body TEXT DEFAULT 'GENERATED ALWAYS AS', "display-name" TEXT, [check_value] TEXT, old TEXT)`,
		`INSERT INTO records VALUES (1, 'saved', 'name', 'checked', 'unused')`,
	)
	if err := db.Migrator().DropColumn("records", "old"); err != nil {
		t.Fatal(err)
	}
	var body, name, check string
	if err := db.Raw(`SELECT body, "display-name", [check_value] FROM records WHERE id = 1`).Row().Scan(&body, &name, &check); err != nil {
		t.Fatal(err)
	}
	if body != "saved" || name != "name" || check != "checked" {
		t.Fatalf("data lost: %q, %q, %q", body, name, check)
	}
}

func TestRebuildGeneratedColumnForms(t *testing.T) {
	t.Parallel()
	for _, syntax := range []string{"GENERATED ALWAYS AS (id + 1)", "AS (id + 1) STORED", "AS (id + 1) VIRTUAL"} {
		t.Run(syntax, func(t *testing.T) {
			db := testDB(t)
			execSQL(t, db, "CREATE TABLE records (id INTEGER PRIMARY KEY, computed INTEGER "+syntax+", old TEXT)", "INSERT INTO records(id) VALUES (4)")
			if err := db.Migrator().DropColumn("records", "old"); err != nil {
				t.Fatal(err)
			}
			var computed int
			if err := db.Raw("SELECT computed FROM records").Scan(&computed).Error; err != nil || computed != 5 {
				t.Fatalf("computed = %d, %v", computed, err)
			}
		})
	}
}

// TestAutoMigrateConstraintPreservesLiteralDefault verifies that adding CHECK to an ordinary model triggers a rebuild without rewriting existing data in unrelated fields.
func TestAutoMigrateConstraintPreservesLiteralDefault(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	type before struct {
		ID      string `gorm:"primaryKey"`
		Payload string `gorm:"default:GENERATED ALWAYS AS"`
		Extra   string
	}
	type after struct {
		ID      string `gorm:"primaryKey"`
		Payload string `gorm:"default:GENERATED ALWAYS AS"`
		Extra   string `gorm:"check:extra_nonempty,extra <> ''"`
	}
	db = db.Table("records")
	if err := db.AutoMigrate(&before{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&before{ID: "one", Payload: "valuable", Extra: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&after{}); err != nil {
		t.Fatal(err)
	}
	var row after
	if err := db.First(&row, "id = ?", "one").Error; err != nil {
		t.Fatal(err)
	}
	if row.Payload != "valuable" {
		t.Fatalf("unrelated data changed: %q", row.Payload)
	}
	if err := db.Model(&after{}).Where("id = ?", "one").Update("extra", "").Error; err == nil {
		t.Fatal("CHECK not enforced")
	}
}

func TestAutoMigrateUniqueAfterKeywordDefault(t *testing.T) {
	t.Parallel()
	db := testDB(t).Table("records")
	type before struct {
		ID    string `gorm:"primaryKey"`
		Value string `gorm:"default:SOME UNIQUE"`
	}
	type after struct {
		ID    string `gorm:"primaryKey"`
		Value string `gorm:"default:SOME UNIQUE;unique"`
	}
	if err := db.AutoMigrate(&before{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&before{ID: "one", Value: "same"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&after{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&after{ID: "two", Value: "same"}).Error; !stderrors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("UNIQUE not enforced: %v", err)
	}
}

func TestColumnConstraintKeywordsInExpressions(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db, `CREATE TABLE records (value TEXT DEFAULT ' PRIMARY KEY NOT NULL UNIQUE', real TEXT NOT NULL UNIQUE, checked TEXT CHECK (checked != ' UNIQUE'), " UNIQUE" TEXT)`)
	columns, err := db.Migrator().ColumnTypes("records")
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		primary, _ := column.PrimaryKey()
		nullable, _ := column.Nullable()
		unique, _ := column.Unique()
		wantConstraint := column.Name() == "real"
		if primary || unique != wantConstraint || nullable == wantConstraint {
			t.Fatalf("%s: primary=%v nullable=%v unique=%v", column.Name(), primary, nullable, unique)
		}
	}
}

func TestRebuildPreservesQuestionMarkDefault(t *testing.T) {
	t.Parallel()
	type checked struct {
		ID    int
		Body  string
		Value int `gorm:"not null;check:ck_value,value >= 0"`
	}
	for _, operation := range []string{"constraint", "alter"} {
		t.Run(operation, func(t *testing.T) {
			db := testDB(t)
			execSQL(t, db, `CREATE TABLE records (id INTEGER, body TEXT DEFAULT '?', value INTEGER)`, `INSERT INTO records(id, value) VALUES (1, 1)`)
			m := db.Table("records").Migrator()
			var err error
			if operation == "constraint" {
				err = m.CreateConstraint(&checked{}, "ck_value")
			} else {
				err = m.AlterColumn(&checked{}, "Value")
			}
			if err != nil {
				t.Fatal(err)
			}
			execSQL(t, db, `INSERT INTO records(id, value) VALUES (2, 2)`)
			var values []string
			if err := db.Table("records").Order("id").Pluck("body", &values).Error; err != nil {
				t.Fatal(err)
			}
			if len(values) != 2 || values[0] != "?" || values[1] != "?" {
				t.Fatalf("default or existing value changed: %q", values)
			}
			invalid := `INSERT INTO records(id, value) VALUES (3, -1)`
			if operation == "alter" {
				invalid = `INSERT INTO records(id) VALUES (3)`
			}
			if err := db.Exec(invalid).Error; err == nil {
				t.Fatal("new constraint was not applied")
			}
		})
	}
}
