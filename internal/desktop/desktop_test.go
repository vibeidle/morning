package desktop

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/protocol"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestSSH runs serially because it changes SSH_CONNECTION.
func TestSSH(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "192.0.2.1 1234 192.0.2.2 22")
	err := Run(t.Context(), t.TempDir(), func(context.Context, func()) error {
		t.Fatal("SSH must not start service")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "use morning server or morning server start") {
		t.Fatalf("error = %v", err)
	}
}

func TestActivateWebWindowUsesWebOrDiagnostic(t *testing.T) {
	for _, available := range []bool{false, true} {
		var calls []string
		activateWebWindow(available,
			func() { calls = append(calls, "show-web") },
			func() { calls = append(calls, "focus-web") },
			func() { calls = append(calls, "diagnostic") },
		)
		want := []string{"diagnostic"}
		if available {
			want = []string{"show-web", "focus-web"}
		}
		if !slices.Equal(calls, want) {
			t.Errorf("available=%v activation calls = %v, want %v", available, calls, want)
		}
	}
}

func TestOpenDesktopLogFilePermissions(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	logsDir := filepath.Join(home, "logs")
	if err := os.MkdirAll(logsDir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := openDesktopLogFile(home)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	gotInfo, err := os.Stat(filepath.Join(logsDir, "desktop.log"))
	if err != nil {
		t.Fatal(err)
	}
	wantPerm := testutil.DefaultPermissions(0o644)
	if gotInfo.Mode().Perm() != wantPerm {
		t.Fatalf("desktop.log mode = %04o, want %04o", gotInfo.Mode().Perm(), wantPerm)
	}

	if err := os.Chmod(filepath.Join(logsDir, "desktop.log"), 0600); err != nil {
		t.Fatal(err)
	}
	f2, err := openDesktopLogFile(home)
	if err != nil {
		t.Fatal(err)
	}
	f2.Close()
	healedInfo, err := os.Stat(filepath.Join(logsDir, "desktop.log"))
	if err != nil {
		t.Fatal(err)
	}
	if healedInfo.Mode().Perm() != wantPerm {
		t.Fatalf("pre-existing 0600 desktop.log mode = %04o, want %04o", healedInfo.Mode().Perm(), wantPerm)
	}
}

func TestShouldAutoReloadFallback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind      string
		connected bool
		want      bool
	}{
		{"", true, false},
		{"", false, false},
		{"offline", false, false},
		{"offline", true, true},
		{"diagnostic", false, false},
		{"diagnostic", true, false},
	}
	for _, tc := range cases {
		if got := shouldAutoReloadFallback(tc.kind, tc.connected); got != tc.want {
			t.Errorf("shouldAutoReloadFallback(%q, %v) = %v, want %v", tc.kind, tc.connected, got, tc.want)
		}
	}
}

func TestAvailableAllowsDarwinAndWindows(t *testing.T) {
	t.Parallel()
	noEnv := func(string) string { return "" }
	okSession := func(context.Context) string { return "" }
	noSession := func(context.Context) string { return "no interactive desktop session" }

	for _, goos := range []string{"darwin", "windows"} {
		if err := availableForOS(t.Context(), goos, noEnv, okSession); err != nil {
			t.Errorf("availableForOS(%q) unexpected error: %v", goos, err)
		}
		err := availableForOS(t.Context(), goos, noEnv, noSession)
		if err == nil || !strings.Contains(err.Error(), "no interactive desktop session") {
			t.Errorf("availableForOS(%q, noSession) = %v, want interactive session error", goos, err)
		}
	}
	err := availableForOS(t.Context(), "linux", noEnv, okSession)
	if err == nil || !strings.Contains(err.Error(), "this app supports macOS and Windows only") {
		t.Errorf("availableForOS(linux) = %v, want macOS and Windows only", err)
	}
	sshErr := availableForOS(t.Context(), "windows", func(key string) string {
		if key == "SSH_CONNECTION" {
			return "192.0.2.1 1 192.0.2.2 22"
		}
		return ""
	}, okSession)
	if sshErr == nil || !strings.Contains(sshErr.Error(), "SSH session") {
		t.Errorf("availableForOS(windows, SSH) = %v, want SSH session error", sshErr)
	}
}

func TestWindowStationVisible(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flags uint32
		want  bool
	}{
		{0x0000, false},
		{0x0001, true},
		{0x0002, false},
		{0x0003, true},
	} {
		if got := windowStationVisible(tc.flags); got != tc.want {
			t.Errorf("windowStationVisible(%#x) = %v, want %v", tc.flags, got, tc.want)
		}
	}
}

func TestErrorDisplayed(t *testing.T) {
	t.Parallel()
	baseErr := os.ErrNotExist
	if ErrorDisplayed(baseErr) {
		t.Fatal("plain error reported as displayed")
	}
	if !ErrorDisplayed(displayedError{err: baseErr}) {
		t.Fatal("displayedError not detected by ErrorDisplayed")
	}
}

func TestDesktopProtocolBodyLimits(t *testing.T) {
	if desktopProtocolBodyLimits.MaxRequestBodyBytes <= 0 || desktopProtocolBodyLimits.MaxInFlightRequestBodyBytes < desktopProtocolBodyLimits.MaxRequestBodyBytes {
		t.Fatalf("unexpected protocol body limits: %+v", desktopProtocolBodyLimits)
	}
	if err := protocol.SetBodyLimits(desktopProtocolBodyLimits); err != nil {
		t.Fatalf("protocol.SetBodyLimits(%+v) error = %v", desktopProtocolBodyLimits, err)
	}
	t.Cleanup(func() {
		_ = protocol.SetBodyLimits(protocol.BodyLimits{})
	})
}

func TestCheckWebViewAvailability(t *testing.T) {
	t.Parallel()
	t.Run("skips check on non-windows", func(t *testing.T) {
		err := checkWebViewAvailability("darwin", "en", func() bool { return false }, func(mygo.MessageOptions) (mygo.MessageResult, error) {
			t.Fatal("dialog must not run on darwin")
			return mygo.MessageResult{}, nil
		}, nil, zerolog.Nop())
		if err != nil {
			t.Fatalf("unexpected error on darwin: %v", err)
		}
	})

	t.Run("passes when WebView2 is available on windows", func(t *testing.T) {
		err := checkWebViewAvailability("windows", "en", func() bool { return true }, func(mygo.MessageOptions) (mygo.MessageResult, error) {
			t.Fatal("dialog must not run when WebView2 is available")
			return mygo.MessageResult{}, nil
		}, nil, zerolog.Nop())
		if err != nil {
			t.Fatalf("unexpected error when available: %v", err)
		}
	})

	t.Run("shows guidance dialog and opens download URL on confirm", func(t *testing.T) {
		var gotOpts mygo.MessageOptions
		var openedURL string
		err := checkWebViewAvailability("windows", "en", func() bool { return false }, func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
			gotOpts = opts
			return mygo.MessageResult{Button: 0}, nil
		}, func(raw string) error {
			openedURL = raw
			return nil
		}, zerolog.Nop())
		if err == nil || !ErrorDisplayed(err) {
			t.Fatalf("err = %v, want displayed unavailable error", err)
		}
		if !strings.Contains(gotOpts.Detail, "winget install Microsoft.EdgeWebView2Runtime") || !strings.Contains(gotOpts.Detail, webView2DownloadURL) {
			t.Fatalf("dialog detail = %q, want winget command and download URL", gotOpts.Detail)
		}
		if openedURL != webView2DownloadURL {
			t.Fatalf("openedURL = %q, want %q", openedURL, webView2DownloadURL)
		}
	})

	t.Run("does not open download URL on cancel", func(t *testing.T) {
		var opened bool
		err := checkWebViewAvailability("windows", "zh-Hans", func() bool { return false }, func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
			if !strings.Contains(opts.Title, "WebView2") {
				t.Errorf("zh-Hans title = %q", opts.Title)
			}
			return mygo.MessageResult{Button: 1}, nil
		}, func(string) error {
			opened = true
			return nil
		}, zerolog.Nop())
		if err == nil || !ErrorDisplayed(err) {
			t.Fatalf("err = %v, want displayed unavailable error", err)
		}
		if opened {
			t.Fatal("cancel must not open external download URL")
		}
	})
}

// TestWithWebView2UserDataFolder runs serially because it mutates WEBVIEW2_USER_DATA_FOLDER.
func TestWithWebView2UserDataFolder(t *testing.T) {
	t.Run("sets per-home folder on windows and restores unset env", func(t *testing.T) {
		t.Setenv("WEBVIEW2_USER_DATA_FOLDER", "")
		_ = os.Unsetenv("WEBVIEW2_USER_DATA_FOLDER")
		home := t.TempDir()
		wantDir := filepath.Join(home, "desktop", "webview2")
		var observed string
		_, err := withWebView2UserDataFolder("windows", home, func() (*mygo.Window, error) {
			observed = os.Getenv("WEBVIEW2_USER_DATA_FOLDER")
			return nil, nil
		})
		if err != nil {
			t.Fatalf("withWebView2UserDataFolder error: %v", err)
		}
		if observed != wantDir {
			t.Fatalf("during open WEBVIEW2_USER_DATA_FOLDER = %q, want %q", observed, wantDir)
		}
		if got, ok := os.LookupEnv("WEBVIEW2_USER_DATA_FOLDER"); ok {
			t.Fatalf("after open WEBVIEW2_USER_DATA_FOLDER leaked as %q", got)
		}
		info, err := os.Stat(wantDir)
		if err != nil || !info.IsDir() {
			t.Fatalf("profile dir %q not created: %v", wantDir, err)
		}
	})

	t.Run("preserves caller override on windows", func(t *testing.T) {
		override := filepath.Join(t.TempDir(), "custom-wv2")
		t.Setenv("WEBVIEW2_USER_DATA_FOLDER", override)
		var observed string
		_, err := withWebView2UserDataFolder("windows", t.TempDir(), func() (*mygo.Window, error) {
			observed = os.Getenv("WEBVIEW2_USER_DATA_FOLDER")
			return nil, nil
		})
		if err != nil {
			t.Fatalf("withWebView2UserDataFolder error: %v", err)
		}
		if observed != override || os.Getenv("WEBVIEW2_USER_DATA_FOLDER") != override {
			t.Fatalf("override not preserved: during=%q after=%q", observed, os.Getenv("WEBVIEW2_USER_DATA_FOLDER"))
		}
	})
}

func TestHandleBeforeQuitSessionEnding(t *testing.T) {
	t.Parallel()
	t.Run("session ending waits synchronously for shutdown without preventing default", func(t *testing.T) {
		done := make(chan struct{})
		canceled := false
		event := &mygo.QuitEvent{SessionEnding: true}
		quitting := handleBeforeQuit(event, done, func() {
			canceled = true
			go func() {
				time.Sleep(15 * time.Millisecond)
				close(done)
			}()
		}, time.Second, func() {
			t.Fatal("async quit must not run when SessionEnding is true")
		})
		if !quitting || !canceled || event.DefaultPrevented() {
			t.Fatalf("quitting=%v canceled=%v prevented=%v", quitting, canceled, event.DefaultPrevented())
		}
		select {
		case <-done:
		default:
			t.Fatal("handleBeforeQuit returned before done closed")
		}
	})

	t.Run("session ending returns after timeout if shutdown stalls", func(t *testing.T) {
		done := make(chan struct{})
		event := &mygo.QuitEvent{SessionEnding: true}
		start := time.Now()
		quitting := handleBeforeQuit(event, done, func() {}, 30*time.Millisecond, func() {
			t.Fatal("async quit must not run when SessionEnding is true")
		})
		if !quitting || event.DefaultPrevented() {
			t.Fatalf("quitting=%v prevented=%v", quitting, event.DefaultPrevented())
		}
		if time.Since(start) < 20*time.Millisecond {
			t.Fatalf("returned too early without waiting for timeout")
		}
	})

	t.Run("normal quit prevents default and triggers async shutdown", func(t *testing.T) {
		done := make(chan struct{})
		event := &mygo.QuitEvent{SessionEnding: false}
		asyncCalled := false
		quitting := handleBeforeQuit(event, done, func() {
			t.Fatal("sync cancel must not run directly on normal quit")
		}, time.Second, func() {
			asyncCalled = true
		})
		if quitting || !asyncCalled || !event.DefaultPrevented() {
			t.Fatalf("quitting=%v asyncCalled=%v prevented=%v", quitting, asyncCalled, event.DefaultPrevented())
		}
	})
}

func TestWebErrorFallbackShowsDiagnosticForSchemaErrors(t *testing.T) {
	t.Parallel()
	schemaErr := errors.Define(
		"schema.database_too_new",
		errors.Conflict,
		"Database schema is newer than this morning build supports",
		"Install the morning version that last migrated this database, or a later one.",
	).New("morning.db is at schema version 99 (last migrated by morning v9.9.9); this build (v0.0.2) supports up to version 2. No database changes were made.")

	html := webErrorFallbackHTML("en", errors.Describe(schemaErr))
	if !strings.Contains(html, `data-morning-fallback="diagnostic"`) {
		t.Fatalf("schema error fallback did not render diagnostic page: %s", html)
	}
	for _, want := range []string{"schema.database_too_new", "morning.db is at schema version 99", "v9.9.9", "Install the morning version"} {
		if !strings.Contains(html, want) {
			t.Fatalf("diagnostic page missing %q: %s", want, html)
		}
	}

	genericHTML := webErrorFallbackHTML("en", errors.Describe(errors.ErrUnavailable.New("backend offline")))
	if !strings.Contains(genericHTML, `data-morning-fallback="offline"`) {
		t.Fatalf("non-schema error should still render offline fallback page: %s", genericHTML)
	}
}

func TestWebSchemePreservesSchemaErrorAcrossReload(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "w2-schema-reload-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	locale := "en"
	var state webSchemaErrorState
	startupDone := make(chan struct{})
	close(startupDone)
	handler := wrapWebSchemeSchemaFallback(
		webSchemeProxyWithStartup(socketClient(dir), func() string { return locale }, startupDone, 0),
		func() string { return locale },
		state.current,
	)

	schemaErr := errors.Define(
		"schema.database_too_new",
		errors.Conflict,
		"Database schema is newer than this morning build supports",
		"Install the morning version that last migrated this database, or a later one.",
	).New("morning.db is at schema version 99 (last migrated by morning v9.9.9); this build (v0.0.2) supports up to version 2. No database changes were made.")
	state.record(describeDesktopError(schemaErr))

	for attempt := range 2 {
		req := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("reload attempt %d status = %d, want 502", attempt+1, rec.Code)
		}
		if !strings.Contains(body, `data-morning-fallback="diagnostic"`) {
			t.Fatalf("reload attempt %d replaced schema diagnostic with non-diagnostic page: %s", attempt+1, body)
		}
		for _, want := range []string{"schema.database_too_new", "morning.db is at schema version 99", "v9.9.9", "Install the morning version"} {
			if !strings.Contains(body, want) {
				t.Fatalf("reload attempt %d diagnostic missing %q: %s", attempt+1, want, body)
			}
		}
	}

	locale = "zh-Hans"
	zhReq := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil)
	zhRec := httptest.NewRecorder()
	handler.ServeHTTP(zhRec, zhReq)
	if !strings.Contains(zhRec.Body.String(), `lang="zh-Hans"`) || !strings.Contains(zhRec.Body.String(), "schema.database_too_new") {
		t.Fatalf("zh-Hans reload did not preserve localized schema diagnostic: %s", zhRec.Body.String())
	}

	locale = "en"
	state.record(describeDesktopError(errors.ErrUnavailable.New("backend offline")))
	offlineReq := httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil)
	offlineRec := httptest.NewRecorder()
	handler.ServeHTTP(offlineRec, offlineReq)
	if offlineRec.Code != http.StatusBadGateway || !strings.Contains(offlineRec.Body.String(), `data-morning-fallback="offline"`) {
		t.Fatalf("non-schema error reload = %d %s, want generic offline fallback", offlineRec.Code, offlineRec.Body.String())
	}

	state.record(describeDesktopError(schemaErr))
	okHandler := wrapWebSchemeSchemaFallback(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "<html><body>morning app</body></html>")
		}),
		func() string { return "en" },
		state.current,
	)
	okRec := httptest.NewRecorder()
	okHandler.ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil))
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), "morning app") {
		t.Fatalf("healthy upstream response = %d %s, want 200 morning app", okRec.Code, okRec.Body.String())
	}

	raw502Handler := wrapWebSchemeSchemaFallback(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "upstream gateway error")
		}),
		func() string { return "en" },
		state.current,
	)
	raw502Rec := httptest.NewRecorder()
	raw502Handler.ServeHTTP(raw502Rec, httptest.NewRequest(http.MethodGet, webPreviewOrigin+"/", nil))
	if raw502Rec.Code != http.StatusBadGateway || raw502Rec.Body.String() != "upstream gateway error" {
		t.Fatalf("non-offline 502 response = %d %q, want untouched upstream gateway error", raw502Rec.Code, raw502Rec.Body.String())
	}
}

func TestPreservedSchemaFallbackHTML(t *testing.T) {
	t.Parallel()
	schemaReport := errors.Describe(errors.Define(
		"schema.backup_failed",
		errors.Internal,
		"Pre-migration database backup failed",
		"Check disk space.",
	).New("disk full"))
	otherReport := errors.Describe(errors.ErrUnavailable.New("offline"))

	html, ok := preservedSchemaFallbackHTML("offline", false, "en", schemaReport)
	if !ok || !strings.Contains(html, `data-morning-fallback="diagnostic"`) || !strings.Contains(html, "schema.backup_failed") {
		t.Fatalf("offline fallback with schema error = (%q, %v), want diagnostic HTML", html, ok)
	}
	for _, tc := range []struct {
		name      string
		kind      string
		connected bool
		report    *errors.Report
	}{
		{"already diagnostic", "diagnostic", false, schemaReport},
		{"app loaded", "", false, schemaReport},
		{"service reconnected", "offline", true, schemaReport},
		{"non-schema error", "offline", false, otherReport},
		{"nil error", "offline", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := preservedSchemaFallbackHTML(tc.kind, tc.connected, "en", tc.report); ok || got != "" {
				t.Fatalf("preservedSchemaFallbackHTML(%q, %v, %v) = (%q, %v), want empty/false", tc.kind, tc.connected, tc.report, got, ok)
			}
		})
	}
}
