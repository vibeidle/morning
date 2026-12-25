package http

import (
	"context"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	sdk "github.com/vibeidle/morning/pkg/channel"
	sdkmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// TestResolveFilesRequest verifies the item limit, result order, and address-based rate limiting of public POST /files.
func TestResolveFilesRequest(t *testing.T) {
	t.Parallel()
	s := &Service{files: file.New(channeltest.Store(t), nil, nil, nil, ""), resolveLimit: newIPLimiter(resolveRate, resolveBurst)}
	router := gin.New()
	router.POST("/files", s.handleResolveFiles)
	post := func(remote, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/files", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	refs := func(n int) string {
		items := make([]string, n)
		for i := range items {
			items[i] = `"https://a.example/` + string(rune('a'+i%26)) + `"`
		}
		return `{"refs":[` + strings.Join(items, ",") + `]}`
	}

	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"refs":[]}`, 400},
		{`{}`, 400},
		{refs(101), 400},
		{refs(100), 200},
	} {
		if w := post("192.0.2.1:1", tc.body); w.Code != tc.status {
			t.Fatalf("body len %d: status=%d %s", len(tc.body), w.Code, w.Body)
		}
	}

	w := post("192.0.2.2:1", `{"refs":["https://b.example/2","media://bad","https://b.example/1","ftp://x/y"]}`)
	var got struct {
		Code string          `json:"code"`
		Data FileResolveResp `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Code != "ok" {
		t.Fatalf("status=%d %s %v", w.Code, w.Body, err)
	}
	want := []FileResolveItem{
		{Ref: "https://b.example/2", URL: "https://b.example/2"},
		{Ref: "media://bad", Error: "invalid"},
		{Ref: "https://b.example/1", URL: "https://b.example/1"},
		{Ref: "ftp://x/y", Error: "invalid"},
	}
	if len(got.Data.Items) != len(want) {
		t.Fatalf("items: %+v", got.Data.Items)
	}
	for i := range want {
		if got.Data.Items[i] != want[i] {
			t.Fatalf("item %d: %+v want %+v", i, got.Data.Items[i], want[i])
		}
	}

	now := time.Unix(1_700_000_000, 0)
	s.resolveLimit.now = func() time.Time { return now }
	body := `{"refs":["https://c.example/x"]}`
	for i := range resolveBurst {
		if w := post("192.0.2.3:1", body); w.Code != 200 {
			t.Fatalf("request %d limited early: %d", i, w.Code)
		}
	}
	if w := post("192.0.2.3:2", body); w.Code != 429 || !strings.Contains(w.Body.String(), `"code":"common.resource_exhausted"`) {
		t.Fatalf("burst not limited: %d %s", w.Code, w.Body)
	}
	if w := post("192.0.2.4:1", body); w.Code != 200 {
		t.Fatalf("other address limited: %d", w.Code)
	}
	now = now.Add(time.Second)
	if w := post("192.0.2.3:1", body); w.Code != 200 {
		t.Fatalf("tokens not refilled: %d", w.Code)
	}
}

func TestResolveFilesChannelOpenFileAndSocketRelative(t *testing.T) {
	t.Parallel()
	store := channeltest.Store(t)
	home := t.TempDir()
	objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{
		{ID: "local", Type: "local", Config: map[string]any{"base_path": filepath.Join(home, "files")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	files := file.New(store, objects, nil, nil, "")
	if err := files.Initialize(t.Context(), home); err != nil {
		t.Fatal(err)
	}
	files.SetResolver(nil, "", time.Second)
	files.SetPublicURL(func() string { return "http://10.0.0.23:5031" })

	uploaded, err := files.Upload(t.Context(), &model.File{Name: "clip.txt", MimeType: "text/plain"}, strings.NewReader("synthetic-payload"))
	if err != nil {
		t.Fatal(err)
	}
	ref := "media://" + string(uploaded.ID)
	wantRel := "/files/" + string(uploaded.ID)

	svc := testService(t, "morning_session")
	svc.files = files

	tcp := httptest.NewServer(svc.Handler())
	defer tcp.Close()

	sockDir, err := os.MkdirTemp("", "mr-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	socketPath := filepath.Join(sockDir, "channel.sock")
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	sockServer := &http.Server{
		Handler: svc.Handler(),
		ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			return auth.LocalContext(context.WithValue(ctx, channelSocketKey{}, true))
		},
	}
	go sockServer.Serve(ln)
	defer sockServer.Close()

	sockTransport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}}
	defer sockTransport.CloseIdleConnections()
	sockHTTP := &http.Client{Transport: sockTransport}

	resolveItem := func(client *http.Client, targetURL, rawRef string, headers map[string]string) FileResolveItem {
		t.Helper()
		payload, _ := json.Marshal(FileResolveReq{Refs: []string{rawRef}})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, targetURL, strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Code string          `json:"code"`
			Data FileResolveResp `json:"data"`
		}
		if err := json.UnmarshalRead(resp.Body, &out); err != nil || resp.StatusCode != 200 || len(out.Data.Items) != 1 {
			t.Fatalf("POST %s: status=%d err=%v out=%+v", targetURL, resp.StatusCode, err, out)
		}
		return out.Data.Items[0]
	}

	openViaSDK := func(morningURL string) {
		t.Helper()
		ch, err := sdk.New(sdk.Config{MorningURL: morningURL, Info: sdkmodel.Info{ChannelType: "mock", AccountID: "acc"}})
		if err != nil {
			t.Fatal(err)
		}
		body, mime, err := ch.OpenFile(t.Context(), ref, nil)
		if err != nil {
			t.Fatalf("OpenFile(%s): %v", morningURL, err)
		}
		defer body.Close()
		data, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "synthetic-payload" || !strings.HasPrefix(mime, "text/plain") {
			t.Fatalf("OpenFile(%s): got %q (%q)", morningURL, data, mime)
		}
	}

	if got := resolveItem(sockHTTP, "http://morning.internal/files", ref, nil); got.URL != wantRel || got.Error != "" {
		t.Fatalf("socket resolve without MORNING_PUBLIC_URL = %+v, want %q", got, wantRel)
	}
	if got := resolveItem(tcp.Client(), tcp.URL+"/files", ref, nil); got.URL != wantRel || got.Error != "" {
		t.Fatalf("tcp resolve without MORNING_PUBLIC_URL = %+v, want %q", got, wantRel)
	}
	openViaSDK("unix://" + socketPath)
	openViaSDK(tcp.URL)

	downloadURL, err := files.DownloadURL(t.Context(), uploaded.ID, 300)
	if err != nil || downloadURL != "http://10.0.0.23:5031"+wantRel {
		t.Fatalf("DownloadURL = %q err=%v", downloadURL, err)
	}

	const externalURL = "https://cdn.example.test/asset.png"
	for _, explicitOrigin := range []string{"http://10.0.0.23:5031", "https://morning.example.test"} {
		files.SetResolver(nil, explicitOrigin, time.Second)
		if got := resolveItem(sockHTTP, "http://morning.internal/files", ref, nil); got.URL != wantRel || got.Error != "" {
			t.Fatalf("socket resolve with explicit %s = %+v, want %q", explicitOrigin, got, wantRel)
		}
		if got := resolveItem(sockHTTP, "http://morning.internal/files", externalURL, nil); got.URL != externalURL || got.Error != "" {
			t.Fatalf("socket external URL with explicit %s = %+v, want %q", explicitOrigin, got, externalURL)
		}
		openViaSDK("unix://" + socketPath)

		forged := map[string]string{"X-Forwarded-For": "127.0.0.1", "X-Real-IP": "127.0.0.1"}
		if got := resolveItem(tcp.Client(), tcp.URL+"/files", ref, forged); got.URL != explicitOrigin+wantRel || got.Error != "" {
			t.Fatalf("tcp resolve with explicit %s = %+v, want %q", explicitOrigin, got, explicitOrigin+wantRel)
		}
	}
}
