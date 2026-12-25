package db_test

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestModelProviderClearingDefaultAtomicRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		compatJSON, err := sqltype.EncodeJSON(llm.Compat{})
		if err != nil {
			t.Fatal(err)
		}
		headersJSON, err := sqltype.EncodeJSON([]llm.Header{})
		if err != nil {
			t.Fatal(err)
		}
		modelsJSON, err := sqltype.EncodeJSON([]llm.ModelConfig{{ID: "pie/auto/gpt-6.3-astra"}})
		if err != nil {
			t.Fatal(err)
		}
		row := model.ModelProvider{
			ID:        "relay",
			Name:      "Relay",
			Preset:    "custom-completions",
			Protocol:  llm.ProtocolCompletions,
			BaseURL:   "https://relay.example.test/v1",
			Weight:    1,
			Compat:    compatJSON,
			Headers:   headersJSON,
			Models:    modelsJSON,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateModelProvider(ctx, &row); err != nil {
			t.Fatalf("CreateModelProvider: %v", err)
		}
		if err := store.SetSetting(ctx, "defaultModelID", "pie/auto/gpt-6.3-astra", "Default logical model for new executions"); err != nil {
			t.Fatalf("SetSetting: %v", err)
		}

		missing := row
		missing.ID = "missing"
		if err := store.UpdateModelProviderClearingDefault(ctx, &missing); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("UpdateModelProviderClearingDefault(missing) = %v, want ErrNotFound", err)
		}
		if err := store.DeleteModelProviderClearingDefault(ctx, "missing"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("DeleteModelProviderClearingDefault(missing) = %v, want ErrNotFound", err)
		}
		if got, err := store.SettingValue(ctx, "defaultModelID"); err != nil || got != "pie/auto/gpt-6.3-astra" {
			t.Fatalf("defaultModelID modified on missing provider: (%q, %v)", got, err)
		}

		injected := errors.ErrInternal.New("settings write failed")
		failSettings := true
		if err := h.Write().Callback().Create().Before("gorm:create").Register("test:provider-clear-default", func(tx *gorm.DB) {
			if failSettings && tx.Statement.Table == "settings" {
				tx.AddError(injected)
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}

		disabledRow := row
		disabledRow.Disabled = true
		if err := store.UpdateModelProviderClearingDefault(ctx, &disabledRow); !errors.Is(err, injected) {
			t.Fatalf("UpdateModelProviderClearingDefault rollback err = %v, want injected", err)
		}
		if gotRow, err := store.ModelProvider(ctx, "relay"); err != nil || gotRow.Disabled {
			t.Fatalf("provider mutated on rollback: disabled=%v err=%v", gotRow.Disabled, err)
		}
		if got, err := store.SettingValue(ctx, "defaultModelID"); err != nil || got != "pie/auto/gpt-6.3-astra" {
			t.Fatalf("defaultModelID mutated on update rollback: (%q, %v)", got, err)
		}

		if err := store.DeleteModelProviderClearingDefault(ctx, "relay"); !errors.Is(err, injected) {
			t.Fatalf("DeleteModelProviderClearingDefault rollback err = %v, want injected", err)
		}
		if _, err := store.ModelProvider(ctx, "relay"); err != nil {
			t.Fatalf("provider deleted on rollback: err=%v", err)
		}
		if got, err := store.SettingValue(ctx, "defaultModelID"); err != nil || got != "pie/auto/gpt-6.3-astra" {
			t.Fatalf("defaultModelID mutated on delete rollback: (%q, %v)", got, err)
		}

		failSettings = false
		if err := store.UpdateModelProviderClearingDefault(ctx, &disabledRow); err != nil {
			t.Fatalf("UpdateModelProviderClearingDefault commit: %v", err)
		}
		if gotRow, err := store.ModelProvider(ctx, "relay"); err != nil || !gotRow.Disabled {
			t.Fatalf("provider not updated on commit: disabled=%v err=%v", gotRow.Disabled, err)
		}
		if got, err := store.SettingValue(ctx, "defaultModelID"); err != nil || got != "" {
			t.Fatalf("defaultModelID not cleared on update commit: (%q, %v)", got, err)
		}

		if err := store.SetSetting(ctx, "defaultModelID", "pie/auto/gpt-6.3-astra", ""); err != nil {
			t.Fatalf("restore defaultModelID: %v", err)
		}
		if err := store.DeleteModelProviderClearingDefault(ctx, "relay"); err != nil {
			t.Fatalf("DeleteModelProviderClearingDefault commit: %v", err)
		}
		if _, err := store.ModelProvider(ctx, "relay"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("provider still exists after delete commit: err=%v", err)
		}
		if got, err := store.SettingValue(ctx, "defaultModelID"); err != nil || got != "" {
			t.Fatalf("defaultModelID not cleared on delete commit: (%q, %v)", got, err)
		}
	})
}
