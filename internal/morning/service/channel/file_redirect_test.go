package channel_test

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	filesvc "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type redirectTransport struct {
	http.RoundTripper
	target *url.URL
}

func (t redirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL = r.URL.Clone()
	r.URL.Host = t.target.Host
	return t.RoundTripper.RoundTrip(r)
}

type redirectSource struct{ target, id string }

func (s redirectSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "fixture", AccountID: s.id}, nil
}

// ToolNames declares file.resolve so the source confirms its file; a redirect answer to HEAD alone is not ownership.
func (s redirectSource) ToolNames() []string { return []string{channelclient.ToolFileResolve} }

func (s redirectSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/call" {
		var call channelclient.ToolRequest
		var req channelclient.FileResolveReq
		if json.UnmarshalRead(r.Body, &call) != nil || json.Unmarshal(call.Arguments, &req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		items := make([]channelclient.FileResolveItem, len(req.Refs))
		for i, ref := range req.Refs {
			items[i] = channelclient.FileResolveItem{Ref: ref, Error: model.FileErrorNotFound}
			if ref == "media://"+s.id {
				items[i].Error = ""
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, map[string]any{"code": "ok", "data": channelclient.FileResolveResp{Items: items}})
		return
	}
	w.Header().Set("Location", s.target)
	w.WriteHeader(302)
}

func TestRedirectPassesThroughAndLocalPathFollows(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		seen := make(chan struct{}, 4)
		object := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("redirect received credential")
			}
			seen <- struct{}{}
			w.Header().Set("Content-Type", "video/mp4")
			io.WriteString(w, "redirected video")
		}))
		defer object.Close()
		target, _ := url.Parse(object.URL)
		client := object.Client()
		client.Transport = redirectTransport{client.Transport, target}
		service.UseFileRedirectClientForTest(t, client)
		for _, kind := range []string{"local", "s3"} {
			t.Run(kind, func(t *testing.T) {
				channels, err := service.New(2, service.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer channels.Close()
				id := string(base.NewFileID())
				location := "https://objects.example.test/" + id + "?signature=temporary"
				channeltest.Connect(t, channels, redirectSource{location, id}, nil)
				cfg := map[string]any{"base_path": t.TempDir()}
				if kind == "s3" {
					cfg = map[string]any{"bucket_name": "test", "region": "test", "endpoint": object.URL, "access_key": "synthetic", "secret_key": "synthetic", "use_path_style": true}
				}
				objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "target", Type: kind, Config: cfg}}})
				if err != nil {
					t.Fatal(err)
				}
				files := filesvc.New(store, objects, nil, nil, "")
				if err := files.Initialize(t.Context(), t.TempDir()); err != nil {
					t.Fatal(err)
				}
				files.SetResolver(channels, "", time.Second)
				files.Start(t.Context())
				defer files.Stop()
				raw := "media://" + id
				sources, err := channels.ListChannels(t.Context(), model.Page{Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				i := slices.IndexFunc(sources, func(c model.Channel) bool { return c.AccountID == id })
				if i < 0 {
					t.Fatal("source Channel missing", sources)
				}
				row, err := files.Lookup(t.Context(), raw, sources[i].ID)
				if err != nil {
					t.Fatal(err)
				}
				ref, _ := mediaref.Parse(raw)
				response, err := files.ReadChannel(t.Context(), row, "GET", ref, nil)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != 302 || response.Header.Get("Location") != location {
					t.Fatal("redirect changed", response)
				}
				select {
				case <-seen:
					t.Fatal("ordinary read followed redirect")
				default:
				}
				path, err := files.LocalPath(t.Context(), row, raw)
				if err != nil || !strings.HasSuffix(path, ".mp4") {
					t.Fatal(path, err)
				}
				data, err := os.ReadFile(path)
				if err != nil || string(data) != "redirected video" {
					t.Fatal(string(data), err)
				}
				select {
				case <-seen:
				default:
					t.Fatal("local request did not fetch redirect")
				}
				row, err = store.File(t.Context(), row.ID)
				if err != nil || row.Role != model.FileRoleKnown || row.URL != "" {
					t.Fatal("redirect or managed ownership persisted", row, err)
				}
			})
		}
	})
}
