package desktop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/egoist/mygo"

	"github.com/vibeidle/morning/internal/desktop/locales"
)

func TestWebBridgeForwardsDownloadNoticeThroughExistingEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	notices := make(chan webDownloadNotice, 1)
	notices <- webDownloadNotice{Type: "mygo:download", Message: "Downloaded report.pdf", Action: "Show in Finder", Path: "/tmp/Downloads/report.pdf"}
	frames := make(chan string)
	var received []webDownloadNotice
	forwarded := forwardWebEventFrames(ctx, notices, frames, func(frame string) error {
		var notice webDownloadNotice
		if err := json.Unmarshal([]byte(frame), &notice); err != nil {
			return err
		}
		received = append(received, notice)
		cancel()
		return nil
	})
	if !forwarded || len(received) != 1 || received[0].Type != "mygo:download" || received[0].Action != "Show in Finder" || received[0].Path != "/tmp/Downloads/report.pdf" {
		t.Fatalf("download notification frames = %+v, finished=%v", received, forwarded)
	}
}

func TestWebBridgeAppWindowOrigin(t *testing.T) {
	for _, sample := range []struct {
		url string
		ok  bool
	}{
		{webPreviewOrigin + "/admin/system", true},
		{"http://localhost/admin/system", false},
		{"mygo://evil/admin/system", false},
		{"mygo://localhost.evil/admin/system", false},
		{"mygo://user@localhost/admin/system", false},
		{"mygo://localhost:1234/admin/system", false},
	} {
		if got := trustedWebBridgePage(sample.url); got != sample.ok {
			t.Errorf("trustedWebBridgePage(%q) = %v, want %v", sample.url, got, sample.ok)
		}
	}
}

func TestWebBridgeOpenAPIDocs(t *testing.T) {
	t.Run("rejects a caller without a trusted page", func(t *testing.T) {
		opened := false
		bridge := &WebBridge{
			browserAddress: func(context.Context) (string, error) {
				t.Fatal("untrusted caller requested the browser address")
				return "", nil
			},
			openBrowser: func(string) error {
				opened = true
				return nil
			},
		}
		if err := bridge.OpenAPIDocs(t.Context()); err == nil {
			t.Fatal("OpenAPIDocs accepted a caller without a page")
		}
		if opened {
			t.Fatal("OpenAPIDocs opened a browser for an untrusted caller")
		}
	})

	for _, sample := range []struct {
		name    string
		address WebBrowserAddress
		wantErr string
	}{
		{name: "address lookup error", address: WebBrowserAddress{Error: "browser address lookup failed"}, wantErr: "browser address lookup failed"},
		{name: "missing address", address: WebBrowserAddress{}, wantErr: "browser address is unavailable"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			opened := false
			err := openAPIDocs(sample.address, func(string) error {
				opened = true
				return nil
			})
			if err == nil || err.Error() != sample.wantErr {
				t.Fatalf("openAPIDocs() error = %v, want %q", err, sample.wantErr)
			}
			if opened {
				t.Fatal("openAPIDocs opened a browser without an address")
			}
		})
	}

	t.Run("opens the loopback documentation URL", func(t *testing.T) {
		var openedURL string
		err := openAPIDocs(WebBrowserAddress{Address: "http://127.0.0.1:38127/"}, func(address string) error {
			openedURL = address
			return nil
		})
		if err != nil {
			t.Fatalf("openAPIDocs() error = %v", err)
		}
		if openedURL != "http://127.0.0.1:38127/docs" {
			t.Fatalf("openBrowser URL = %q, want http://127.0.0.1:38127/docs", openedURL)
		}
	})
}

func TestWebDownloadPathStaysInsideDownloads(t *testing.T) {
	downloads := filepath.Join(t.TempDir(), "Downloads")
	for _, sample := range []struct {
		path string
		want bool
	}{
		{filepath.Join(downloads, "report.pdf"), true},
		{filepath.Join(downloads, "nested", "report.pdf"), true},
		{filepath.Join(filepath.Dir(downloads), "secret.txt"), false},
		{downloads, false},
	} {
		_, err := webDownloadPath(downloads, sample.path)
		if (err == nil) != sample.want {
			t.Errorf("webDownloadPath(%q) error = %v, want allowed=%v", sample.path, err, sample.want)
		}
	}
}

func TestWebBridgeShowItemInFolder(t *testing.T) {
	t.Parallel()
	downloads := filepath.Join(t.TempDir(), "Downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(downloads, "report.pdf")
	if err := os.WriteFile(existing, []byte("pdf"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("rejects untrusted caller", func(t *testing.T) {
		called := false
		bridge := &WebBridge{
			downloadsDir: func() (string, error) { return downloads, nil },
			revealItem: func(string) error {
				called = true
				return nil
			},
		}
		if err := bridge.ShowItemInFolder(t.Context(), existing); err == nil {
			t.Fatal("ShowItemInFolder accepted untrusted caller")
		}
		if called {
			t.Fatal("untrusted caller reached revealItem")
		}
	})

	t.Run("rejects path outside Downloads", func(t *testing.T) {
		called := false
		bridge := &WebBridge{
			downloadsDir: func() (string, error) { return downloads, nil },
			revealItem: func(string) error {
				called = true
				return nil
			},
		}
		outside := filepath.Join(filepath.Dir(downloads), "secret.txt")
		if err := bridge.showItemInFolder(outside); err == nil {
			t.Fatal("showItemInFolder accepted path outside Downloads")
		}
		if called {
			t.Fatal("outside path reached revealItem")
		}
	})

	t.Run("propagates error when reveal fails or item is missing", func(t *testing.T) {
		missing := filepath.Join(downloads, "deleted.pdf")
		var gotPath string
		bridge := &WebBridge{
			downloadsDir: func() (string, error) { return downloads, nil },
			revealItem: func(target string) error {
				gotPath = target
				_, err := os.Lstat(target)
				return err
			},
		}
		err := bridge.showItemInFolder(missing)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("showItemInFolder(missing) error = %v, want os.ErrNotExist", err)
		}
		if gotPath != missing {
			t.Fatalf("revealItem path = %q, want %q", gotPath, missing)
		}
	})

	t.Run("reveals existing item inside Downloads", func(t *testing.T) {
		var gotPath string
		bridge := &WebBridge{
			downloadsDir: func() (string, error) { return downloads, nil },
			revealItem: func(target string) error {
				gotPath = target
				return nil
			},
		}
		if err := bridge.showItemInFolder(existing); err != nil {
			t.Fatalf("showItemInFolder(existing) error = %v", err)
		}
		if gotPath != existing {
			t.Fatalf("revealItem path = %q, want %q", gotPath, existing)
		}
	})
}

func TestWebBridgeEventsDialsLocalSocket(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "morning-944-events-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	if err := os.MkdirAll(filepath.Join(home, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(home, "run", "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connected := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/events" || r.Header.Get("Origin") != "http://socket" {
			http.Error(w, "unexpected event handshake", http.StatusBadRequest)
			return
		}
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		close(connected)
		_ = connection.Write(r.Context(), websocket.MessageText, []byte("probe-event"))
		_ = connection.Close(websocket.StatusNormalClosure, "done")
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		<-done
	}()

	client := socketClient(home)
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	connection, _, err := dialWebEvents(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.CloseNow()
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, message, err := connection.Read(ctx)
	if err != nil || string(message) != "probe-event" {
		t.Fatalf("event frame = %q, %v", message, err)
	}
}

func TestWebBridgeEventsEmitsCloseAndReopenOnOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = connection.Close(websocket.StatusGoingAway, "service stopped")
	}))
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	var mu sync.Mutex
	attempt := 0
	var frames []string
	reopened := make(chan struct{})
	dial := func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		mu.Lock()
		attempt++
		current := attempt
		mu.Unlock()
		if current == 2 {
			return nil, nil, fmt.Errorf("service unavailable")
		}
		return websocket.Dial(ctx, wsURL, nil)
	}
	send := func(frame string) error {
		mu.Lock()
		frames = append(frames, frame)
		count := len(frames)
		mu.Unlock()
		if count == 3 {
			close(reopened)
			cancel()
		}
		return nil
	}
	if err := streamWebEvents(ctx, dial, make(chan webDownloadNotice), send, 10*time.Millisecond, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reopened:
	default:
		t.Fatalf("event stream did not reopen after outage; got %v", frames)
	}
	want := []string{`{"type":"mygo:open"}`, `{"type":"mygo:close"}`, `{"type":"mygo:open"}`}
	if !slices.Equal(frames, want) {
		t.Fatalf("bridge event transitions = %v, want %v", frames, want)
	}
}

// TestStreamWebEventsExitsReadGoroutineBeforeReturn verifies that a failed send while outer ctx stays live
// still cancels the per-connection read context and waits for the reader goroutine to exit before returning.
func TestStreamWebEventsExitsReadGoroutineBeforeReturn(t *testing.T) {
	framesSent := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer connection.CloseNow()
		_ = connection.Write(r.Context(), websocket.MessageText, []byte(`{"type":"event-1"}`))
		_ = connection.Write(r.Context(), websocket.MessageText, []byte(`{"type":"event-2"}`))
		close(framesSent)
		<-r.Context().Done()
	}))
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	dial := func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, wsURL, nil)
	}
	send := func(frame string) error {
		if frame == `{"type":"mygo:open"}` {
			return nil
		}
		if frame == `{"type":"event-1"}` {
			<-framesSent
			time.Sleep(25 * time.Millisecond)
		}
		return fmt.Errorf("channel closed")
	}

	if err := streamWebEvents(ctx, dial, make(chan webDownloadNotice), send, 10*time.Millisecond, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 1<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])
	if strings.Contains(stacks, "desktop.streamWebEvents.func") {
		t.Fatalf("streamWebEvents returned with leaked reader goroutine still alive:\n%s", stacks)
	}
}

func TestWebBridgeSetLocaleRestartPolicy(t *testing.T) {
	t.Parallel()

	t.Run("cancel keeps current language and does not save or restart", func(t *testing.T) {
		var promptLocale string
		var leaveChecked, saved, liveCalled, restarted bool
		bridge := &WebBridge{
			chosenLocale:       func() string { return "zh-Hans" },
			currentLocale:      func() string { return "zh-Hans" },
			preferredLanguages: func() []string { return []string{"zh-Hans-CN"} },
			confirmLocaleRestart: func(_ *mygo.Window, locale string) bool {
				promptLocale = locale
				return false
			},
			allowLocaleLeave: func(context.Context, *mygo.Page) bool { leaveChecked = true; return true },
			saveLocaleChoice: func(string) { saved = true },
			setLocaleLive:    func(string) { liveCalled = true },
			requestRestart:   func() { restarted = true },
		}
		if err := bridge.setLocaleForCaller(t.Context(), nil, nil, "en"); err != nil {
			t.Fatal(err)
		}
		if promptLocale != "zh-Hans" {
			t.Errorf("confirm prompt locale = %q, want current %q", promptLocale, "zh-Hans")
		}
		if leaveChecked || saved || liveCalled || restarted {
			t.Fatalf("cancel side effects: leaveChecked=%v saved=%v live=%v restarted=%v", leaveChecked, saved, liveCalled, restarted)
		}
	})

	t.Run("keep editing in leave guard keeps current language and does not save or restart", func(t *testing.T) {
		var saved, liveCalled, restarted bool
		bridge := &WebBridge{
			chosenLocale:         func() string { return "en" },
			currentLocale:        func() string { return "en" },
			preferredLanguages:   func() []string { return []string{"zh-Hans-CN"} },
			confirmLocaleRestart: func(*mygo.Window, string) bool { return true },
			allowLocaleLeave:     func(context.Context, *mygo.Page) bool { return false },
			saveLocaleChoice:     func(string) { saved = true },
			setLocaleLive:        func(string) { liveCalled = true },
			requestRestart:       func() { restarted = true },
		}
		if err := bridge.setLocaleForCaller(t.Context(), nil, nil, "zh-Hans"); err != nil {
			t.Fatal(err)
		}
		if saved || liveCalled || restarted {
			t.Fatalf("keep-editing side effects: saved=%v live=%v restarted=%v", saved, liveCalled, restarted)
		}
	})

	t.Run("restart now saves without live relabel and requests restart", func(t *testing.T) {
		var savedTag string
		var events []string
		var liveCalled bool
		bridge := &WebBridge{
			chosenLocale:       func() string { return "" },
			currentLocale:      func() string { return "zh-Hans" },
			preferredLanguages: func() []string { return []string{"zh-Hans-CN"} },
			confirmLocaleRestart: func(_ *mygo.Window, locale string) bool {
				events = append(events, "confirm:"+locale)
				return true
			},
			allowLocaleLeave: func(context.Context, *mygo.Page) bool {
				events = append(events, "leave")
				return true
			},
			saveLocaleChoice: func(tag string) {
				savedTag = tag
				events = append(events, "save:"+tag)
			},
			setLocaleLive: func(string) { liveCalled = true },
			requestRestart: func() {
				events = append(events, "restart")
			},
		}
		if err := bridge.setLocaleForCaller(t.Context(), nil, nil, "en"); err != nil {
			t.Fatal(err)
		}
		wantEvents := []string{"confirm:zh-Hans", "leave", "save:en", "restart"}
		if savedTag != "en" || liveCalled || len(events) != len(wantEvents) {
			t.Fatalf("savedTag=%q live=%v events=%q, want %q", savedTag, liveCalled, events, wantEvents)
		}
		for i, want := range wantEvents {
			if events[i] != want {
				t.Fatalf("events[%d] = %q, want %q (all=%q)", i, events[i], want, events)
			}
		}
	})

	t.Run("follow system switching to opposite effective language prompts and saves empty choice", func(t *testing.T) {
		var promptLocale, savedTag string
		var restarted bool
		bridge := &WebBridge{
			chosenLocale:       func() string { return "en" },
			currentLocale:      func() string { return "en" },
			preferredLanguages: func() []string { return []string{"zh-Hans-CN"} },
			confirmLocaleRestart: func(_ *mygo.Window, locale string) bool {
				promptLocale = locale
				return true
			},
			allowLocaleLeave: func(context.Context, *mygo.Page) bool { return true },
			saveLocaleChoice: func(tag string) { savedTag = tag },
			requestRestart:   func() { restarted = true },
		}
		if err := bridge.setLocaleForCaller(t.Context(), nil, nil, ""); err != nil {
			t.Fatal(err)
		}
		if promptLocale != "en" || savedTag != "" || !restarted {
			t.Fatalf("follow system: promptLocale=%q savedTag=%q restarted=%v", promptLocale, savedTag, restarted)
		}
	})

	t.Run("same effective language updates choice without restart prompt", func(t *testing.T) {
		var liveTag string
		var prompted, restarted bool
		bridge := &WebBridge{
			chosenLocale:         func() string { return "" },
			currentLocale:        func() string { return "zh-Hans" },
			preferredLanguages:   func() []string { return []string{"zh-Hans-CN"} },
			confirmLocaleRestart: func(*mygo.Window, string) bool { prompted = true; return false },
			setLocaleLive:        func(tag string) { liveTag = tag },
			requestRestart:       func() { restarted = true },
		}
		if err := bridge.setLocaleForCaller(t.Context(), nil, nil, "zh-Hans"); err != nil {
			t.Fatal(err)
		}
		if liveTag != "zh-Hans" || prompted || restarted {
			t.Fatalf("same effective language: liveTag=%q prompted=%v restarted=%v", liveTag, prompted, restarted)
		}
	})

	t.Run("restart confirmation strings exist in both languages", func(t *testing.T) {
		if got := locales.In("en").WebWindowRestartLanguage(); got != "Restart morning to change the language" {
			t.Errorf("en restart message = %q", got)
		}
		if got := locales.In("en").WebWindowRestartNow(); got != "Restart now" {
			t.Errorf("en restart button = %q", got)
		}
		if got := locales.In("en").Cancel(); got != "Cancel" {
			t.Errorf("en cancel button = %q", got)
		}
		if got := locales.In("zh-Hans").WebWindowRestartLanguage(); got != "重启 morning 以更改语言" {
			t.Errorf("zh-Hans restart message = %q", got)
		}
		if got := locales.In("zh-Hans").WebWindowRestartNow(); got != "立即重启" {
			t.Errorf("zh-Hans restart button = %q", got)
		}
		if got := locales.In("zh-Hans").Cancel(); got != "取消" {
			t.Errorf("zh-Hans cancel button = %q", got)
		}
	})

	t.Run("untrusted caller and unsupported locale rejected", func(t *testing.T) {
		bridge := &WebBridge{}
		if err := bridge.SetLocale(t.Context(), "en"); err == nil {
			t.Fatal("expected untrusted caller error")
		}
		if err := bridge.setLocaleForCaller(t.Context(), nil, nil, "fr"); err == nil {
			t.Fatal("expected unsupported locale error")
		}
	})
}

func TestWebBridgeThemeValidationAndPersistence(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	current := mygo.ThemeSystem
	bridge := &WebBridge{
		themeSource: func() mygo.ThemeSource { return current },
		setThemeSource: func(source mygo.ThemeSource) error {
			if err := saveAppearance(home, source); err != nil {
				return err
			}
			current = source
			return nil
		},
	}
	if err := bridge.SetTheme(t.Context(), "dark"); err == nil {
		t.Fatal("SetTheme accepted untrusted caller")
	}
	if _, err := bridge.Theme(t.Context()); err == nil {
		t.Fatal("Theme accepted untrusted caller")
	}
	if err := bridge.setThemeForCaller("sepia"); err == nil {
		t.Fatal("setThemeForCaller accepted invalid mode")
	}
	if err := bridge.setThemeForCaller("dark"); err != nil {
		t.Fatalf("setThemeForCaller(dark): %v", err)
	}
	if got := bridge.themeForCaller(); got != "dark" {
		t.Fatalf("themeForCaller() = %q, want dark", got)
	}
	raw, err := os.ReadFile(filepath.Join(home, "desktop", "appearance"))
	if err != nil || strings.TrimSpace(string(raw)) != "dark" {
		t.Fatalf("persisted appearance = %q (%v), want dark", string(raw), err)
	}
}

func TestWebBridgeUpdateMethodsAndGuard(t *testing.T) {
	t.Parallel()
	restarted := false
	ctrl := newDesktopUpdateController(true, "v1.0.0", func(context.Context) (*desktopUpdateCandidate, error) {
		return &desktopUpdateCandidate{
			version: "v1.2.0",
			install: func(context.Context) error { return nil },
		}, nil
	}, nil, nil)
	bridge := &WebBridge{
		updates:        ctrl,
		requestRestart: func() { restarted = true },
	}

	if _, err := bridge.UpdateState(t.Context()); err == nil {
		t.Fatal("UpdateState accepted untrusted caller")
	}
	if _, err := bridge.CheckUpdate(t.Context()); err == nil {
		t.Fatal("CheckUpdate accepted untrusted caller")
	}
	if err := bridge.RestartToUpdate(t.Context()); err == nil {
		t.Fatal("RestartToUpdate accepted untrusted caller")
	}
	if restarted {
		t.Fatal("untrusted caller triggered restart")
	}

	state, err := bridge.updateStateForCaller()
	if err != nil || state.Status != "idle" || state.CanRestart {
		t.Fatalf("initial state = (%+v, %v)", state, err)
	}
	if err := bridge.restartToUpdateForCaller(); err == nil {
		t.Fatal("RestartToUpdate allowed restart before update was ready")
	}

	state, err = bridge.checkUpdateForCaller(t.Context())
	if err != nil || state.Status != "ready_to_restart" || !state.CanRestart || state.LatestVersion != "v1.2.0" {
		t.Fatalf("after CheckUpdate = (%+v, %v)", state, err)
	}
	if err := bridge.RestartToUpdate(t.Context()); err == nil || !strings.Contains(err.Error(), "not a trusted Web window") {
		t.Fatalf("RestartToUpdate accepted untrusted caller while ready_to_restart: %v", err)
	}
	if restarted {
		t.Fatal("untrusted caller triggered restart after update became ready")
	}
	if err := bridge.restartToUpdateForCaller(); err != nil {
		t.Fatalf("restartToUpdateForCaller: %v", err)
	}
	if !restarted {
		t.Fatal("RestartToUpdate did not invoke requestRestart")
	}
}

func TestWebBridgeSaveChannelFileStreamsAndHandlesErrors(t *testing.T) {
	t.Parallel()

	t.Run("streams 12 MiB file to Downloads and emits native download notice", func(t *testing.T) {
		payload := bytes.Repeat([]byte("0123456789abcdef"), (12<<20)/16)
		wantSum := sha256.Sum256(payload)
		downloads := t.TempDir()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/views/channel/ch_12m/file" {
				t.Errorf("path = %q", r.URL.Path)
			}
			if got := r.URL.Query().Get("ref"); got != "media://file_12m" {
				t.Errorf("ref = %q", got)
			}
			if r.URL.Query().Has("sha256") {
				t.Errorf("unexpected sha256 query: %q", r.URL.Query().Get("sha256"))
			}
			if got := r.Header.Get("X-Morning-View"); got != "" {
				t.Errorf("unexpected X-Morning-View = %q", got)
			}
			if got := r.Header.Get("Cookie"); got != "" {
				t.Errorf("unexpected Cookie = %q", got)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("unexpected Authorization = %q", got)
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		notices := make(chan webDownloadNotice, 4)
		bridge := &WebBridge{
			client:       &http.Client{Transport: redirectUploadTransport{base: server.URL}},
			downloads:    notices,
			downloadsDir: func() (string, error) { return downloads, nil },
		}

		res, err := bridge.saveChannelFile(t.Context(), "ch_12m", "media://file_12m", "", "clip.mp4", "", "")
		if err != nil {
			t.Fatalf("saveChannelFile error = %v", err)
		}
		if res.Status != 0 || res.Name != "clip.mp4" || res.Path != filepath.Join(downloads, "clip.mp4") {
			t.Fatalf("result = %+v", res)
		}
		gotBytes, err := os.ReadFile(res.Path)
		if err != nil {
			t.Fatalf("read saved file: %v", err)
		}
		gotSum := sha256.Sum256(gotBytes)
		if len(gotBytes) != len(payload) || hex.EncodeToString(gotSum[:]) != hex.EncodeToString(wantSum[:]) {
			t.Fatalf("saved file mismatch: len=%d want=%d", len(gotBytes), len(payload))
		}
		select {
		case notice := <-notices:
			if notice.Type != "mygo:download" || notice.Path != res.Path || notice.Action == "" {
				t.Fatalf("notice = %+v", notice)
			}
		default:
			t.Fatal("expected download notice on channel")
		}
	})

	t.Run("avoids overwriting existing file with numbered suffix", func(t *testing.T) {
		downloads := t.TempDir()
		existingPath := filepath.Join(downloads, "video.mp4")
		if err := os.WriteFile(existingPath, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("new-video"))
		}))
		defer server.Close()

		bridge := &WebBridge{
			client:       &http.Client{Transport: redirectUploadTransport{base: server.URL}},
			downloads:    make(chan webDownloadNotice, 2),
			downloadsDir: func() (string, error) { return downloads, nil },
		}
		res, err := bridge.saveChannelFile(t.Context(), "ch_1", "media://file_1", "", "video.mp4", "", "")
		if err != nil {
			t.Fatalf("saveChannelFile error = %v", err)
		}
		if res.Name != "video (1).mp4" || res.Path != filepath.Join(downloads, "video (1).mp4") {
			t.Fatalf("collision result = %+v", res)
		}
		orig, _ := os.ReadFile(existingPath)
		if string(orig) != "original" {
			t.Fatalf("existing file overwritten: %q", orig)
		}
		saved, _ := os.ReadFile(res.Path)
		if string(saved) != "new-video" {
			t.Fatalf("saved content = %q", saved)
		}
	})

	t.Run("sanitizes traversal and control characters into Downloads root", func(t *testing.T) {
		downloads := t.TempDir()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("safe"))
		}))
		defer server.Close()

		bridge := &WebBridge{
			client:       &http.Client{Transport: redirectUploadTransport{base: server.URL}},
			downloads:    make(chan webDownloadNotice, 8),
			downloadsDir: func() (string, error) { return downloads, nil },
		}
		for _, rawName := range []string{"../../evil.mp4", "foo/bar/a.mp4", "bad\x00name.mp4", ".."} {
			res, err := bridge.saveChannelFile(t.Context(), "ch_1", "media://file_1", "", rawName, "", "")
			if err != nil {
				t.Fatalf("name %q failed: %v", rawName, err)
			}
			if filepath.Dir(res.Path) != downloads {
				t.Fatalf("name %q landed outside Downloads root: %q", rawName, res.Path)
			}
			if strings.ContainsAny(res.Name, "/\\\x00") || res.Name == "." || res.Name == ".." || res.Name == "" {
				t.Fatalf("name %q sanitized poorly: %q", rawName, res.Name)
			}
		}
	})

	t.Run("returns structured non-200 result capped at 64 KiB without creating files or notice", func(t *testing.T) {
		oversized := strings.Repeat("0123456789abcdef", 4096) + "TAIL"
		if len(oversized) != 65540 {
			t.Fatalf("oversized body len = %d, want 65540", len(oversized))
		}
		for _, tc := range []struct {
			name     string
			code     int
			reqID    string
			body     string
			wantBody string
		}{
			{"401 short", http.StatusUnauthorized, "req-401", `{"code":"common.unauthenticated","message":"Unauthorized"}`, `{"code":"common.unauthenticated","message":"Unauthorized"}`},
			{"404 short", http.StatusNotFound, "req-404", `{"code":"common.not_found","message":"File not found"}`, `{"code":"common.not_found","message":"File not found"}`},
			{"409 short", http.StatusConflict, "req-409", `{"code":"common.conflict","message":"Conflict","data":{"rev":2}}`, `{"code":"common.conflict","message":"Conflict","data":{"rev":2}}`},
			{"401 64KiB cap", http.StatusUnauthorized, "req-401-cap", oversized, oversized[:65536]},
			{"404 64KiB cap", http.StatusNotFound, "req-404-cap", oversized, oversized[:65536]},
			{"409 64KiB cap", http.StatusConflict, "req-409-cap", oversized, oversized[:65536]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				downloads := t.TempDir()
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Reqid", tc.reqID)
					w.WriteHeader(tc.code)
					_, _ = io.WriteString(w, tc.body)
				}))
				defer server.Close()

				notices := make(chan webDownloadNotice, 2)
				bridge := &WebBridge{
					client:       &http.Client{Transport: redirectUploadTransport{base: server.URL}},
					downloads:    notices,
					downloadsDir: func() (string, error) { return downloads, nil },
				}
				res, err := bridge.saveChannelFile(t.Context(), "ch_1", "media://file_1", "", "clip.mp4", "", "")
				if err != nil {
					t.Fatalf("expected nil Go error on HTTP %d, got %v", tc.code, err)
				}
				if res.Status != tc.code || res.StatusText != http.StatusText(tc.code) || res.RequestID != tc.reqID || len(res.Body) != len(tc.wantBody) || res.Body != tc.wantBody || res.Path != "" {
					t.Fatalf("result = {Status:%d StatusText:%q RequestID:%q BodyLen:%d Path:%q}, want Status:%d StatusText:%q RequestID:%q BodyLen:%d", res.Status, res.StatusText, res.RequestID, len(res.Body), res.Path, tc.code, http.StatusText(tc.code), tc.reqID, len(tc.wantBody))
				}
				entries, _ := os.ReadDir(downloads)
				if len(entries) != 0 {
					t.Fatalf("files left behind on HTTP %d: %v", tc.code, entries)
				}
				select {
				case notice := <-notices:
					t.Fatalf("unexpected notice on HTTP %d: %+v", tc.code, notice)
				default:
				}
			})
		}
	})

	t.Run("cleans up partial file on declared Content-Length short read", func(t *testing.T) {
		downloads := t.TempDir()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "2048")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("a"), 512))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			if hijacker, ok := w.(http.Hijacker); ok {
				conn, _, err := hijacker.Hijack()
				if err == nil {
					_ = conn.Close()
				}
			}
		}))
		defer server.Close()

		notices := make(chan webDownloadNotice, 2)
		bridge := &WebBridge{
			client:       &http.Client{Transport: redirectUploadTransport{base: server.URL}},
			downloads:    notices,
			downloadsDir: func() (string, error) { return downloads, nil },
		}
		if _, err := bridge.saveChannelFile(t.Context(), "ch_1", "media://file_1", "", "short.bin", "", ""); err == nil {
			t.Fatal("expected error on truncated Content-Length body")
		}
		entries, _ := os.ReadDir(downloads)
		if len(entries) != 0 {
			t.Fatalf("partial file left behind: %v", entries)
		}
		select {
		case notice := <-notices:
			t.Fatalf("unexpected notice on short read: %+v", notice)
		default:
		}
	})

	t.Run("cleans up partial file on unknown-length stream abort", func(t *testing.T) {
		downloads := t.TempDir()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("b"), 8192))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			panic(http.ErrAbortHandler)
		}))
		defer server.Close()

		notices := make(chan webDownloadNotice, 2)
		bridge := &WebBridge{
			client:       &http.Client{Transport: redirectUploadTransport{base: server.URL}},
			downloads:    notices,
			downloadsDir: func() (string, error) { return downloads, nil },
		}
		if _, err := bridge.saveChannelFile(t.Context(), "ch_1", "media://file_1", "", "aborted.bin", "", ""); err == nil {
			t.Fatal("expected error on aborted unknown-length stream")
		}
		entries, _ := os.ReadDir(downloads)
		if len(entries) != 0 {
			t.Fatalf("partial file left behind: %v", entries)
		}
		select {
		case notice := <-notices:
			t.Fatalf("unexpected notice on abort: %+v", notice)
		default:
		}
	})

	t.Run("cleans up partial file when context cancels mid-copy", func(t *testing.T) {
		downloads := t.TempDir()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var wrote atomic.Bool
		var sawPartialBytes atomic.Bool
		chunk := bytes.Repeat([]byte("c"), 32<<10)
		transport := cancelMidCopyTransport{
			chunk: chunk,
			onSecondRead: func() {
				entries, _ := os.ReadDir(downloads)
				if len(entries) == 1 {
					data, readErr := os.ReadFile(filepath.Join(downloads, entries[0].Name()))
					if readErr == nil && len(data) > 0 && len(data) <= len(chunk) && bytes.Equal(data, chunk[:len(data)]) {
						sawPartialBytes.Store(true)
					}
				}
				wrote.Store(true)
				cancel()
			},
		}

		notices := make(chan webDownloadNotice, 2)
		bridge := &WebBridge{
			client:       &http.Client{Transport: transport},
			downloads:    notices,
			downloadsDir: func() (string, error) { return downloads, nil },
		}
		_, err := bridge.saveChannelFile(ctx, "ch_1", "media://file_1", "", "canceled.bin", "", "")
		if !wrote.Load() || !sawPartialBytes.Load() {
			t.Fatalf("expected non-empty partial file bytes before cancel: wrote=%v sawPartialBytes=%v", wrote.Load(), sawPartialBytes.Load())
		}
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		entries, _ := os.ReadDir(downloads)
		if len(entries) != 0 {
			t.Fatalf("partial file left behind after cancel: %v", entries)
		}
		select {
		case notice := <-notices:
			t.Fatalf("unexpected notice after cancel: %+v", notice)
		default:
		}
	})

	t.Run("forwards X-Morning-View, X-Morning-View-Scope and sha256 when provided without Cookie or Authorization", func(t *testing.T) {
		downloads := t.TempDir()
		var gotView, gotScope, gotSHA, gotCookie, gotAuth string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotView = r.Header.Get("X-Morning-View")
			gotScope = r.Header.Get("X-Morning-View-Scope")
			gotSHA = r.URL.Query().Get("sha256")
			gotCookie = r.Header.Get("Cookie")
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte("ok"))
		}))
		defer server.Close()

		bridge := &WebBridge{
			client:       &http.Client{Transport: redirectUploadTransport{base: server.URL}},
			downloads:    make(chan webDownloadNotice, 2),
			downloadsDir: func() (string, error) { return downloads, nil },
		}
		if _, err := bridge.saveChannelFile(t.Context(), "ch_1", "media://file_1", "deadbeef", "file.bin", "plugin:demo", "table=node_table_a;write=0"); err != nil {
			t.Fatalf("saveChannelFile error = %v", err)
		}
		if gotView != "plugin:demo" || gotScope != "table=node_table_a;write=0" || gotSHA != "deadbeef" || gotCookie != "" || gotAuth != "" {
			t.Fatalf("upstream headers/query: view=%q scope=%q sha=%q cookie=%q auth=%q", gotView, gotScope, gotSHA, gotCookie, gotAuth)
		}
	})

	t.Run("rejects untrusted caller and invalid channelID", func(t *testing.T) {
		bridge := &WebBridge{
			client:       &http.Client{},
			downloadsDir: func() (string, error) { return t.TempDir(), nil },
		}
		if _, err := bridge.SaveChannelFile(t.Context(), "ch_1", "media://file_1", "", "a.bin", "", ""); err == nil {
			t.Fatal("SaveChannelFile accepted untrusted caller")
		}
		for _, badChannel := range []string{"", ".", ".."} {
			if _, err := bridge.saveChannelFile(t.Context(), badChannel, "media://file_1", "", "a.bin", "", ""); err == nil {
				t.Fatalf("saveChannelFile accepted invalid channelID %q", badChannel)
			}
		}
	})
}

func TestWebBridgeOpenExternal(t *testing.T) {
	t.Parallel()

	var opened []string
	bridge := &WebBridge{
		openBrowser: func(target string) error {
			opened = append(opened, target)
			return nil
		},
	}

	if err := bridge.OpenExternal(t.Context(), "https://example.com"); err == nil {
		t.Fatal("OpenExternal accepted untrusted caller")
	}
	if len(opened) != 0 {
		t.Fatalf("untrusted caller opened browser: %v", opened)
	}

	if err := bridge.openExternalURL("https://example.com"); err != nil {
		t.Fatalf("openExternalURL(https://example.com) = %v", err)
	}
	if !slices.Equal(opened, []string{"https://example.com"}) {
		t.Fatalf("opened = %v, want [https://example.com]", opened)
	}

	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "/relative/path", ""} {
		if err := bridge.openExternalURL(bad); err == nil {
			t.Fatalf("openExternalURL(%q) succeeded, want error", bad)
		}
	}
	if len(opened) != 1 {
		t.Fatalf("invalid URLs triggered openBrowser: %v", opened)
	}
}

func TestSanitizeDownloadNameForWindows(t *testing.T) {
	t.Parallel()
	boundaryStem := strings.Repeat("图", 84) + "ab"
	cases := []struct {
		raw  string
		want string
	}{
		{raw: "Screenshot 10:30.png", want: "Screenshot 10_30.png"},
		{raw: "9:30.png", want: "9_30.png"},
		{raw: "A:B.txt", want: "A_B.txt"},
		{raw: `a?b*c"d<e>f|g.txt`, want: "a_b_c_d_e_f_g.txt"},
		{raw: "report.pdf...", want: "report.pdf"},
		{raw: "notes.txt   ", want: "notes.txt"},
		{raw: "trailing. . . ", want: "trailing"},
		{raw: "...", want: "download"},
		{raw: "NUL.txt", want: "_NUL.txt"},
		{raw: "con", want: "_con"},
		{raw: "COM1.log", want: "_COM1.log"},
		{raw: "lpt9.tar.gz", want: "_lpt9.tar.gz"},
		{raw: "PRN .txt", want: "_PRN .txt"},
		{raw: "AUX", want: "_AUX"},
		{raw: "COM0.log", want: "COM0.log"},
		{raw: "COM10.log", want: "COM10.log"},
		{raw: "normal-file.pdf", want: "normal-file.pdf"},
		{raw: boundaryStem + "." + strings.Repeat("x", 65), want: boundaryStem},
	}
	for _, tc := range cases {
		got := sanitizeDownloadNameForOS(tc.raw, "windows")
		if got != tc.want {
			t.Errorf("sanitizeDownloadNameForOS(%q, windows) = %q, want %q", tc.raw, got, tc.want)
		}
		if !utf8.ValidString(got) || len(got) > 255 || strings.HasSuffix(got, ".") || strings.HasSuffix(got, " ") {
			t.Errorf("sanitizeDownloadNameForOS(%q, windows) produced invalid Windows filename %q", tc.raw, got)
		}
	}
}

type cancelMidCopyTransport struct {
	chunk        []byte
	onSecondRead func()
}

func (tr cancelMidCopyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     make(http.Header),
		Body: &cancelMidCopyBody{
			ctx:          req.Context(),
			chunk:        tr.chunk,
			onSecondRead: tr.onSecondRead,
		},
	}, nil
}

type cancelMidCopyBody struct {
	ctx          context.Context
	chunk        []byte
	readOnce     bool
	onSecondRead func()
}

func (b *cancelMidCopyBody) Read(p []byte) (int, error) {
	if !b.readOnce {
		b.readOnce = true
		n := copy(p, b.chunk)
		return n, nil
	}
	if b.onSecondRead != nil {
		b.onSecondRead()
	}
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("request context was not canceled")
}

func (b *cancelMidCopyBody) Close() error { return nil }
