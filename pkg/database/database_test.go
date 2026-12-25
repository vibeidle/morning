package database_test

import (
	"bytes"
	"context"
	"database/sql"
	stderrors "errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqlite"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Tests create random schemas only in explicitly configured *_test databases and do not read application DSNs.
func backends(t *testing.T, test func(*testing.T, *database.Handle)) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	for _, name := range []string{"sqlite", "sqlite-reader", "postgres", "postgres-simple"} {
		t.Run(name, func(t *testing.T) {
			var c database.Config
			if strings.HasPrefix(name, "sqlite") {
				c = database.DefaultConfig(database.SQLite)
				c.SQLite.Path = filepath.Join(t.TempDir(), "中文 #% test.db")
				if name == "sqlite-reader" {
					c.SQLite.Reader = database.PoolConfig{MaxOpen: 4, MaxIdle: 4}
				}
			} else {
				c = database.DefaultConfig(database.PostgreSQL)
				c.Postgres.DSN = databasetest.PostgresSchema(t)
				c.Postgres.PreferSimpleProtocol = name == "postgres-simple"
			}
			h, err := database.Open(t.Context(), c, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := h.Close(); err != nil {
					t.Error(err)
				}
			})
			test(t, h)
		})
	}
}

type document struct {
	ID        string       `gorm:"primaryKey;not null"`
	Name      string       `gorm:"not null;uniqueIndex:idx_documents_name"`
	Count     int64        `gorm:"not null;default:0"`
	Enabled   bool         `gorm:"not null;default:false"`
	Payload   sqltype.JSON `gorm:"not null"`
	Optional  sqltype.JSON
	CreatedAt time.Time
}

func TestStorageAcrossBackends(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		if err := h.AutoMigrate(t.Context(), &document{}); err != nil {
			t.Fatal(err)
		}
		payload, err := sqltype.ParseJSON([]byte(`{"value":9223372036854775807,"nested":{"ok":true}}`))
		if err != nil {
			t.Fatal(err)
		}
		d := document{ID: "doc_1", Name: "first", Count: 9, Enabled: true, Payload: payload}
		if err := gorm.G[document](h.Write()).Create(t.Context(), &d); err != nil {
			t.Fatal(err)
		}
		got, err := gorm.G[document](h.Read()).Where("id = ?", d.ID).First(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !got.Optional.IsSQLNull() || got.Count != 9 || !got.Enabled || !got.CreatedAt.Equal(d.CreatedAt) || got.CreatedAt.Location() != time.UTC || got.CreatedAt.Nanosecond()%1000 != 0 {
			t.Fatalf("round trip %+v", got)
		}
		var values struct {
			Value  int64
			Nested struct{ OK bool }
		}
		values, err = got.Payload.Decode[struct {
			Value  int64
			Nested struct{ OK bool }
		}]()
		if err != nil {
			t.Fatal(err)
		}
		if values.Value != 9223372036854775807 || !values.Nested.OK {
			t.Fatalf("JSON %+v", values)
		}
		if err := h.Write().WithContext(t.Context()).Model(&document{}).Where("id = ?", d.ID).Updates(map[string]any{"count": 0, "enabled": false}).Error; err != nil {
			t.Fatal(err)
		}
		got, err = gorm.G[document](h.Read()).Where("id = ?", d.ID).First(t.Context())
		if err != nil || got.Count != 0 || got.Enabled {
			t.Fatalf("zero update %+v %v", got, err)
		}
		duplicate := d
		duplicate.ID = "doc_2"
		if err := gorm.G[document](h.Write()).Create(t.Context(), &duplicate); database.Classify(err) != database.Unique {
			t.Fatalf("unique %v", err)
		}
		if err := gorm.G[document](h.Write(), clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.Assignments(map[string]any{"count": 3})}).Create(t.Context(), &d); err != nil {
			t.Fatal(err)
		}
		got, err = gorm.G[document](h.Read()).Where("id = ?", "doc_1").First(t.Context())
		if err != nil || got.Count != 3 || got.Name != "first" || got.Enabled {
			t.Fatalf("upsert did not update only count: %+v, %v", got, err)
		}
		if err := h.AutoMigrate(t.Context(), &document{}); err != nil {
			t.Fatal(err)
		}
		for i, input := range []string{"null", "{}", "[]", "1e131071", "1e-16383"} {
			j, err := sqltype.ParseJSON([]byte(input))
			if err != nil {
				t.Fatal(err)
			}
			row := document{ID: string(rune('a' + i)), Name: string(rune('a' + i)), Payload: j}
			if err := gorm.G[document](h.Write()).Create(t.Context(), &row); err != nil {
				t.Fatalf("JSON %s: %v", input, err)
			}
			read, err := gorm.G[document](h.Read()).Where("id = ?", row.ID).First(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if string(read.Payload.Bytes()) != string(j.Bytes()) {
				t.Fatalf("JSON %s -> %s", input, read.Payload.Bytes())
			}
		}
	})
}

type job struct {
	ID       string `gorm:"primaryKey"`
	State    string `gorm:"not null"`
	Revision int64  `gorm:"not null"`
}

func TestTransactionsAndConditionalUpdates(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		if err := h.AutoMigrate(t.Context(), &job{}); err != nil {
			t.Fatal(err)
		}
		if err := gorm.G[job](h.Write()).Create(t.Context(), &job{ID: "one", State: "pending"}); err != nil {
			t.Fatal(err)
		}
		rollback := stderrors.New("rollback")
		err := h.Write().WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
			if _, err := gorm.G[job](tx).Where("id = ?", "one").Update(t.Context(), "state", "running"); err != nil {
				return err
			}
			read, err := gorm.G[job](tx).Where("id = ?", "one").First(t.Context())
			if err != nil {
				return err
			}
			if read.State != "running" {
				t.Error("transaction read escaped")
			}
			return rollback
		})
		if !stderrors.Is(err, rollback) {
			t.Fatal(err)
		}
		read, err := gorm.G[job](h.Read()).Where("id = ?", "one").First(t.Context())
		if err != nil || read.State != "pending" {
			t.Fatalf("rollback %+v %v", read, err)
		}
		var winners atomic.Int64
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				result := h.Write().WithContext(t.Context()).Model(&job{}).Where("id = ? AND state = ? AND revision = ?", "one", "pending", 0).Updates(map[string]any{"state": "running", "revision": 1})
				if result.Error != nil {
					t.Error(result.Error)
					return
				}
				winners.Add(result.RowsAffected)
			})
		}
		wg.Wait()
		if winners.Load() != 1 {
			t.Fatalf("claimed %d times", winners.Load())
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := gorm.G[job](h.Read()).First(ctx); !stderrors.Is(err, context.Canceled) {
			t.Fatalf("cancel %v", err)
		}
		if err := h.Write().WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.SavePoint("checkpoint").Error; err != nil {
				return err
			}
			if _, err := gorm.G[job](tx).Where("id = ?", "one").Update(t.Context(), "state", "complete"); err != nil {
				return err
			}
			return tx.RollbackTo("checkpoint").Error
		}); err != nil {
			t.Fatal(err)
		}
		read, err = gorm.G[job](h.Read()).Where("id = ?", "one").First(t.Context())
		if err != nil || read.State != "running" {
			t.Fatalf("savepoint %+v %v", read, err)
		}
	})
}

type oldEntry struct {
	ID   string `gorm:"primaryKey"`
	Name string `gorm:"size:30;not null;index:idx_entries_name"`
}

func (oldEntry) TableName() string { return "entries" }

type newEntry struct {
	ID    string `gorm:"primaryKey"`
	Name  string `gorm:"size:60;not null;index:idx_entries_name"`
	Added *string
}

func (newEntry) TableName() string { return "entries" }

type invalidEntry struct {
	ID       string `gorm:"primaryKey"`
	Name     string `gorm:"not null"`
	Required string `gorm:"not null"`
}

func (invalidEntry) TableName() string { return "entries" }

func TestAutoMigrateOldDataAndFailureRetry(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		if err := h.AutoMigrate(t.Context(), &oldEntry{}); err != nil {
			t.Fatal(err)
		}
		if err := gorm.G[oldEntry](h.Write()).Create(t.Context(), &oldEntry{ID: "old", Name: "preserved"}); err != nil {
			t.Fatal(err)
		}
		if err := h.AutoMigrate(t.Context(), &invalidEntry{}); err == nil {
			t.Fatal("invalid NOT NULL upgrade accepted")
		}
		if err := h.AutoMigrate(t.Context(), &newEntry{}); err != nil {
			t.Fatal(err)
		}
		if err := h.AutoMigrate(t.Context(), &newEntry{}); err != nil {
			t.Fatal(err)
		}
		entry, err := gorm.G[newEntry](h.Read()).Where("id = ?", "old").First(t.Context())
		if err != nil || entry.Name != "preserved" || entry.Added != nil {
			t.Fatalf("upgrade %+v %v", entry, err)
		}
		if !h.Write().Migrator().HasIndex(&newEntry{}, "idx_entries_name") {
			t.Fatal("lost index")
		}
		if h.Backend() == database.SQLite {
			var on int
			if err := h.Write().Raw("PRAGMA foreign_keys").Scan(&on).Error; err != nil || on != 1 {
				t.Fatalf("FK %d %v", on, err)
			}
		}
	})
}

type parent struct {
	ID   string `gorm:"primaryKey"`
	Name string
}
type child struct {
	ID       string `gorm:"primaryKey"`
	ParentID string `gorm:"not null"`
	Parent   parent `gorm:"constraint:OnDelete:RESTRICT"`
}

func TestConstraintsAndIndexes(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		if err := h.AutoMigrate(t.Context(), &parent{}, &child{}); err != nil {
			t.Fatal(err)
		}
		if err := gorm.G[child](h.Write()).Create(t.Context(), &child{ID: "bad", ParentID: "missing"}); database.Classify(err) != database.ForeignKey {
			t.Fatalf("FK %v", err)
		}
		if err := gorm.G[parent](h.Write()).Create(t.Context(), &parent{ID: "p"}); err != nil {
			t.Fatal(err)
		}
		if err := gorm.G[child](h.Write()).Create(t.Context(), &child{ID: "c", ParentID: "p"}); err != nil {
			t.Fatal(err)
		}
		if _, err := gorm.G[parent](h.Write()).Where("id = ?", "p").Delete(t.Context()); database.Classify(err) != database.ForeignKey {
			t.Fatalf("delete FK %v", err)
		}
		if err := h.AutoMigrate(t.Context(), &parent{}, &child{}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSQLiteReaderConnectionsAndSeparateFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	c := database.DefaultConfig(database.SQLite)
	c.SQLite.Path = filepath.Join(t.TempDir(), "one.db")
	c.SQLite.Reader = database.PoolConfig{MaxOpen: 3, MaxIdle: 3}
	h, err := database.Open(t.Context(), c, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.AutoMigrate(t.Context(), &job{}); err != nil {
		t.Fatal(err)
	}
	if err := gorm.G[job](h.Write()).Create(t.Context(), &job{ID: "job", State: "pending"}); err != nil {
		t.Fatal(err)
	}
	pool, err := h.Read().DB()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var closeConnections []func() error
		for range 3 {
			conn, err := pool.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			closeConnections = append(closeConnections, conn.Close)
			for query, want := range map[string]int{"PRAGMA foreign_keys": 1, "PRAGMA query_only": 1, "PRAGMA busy_timeout": 5000} {
				var got int
				if err := conn.QueryRowContext(t.Context(), query).Scan(&got); err != nil || got != want {
					t.Fatalf("%s=%d %v", query, got, err)
				}
			}
		}
		for _, close := range closeConnections {
			if err := close(); err != nil {
				t.Fatal(err)
			}
		}
		pool.SetMaxIdleConns(0)
		pool.SetMaxIdleConns(3)
	}
	if err := h.Read().WithContext(t.Context()).Exec("DELETE FROM jobs").Error; err == nil {
		t.Fatal("reader allowed write")
	}
	c.SQLite.Path = filepath.Join(t.TempDir(), "two.db")
	c.SQLite.Reader = database.PoolConfig{}
	other, err := database.Open(t.Context(), c, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := other.AutoMigrate(t.Context(), &job{}); err != nil {
		t.Fatal(err)
	}
	err = h.Write().WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		if _, err := gorm.G[job](tx).Where("id = ?", "job").Update(t.Context(), "state", "running"); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		row, err := gorm.G[job](h.Read()).Where("id = ?", "job").First(ctx)
		if err != nil {
			return err
		}
		if row.State != "pending" {
			t.Error("reader observed uncommitted write")
		}
		return gorm.G[job](other.Write()).Create(ctx, &job{ID: "other", State: "pending"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !h.Stats().SeparateReader || other.Stats().SeparateReader {
		t.Fatal("pool identity")
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := gorm.G[job](h.Read()).First(t.Context()); err != nil {
		t.Fatal("closing other handle affected this database", err)
	}
}

func TestSQLiteRebuildPreservesRelationsIndexesAndTriggers(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	c := database.DefaultConfig(database.SQLite)
	c.SQLite.Path = filepath.Join(t.TempDir(), "rebuild.db")
	h, err := database.Open(t.Context(), c, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.AutoMigrate(t.Context(), &parent{}, &child{}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"INSERT INTO parents(id,name) VALUES ('p','old')", "INSERT INTO children(id,parent_id) VALUES ('c','p')",
		"CREATE TABLE audit(value TEXT)", "CREATE UNIQUE INDEX custom_parent_name ON parents(name)",
		"CREATE TRIGGER parent_update AFTER UPDATE ON parents BEGIN INSERT INTO audit(value) VALUES (NEW.name); END",
	} {
		if err := h.Write().Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Write().WithContext(t.Context()).Migrator().AlterColumn(&parent{}, "Name"); err != nil {
		t.Fatal(err)
	}
	if err := h.Write().Exec("UPDATE parents SET name='new' WHERE id='p'").Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := h.Read().Table("audit").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("trigger %d %v", count, err)
	}
	if !h.Write().Migrator().HasIndex(&parent{}, "custom_parent_name") {
		t.Fatal("custom index lost")
	}
	if err := h.Read().Model(&child{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("child lost %d %v", count, err)
	}
	if err := h.Write().Migrator().DropColumn(&parent{}, "Name"); err == nil {
		t.Fatal("dropped column used by custom index")
	}
	if err := h.Write().Exec("INSERT INTO parents(id,name) VALUES ('second','new')").Error; database.Classify(err) != database.Unique {
		t.Fatalf("constraint lost after rollback: %v", err)
	}
	var enabled int
	if err := h.Write().Raw("PRAGMA foreign_keys").Scan(&enabled).Error; err != nil || enabled != 1 {
		t.Fatalf("FK=%d %v", enabled, err)
	}
	err = h.Write().Transaction(func(tx *gorm.DB) error { return tx.AutoMigrate(&parent{}) })
	if !stderrors.Is(err, sqlite.ErrMigrationInTransaction) {
		t.Fatalf("transaction migration %v", err)
	}
	err = h.Write().Transaction(func(tx *gorm.DB) error { return tx.RollbackTo("does_not_exist").Error })
	if err == nil {
		t.Fatal("savepoint failure ignored")
	}
}

func TestRepeatedMigrationAndORMLogging(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		if err := h.AutoMigrate(t.Context(), &document{}, &parent{}, &child{}); err != nil {
			t.Fatal(err)
		}
		var logs bytes.Buffer
		capture := logger.New(log.New(&logs, "", 0), logger.Config{LogLevel: logger.Info})
		if err := h.Write().Session(&gorm.Session{Logger: capture}).WithContext(t.Context()).AutoMigrate(&document{}, &parent{}, &child{}); err != nil {
			t.Fatal(err)
		}
		logs.Reset()
		log := zerolog.New(&logs).Level(zerolog.InfoLevel)
		db := h.Write().Debug().WithContext(log.WithContext(t.Context()))
		secret := "synthetic-private-value"
		if err := db.Create(&parent{ID: secret, Name: secret}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&parent{ID: secret, Name: secret}).Error; database.Classify(err) != database.Unique {
			t.Fatal(err)
		}
		if strings.Contains(logs.String(), secret) || !strings.Contains(logs.String(), "unique") {
			t.Fatal(logs.String())
		}
	})
}

func TestScalarOrderingAndConstraints(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		type scalar struct {
			ID       string    `gorm:"primaryKey;not null"`
			At       time.Time `gorm:"not null"`
			Count    int64     `gorm:"not null;check:ck_scalars_count,count >= 0"`
			Optional *int64
		}
		if err := h.AutoMigrate(t.Context(), &scalar{}); err != nil {
			t.Fatal(err)
		}
		at := sqltype.NormalizeTime(time.Date(2026, 9, 20, 12, 0, 0, 123456789, time.FixedZone("offset", 8*3600)))
		for _, row := range []scalar{{ID: "a", At: at, Count: 0}, {ID: "b", At: at, Count: 9223372036854775807}} {
			if err := gorm.G[scalar](h.Write()).Create(t.Context(), &row); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := gorm.G[scalar](h.Read()).Order("at, id").Offset(1).Limit(1).Find(t.Context())
		if err != nil || len(rows) != 1 || rows[0].ID != "b" || !rows[0].At.Equal(at) || rows[0].At.Location() != time.UTC || rows[0].Optional != nil {
			t.Fatalf("page %+v %v", rows, err)
		}
		if err := h.Write().WithContext(t.Context()).Exec("UPDATE scalars SET count = ? WHERE id = ?", -1, "a").Error; database.Classify(err) != database.Check {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(t.Context()).Exec("UPDATE scalars SET count = NULL WHERE id = ?", "a").Error; database.Classify(err) != database.NotNull {
			t.Fatal(err)
		}
	})
}

func TestSQLiteLockWaitAndRootPoolMisuse(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	c := database.DefaultConfig(database.SQLite)
	c.SQLite.Path = filepath.Join(t.TempDir(), "locked.db")
	c.SQLite.BusyTimeout = 30 * time.Millisecond
	h, err := database.Open(t.Context(), c, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	other, err := database.Open(t.Context(), c, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := h.Write().WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		if err := h.Read().WithContext(ctx).Exec("SELECT 1").Error; !stderrors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("root pool did not wait: %v", err)
		}
		if err := other.Write().WithContext(t.Context()).Transaction(func(*gorm.DB) error { return nil }); database.Classify(err) != database.Busy {
			t.Fatalf("writer lock %v", err)
		}
		return tx.Exec("SELECT 1").Error
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTimeBoundariesAndCompositeIndexes(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		type indexed struct {
			ID        string    `gorm:"primaryKey;not null"`
			Scope     string    `gorm:"not null;uniqueIndex:idx_indexed_scope_value,priority:1"`
			Value     string    `gorm:"not null;uniqueIndex:idx_indexed_scope_value,priority:2"`
			At        time.Time `gorm:"not null;index:idx_indexed_at"`
			DeletedAt gorm.DeletedAt
		}
		if err := h.AutoMigrate(t.Context(), &indexed{}); err != nil {
			t.Fatal(err)
		}
		base := time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)
		for i, delta := range []time.Duration{0, time.Microsecond, 100 * time.Millisecond, 110 * time.Millisecond, time.Second} {
			row := indexed{ID: fmt.Sprint(i), Scope: "scope", Value: fmt.Sprint(i), At: base.Add(delta)}
			if err := gorm.G[indexed](h.Write()).Create(t.Context(), &row); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := gorm.G[indexed](h.Read()).Where("at >= ? AND at < ?", base.Add(time.Microsecond), base.Add(time.Second)).Order("at, id").Find(t.Context())
		if err != nil || len(rows) != 3 || rows[0].ID != "1" || rows[1].ID != "2" || rows[2].ID != "3" {
			t.Fatalf("time order %+v %v", rows, err)
		}
		indexes, err := h.Write().Migrator().GetIndexes(&indexed{})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, index := range indexes {
			if index.Name() == "idx_indexed_scope_value" {
				unique, ok := index.Unique()
				found = ok && unique && slices.Equal(index.Columns(), []string{"scope", "value"})
			}
		}
		if !found {
			t.Fatal("missing composite unique index")
		}
		if _, err := gorm.G[indexed](h.Write()).Where("id = ?", "0").Delete(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := gorm.G[indexed](h.Write()).Create(t.Context(), &indexed{ID: "again", Scope: "scope", Value: "0", At: base}); database.Classify(err) != database.Unique {
			t.Fatalf("soft delete unexpectedly freed unique key: %v", err)
		}
	})
}

// Schema tags also serve as executable contributor examples, all round-tripped through both databases.
type storageSpec struct {
	ID        string         `gorm:"column:id;primaryKey;not null"`
	Scope     string         `gorm:"column:scope;not null;uniqueIndex:idx_storage_spec_scope_key,priority:1"`
	Key       string         `gorm:"column:key;not null;uniqueIndex:idx_storage_spec_scope_key,priority:2"`
	Revision  int64          `gorm:"column:revision;not null;default:0"`
	Payload   sqltype.JSON   `gorm:"column:payload;not null"`
	Optional  sqltype.JSON   `gorm:"column:optional"`
	Enabled   sql.NullBool   `gorm:"column:enabled;default:true"`
	Label     sql.NullString `gorm:"column:label"`
	ExpiresAt *time.Time     `gorm:"column:expires_at"`
	CreatedAt time.Time      `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt time.Time      `gorm:"column:updated_at;autoUpdateTime"`
	Binary    []byte         `gorm:"column:binary"`
	Transient string         `gorm:"-"`
}

func (storageSpec) TableName() string { return "storage_specs" }

func TestStorageValueConventions(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		if err := h.AutoMigrate(t.Context(), &storageSpec{}); err != nil {
			t.Fatal(err)
		}
		// One SQL JSON type holds different domain Go types without additional Scanners.
		type usage struct {
			Model  string `json:"model"`
			Tokens int64  `json:"tokens"`
		}
		values := []any{map[string]int64{"tokens": 9223372036854775807}, []string{"id_a", "id_b"}, []usage{{Model: "example", Tokens: 1200}}, usage{Model: "snapshot", Tokens: 0}, []string{}, map[string]string{}, nil}
		for i, value := range values {
			payload, err := sqltype.EncodeJSON(value)
			if err != nil {
				t.Fatal(err)
			}
			row := storageSpec{ID: fmt.Sprint(i), Scope: "test", Key: fmt.Sprint(i), Payload: payload, Optional: payload, Enabled: sql.NullBool{Bool: false, Valid: true}, Label: sql.NullString{String: "", Valid: true}, Binary: []byte{0, 255, 1}, Transient: "not persisted"}
			if err := gorm.G[storageSpec](h.Write()).Create(t.Context(), &row); err != nil {
				t.Fatal(err)
			}
			got, err := gorm.G[storageSpec](h.Read()).Where("id = ?", row.ID).First(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Payload.Bytes(), payload.Bytes()) || got.ExpiresAt != nil || !got.Enabled.Valid || got.Enabled.Bool || !got.Label.Valid || got.Label.String != "" || got.Transient != "" || !bytes.Equal(got.Binary, row.Binary) || got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
				t.Fatalf("storage convention lost: %+v", got)
			}
			if err := h.Write().WithContext(t.Context()).Model(&storageSpec{}).Where("id = ?", row.ID).Updates(map[string]any{"optional": sqltype.JSON{}, "label": sql.NullString{}, "revision": int64(0)}).Error; err != nil {
				t.Fatal(err)
			}
			got, err = gorm.G[storageSpec](h.Read()).Where("id = ?", row.ID).First(t.Context())
			if err != nil || !got.Optional.IsSQLNull() || got.Label.Valid || got.Revision != 0 {
				t.Fatalf("explicit NULL update %+v %v", got, err)
			}
		}
		if h.Write().Migrator().HasColumn(&storageSpec{}, "transient") {
			t.Fatal("ignored field migrated")
		}
		if err := h.AutoMigrate(t.Context(), &storageSpec{}); err != nil {
			t.Fatal(err)
		}
	})
}

// TestScanLoggingDoesNotExposeValues covers GORM's internal Scan recorder as well as parameter filtering for ordinary Create calls.
func TestScanLoggingDoesNotExposeValues(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, h *database.Handle) {
		for _, debug := range []bool{false, true} {
			t.Run(fmt.Sprint(debug), func(t *testing.T) {
				var output bytes.Buffer
				log := zerolog.New(&output)
				db := h.Read().WithContext(log.WithContext(t.Context()))
				if debug {
					db = db.Debug()
				}
				const secret = "private-bound-value"
				var value string
				if err := db.Raw("SELECT ? FROM missing_log_table", secret).Scan(&value).Error; err == nil {
					t.Fatal("expected missing table error")
				}
				if err := db.Raw("SELECT ?", secret).Scan(&value).Error; err != nil || value != secret {
					t.Fatalf("Scan = %q, %v", value, err)
				}
				if output.Len() == 0 || strings.Contains(output.String(), secret) || strings.Contains(output.String(), `"sql":`) {
					t.Fatalf("unsafe or missing logs: %s", output.String())
				}
			})
		}
	})
}

func TestSQLiteClassifyMatchesDialectorTranslate(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	c := database.DefaultConfig(database.SQLite)
	c.SQLite.Path = filepath.Join(t.TempDir(), "errors.db")
	h, err := database.Open(t.Context(), c, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, stmt := range []string{
		`CREATE TABLE parents (id TEXT PRIMARY KEY, code TEXT NOT NULL UNIQUE)`,
		`CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES parents(id) ON DELETE RESTRICT, count INTEGER NOT NULL CHECK (count >= 0))`,
		`CREATE TRIGGER reject_abort BEFORE INSERT ON children WHEN NEW.id = 'abort' BEGIN SELECT RAISE(ABORT, 'custom'); END`,
		`INSERT INTO parents VALUES ('p1', 'c1')`,
		`INSERT INTO children VALUES ('ch1', 'p1', 1)`,
	} {
		if err := h.Write().WithContext(t.Context()).Exec(stmt).Error; err != nil {
			t.Fatal(stmt, err)
		}
	}
	var dialector sqlite.Dialector
	for _, tc := range []struct {
		name       string
		sql        string
		wantKind   database.ErrorKind
		wantTarget error
	}{
		{name: "unique pk", sql: `INSERT INTO parents VALUES ('p1', 'c2')`, wantKind: database.Unique, wantTarget: gorm.ErrDuplicatedKey},
		{name: "unique index", sql: `INSERT INTO parents VALUES ('p2', 'c1')`, wantKind: database.Unique, wantTarget: gorm.ErrDuplicatedKey},
		{name: "fk insert", sql: `INSERT INTO children VALUES ('ch2', 'missing', 1)`, wantKind: database.ForeignKey, wantTarget: gorm.ErrForeignKeyViolated},
		{name: "fk delete restrict", sql: `DELETE FROM parents WHERE id = 'p1'`, wantKind: database.ForeignKey, wantTarget: gorm.ErrForeignKeyViolated},
		{name: "non-fk trigger abort", sql: `INSERT INTO children VALUES ('abort', 'p1', 1)`, wantKind: database.Unknown},
		{name: "not null", sql: `INSERT INTO children VALUES ('ch3', 'p1', NULL)`, wantKind: database.NotNull},
		{name: "check", sql: `UPDATE children SET count = -1 WHERE id = 'ch1'`, wantKind: database.Check, wantTarget: gorm.ErrCheckConstraintViolated},
		{name: "syntax", sql: `SELECT FROM`, wantKind: database.Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawErr := h.Write().WithContext(t.Context()).Exec(tc.sql).Error
			if rawErr == nil {
				t.Fatalf("expected error for %s", tc.sql)
			}
			if got := database.Classify(rawErr); got != tc.wantKind {
				t.Fatalf("Classify(raw) = %s, want %s (%v)", got, tc.wantKind, rawErr)
			}
			translated := dialector.Translate(rawErr)
			if tc.wantTarget != nil && !stderrors.Is(translated, tc.wantTarget) {
				t.Fatalf("Translate = %v, want %v", translated, tc.wantTarget)
			}
			if got := database.Classify(translated); got != tc.wantKind {
				t.Fatalf("Classify(translated) = %s, want %s (%v)", got, tc.wantKind, translated)
			}
		})
	}
}
