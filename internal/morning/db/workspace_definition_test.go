package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWorkspaceDefinitionWaitHonorsDeadline(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		held, release := make(chan struct{}), make(chan struct{})
		owner := make(chan error, 1)
		go func() {
			owner <- store.WorkspaceWrite(t.Context(), func(*db.WorkspaceTx) error { close(held); <-release; return nil })
		}()
		<-held
		defer func() {
			close(release)
			if err := <-owner; err != nil {
				t.Error(err)
			}
		}()
		ctx, cancel := context.WithDeadline(t.Context(), time.Now())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- store.WorkspaceWrite(ctx, func(*db.WorkspaceTx) error { return errors.New("canceled writer entered the transaction") })
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("deadline: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("expired edit is still waiting for the owner to release the writer")
		}
	})
}
