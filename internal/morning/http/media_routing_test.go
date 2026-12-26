package http

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
)

const routingFile = "file_0000000000e008000000000000"

// fileSource simulates Channel /files: record the received path, query, and headers, and return redirects according to the query.
type fileSource struct {
	name string
	seen chan *http.Request
}

func (m fileSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: m.name}, nil
}

func (m fileSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.EscapedPath(), "/files/"+routingFile) {
		http.NotFound(w, r)
		return
	}
	select {
	case m.seen <- r.Clone(context.Background()):
	default:
	}
	w.Header().Set("Set-Cookie", "leak=1")
	switch r.URL.Query().Get("mode") {
	case "redirect":
		w.Header().Set("Location", "https://objects.example.com/"+routingFile)
		w.WriteHeader(http.StatusFound)
		return
	case "bad-redirect":
		w.Header().Set("Location", "http://127.0.0.1/private")
		w.WriteHeader(http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(m.name))
}

func TestChannelFileRouting(t *testing.T) {
	t.Parallel()
	store := channeltest.Store(t)
	channels, err := channel.New(4, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer channels.Close()
	s := testService(t, "morning_session")
	s.channels, s.callTimeout = channels, 5*time.Second
	objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
	if err != nil {
		t.Fatal(err)
	}
	files := file.New(store, objects, nil, nil, "")
	files.SetResolver(channels, "", time.Second)
	s.files = files
	channels.SetHandler(s.engine)
	seen := make(chan *http.Request, 16)
	var provider model.Channel
	channeltest.Connect(t, channels, fileSource{"provider", seen}, func(_ context.Context, ch model.Channel) (model.Channel, error) { provider = ch; return ch, nil })
	session := channeltest.Connect(t, channels, fileSource{"consumer", nil}, nil)
	client := &http.Client{Transport: session.Transport(), Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	ch := string(provider.ID)
	if err := store.CreateFile(t.Context(), &model.File{ID: base.FileID(routingFile), Role: model.FileRoleKnown, ChannelID: provider.ID, Size: -1}); err != nil {
		t.Fatal(err)
	}
	last := func() *http.Request {
		t.Helper()
		select {
		case r := <-seen:
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("request did not reach Channel")
			return nil
		}
	}

	t.Run("channel uplink file route removed", func(t *testing.T) {
		resp, err := client.Get("http://morning.internal/api/channel/files/" + ch + "/" + routingFile)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 404 && resp.StatusCode != 405 {
			t.Fatal("removed uplink still routed", resp.StatusCode)
		}
		select {
		case r := <-seen:
			t.Fatal("removed uplink reached Channel", r.URL)
		default:
		}
	})

	public := func(method, path string, header http.Header) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, nil)
		maps.Copy(r.Header, header)
		s.Handler().ServeHTTP(w, r)
		return w
	}
	pathBase := "/files/" + routingFile

	t.Run("public access without credentials", func(t *testing.T) {
		for _, suffix := range []string{"", ".jpg", "/medium.jpg?x=1"} {
			w := public("GET", pathBase+suffix, http.Header{"Authorization": {"Bearer secret"}, "Cookie": {"morning_session=x"}})
			r := last()
			if w.Code != 200 || w.Body.String() != "provider" || w.Header().Get("Content-Type") != "image/jpeg" {
				t.Fatal(suffix, w.Code, w.Body.String())
			}
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Fatal("entry credentials forwarded", r.Header)
			}
			if w.Header().Get("Set-Cookie") != "" || w.Header().Get("Content-Security-Policy") != "sandbox" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal("unsafe response headers", w.Header())
			}
		}
	})

	t.Run("range and head", func(t *testing.T) {
		w := public("GET", pathBase, http.Header{"Range": {"bytes=100-"}})
		last()
		if w.Code != 416 {
			t.Fatal("unsatisfiable range", w.Code)
		}
		w = public("GET", pathBase, http.Header{"Range": {"bytes=0-2"}})
		last()
		if w.Code != 206 || w.Body.String() != "pro" || w.Header().Get("Content-Range") != "bytes 0-2/8" {
			t.Fatal("range", w.Code, w.Header(), w.Body.String())
		}
		w = public("GET", pathBase, http.Header{"Range": {"bytes=100-"}})
		if w.Code != 416 || w.Header().Get("Content-Range") != "bytes */8" {
			t.Fatal("cached unsatisfiable range", w.Code, w.Header())
		}
		w = public("HEAD", pathBase+".jpg", nil)
		if r := last(); r.Method != "HEAD" || w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "8" {
			t.Fatal("head", r.Method, w.Code, w.Header())
		}
	})

	t.Run("redirect passthrough", func(t *testing.T) {
		w := public("GET", pathBase+"?mode=redirect", nil)
		last()
		if w.Code != 302 || w.Header().Get("Location") != "https://objects.example.com/"+routingFile || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("redirect", w.Code, w.Header())
		}
		w = public("GET", pathBase+"?mode=bad-redirect", nil)
		last()
		if w.Code != 502 || w.Header().Get("Location") != "" {
			t.Fatal("unsafe redirect forwarded", w.Code, w.Header())
		}
	})

	t.Run("invalid or unknown", func(t *testing.T) {
		for _, path := range []string{"/files/", "/files/" + ch, pathBase + "/a/b", pathBase + "/%2e%2e", "/files/ch_bad/" + routingFile, pathBase + ".jpg/x.png/y"} {
			if w := public("GET", path, nil); w.Code != 400 {
				t.Fatal("accepted", path, w.Code)
			}
		}
		if w := public("GET", "/files/"+ch+"/"+routingFile, nil); w.Code != 400 {
			t.Fatal("unknown Channel", w.Code)
		}
		if w := public("GET", "/files/file_0000000000e008000000000001", nil); w.Code != 404 {
			t.Fatal("unknown file", w.Code)
		}
	})
}
