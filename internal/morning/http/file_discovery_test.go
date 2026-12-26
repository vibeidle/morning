package http

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	channelsvc "github.com/vibeidle/morning/internal/morning/service/channel"
	filesvc "github.com/vibeidle/morning/internal/morning/service/file"
	sdk "github.com/vibeidle/morning/pkg/channel"
	sdkmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type fileRegistrationAllowed struct{}

func (fileRegistrationAllowed) ChannelAccess(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture-key", ChannelAccess: true}, nil
}

// TestFirstGETDiscoversOwner covers discovery before any POST resolution or saved file row.
func TestFirstGETDiscoversOwner(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelsvc.New(4, channelsvc.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { channels.Close() })
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := filesvc.New(store, objects, nil, nil, "")
		files.SetResolver(channels, "", time.Second)
		service := testService(t, "morning_session")
		service.files = files
		service.channels = channels
		channels.SetHandler(service.Handler())
		server := httptest.NewServer(service.Handler())
		defer server.Close()
		ids := []string{string(base.NewFileID()), string(base.NewFileID())}
		owns := func(raw string) bool {
			ref, err := mediaref.Parse(raw)
			return err == nil && (ref.FileID == ids[0] || ref.FileID == ids[1])
		}
		source, err := sdk.New(sdk.Config{MorningURL: server.URL, Key: "synthetic", Info: sdkmodel.Info{ChannelType: "fixture", AccountID: "first-get"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := source.Handle(sdkmodel.ToolFileResolve, func(_ context.Context, call *sdk.Call) error {
			var request sdkmodel.FileResolveRequest
			if err := json.Unmarshal(call.Arguments, &request); err != nil {
				return err
			}
			result := sdkmodel.FileResolveResponse{Items: make([]sdkmodel.FileResolveItem, len(request.Refs))}
			for i, raw := range request.Refs {
				result.Items[i].Ref = raw
				if !owns(raw) {
					result.Items[i].Error = "not_found"
				}
			}
			return call.JSON(result)
		}); err != nil {
			t.Fatal(err)
		}
		if err := source.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !owns("media://" + strings.TrimPrefix(r.URL.Path, "/files/")) {
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, "sample.txt", time.Time{}, strings.NewReader("abcdef"))
		})); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- source.Run(ctx) }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		timeout := time.NewTimer(2 * time.Second)
		defer timeout.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for !channels.IsOnline(base.ChannelID(source.ChannelID())) {
			select {
			case <-timeout.C:
				t.Fatal("source did not become ready")
			case <-tick.C:
			}
		}
		dir, err := os.MkdirTemp("", "fg-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		socket := filepath.Join(dir, "s")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		localServer := &http.Server{Handler: service.Handler(), ConnContext: func(ctx context.Context, _ net.Conn) context.Context { return auth.LocalContext(ctx) }}
		go localServer.Serve(listener)
		defer localServer.Close()
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}
		defer transport.CloseIdleConnections()
		for i, entry := range []struct {
			name, origin string
			client       *http.Client
		}{{"HTTP", server.URL, server.Client()}, {"socket", "http://socket", &http.Client{Transport: transport}}} {
			t.Run(entry.name, func(t *testing.T) {
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, entry.origin+"/files/"+ids[i]+".txt", nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Range", "bytes=1-3")
				response, err := entry.client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				data, err := io.ReadAll(response.Body)
				if err != nil || response.StatusCode != 206 || string(data) != "bcd" || response.Header.Get("Content-Range") != "bytes 1-3/6" {
					t.Fatalf("first GET discovery: status=%d body=%q headers=%v err=%v", response.StatusCode, data, response.Header, err)
				}
			})
		}
	})
}
