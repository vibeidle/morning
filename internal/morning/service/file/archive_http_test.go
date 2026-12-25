package file

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/xlog"
)

type archiveObjects struct {
	mu            sync.Mutex
	data          []byte
	reject        atomic.Bool
	verifyEntered chan struct{}
}

func archiveObjectStore(t *testing.T, s *Service, upload, verify <-chan struct{}) *archiveObjects {
	t.Helper()
	objects := &archiveObjects{verifyEntered: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			if upload != nil {
				select {
				case <-upload:
				case <-r.Context().Done():
					return
				}
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			objects.mu.Lock()
			objects.data = data
			objects.mu.Unlock()
			if objects.reject.Load() {
				w.WriteHeader(403)
			}
		case "HEAD", "GET":
			if r.Method == "GET" {
				select {
				case objects.verifyEntered <- struct{}{}:
				default:
				}
				if verify != nil {
					select {
					case <-verify:
					case <-r.Context().Done():
						return
					}
				}
			}
			objects.mu.Lock()
			data := bytes.Clone(objects.data)
			objects.mu.Unlock()
			if data == nil {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			if r.Method == "GET" {
				w.Write(data)
			}
		case "DELETE":
			objects.mu.Lock()
			objects.data = nil
			objects.mu.Unlock()
		default:
			w.WriteHeader(405)
		}
	}))
	t.Cleanup(server.Close)
	st, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "object", Type: "s3", Config: map[string]any{"bucket_name": "test", "region": "test", "endpoint": server.URL, "access_key": "synthetic", "secret_key": "synthetic", "use_path_style": true}}}})
	if err != nil {
		t.Fatal(err)
	}
	s.storage = st
	return objects
}

func archiveHTTP(t *testing.T, s *Service) *httptest.Server {
	t.Helper()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "archive"}, "", auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	api, err := morninghttp.New(morninghttp.Deps{Config: baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576}, Logs: logs, Auth: authentication, CallTimeout: time.Second, Files: s})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	server.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return server
}

func assertArchiveEmpty(t *testing.T, s *Service) {
	t.Helper()
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary copy remains: %v %v", entries, err)
	}
}

func assertArchived(t *testing.T, s *Service, objects *archiveObjects, row *model.File, data string) {
	t.Helper()
	current, err := s.db.File(t.Context(), row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Role != model.FileRoleManaged || current.Size != int64(len(data)) || current.Hash != fmt.Sprintf("%x", sha256.Sum256([]byte(data))) || current.ChannelID != "" || current.InstanceID == "" {
		t.Fatalf("invalid managed row: %+v", current)
	}
	objects.mu.Lock()
	defer objects.mu.Unlock()
	if string(objects.data) != data {
		t.Fatalf("stored object differs: size=%d", len(objects.data))
	}
	assertArchiveEmpty(t, s)
}

func TestFirstReadHTTPArchive(t *testing.T) {
	t.Parallel()
	for _, disconnect := range []bool{false, true} {
		t.Run(fmt.Sprint("disconnect=", disconnect), func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				s, channels := unstartedRecordService(t, store)
				upload, verify := make(chan struct{}), make(chan struct{})
				releaseUpload, releaseVerify := sync.OnceFunc(func() { close(upload) }), sync.OnceFunc(func() { close(verify) })
				objects := archiveObjectStore(t, s, upload, verify)
				t.Cleanup(releaseUpload)
				t.Cleanup(releaseVerify)
				if disconnect {
					releaseUpload()
					releaseVerify()
				}
				source := &recordSource{id: string(base.NewFileID()), data: strings.Repeat("abcdefgh", 1<<20)}
				channeltest.Connect(t, channels, source, nil)
				row, err := sourceLookup(t, s, channels, "media://"+source.id)
				if err != nil {
					t.Fatal(err)
				}
				server := archiveHTTP(t, s)
				response, err := server.Client().Get(server.URL + "/files/" + source.id)
				if err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != 200 {
					t.Fatal(response.StatusCode)
				}
				if disconnect {
					if _, err := io.CopyN(io.Discard, response.Body, 1<<20); err != nil {
						t.Fatal(err)
					}
					response.Body.Close()
				} else {
					data, err := io.ReadAll(response.Body)
					response.Body.Close()
					if err != nil || len(data) != 8<<20 || sha256.Sum256(data) != sha256.Sum256([]byte(source.data)) {
						t.Fatalf("first GET differs: size=%d err=%v", len(data), err)
					}
					current, err := store.File(t.Context(), row.ID)
					if err != nil || current.Role != model.FileRoleKnown {
						t.Fatal("managed before upload", current, err)
					}
					releaseUpload()
					<-objects.verifyEntered
					current, err = store.File(t.Context(), row.ID)
					if err != nil || current.Role != model.FileRoleKnown {
						t.Fatal("managed before object verification", current, err)
					}
					releaseVerify()
				}
				s.wg.Wait()
				assertArchived(t, s, objects, row, source.data)
				second, err := server.Client().Get(server.URL + "/files/" + source.id)
				if err != nil {
					t.Fatal(err)
				}
				second.Body.Close()
				target, err := s.DownloadURL(t.Context(), row.ID, 3600)
				location, _, _ := strings.Cut(second.Header.Get("Location"), "?")
				objectURL, _, _ := strings.Cut(target, "?")
				if err != nil || second.StatusCode != 302 || location != objectURL {
					t.Fatal("second GET did not redirect to object", second.StatusCode, second.Header.Get("Location"), err)
				}
			})
		})
	}
}

func TestFirstReadFailureCleanupAndRetry(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"upload", "size", "hash", "late-source"} {
		t.Run(failure, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				s, channels := unstartedRecordService(t, store)
				objects := archiveObjectStore(t, s, nil, nil)
				objects.reject.Store(failure == "upload")
				source := &archiveFailureSource{id: string(base.NewFileID()), data: "complete synthetic source", failure: failure}
				channeltest.Connect(t, channels, source, nil)
				row, err := sourceLookup(t, s, channels, "media://"+source.id)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.UpdateFileStatus(t.Context(), row.ID, row.Status, map[string]any{"hash": fmt.Sprintf("%x", sha256.Sum256([]byte(source.data)))}); err != nil {
					t.Fatal(err)
				}
				server := archiveHTTP(t, s)
				read := func() ([]byte, error) {
					response, err := server.Client().Get(server.URL + "/files/" + source.id)
					if err != nil {
						return nil, err
					}
					defer response.Body.Close()
					return io.ReadAll(response.Body)
				}
				source.corrupt.Store(true)
				data, readErr := read()
				s.wg.Wait()
				if failure == "upload" && (readErr != nil || string(data) != source.data) {
					t.Fatal("upload failure corrupted response", readErr)
				}
				current, err := store.File(t.Context(), row.ID)
				if err != nil || current.Role != model.FileRoleKnown {
					t.Fatal("failed archive became managed", current, err)
				}
				objects.mu.Lock()
				remains := len(objects.data)
				objects.mu.Unlock()
				if remains != 0 {
					t.Fatal("failed archive left an object")
				}
				assertArchiveEmpty(t, s)
				objects.reject.Store(false)
				source.corrupt.Store(false)
				data, err = read()
				if err != nil || string(data) != source.data {
					t.Fatal("retry response differs", err)
				}
				s.wg.Wait()
				assertArchived(t, s, objects, row, source.data)
				s.Stop()
				leftover := filepath.Join(s.cacheDir, archiveTempPrefix+"interrupted")
				if err := os.WriteFile(leftover, []byte("interrupted copy"), 0600); err != nil {
					t.Fatal(err)
				}
				keep := filepath.Join(s.cacheDir, "unrecorded.mp4")
				if err := os.WriteFile(keep, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
				restarted := testFiles(t, store)
				if err := restarted.Initialize(t.Context(), filepath.Dir(s.cacheDir)); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(leftover); !os.IsNotExist(err) {
					t.Fatal("restart retained temporary copy", err)
				}
				if data, err := os.ReadFile(keep); err != nil || string(data) != "keep" {
					t.Fatal("restart removed unrelated file", err)
				}
			})
		})
	}
}

type archiveFailureSource struct {
	recordSource
	failure string
	corrupt atomic.Bool
}

func (s *archiveFailureSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "HEAD" || !s.corrupt.Load() || s.failure == "upload" {
		s.recordSource.ServeHTTP(w, r)
		return
	}
	data := s.data
	switch s.failure {
	case "size":
		data += "changed"
	case "hash":
		data = strings.Repeat("x", len(data))
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	if s.failure == "late-source" {
		data = data[:len(data)-1]
	}
	io.WriteString(w, data)
}
