package task

import (
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func createTaskTestMCPServer(t *testing.T, store *db.Store, slug string) model.MCPServer {
	t.Helper()
	srv := model.MCPServer{
		ID:   base.NewMCPServerID(),
		Slug: slug,
		Name: "MCP " + slug,
		URL:  "http://127.0.0.1:9999/mcp/" + slug,
		Mode: model.MCPServerModeOnDemand,
	}
	if err := store.CreateMCPServer(t.Context(), &srv); err != nil {
		t.Fatalf("CreateMCPServer(%s): %v", slug, err)
	}
	return srv
}

func TestAutomationMCPBindingsCRUDUpsertAndPluginBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := New(store, activeHistoryAccounts{}, nil, nil, nil, nil, 0)

		srvA := createTaskTestMCPServer(t, store, "auto-a")
		srvB := createTaskTestMCPServer(t, store, "auto-b")
		action := model.AutomationAction{Kind: "script", Code: "export default () => ({})"}

		name := "Default Auto"
		defaultAuto, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   &name,
			Action: &action,
		})
		if err != nil {
			t.Fatalf("Create default automation: %v", err)
		}
		if got := defaultAuto.DecodeMCPBindings(); got == nil || len(got) != 0 {
			t.Fatalf("default automation mcpBindings = %#v, want empty slice", got)
		}

		missingBindings := []model.MCPBinding{{ServerID: base.NewMCPServerID(), AllTools: true}}
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:        &name,
			Action:      &action,
			MCPBindings: &missingBindings,
		}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("Create with missing server err = %v, want ErrNotFound", err)
		}

		badBindings := []model.MCPBinding{{ServerID: srvA.ID, AllTools: false, Tools: []string{}}}
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:        &name,
			Action:      &action,
			MCPBindings: &badBindings,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Create with invalid bindings err = %v, want ErrInvalidArgument", err)
		}

		boundName := "Bound Auto"
		initialBindings := []model.MCPBinding{
			{ServerID: srvA.ID, AllTools: true, Tools: []string{"ignored"}},
			{ServerID: srvB.ID, AllTools: false, Tools: []string{" lookup ", "lookup", "save"}},
		}
		created, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:        &boundName,
			Action:      &action,
			MCPBindings: &initialBindings,
		})
		if err != nil {
			t.Fatalf("Create bound automation: %v", err)
		}
		got := created.DecodeMCPBindings()
		if len(got) != 2 ||
			got[0].ServerID != srvA.ID || !got[0].AllTools || len(got[0].Tools) != 0 ||
			got[1].ServerID != srvB.ID || got[1].AllTools || !slices.Equal(got[1].Tools, []string{"lookup", "save"}) {
			t.Fatalf("created mcpBindings = %#v", got)
		}

		renamed := "Bound Auto v2"
		preserved, err := svc.Update(ctx, auth.LocalAdmin, created.ID, model.AutomationChanges{Name: &renamed})
		if err != nil {
			t.Fatalf("Update name only: %v", err)
		}
		if got := preserved.DecodeMCPBindings(); len(got) != 2 {
			t.Fatalf("preserved mcpBindings = %#v, want 2", got)
		}

		nextBindings := []model.MCPBinding{{ServerID: srvB.ID, AllTools: true}}
		replaced, err := svc.Update(ctx, auth.LocalAdmin, created.ID, model.AutomationChanges{MCPBindings: &nextBindings})
		if err != nil {
			t.Fatalf("Update mcpBindings: %v", err)
		}
		if got := replaced.DecodeMCPBindings(); len(got) != 1 || got[0].ServerID != srvB.ID || !got[0].AllTools {
			t.Fatalf("replaced mcpBindings = %#v", got)
		}

		emptyBindings := []model.MCPBinding{}
		cleared, err := svc.Update(ctx, auth.LocalAdmin, created.ID, model.AutomationChanges{MCPBindings: &emptyBindings})
		if err != nil {
			t.Fatalf("Clear mcpBindings: %v", err)
		}
		if got := cleared.DecodeMCPBindings(); got == nil || len(got) != 0 {
			t.Fatalf("cleared mcpBindings = %#v, want empty slice", got)
		}

		dedup := "upsert-mcp-rule"
		upsertName := "Upsert Auto"
		upsertBindings := []model.MCPBinding{{ServerID: srvA.ID, AllTools: false, Tools: []string{"query"}}}
		upserted, err := svc.Upsert(ctx, auth.LocalAdmin, model.AutomationChanges{
			DedupKey:    &dedup,
			Name:        &upsertName,
			Action:      &action,
			MCPBindings: &upsertBindings,
		})
		if err != nil {
			t.Fatalf("Upsert create: %v", err)
		}
		if got := upserted.DecodeMCPBindings(); len(got) != 1 || got[0].ServerID != srvA.ID || !slices.Equal(got[0].Tools, []string{"query"}) {
			t.Fatalf("upserted create mcpBindings = %#v", got)
		}
		upsertName2 := "Upsert Auto v2"
		upsertedPreserved, err := svc.Upsert(ctx, auth.LocalAdmin, model.AutomationChanges{
			DedupKey: &dedup,
			Name:     &upsertName2,
		})
		if err != nil {
			t.Fatalf("Upsert preserve: %v", err)
		}
		if got := upsertedPreserved.DecodeMCPBindings(); len(got) != 1 || got[0].ServerID != srvA.ID {
			t.Fatalf("upserted preserve mcpBindings = %#v", got)
		}
		upsertedCleared, err := svc.Upsert(ctx, auth.LocalAdmin, model.AutomationChanges{
			DedupKey:    &dedup,
			MCPBindings: &emptyBindings,
		})
		if err != nil {
			t.Fatalf("Upsert clear: %v", err)
		}
		if got := upsertedCleared.DecodeMCPBindings(); got == nil || len(got) != 0 {
			t.Fatalf("upserted clear mcpBindings = %#v, want empty slice", got)
		}

		now := sqltype.NormalizeTime(time.Now())
		mustJSON := func(v any) sqltype.JSON {
			j, encErr := sqltype.EncodeJSON(v)
			if encErr != nil {
				t.Fatal(encErr)
			}
			return j
		}
		pluginAuto := model.Automation{
			ID:             base.NewTaskID(),
			OwnerPlugin:    "sample-plugin",
			DedupKey:       "plugin:sample-plugin:rule",
			Subject:        auth.LocalAdmin,
			Name:           "Plugin Rule",
			Trigger:        "manual",
			Events:         sqltype.StringList{},
			SessionRules:   mustJSON([]model.SessionRules{}),
			MessageFilters: mustJSON([]model.MessageFilter{}),
			Senders:        mustJSON(model.SenderSelection{}),
			Action:         mustJSON(action),
			PermissionMode: model.ChatPermissionStandard,
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := store.CreateAutomation(ctx, &pluginAuto); err != nil {
			t.Fatalf("CreateAutomation plugin: %v", err)
		}
		enabledFalse := false
		nonEmpty := []model.MCPBinding{{ServerID: srvA.ID, AllTools: true}}
		for _, tc := range []struct {
			name    string
			changes model.AutomationChanges
		}{
			{"non_empty", model.AutomationChanges{MCPBindings: &nonEmpty}},
			{"empty_slice", model.AutomationChanges{MCPBindings: &emptyBindings}},
			{"with_enabled_toggle", model.AutomationChanges{Enabled: &enabledFalse, MCPBindings: &nonEmpty}},
			{"with_enabled_toggle_empty", model.AutomationChanges{Enabled: &enabledFalse, MCPBindings: &emptyBindings}},
		} {
			if _, err := svc.Update(ctx, auth.LocalAdmin, pluginAuto.ID, tc.changes); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("plugin automation update (%s) err = %v, want ErrInvalidArgument", tc.name, err)
			}
		}
		toggled, err := svc.Update(ctx, auth.LocalAdmin, pluginAuto.ID, model.AutomationChanges{Enabled: &enabledFalse})
		if err != nil || toggled.Enabled {
			t.Fatalf("plugin automation toggle enabled = %+v err=%v", toggled, err)
		}
	})
}
