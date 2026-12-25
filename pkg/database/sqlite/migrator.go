// Derived from gorm.io/driver/sqlite v1.6.0; see LICENSE.
package sqlite

import (
	"database/sql"
	stderrors "errors"
	"regexp"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/migrator"
	"gorm.io/gorm/schema"

	"github.com/vibeidle/morning/pkg/errors"
)

// Migrator retains GORM schema operations and ensures SQLite rebuilds use one connection.
type Migrator struct {
	migrator.Migrator
}

// RunWithoutForeignKey pins a connection and restores foreign keys on exit. Do not reuse the same Migrator pointer concurrently.
// fc must use this Migrator's DB, not the original root connection pool.
func (m *Migrator) RunWithoutForeignKey(fc func() error) error {
	return withoutForeignKeys(m.DB, func(db *gorm.DB) error {
		previous := m.DB
		m.DB = db
		defer func() { m.DB = previous }()
		return fc()
	})
}

// AutoMigrate pins a connection for native GORM migrations without introducing versions, registries, or global migration transactions.
func (m Migrator) AutoMigrate(values ...any) error {
	if _, ok := m.DB.Statement.ConnPool.(gorm.TxCommitter); ok {
		return ErrMigrationInTransaction
	}
	return onConnection(m.DB, func(db *gorm.DB) error {
		m.DB = db
		return m.Migrator.AutoMigrate(values...)
	})
}

func (m Migrator) HasTable(value any) bool {
	var count int
	m.Migrator.RunWithValue(value, func(stmt *gorm.Statement) error {
		return m.DB.Raw("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", stmt.Table).Row().Scan(&count)
	})
	return count > 0
}

func (m Migrator) DropTable(values ...any) error {
	return m.RunWithoutForeignKey(func() error {
		values = m.ReorderModels(values, false)
		tx := m.DB.Session(&gorm.Session{})

		for _, value := range slices.Backward(values) {
			if err := m.RunWithValue(value, func(stmt *gorm.Statement) error {
				return tx.Exec("DROP TABLE IF EXISTS ?", clause.Table{Name: stmt.Table}).Error
			}); err != nil {
				return err
			}
		}

		return nil
	})
}

func (m Migrator) GetTables() (tableList []string, err error) {
	return tableList, m.DB.Raw("SELECT name FROM sqlite_master where type=?", "table").Scan(&tableList).Error
}

func (m Migrator) HasColumn(value any, name string) bool {
	var count int
	m.RunWithValue(value, func(stmt *gorm.Statement) error {
		if stmt.Schema != nil {
			if field := stmt.Schema.LookUpField(name); field != nil {
				name = field.DBName
			}
		}
		return m.DB.Raw("SELECT count(*) FROM pragma_table_xinfo(?) WHERE name = ?", stmt.Table, name).Row().Scan(&count)
	})
	return count > 0
}

// AlterColumn preserves inline UNIQUE constraints from older tables when rebuilding a column from its GORM type.
func (m Migrator) AlterColumn(value any, name string) error {
	return m.RunWithoutForeignKey(func() error {
		return m.recreateTable(value, nil, func(ddl *ddl, stmt *gorm.Statement) (*ddl, error) {
			if field := stmt.Schema.LookUpField(name); field != nil {
				for i, f := range ddl.fields {
					if matches := columnRegexp.FindStringSubmatch(f); len(matches) > 1 && matches[1] == field.DBName {
						ddl.fields[i] = m.renderDDL("? ?", clause.Column{Name: field.DBName}, m.FullDataTypeOf(field))
						if strings.Contains(columnConstraints(matches[3]), " UNIQUE ") {
							uniName := m.DB.NamingStrategy.UniqueName(stmt.Table, field.DBName)
							uni, _ := m.GuessConstraintInterfaceAndTable(stmt, uniName)
							if uni != nil {
								uniSQL, uniArgs := uni.Build()
								ddl.addConstraint(uniName, m.renderDDL(uniSQL, uniArgs...))
							}
						}
						break
					}
				}
				return ddl, nil
			}
			return nil, errors.ErrInvalidArgument.Newf("failed to alter field with name %v", name)
		})
	})
}

// ColumnTypes return columnTypes []gorm.ColumnType and execErr error
func (m Migrator) ColumnTypes(value any) ([]gorm.ColumnType, error) {
	columnTypes := make([]gorm.ColumnType, 0)
	execErr := m.RunWithValue(value, func(stmt *gorm.Statement) (err error) {
		var (
			sqls   []string
			sqlDDL *ddl
		)

		if err := m.DB.Raw("SELECT sql FROM sqlite_master WHERE type IN ? AND tbl_name = ? AND sql IS NOT NULL order by type = ? desc", []string{"table", "index"}, stmt.Table, "table").Scan(&sqls).Error; err != nil {
			return err
		}

		if sqlDDL, err = parseDDL(sqls...); err != nil {
			return err
		}

		rows, err := m.DB.Session(&gorm.Session{}).Table(stmt.Table).Limit(1).Rows()
		if err != nil {
			return err
		}
		defer func() {
			err = stderrors.Join(err, rows.Close())
		}()

		var rawColumnTypes []*sql.ColumnType
		rawColumnTypes, err = rows.ColumnTypes()
		if err != nil {
			return err
		}

		for _, c := range rawColumnTypes {
			columnType := migrator.ColumnType{SQLColumnType: c}
			for _, column := range sqlDDL.columns {
				if column.NameValue.String == c.Name() {
					column.SQLColumnType = c
					columnType = column
					break
				}
			}
			columnTypes = append(columnTypes, columnType)
		}

		return err
	})

	return columnTypes, execErr
}

func (m Migrator) DropColumn(value any, name string) error {
	return m.recreateTable(value, nil, func(ddl *ddl, stmt *gorm.Statement) (*ddl, error) {
		if stmt.Schema != nil {
			if field := stmt.Schema.LookUpField(name); field != nil {
				name = field.DBName
			}
		}

		if !ddl.removeColumn(name) {
			return nil, errors.ErrInvalidArgument.Newf("sqlite: column not found: %s", name)
		}
		return ddl, nil
	})
}

func (m Migrator) CreateConstraint(value any, name string) error {
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		constraint, table := m.GuessConstraintInterfaceAndTable(stmt, name)

		return m.recreateTable(value, &table,
			func(ddl *ddl, stmt *gorm.Statement) (*ddl, error) {
				var (
					constraintName   string
					constraintSql    string
					constraintValues []any
				)

				if constraint != nil {
					constraintName = constraint.GetName()
					constraintSql, constraintValues = constraint.Build()
				} else {
					return nil, nil
				}

				ddl.addConstraint(constraintName, m.renderDDL(constraintSql, constraintValues...))
				return ddl, nil
			})
	})
}

func (m Migrator) DropConstraint(value any, name string) error {
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		constraint, table := m.GuessConstraintInterfaceAndTable(stmt, name)
		if constraint != nil {
			name = constraint.GetName()
		}

		return m.recreateTable(value, &table,
			func(ddl *ddl, stmt *gorm.Statement) (*ddl, error) {
				ddl.removeConstraint(name)
				return ddl, nil
			})
	})
}

func (m Migrator) HasConstraint(value any, name string) bool {
	var found bool
	m.RunWithValue(value, func(stmt *gorm.Statement) error {
		constraint, table := m.GuessConstraintInterfaceAndTable(stmt, name)
		if constraint != nil {
			name = constraint.GetName()
		}
		definition, err := m.getRawDDL(table)
		if err != nil {
			return err
		}
		parsed, err := parseDDL(definition)
		if err != nil {
			return err
		}
		found = parsed.hasConstraint(name)
		return nil
	})
	return found
}

func (m Migrator) CurrentDatabase() (name string) {
	var null any
	m.DB.Raw("PRAGMA database_list").Row().Scan(&null, &name, &null)
	return
}

func (m Migrator) BuildIndexOptions(opts []schema.IndexOption, stmt *gorm.Statement) (results []any) {
	for _, opt := range opts {
		str := stmt.Quote(opt.DBName)
		if opt.Expression != "" {
			str = opt.Expression
		}

		if opt.Collate != "" {
			str += " COLLATE " + opt.Collate
		}

		if opt.Sort != "" {
			str += " " + opt.Sort
		}
		results = append(results, clause.Expr{SQL: str})
	}
	return
}

func (m Migrator) CreateIndex(value any, name string) error {
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		if stmt.Schema != nil {
			if idx := stmt.Schema.LookIndex(name); idx != nil {
				opts := m.BuildIndexOptions(idx.Fields, stmt)
				values := []any{clause.Column{Name: idx.Name}, clause.Table{Name: stmt.Table}, opts}

				createIndexSQL := "CREATE "
				if idx.Class != "" {
					createIndexSQL += idx.Class + " "
				}
				createIndexSQL += "INDEX ?"

				if idx.Type != "" {
					createIndexSQL += " USING " + idx.Type
				}
				createIndexSQL += " ON ??"

				if idx.Where != "" {
					createIndexSQL += " WHERE " + idx.Where
				}

				return m.DB.Exec(createIndexSQL, values...).Error
			}
		}
		return errors.ErrInvalidArgument.Newf("failed to create index with name %v", name)
	})
}

func (m Migrator) HasIndex(value any, name string) bool {
	var count int
	m.RunWithValue(value, func(stmt *gorm.Statement) error {
		if stmt.Schema != nil {
			if idx := stmt.Schema.LookIndex(name); idx != nil {
				name = idx.Name
			}
		}

		if name != "" {
			m.DB.Raw(
				"SELECT count(*) FROM sqlite_master WHERE type = ? AND tbl_name = ? AND name = ?", "index", stmt.Table, name,
			).Row().Scan(&count)
		}
		return nil
	})
	return count > 0
}

// RenameIndex replaces an index within a transaction, retaining the old index if the new definition fails.
func (m Migrator) RenameIndex(value any, oldName, newName string) error {
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		return m.DB.Transaction(func(tx *gorm.DB) error {
			var definition string
			if err := tx.Raw("SELECT sql FROM sqlite_master WHERE type = ? AND tbl_name = ? AND name = ?", "index", stmt.Table, oldName).Row().Scan(&definition); err != nil {
				return err
			}
			pattern := "(?is)^(CREATE(?: UNIQUE)? INDEX )(?:" + regexp.QuoteMeta(quoteIdentifier(oldName)) + "|" + regexp.QuoteMeta("`"+strings.ReplaceAll(oldName, "`", "``")+"`") + "|" + regexp.QuoteMeta("'"+strings.ReplaceAll(oldName, "'", "''")+"'") + "|" + regexp.QuoteMeta(oldName) + ")( ON .*)$"
			parts := regexp.MustCompile(pattern).FindStringSubmatch(definition)
			if len(parts) != 3 {
				return errors.ErrInvalidArgument.Newf("unsupported index definition for %s", oldName)
			}
			if err := tx.Exec("DROP INDEX " + quoteIdentifier(oldName)).Error; err != nil {
				return err
			}
			return tx.Exec(parts[1] + quoteIdentifier(newName) + parts[2]).Error
		})
	})
}

func (m Migrator) DropIndex(value any, name string) error {
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		if stmt.Schema != nil {
			if idx := stmt.Schema.LookIndex(name); idx != nil {
				name = idx.Name
			}
		}

		return m.DB.Exec("DROP INDEX ?", clause.Column{Name: name}).Error
	})
}

type Index struct {
	Seq     int
	Name    string
	Unique  bool
	Origin  string
	Partial bool
}

// GetIndexes lists indexes from [PRAGMA index_list], excluding those created by UNIQUE constraints.
// An INTEGER PRIMARY KEY that aliases the rowid has no separate index to report.
//
// [PRAGMA index_list]: https://www.sqlite.org/pragma.html#pragma_index_list
func (m Migrator) GetIndexes(value any) ([]gorm.Index, error) {
	indexes := make([]gorm.Index, 0)
	err := m.RunWithValue(value, func(stmt *gorm.Statement) error {
		rst := make([]*Index, 0)
		if err := m.DB.Raw("SELECT * FROM PRAGMA_index_list(?)", stmt.Table).Scan(&rst).Error; err != nil {
			return err
		}
		for _, index := range rst {
			if index.Origin == "u" {
				continue
			}
			var columns []string
			if err := m.DB.Raw("SELECT name FROM PRAGMA_index_info(?)", index.Name).Scan(&columns).Error; err != nil {
				return err
			}
			indexes = append(indexes, &migrator.Index{
				TableName:       stmt.Table,
				NameValue:       index.Name,
				ColumnList:      columns,
				PrimaryKeyValue: sql.NullBool{Bool: index.Origin == "pk", Valid: true},
				UniqueValue:     sql.NullBool{Bool: index.Unique, Valid: true},
			})
		}
		return nil
	})
	return indexes, err
}

func (m Migrator) getRawDDL(table string) (string, error) {
	var createSQL string
	err := m.DB.Raw("SELECT sql FROM sqlite_master WHERE type = ? AND tbl_name = ? AND name = ?", "table", table, table).Row().Scan(&createSQL)
	return createSQL, err
}

func (m Migrator) recreateTable(
	value any, tablePtr *string,
	getCreateSQL func(ddl *ddl, stmt *gorm.Statement) (*ddl, error),
) error {
	return m.RunWithoutForeignKey(func() error {
		return m.RunWithValue(value, func(stmt *gorm.Statement) error {
			table := stmt.Table
			if tablePtr != nil {
				table = *tablePtr
			}
			rawDDL, err := m.getRawDDL(table)
			if err != nil {
				return err
			}
			originDDL, err := parseDDL(rawDDL)
			if err != nil {
				return err
			}
			createDDL, err := getCreateSQL(originDDL.clone(), stmt)
			if err != nil {
				return err
			}
			if createDDL == nil {
				return nil
			}
			temp := table + "__temp"
			if err := createDDL.renameTable(temp, table); err != nil {
				return err
			}
			return m.DB.Transaction(func(tx *gorm.DB) error {
				// Indexes/triggers absent from CREATE TABLE must survive rebuilding; roll back if they cannot be recreated.
				var objects []string
				if err := tx.Raw("SELECT sql FROM sqlite_master WHERE tbl_name = ? AND type IN ('index','trigger') AND sql IS NOT NULL ORDER BY type, name", table).Scan(&objects).Error; err != nil {
					return err
				}
				// Preserve the high-water mark of deleted maximum autoincrement IDs so rebuilds cannot reuse historical IDs.
				var sequence []int64
				var hasSequence int
				if err := tx.Raw("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='sqlite_sequence'").Scan(&hasSequence).Error; err != nil {
					return err
				}
				if hasSequence != 0 {
					if err := tx.Raw("SELECT seq FROM sqlite_sequence WHERE name = ?", table).Scan(&sequence).Error; err != nil {
						return err
					}
				}
				if err := tx.Exec(createDDL.compile()).Error; err != nil {
					return err
				}
				// Let SQLite identify writable columns so DEFAULT strings are not mistaken for generated columns and quoted column names are not missed.
				var columns []string
				if err := tx.Raw("SELECT name FROM pragma_table_xinfo(?) WHERE hidden = 0 ORDER BY cid", temp).Scan(&columns).Error; err != nil {
					return err
				}
				for i, column := range columns {
					columns[i] = quoteIdentifier(column)
				}
				if err := tx.Exec("INSERT INTO " + quoteIdentifier(temp) + " (" + strings.Join(columns, ",") + ") SELECT " + strings.Join(columns, ",") + " FROM " + quoteIdentifier(table)).Error; err != nil {
					return err
				}
				if err := tx.Exec("DROP TABLE " + quoteIdentifier(table)).Error; err != nil {
					return err
				}
				if err := tx.Exec("ALTER TABLE " + quoteIdentifier(temp) + " RENAME TO " + quoteIdentifier(table)).Error; err != nil {
					return err
				}
				if len(sequence) != 0 {
					updated := tx.Exec("UPDATE sqlite_sequence SET seq = max(seq, ?) WHERE name = ?", sequence[0], table)
					if updated.Error != nil {
						return updated.Error
					}
					if updated.RowsAffected == 0 {
						if err := tx.Exec("INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)", table, sequence[0]).Error; err != nil {
							return err
						}
					}
				}
				for _, definition := range objects {
					if err := tx.Exec(definition).Error; err != nil {
						return err
					}
				}
				return checkForeignKeys(tx)
			})
		})
	})
}

// renderDDL expands newly generated structural fragments before merging old DDL so question marks in old defaults are not treated as placeholders.
// Input comes from model schemas, never request SQL; ToSQL only constructs statements without executing database operations.
func (m Migrator) renderDDL(query string, args ...any) string {
	return m.DB.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Exec(query, args...) })
}
