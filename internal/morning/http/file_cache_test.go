package http

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelsvc "github.com/vibeidle/morning/internal/morning/service/channel"
	filesvc "github.com/vibeidle/morning/internal/morning/service/file"
	sdk "github.com/vibeidle/morning/pkg/channel"
	sdkmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type cacheSource struct{ id string }

func (s cacheSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "fixture", AccountID: s.id}, nil
}
func (s cacheSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/files/"+s.id {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader("synthetic mp4"))
}

// resolve confirms the one file the source holds, which is what lets morning record it as the owner.
func (s cacheSource) resolve(_ context.Context, call *sdk.Call) error {
	var in sdkmodel.FileResolveRequest
	if err := json.Unmarshal(call.Arguments, &in); err != nil {
		return err
	}
	out := sdkmodel.FileResolveResponse{Items: make([]sdkmodel.FileResolveItem, len(in.Refs))}
	for i, ref := range in.Refs {
		out.Items[i] = sdkmodel.FileResolveItem{Ref: ref, Error: "not_found"}
		if ref == "media://"+s.id {
			out.Items[i].Error = ""
		}
	}
	return call.JSON(out)
}

func TestLocalPathRequiresSocket(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelsvc.New(4, channelsvc.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { channels.Close() })
		home := t.TempDir()
		objectDir := filepath.Join(home, "files")
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": objectDir}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := filesvc.New(store, objects, nil, nil, "")
		if err := files.Initialize(t.Context(), home); err != nil {
			t.Fatal(err)
		}
		files.SetResolver(channels, "", time.Second)
		files.Start(t.Context())
		t.Cleanup(files.Stop)
		service := testService(t, "morning_session")
		service.files = files
		service.channels = channels
		fid := string(base.NewFileID())
		ref := "media://" + fid

		tcp := httptest.NewServer(service.Handler())
		defer tcp.Close()
		dir, err := os.MkdirTemp("", "mf-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		socket := filepath.Join(dir, "s")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: service.Handler(), ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			return auth.LocalContext(context.WithValue(ctx, channelSocketKey{}, true))
		}}
		go server.Serve(listener)
		defer server.Close()
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}
		defer transport.CloseIdleConnections()
		local := &http.Client{Transport: transport}
		channels.SetHandler(service.Handler())
		source, err := sdk.New(sdk.Config{MorningURL: "unix://" + socket, Info: sdkmodel.Info{ChannelType: "fixture", AccountID: fid}})
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Files(cacheSource{fid}); err != nil {
			t.Fatal(err)
		}
		if err := source.Handle(sdkmodel.ToolFileResolve, cacheSource{fid}.resolve); err != nil {
			t.Fatal(err)
		}
		lifetime, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- source.Run(lifetime) }()
		stopped := false
		defer func() {
			if !stopped {
				stop()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
		}()
		limit := time.NewTimer(2 * time.Second)
		defer limit.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for source.State().Phase != sdk.PhaseOnline || !channels.IsOnline(base.ChannelID(source.ChannelID())) {
			select {
			case err := <-done:
				stopped = true
				t.Fatal("source stopped", err)
			case <-limit.C:
				t.Fatal("source did not connect")
			case <-tick.C:
			}
		}

		resolve := func(client *http.Client, origin, ref string) FileResolveItem {
			t.Helper()
			body, _ := json.Marshal(FileResolveReq{Refs: []string{ref}, Local: true})
			response, err := client.Post(origin+"/files", "application/json", strings.NewReader(string(body)))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var result struct {
				Data FileResolveResp `json:"data"`
			}
			if err := json.UnmarshalRead(response.Body, &result); err != nil || response.StatusCode != 200 || len(result.Data.Items) != 1 {
				t.Fatal(result, response.StatusCode, err)
			}
			return result.Data.Items[0]
		}
		if got := resolve(tcp.Client(), tcp.URL, ref); got.LocalPath != "" || got.Error != "" {
			t.Fatal("TCP local request", got)
		}
		entries, err := os.ReadDir(filepath.Join(home, "cache"))
		if err != nil || len(entries) != 0 {
			t.Fatal("TCP wrote cache", entries, err)
		}
		if located := resolve(local, "http://socket", ref); located.LocalPath != "" || located.Error != "" || !strings.HasSuffix(located.URL, "/files/"+fid) {
			t.Fatal("unregistered owner produced a local copy", located)
		}
		registered, err := files.Open(t.Context(), ref, base.ChannelID(source.ChannelID()))
		if err != nil {
			t.Fatal(err)
		}
		registered.Body.Close()
		got := resolve(local, "http://socket", ref)
		if got.Error != "" || !filepath.IsAbs(got.LocalPath) || !strings.HasSuffix(got.LocalPath, ".mp4") {
			t.Fatal(got)
		}
		data, err := os.ReadFile(got.LocalPath)
		if err != nil || string(data) != "synthetic mp4" {
			t.Fatal(string(data), err)
		}
		managed, err := files.Upload(t.Context(), &model.File{Name: "stored.mp4"}, strings.NewReader("managed video"))
		if err != nil {
			t.Fatal(err)
		}
		managedPath := resolve(local, "http://socket", "media://"+string(managed.ID)).LocalPath
		if managedPath != filepath.Join(objectDir, managed.ObjectID()) {
			t.Fatalf("managed object copied: %s", managedPath)
		}
		stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		stopped = true
		if reused := resolve(local, "http://socket", ref); reused.LocalPath != got.LocalPath {
			t.Fatal("cache depended on Channel", reused)
		}
		if err := os.Remove(got.LocalPath); err != nil {
			t.Fatal(err)
		}
		if lost := resolve(local, "http://socket", ref); lost.LocalPath != "" || lost.Error != "offline" {
			t.Fatal("returned nonexistent cached path", lost)
		}
	})
}

// zeroBytes supplies the acceptance's 60 MiB without retaining another full copy in memory.
type zeroBytes struct{}

func (zeroBytes) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestManagedFileWriteLimit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := filesvc.New(store, objects, nil, nil, "")
		service := testService(t, "morning_session")
		service.files = files
		upload := func(size int64, body io.Reader) *httptest.ResponseRecorder {
			req := httptest.NewRequest("POST", "/api/v1/fileaction/upload", body)
			req = req.WithContext(auth.LocalContext(req.Context()))
			req.Header.Set("Content-Type", "application/octet-stream")
			req.Header.Set("X-File-Name", "synthetic.bin")
			req.Header.Set("X-File-Size", fmt.Sprint(size))
			w := httptest.NewRecorder()
			service.Handler().ServeHTTP(w, req)
			return w
		}
		good := upload(60<<20, io.LimitReader(zeroBytes{}, 60<<20))
		if good.Code != 200 {
			t.Fatal(good.Code, good.Body.String())
		}
		rows, total, err := files.List(t.Context(), model.FileFilter{}, model.Page{})
		if err != nil || total != 1 || rows[0].Size != 60<<20 {
			t.Fatal(rows, total, err)
		}
		bad := upload((2<<30)+1, strings.NewReader("refused before body"))
		if bad.Code != http.StatusRequestEntityTooLarge || !strings.Contains(bad.Body.String(), `"code":"file.too_large"`) || !strings.Contains(bad.Body.String(), `"maxBytes":2147483648`) {
			t.Fatal(bad.Code, bad.Body.String())
		}
	})
}

func TestAnonymousDiscoveryBudgetIsSeparate(t *testing.T) {
	t.Parallel()
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "synthetic"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{auth: authentication, fileLookupWait: 120 * time.Millisecond}
	admitFor := func(authenticated bool) model.FileDiscoveryAdmission {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/files/file_0000000000e008000000000000", nil)
		if authenticated {
			c.Request.Header.Set("Authorization", "Bearer synthetic")
		}
		return service.fileLookupAdmission(c)
	}
	var releases []func()
	for range 8 {
		release, err := admitFor(false)(t.Context())
		if err != nil {
			t.Fatalf("limited before capacity: %v", err)
		}
		releases = append(releases, release)
	}
	authRelease, err := admitFor(true)(t.Context())
	if err != nil {
		t.Fatalf("authenticated discovery shared anonymous budget: %v", err)
	}
	authRelease()
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := admitFor(false)(cancelCtx); err == nil {
		t.Fatal("canceled caller acquired saturated slot")
	}
	start := time.Now()
	if _, err := admitFor(false)(t.Context()); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("anonymous overload err = %v, want ErrUnavailable", err)
	}
	if elapsed := time.Since(start); elapsed < 80*time.Millisecond {
		t.Fatalf("saturated gate returned too fast (%v); expected bounded wait", elapsed)
	}
	for _, release := range releases {
		release()
	}
	if release, err := admitFor(false)(t.Context()); err != nil {
		t.Fatalf("budget did not recover: %v", err)
	} else {
		release()
	}
}

type blockingDiscoveryChannels struct {
	entered chan struct{}
	release chan struct{}
	inCall  atomic.Int32
}

func (b *blockingDiscoveryChannels) ResolveFiles(context.Context, base.ChannelID, []mediaref.Reference) ([]model.FileAddress, error) {
	return nil, errors.ErrUnavailable
}

func (b *blockingDiscoveryChannels) DiscoverFiles(ctx context.Context, refs []mediaref.Reference, _ base.ChannelID) ([]model.FileOwner, error) {
	b.inCall.Add(1)
	defer b.inCall.Add(-1)
	select {
	case b.entered <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out := make([]model.FileOwner, len(refs))
	for i := range out {
		out[i].Error = model.FileErrorNotFound
	}
	return out, nil
}

func (b *blockingDiscoveryChannels) GetFile(context.Context, base.ChannelID, string, mediaref.Reference, http.Header) (*http.Response, error) {
	return nil, errors.ErrNotFound
}

func (b *blockingDiscoveryChannels) OpenFile(context.Context, base.ChannelID, mediaref.Reference) (*http.Response, error) {
	return nil, errors.ErrNotFound
}

func (b *blockingDiscoveryChannels) LocalFile(context.Context, string) (string, int64, string, error) {
	return "", 0, "", errors.ErrNotFound
}

func TestAnonymousKnownFilesBypassGateAndDiscoveryWaitsBefore503(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		st, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": filepath.Join(t.TempDir(), "objects")}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := filesvc.New(store, st, nil, nil, "")
		if err := files.Initialize(ctx, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		discovery := &blockingDiscoveryChannels{
			entered: make(chan struct{}, 32),
			release: make(chan struct{}),
		}
		files.SetResolver(discovery, "", 5*time.Second)

		known, err := files.Upload(ctx, &model.File{
			Name:     "photo.png",
			MimeType: "image/png",
			Size:     int64(len("known-image-bytes")),
		}, strings.NewReader("known-image-bytes"))
		if err != nil {
			t.Fatal(err)
		}

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{
			auth:           authentication,
			files:          files,
			fileLookupWait: 250 * time.Millisecond,
		}
		gin.SetMode(gin.TestMode)
		router := gin.New()
		router.GET("/files/*path", svc.handlePublicFile)
		server := httptest.NewServer(router)
		t.Cleanup(server.Close)

		var satWG sync.WaitGroup
		for range 8 {
			unknownID := base.NewFileID()
			satWG.Go(func() {
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/files/"+string(unknownID), nil)
				req.Header.Set("Origin", "null")
				resp, err := server.Client().Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
			})
		}
		for range 8 {
			select {
			case <-discovery.entered:
			case <-time.After(3 * time.Second):
				t.Fatalf("timed out waiting for 8 discovery slots to saturate (inCall=%d)", discovery.inCall.Load())
			}
		}

		const knownConcurrency = 50
		statuses := make([]int, knownConcurrency)
		var knownWG sync.WaitGroup
		for i := range knownConcurrency {
			knownWG.Go(func() {
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/files/"+string(known.ID), nil)
				req.Header.Set("Origin", "null")
				resp, err := server.Client().Do(req)
				if err != nil {
					return
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if string(body) == "known-image-bytes" {
					statuses[i] = resp.StatusCode
				}
			})
		}
		knownWG.Wait()
		for i, code := range statuses {
			if code != http.StatusOK {
				t.Fatalf("known file request %d = %d while discovery saturated, want 200 (0 x 503)", i, code)
			}
		}

		start := time.Now()
		req9, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/files/"+string(base.NewFileID()), nil)
		req9.Header.Set("Origin", "null")
		resp9, err := server.Client().Do(req9)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp9.Body)
		resp9.Body.Close()
		elapsed := time.Since(start)
		if resp9.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("9th unknown lookup status = %d, want 503", resp9.StatusCode)
		}
		if elapsed < 180*time.Millisecond {
			t.Fatalf("9th unknown lookup failed too fast (%v); expected wait before 503", elapsed)
		}

		var waitedStatus atomic.Int32
		var waitWG sync.WaitGroup
		waitWG.Go(func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/files/"+string(base.NewFileID()), nil)
			req.Header.Set("Origin", "null")
			resp, err := server.Client().Do(req)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			waitedStatus.Store(int32(resp.StatusCode))
		})
		time.Sleep(60 * time.Millisecond)
		close(discovery.release)
		waitWG.Wait()
		satWG.Wait()
		if got := waitedStatus.Load(); got != http.StatusNotFound {
			t.Fatalf("waiting lookup after slot release status = %d, want 404 (not 503)", got)
		}
	})
}
