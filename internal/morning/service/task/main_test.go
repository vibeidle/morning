package task

import (
	"context"
	"os"
	"testing"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	morningdb "github.com/vibeidle/morning/internal/morning/db"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error {
		if err := morningdb.New(handle).Migrate(ctx); err != nil {
			return err
		}

		if err := workflowdb.New(handle).Migrate(ctx); err != nil {
			return err
		}
		if err := agentdb.New(handle).Migrate(ctx); err != nil {
			return err
		}
		return scriptdb.New(handle).Migrate(ctx)
	}))
}
