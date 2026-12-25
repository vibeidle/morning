package http

import (
	json "encoding/json/v2"
	"mime"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/pkg/database"
)

func TestFileInlineDisposition(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := file.New(store, objects, nil, nil, "")
		if err := files.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		service := &Service{files: files}
		router := gin.New()
		router.GET("/files/*path", service.handlePublicFile)
		router.HEAD("/files/*path", service.handlePublicFileHead)
		for _, kind := range []string{"application/pdf", "Application/PDF", "application/Pdf", "text/html", "image/svg+xml", "text/xml", "text/plain", "application/pdf; version=1.7", "application/octet-stream"} {
			t.Run(kind, func(t *testing.T) {
				content := "Typed fixture: " + kind
				stored, err := service.files.Upload(t.Context(), &model.File{Name: "x.pdf", MimeType: kind}, strings.NewReader(content))
				if err != nil {
					t.Fatal(err)
				}
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					for _, query := range []string{"", "?disposition=inline"} {
						t.Run(method+query, func(t *testing.T) {
							path := "/files/" + string(stored.ID)
							if query != "" {
								path += "/x.pdf" + query
							}
							requested := httptest.NewRequest(method, path, nil)
							wantStatus, wantBody := http.StatusOK, content
							if method == http.MethodHead {
								wantBody = ""
							} else if kind == "application/pdf" && query != "" {
								requested.Header.Set("Range", "bytes=0-4")
								wantStatus, wantBody = http.StatusPartialContent, "Typed"
							}
							result := httptest.NewRecorder()
							router.ServeHTTP(result, requested)
							wantDisposition, wantSniff, wantType := "attachment", "nosniff", kind
							if query != "" && kind == "application/pdf" {
								wantDisposition = "inline"
							}
							if method == http.MethodHead {
								if query == "" {
									wantDisposition, wantSniff = "", ""
								}
								if kind == "application/octet-stream" {
									wantType = "application/pdf"
								}
							}
							if result.Code != wantStatus || result.Body.String() != wantBody || result.Header().Get("Content-Type") != wantType || result.Header().Get("X-Content-Type-Options") != wantSniff {
								t.Fatalf("response = %d %v %q; want %d, type %q, sniff %q and body %q", result.Code, result.Header(), result.Body.String(), wantStatus, wantType, wantSniff, wantBody)
							}
							if wantDisposition != "" {
								wantDisposition = mime.FormatMediaType(wantDisposition, map[string]string{"filename": "x.pdf"})
							}
							if got := result.Header().Get("Content-Disposition"); got != wantDisposition {
								t.Fatalf("Content-Disposition = %q, want %q", got, wantDisposition)
							}
							if wantStatus == http.StatusPartialContent {
								if got := result.Header().Get("Content-Range"); got != "bytes 0-4/"+strconv.Itoa(len(content)) {
									t.Fatalf("Content-Range = %q", got)
								}
							} else if got := result.Header().Get("Content-Length"); got != strconv.Itoa(len(content)) {
								t.Fatalf("Content-Length = %q, want %d", got, len(content))
							}
						})
					}
				}
			})
		}
	})
}

// TestFileHeadMetadata verifies that HEAD returns metadata directly, regardless of object storage availability or upload completion.
func TestFileHeadMetadata(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := &Service{files: file.New(store, nil, nil, nil, "")}
		router := gin.New()
		router.HEAD("/files/*path", s.handlePublicFileHead)
		for _, status := range []int{model.FileStatusSuccess, model.FileStatusPending, model.FileStatusFailed} {
			f := &model.File{ID: base.NewFileID(), Name: "photo.png", Ext: ".png", Size: 12, MimeType: "application/octet-stream", Status: status, PrimaryStorageID: "unavailable", URL: "https://example.test/photo.png"}
			if err := store.CreateFile(t.Context(), f); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"", ".png", ".pdf?x=1", "/photo.png", "/%E7%85%A7%E7%89%87.png?w=1"} {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/files/"+string(f.ID)+suffix, nil))
				if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Content-Length") != "12" || w.Header().Get("Accept-Ranges") != "bytes" || w.Header().Get("Cache-Control") != "public, max-age=86400" || w.Header().Get("Location") != "" || w.Body.Len() != 0 {
					t.Fatalf("status %d suffix %q metadata: %d %v %q", status, suffix, w.Code, w.Header(), w.Body.String())
				}
			}
			for _, suffix := range []string{"junk", ".png/a/b", "/%2e%2e", ".jpg/name.png/x", "/a%2Fb"} {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/files/"+string(f.ID)+suffix, nil))
				if w.Code != http.StatusBadRequest {
					t.Fatalf("accepted %q: %d", suffix, w.Code)
				}
			}
		}
	})
}

func TestListFilesFiltersAndStorageID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		fixtures := []struct {
			name, mime, storage string
		}{
			{"Banner_100%.png", "image/png", "sto_local"},
			{"demo.mp4", "video/mp4", "sto_s3"},
			{"voice.m4a", "audio/mp4", "sto_local"},
			{"Report_Q4.pdf", "application/pdf", "sto_local"},
			{"notes.md", "text/markdown; charset=utf-8", "sto_local"},
			{"archive.zip", "application/zip", "sto_s3"},
		}
		for _, item := range fixtures {
			f := &model.File{
				ID:               base.NewFileID(),
				Role:             model.FileRoleManaged,
				Name:             item.name,
				MimeType:         item.mime,
				PrimaryStorageID: item.storage,
				Status:           model.FileStatusSuccess,
				Size:             10,
			}
			if err := store.CreateFile(ctx, f); err != nil {
				t.Fatal(err)
			}
		}
		s := &Service{files: file.New(store, nil, nil, nil, "")}
		router := gin.New()
		router.GET("/api/v1/files", s.handleFiles)

		call := func(query string, want int) FilesResp {
			t.Helper()
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/files"+query, nil))
			if w.Code != want {
				t.Fatalf("GET /api/v1/files%s: %d %s, want %d", query, w.Code, w.Body.String(), want)
			}
			if want != http.StatusOK {
				return FilesResp{}
			}
			var resp struct {
				Data FilesResp `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			return resp.Data
		}

		for _, tc := range []struct {
			kind string
			want int64
		}{
			{"image", 1},
			{"video", 1},
			{"audio", 1},
			{"document", 2},
			{"other", 1},
		} {
			got := call("?kind="+tc.kind, http.StatusOK)
			if got.Total != tc.want || int64(len(got.Items)) != tc.want {
				t.Fatalf("kind=%s: got total=%d items=%d, want %d", tc.kind, got.Total, len(got.Items), tc.want)
			}
		}

		literal := call("?keyword=banner_100%25", http.StatusOK)
		if literal.Total != 1 || len(literal.Items) != 1 || literal.Items[0].Name != "Banner_100%.png" {
			t.Fatalf("literal keyword search = %+v", literal)
		}

		raw := httptest.NewRecorder()
		router.ServeHTTP(raw, httptest.NewRequest(http.MethodGet, "/api/v1/files?kind=image", nil))
		if !strings.Contains(raw.Body.String(), `"storageID":"sto_local"`) {
			t.Fatalf("expected storageID on FileResp, got %s", raw.Body.String())
		}

		call("?kind=bogus", http.StatusBadRequest)
	})
}
