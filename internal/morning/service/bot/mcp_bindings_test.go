package bot_test

import (
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func createTestMCPServer(t *testing.T, store *db.Store, slug string) model.MCPServer {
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

func TestBotMCPBindingsCreateUpdateAndPluginBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		svc := botservice.New(store, nil, nil, nil)
		svc.SetWorkspace(ws)

		srvA := createTestMCPServer(t, store, "kb-a")
		srvB := createTestMCPServer(t, store, "kb-b")

		defaultName := "Default Bot"
		defaultBot, err := svc.Create(ctx, model.BotChanges{Name: &defaultName})
		if err != nil {
			t.Fatalf("Create default bot: %v", err)
		}
		if got := defaultBot.DecodeMCPBindings(); got == nil || len(got) != 0 {
			t.Fatalf("default bot mcpBindings = %#v, want non-nil empty slice", got)
		}

		missingName := "Orphan Soul Bot"
		missingSoul := "# Should Not Persist"
		missingBindings := []model.MCPBinding{{ServerID: base.NewMCPServerID(), AllTools: true}}
		if _, err := svc.Create(ctx, model.BotChanges{
			Name:        &missingName,
			Soul:        &missingSoul,
			MCPBindings: &missingBindings,
		}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("Create with missing server err = %v, want ErrNotFound", err)
		}
		if exists, err := store.WorkspacePathExists(ctx, "/bots/Orphan-Soul-Bot/SOUL"); err != nil || exists {
			t.Fatalf("orphan SOUL written on missing MCP server: exists=%v err=%v", exists, err)
		}

		badBindings := []model.MCPBinding{{ServerID: srvA.ID, AllTools: false, Tools: []string{"  "}}}
		if _, err := svc.Create(ctx, model.BotChanges{
			Name:        &missingName,
			MCPBindings: &badBindings,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Create with empty tools err = %v, want ErrInvalidArgument", err)
		}

		boundName := "Bound Bot"
		initialBindings := []model.MCPBinding{
			{ServerID: srvA.ID, AllTools: true, Tools: []string{"ignored_when_all"}},
			{ServerID: srvB.ID, AllTools: false, Tools: []string{" search ", "search", "write"}},
		}
		created, err := svc.Create(ctx, model.BotChanges{
			Name:        &boundName,
			MCPBindings: &initialBindings,
		})
		if err != nil {
			t.Fatalf("Create bound bot: %v", err)
		}
		got := created.DecodeMCPBindings()
		if len(got) != 2 ||
			got[0].ServerID != srvA.ID || !got[0].AllTools || len(got[0].Tools) != 0 ||
			got[1].ServerID != srvB.ID || got[1].AllTools || !slices.Equal(got[1].Tools, []string{"search", "write"}) {
			t.Fatalf("created mcpBindings = %#v", got)
		}

		renamed := "Bound Bot v2"
		preserved, err := svc.Update(ctx, created.ID, model.BotChanges{Name: &renamed})
		if err != nil {
			t.Fatalf("Update name only: %v", err)
		}
		if got := preserved.DecodeMCPBindings(); len(got) != 2 || got[0].ServerID != srvA.ID || got[1].ServerID != srvB.ID {
			t.Fatalf("preserved mcpBindings = %#v, want 2 bindings kept", got)
		}

		nextBindings := []model.MCPBinding{{ServerID: srvB.ID, AllTools: true}}
		replaced, err := svc.Update(ctx, created.ID, model.BotChanges{MCPBindings: &nextBindings})
		if err != nil {
			t.Fatalf("Update mcpBindings: %v", err)
		}
		if got := replaced.DecodeMCPBindings(); len(got) != 1 || got[0].ServerID != srvB.ID || !got[0].AllTools {
			t.Fatalf("replaced mcpBindings = %#v", got)
		}

		emptyBindings := []model.MCPBinding{}
		cleared, err := svc.Update(ctx, created.ID, model.BotChanges{MCPBindings: &emptyBindings})
		if err != nil {
			t.Fatalf("Clear mcpBindings: %v", err)
		}
		if got := cleared.DecodeMCPBindings(); got == nil || len(got) != 0 {
			t.Fatalf("cleared mcpBindings = %#v, want empty slice", got)
		}

		now := sqltype.NormalizeTime(time.Now())
		pluginBot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "plugin-managed-bot",
			Name:        "Plugin Bot",
			Enabled:     true,
			OwnerPlugin: "sample-plugin",
			OwnerKey:    "main",
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := store.CreateBot(ctx, &pluginBot); err != nil {
			t.Fatalf("CreateBot plugin: %v", err)
		}
		for _, tc := range []struct {
			name     string
			bindings []model.MCPBinding
		}{
			{"non_empty", []model.MCPBinding{{ServerID: srvA.ID, AllTools: true}}},
			{"empty_slice", []model.MCPBinding{}},
		} {
			b := tc.bindings
			if _, err := svc.Update(ctx, pluginBot.ID, model.BotChanges{MCPBindings: &b}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("plugin bot update (%s) err = %v, want ErrInvalidArgument", tc.name, err)
			}
		}
		blockedName := "Renamed Plugin Bot"
		if _, err := svc.Update(ctx, pluginBot.ID, model.BotChanges{Name: &blockedName}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("plugin bot name update err = %v, want ErrPermissionDenied", err)
		}
		newModel := "provider/model-1"
		updatedPluginBot, err := svc.Update(ctx, pluginBot.ID, model.BotChanges{Model: &newModel})
		if err != nil || updatedPluginBot.Model != newModel {
			t.Fatalf("plugin bot model update = %+v err=%v", updatedPluginBot, err)
		}
	})
}
