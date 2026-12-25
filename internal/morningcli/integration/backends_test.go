package integration_test

import (
	"testing"

	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func runDualBackend(t *testing.T, scenario func(t *testing.T, backend, postgresDSN string)) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Run("sqlite", func(t *testing.T) { scenario(t, "sqlite", "") })
	t.Run("postgres", func(t *testing.T) {
		scenario(t, "postgres", databasetest.PostgresSchema(t))
	})
}
