package morning

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"runtime/debug"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/service/execution"

	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// startAssembledApp assembles the application with real configuration and New so wiring tests can inspect its components and database.
func startAssembledApp(t *testing.T, connection database.Config, configure ...func(*conf.Config)) *Service {
	t.Helper()
	cfg := loadConfig(t)
	for _, f := range configure {
		f(cfg)
	}
	cfg.Database.Backend = string(connection.Backend)
	cfg.Database.SQLitePath = connection.SQLite.Path
	cfg.Database.PostgresDSN = connection.Postgres.DSN
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	return app
}

// invokeManagementTool executes a management tool through the real tool registry.
// A missing dependency in assembly calls a nil interface on the synchronous call path; turn that into an explicit failure
// so an unchecked panic cannot pass as a result.
func invokeManagementTool(t *testing.T, registry *agenttool.Registry, ctx context.Context, id, args string) (raw string, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s panicked instead of returning a result: %v\n%s", id, r, debug.Stack())
		}
	}()
	resolved, err := registry.Resolve(id, id, "", "", nil)
	if err != nil {
		return "", err
	}
	return registry.Execute(ctx, resolved, jsontext.Value(args), true, false)
}

// Incoming source identity cannot manage Automations through the assembled tool host.
func TestSourceEntityCannotManageAssembledAutomations(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		ctx := t.Context()
		store := db.New(app.database)

		registry, err := agenttool.NewRegistry(morningtool.AutomationEntries(applicationPrincipals(t, store), app.tasks, execution.New(store, app.runStore, app.runs, app.agents)))
		if err != nil {
			t.Fatal(err)
		}
		admin := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		function := installAutomationFunction(t, app, "local-boundary", `export default () => ({text:"fictional"})`)
		raw, err := invokeManagementTool(t, registry, admin, "automation.save", `{"op":"create","name":"independent","action":{"kind":"tool","tool":"`+function+`","input":{}}}`)
		if err != nil {
			t.Fatal(err)
		}
		var created struct {
			ID base.TaskID `json:"id"`
		}
		if err := json.Unmarshal([]byte(raw), &created); err != nil {
			t.Fatal(err)
		}
		incoming := morningtool.WithAccess(ctx, morningtool.Access{Management: true})
		if _, err := invokeManagementTool(t, registry, incoming, "automation.save", `{"op":"update","automationID":"`+string(created.ID)+`","name":"hijacked"}`); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("empty subject managed Automation: %v", err)
		}
		saved, err := store.Automation(ctx, created.ID)
		if err != nil || saved.Name != "independent" {
			t.Fatalf("unauthorized update changed state: %+v %v", saved, err)
		}
	})
}
