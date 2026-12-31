package morning

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/schema"
	"github.com/vibeidle/morning/internal/morning/service/library"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

func downgradeFreshDBToV6Fixture(t *testing.T, ctx context.Context, h *database.Handle) (nodeDocID, tableID, viewID, rowID, fieldID string) {
	t.Helper()
	wdb := h.Write().WithContext(ctx)
	isPG := h.Backend() == database.PostgreSQL

	store := db.New(h)
	adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})
	libSvc := library.New(store, nil)

	docRes, err := libSvc.WriteFile(adminCtx, model.LibraryFileWrite{
		Path:        "/Notes/LegacyDoc",
		Content:     "See @[Guide](workspace://Guides/Intro) and @[Also](workspace://Guides/Next).",
		IfNoneMatch: "*",
	})
	if err != nil || docRes.Status != "committed" || len(docRes.Items) != 1 {
		t.Fatalf("seed doc: %+v %v", docRes, err)
	}
	nodeDocID = string(docRes.Items[0].NodeID)

	ch, err := store.EnsureChannel(adminCtx, "test", "v6-upgrade-ch")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveContact(adminCtx, model.Contact{ChannelID: ch.ID, ID: "bob", Name: "Bob"}); err != nil {
		t.Fatal(err)
	}
	targetTblRes, err := libSvc.CreateTable(adminCtx, jsontext.Value(`{"path":"/Data/Target","fields":[{"name":"Title","kind":"text","primary":true}]}`), "")
	if err != nil || targetTblRes.Status != "committed" {
		t.Fatalf("create target table: %+v %v", targetTblRes, err)
	}
	targetTableID := targetTblRes.Items[0].NodeID
	targetTableArg, _ := json.Marshal(targetTableID)
	targetRowRes, err := libSvc.Insert(adminCtx, targetTableArg, jsontext.Value(`{"rows":[{"Title":"TargetRow"}]}`), "")
	if err != nil || targetRowRes.Status != "committed" {
		t.Fatalf("insert target row: %+v %v", targetRowRes, err)
	}
	targetRowID := targetRowRes.Items[0].RowID

	createSpec, _ := json.Marshal(map[string]any{
		"path": "/Data/Main",
		"fields": []map[string]any{
			{"name": "Title", "kind": "text", "primary": true},
			{"name": "Tags", "kind": "multiSelect", "config": map[string]any{"options": []map[string]any{{"name": "Alpha"}}}},
			{"name": "Owner", "kind": "identity"},
			{"name": "Ref", "kind": "relation", "config": map[string]any{"table": string(targetTableID)}},
		},
	})
	tblRes, err := libSvc.CreateTable(adminCtx, createSpec, "")
	if err != nil || tblRes.Status != "committed" {
		t.Fatalf("create main table: %+v %v", tblRes, err)
	}
	tableID = string(tblRes.Items[0].NodeID)
	viewID = string(tblRes.Items[0].DefaultViewID)
	tblArg, _ := json.Marshal(tblRes.Items[0].NodeID)
	tblMeta, err := libSvc.ReadTable(adminCtx, tblArg)
	if err != nil {
		t.Fatal(err)
	}
	fieldID = string(tblMeta.Fields[0].ID)
	bobURI := "morning://channels/" + string(ch.ID) + "/contacts/bob"
	insPayload, _ := json.Marshal(map[string]any{
		"rows": []map[string]any{{
			"Title": "PreservedRow",
			"Tags":  []string{"Alpha"},
			"Owner": bobURI,
			"Ref":   string(targetRowID),
		}},
	})
	rowRes, err := libSvc.Insert(adminCtx, tblArg, insPayload, "")
	if err != nil || rowRes.Status != "committed" {
		t.Fatalf("insert main row: %+v %v", rowRes, err)
	}
	rowID = string(rowRes.Items[0].RowID)

	now := sqltype.NormalizeTime(time.Now())
	receiptJSON, _ := sqltype.ParseJSON([]byte(`{"status":"committed"}`))
	if err := wdb.Create(&model.LibraryReceipt{
		Principal: auth.LocalAdmin,
		RequestID: "req_v6_preserved",
		Operation: "doc.write",
		Digest:    "abc123",
		ExpiresAt: sqltype.NormalizeTime(time.Now().Add(time.Hour)),
		Result:    receiptJSON,
		Bytes:     22,
	}).Error; err != nil {
		t.Fatalf("seed receipt: %v", err)
	}

	if err := store.CreateAPIKey(ctx, &model.APIKey{
		ID:          base.NewAPIKeyID(),
		Key:         "v6-key-true",
		Name:        "ReaderTrue",
		Status:      model.APIKeyStatusActive,
		LibraryRead: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAPIKey(ctx, &model.APIKey{
		ID:          base.NewAPIKeyID(),
		Key:         "v6-key-false",
		Name:        "ReaderFalse",
		Status:      model.APIKeyStatusActive,
		LibraryRead: false,
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.CreateBot(ctx, &model.Bot{
		ID:          base.NewBotID(),
		Slug:        "v6-bot",
		Name:        "V6 Bot",
		Description: "Uses @[Spec](workspace://Docs/Spec) for help",
		Soul:        "Always consult @[Runbook](workspace://Ops/Runbook).",
		SoulPath:    "/bots/v6-bot/SOUL",
		Enabled:     true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	actionJSON, _ := sqltype.ParseJSON([]byte(`{"kind":"agent","prompt":"Read @[Report](workspace://Reports/Weekly)"}`))
	tplSpecJSON, _ := sqltype.ParseJSON([]byte(`{"package":"demo","key":"k1","action":{"kind":"agent","prompt":"Check @[Memo](workspace://Memos/A)"}}`))
	emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
	if err := wdb.Create(&model.Automation{
		ID:               base.NewTaskID(),
		Subject:          auth.LocalAdmin,
		Name:             "V6 Auto",
		Trigger:          "manual",
		Events:           sqltype.StringList{},
		Action:           actionJSON,
		TemplateSpecJSON: tplSpecJSON,
		SessionRules:     emptyArr,
		MessageFilters:   emptyArr,
		Enabled:          true,
		CreatedAt:        now,
		UpdatedAt:        now,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := store.SetSetting(ctx, model.SettingPluginSettings, `{"defaultAutoUpdate":"auto","replacementOrder":{"library":["pkg-keep","pkg-dup"],"workspace":["pkg-dup","pkg-from-ws","$native"],"entities":["pkg-ent"]},"sidebarOrder":["pkg-keep:main"]}`, "Global plugin host preferences"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, "plugins", `{"replacementOrder":{"workspace":["pkg-only-ws"]}}`, "Legacy plugins key"); err != nil {
		t.Fatal(err)
	}

	libIndexes := []string{
		"ux_library_sibling",
		"ux_library_view_name",
		"ux_library_default",
		"idx_library_position",
		"idx_library_member_row",
		"idx_library_relation_field",
		"idx_library_relation_target",
		"idx_library_identity_ref_node",
		"idx_library_identity_ref_field",
		"idx_library_identity_ref_node_field",
		"idx_library_receipts_expiry",
		"idx_library_auto_indexes_table",
		"idx_library_auto_indexes_lru",
	}
	for _, idx := range libIndexes {
		if err := wdb.Exec("DROP INDEX IF EXISTS " + idx).Error; err != nil {
			t.Fatalf("drop %s: %v", idx, err)
		}
	}

	tablePairs := [][2]string{
		{"library_nodes", "workspace_nodes"},
		{"library_definitions", "workspace_definitions"},
		{"library_views", "workspace_views"},
		{"library_rows", "workspace_rows"},
		{"library_members", "workspace_members"},
		{"library_relations", "workspace_relations"},
		{"library_identity_refs", "workspace_identity_refs"},
		{"library_receipts", "workspace_receipts"},
		{"library_auto_indexes", "workspace_auto_indexes"},
	}
	for _, pair := range tablePairs {
		if err := wdb.Exec(fmt.Sprintf("ALTER TABLE %s RENAME TO %s", pair[0], pair[1])).Error; err != nil {
			t.Fatalf("rename %s -> %s: %v", pair[0], pair[1], err)
		}
		if isPG {
			if err := wdb.Exec(fmt.Sprintf("ALTER TABLE %s RENAME CONSTRAINT %s_pkey TO %s_pkey", pair[1], pair[0], pair[1])).Error; err != nil {
				t.Fatalf("rename pk %s -> %s: %v", pair[0], pair[1], err)
			}
		}
	}

	for _, stmt := range []string{
		`CREATE UNIQUE INDEX ux_workspace_sibling ON workspace_nodes(parent_id, name_digest)`,
		`CREATE UNIQUE INDEX ux_workspace_view_name ON workspace_views(table_id, name_digest)`,
		`CREATE UNIQUE INDEX ux_workspace_default ON workspace_views(table_id) WHERE is_default`,
		`CREATE INDEX idx_workspace_position ON workspace_rows(table_id, position, id)`,
		`CREATE INDEX idx_workspace_member_row ON workspace_members(row_id)`,
		`CREATE INDEX idx_workspace_relation_field ON workspace_relations(source_table_id, field_id)`,
		`CREATE INDEX idx_workspace_relation_target ON workspace_relations(node_id, row_id)`,
		`CREATE INDEX idx_workspace_identity_ref_node ON workspace_identity_refs(node_id, row_id)`,
		`CREATE INDEX idx_workspace_identity_ref_field ON workspace_identity_refs(field_id)`,
		`CREATE INDEX idx_workspace_identity_ref_node_field ON workspace_identity_refs(node_id, field_id)`,
		`CREATE INDEX idx_workspace_receipts_expiry ON workspace_receipts(expires_at)`,
		`CREATE INDEX idx_workspace_auto_indexes_table ON workspace_auto_indexes(table_id)`,
		`CREATE INDEX idx_workspace_auto_indexes_lru ON workspace_auto_indexes(last_used_at)`,
		`CREATE INDEX wsai_legacy_test_idx ON workspace_rows(table_id, id)`,
		`ALTER TABLE apikeys RENAME COLUMN library_read TO workspace_read`,
	} {
		if err := wdb.Exec(stmt).Error; err != nil {
			t.Fatalf("v6 fixture ddl %q: %v", stmt, err)
		}
	}

	if err := wdb.Exec(`INSERT INTO workspace_auto_indexes (name, table_id, field_id, priority, last_used_at, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"wsai_legacy_test_idx", tableID, fieldID, 1, now, now).Error; err != nil {
		t.Fatalf("seed wsai_ auto index row: %v", err)
	}

	if err := wdb.Exec(`DELETE FROM kv_store WHERE scope = 'internal:migration' AND key = 'v7_workspace_to_library_migrated'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := wdb.Exec(`UPDATE kv_store SET key = 'people_groups_workspace_refs_v1' WHERE scope = 'internal:migration' AND key = 'people_groups_library_refs_v1'`).Error; err != nil {
		t.Fatal(err)
	}

	if err := wdb.Exec(`DELETE FROM schema_meta`).Error; err != nil {
		t.Fatal(err)
	}
	if err := schema.Stamp(ctx, h, 6, "v0.0.6", schema.RegisteredHash(6, h.Backend())); err != nil {
		t.Fatalf("stamp v6: %v", err)
	}

	return nodeDocID, tableID, viewID, rowID, fieldID
}

func TestUpgradeV6ToV7DualDB(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: dual-DB v6 to v7 migration")
	}
	t.Parallel()

	databasetest.RunConfig(t, func(t *testing.T, config database.Config) {
		ctx := t.Context()
		h, err := database.Open(ctx, config, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })

		if _, err := migrateStores(ctx, h, h); err != nil {
			t.Fatal(err)
		}
		if err := schema.Stamp(ctx, h, schema.CurrentVersion, version.Current(), schema.CurrentHash(h.Backend())); err != nil {
			t.Fatal(err)
		}
		docID, tableID, _, rowID, fieldID := downgradeFreshDBToV6Fixture(t, ctx, h)

		migrated, err := migrateStores(ctx, h, h)
		if err != nil {
			t.Fatalf("v6 -> v7 migrateStores failed: %v", err)
		}
		store := migrated.business
		if err := schema.Stamp(ctx, h, schema.CurrentVersion, version.Current(), schema.CurrentHash(h.Backend())); err != nil {
			t.Fatalf("stamp v7: %v", err)
		}

		if h.Backend() == database.PostgreSQL {
			gotHash, err := postgresFingerprint(ctx, h)
			if err != nil {
				t.Fatal(err)
			}
			wantHash := schema.CurrentHash(database.PostgreSQL)
			if gotHash != wantHash {
				t.Fatalf("PG v6 -> v7 upgraded fingerprint %s != fresh v7 %s", gotHash, wantHash)
			}
		} else {
			mig := h.Read().Migrator()
			for _, oldTbl := range []string{
				"workspace_nodes", "workspace_definitions", "workspace_views", "workspace_rows",
				"workspace_members", "workspace_relations", "workspace_identity_refs", "workspace_receipts", "workspace_auto_indexes",
			} {
				if mig.HasTable(oldTbl) {
					t.Fatalf("legacy table %s still exists after v7 migration", oldTbl)
				}
			}
		}

		for _, tbl := range []string{
			"library_nodes", "library_definitions", "library_views", "library_rows",
			"library_members", "library_relations", "library_identity_refs", "library_receipts",
		} {
			var cnt int64
			if err := h.Read().WithContext(ctx).Table(tbl).Count(&cnt).Error; err != nil {
				t.Fatalf("count %s: %v", tbl, err)
			}
			if cnt == 0 {
				t.Fatalf("table %s lost seeded rows during v6 -> v7 migration", tbl)
			}
		}

		var wsaiCount int64
		if h.Backend() == database.PostgreSQL {
			if err := h.Read().WithContext(ctx).Raw(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname LIKE 'wsai_%'`).Scan(&wsaiCount).Error; err != nil {
				t.Fatal(err)
			}
		} else {
			if err := h.Read().WithContext(ctx).Raw(`SELECT COUNT(*) FROM sqlite_schema WHERE type = 'index' AND name LIKE 'wsai_%'`).Scan(&wsaiCount).Error; err != nil {
				t.Fatal(err)
			}
		}
		if wsaiCount != 0 {
			t.Fatalf("expected 0 physical wsai_* indexes after v7 migration, got %d", wsaiCount)
		}
		autoRows, err := store.ListLibraryAutoIndexes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(autoRows) != 0 {
			t.Fatalf("expected 0 legacy wsai_* rows in library_auto_indexes, got %+v", autoRows)
		}
		libIndexName := db.LibraryAutoIndexName(base.LibraryNodeID(tableID), base.LibraryFieldID(fieldID))
		if !strings.HasPrefix(libIndexName, "libai_") {
			t.Fatalf("LibraryAutoIndexName = %q, want libai_ prefix", libIndexName)
		}
		now := sqltype.NormalizeTime(time.Now())
		if err := store.UpsertLibraryAutoIndex(ctx, model.LibraryAutoIndex{
			Name:       libIndexName,
			TableID:    base.LibraryNodeID(tableID),
			FieldID:    base.LibraryFieldID(fieldID),
			Priority:   1,
			LastUsedAt: now,
			CreatedAt:  now,
		}); err != nil {
			t.Fatalf("upsert libai_ auto index: %v", err)
		}

		keys, _, err := store.APIKeys(ctx, model.Page{Limit: 50}, nil)
		if err != nil {
			t.Fatal(err)
		}
		seenTrue, seenFalse := false, false
		for _, k := range keys {
			switch k.Name {
			case "ReaderTrue":
				if !k.LibraryRead {
					t.Fatal("ReaderTrue lost library_read=true during migration")
				}
				seenTrue = true
			case "ReaderFalse":
				if k.LibraryRead {
					t.Fatal("ReaderFalse gained library_read=true unexpectedly")
				}
				seenFalse = true
			}
		}
		if !seenTrue || !seenFalse {
			t.Fatalf("missing seeded API keys after migration: seenTrue=%v seenFalse=%v", seenTrue, seenFalse)
		}

		var bot model.Bot
		if err := h.Read().WithContext(ctx).Where("slug = ?", "v6-bot").First(&bot).Error; err != nil {
			t.Fatal(err)
		}
		if bot.Description != "Uses @[Spec](library://Docs/Spec) for help" {
			t.Fatalf("bot.Description = %q", bot.Description)
		}
		if bot.Soul != "Always consult @[Runbook](library://Ops/Runbook)." {
			t.Fatalf("bot.Soul = %q", bot.Soul)
		}

		var auto model.Automation
		if err := h.Read().WithContext(ctx).Where("name = ?", "V6 Auto").First(&auto).Error; err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(auto.Action.Bytes()), "library://Reports/Weekly") || strings.Contains(string(auto.Action.Bytes()), "workspace://") {
			t.Fatalf("automation.Action not rewritten: %s", string(auto.Action.Bytes()))
		}
		if !strings.Contains(string(auto.TemplateSpecJSON.Bytes()), "library://Memos/A") || strings.Contains(string(auto.TemplateSpecJSON.Bytes()), "workspace://") {
			t.Fatalf("automation.TemplateSpecJSON not rewritten: %s", string(auto.TemplateSpecJSON.Bytes()))
		}

		var docNode model.LibraryNode
		if err := h.Read().WithContext(ctx).Where("id = ?", docID).First(&docNode).Error; err != nil {
			t.Fatal(err)
		}
		if docNode.Content != "See @[Guide](library://Guides/Intro) and @[Also](library://Guides/Next)." {
			t.Fatalf("docNode.Content = %q", docNode.Content)
		}

		psSetting, err := store.Setting(ctx, model.SettingPluginSettings)
		if err != nil {
			t.Fatal(err)
		}
		var ps model.PluginSettings
		if err := json.Unmarshal([]byte(psSetting.Value), &ps); err != nil {
			t.Fatal(err)
		}
		if _, hasWS := ps.ReplacementOrder["workspace"]; hasWS {
			t.Fatalf("plugin.settings still contains workspace key: %+v", ps.ReplacementOrder)
		}
		wantOrder := []string{"pkg-keep", "pkg-dup", "pkg-from-ws", "$native"}
		if !slices.Equal(ps.ReplacementOrder["library"], wantOrder) {
			t.Fatalf("plugin.settings replacementOrder[library] = %v, want %v", ps.ReplacementOrder["library"], wantOrder)
		}
		if !slices.Equal(ps.ReplacementOrder["entities"], []string{"pkg-ent"}) {
			t.Fatalf("plugin.settings replacementOrder[entities] = %v", ps.ReplacementOrder["entities"])
		}
		if ps.DefaultAutoUpdate != "auto" || !slices.Equal(ps.SidebarOrder, []string{"pkg-keep:main"}) {
			t.Fatalf("plugin.settings other fields corrupted: %+v", ps)
		}

		legacyPluginsSetting, err := store.Setting(ctx, "plugins")
		if err != nil {
			t.Fatal(err)
		}
		var legacyPS model.PluginSettings
		if err := json.Unmarshal([]byte(legacyPluginsSetting.Value), &legacyPS); err != nil {
			t.Fatal(err)
		}
		if _, hasWS := legacyPS.ReplacementOrder["workspace"]; hasWS || !slices.Equal(legacyPS.ReplacementOrder["library"], []string{"pkg-only-ws"}) {
			t.Fatalf("legacy plugins setting replacementOrder = %+v", legacyPS.ReplacementOrder)
		}

		if _, err := store.KVEntry(ctx, "internal:migration", "people_groups_workspace_refs_v1"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("legacy kv_store key people_groups_workspace_refs_v1 should be renamed, got err=%v", err)
		}
		if e, err := store.KVEntry(ctx, "internal:migration", "people_groups_library_refs_v1"); err != nil || e.Value != "1" {
			t.Fatalf("people_groups_library_refs_v1 = %+v err=%v", e, err)
		}
		if e, err := store.KVEntry(ctx, "internal:migration", "v7_workspace_to_library_migrated"); err != nil || e.Value != "1" {
			t.Fatalf("v7_workspace_to_library_migrated = %+v err=%v", e, err)
		}

		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})
		libSvc := library.New(store, nil)
		tblArg, _ := json.Marshal(tableID)
		page, err := libSvc.Rows(adminCtx, tblArg, jsontext.Value(`{"fields":["Title"]}`))
		if err != nil || len(page.Items) != 1 || string(page.Items[0].RowID) != rowID {
			t.Fatalf("preserved row unreadable via library service: %+v %v", page, err)
		}

		if err := h.Write().WithContext(ctx).Model(&model.Bot{}).Where("slug = ?", "v6-bot").Update("description", "literal workspace:// after v7").Error; err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("second Migrate() pass failed: %v", err)
		}
		var botAfter model.Bot
		if err := h.Read().WithContext(ctx).Where("slug = ?", "v6-bot").First(&botAfter).Error; err != nil {
			t.Fatal(err)
		}
		if botAfter.Description != "literal workspace:// after v7" {
			t.Fatalf("one-time v7 migration re-ran unexpectedly: %q", botAfter.Description)
		}

		var st schema.State
		if h.Backend() == database.PostgreSQL {
			sqlDB, err := h.Read().DB()
			if err != nil {
				t.Fatal(err)
			}
			conn, err := sqlDB.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			st, err = schema.InspectPostgres(ctx, conn)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			st, err = schema.InspectSQLite(ctx, schema.SQLiteTarget{Name: "morning.db", Path: config.SQLite.Path})
			if err != nil {
				t.Fatal(err)
			}
		}
		if st.Version != 7 {
			t.Fatalf("inspected version = %d, want 7", st.Version)
		}
		downgradeErr := schema.CheckDowngrade([]schema.State{st}, 6, "v0.0.6")
		if !errors.Is(downgradeErr, schema.ErrDatabaseTooNew) {
			t.Fatalf("v6 CheckDowngrade on v7 DB = %v, want schema.ErrDatabaseTooNew", downgradeErr)
		}
		if report := errors.Describe(downgradeErr); report.Code != "schema.database_too_new" {
			t.Fatalf("downgrade error code = %q, want schema.database_too_new", report.Code)
		}
	})
}

func TestV6DowngradeGuardOnFreshV7SQLiteHome(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application")
	}
	t.Parallel()
	home := t.TempDir()
	cfg, logs := newSchemaTestConfig(t, home)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("fresh v7 New(): %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := schema.InspectSQLite(t.Context(), schema.SQLiteTarget{
		Name: "morning.db",
		Path: filepath.Join(home, "db", "morning.db"),
	})
	if err != nil || st.Version != 7 {
		t.Fatalf("InspectSQLite = %+v err=%v, want version 7", st, err)
	}
	if err := schema.CheckDowngrade([]schema.State{st}, 6, "v0.0.6"); !errors.Is(err, schema.ErrDatabaseTooNew) {
		t.Fatalf("CheckDowngrade(v6 on v7) = %v, want schema.ErrDatabaseTooNew", err)
	}
}
