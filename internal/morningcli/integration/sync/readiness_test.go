package sync_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
)

// commitBarrierPool pauses after the real commit, while Sync still owns its gate.
type commitBarrierPool struct{ *sql.DB }

func (p commitBarrierPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &commitBarrierTx{Tx: tx}, nil
}

type commitBarrierTx struct {
	*sql.Tx
	afterCommit func()
}

func (tx *commitBarrierTx) Commit() error {
	err := tx.Tx.Commit()
	if err == nil && tx.afterCommit != nil {
		tx.afterCommit()
	}
	return err
}

// TestSyncSourceWaitsForFullSyncCompletion holds the initial sync gate after commit until the fixture issues a sync request.
func TestSyncSourceWaitsForFullSyncCompletion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		server := syncServer(t, store, 0)
		pool, err := handle.Write().DB()
		if err != nil {
			t.Fatal(err)
		}
		handle.Write().Statement.ConnPool = commitBarrierPool{pool}
		committed, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		barrier := sync.OnceFunc(func() { close(committed); <-release })
		if err := handle.Write().Callback().Create().Before("gorm:create").Register("test:sync-commit-barrier", func(tx *gorm.DB) {
			if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "channel_sync_states" {
				tx.Statement.ConnPool.(*commitBarrierTx).afterCommit = barrier
			}
		}); err != nil {
			t.Fatal(err)
		}
		handler := server.Config.Handler
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sync") {
				<-committed
				unblock()
			}
			handler.ServeHTTP(w, r)
		})
		fixture := testsource.Fixture{Contacts: []channelmodel.Contact{{ID: "baseline"}}}
		sdk, _, id := syncSource(t, server, "completion", fixture)
		<-committed
		if contacts := readPage[channelmodel.Contact](t, server, id, "/contacts"); len(contacts) != 1 || contacts[0].ID != "baseline" {
			t.Fatalf("committed directory = %+v", contacts)
		}
		report(t, sdk, channelmodel.SyncDelta{Seq: 2, Contacts: []channelmodel.Contact{{ID: "next"}}})
		if contacts := readPage[channelmodel.Contact](t, server, id, "/contacts"); len(contacts) != 2 || contacts[1].ID != "next" {
			t.Fatalf("delta directory = %+v", contacts)
		}
	})
}
