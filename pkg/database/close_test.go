package database_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func closeConfigs(t *testing.T, test func(*testing.T, database.Config)) {
	t.Helper()
	for _, name := range []string{"sqlite", "sqlite-reader", "postgres", "postgres-simple"} {
		t.Run(name, func(t *testing.T) {
			cfg := database.DefaultConfig(database.SQLite)
			cfg.SQLite.Path = filepath.Join(t.TempDir(), "close.db")
			if name == "sqlite-reader" {
				cfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
			} else if strings.HasPrefix(name, "postgres") {
				cfg = database.DefaultConfig(database.PostgreSQL)
				cfg.Postgres.DSN = databasetest.PostgresSchema(t)
				cfg.Postgres.PreferSimpleProtocol = name == "postgres-simple"
			}
			test(t, cfg)
		})
	}
}

// TestCloseWaitsForCanceledRollback runs serially because its synctest bubble owns the timers and goroutines.
// RawBytes holds the rows' read lock until Close, preventing the canceled transaction from rolling back early.
func TestCloseWaitsForCanceledRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	closeConfigs(t, func(t *testing.T, cfg database.Config) {
		synctest.Test(t, func(t *testing.T) {
			h, err := database.Open(t.Context(), cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			pool, err := h.Write().DB()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tx, err := pool.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			rows, err := tx.QueryContext(ctx, "SELECT 'held'")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var raw sql.RawBytes
			if !rows.Next() {
				t.Fatal("missing row:", rows.Err())
			}
			if err := rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			cancel()
			synctest.Wait()
			if err := tx.Rollback(); !errors.Is(err, sql.ErrTxDone) {
				t.Fatalf("canceled transaction = %v, want ErrTxDone", err)
			}
			if got := h.Stats().Writer.InUse; got != 1 {
				t.Fatalf("rollback positive control: InUse=%d, want 1", got)
			}
			done := make(chan error, 1)
			go func() { done <- h.Close() }()
			synctest.Wait()
			if len(done) != 0 {
				t.Error("Close returned before cancellation rollback released its connection")
			}
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if stats := h.Stats(); stats.Writer.InUse != 0 || stats.Reader.InUse != 0 {
				t.Fatalf("Close returned with occupied pools: %+v", stats)
			}
			if err := h.Close(); err != nil {
				t.Fatal("repeated Close:", err)
			}
		})
	})
}

// TestCloseRejectsLeakedConnections runs serially because its synctest bubble owns the timers and goroutines.
func TestCloseRejectsLeakedConnections(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	closeConfigs(t, func(t *testing.T, cfg database.Config) {
		resources := []string{"rows", "conn"}
		if cfg.SQLite.Reader.MaxOpen > 0 {
			resources = append(resources, "both-pools")
		}
		for _, resource := range resources {
			t.Run(resource, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h, err := database.Open(t.Context(), cfg, zerolog.Nop())
					if err != nil {
						t.Fatal(err)
					}
					defer h.Close()
					pool, err := h.Read().DB()
					if err != nil {
						t.Fatal(err)
					}
					defer pool.Close()
					defer mustWritePool(t, h).Close()
					var release func() error
					if resource == "rows" {
						rows, err := pool.QueryContext(t.Context(), "SELECT 'held'")
						if err != nil {
							t.Fatal(err)
						}
						release = rows.Close
					} else {
						conn, err := pool.Conn(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						release = conn.Close
						if resource == "both-pools" {
							writer, err := mustWritePool(t, h).Conn(t.Context())
							if err != nil {
								t.Fatal(err)
							}
							release = func() error { return errors.Join(conn.Close(), writer.Close()) }
						}
					}
					defer release()
					stats := h.Stats()
					wantWriter := 1
					if stats.SeparateReader && resource != "both-pools" {
						wantWriter = 0
					}
					if stats.Reader.InUse != 1 || stats.Writer.InUse != wantWriter {
						t.Fatalf("leak positive control: %+v", stats)
					}
					err = h.Close()
					if !errors.Is(err, database.ErrCloseTimeout) {
						t.Errorf("Close error = %v, want ErrCloseTimeout", err)
					}
					wantCounts := "writer=1"
					if stats.SeparateReader {
						wantCounts = "writer=0, reader=1"
						if resource == "both-pools" {
							wantCounts = "writer=1, reader=1"
						}
					}
					if err == nil || err.Error() != database.ErrCloseTimeout.Error()+": "+wantCounts {
						t.Errorf("Close must report %s: %v", wantCounts, err)
					}
					for _, db := range []*sql.DB{pool, mustWritePool(t, h)} {
						ctx, cancel := context.WithCancel(t.Context())
						cancel()
						if err := db.PingContext(ctx); err == nil || !strings.Contains(err.Error(), "database is closed") {
							t.Errorf("pool not closed after timeout: %v", err)
						}
					}
					if releaseErr := release(); releaseErr != nil {
						t.Fatal(releaseErr)
					}
					if again := h.Close(); again != err {
						t.Errorf("repeated Close changed result: first=%v, again=%v", err, again)
					}
				})
			})
		}
	})
}

func mustWritePool(t *testing.T, h *database.Handle) *sql.DB {
	t.Helper()
	pool, err := h.Write().DB()
	if err != nil {
		t.Fatal(err)
	}
	return pool
}
