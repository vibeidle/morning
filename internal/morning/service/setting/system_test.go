package setting

import (
	"context"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestSystemSettingsLifecycle verifies initialization on both databases, partial updates, rejection before writes, and restart reuse; it does not test rollback after writes.
func TestSystemSettingsLifecycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s := New(store)
		initial, err := s.Initialize(ctx, model.SystemSettings{})
		if err != nil {
			t.Fatal(err)
		}
		if initial.JWTPrivateKey == "" || s.RestartRequired(initial) {
			t.Fatal("invalid generated defaults")
		}
		if _, err := auth.ParsePrivateKey(initial.JWTPrivateKey); err != nil {
			t.Fatal(err)
		}
		for _, values := range []map[string]string{
			{model.SettingJWTPrivateKey: "invalid"},
			{"channelSessionSecret": "dev"}, {"unknown": "value"},
		} {
			if err := s.UpdateSystem(ctx, values); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("invalid update: %v", err)
			}
			got, err := s.System(ctx)
			if err != nil || got != initial {
				t.Fatal("invalid multi-field update partially persisted", err)
			}
		}

		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.ResetSystem(canceled, model.SettingJWTPrivateKey); !errors.Is(err, context.Canceled) {
			t.Fatalf("reset hid database failure: %v", err)
		}
		for _, key := range []string{model.SettingJWTPrivateKey} {
			if err := s.ResetSystem(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
		pending, err := s.System(ctx)
		if err != nil || !s.RestartRequired(pending) || pending.JWTPrivateKey == initial.JWTPrivateKey {
			t.Fatal("signing key reset not pending restart", err)
		}
		restarted := New(store)
		loaded, err := restarted.Initialize(ctx, initial)
		if err != nil || loaded != pending || restarted.RestartRequired(loaded) {
			t.Fatal("restart overwrote persisted settings", err)
		}
		if err := s.Delete(ctx, model.SettingJWTPrivateKey); err != nil {
			t.Fatal(err)
		}
		if _, err := s.System(ctx); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("missing setting confused with empty setting: %v", err)
		}
	})
}
