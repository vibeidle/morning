package setting

import (
	"context"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestLateReadDoesNotRestoreOldSetting updates a setting after an old query reads but before it returns, verifying that later reads ignore stale results.
func TestLateReadDoesNotRestoreOldSetting(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		for _, query := range []string{"get", "list"} {
			for _, change := range []string{"set", "delete", "updateSystem"} {
				t.Run(query+"/"+change, func(t *testing.T) {
					s := New(store)
					const key = model.SettingJWTPrivateKey
					before, err := generateSetting(key)
					if err != nil {
						t.Fatal(err)
					}
					after, err := generateSetting(key)
					if err != nil {
						t.Fatal(err)
					}
					if err := s.Set(t.Context(), key, before, ""); err != nil {
						t.Fatal(err)
					}
					type oldRead struct{}
					const callback = "test:setting_changed_after_read"
					if err := handle.Read().Callback().Query().After("gorm:after_query").Register(callback, func(tx *gorm.DB) {
						if tx.Statement.Table != "settings" || tx.Statement.Context.Value(oldRead{}) != true {
							return
						}
						var err error
						switch change {
						case "set":
							err = s.Set(t.Context(), key, after, "")
						case "delete":
							err = s.Delete(t.Context(), key)
						case "updateSystem":
							err = s.UpdateSystem(t.Context(), map[string]string{key: after})
						}
						if err != nil {
							t.Fatal(err)
						}
					}); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := handle.Read().Callback().Query().Remove(callback); err != nil {
							t.Error(err)
						}
					})
					ctx := context.WithValue(t.Context(), oldRead{}, true)
					if query == "get" {
						if value, err := s.Get(ctx, key); err != nil || value != before {
							t.Fatalf("old read: %q, %v", value, err)
						}
					} else if values, err := s.List(ctx); err != nil || values[key] != before {
						t.Fatalf("old list: %v, %v", values, err)
					}
					value, err := s.Get(t.Context(), key)
					if change == "delete" {
						if !errors.Is(err, errors.ErrNotFound) {
							t.Fatalf("deleted value returned by subsequent read: %q, %v", value, err)
						}
					} else if err != nil || value != after {
						t.Fatalf("updated value replaced by stale read: %q, %v", value, err)
					}
				})
			}
		}
	})
}
