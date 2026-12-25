package http

import (
	"context"
	"os"
	"testing"

	"github.com/gin-gonic/gin"

	morningdb "github.com/vibeidle/morning/internal/morning/db"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error {
		if err := morningdb.New(handle).Migrate(ctx); err != nil {
			return err
		}
		return scriptdb.New(handle).Migrate(ctx)
	}))
}
