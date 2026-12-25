package db_test

import (
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChatSessionModelConfigColumnsAndPartialUpdate(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

		if err := h.Write().WithContext(ctx).Exec(
			`INSERT INTO chat_sessions (id, provider_id, frozen_context, indexing_state, name, contact_id, group_id, last_message_time, content) VALUES (?, ?, '', '', ?, '', '', ?, '')`,
			"legacy-1", "prov-a", "Legacy", at,
		).Error; err != nil {
			t.Fatalf("insert legacy row: %v", err)
		}

		legacy, err := s.ChatSession(ctx, "legacy-1")
		if err != nil {
			t.Fatalf("read legacy row: %v", err)
		}
		if legacy.ModelID != "" || legacy.Reasoning != "" || legacy.FastMode {
			t.Fatalf("legacy defaults = (modelID:%q reasoning:%q fastMode:%v), want ('', '', false)", legacy.ModelID, legacy.Reasoning, legacy.FastMode)
		}

		if err := s.UpdateChatSession(ctx, "legacy-1", model.ChatSessionUpdate{
			ModelID:   new("openai/gpt-6-sol"),
			Reasoning: new("xhigh"),
			FastMode:  new(true),
		}); err != nil {
			t.Fatalf("UpdateChatSession(model/reasoning/fast): %v", err)
		}
		got, err := s.ChatSession(ctx, "legacy-1")
		if err != nil {
			t.Fatalf("ChatSession after update: %v", err)
		}
		if got.Name != "Legacy" || got.ProviderID != "prov-a" || !got.LastMessageTime.Equal(at) {
			t.Fatalf("unrelated columns mutated: %+v", got)
		}
		if got.ModelID != "openai/gpt-6-sol" || got.Reasoning != "xhigh" || !got.FastMode {
			t.Fatalf("updated columns = (modelID:%q reasoning:%q fastMode:%v), want (openai/gpt-6-sol, xhigh, true)", got.ModelID, got.Reasoning, got.FastMode)
		}

		if err := s.UpdateChatSession(ctx, "legacy-1", model.ChatSessionUpdate{
			Reasoning: new(""),
			FastMode:  new(false),
		}); err != nil {
			t.Fatalf("UpdateChatSession(reset reasoning & fastMode=false): %v", err)
		}
		got2, err := s.ChatSession(ctx, "legacy-1")
		if err != nil {
			t.Fatalf("ChatSession after second update: %v", err)
		}
		if got2.ModelID != "openai/gpt-6-sol" || got2.Name != "Legacy" || got2.Reasoning != "" || got2.FastMode {
			t.Fatalf("second partial update = %+v, want modelID preserved, reasoning='', fastMode=false", got2)
		}

		if err := s.UpdateChatSession(ctx, "missing-session", model.ChatSessionUpdate{FastMode: new(true)}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("UpdateChatSession(missing) err = %v, want ErrNotFound", err)
		}
	})
}

type legacyPreMigrateChatSession struct {
	ID              string       `gorm:"column:id;type:text;primaryKey;not null"`
	ProviderID      string       `gorm:"column:provider_id;type:text;not null;default:''"`
	FrozenContext   string       `gorm:"column:frozen_context;type:text;not null;default:''"`
	IndexingState   string       `gorm:"column:indexing_state;type:text;not null;default:''"`
	Name            string       `gorm:"column:name;type:text"`
	ContactID       string       `gorm:"column:contact_id;type:text"`
	GroupID         string       `gorm:"column:group_id;type:text"`
	LastMessageTime time.Time    `gorm:"column:last_message_time;type:time"`
	Content         string       `gorm:"column:content;type:text"`
	Payload         sqltype.JSON `gorm:"column:payload;type:json"`
}

func (legacyPreMigrateChatSession) TableName() string { return "chat_sessions" }

func TestChatSessionPreMigrationLegacyRowsPreserveDefaultsAndIdempotency(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		ctx := t.Context()
		h, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatalf("database.Open: %v", err)
		}
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})

		if err := h.Write().WithContext(ctx).Migrator().CreateTable(&legacyPreMigrateChatSession{}); err != nil {
			t.Fatalf("create pre-migration chat_sessions table: %v", err)
		}
		for _, col := range []string{"model_id", "reasoning", "fast_mode"} {
			if h.Read().Migrator().HasColumn("chat_sessions", col) {
				t.Fatalf("pre-migration table unexpectedly has column %s", col)
			}
		}

		at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
		if err := h.Write().WithContext(ctx).Create(&legacyPreMigrateChatSession{
			ID:              "legacy-pre-migrate",
			ProviderID:      "prov-legacy",
			Name:            "Old Session",
			LastMessageTime: at,
		}).Error; err != nil {
			t.Fatalf("insert pre-migration row: %v", err)
		}

		store := db.New(h)
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("first Store.Migrate: %v", err)
		}
		for _, col := range []string{"model_id", "reasoning", "fast_mode"} {
			if !h.Read().Migrator().HasColumn("chat_sessions", col) {
				t.Fatalf("migrated table missing column %s", col)
			}
		}

		got, err := store.ChatSession(ctx, "legacy-pre-migrate")
		if err != nil {
			t.Fatalf("read migrated legacy row: %v", err)
		}
		if got.Name != "Old Session" || got.ProviderID != "prov-legacy" || !got.LastMessageTime.Equal(at) {
			t.Fatalf("migrated legacy row lost existing columns: %+v", got)
		}
		if got.ModelID != "" || got.Reasoning != "" || got.FastMode {
			t.Fatalf("migrated legacy defaults = (modelID:%q reasoning:%q fastMode:%v), want ('', '', false)", got.ModelID, got.Reasoning, got.FastMode)
		}

		if err := store.UpdateChatSession(ctx, "legacy-pre-migrate", model.ChatSessionUpdate{
			ModelID:   new("o3"),
			Reasoning: new("high"),
			FastMode:  new(true),
		}); err != nil {
			t.Fatalf("UpdateChatSession after migrate: %v", err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("second Store.Migrate: %v", err)
		}

		after, err := store.ChatSession(ctx, "legacy-pre-migrate")
		if err != nil {
			t.Fatalf("read row after second migrate: %v", err)
		}
		if after.Name != "Old Session" || after.ProviderID != "prov-legacy" || after.ModelID != "o3" || after.Reasoning != "high" || !after.FastMode {
			t.Fatalf("row after second migrate = %+v, want Name='Old Session' ProviderID='prov-legacy' ModelID='o3' Reasoning='high' FastMode=true", after)
		}
	})
}
