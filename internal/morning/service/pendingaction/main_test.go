package pendingaction_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	morningdb "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestMain(m *testing.M) {
	if err := lexical.Initialize(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error { return morningdb.New(handle).Migrate(ctx) }))
}
