package channel_test

import (
	"context"
	"os"
	"testing"

	morningdb "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error { return morningdb.New(handle).Migrate(ctx) }))
}
