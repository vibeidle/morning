package http

import (
	json "encoding/json/v2"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	storageservice "github.com/vibeidle/morning/internal/morning/service/storage"
	"github.com/vibeidle/morning/pkg/database"
)

// TestStorageAdminContract verifies response redaction, read-only environment injection, and deletion guards.
func TestStorageAdminContract(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		const secret = "env-secret-value-must-not-leak"
		ctx := zerolog.Nop().WithContext(t.Context())
		storages := storageservice.New(store)
		env := baseconf.StorageItem{ID: "envs3", Type: "s3", Config: map[string]any{"bucket_name": "b", "region": "us-east-1", "endpoint": "https://s3.example.test", "access_key": "AKIDEXAMPLE", "secret_key": secret}}
		if err := storages.Initialize(ctx, baseconf.StorageConfig{Items: []baseconf.StorageItem{env}}, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		s := &Service{storages: storages}
		router := gin.New()
		group := router.Group("/api/v1")
		s.initStorageRouter(group)
		call := func(method, path, body string, want int) string {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
			}
			return w.Body.String()
		}

		list := call("GET", "/api/v1/storages", "", 200)
		if strings.Contains(list, secret) {
			t.Fatal("list leaks credentials")
		}
		var resp struct {
			Data StoragesResp `json:"data"`
		}
		if err := json.Unmarshal([]byte(list), &resp); err != nil {
			t.Fatal(err)
		}
		found := map[string]StorageResp{}
		for _, v := range resp.Data.Items {
			found[v.ID] = v
		}
		envResp, local := found["envs3"], found["local"]
		if envResp.Source != model.StorageSourceEnv || local.Source != model.StorageSourceEnv || !local.Active {
			t.Fatalf("unexpected sources or active: %+v %+v", envResp, local)
		}
		if !strings.Contains(string(envResp.Config), "env-**********************leak") {
			t.Fatalf("secret not masked: %s", envResp.Config)
		}
		if detail := call("GET", "/api/v1/storages/envs3", "", 200); strings.Contains(detail, secret) {
			t.Fatal("detail leaks credentials")
		}

		call("PUT", "/api/v1/storages/envs3", `{"type":"s3","config":{"bucket_name":"x","region":"us-east-1"}}`, 409)
		call("DELETE", "/api/v1/storages/envs3", "", 409)

		dir := t.TempDir()
		call("POST", "/api/v1/storages", `{"id":"disk","type":"local","config":{"base_path":`+strconv.Quote(dir)+`}}`, 200)
		call("POST", "/api/v1/storages", `{"id":"disk","type":"local","config":{"base_path":`+strconv.Quote(dir)+`}}`, 409)
		call("POST", "/api/v1/storages", `{"id":"bad","type":"local","config":{"base_path":`+strconv.Quote(dir)+`,"unknown":1}}`, 400)
		f := &model.File{ID: base.NewFileID(), Name: "a.txt", PrimaryStorageID: "disk", Size: 3}
		if err := store.CreateFile(ctx, f); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateFileStorage(ctx, &model.FileStorage{FileID: f.ID, StorageID: "disk", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		call("DELETE", "/api/v1/storages/disk", "", 409)
		call("PUT", "/api/v1/storages/disk", `{"type":"s3","config":{"bucket_name":"x","region":"us-east-1"}}`, 409)
		if err := store.DeleteFile(ctx, f.ID); err != nil {
			t.Fatal(err)
		}
		call("PUT", "/api/v1/storage-settings", `{"activeStorageID":"disk"}`, 200)
		call("DELETE", "/api/v1/storages/disk", "", 409)
		call("PUT", "/api/v1/storage-settings", `{"activeStorageID":"local"}`, 200)
		call("DELETE", "/api/v1/storages/disk", "", 200)
		call("GET", "/api/v1/storages/disk", "", 404)
		call("PUT", "/api/v1/storage-settings", `{"channelStorage":"bogus"}`, 400)
		call("PUT", "/api/v1/storage-settings", `{"channelStorage":null}`, 400)
	})
}
