package storage

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

const secret = "private-secret-value-0000"

func s3Item(id, bucket string) baseconf.StorageItem {
	return baseconf.StorageItem{ID: id, Type: "s3", Config: map[string]any{"bucket_name": bucket, "region": "us-east-1", "endpoint": "https://s3.example.test", "access_key": "AKIDEXAMPLE", "secret_key": secret}}
}

func localItem(id, path string) baseconf.StorageItem {
	return baseconf.StorageItem{ID: id, Type: "local", Config: map[string]any{"base_path": path}}
}

// start simulates process startup and returns a new service and startup logs.
func start(t *testing.T, store *db.Store, home string, cfg baseconf.StorageConfig) (*Service, string, error) {
	t.Helper()
	var logs bytes.Buffer
	ctx := zerolog.New(&logs).WithContext(context.Background())
	s := New(store)
	err := s.Initialize(ctx, cfg, filepath.Join(home, "files"))
	return s, logs.String(), err
}

func mustStorage(t *testing.T, store *db.Store, id string) model.Storage {
	t.Helper()
	row, err := store.Storage(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// TestEnvInjection verifies startup insertion, skipping equal Hash values, overwriting changes, type conflicts, and environment removal.
func TestEnvInjection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		home := t.TempDir()
		ctx := t.Context()
		cfg := baseconf.StorageConfig{Items: []baseconf.StorageItem{s3Item("media", "bucket-a"), localItem("disk", filepath.Join(home, "disk"))}}
		s, _, err := start(t, store, home, cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"media", "disk", LocalID} {
			if row := mustStorage(t, store, id); row.Source != model.StorageSourceEnv || row.ConfigHash == "" {
				t.Fatalf("%s not injected as env: %+v", id, row)
			}
		}
		if s.Objects().ActiveID() != LocalID {
			t.Fatalf("no default must use local, got %s", s.Objects().ActiveID())
		}

		before := mustStorage(t, store, "media")
		_, logs, err := start(t, store, home, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if after := mustStorage(t, store, "media"); !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("unchanged item rewritten: %s", logs)
		}

		fileID := base.NewFileID()
		if err := store.CreateFileWithStorage(ctx,
			&model.File{ID: fileID, Name: "a.txt", Size: 7, PrimaryStorageID: "media"},
			&model.FileStorage{FileID: fileID, StorageID: "media", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		cfg.Items[0] = s3Item("media", "bucket-b")
		cfg.Items[0].Config["secret_key"] = secret + "-rotated"
		_, _, err = start(t, store, home, cfg)
		if err != nil {
			t.Fatal(err)
		}
		row := mustStorage(t, store, "media")
		config, err := row.Config.Decode[map[string]any]()
		if err != nil || config["bucket_name"] != "bucket-b" || row.ConfigHash == before.ConfigHash {
			t.Fatalf("changed item not overwritten: %v %v", config, err)
		}

		cfg.Items[0] = localItem("media", filepath.Join(home, "media"))
		if _, _, err = start(t, store, home, cfg); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("type change with files accepted: %v", err)
		}
		if mustStorage(t, store, "media").Type != "s3" {
			t.Fatal("refused type change was persisted")
		}

		cfg.Items = []baseconf.StorageItem{s3Item("media", "bucket-b")}
		cfg.Items[0].Config["secret_key"] = secret + "-rotated"
		_, _, err = start(t, store, home, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if row := mustStorage(t, store, "disk"); row.Source != model.StorageSourceWeb {
			t.Fatalf("removed env item not handed to console: %+v", row)
		}
	})
}

// TestEnvDefault verifies that MORNING_STORAGE_DEFAULT overrides the UI choice only when different from the previous injected value.
func TestEnvDefault(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		home := t.TempDir()
		ctx := t.Context()
		items := []baseconf.StorageItem{localItem("a", filepath.Join(home, "a")), localItem("b", filepath.Join(home, "b"))}
		s, _, err := start(t, store, home, baseconf.StorageConfig{Default: "a", Items: items})
		if err != nil {
			t.Fatal(err)
		}
		if s.Objects().ActiveID() != "a" {
			t.Fatalf("env default not applied: %s", s.Objects().ActiveID())
		}
		local := LocalID
		if _, err := s.UpdateSettings(ctx, &local); err != nil {
			t.Fatal(err)
		}
		s, _, err = start(t, store, home, baseconf.StorageConfig{Default: "a", Items: items})
		if err != nil {
			t.Fatal(err)
		}
		if s.Objects().ActiveID() != LocalID {
			t.Fatalf("unchanged env default overrode console choice: %s", s.Objects().ActiveID())
		}
		s, _, err = start(t, store, home, baseconf.StorageConfig{Default: "b", Items: items})
		if err != nil {
			t.Fatal(err)
		}
		if s.Objects().ActiveID() != "b" {
			t.Fatalf("changed env default not applied: %s", s.Objects().ActiveID())
		}
		if _, _, err := start(t, store, home, baseconf.StorageConfig{Default: "missing", Items: items}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("unknown default accepted: %v", err)
		}
	})
}

// TestConsoleStorage verifies masking, credential preservation, read-only and deletion guards for UI-managed storage, and immediate write-target switching.
func TestConsoleStorage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		home := t.TempDir()
		ctx := t.Context()
		s, _, err := start(t, store, home, baseconf.StorageConfig{Items: []baseconf.StorageItem{s3Item("envs3", "bucket")}})
		if err != nil {
			t.Fatal(err)
		}
		item := s3Item("web", "bucket")
		unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer unavailable.Close()
		item.Config["endpoint"] = unavailable.URL
		info, err := s.Create(ctx, "web", model.StorageInput{Type: item.Type, Name: "Web", Config: item.Config})
		if err != nil {
			t.Fatal(err)
		}
		if info.Config["secret_key"] != "priv*****************0000" {
			t.Fatalf("secret not masked: %v", info.Config["secret_key"])
		}
		if s.Objects().GetBackend("web") == nil {
			t.Fatal("created storage not loaded without restart")
		}
		update := maps.Clone(info.Config)
		update["bucket_name"] = "bucket-2"
		if _, err := s.Update(ctx, "web", model.StorageInput{Type: "s3", Name: "Web", Config: update}); err != nil {
			t.Fatal(err)
		}
		config, err := mustStorage(t, store, "web").Config.Decode[map[string]any]()
		if err != nil {
			t.Fatal(err)
		}
		if config["secret_key"] != secret || config["bucket_name"] != "bucket-2" {
			t.Fatalf("masked secret not preserved: %v", config)
		}
		update["endpoint"] = "https://other.example.test"
		if _, err := s.Update(ctx, "web", model.StorageInput{Type: "s3", Config: update}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("endpoint change kept credentials: %v", err)
		}
		if _, err := s.Update(ctx, "envs3", model.StorageInput{Type: "s3", Config: item.Config}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("env storage writable: %v", err)
		}
		if err := s.Delete(ctx, "envs3"); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("env storage deletable: %v", err)
		}
		if err := s.Delete(ctx, LocalID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("env local deletable: %v", err)
		}
		if err := store.CreateFile(ctx, &model.File{ID: base.NewFileID(), Name: "a", PrimaryStorageID: "web"}); err != nil {
			t.Fatal(err)
		}
		fileID := base.NewFileID()
		if err := store.CreateFileWithStorage(ctx,
			&model.File{ID: fileID, Name: "a", PrimaryStorageID: "web"},
			&model.FileStorage{FileID: fileID, StorageID: "web", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, "web"); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("referenced storage deletable: %v", err)
		}
		if _, err := s.Update(ctx, "web", model.StorageInput{Type: "local", Config: map[string]any{"base_path": filepath.Join(home, "x")}}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("type change with files accepted: %v", err)
		}

		web := "web"
		if _, err := s.UpdateSettings(ctx, &web); !errors.Is(err, errors.ErrConflict) || s.Objects().ActiveID() != LocalID {
			t.Fatalf("failed probe switched active: %v", err)
		}
		if v, err := s.Settings(ctx); err != nil || v.ActiveStorageID != LocalID {
			t.Fatalf("auto under local: %+v, %v", v, err)
		}
		disk := localItem("disk", filepath.Join(home, "disk"))
		if _, err := s.Create(ctx, "disk", model.StorageInput{Type: "local", Config: disk.Config}); err != nil {
			t.Fatal(err)
		}
		id := "disk"
		v, err := s.UpdateSettings(ctx, &id)
		if err != nil || v.ActiveStorageID != "disk" || s.Objects().ActiveID() != "disk" {
			t.Fatalf("switch active: %+v %v", v, err)
		}
		if err := s.Delete(ctx, "disk"); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("active storage deletable: %v", err)
		}

	})
}

func TestEnvStorageDiagnosticsDoNotExposeSecrets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		home := t.TempDir()
		cfg := baseconf.StorageConfig{Items: []baseconf.StorageItem{s3Item("media", "bucket")}}
		_, imported, err := start(t, store, home, cfg)
		if err != nil {
			t.Fatal(err)
		}
		fileID := base.NewFileID()
		if err := store.CreateFileWithStorage(t.Context(),
			&model.File{ID: fileID, Name: "sample.txt", PrimaryStorageID: "media"},
			&model.FileStorage{FileID: fileID, StorageID: "media", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		rotated := secret + "-rotated"
		cfg.Items[0].Config["secret_key"] = rotated
		cfg.Items[0].Config["bucket_name"] = "replacement-bucket"
		_, updated, err := start(t, store, home, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(updated) == "" {
			t.Fatal("rotation produced no diagnostic")
		}
		for phase, output := range map[string]string{"import": imported, "rotation": updated} {
			if strings.Contains(output, secret) || strings.Contains(output, rotated) {
				t.Errorf("%s diagnostic exposed a raw secret", phase)
			}
		}
	})
}
