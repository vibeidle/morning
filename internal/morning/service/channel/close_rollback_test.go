package channel

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

// TestHandleCloseWaitsAfterManagerCancellation runs serially because its synctest bubble owns the timers and goroutines.
func TestHandleCloseWaitsAfterManagerCancellation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	path := filepath.Join(t.TempDir(), "close.db")
	synctest.Test(t, func(t *testing.T) {
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = path
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		if err := h.AutoMigrate(t.Context(), &model.ToolCall{}, &model.Morning{}, &model.Channel{}); err != nil {
			t.Fatal(err)
		}
		manager, err := New(2, ToolConfig{Timeout: time.Second, RetentionDays: 7, RetentionCount: 1000}, db.New(h), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		entered, release := make(chan struct{}), make(chan struct{})
		var rows *sql.Rows
		if err := h.Write().Callback().Delete().Before("gorm:delete").Register("test:hold_rollback", func(tx *gorm.DB) {
			rows = holdRollbackRows(t, tx.Statement.Context, tx.Statement.ConnPool)
			close(entered)
			<-release
		}); err != nil {
			t.Fatal(err)
		}
		if err := manager.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		<-entered
		defer rows.Close()
		if h.Stats().Writer.InUse != 1 {
			t.Fatal("transaction positive control: want one occupied connection")
		}
		stopped := make(chan error, 1)
		go func() { stopped <- manager.Close() }()
		synctest.Wait()
		close(release)
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if h.Stats().Writer.InUse != 1 {
			t.Fatal("manager returned without the expected pending rollback")
		}
		assertCloseWaitsForRows(t, h, rows, h.Close)
	})
}

// TestBackupCloseWaitsForCanceledRollback runs serially because its synctest bubble owns the timers and goroutines.
func TestBackupCloseWaitsForCanceledRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	home := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(home, "main.db")
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		if err := h.AutoMigrate(t.Context(), &model.Channel{}, &model.Morning{}); err != nil {
			t.Fatal(err)
		}
		manager, err := New(2, ToolConfig{Timeout: time.Second}, db.New(h), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		if err := manager.StartBackups(t.Context(), home, nil); err != nil {
			t.Fatal(err)
		}
		id := base.NewChannelID()
		e, err := manager.backups.entry(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := manager.backups.open(t.Context(), e, id, true); err != nil {
			t.Fatal(err)
		}
		backup := e.handle
		pool, err := backup.Write().DB()
		if err != nil {
			t.Fatal(err)
		}
		tx, err := pool.BeginTx(manager.backups.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		rows := holdRollbackRows(t, manager.backups.ctx, tx)
		defer rows.Close()
		assertCloseWaitsForRows(t, backup, rows, manager.Close)
		if err := tx.Rollback(); !errors.Is(err, sql.ErrTxDone) {
			t.Fatalf("backup transaction was not canceled: %v", err)
		}
	})
}

// holdRollbackRows scans into RawBytes so the rows retain their read lock even after cancellation.
func holdRollbackRows(t *testing.T, ctx context.Context, pool gorm.ConnPool) *sql.Rows {
	t.Helper()
	rows, err := pool.QueryContext(ctx, "SELECT 'held'")
	if err != nil {
		t.Fatal(err)
	}
	var raw sql.RawBytes
	if !rows.Next() {
		t.Fatal("missing row:", rows.Err())
	}
	if err := rows.Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return rows
}

func assertCloseWaitsForRows(t *testing.T, h *database.Handle, rows *sql.Rows, closeHandle func() error) {
	t.Helper()
	if h.Stats().Writer.InUse != 1 {
		t.Fatal("rollback positive control: want one occupied connection")
	}
	done := make(chan error, 1)
	go func() { done <- closeHandle() }()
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
		t.Errorf("Close returned with occupied pools: %+v", stats)
	}
}
