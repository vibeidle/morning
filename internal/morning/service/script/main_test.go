package script

import (
	"context"
	"os"
	"testing"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	morningdb "github.com/vibeidle/morning/internal/morning/db"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, h *database.Handle) error {
		if err := morningdb.New(h).Migrate(ctx); err != nil {
			return err
		}
		if err := agentdb.New(h).Migrate(ctx); err != nil {
			return err
		}
		return scriptdb.New(h).Migrate(ctx)
	}))
}
