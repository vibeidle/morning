package agent_test

import (
	"context"
	"os"
	"slices"
	"testing"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error {
		if err := workflowdb.New(handle).Migrate(ctx); err != nil {
			return err
		}
		return agentdb.New(handle).Migrate(ctx)
	}))
}

func TestDeclaredSessionSchema(t *testing.T) {
	t.Parallel()
	for _, run := range []func(*testing.T, func(*testing.T, *database.Handle)){databasetest.RunBackends, databasetest.RunEmpty} {
		run(t, func(t *testing.T, h *database.Handle) {
			tables, err := h.Read().Migrator().GetTables()
			slices.Sort(tables)
			want := []string{"agent_session_entries", "agent_sessions", "runs", "step_runs", "trace_contents"}
			if err != nil || !slices.Equal(tables, want) {
				t.Fatalf("declared Agent schema = %v, want %v, err=%v", tables, want, err)
			}
			store := agentdb.New(h)
			session, err := store.Resolve(t.Context(), "", "schema", "session")
			if err != nil {
				t.Fatal(err)
			}
			saved, err := store.Session(t.Context(), session.ID)
			if err != nil || saved.Scope == nil || *saved.Scope != "schema" || saved.Key == nil || *saved.Key != "session" {
				t.Fatalf("saved session = %+v, err=%v", saved, err)
			}
			if err := store.Delete(t.Context(), session.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Session(t.Context(), session.ID); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("deleted session = %v", err)
			}
		})
	}
}
