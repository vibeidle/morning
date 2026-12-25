package plugin

import (
	"context"
	"os"
	"testing"

	"github.com/gin-gonic/gin"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/morning/db"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(databasetest.Main(m, func(ctx context.Context, h *database.Handle) error {
		if err := db.New(h).Migrate(ctx); err != nil {
			return err
		}
		if err := agentdb.New(h).Migrate(ctx); err != nil {
			return err
		}
		return scriptdb.New(h).Migrate(ctx)
	}))
}
