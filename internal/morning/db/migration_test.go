package db_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/entity"
	libraryservice "github.com/vibeidle/morning/internal/morning/service/library"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestEmptyMigrationBuildsCurrentSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, config database.Config) {
		handle, err := database.Open(t.Context(), config, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := handle.Close(); err != nil {
				t.Error(err)
			}
		})
		if handle.Read().Migrator().HasTable("file_storages") {
			t.Fatal("RunConfig must begin empty, not from a migrated template")
		}
		store := db.New(handle)
		var priorColumns, priorIndexes []string
		for pass := range 2 {
			if err := store.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"event_log", "event_state", "event_gaps", "event_executions", "webhook_calls", "webhook_drops"} {
				if !handle.Read().Migrator().HasTable(table) {
					t.Fatalf("missing event/webhook table %s", table)
				}
			}
			for _, removed := range []string{"event_positions", "event_consumers", "webhookcalls"} {
				if handle.Read().Migrator().HasTable(removed) {
					t.Fatalf("legacy table %s should not exist on clean schema", removed)
				}
			}
			for table, columns := range map[string][]string{
				"automations":               {"principal_id", "action", "permission_mode", "suspended"},
				"bots":                      {"id", "slug", "name", "description", "avatar", "enabled", "stop_epoch", "model", "soul_path", "owner_plugin", "owner_key", "soul", "suspended"},
				"event_log":                 {"event_id", "type", "session_id", "message_id", "data", "depth", "time"},
				"event_state":               {"id", "tail_seq", "floor_seq", "consumer_seq"},
				"event_executions":          {"event_id", "coalesced_to_seq", "type", "session_id", "input"},
				"webhooks":                  {"name", "scope", "events", "status", "metadata"},
				"webhook_calls":             {"id", "attempt_no", "webhook_id", "event_id", "event_type", "duration_ms", "status"},
				"webhook_drops":             {"id", "webhook_id", "started_at", "ended_at", "dropped", "acknowledged_at"},
				"automation_session_states": {"automation_id", "channel_id", "session_id", "skipped_count", "last_processed_at", "last_processed_msg_id"},
				"outbox":                    {"principal_id"},
				"files":                     {"role", "instance_id", "channel_id", "url_digest", "cache_path", "cache_size", "cache_used_at"},
				"identities":                {"identity_uri", "channel_id", "kind", "source_id", "last_name", "inv_activity_score", "ref_count", "note", "created_at", "updated_at"},
				"identity_labels":           {"identity_uri", "label", "source", "created_at"},
				"library_identity_refs":     {"identity_uri", "node_id", "field_id", "row_id"},
				"mornings":                  {"id", "local", "name", "created_at", "updated_at"},
				"channels":                  {"morning_id", "name", "alias", "display_name"},
				"chat_sessions":             {"provider_id", "frozen_context"},
				"plugin_packages":           {"origin", "approved_by", "auto_update_policy", "visibility_override", "forked_from_json", "approved_capabilities_json", "accepted_mounts_json", "pinned_pages_json", "secret_keys_json"},
				"notification_states":       {"dedup_key", "fault_domain", "kind", "source_id", "source_name", "title", "summary", "link", "occurrence_count", "suppressed_count", "first_triggered_at", "last_occurred_at", "last_notified_at", "acknowledged_at", "updated_at"},
				"notification_deliveries":   {"id", "dedup_key", "category", "kind", "fault_domain", "source_name", "alert_event_type", "item_count", "channel_kind", "status", "outbox_id", "title", "summary", "link", "error", "created_at"},
			} {
				for _, column := range columns {
					if !handle.Read().Migrator().HasColumn(table, column) {
						t.Fatalf("%s lacks %s", table, column)
					}
				}
			}
			if _, err := store.EnsureMorning(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, legacy := range []string{"entities", "entity_sources", "workspace_entity_refs", "workspace_row_tombstones", "workspace_row_channels"} {
				if handle.Read().Migrator().HasTable(legacy) {
					t.Fatalf("legacy table %s should not exist in fresh schema", legacy)
				}
			}
			for _, removedCol := range []string{"working_directory_id", "working_directory_path"} {
				if handle.Read().Migrator().HasColumn("chat_sessions", removedCol) {
					t.Fatalf("removed column chat_sessions.%s should not exist in fresh schema", removedCol)
				}
			}
			for _, index := range []string{"idx_channels_name", "idx_channels_alias"} {
				if !handle.Read().Migrator().HasIndex(&model.Channel{}, index) {
					t.Fatalf("missing Channel index %s", index)
				}
			}
			if handle.Read().Migrator().HasIndex(&model.Channel{}, "idx_channels_identity") {
				t.Fatal("over-unique idx_channels_identity should be dropped in Wave 1A schema")
			}
			for _, tbl := range []string{"peer_channel_offers", "channel_enablements", "channel_ownership_claims", "channel_tombstones"} {
				if !handle.Read().Migrator().HasTable(tbl) {
					t.Fatalf("missing Wave 1A table %s", tbl)
				}
			}
			if !handle.Read().Migrator().HasIndex(&model.IdentityLabel{}, "idx_identity_labels_label_uri") {
				t.Fatal("missing identity_labels index idx_identity_labels_label_uri")
			}
			if !handle.Read().Migrator().HasTable("file_storages") {
				t.Fatal("real Migrate did not create file_storages")
			}
			migrator := handle.Read().Migrator()
			columns, err := migrator.ColumnTypes("library_rows")
			if err != nil {
				t.Fatal(err)
			}
			var columnNames []string
			for _, column := range columns {
				columnNames = append(columnNames, column.Name())
			}
			var indexNames []string
			if handle.Backend() == database.PostgreSQL {
				if err := handle.Read().Raw(`SELECT indexname FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'library_rows'`).Scan(&indexNames).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				indexes, err := migrator.GetIndexes("library_rows")
				if err != nil {
					t.Fatal(err)
				}
				for _, index := range indexes {
					indexNames = append(indexNames, index.Name())
				}
			}
			slices.Sort(indexNames)
			t.Logf("initialization %d: library_rows columns=%v indexes=%v", pass+1, columnNames, indexNames)
			if !slices.Contains(columnNames, "id") || slices.Contains(columnNames, "key") || slices.Contains(columnNames, "knowledge_key") || slices.Contains(columnNames, "provenance") || !slices.Contains(indexNames, "idx_library_position") || slices.Contains(indexNames, "ux_library_row_key") || slices.Contains(indexNames, "idx_library_rows_knowledge_key") {
				t.Fatalf("unexpected row schema: columns=%v indexes=%v", columnNames, indexNames)
			}
			if pass == 1 && (!slices.Equal(priorColumns, columnNames) || !slices.Equal(priorIndexes, indexNames)) {
				t.Fatalf("second initialization changed row schema: columns %v -> %v, indexes %v -> %v", priorColumns, columnNames, priorIndexes, indexNames)
			}
			priorColumns, priorIndexes = columnNames, indexNames
		}
	})
}

// TestMigrateCurrentSchemaAndData reopens a populated database and reads the records through fresh services.
func TestMigrateCurrentSchemaAndData(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, config database.Config) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		open := func() *database.Handle {
			t.Helper()
			handle, err := database.Open(ctx, config, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			})
			return handle
		}
		handle := open()
		store := db.New(handle)
		runs := workflowdb.New(handle)
		migrate := func() {
			t.Helper()
			if err := store.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if err := runs.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
		}
		migrate()
		channel, err := store.EnsureChannel(ctx, "test", "schema-current")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: channel.ID, ID: "alice", Name: "Alice"}); err != nil {
			t.Fatal(err)
		}
		personURI := uri.FormatIdentityURI(string(channel.ID), model.IdentityKindContact, "alice")
		person, err := entity.New(store).UpdateNote(ctx, personURI, "kept note")
		if err != nil {
			t.Fatal(err)
		}
		encode := func(v any) sqltype.JSON {
			t.Helper()
			raw, err := sqltype.EncodeJSON(v)
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
		automation := model.Automation{ID: base.NewTaskID(), Subject: auth.LocalAdmin, Name: "Kept automation", Trigger: "manual", Action: encode(model.AutomationAction{Kind: "tool", Tool: "fixture.run", Input: jsontext.Value(`{}`)}), SessionRules: encode([]model.SessionRules{}), MessageFilters: encode([]model.MessageFilter{})}
		if err := store.CreateAutomation(ctx, &automation); err != nil {
			t.Fatal(err)
		}
		admitted := model.EventLog{Type: "rpa.failed", ChannelID: channel.ID, Data: encode(map[string]any{"step": 3}), Time: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
		if err := store.AppendEvent(ctx, &admitted); err != nil {
			t.Fatal(err)
		}
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "fixture", Version: "1.0.0", Tools: map[string]model.PluginTool{"run": {Script: "run.js"}}}, Files: map[string][]byte{"run.js": []byte(`export default () => ({ok:true})`)}}
		installed := model.PluginPackage{Name: "fixture", Epoch: "current", Enabled: true, Manifest: encode(bundle.Manifest), Digest: "fixture-digest", CreatedAt: time.Now(), UpdatedAt: time.Now()}
		if err := store.LibraryWrite(ctx, func(w *db.LibraryTx) error { return w.SavePlugin(installed, bundle) }); err != nil {
			t.Fatal(err)
		}
		library := libraryservice.New(store, nil)
		defined, err := library.CreateTable(ctx, jsontext.Value(`{"path":"/user","fields":[{"name":"note","kind":"text"}]}`), uuid.NewV7().String())
		if err != nil || defined.Status != "committed" || len(defined.Items) != 1 {
			t.Fatalf("define: %+v %v", defined, err)
		}
		target, err := json.Marshal(defined.Items[0].NodeID)
		if err != nil {
			t.Fatal(err)
		}
		written, err := library.Insert(ctx, target, jsontext.Value(`{"rows":[{"note":"kept user material"}]}`), uuid.NewV7().String())
		if err != nil || written.Status != "committed" || len(written.Items) != 1 {
			t.Fatalf("write: %+v %v", written, err)
		}
		before, err := library.ReadTable(ctx, target)
		if err != nil || len(before.Fields) != 1 || before.Fields[0].Name != "note" {
			t.Fatalf("definition: %+v %v", before, err)
		}
		run := workflowmodel.Run{ID: base.NewRunID(), AutomationID: string(automation.ID), OriginKind: "api", Status: "running", Config: encode(model.RunConfig{Subject: auth.LocalAdmin}), StartedAt: time.Now()}
		if err := runs.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		if err := runs.FinishRun(ctx, run.ID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := handle.Close(); err != nil {
			t.Fatal(err)
		}
		handle = open()
		if handle.Read().Migrator().HasIndex(&model.Channel{}, "idx_channels_identity") {
			t.Fatal("reopened database should not retain dropped idx_channels_identity")
		}
		store, runs = db.New(handle), workflowdb.New(handle)
		library = libraryservice.New(store, nil)
		for range 2 {
			migrate()
			same, err := entity.New(store).Get(ctx, personURI)
			if err != nil || same.IdentityURI != person.IdentityURI || same.Note != "kept note" {
				t.Fatalf("sender identity changed: %+v %v", same, err)
			}
			saved, err := store.Automation(ctx, automation.ID)
			if err != nil || saved.Name != automation.Name || saved.Subject != auth.LocalAdmin || !bytes.Equal(saved.Action.Bytes(), automation.Action.Bytes()) {
				t.Fatalf("automation changed: %+v %v", saved, err)
			}
			pkg, err := store.PluginPackage(ctx, installed.Name)
			if err != nil || !pkg.Enabled || pkg.Epoch != installed.Epoch || !bytes.Equal(pkg.Manifest.Bytes(), installed.Manifest.Bytes()) {
				t.Fatalf("installation changed: %+v %v", pkg, err)
			}
			after, err := library.ReadTable(ctx, target)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("definition changed: %+v %v", after, err)
			}
			rows, err := library.Rows(ctx, target, jsontext.Value(`{"fields":["note"]}`))
			if err != nil || len(rows.Items) != 1 || rows.Items[0].RowID != written.Items[0].RowID || string(rows.Items[0].Values[string(before.Fields[0].ID)]) != `"kept user material"` {
				t.Fatalf("user rows changed: %+v %v", rows, err)
			}
			kept, err := runs.Run(ctx, run.ID)
			if err != nil || kept.AutomationID != run.AutomationID || kept.Status != "succeeded" {
				t.Fatalf("Run changed: %+v %v", kept, err)
			}
			events, err := store.ListEventAdmissions(ctx, channel.ID, model.Page{})
			if err != nil || len(events) != 1 || events[0].Sequence != admitted.Sequence || events[0].Type != "rpa.failed" || events[0].SessionID != "" || string(events[0].Data.Bytes()) != `{"step":3}` || !events[0].Time.Equal(admitted.Time) {
				t.Fatalf("committed event changed: %+v %v", events, err)
			}
		}
	})
}

func TestMigratePreservesMessages(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	for _, backup := range []bool{false, true} {
		name := "business"
		if backup {
			name = "backup"
		}
		t.Run(name, func(t *testing.T) {
			databasetest.RunConfig(t, func(t *testing.T, config database.Config) {
				ctx := t.Context()
				h, err := database.Open(ctx, config, zerolog.Nop())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := h.Close(); err != nil {
						t.Error(err)
					}
				})
				migrate := db.New(h).Migrate
				if backup {
					migrate = func(ctx context.Context) error { return db.InitBackup(ctx, h) }
				}
				if err := migrate(ctx); err != nil {
					t.Fatal(err)
				}
				row := model.Message{ID: "current", ChannelID: base.NewChannelID(), SessionID: "room", Content: "keep", Time: time.Now()}
				var stored any = &row
				if !backup {
					chat := model.ChatMessageContent(row)
					stored = &chat
				}
				if err := h.Write().Create(stored).Error; err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := migrate(ctx); err != nil {
						t.Fatal(err)
					}
					var saved model.Message
					var read any = &saved
					chat := model.ChatMessage{}
					if !backup {
						read = &chat
					}
					err := h.Read().Where("id = ?", row.ID).First(read).Error
					if !backup {
						saved = chat.Message()
					}
					if err != nil || saved.Content != "keep" || !saved.Subsessions.IsSQLNull() {
						t.Fatalf("message not preserved: %+v, %v", saved, err)
					}
				}
			})
		})
	}
}

func TestMigrateDropsLegacyTombstonesAndKnowledgeKey(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, config database.Config) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		handle, err := database.Open(ctx, config, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := handle.Close(); err != nil {
				t.Error(err)
			}
		})
		store := db.New(handle)
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		ws := libraryservice.New(store, nil)
		created, err := ws.CreateTable(ctx, jsontext.Value(`{"path":"/legacy","fields":[{"name":"title","kind":"text"}],"indexes":[{"name":"by_title","fields":["title"]}]}`), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("create table: %+v %v", created, err)
		}
		target, err := json.Marshal(created.Items[0].NodeID)
		if err != nil {
			t.Fatal(err)
		}
		inserted, err := ws.Insert(ctx, target, jsontext.Value(`{"rows":[{"title":"keep-me"}]}`), uuid.NewV7().String())
		if err != nil || inserted.Status != "committed" {
			t.Fatalf("insert row: %+v %v", inserted, err)
		}

		if err := handle.Write().WithContext(ctx).Exec(`CREATE TABLE workspace_row_tombstones (table_id TEXT NOT NULL, knowledge_key TEXT NOT NULL, evidence_uris_json TEXT NOT NULL, deleted_by TEXT NOT NULL, deleted_at TEXT NOT NULL, PRIMARY KEY (table_id, knowledge_key))`).Error; err != nil {
			t.Fatal(err)
		}
		if err := handle.Write().WithContext(ctx).Exec(`ALTER TABLE library_rows ADD COLUMN knowledge_key TEXT NOT NULL DEFAULT ''`).Error; err != nil {
			t.Fatal(err)
		}
		if err := handle.Write().WithContext(ctx).Exec(`CREATE UNIQUE INDEX idx_workspace_rows_knowledge_key ON library_rows(table_id, knowledge_key) WHERE knowledge_key <> ''`).Error; err != nil {
			t.Fatal(err)
		}

		for pass := range 2 {
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("migrate pass %d: %v", pass+1, err)
			}
			migrator := handle.Read().Migrator()
			if migrator.HasTable("workspace_row_tombstones") {
				t.Fatalf("pass %d: workspace_row_tombstones should be dropped", pass+1)
			}
			if migrator.HasColumn("library_rows", "knowledge_key") {
				t.Fatalf("pass %d: library_rows.knowledge_key should be dropped", pass+1)
			}
			if migrator.HasIndex("library_rows", "idx_workspace_rows_knowledge_key") {
				t.Fatalf("pass %d: idx_workspace_rows_knowledge_key should be dropped", pass+1)
			}
		}
		rows, err := ws.Rows(ctx, target, jsontext.Value(`{"fields":["title"]}`))
		if err != nil || len(rows.Items) != 1 || rows.Items[0].RowID != inserted.Items[0].RowID {
			t.Fatalf("existing row lost after dropping legacy column: %+v %v", rows, err)
		}
	})
}

func TestMigrateDropsProvenanceAndRowChannelsPreservesAuth(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, config database.Config) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})
		handle, err := database.Open(adminCtx, config, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := handle.Close(); err != nil {
				t.Error(err)
			}
		})
		store := db.New(handle)
		if err := store.Migrate(adminCtx); err != nil {
			t.Fatal(err)
		}
		chA, err := store.EnsureChannel(adminCtx, "test", "prov-ch-a")
		if err != nil {
			t.Fatal(err)
		}
		chB, err := store.EnsureChannel(adminCtx, "test", "prov-ch-b")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(adminCtx, model.Contact{ChannelID: chA.ID, ID: "alice", Name: "Alice"}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "alice")
		secretMsgURI := uri.FormatMessageURI(string(chB.ID), "secret-room", "msg-1")

		ws := libraryservice.New(store, nil)
		created, err := ws.CreateTable(adminCtx, jsontext.Value(`{"path":"/prov_legacy","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Person","kind":"identity"},{"name":"Evidence","kind":"message"}]}`), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("create table: %+v %v", created, err)
		}
		target, err := json.Marshal(created.Items[0].NodeID)
		if err != nil {
			t.Fatal(err)
		}
		insPayload, err := json.Marshal(map[string]any{
			"rows": []map[string]any{{
				"Title":    "TopSecretDeal",
				"Person":   aliceURI,
				"Evidence": secretMsgURI,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		inserted, err := ws.Insert(adminCtx, target, insPayload, uuid.NewV7().String())
		if err != nil || inserted.Status != "committed" {
			t.Fatalf("insert row: %+v %v", inserted, err)
		}
		rowID := inserted.Items[0].RowID

		migrator := handle.Write().WithContext(adminCtx).Migrator()
		if !migrator.HasTable("workspace_row_channels") {
			if err := handle.Write().WithContext(adminCtx).Exec(`CREATE TABLE workspace_row_channels (table_id TEXT NOT NULL, row_id TEXT NOT NULL, channel_id TEXT NOT NULL, PRIMARY KEY (table_id, row_id, channel_id))`).Error; err != nil {
				t.Fatal(err)
			}
		}
		if !migrator.HasColumn("library_rows", "provenance") {
			if err := handle.Write().WithContext(adminCtx).Exec(`ALTER TABLE library_rows ADD COLUMN provenance TEXT NOT NULL DEFAULT '{}'`).Error; err != nil {
				t.Fatal(err)
			}
		}

		for pass := range 2 {
			if err := store.Migrate(adminCtx); err != nil {
				t.Fatalf("migrate pass %d: %v", pass+1, err)
			}
			readMig := handle.Read().Migrator()
			if readMig.HasTable("workspace_row_channels") {
				t.Fatalf("pass %d: workspace_row_channels should be dropped", pass+1)
			}
			if readMig.HasColumn("library_rows", "provenance") {
				t.Fatalf("pass %d: library_rows.provenance should be dropped", pass+1)
			}
		}

		rows, err := ws.Rows(adminCtx, target, jsontext.Value(`{"fields":["Title"]}`))
		if err != nil || len(rows.Items) != 1 || rows.Items[0].RowID != rowID {
			t.Fatalf("row lost after dropping provenance/row_channels: %+v %v", rows, err)
		}

		adminRefs, err := ws.IdentityReferencesMany(adminCtx, []string{aliceURI}, model.Page{Limit: 10})
		if err != nil || len(adminRefs) != 1 || adminRefs[0].RowTitle != "TopSecretDeal" || len(adminRefs[0].PreviewFields) == 0 {
			t.Fatalf("admin IdentityReferencesMany unexpected: %+v %v", adminRefs, err)
		}

		scopedCtx := auth.WithPrincipal(t.Context(), &auth.Principal{
			Subject:            "key_a_only",
			Kind:               auth.APIKey,
			APIKeyID:           "key_a_only",
			LibraryRead:        true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chA.ID), ReadOnly: true}},
		})
		scopedRefs, err := ws.IdentityReferencesMany(scopedCtx, []string{aliceURI}, model.Page{Limit: 10})
		if err != nil || len(scopedRefs) != 1 {
			t.Fatalf("scoped IdentityReferencesMany unexpected: %+v %v", scopedRefs, err)
		}
		if scopedRefs[0].RowTitle != string(rowID) || len(scopedRefs[0].PreviewFields) != 0 || scopedRefs[0].SourceMessageURI != "" {
			t.Fatalf("non-admin must have unauthorized channel row redacted, got: %+v", scopedRefs[0])
		}
	})
}
