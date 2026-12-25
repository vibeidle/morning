package morning

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestServiceCloseWaitsForCanceledRollbacks runs serially because its synctest bubble owns the timers and goroutines.
// A long home path disables the Channel socket, and disabled logging keeps rotation out of the bubble.
// Scanning into RawBytes keeps canceled rows open until the test releases each rollback.
func TestServiceCloseWaitsForCanceledRollbacks(t *testing.T) {
	cfg := loadConfig(t)
	cfg.Home = filepath.Join(cfg.Home, strings.Repeat("h", 128))
	cfg.Log.Level = "disabled"
	synctest.Test(t, func(t *testing.T) {
		logs, err := xlog.Open(cfg.Log)
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		app, err := New(ctx, *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()
		synctest.Wait()
		handles := []*database.Handle{app.workflowDatabase, app.database}
		var held []*sql.Rows
		var transactions []*sql.Tx
		for _, h := range handles {
			pool, err := h.Write().DB()
			if err != nil {
				t.Fatal(err)
			}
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
			held = append(held, rows)
			transactions = append(transactions, tx)
		}
		cancel()
		synctest.Wait()
		for i, h := range handles {
			if h.Stats().Writer.InUse != 1 || !errors.Is(transactions[i].Rollback(), sql.ErrTxDone) {
				t.Fatalf("pool %d: canceled rollback positive control failed", i)
			}
		}
		done := make(chan error, 1)
		go func() { done <- app.Close() }()
		for i, rows := range held {
			synctest.Wait()
			if len(done) != 0 {
				t.Errorf("Service.Close returned before pool %d finished rollback", i)
			}
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		for i, h := range handles {
			if stats := h.Stats(); stats.Writer.InUse != 0 || stats.Reader.InUse != 0 {
				t.Errorf("pool %d: Service.Close returned with occupied pools: %+v", i, stats)
			}
			pool, err := h.Write().DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := pool.PingContext(t.Context()); err == nil {
				t.Errorf("pool %d: Service.Close did not close database", i)
			}
		}
	})
}
