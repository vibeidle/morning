package db_test

import (
	"maps"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSaveSettingsRollbackAfterWrite(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		before := map[string]string{"a": "old-a", "b": "old-b"}
		after := map[string]string{"a": "new-a", "b": "new-b"}
		if err := store.SaveSettings(ctx, before, false); err != nil {
			t.Fatal(err)
		}
		injected := errors.ErrInternal.New("second setting failed")
		calls, fail := 0, true
		if err := h.Write().Callback().Create().Before("gorm:create").Register("test:second-setting", func(tx *gorm.DB) {
			if tx.Statement.Table == "settings" {
				calls++
				if fail && calls == 2 {
					tx.AddError(injected)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveSettings(ctx, after, false); !errors.Is(err, injected) {
			t.Fatalf("second-key failure = %v, calls=%d", err, calls)
		}
		if got, err := store.SettingValues(ctx, []string{"a", "b"}); err != nil || !maps.Equal(got, before) {
			t.Fatalf("failed update changed settings: %v, %v", got, err)
		}
		fail = false
		if err := store.SaveSettings(ctx, after, false); err != nil {
			t.Fatal(err)
		}
		if got, err := store.SettingValues(ctx, []string{"a", "b"}); err != nil || !maps.Equal(got, after) {
			t.Fatalf("recovery did not commit both settings: %v, %v", got, err)
		}
	})
}

func TestMigrateCleansLegacySummaryLanguageAndSettingSearch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := store.SaveSettings(ctx, map[string]string{
			"summaryLanguage": "简体中文",
			"defaultModelID":  "gpt-6-astra",
		}, false); err != nil {
			t.Fatal(err)
		}
		fields, err := sqltype.EncodeJSON(map[string]string{"name": "Summary language", "value": "简体中文"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			return w.PutSearchObject(model.SearchObject{
				Key:       "setting:summaryLanguage",
				Kind:      "setting",
				Title:     "Summary language",
				Reference: "/api/v1/settings",
				Fields:    fields,
			})
		}); err != nil {
			t.Fatal(err)
		}

		for pass := range 2 {
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("Migrate pass %d: %v", pass+1, err)
			}
			if _, err := store.SettingValue(ctx, "summaryLanguage"); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("pass %d: legacy summaryLanguage still present: err=%v", pass+1, err)
			}
			if got, err := store.SettingValue(ctx, "defaultModelID"); err != nil || got != "gpt-6-astra" {
				t.Fatalf("pass %d: defaultModelID lost: got=%q err=%v", pass+1, got, err)
			}
			var objectCount int64
			if err := h.Read().WithContext(ctx).Model(&model.SearchObject{}).Where("kind = ?", "setting").Count(&objectCount).Error; err != nil {
				t.Fatal(err)
			}
			if objectCount != 0 {
				t.Fatalf("pass %d: stale setting search objects remain: %d", pass+1, objectCount)
			}
			var fragmentCount int64
			if err := h.Read().WithContext(ctx).Model(&model.SearchFragment{}).Where("object_key = ?", "setting:summaryLanguage").Count(&fragmentCount).Error; err != nil {
				t.Fatal(err)
			}
			if fragmentCount != 0 {
				t.Fatalf("pass %d: stale setting search fragments remain: %d", pass+1, fragmentCount)
			}
		}
	})
}
