package file

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/base/storage"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestDeclaredContentIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := testFiles(t, store)
		f := &model.File{ID: base.NewFileID(), Name: "a.txt", Size: 3, ExpectedHash: fmt.Sprintf("%x", sha256.Sum256([]byte("abc")))}
		grant, err := s.PresignUploadIdempotent(t.Context(), f)
		if err != nil {
			t.Fatal(err)
		}
		conflict := *f
		conflict.ExpectedHash = fmt.Sprintf("%x", sha256.Sum256([]byte("xyz")))
		if _, err = s.PresignUploadIdempotent(t.Context(), &conflict); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("reused ID with different content", err)
		}
		token := strings.TrimPrefix(grant.Headers["Authorization"], "Bearer ")
		if _, err = s.UploadAuthorized(t.Context(), token, strings.NewReader("xyz")); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("accepted wrong bytes", err)
		}
		synctest.Test(t, func(t *testing.T) {
			if _, err = s.ConfirmUpload(t.Context(), f.ID); !errors.Is(err, errors.ErrNotFound) {
				t.Fatal("bad bytes reached storage", err)
			}
		})
		if _, err = s.UploadAuthorized(t.Context(), token, strings.NewReader("abc")); err != nil {
			t.Fatal(err)
		}
		got, err := s.ConfirmUpload(t.Context(), f.ID)
		if err != nil || got.Hash != f.ExpectedHash {
			t.Fatal(got, err)
		}
		again, err := s.PresignUploadIdempotent(t.Context(), f)
		if err != nil || again.URL != "" {
			t.Fatal(again, err)
		}
	})
}

func TestS3ConfirmationVerifiesBytes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var payload atomic.Value
		payload.Store("wrong")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "5")
			w.Header().Set("Content-Type", "text/plain")
			if r.Method == http.MethodGet {
				io.WriteString(w, payload.Load().(string))
			}
		}))
		defer server.Close()
		s := testFiles(t, store)
		st, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "s3", Type: "s3", Config: map[string]any{"bucket_name": "bucket", "region": "test", "endpoint": server.URL, "access_key": "test", "secret_key": "test", "use_path_style": true}}}})
		if err != nil {
			t.Fatal(err)
		}
		s.storage = st
		f := &model.File{ID: base.NewFileID(), Name: "file.txt", Size: 5, ExpectedHash: fmt.Sprintf("%x", sha256.Sum256([]byte("right")))}
		if _, err = s.PresignUploadIdempotent(t.Context(), f); err != nil {
			t.Fatal(err)
		}
		if _, err = s.ConfirmUpload(t.Context(), f.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("remote bytes were not verified", err)
		}
		payload.Store("right")
		got, err := s.ConfirmUpload(t.Context(), f.ID)
		if err != nil || got.Hash != f.ExpectedHash {
			t.Fatal(got, err)
		}
	})
}
