package setting

import (
	"context"
	stderrors "errors"
	"maps"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestSettingsPersistenceAndLatestReads verifies observable persistence, current reads, and deletion.
func TestSettingsPersistenceAndLatestReads(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		s := New(store)
		if _, err := s.Get(ctx, "missing"); !stderrors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing setting: %v", err)
		}
		if err := s.Set(ctx, "site", "first", "original"); err != nil {
			t.Fatal(err)
		}
		if value, err := s.Get(ctx, "site"); err != nil || value != "first" {
			t.Fatalf("first read = %q, %v", value, err)
		}
		if err := store.SetSetting(ctx, "site", "second", ""); err != nil {
			t.Fatal(err)
		}
		if value, err := s.Get(ctx, "site"); err != nil || value != "second" {
			t.Fatalf("latest read = %q, %v", value, err)
		}
		if err := handle.Write().WithContext(ctx).Model(&model.Setting{}).Where("key = ?", "site").Update("is_disabled", true).Error; err != nil {
			t.Fatal(err)
		}
		before, err := store.Setting(ctx, "site")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Set(ctx, "site", "", ""); err != nil {
			t.Fatal(err)
		}
		row, err := store.Setting(ctx, "site")
		if err != nil {
			t.Fatal(err)
		}
		if row.Value != "" || row.Description != "original" || !row.IsDisabled || row.UpdatedAt.IsZero() || row.UpdatedAt.Before(before.UpdatedAt) {
			t.Fatalf("updated row = %+v", row)
		}
		if value, err := s.Get(ctx, "site"); err != nil || value != "" {
			t.Fatalf("disabled empty setting = %q, %v", value, err)
		}
		if err := s.Set(ctx, "site", "third", "replaced"); err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		row, err = store.Setting(ctx, "site")
		if err != nil || row.Description != "replaced" || !row.IsDisabled {
			t.Fatalf("row after repeated migration = %+v, %v", row, err)
		}
		if value, err := New(store).Get(ctx, "site"); err != nil || value != "third" {
			t.Fatalf("new service read = %q, %v", value, err)
		}
		values, err := s.List(ctx)
		if err != nil || !reflect.DeepEqual(values, map[string]string{"site": "third"}) {
			t.Fatalf("list = %v, %v", values, err)
		}
		if err := s.Delete(ctx, "site"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, "site"); !stderrors.Is(err, errors.ErrNotFound) {
			t.Fatalf("deleted read: %v", err)
		}
		if err := s.Delete(ctx, "site"); err != nil {
			t.Fatalf("delete missing: %v", err)
		}
		values, err = s.List(ctx)
		if err != nil || values == nil || len(values) != 0 {
			t.Fatalf("empty list = %v, %v", values, err)
		}
		if err := s.Set(ctx, "site", "recreated", ""); err != nil {
			t.Fatal(err)
		}
		row, err = store.Setting(ctx, "site")
		if err != nil || row.Value != "recreated" || row.Description != "" || row.IsDisabled {
			t.Fatalf("recreated row = %+v, %v", row, err)
		}
	})
}

// TestTypedSettings verifies default rules for missing, malformed, and valid zero values.
func TestTypedSettings(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := New(store)
		for _, tc := range []struct {
			name     string
			value    string
			i        int
			intError bool
			b        bool
		}{
			{name: "missing", i: 9, b: true},
			{name: "invalid", value: "bad", i: 9, intError: true, b: true},
			{name: "empty", i: 9, intError: true, b: true},
			{name: "zero", value: "0", i: 0, b: false},
			{name: "negative", value: "-12", i: -12, b: true},
			{name: "false", value: "false", i: 9, intError: true, b: false},
			{name: "fraction", value: "1.25", i: 9, intError: true, b: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				if tc.name != "missing" {
					if err := s.Set(ctx, tc.name, tc.value, ""); err != nil {
						t.Fatal(err)
					}
				}
				if value, err := s.GetInt(ctx, tc.name, 9); (err != nil) != tc.intError || value != tc.i {
					t.Errorf("GetInt = %v, %v; want %v, error=%t", value, err, tc.i, tc.intError)
				}
				if value, err := s.GetBool(ctx, tc.name, true); err != nil || value != tc.b {
					t.Errorf("GetBool = %v, %v; want %v", value, err, tc.b)
				}
			})
		}
	})
}

// TestSettingErrors verifies database error propagation and preservation of existing values after failed writes.
func TestSettingErrors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := New(store)
		ctx := t.Context()
		if err := s.Set(ctx, "saved", "original", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, "saved"); err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.Get(canceled, "saved"); !stderrors.Is(err, context.Canceled) {
			t.Fatalf("Get error = %v", err)
		}
		if value, err := s.GetInt(canceled, "saved", 9); value != 9 || !stderrors.Is(err, context.Canceled) {
			t.Fatalf("GetInt = %v, %v", value, err)
		}
		if value, err := s.GetBool(canceled, "saved", true); !value || !stderrors.Is(err, context.Canceled) {
			t.Fatalf("GetBool = %v, %v", value, err)
		}
		if err := s.Set(canceled, "saved", "changed", ""); !stderrors.Is(err, context.Canceled) {
			t.Fatalf("Set error = %v", err)
		}
		if err := s.Delete(canceled, "saved"); !stderrors.Is(err, context.Canceled) {
			t.Fatalf("Delete error = %v", err)
		}
		if values, err := s.List(canceled); values != nil || !stderrors.Is(err, context.Canceled) {
			t.Fatalf("List = %v, %v", values, err)
		}
		if value, err := New(store).Get(ctx, "saved"); err != nil || value != "original" {
			t.Fatalf("persisted value after failed writes = %q, %v", value, err)
		}
	})
}

// TestSetManyAtomicAndRollback verifies single-transaction persistence, metadata preservation, and rollback on partial write failure.
func TestSetManyAtomicAndRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		s := New(store)

		if err := s.SetMany(ctx, nil); err != nil {
			t.Fatalf("nil SetMany: %v", err)
		}
		if err := s.SetMany(ctx, map[string]string{}); err != nil {
			t.Fatalf("empty SetMany: %v", err)
		}

		if err := s.Set(ctx, "alpha", "v1", "keep-desc"); err != nil {
			t.Fatal(err)
		}
		if err := handle.Write().WithContext(ctx).Model(&model.Setting{}).Where("key = ?", "alpha").Update("is_disabled", true).Error; err != nil {
			t.Fatal(err)
		}

		if err := s.SetMany(ctx, map[string]string{"alpha": "v2", "beta": "b1"}); err != nil {
			t.Fatalf("SetMany: %v", err)
		}
		row, err := store.Setting(ctx, "alpha")
		if err != nil {
			t.Fatal(err)
		}
		if row.Value != "v2" || row.Description != "keep-desc" || !row.IsDisabled {
			t.Fatalf("alpha after SetMany = %+v", row)
		}
		if got, err := store.SettingValues(ctx, []string{"alpha", "beta"}); err != nil || !maps.Equal(got, map[string]string{"alpha": "v2", "beta": "b1"}) {
			t.Fatalf("committed settings = %v, %v", got, err)
		}

		injected := errors.ErrInternal.New("second key failed")
		calls, fail := 0, true
		if err := handle.Write().Callback().Create().Before("gorm:create").Register("test:setmany-second-key", func(tx *gorm.DB) {
			if tx.Statement.Table == "settings" && fail {
				calls++
				if calls == 2 {
					tx.AddError(injected)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetMany(ctx, map[string]string{"alpha": "v3", "gamma": "g1"}); !stderrors.Is(err, injected) {
			t.Fatalf("2nd-key failure = %v, want %v (calls=%d)", err, injected, calls)
		}
		fail = false

		if got, err := store.SettingValues(ctx, []string{"alpha", "beta", "gamma"}); err != nil || !maps.Equal(got, map[string]string{"alpha": "v2", "beta": "b1"}) {
			t.Fatalf("failed SetMany leaked writes: %v, %v", got, err)
		}

		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.SetMany(canceled, map[string]string{"alpha": "v4", "beta": "b2"}); !stderrors.Is(err, context.Canceled) {
			t.Fatalf("canceled SetMany = %v", err)
		}
		if got, err := store.SettingValues(ctx, []string{"alpha", "beta"}); err != nil || !maps.Equal(got, map[string]string{"alpha": "v2", "beta": "b1"}) {
			t.Fatalf("canceled SetMany changed DB: %v, %v", got, err)
		}
	})
}
