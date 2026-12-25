package analyze_test

import (
	"context"
	"os"
	"testing"

	morningdb "github.com/vibeidle/morning/internal/morning/db"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error {
		if err := morningdb.New(handle).Migrate(ctx); err != nil {
			return err
		}
		return workflowdb.New(handle).Migrate(ctx)
	}))
}
