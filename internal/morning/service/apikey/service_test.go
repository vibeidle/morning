package apikey

import (
	"context"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestCredentialRevocation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		s := New(store)
		key, err := s.Create(t.Context(), &model.APIKey{Name: "client"})
		if err != nil {
			t.Fatal(err)
		}
		raw := key.Key
		stored, err := s.Get(t.Context(), key.ID)
		if err != nil || stored.Key != raw || len(raw) != 51 || raw[:3] != "sk-" || raw[23:31] != "SW1nTUNQ" {
			t.Fatalf("source key format/storage: %+v %v", stored, err)
		}
		if _, err := s.Verify(t.Context(), raw); err != nil {
			t.Fatal(err)
		}
		changes := s.Changes()
		key.Status = model.APIKeyStatusDisabled
		if _, err := s.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		select {
		case <-changes:
		default:
			t.Fatal("disabling a key did not notify subscribers")
		}
		if _, err := s.Verify(t.Context(), raw); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatal("disabled key accepted")
		}
		next := "custom-client-key"
		key, err = s.UpdateKey(t.Context(), key.ID, next)
		if err != nil || key.Status != model.APIKeyStatusDisabled || key.Key != next {
			t.Fatal("replacement enabled disabled key")
		}
		key.Status = model.APIKeyStatusActive
		if _, err := s.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Verify(t.Context(), raw); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatal("old key revived")
		}
		if _, err := s.Verify(t.Context(), next); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(t.Context(), key.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateKey(t.Context(), key.ID, "revived-key"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("deleted credential revived")
		}
		if err := handle.Close(); err != nil {
			t.Fatal(err)
		}
		if verified, err := s.Verify(t.Context(), next); verified != nil || err == nil || errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("closed database: credential returned=%t, error=%v", verified != nil, err)
		}
	})
}

func TestShutdownRetriesLastUsedAt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service := New(store)
		key, err := service.Create(t.Context(), &model.APIKey{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Verify(t.Context(), key.Key); err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		service.Start(t.Context())
		if err := service.Shutdown(canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("first shutdown: got %v, want canceled flush", err)
		}
		if err := service.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		stored, err := store.APIKey(t.Context(), key.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.LastUsedAt == nil || stored.LastUsedAt.IsZero() {
			t.Fatal("shutdown retry lost the last successful verification time")
		}
	})
}

func TestChannelScopePersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		s := New(store)
		channel, err := store.EnsureChannel(t.Context(), "scope", "stored")
		if err != nil {
			t.Fatal(err)
		}
		key, err := s.Create(t.Context(), &model.APIKey{ChannelPermissions: permissionJSON(t, false, string(channel.ID)), ChannelAccess: true, MorningAccess: true, WorkspaceRead: true})
		if err != nil {
			t.Fatal(err)
		}
		current, err := s.Verify(t.Context(), key.Key)
		if err != nil || string(current.ChannelPermissions.Bytes()) != string(permissionJSON(t, false, string(channel.ID)).Bytes()) || !current.ChannelAccess || !current.MorningAccess || !current.WorkspaceRead {
			t.Fatalf("scope did not persist: %+v %v", current, err)
		}
		key.ChannelPermissions = permissionJSON(t, false)
		key.ChannelAccess = false
		key.MorningAccess = false
		key.WorkspaceRead = false
		key.AllChannels = true
		if _, err := s.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		current, err = s.Verify(t.Context(), key.Key)
		if err != nil || string(current.ChannelPermissions.Bytes()) != "[]" || current.AllChannelsReadOnly || current.ChannelAccess || current.MorningAccess || current.WorkspaceRead || !current.AllChannels {
			t.Fatalf("false/empty grants not saved: %+v %v", current, err)
		}
		workspaceOnly, err := s.Create(t.Context(), &model.APIKey{Name: "workspace-only", WorkspaceRead: true})
		if err != nil || !workspaceOnly.WorkspaceRead || workspaceOnly.AllChannels || string(workspaceOnly.ChannelPermissions.Bytes()) != "[]" {
			t.Fatalf("workspace-only key without channel grants failed: %+v %v", workspaceOnly, err)
		}
		if _, err := s.Create(t.Context(), &model.APIKey{Admin: true, WorkspaceRead: true}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("admin key with WorkspaceRead accepted: %v", err)
		}
		if _, err := s.Create(t.Context(), &model.APIKey{AllChannels: true, ChannelPermissions: permissionJSON(t, false, string(channel.ID))}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("contradictory scope accepted: %v", err)
		}
		if _, err := s.Create(t.Context(), &model.APIKey{ChannelPermissions: permissionJSON(t, false, string(base.NewChannelID()))}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("nonexistent Channel accepted: %v", err)
		}
		for _, column := range []string{"channel_permissions", "all_channels", "all_channels_read_only", "channel_access", "morning_access", "workspace_read"} {
			if !handle.Read().Migrator().HasColumn(&model.APIKey{}, column) {
				t.Errorf("missing physical column %s", column)
			}
		}
		if _, created, err := s.Initialize(t.Context(), workspaceOnly.Key); err != nil || created {
			t.Fatalf("MORNING_ADMIN_KEY reclaim failed: created=%v err=%v", created, err)
		}
		reclaimed, err := s.Get(t.Context(), workspaceOnly.ID)
		if err != nil || !reclaimed.Admin || !reclaimed.ReadOnly || reclaimed.WorkspaceRead {
			t.Fatalf("MORNING_ADMIN_KEY reclaim did not clear WorkspaceRead: %+v %v", reclaimed, err)
		}
	})
}

func TestAPIKeyStatusValidation(t *testing.T) {
	t.Parallel()
	for _, valid := range []int{model.APIKeyStatusActive, model.APIKeyStatusDisabled} {
		if !model.IsValidAPIKeyStatus(valid) {
			t.Fatalf("IsValidAPIKeyStatus(%d) = false, want true", valid)
		}
	}
	for _, invalid := range []int{0, 3, 4, 5} {
		if model.IsValidAPIKeyStatus(invalid) {
			t.Fatalf("IsValidAPIKeyStatus(%d) = true, want false", invalid)
		}
	}
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := New(store)
		created, err := s.Create(t.Context(), &model.APIKey{Name: "default-active"})
		if err != nil || created.Status != model.APIKeyStatusActive {
			t.Fatalf("default Create = %+v, %v", created, err)
		}
		disabled, err := s.Create(t.Context(), &model.APIKey{Name: "start-disabled", Status: model.APIKeyStatusDisabled})
		if err != nil || disabled.Status != model.APIKeyStatusDisabled {
			t.Fatalf("disabled Create = %+v, %v", disabled, err)
		}
		for _, bad := range []int{4, 5} {
			if _, err := s.Create(t.Context(), &model.APIKey{Name: "bad", Status: bad}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("Create(status=%d) err = %v, want ErrInvalidArgument", bad, err)
			}
		}
		for _, bad := range []int{0, 4, 5} {
			created.Status = bad
			if _, err := s.Update(t.Context(), created); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("Update(status=%d) err = %v, want ErrInvalidArgument", bad, err)
			}
		}
	})
}

func TestAPIKeyLegacyStatusRejected(t *testing.T) {
	t.Parallel()
	if !(&model.APIKey{Status: model.APIKeyStatusActive}).IsActive() {
		t.Fatal("IsActive(1) = false, want true")
	}
	for _, st := range []int{0, model.APIKeyStatusDisabled, 3, 4, 5} {
		if (&model.APIKey{Status: st}).IsActive() {
			t.Fatalf("IsActive(%d) = true, want false", st)
		}
	}
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := New(store)
		key, err := s.Create(t.Context(), &model.APIKey{Name: "legacy-status"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Verify(t.Context(), key.Key); err != nil {
			t.Fatalf("initial active Verify failed: %v", err)
		}
		for _, st := range []int{0, model.APIKeyStatusDisabled, 4, 5} {
			if err := store.UpdateAPIKeyFields(t.Context(), key.ID, map[string]any{"status": st}); err != nil {
				t.Fatalf("UpdateAPIKeyFields(status=%d): %v", st, err)
			}
			stored, err := store.APIKey(t.Context(), key.ID)
			if err != nil {
				t.Fatalf("APIKey(status=%d): %v", st, err)
			}
			if stored.Status != st || stored.IsActive() {
				t.Fatalf("stored(status=%d): status=%d isActive=%t, want inactive", st, stored.Status, stored.IsActive())
			}
			if verified, err := s.Verify(t.Context(), key.Key); verified != nil || !errors.Is(err, errors.ErrUnauthenticated) {
				t.Fatalf("Verify(status=%d) = (%+v, %v), want (nil, ErrUnauthenticated)", st, verified, err)
			}
		}
		if err := store.UpdateAPIKeyFields(t.Context(), key.ID, map[string]any{"status": model.APIKeyStatusActive}); err != nil {
			t.Fatalf("restore active status: %v", err)
		}
		if _, err := s.Verify(t.Context(), key.Key); err != nil {
			t.Fatalf("Verify after restoring active status failed: %v", err)
		}
	})
}
