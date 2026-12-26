package http

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	fileservice "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/morning/service/link"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
	"github.com/vibeidle/morning/pkg/tunnel"
)

const linkedFileBytes = "synthetic file bytes"
const linkedFileType = "application/x-morning-fixture"

func TestLinkedFilesVisitedRefusal(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newFileLinkInstance(t, h)
		b := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		id := base.NewFileID()
		source := fileSDK(t, a, []base.FileID{id}, false)
		var operations atomic.Int64
		if err := source.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/call" || strings.HasPrefix(r.URL.Path, "/files/") {
					operations.Add(1)
				}
				next.ServeHTTP(w, r)
			})
		}); err != nil {
			t.Fatal(err)
		}
		runFileSDK(t, a, source)
		x := base.ChannelID(source.ChannelID())
		addHop(t, b, a, a.admin)
		awaitRemoteChannel(t, b, x, true)
		owner, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ref, err := mediaref.Parse("media://" + string(id))
		if err != nil {
			t.Fatal(err)
		}
		visited := linkcontext.WithVisited(t.Context(), []base.MorningID{owner.ID})
		for _, fallback := range []bool{false, true} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run(fmt.Sprintf("fallback=%t/%s", fallback, method), func(t *testing.T) {
					read := func(ctx context.Context) (*http.Response, error) {
						if fallback {
							return b.links.GetFile(ctx, owner.ID, method, ref, nil)
						}
						return b.channels.GetFile(ctx, x, method, ref, nil)
					}
					response, err := read(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					response.Body.Close()
					if response.StatusCode != http.StatusOK {
						t.Fatalf("file control = %d", response.StatusCode)
					}
					before := operations.Load()
					if before == 0 {
						t.Fatal("file observer missed positive control")
					}
					response, err = read(visited)
					if response != nil {
						response.Body.Close()
					}
					if err == nil || errors.Describe(err).Kind != errors.Unavailable {
						t.Fatalf("file refusal = %v; want unavailable", err)
					}
					if operations.Load() != before {
						t.Fatal("visited file read reached source")
					}
				})
			}
		}
		addresses, err := b.channels.ResolveFiles(t.Context(), x, []mediaref.Reference{ref})
		if err != nil || len(addresses) != 1 || addresses[0].URL == "" || addresses[0].Error != "" {
			t.Fatalf("resolve control = %+v, %v", addresses, err)
		}
		before := operations.Load()
		addresses, err = b.channels.ResolveFiles(visited, x, []mediaref.Reference{ref})
		if err != nil || len(addresses) != 1 || addresses[0].Error != model.FileErrorOffline || addresses[0].URL != "" {
			t.Fatalf("visited resolution = %+v, %v; want offline without a URL", addresses, err)
		}
		if operations.Load() != before {
			t.Fatal("visited resolution reached source")
		}
	})
}

func newFileLinkInstance(t *testing.T, h *database.Handle) *linkInstance {
	t.Helper()
	f := newLinkInstance(t, h)
	objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": filepath.Join(f.home, "files")}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.objects = objects
	f.files = fileservice.New(f.store, objects, nil, nil, "")
	if err := f.files.Initialize(t.Context(), f.home); err != nil {
		t.Fatal(err)
	}
	f.files.SetResolver(f.channels, "", time.Second)
	f.files.SetLinks(f.links)
	f.api.files = f.files
	t.Cleanup(f.files.Stop)
	return f
}

func fileSDK(t *testing.T, f *linkInstance, ids []base.FileID, stall bool) *sdk.Service {
	t.Helper()
	source, err := sdk.New(sdk.Config{MorningURL: "unix://" + filepath.Join(f.home, "run", "channel.sock"), Info: channelmodel.Info{ChannelType: "file-fixture", AccountID: string(base.NewChannelID())}})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall {
			<-r.Context().Done()
			return
		}
		for _, id := range ids {
			if strings.HasPrefix(r.URL.Path, "/files/"+string(id)) {
				w.Header().Set("Content-Type", linkedFileType)
				w.Header().Set("ETag", `"fixture-v1"`)
				http.ServeContent(w, r, "fixture.bin", time.Time{}, strings.NewReader(linkedFileBytes))
				return
			}
		}
		http.NotFound(w, r)
	})); err != nil {
		t.Fatal(err)
	}
	if len(ids) > 0 {
		if err := source.Handle(channelmodel.ToolFileResolve, func(_ context.Context, call *sdk.Call) error {
			var req channelmodel.FileResolveRequest
			if err := json.Unmarshal(call.Arguments, &req); err != nil {
				return err
			}
			out := channelmodel.FileResolveResponse{Items: make([]channelmodel.FileResolveItem, len(req.Refs))}
			for i, raw := range req.Refs {
				out.Items[i].Ref = raw
				ref, err := mediaref.Parse(raw)
				if err != nil || !slices.Contains(ids, base.FileID(ref.FileID)) {
					out.Items[i].Error = "not_found"
				}
			}
			return call.JSON(out)
		}); err != nil {
			t.Fatal(err)
		}
		if err := source.Handle(channelmodel.ToolMessageList, func(_ context.Context, call *sdk.Call) error {
			return call.JSON(map[string]any{"items": []map[string]any{{"id": "m1", "sessionID": "s1", "type": "file", "content": "[File](media://" + string(ids[0]) + ")"}}, "pagination": map[string]bool{"has_more_before": false, "has_more_after": false}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	return source
}

func runFileSDK(t *testing.T, f *linkInstance, source *sdk.Service) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	awaitLink(t, func() bool { return f.channels.IsOnline(base.ChannelID(source.ChannelID())) })
	return stop
}

func getLinkedFile(t *testing.T, f *linkInstance, id base.FileID, key string, headers http.Header, status int, want string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", f.server.URL+"/files/"+string(id)+"/name.bin?fixture=yes", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status || (want != "" && string(body) != want) {
		t.Fatalf("file = %d %q, want %d %q", res.StatusCode, body, status, want)
	}
	if status == 200 || status == 206 {
		if res.Header.Get("Content-Type") != linkedFileType {
			t.Fatalf("Content-Type = %q", res.Header.Get("Content-Type"))
		}
	}
	if status == 206 && res.Header.Get("Content-Range") != "bytes 1-3/20" {
		t.Fatalf("range = %q", res.Header.Get("Content-Range"))
	}
}

// TestLinkedChannelFiles blocks a local source so fallback cannot hide an ignored remote owner hint.
func TestLinkedChannelFiles(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"local", "s3"} {
		t.Run(backend, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a := newFileLinkInstance(t, h)
				b := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
				c := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
				id, hinted := base.NewFileID(), base.NewFileID()
				source := fileSDK(t, a, []base.FileID{id, hinted}, false)
				stop := runFileSDK(t, a, source)
				x := base.ChannelID(source.ChannelID())
				key := fixtureReadKey(t, a, x)
				b.add(t, a, key.Key)
				awaitRemoteChannel(t, b, x, true)
				c.add(t, b, b.admin)
				awaitRemoteChannel(t, c, x, true)
				var checkObjects []func()
				ownedPaths := make(map[string]bool)
				for _, f := range []*linkInstance{b, c} {
					if backend == "s3" {
						checkObjects = append(checkObjects, linkedObjectStorage(t, f))
					} else {
						control, err := f.files.Upload(t.Context(), &model.File{Name: "control.txt"}, strings.NewReader("local upload positive control"))
						if err != nil {
							t.Fatal(err)
						}
						disk, err := f.files.OpenLocal(t.Context(), control)
						if err != nil || disk == nil {
							t.Fatalf("local control: %v", err)
						}
						ownedPaths[disk.Name()] = true
						disk.Close()
						entries, err := os.ReadDir(filepath.Join(f.home, "files"))
						if err != nil || len(entries) == 0 {
							t.Fatalf("disk observer missed local upload: %v", err)
						}
					}
				}
				body := c.request(t, "GET", remotePathForTest(x, "sessions/s1/messages"), c.admin, "", 200)
				if !strings.Contains(string(body), "media://"+string(id)) {
					t.Fatalf("message reference missing: %s", body)
				}
				getLinkedFile(t, a, id, "", nil, 200, linkedFileBytes)
				getLinkedFile(t, c, id, "", nil, 200, linkedFileBytes)
				getLinkedFile(t, c, id, "", http.Header{"Range": {"bytes=1-3"}}, 206, "ynt")
				getLinkedFile(t, c, id, "", http.Header{"If-None-Match": {`"fixture-v1"`}}, 304, "")
				getLinkedFile(t, c, id, "", http.Header{"Range": {"bytes=99-100"}}, 416, "")
				denied, err := c.keys.Create(t.Context(), &model.APIKey{Name: "no Channel read"})
				if err != nil {
					t.Fatal(err)
				}
				getLinkedFile(t, c, id, denied.Key, nil, 200, linkedFileBytes)
				c.request(t, "GET", remotePathForTest(x, "sessions/s1/messages"), denied.Key, "", 403)
				blocked := fileSDK(t, c, nil, true)
				stopBlocked := runFileSDK(t, c, blocked)
				resolved := c.request(t, "POST", "/files", "", fmt.Sprintf(`{"refs":["media://%s"],"ownerHint":"%s"}`, hinted, x), 200)
				if !strings.Contains(string(resolved), `"url":"/files/`+string(hinted)) || strings.Contains(string(resolved), `"error"`) {
					t.Fatalf("remote hint: %s", resolved)
				}
				stopBlocked()
				client, err := sdk.New(sdk.Config{MorningURL: c.server.URL, Info: channelmodel.Info{ChannelType: "fixture", AccountID: "reader"}})
				if err != nil {
					t.Fatal(err)
				}
				reader, mime, err := client.OpenFile(t.Context(), "media://"+string(id), nil)
				if err != nil {
					t.Fatal(err)
				}
				content, err := io.ReadAll(reader)
				reader.Close()
				if err != nil || string(content) != linkedFileBytes || mime != linkedFileType {
					t.Fatalf("OpenFile = %q %q %v", content, mime, err)
				}
				streamed, err := c.files.Open(t.Context(), "media://"+string(id), "")
				if err != nil {
					t.Fatal(err)
				}
				streamedBytes, err := io.ReadAll(streamed.Body)
				streamed.Body.Close()
				if err != nil || string(streamedBytes) != linkedFileBytes || streamed.Header.Get("Content-Type") != linkedFileType {
					t.Fatalf("internal Open: %q %v", streamedBytes, err)
				}
				socket := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(c.home, "run", "channel.sock"))
				}}
				defer socket.CloseIdleConnections()
				req, err := http.NewRequestWithContext(t.Context(), "POST", "http://socket/files", strings.NewReader(fmt.Sprintf(`{"refs":["media://%s"],"local":true}`, id)))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				res, err := (&http.Client{Transport: socket}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != 200 || !strings.Contains(string(data), `"url":"/files/`+string(id)) || strings.Contains(string(data), "localPath") {
					t.Fatalf("local socket: %d %s %v", res.StatusCode, data, err)
				}
				row, err := c.files.Lookup(t.Context(), "media://"+string(hinted), x)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := c.files.LocalPath(t.Context(), row, "media://"+string(hinted)); !errors.Is(err, errors.ErrUnavailable) {
					t.Fatalf("LocalPath = %v", err)
				}
				stop()
				awaitRemoteChannel(t, c, x, false)
				getLinkedFile(t, c, hinted, "", nil, 503, "")
				unavailable := c.request(t, "POST", "/files", "", fmt.Sprintf(`{"refs":["media://%s"]}`, hinted), 200)
				if !strings.Contains(string(unavailable), `"error":"offline"`) {
					t.Fatalf("offline owner resolution: %s", unavailable)
				}
				runFileSDK(t, a, source)
				awaitRemoteChannel(t, c, x, true)
				getLinkedFile(t, c, hinted, "", nil, 200, linkedFileBytes)
				for _, f := range []*linkInstance{b, c} {
					f.files.Stop()
					for _, dir := range []string{"files", "cache", "backup"} {
						err := filepath.WalkDir(filepath.Join(f.home, dir), func(path string, d os.DirEntry, err error) error {
							if os.IsNotExist(err) {
								return nil
							}
							if err != nil {
								return err
							}
							if d.IsDir() || ownedPaths[path] {
								return nil
							}
							t.Errorf("remote read left a file on the reader: %s", path)
							return nil
						})
						if err != nil {
							t.Fatal(err)
						}
					}
					for _, fid := range []base.FileID{id, hinted} {
						copies, err := f.store.FileStoragesByStatus(t.Context(), fid, model.FileStorageStatusSuccess)
						if err != nil || len(copies) != 0 {
							t.Fatalf("remote replicas: %+v %v", copies, err)
						}
					}
				}
				for _, check := range checkObjects {
					check()
				}
			})
		})
	}
}

func TestLinkedFileResolveState(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newFileLinkInstance(t, h)
		b := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		id := base.NewFileID()
		ref := "media://" + string(id)
		var state atomic.Value
		state.Store(model.FileErrorPending)
		source := fileSDK(t, a, nil, false)
		if err := source.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/files/"+string(id) {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", linkedFileType)
			http.ServeContent(w, r, "name.bin", time.Time{}, strings.NewReader(linkedFileBytes))
		})); err != nil {
			t.Fatal(err)
		}
		if err := source.Handle(channelmodel.ToolFileResolve, func(_ context.Context, call *sdk.Call) error {
			return call.JSON(channelmodel.FileResolveResponse{Items: []channelmodel.FileResolveItem{{Ref: ref, Error: state.Load().(string)}}})
		}); err != nil {
			t.Fatal(err)
		}
		stop := runFileSDK(t, a, source)
		key, err := a.keys.Create(t.Context(), &model.APIKey{Name: "files only"})
		if err != nil {
			t.Fatal(err)
		}
		b.add(t, a, key.Key)
		resolve := func(reason, target string) {
			t.Helper()
			body := b.request(t, "POST", "/files", "", fmt.Sprintf(`{"refs":[%q]}`, ref), 200)
			var got struct {
				Code string          `json:"code"`
				Data FileResolveResp `json:"data"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if got.Code != "ok" || len(got.Data.Items) != 1 {
				t.Fatalf("resolve: %s", body)
			}
			item := got.Data.Items[0]
			if item.Ref != ref || item.Error != reason || item.URL != target || item.LocalPath != "" {
				t.Fatalf("resolve = %+v, want error %q and URL %q", item, reason, target)
			}
		}
		resolve(model.FileErrorPending, "")
		resolve(model.FileErrorPending, "")
		state.Store("")
		resolve("", "/files/"+string(id))
		if body := b.request(t, "GET", "/files/"+string(id), "", "", 200); string(body) != linkedFileBytes {
			t.Fatalf("resolved URL content = %q", body)
		}
		state.Store(model.FileErrorNotFound)
		resolve(model.FileErrorNotFound, "")
		stop()
		awaitLink(t, func() bool { return !a.channels.IsOnline(base.ChannelID(source.ChannelID())) })
		resolve(model.FileErrorNotFound, "")
	})
}

// The same object observer first sees a real upload, then checks that remote reads added nothing.
func linkedObjectStorage(t *testing.T, f *linkInstance) func() {
	t.Helper()
	var mu sync.Mutex
	objects := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case "PUT":
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			objects[r.URL.Path] = data
		case "GET", "HEAD":
			data, ok := objects[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			if r.Method == "GET" {
				_, _ = w.Write(data)
			}
		case "DELETE":
			delete(objects, r.URL.Path)
		default:
			w.WriteHeader(405)
		}
	}))
	t.Cleanup(server.Close)
	err := f.objects.Reload(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "object", Type: "s3", Config: map[string]any{"bucket_name": "fixture", "region": "test", "endpoint": server.URL, "access_key": "synthetic", "secret_key": "synthetic", "use_path_style": true}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.files.Upload(t.Context(), &model.File{Name: "control.txt"}, strings.NewReader("local upload positive control")); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	n := len(objects)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("positive control objects = %d", n)
	}
	return func() {
		mu.Lock()
		defer mu.Unlock()
		if len(objects) != 1 {
			t.Fatalf("remote read created objects: %d", len(objects))
		}
		for _, data := range objects {
			if bytes.Contains(data, []byte(linkedFileBytes)) {
				t.Fatal("remote bytes in object storage")
			}
		}
	}
}

func TestLinkedFileFallbackAndLoops(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newFileLinkInstance(t, h)
		b := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		c := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		for _, f := range []*linkInstance{a, b, c} {
			f.files.SetResolver(f.channels, "", 500*time.Millisecond)
		}
		aKey, err := a.keys.Create(t.Context(), &model.APIKey{Name: "files only"})
		if err != nil {
			t.Fatal(err)
		}
		bKey, err := b.keys.Create(t.Context(), &model.APIKey{Name: "files only"})
		if err != nil {
			t.Fatal(err)
		}
		b.add(t, a, aKey.Key)
		c.add(t, b, bKey.Key)
		for _, pair := range [][2]*linkInstance{{a, c}, {c, a}} {
			f, err := pair[0].files.Upload(t.Context(), &model.File{Name: "uploaded.bin", MimeType: linkedFileType}, strings.NewReader(linkedFileBytes))
			if err != nil {
				t.Fatal(err)
			}
			getLinkedFile(t, pair[1], f.ID, "", nil, 200, linkedFileBytes)
		}
		reverseID := base.NewFileID()
		reverseSource := fileSDK(t, c, []base.FileID{reverseID}, false)
		runFileSDK(t, c, reverseSource)
		getLinkedFile(t, a, reverseID, "", nil, 200, linkedFileBytes)
		a.add(t, c, c.admin)
		missing := base.NewFileID()
		start := time.Now()
		getLinkedFile(t, a, missing, "", nil, 404, "")
		if time.Since(start) > 850*time.Millisecond {
			t.Fatal("ring lookup exceeded its 500ms deadline plus network scheduling allowance")
		}
		for _, f := range []*linkInstance{a, b, c} {
			f.request(t, "GET", "/api/v1/channels", f.admin, "", 200)
		}
		session, err := tunnel.Dial(t.Context(), a.server.URL+link.Path, http.Header{"Authorization": {"Bearer " + a.admin}, link.IdentityHeader: {link.EncodeIdentity(link.Identity{ID: base.NewMorningID(), Name: "silent", Version: link.Version})}})
		if err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		markReady := sync.OnceFunc(func() { close(ready) })
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/identity" {
				markReady()
			}
			if r.URL.Path == "/files/query" {
				<-r.Context().Done()
				return
			}
			w.WriteHeader(204)
		})}
		done := make(chan struct{})
		go func() { defer close(done); _ = session.Serve(server) }()
		defer func() { server.Close(); session.Close(); <-done }()
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Fatal("crafted instance did not finish link readiness")
		}
		start = time.Now()
		getLinkedFile(t, a, base.NewFileID(), "", nil, 503, "")
		if time.Since(start) > 850*time.Millisecond {
			t.Fatal("unanswered query exceeded its deadline")
		}
		id := base.NewFileID()
		getLinkedFile(t, a, id, "", nil, 503, "")
		if _, err := c.files.Upload(t.Context(), &model.File{ID: id, Name: "recovered.bin", MimeType: linkedFileType}, strings.NewReader("recovered bytes")); err != nil {
			t.Fatal(err)
		}
		getLinkedFile(t, a, id, "", nil, 200, "recovered bytes")
	})
}

func TestLinkedKnownFileAfterGrantWithdrawal(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newFileLinkInstance(t, h)
		c := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		known, unknown := base.NewFileID(), base.NewFileID()
		source := fileSDK(t, a, []base.FileID{known, unknown}, false)
		runFileSDK(t, a, source)
		x := base.ChannelID(source.ChannelID())
		key := fixtureReadKey(t, a, x)
		c.add(t, a, key.Key)
		awaitRemoteChannel(t, c, x, true)
		registered, err := c.files.Open(t.Context(), "media://"+string(known), x)
		if err != nil {
			t.Fatal(err)
		}
		registered.Body.Close()
		resolved := c.request(t, "POST", "/files", "", fmt.Sprintf(`{"refs":["media://%s"]}`, known), 200)
		if !strings.Contains(string(resolved), `"url":"/files/`+string(known)) || strings.Contains(string(resolved), `"error"`) {
			t.Fatalf("known owner resolution: %s", resolved)
		}
		getLinkedFile(t, c, known, "", nil, 200, linkedFileBytes)
		key.ChannelPermissions = permissionJSON(t, false)
		if _, err := a.keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		awaitRemoteChannel(t, c, x, false)
		getLinkedFile(t, c, unknown, "", nil, 200, linkedFileBytes)
		getLinkedFile(t, c, known, "", nil, 503, "")
		resolved = c.request(t, "POST", "/files", "", fmt.Sprintf(`{"refs":["media://%s"]}`, known), 200)
		if !strings.Contains(string(resolved), `"error":"offline"`) || strings.Contains(string(resolved), `"url"`) {
			t.Fatalf("withdrawn owner resolution: %s", resolved)
		}
		a.request(t, "GET", remotePathForTest(x, "sessions/s1/messages"), key.Key, "", 403)
		key.ChannelPermissions = permissionJSON(t, true, string(x))
		if _, err := a.keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		awaitRemoteChannel(t, c, x, true)
		getLinkedFile(t, c, known, "", nil, 200, linkedFileBytes)
	})
}

// A Channel on a linked instance that answers HEAD 200 for every path, without file.resolve, only locates a file for the read
// that a message from it triggered; the requesting instance records ownership only from the holder's file.resolve confirmation.
func TestLinkedHeadProbeIsNotOwnership(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newFileLinkInstance(t, h)
		c := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		id := base.NewFileID()
		fallback, err := sdk.New(sdk.Config{MorningURL: "unix://" + filepath.Join(a.home, "run", "channel.sock"), Info: channelmodel.Info{ChannelType: "path-fallback", AccountID: string(base.NewChannelID())}})
		if err != nil {
			t.Fatal(err)
		}
		if err := fallback.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, "<html>index</html>")
			}
		})); err != nil {
			t.Fatal(err)
		}
		if err := fallback.Handle(channelmodel.ToolMessageList, func(_ context.Context, call *sdk.Call) error {
			return call.JSON(map[string]any{"items": []any{}, "pagination": map[string]bool{"has_more_before": false, "has_more_after": false}})
		}); err != nil {
			t.Fatal(err)
		}
		runFileSDK(t, a, fallback)
		holder := fileSDK(t, a, []base.FileID{id}, false)
		runFileSDK(t, a, holder)
		f, x := base.ChannelID(fallback.ChannelID()), base.ChannelID(holder.ChannelID())
		c.add(t, a, fixtureReadKey(t, a, f, x).Key)
		awaitRemoteChannel(t, c, f, true)
		awaitRemoteChannel(t, c, x, true)
		raw := "media://" + string(id)

		probed, err := c.files.Open(t.Context(), raw, f)
		if err != nil {
			t.Fatal(err)
		}
		probed.Body.Close()
		if stored, err := c.store.File(t.Context(), id); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("a linked HEAD answer became the recorded owner: %+v, %v", stored, err)
		}

		confirmed, err := c.files.Open(t.Context(), raw, x)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(confirmed.Body)
		confirmed.Body.Close()
		if err != nil || string(body) != linkedFileBytes {
			t.Fatalf("read through the confirming holder = %q, %v", body, err)
		}
		if stored, err := c.store.File(t.Context(), id); err != nil || stored.ChannelID != x {
			t.Fatalf("owner after the holder confirmed = %+v, %v; want %s", stored, err, x)
		}
	})
}

func TestLinkedLocalResolutionKeepsHTTPSURL(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newFileLinkInstance(t, h)
		c := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		id := base.NewFileID()
		const target = "https://objects.example.com/synthetic.bin"
		source := fileSDK(t, a, nil, false)
		if err := source.Handle(channelmodel.ToolFileResolve, func(_ context.Context, call *sdk.Call) error {
			return call.JSON(channelmodel.FileResolveResponse{Items: []channelmodel.FileResolveItem{{Ref: "media://" + string(id), URL: target}}})
		}); err != nil {
			t.Fatal(err)
		}
		runFileSDK(t, a, source)
		x := base.ChannelID(source.ChannelID())
		c.add(t, a, a.admin)
		awaitRemoteChannel(t, c, x, true)
		control, err := c.files.Upload(t.Context(), &model.File{Name: "control.txt"}, strings.NewReader("local upload positive control"))
		if err != nil {
			t.Fatal(err)
		}
		controlPath, err := c.files.LocalPath(t.Context(), control, "media://"+string(control.ID))
		if err != nil {
			t.Fatal(err)
		}
		socket := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(c.home, "run", "channel.sock"))
		}}
		defer socket.CloseIdleConnections()
		for _, phase := range []string{"discovery", "known owner"} {
			t.Run(phase, func(t *testing.T) {
				body := fmt.Sprintf(`{"refs":["media://%s"],"ownerHint":"%s","local":true}`, id, x)
				req, err := http.NewRequestWithContext(t.Context(), "POST", "http://socket/files", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				res, err := (&http.Client{Transport: socket}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != 200 {
					t.Fatalf("socket resolution = %d %s %v", res.StatusCode, data, err)
				}
				tcp := c.request(t, "POST", "/files", "", body, 200)
				for transport, raw := range map[string][]byte{"socket": data, "TCP": tcp} {
					var response struct {
						Data FileResolveResp `json:"data"`
					}
					if err := json.Unmarshal(raw, &response); err != nil {
						t.Fatal(err)
					}
					if len(response.Data.Items) != 1 {
						t.Fatalf("%s resolution: %s", transport, raw)
					}
					item := response.Data.Items[0]
					if item.Ref != "media://"+string(id) || item.URL != target || item.LocalPath != "" || item.Error != "" {
						t.Fatalf("%s resolution: %+v", transport, item)
					}
				}
			})
		}
		c.files.Stop()
		seenControl := false
		for _, dir := range []string{"files", "cache", "backup"} {
			err := filepath.WalkDir(filepath.Join(c.home, dir), func(path string, d os.DirEntry, err error) error {
				if os.IsNotExist(err) {
					return nil
				}
				if err != nil {
					return err
				}
				if path == controlPath {
					seenControl = true
				} else if !d.IsDir() {
					t.Errorf("remote resolution left a file on the reader: %s", path)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if !seenControl {
			t.Fatal("disk observer missed local upload")
		}
		copies, err := c.store.FileStoragesByStatus(t.Context(), id, model.FileStorageStatusSuccess)
		if err != nil || len(copies) != 0 {
			t.Fatalf("remote replicas: %+v %v", copies, err)
		}
	})
}
