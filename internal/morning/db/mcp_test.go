package db_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func seedMCPServer(t *testing.T, store *db.Store, slug, name, rawURL string, headers map[string]string) model.MCPServer {
	t.Helper()
	row := model.MCPServer{
		Slug: slug,
		Name: name,
		URL:  rawURL,
	}
	if headers != nil {
		row.HeadersJSON = encodeTestJSON(t, headers)
	}
	if err := store.CreateMCPServer(t.Context(), &row); err != nil {
		t.Fatalf("CreateMCPServer(%s): %v", slug, err)
	}
	return row
}

func TestMCPServerCRUDAndSlugConflict(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		headers := map[string]string{
			"Authorization": "Bearer sk-1234567890abcdef",
			"X-Workspace":   "alpha",
		}
		toolModes := map[string]string{
			"kb_search": model.MCPServerModeEnabled,
			"run_code":  model.MCPServerModeDisabled,
		}
		srv := model.MCPServer{
			Slug:          "kb",
			Name:          "Knowledge Base",
			Description:   "Internal KB MCP",
			URL:           "https://kb.example.com/mcp",
			ToolModesJSON: encodeTestJSON(t, toolModes),
			HeadersJSON:   encodeTestJSON(t, headers),
		}
		if err := store.CreateMCPServer(ctx, &srv); err != nil {
			t.Fatalf("CreateMCPServer: %v", err)
		}
		if err := srv.ID.Validate(); err != nil {
			t.Fatalf("generated ID invalid: %v", err)
		}
		if srv.Mode != model.MCPServerModeOnDemand || srv.TimeoutSeconds != 60 || srv.ConfigVersion != 1 {
			t.Fatalf("unexpected defaults: mode=%q timeout=%d ver=%d", srv.Mode, srv.TimeoutSeconds, srv.ConfigVersion)
		}

		got, err := store.MCPServer(ctx, srv.ID)
		if err != nil {
			t.Fatalf("MCPServer: %v", err)
		}
		if got.Slug != "kb" || got.Name != "Knowledge Base" || got.Headers()["Authorization"] != headers["Authorization"] || got.ToolModes()["run_code"] != model.MCPServerModeDisabled {
			t.Fatalf("unexpected fetched server: %+v", got)
		}

		bySlug, err := store.MCPServerBySlug(ctx, "kb")
		if err != nil || bySlug.ID != srv.ID {
			t.Fatalf("MCPServerBySlug = %+v, %v", bySlug, err)
		}

		list, err := store.ListMCPServers(ctx)
		if err != nil || len(list) != 1 || list[0].ID != srv.ID {
			t.Fatalf("ListMCPServers = %+v, %v", list, err)
		}

		dup := model.MCPServer{
			Slug: "kb",
			Name: "Duplicate KB",
			URL:  "https://kb2.example.com/mcp",
		}
		if err := store.CreateMCPServer(ctx, &dup); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("duplicate slug err = %v, want ErrConflict", err)
		}
	})
}

func TestUpdateMCPServerPartialHeadersURLAndSnapshotVersion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		origHeaders := map[string]string{
			"Authorization": "Bearer secret-token-12345678",
			"X-Tenant":      "team-a",
		}
		srv := seedMCPServer(t, store, "docs", "Docs", "https://docs.example.com/mcp", origHeaders)

		syncedAt := sqltype.NormalizeTime(time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC))
		snap1 := model.MCPSnapshot{
			ProtocolVersion:    "2025-11-25",
			ServerName:         "docs-srv",
			ServerVersion:      "1.0.0",
			Instructions:       "Use kb_search first.",
			ResourcesSupported: true,
			Tools: []model.MCPToolMeta{
				{Name: "kb_search", InputSchema: jsontext.Value(`{"type":"object"}`)},
			},
			Resources: []model.MCPResourceMeta{
				{URI: "kb://readme", Name: "README"},
			},
			Warnings: []string{"minor warning"},
		}
		updated, err := store.CommitMCPSnapshot(ctx, srv.ID, 1, snap1, syncedAt)
		if err != nil || !updated {
			t.Fatalf("CommitMCPSnapshot(v1) = %v, %v", updated, err)
		}

		errRecorded, err := store.RecordMCPSyncError(ctx, srv.ID, 1, "upstream timeout")
		if err != nil || !errRecorded {
			t.Fatalf("RecordMCPSyncError(v1) = %v, %v", errRecorded, err)
		}
		afterErr, err := store.MCPServer(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterErr.LastError != "upstream timeout" || afterErr.Snapshot().ServerName != "docs-srv" || !afterErr.LastSyncedAt.Equal(syncedAt) {
			t.Fatalf("RecordMCPSyncError corrupted snapshot: err=%q snap=%+v syncedAt=%v", afterErr.LastError, afterErr.Snapshot(), afterErr.LastSyncedAt)
		}

		modeEnabled := model.MCPServerModeEnabled
		v2, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{
			Mode: &modeEnabled,
		})
		if err != nil {
			t.Fatalf("UpdateMCPServer(mode only): %v", err)
		}
		if v2.ConfigVersion != 2 || v2.Mode != model.MCPServerModeEnabled {
			t.Fatalf("unexpected v2 state: %+v", v2)
		}
		if v2.Headers()["Authorization"] != origHeaders["Authorization"] || v2.Headers()["X-Tenant"] != "team-a" {
			t.Fatalf("mode-only update wiped headers: %+v", v2.Headers())
		}
		if v2.Snapshot().ServerName != "docs-srv" {
			t.Fatalf("mode-only update wiped snapshot: %+v", v2.Snapshot())
		}

		staleSnap := model.MCPSnapshot{ServerName: "stale-overwrite"}
		staleOK, err := store.CommitMCPSnapshot(ctx, srv.ID, 1, staleSnap, syncedAt.Add(time.Minute))
		if err != nil || staleOK {
			t.Fatalf("CommitMCPSnapshot(stale v1) = (%v, %v), want (false, nil)", staleOK, err)
		}
		checkStale, err := store.MCPServer(ctx, srv.ID)
		if err != nil || checkStale.Snapshot().ServerName != "docs-srv" || checkStale.LastError != "upstream timeout" {
			t.Fatalf("stale CommitMCPSnapshot modified row: %+v %v", checkStale, err)
		}

		snap2 := model.MCPSnapshot{ServerName: "docs-srv-v2"}
		v2OK, err := store.CommitMCPSnapshot(ctx, srv.ID, 2, snap2, syncedAt.Add(2*time.Minute))
		if err != nil || !v2OK {
			t.Fatalf("CommitMCPSnapshot(v2) = (%v, %v), want (true, nil)", v2OK, err)
		}
		afterV2Snap, err := store.MCPServer(ctx, srv.ID)
		if err != nil || afterV2Snap.LastError != "" || afterV2Snap.Snapshot().ServerName != "docs-srv-v2" {
			t.Fatalf("CommitMCPSnapshot(v2) state = %+v %v", afterV2Snap, err)
		}

		masked := model.MaskMCPHeaders(origHeaders)
		sameURL := "https://docs.example.com/mcp"
		partialHeaders := map[string]string{
			"Authorization": masked["Authorization"],
			"X-Extra":       "added",
		}
		v3, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{
			URL:     &sameURL,
			Headers: &partialHeaders,
		})
		if err != nil {
			t.Fatalf("UpdateMCPServer(same URL + masked header): %v", err)
		}
		if v3.ConfigVersion != 3 || v3.Headers()["Authorization"] != origHeaders["Authorization"] || v3.Headers()["X-Extra"] != "added" {
			t.Fatalf("unexpected v3 headers: %+v", v3.Headers())
		}
		if _, exists := v3.Headers()["X-Tenant"]; exists {
			t.Fatalf("omitted header X-Tenant should be deleted: %+v", v3.Headers())
		}
		if v3.Snapshot().ServerName != "docs-srv-v2" {
			t.Fatalf("same-URL update should not clear snapshot: %+v", v3.Snapshot())
		}

		newURL := "https://docs-new.example.com/mcp"
		if _, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{
			URL: &newURL,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("URL change with omitted non-empty headers err = %v, want ErrInvalidArgument", err)
		}
		maskedCarry := map[string]string{"Authorization": masked["Authorization"]}
		if _, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{
			URL:     &newURL,
			Headers: &maskedCarry,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("URL change with masked header err = %v, want ErrInvalidArgument", err)
		}

		freshHeaders := map[string]string{"Authorization": "Bearer new-secret-99999999"}
		v4, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{
			URL:     &newURL,
			Headers: &freshHeaders,
		})
		if err != nil {
			t.Fatalf("UpdateMCPServer(new URL + fresh headers): %v", err)
		}
		if v4.ConfigVersion != 4 || v4.URL != newURL || v4.Headers()["Authorization"] != "Bearer new-secret-99999999" {
			t.Fatalf("unexpected v4 config: %+v", v4)
		}
		if v4.Snapshot().ServerName != "" || !v4.LastSyncedAt.IsZero() || v4.LastError != "" {
			t.Fatalf("URL change did not clear snapshot/sync metadata: snap=%+v syncedAt=%v err=%q", v4.Snapshot(), v4.LastSyncedAt, v4.LastError)
		}

		noHdr := seedMCPServer(t, store, "public-mcp", "Public MCP", "https://pub1.example.com/mcp", nil)
		pubNewURL := "https://pub2.example.com/mcp"
		pubUpdated, err := store.UpdateMCPServer(ctx, noHdr.ID, model.MCPServerChanges{URL: &pubNewURL})
		if err != nil || pubUpdated.URL != pubNewURL || pubUpdated.ConfigVersion != 2 {
			t.Fatalf("no-header URL change = %+v, %v", pubUpdated, err)
		}
	})
}

func TestMCPBindingsOnBotAndAutomationAndDeleteFlow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())

		srvA := seedMCPServer(t, store, "kb", "Knowledge Base", "https://kb.example.com/mcp", nil)
		srvB := seedMCPServer(t, store, "crm", "CRM", "https://crm.example.com/mcp", nil)
		missingID := base.NewMCPServerID()

		badBot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "bad-bot",
			Name:        "Bad Bot",
			Enabled:     true,
			SoulPath:    model.DefaultBotSoulPath("bad-bot"),
			MCPBindings: encodeTestJSON(t, []model.MCPBinding{{ServerID: missingID, AllTools: true}}),
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := store.CreateBot(ctx, &badBot); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("CreateBot(missing server) err = %v, want ErrNotFound", err)
		}

		pluginBot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "plugin-bot",
			Name:        "Plugin Bot",
			Enabled:     true,
			OwnerPlugin: "acme.plugin",
			OwnerKey:    "main",
			MCPBindings: encodeTestJSON(t, []model.MCPBinding{{ServerID: srvA.ID, AllTools: true}}),
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := store.CreateBot(ctx, &pluginBot); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("CreateBot(plugin-owned with bindings) err = %v, want ErrInvalidArgument", err)
		}
		pluginBot.MCPBindings = encodeTestJSON(t, []model.MCPBinding{})
		if err := store.CreateBot(ctx, &pluginBot); err != nil {
			t.Fatalf("CreateBot(plugin-owned empty bindings): %v", err)
		}
		if _, err := store.UpdateBot(ctx, pluginBot.ID, map[string]any{
			"mcp_bindings": []model.MCPBinding{{ServerID: srvA.ID, AllTools: true}},
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("UpdateBot(plugin-owned with bindings) err = %v, want ErrInvalidArgument", err)
		}

		pluginAuto := model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "local_admin",
			Name:           "Plugin Rule",
			OwnerPlugin:    "acme.plugin",
			Trigger:        "manual",
			Events:         sqltype.StringList{},
			SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
			MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
			Senders:        encodeTestJSON(t, model.SenderSelection{}),
			Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			MCPBindings:    encodeTestJSON(t, []model.MCPBinding{{ServerID: srvA.ID, AllTools: true}}),
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := store.CreateAutomation(ctx, &pluginAuto); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("CreateAutomation(plugin-owned with bindings) err = %v, want ErrInvalidArgument", err)
		}
		pluginAuto.MCPBindings = encodeTestJSON(t, []model.MCPBinding{})
		if err := store.CreateAutomation(ctx, &pluginAuto); err != nil {
			t.Fatalf("CreateAutomation(plugin-owned empty bindings): %v", err)
		}
		if err := store.UpdateAutomation(ctx, pluginAuto.ID, map[string]any{
			"mcp_bindings": []model.MCPBinding{{ServerID: srvA.ID, AllTools: false, Tools: []string{"kb_search"}}},
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("UpdateAutomation(plugin-owned with bindings) err = %v, want ErrInvalidArgument", err)
		}

		userBot := seedBot(t, store, "ops-bot", "Ops Bot")
		updatedBot, err := store.UpdateBot(ctx, userBot.ID, map[string]any{
			"mcp_bindings": []model.MCPBinding{
				{ServerID: srvA.ID, AllTools: false, Tools: []string{" kb_search ", "kb_search", "doc_write"}},
				{ServerID: srvB.ID, AllTools: true, Tools: []string{"ignored"}},
			},
		})
		if err != nil {
			t.Fatalf("UpdateBot(valid bindings): %v", err)
		}
		botBindings := updatedBot.DecodeMCPBindings()
		if len(botBindings) != 2 || !slices.Equal(botBindings[0].Tools, []string{"kb_search", "doc_write"}) || !botBindings[1].AllTools || botBindings[1].Tools != nil {
			t.Fatalf("unexpected normalized bot bindings: %+v", botBindings)
		}

		userAuto := model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "local_admin",
			Name:           "Daily Sync",
			Trigger:        "manual",
			Events:         sqltype.StringList{},
			SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
			MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
			Senders:        encodeTestJSON(t, model.SenderSelection{}),
			Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			MCPBindings:    encodeTestJSON(t, []model.MCPBinding{{ServerID: srvA.ID, AllTools: true}}),
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := store.CreateAutomation(ctx, &userAuto); err != nil {
			t.Fatalf("CreateAutomation(valid bindings): %v", err)
		}
		if err := store.UpdateAutomation(ctx, userAuto.ID, map[string]any{
			"mcp_bindings": []model.MCPBinding{{ServerID: missingID, AllTools: true}},
		}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("UpdateAutomation(missing server) err = %v, want ErrNotFound", err)
		}

		refBots, refAutos, err := store.MCPServerReferences(ctx, srvA.ID)
		if err != nil {
			t.Fatalf("MCPServerReferences: %v", err)
		}
		if len(refBots) != 1 || refBots[0].ID != string(userBot.ID) || refBots[0].Name != "Ops Bot" || refBots[0].AllTools || !slices.Equal(refBots[0].Tools, []string{"kb_search", "doc_write"}) {
			t.Fatalf("unexpected refBots: %+v", refBots)
		}
		if len(refAutos) != 1 || refAutos[0].ID != string(userAuto.ID) || refAutos[0].Name != "Daily Sync" || !refAutos[0].AllTools {
			t.Fatalf("unexpected refAutos: %+v", refAutos)
		}

		cBots, cAutos, err := store.DeleteMCPServer(ctx, srvA.ID, false)
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("DeleteMCPServer(force=false) err = %v, want ErrConflict", err)
		}
		if len(cBots) != 1 || cBots[0].Name != "Ops Bot" || len(cAutos) != 1 || cAutos[0].Name != "Daily Sync" {
			t.Fatalf("DeleteMCPServer(force=false) refs = (%+v, %+v)", cBots, cAutos)
		}
		if _, err := store.MCPServer(ctx, srvA.ID); err != nil {
			t.Fatalf("server should still exist after force=false conflict: %v", err)
		}

		fBots, fAutos, err := store.DeleteMCPServer(ctx, srvA.ID, true)
		if err != nil {
			t.Fatalf("DeleteMCPServer(force=true): %v", err)
		}
		if len(fBots) != 1 || len(fAutos) != 1 {
			t.Fatalf("DeleteMCPServer(force=true) affected refs = (%+v, %+v)", fBots, fAutos)
		}
		if _, err := store.MCPServer(ctx, srvA.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("srvA should be deleted: %v", err)
		}

		reloadedBot, err := store.Bot(ctx, userBot.ID)
		if err != nil {
			t.Fatal(err)
		}
		gotBotBindings := reloadedBot.DecodeMCPBindings()
		if len(gotBotBindings) != 1 || gotBotBindings[0].ServerID != srvB.ID || !gotBotBindings[0].AllTools {
			t.Fatalf("bot bindings after force delete = %+v, want only srvB", gotBotBindings)
		}

		reloadedAuto, err := store.Automation(ctx, userAuto.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotAutoBindings := reloadedAuto.DecodeMCPBindings(); len(gotAutoBindings) != 0 {
			t.Fatalf("automation bindings after force delete = %+v, want empty", gotAutoBindings)
		}

		if _, _, err := store.DeleteMCPServer(ctx, srvA.ID, false); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("DeleteMCPServer(missing) err = %v, want ErrNotFound", err)
		}
	})
}

func TestMCPDeleteAndBindingConcurrencyIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())

		for i := range 8 {
			srv := seedMCPServer(t, store, "race-"+string(rune('a'+i)), "Race MCP", "https://race.example.com/mcp", nil)
			var targetBot base.BotID
			var targetAuto base.TaskID
			switch i % 4 {
			case 1:
				targetBot = seedBot(t, store, "race-bot-upd-"+string(rune('a'+i)), "Race Bot").ID
			case 3:
				targetAuto = seedAutomationForBot(t, store, "", "manual", true, time.Time{}).ID
			}

			var wg sync.WaitGroup
			start := make(chan struct{})
			var delErr, bindErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, _, delErr = store.DeleteMCPServer(ctx, srv.ID, false)
			}()
			go func() {
				defer wg.Done()
				<-start
				switch i % 4 {
				case 0:
					row := model.Bot{
						ID:          base.NewBotID(),
						Slug:        "race-bot-new-" + string(rune('a'+i)),
						Name:        "Race Bot New",
						Enabled:     true,
						SoulPath:    model.DefaultBotSoulPath("race-bot-new-" + string(rune('a'+i))),
						MCPBindings: encodeTestJSON(t, []model.MCPBinding{{ServerID: srv.ID, AllTools: true}}),
						CreatedAt:   now,
						UpdatedAt:   now,
					}
					bindErr = store.CreateBot(ctx, &row)
				case 1:
					_, bindErr = store.UpdateBot(ctx, targetBot, map[string]any{
						"mcp_bindings": []model.MCPBinding{{ServerID: srv.ID, AllTools: true}},
					})
				case 2:
					row := model.Automation{
						ID:             base.NewTaskID(),
						Subject:        "local_admin",
						Name:           "race-auto-new",
						Trigger:        "manual",
						Events:         sqltype.StringList{},
						SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
						MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
						Senders:        encodeTestJSON(t, model.SenderSelection{}),
						Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
						MCPBindings:    encodeTestJSON(t, []model.MCPBinding{{ServerID: srv.ID, AllTools: true}}),
						Enabled:        true,
						CreatedAt:      now,
						UpdatedAt:      now,
					}
					bindErr = store.CreateAutomation(ctx, &row)
				case 3:
					bindErr = store.UpdateAutomation(ctx, targetAuto, map[string]any{
						"mcp_bindings": []model.MCPBinding{{ServerID: srv.ID, AllTools: true}},
					})
				}
			}()
			close(start)
			wg.Wait()

			if delErr == nil && bindErr == nil {
				t.Fatalf("race iter %d: BOTH DeleteMCPServer(force=false) and binding succeeded, leaving dangling reference", i)
			}
			if delErr != nil && !errors.Is(delErr, errors.ErrConflict) {
				t.Fatalf("race iter %d: unexpected DeleteMCPServer error: %v", i, delErr)
			}
			if bindErr != nil && !errors.Is(bindErr, errors.ErrNotFound) {
				t.Fatalf("race iter %d: unexpected binding error: %v", i, bindErr)
			}
		}
	})
}

func waitForPGBotRowLockWait(ctx context.Context, h *database.Handle) {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int64
		_ = h.Read().WithContext(ctx).Raw(`
			SELECT COUNT(*)
			FROM pg_stat_activity
			WHERE datname = current_database()
			  AND wait_event_type = 'Lock'
			  AND wait_event IN ('transactionid', 'tuple')
		`).Scan(&waiting).Error
		if waiting > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMCPForceDeleteConcurrentBindings verifies M1:
//  1. Concurrent DeleteMCPServer(A, force=true) and DeleteMCPServer(B, force=true) on a Bot/Automation bound to [A, B]
//     must serialize on the referencing row FOR UPDATE so final mcp_bindings is empty [].
//  2. Concurrent DeleteMCPServer(A, force=true) and UpdateBot/UpdateAutomation clearing mcp_bindings to []
//     must never resurrect server B from a stale pre-lock read.
func TestMCPForceDeleteConcurrentBindings(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())

		for i := range 8 {
			srvA := seedMCPServer(t, store, fmt.Sprintf("fd-a-%d", i), "Force A", "https://fda.example.com/mcp", nil)
			srvB := seedMCPServer(t, store, fmt.Sprintf("fd-b-%d", i), "Force B", "https://fdb.example.com/mcp", nil)
			bothBindings := []model.MCPBinding{
				{ServerID: srvA.ID, AllTools: true},
				{ServerID: srvB.ID, AllTools: false, Tools: []string{"tool_b"}},
			}
			bot := seedBot(t, store, fmt.Sprintf("fd-bot-%d", i), "FD Bot")
			if _, err := store.UpdateBot(ctx, bot.ID, map[string]any{"mcp_bindings": bothBindings}); err != nil {
				t.Fatalf("UpdateBot(both): %v", err)
			}
			auto := model.Automation{
				ID:             base.NewTaskID(),
				Subject:        "local_admin",
				Name:           fmt.Sprintf("fd-auto-%d", i),
				Trigger:        "manual",
				Events:         sqltype.StringList{},
				SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
				MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
				Senders:        encodeTestJSON(t, model.SenderSelection{}),
				Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
				MCPBindings:    encodeTestJSON(t, bothBindings),
				Enabled:        true,
				CreatedAt:      now,
				UpdatedAt:      now,
			}
			if err := store.CreateAutomation(ctx, &auto); err != nil {
				t.Fatalf("CreateAutomation(both): %v", err)
			}

			var wg sync.WaitGroup
			start := make(chan struct{})
			var errA, errB error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, _, errA = store.DeleteMCPServer(ctx, srvA.ID, true)
			}()
			go func() {
				defer wg.Done()
				<-start
				_, _, errB = store.DeleteMCPServer(ctx, srvB.ID, true)
			}()
			close(start)
			wg.Wait()

			if errA != nil || errB != nil {
				t.Fatalf("iter %d: concurrent force delete failed: errA=%v errB=%v", i, errA, errB)
			}
			gotBot, err := store.Bot(ctx, bot.ID)
			if err != nil {
				t.Fatal(err)
			}
			if b := gotBot.DecodeMCPBindings(); len(b) != 0 {
				t.Fatalf("iter %d: bot retained stale bindings after concurrent force deletes: %+v", i, b)
			}
			gotAuto, err := store.Automation(ctx, auto.ID)
			if err != nil {
				t.Fatal(err)
			}
			if b := gotAuto.DecodeMCPBindings(); len(b) != 0 {
				t.Fatalf("iter %d: automation retained stale bindings after concurrent force deletes: %+v", i, b)
			}
		}

		for i := range 8 {
			srvA := seedMCPServer(t, store, fmt.Sprintf("clr-a-%d", i), "Clear A", "https://clra.example.com/mcp", nil)
			srvB := seedMCPServer(t, store, fmt.Sprintf("clr-b-%d", i), "Clear B", "https://clrb.example.com/mcp", nil)
			bothBindings := []model.MCPBinding{
				{ServerID: srvA.ID, AllTools: true},
				{ServerID: srvB.ID, AllTools: true},
			}
			bot := seedBot(t, store, fmt.Sprintf("clr-bot-%d", i), "Clear Bot")
			if _, err := store.UpdateBot(ctx, bot.ID, map[string]any{"mcp_bindings": bothBindings}); err != nil {
				t.Fatalf("UpdateBot(both): %v", err)
			}
			auto := model.Automation{
				ID:             base.NewTaskID(),
				Subject:        "local_admin",
				Name:           fmt.Sprintf("clr-auto-%d", i),
				Trigger:        "manual",
				Events:         sqltype.StringList{},
				SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
				MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
				Senders:        encodeTestJSON(t, model.SenderSelection{}),
				Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
				MCPBindings:    encodeTestJSON(t, bothBindings),
				Enabled:        true,
				CreatedAt:      now,
				UpdatedAt:      now,
			}
			if err := store.CreateAutomation(ctx, &auto); err != nil {
				t.Fatalf("CreateAutomation(both): %v", err)
			}

			var wg sync.WaitGroup
			start := make(chan struct{})
			var delErr, botClrErr, autoClrErr error
			wg.Add(3)
			go func() {
				defer wg.Done()
				<-start
				_, _, delErr = store.DeleteMCPServer(ctx, srvA.ID, true)
			}()
			go func() {
				defer wg.Done()
				<-start
				_, botClrErr = store.UpdateBot(ctx, bot.ID, map[string]any{"mcp_bindings": []model.MCPBinding{}})
			}()
			go func() {
				defer wg.Done()
				<-start
				autoClrErr = store.UpdateAutomation(ctx, auto.ID, map[string]any{"mcp_bindings": []model.MCPBinding{}})
			}()
			close(start)
			wg.Wait()

			if delErr != nil || botClrErr != nil || autoClrErr != nil {
				t.Fatalf("iter %d: concurrent force delete + clear failed: del=%v botClr=%v autoClr=%v", i, delErr, botClrErr, autoClrErr)
			}
			gotBot, err := store.Bot(ctx, bot.ID)
			if err != nil {
				t.Fatal(err)
			}
			if b := gotBot.DecodeMCPBindings(); len(b) != 0 {
				t.Fatalf("iter %d: bot resurrected binding after concurrent clear + force delete: %+v", i, b)
			}
			gotAuto, err := store.Automation(ctx, auto.ID)
			if err != nil {
				t.Fatal(err)
			}
			if b := gotAuto.DecodeMCPBindings(); len(b) != 0 {
				t.Fatalf("iter %d: automation resurrected binding after concurrent clear + force delete: %+v", i, b)
			}
		}

		if h.Backend() == database.PostgreSQL {
			for _, tc := range []struct {
				name            string
				committedUpdate func(srvA base.MCPServerID) []model.MCPBinding
			}{
				{
					name: "strip_b",
					committedUpdate: func(srvA base.MCPServerID) []model.MCPBinding {
						return []model.MCPBinding{{ServerID: srvA, AllTools: true}}
					},
				},
				{
					name: "clear_all",
					committedUpdate: func(_ base.MCPServerID) []model.MCPBinding {
						return []model.MCPBinding{}
					},
				},
			} {
				t.Run("pg_deterministic_"+tc.name, func(t *testing.T) {
					srvA := seedMCPServer(t, store, "pgdet-a-"+tc.name, "PG Det A", "https://pgdeta.example.com/mcp", nil)
					srvB := seedMCPServer(t, store, "pgdet-b-"+tc.name, "PG Det B", "https://pgdetb.example.com/mcp", nil)
					bot := seedBot(t, store, "pgdet-bot-"+tc.name, "PG Det Bot")
					if _, err := store.UpdateBot(ctx, bot.ID, map[string]any{
						"mcp_bindings": []model.MCPBinding{
							{ServerID: srvA.ID, AllTools: true},
							{ServerID: srvB.ID, AllTools: true},
						},
					}); err != nil {
						t.Fatalf("UpdateBot: %v", err)
					}

					tx := h.Write().WithContext(ctx).Begin()
					if tx.Error != nil {
						t.Fatal(tx.Error)
					}
					committed := false
					defer func() {
						if !committed {
							_ = tx.Rollback().Error
						}
					}()

					// Hold FOR UPDATE on the Bot row before launching DeleteMCPServer(A, force=true).
					var locked model.Bot
					if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", bot.ID).First(&locked).Error; err != nil {
						t.Fatalf("lock bot: %v", err)
					}

					done := make(chan error, 1)
					go func() {
						_, _, err := store.DeleteMCPServer(ctx, srvA.ID, true)
						done <- err
					}()

					waitForPGBotRowLockWait(ctx, h)

					nextBindings := encodeTestJSON(t, tc.committedUpdate(srvA.ID))
					if err := tx.Model(&model.Bot{}).Where("id = ?", bot.ID).Update("mcp_bindings", nextBindings).Error; err != nil {
						t.Fatalf("tx update bot: %v", err)
					}
					if err := tx.Commit().Error; err != nil {
						t.Fatalf("tx commit: %v", err)
					}
					committed = true

					if err := <-done; err != nil {
						t.Fatalf("DeleteMCPServer(A, force=true): %v", err)
					}

					gotBot, err := store.Bot(ctx, bot.ID)
					if err != nil {
						t.Fatal(err)
					}
					if b := gotBot.DecodeMCPBindings(); len(b) != 0 {
						t.Fatalf("%s: bot retained stale bindings after deterministic PG race: %+v", tc.name, b)
					}
				})
			}
		}
	})
}

func TestMCPServerUpdateToolModePatch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		srv := seedMCPServer(t, store, "patch-kb", "Patch KB", "https://patch.example.invalid/mcp", nil)
		initial := map[string]string{
			"tool_a": model.MCPServerModeDisabled,
			"tool_b": model.MCPServerModeDisabled,
		}
		if _, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{ToolModes: &initial}); err != nil {
			t.Fatalf("initial ToolModes update: %v", err)
		}

		bothErr := map[string]string{"tool_c": model.MCPServerModeDisabled}
		if _, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{ToolModes: &bothErr, ToolModePatch: &bothErr}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("setting both ToolModes and ToolModePatch = %v, want ErrInvalidArgument", err)
		}

		patchAdd := map[string]string{"tool_c": model.MCPServerModeDisabled}
		afterAdd, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{ToolModePatch: &patchAdd})
		if err != nil {
			t.Fatalf("ToolModePatch add: %v", err)
		}
		got := afterAdd.ToolModes()
		if len(got) != 3 || got["tool_a"] != model.MCPServerModeDisabled || got["tool_b"] != model.MCPServerModeDisabled || got["tool_c"] != model.MCPServerModeDisabled {
			t.Fatalf("ToolModePatch add lost existing overrides: %#v", got)
		}

		patchInherit := map[string]string{"tool_a": model.MCPToolModeInherit, "tool_b": model.MCPServerModeEnabled}
		afterInherit, err := store.UpdateMCPServer(ctx, srv.ID, model.MCPServerChanges{ToolModePatch: &patchInherit})
		if err != nil {
			t.Fatalf("ToolModePatch inherit: %v", err)
		}
		got = afterInherit.ToolModes()
		if _, exists := got["tool_a"]; exists {
			t.Fatalf("ToolModePatch inherit did not delete tool_a: %#v", got)
		}
		if len(got) != 2 || got["tool_b"] != model.MCPServerModeEnabled || got["tool_c"] != model.MCPServerModeDisabled {
			t.Fatalf("unexpected ToolModes after inherit patch: %#v", got)
		}
	})
}
