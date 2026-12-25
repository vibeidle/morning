// Derived from gorm.io/driver/sqlite v1.6.0; see LICENSE.
package sqlite

import (
	"slices"
	"testing"

	"gorm.io/gorm/utils/tests"
)

func TestColumnTypesMetadata(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{
		`CREATE TABLE records (id integer NOT NULL, label varchar(500) DEFAULT "hello", enabled numeric DEFAULT true, PRIMARY KEY (id), CONSTRAINT label_unique UNIQUE (label))`,
		"CREATE TABLE records\n(\nid integer NOT NULL,\nlabel varchar(500) DEFAULT \"hello\",\nenabled numeric DEFAULT true,\nPRIMARY KEY (id),\nCONSTRAINT label_unique UNIQUE (label))",
	} {
		t.Run(statement, func(t *testing.T) {
			db := testDB(t)
			execSQL(t, db, statement)
			columns, err := db.Migrator().ColumnTypes("records")
			if err != nil || len(columns) != 3 {
				t.Fatalf("columns = %v, %v", columns, err)
			}
			for i, want := range []struct {
				name, kind, value         string
				primary, nullable, unique bool
			}{
				{"id", "integer", "", true, false, false},
				{"label", "varchar", "hello", false, true, true},
				{"enabled", "numeric", "true", false, true, false},
			} {
				column := columns[i]
				primary, primaryOK := column.PrimaryKey()
				nullable, _ := column.Nullable()
				unique, _ := column.Unique()
				value, hasDefault := column.DefaultValue()
				if column.Name() != want.name || column.DatabaseTypeName() != want.kind || !primaryOK || primary != want.primary || nullable != want.nullable || unique != want.unique || value != want.value || hasDefault != (want.value != "") {
					t.Fatalf("column %s: kind=%s primary=%v/%v nullable=%v unique=%v default=%q/%v; want %+v with primaryOK=true", column.Name(), column.DatabaseTypeName(), primary, primaryOK, nullable, unique, value, hasDefault, want)
				}
			}
			if length, ok := columns[1].Length(); !ok || length != 500 {
				t.Fatalf("label length = %d, %v", length, ok)
			}
		})
	}
	db := testDB(t)
	execSQL(t, db, `CREATE TABLE records ("first" TEXT, "second" TEXT, PRIMARY KEY ("first", "second")) WITHOUT ROWID`)
	columns, err := db.Migrator().ColumnTypes("records")
	if err != nil || len(columns) != 2 {
		t.Fatalf("composite key columns = %v, %v", columns, err)
	}
	for i, name := range []string{"first", "second"} {
		if primary, ok := columns[i].PrimaryKey(); !ok || !primary || columns[i].Name() != name {
			t.Fatalf("composite key column = %s, primary=%v/%v", columns[i].Name(), primary, ok)
		}
	}
}

func TestSameNameConstraintReplacement(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	execSQL(t, db, "CREATE TABLE records (value TEXT, CONSTRAINT ck_value CHECK (value <> 'old-blocked'))", "INSERT INTO records VALUES ('kept')")
	type record struct {
		Value string `gorm:"check:ck_value,value <> 'new-blocked'"`
	}
	if err := db.Exec("INSERT INTO records VALUES ('old-blocked')").Error; err == nil {
		t.Fatal("old CHECK did not reject old-blocked")
	}
	if err := db.Table("records").Migrator().CreateConstraint(&record{}, "ck_value"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO records VALUES ('old-blocked')").Error; err != nil {
		t.Errorf("replacement retained old CHECK: %v", err)
	}
	if err := db.Exec("INSERT INTO records VALUES ('new-blocked')").Error; err == nil {
		t.Error("replacement did not enforce new CHECK")
	}
	var values []string
	if err := db.Table("records").Order("value").Pluck("value", &values).Error; err != nil || !slices.Equal(values, []string{"kept", "old-blocked"}) {
		t.Fatalf("rows after replacing check = %v, %v", values, err)
	}
}

func TestConstraintRemoval(t *testing.T) {
	t.Parallel()
	for _, definition := range []string{
		"CONSTRAINT `ck_value` CHECK (value <> 'blocked')",
		"constraint ck_value CHECK (value <> 'blocked')",
		"cOnsTraiNT\n ck_value CHECK (value <> 'blocked')",
	} {
		t.Run(definition, func(t *testing.T) {
			db := testDB(t)
			execSQL(t, db, "CREATE TABLE records (value TEXT,"+definition+")", "INSERT INTO records VALUES ('kept')")
			if err := db.Migrator().DropConstraint("records", "missing"); err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("INSERT INTO records VALUES ('blocked')").Error; err == nil {
				t.Fatal("removing absent constraint disabled existing check")
			}
			if err := db.Migrator().DropConstraint("records", "ck_value"); err != nil {
				t.Fatal(err)
			}
			execSQL(t, db, "INSERT INTO records VALUES ('blocked')")
			var values []string
			if err := db.Table("records").Order("value").Pluck("value", &values).Error; err != nil || !slices.Equal(values, []string{"blocked", "kept"}) {
				t.Fatalf("rows after dropping check = %v, %v", values, err)
			}
		})
	}
}

func TestRebuildColumnFixtures(t *testing.T) {
	t.Parallel()
	params := []struct {
		name        string
		ddl         string
		columns     []string
		seed        []string
		query, want string
	}{
		{
			name:    "with_fk",
			seed:    []string{"CREATE TABLE users (id integer PRIMARY KEY)", "INSERT INTO users VALUES (7)", "INSERT INTO notes VALUES (1, 'keep note', 7)"},
			query:   "SELECT id || ':' || text || ':' || user_id FROM notes",
			want:    "1:keep note:7",
			ddl:     "CREATE TABLE `notes` (`id` integer NOT NULL,`text` varchar(500),`user_id` integer,PRIMARY KEY (`id`),CONSTRAINT `fk_users_notes` FOREIGN KEY (`user_id`) REFERENCES `users`(`id`))",
			columns: []string{"`id`", "`text`", "`user_id`"},
		},
		{
			name:    "with_check",
			seed:    []string{"INSERT INTO Persons VALUES (2, 'Lovelace', 'Ada', 36)"},
			query:   "SELECT ID || ':' || LastName || ':' || FirstName || ':' || Age FROM Persons",
			want:    "2:Lovelace:Ada:36",
			ddl:     "CREATE TABLE Persons (ID int NOT NULL,LastName varchar(255) NOT NULL,FirstName varchar(255),Age int,CHECK (Age>=18),CHECK (FirstName!='John'))",
			columns: []string{"`ID`", "`LastName`", "`FirstName`", "`Age`"},
		},
		{
			name:    "with_escaped_quote",
			seed:    []string{"INSERT INTO Persons (ID, FirstName) VALUES (3, 'Ada')"},
			query:   "SELECT ID || ':' || LastName || ':' || FirstName FROM Persons",
			want:    "3::Ada",
			ddl:     "CREATE TABLE Persons (ID int NOT NULL,LastName varchar(255) NOT NULL DEFAULT \"\",FirstName varchar(255))",
			columns: []string{"`ID`", "`LastName`", "`FirstName`"},
		},
		{
			name:    "with_generated_column",
			seed:    []string{"INSERT INTO Persons (ID, LastName, FirstName) VALUES (4, 'Lovelace', 'Ada')"},
			query:   "SELECT ID || ':' || FullName FROM Persons",
			want:    "4:Ada Lovelace",
			ddl:     "CREATE TABLE Persons (ID int NOT NULL,LastName varchar(255) NOT NULL,FirstName varchar(255),FullName varchar(255) GENERATED ALWAYS AS (FirstName || ' ' || LastName))",
			columns: []string{"`ID`", "`LastName`", "`FirstName`"},
		},
		{
			name:  "with_new_line",
			seed:  []string{"INSERT INTO tb_sys_role_menu__temp VALUES (5, '2026-01-02 03:04:05', '2026-01-03 04:05:06', 7, 8, 9, 10)"},
			query: "SELECT id || ':' || created_at || ':' || updated_at || ':' || created_by || ':' || updated_by || ':' || role_id || ':' || menu_id FROM tb_sys_role_menu__temp",
			want:  "5:2026-01-02 03:04:05:2026-01-03 04:05:06:7:8:9:10",
			ddl: `CREATE TABLE "tb_sys_role_menu__temp" (
  "id" integer  PRIMARY KEY AUTOINCREMENT,
  "created_at" datetime NOT NULL,
  "updated_at" datetime NOT NULL,
  "created_by" integer NOT NULL DEFAULT 0,
  "updated_by" integer NOT NULL DEFAULT 0,
  "role_id" integer NOT NULL,
  "menu_id" bigint NOT NULL
)`,
			columns: []string{"`id`", "`created_at`", "`updated_at`", "`created_by`", "`updated_by`", "`role_id`", "`menu_id`"},
		},
	}

	for _, p := range params {
		t.Run(p.name, func(t *testing.T) {
			db := testDB(t)
			execSQL(t, db, p.ddl)
			var table string
			if err := db.Raw("SELECT name FROM sqlite_master WHERE type='table' AND name != 'sqlite_sequence'").Scan(&table).Error; err != nil {
				t.Fatal(err)
			}
			for _, statement := range p.seed {
				execSQL(t, db, statement)
			}
			assertRow := func() {
				t.Helper()
				var got string
				if err := db.Raw(p.query).Scan(&got).Error; err != nil || got != p.want {
					t.Fatalf("rebuild data = %q, %v; want %q", got, err, p.want)
				}
			}
			assertRow()
			execSQL(t, db, "ALTER TABLE "+quoteIdentifier(table)+" ADD COLUMN extra TEXT")
			if err := db.Migrator().DropColumn(table, "extra"); err != nil {
				t.Fatal(err)
			}
			var cols []string
			if err := db.Raw("SELECT name FROM pragma_table_xinfo(?) WHERE hidden = 0 ORDER BY cid", table).Scan(&cols).Error; err != nil {
				t.Fatal(err)
			}
			for i, col := range cols {
				cols[i] = "`" + col + "`"
			}
			tests.AssertEqual(t, p.columns, cols)
			assertRow()
		})
	}
}
