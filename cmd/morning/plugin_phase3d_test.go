package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morningcli/platform"
)

func TestFindChromiumBrowserDiscoveryAndUnavailable(t *testing.T) {
	t.Parallel()
	execInfo := &fakeFileInfo{mode: 0o755}
	nonExecInfo := &fakeFileInfo{mode: 0o644}
	missing := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	noLookPath := func(string) (string, error) { return "", os.ErrNotExist }
	noWinDirs := func() []string { return nil }

	if _, err := findChromiumBrowser("linux", "", missing, noLookPath, noWinDirs); !isBrowserUnavailableError(err) {
		t.Fatalf("expected browser_unavailable error when no browser exists, got: %v", err)
	}
	if _, err := findChromiumBrowser("darwin", "/missing/chrome", missing, noLookPath, noWinDirs); !isBrowserUnavailableError(err) {
		t.Fatalf("expected browser_unavailable when MORNING_BROWSER does not exist, got: %v", err)
	}

	got, err := findChromiumBrowser("darwin", "/custom/chromium", func(p string) (os.FileInfo, error) {
		if p == "/custom/chromium" {
			return execInfo, nil
		}
		return nil, os.ErrNotExist
	}, noLookPath, noWinDirs)
	if err != nil || got != "/custom/chromium" {
		t.Fatalf("MORNING_BROWSER discovery failed: got=%q err=%v", got, err)
	}

	gotWin, err := findChromiumBrowser("windows", "", func(p string) (os.FileInfo, error) {
		if strings.HasSuffix(p, "msedge.exe") {
			return nonExecInfo, nil
		}
		return nil, os.ErrNotExist
	}, noLookPath, func() []string {
		return []string{`C:\Program Files`}
	})
	if err != nil || !strings.HasSuffix(gotWin, "msedge.exe") {
		t.Fatalf("windows Edge discovery failed: got=%q err=%v", gotWin, err)
	}
}

type fakeFileInfo struct {
	mode os.FileMode
}

func (f *fakeFileInfo) Name() string       { return "chrome" }
func (f *fakeFileInfo) Size() int64        { return 1 }
func (f *fakeFileInfo) Mode() os.FileMode  { return f.mode }
func (f *fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f *fakeFileInfo) IsDir() bool        { return false }
func (f *fakeFileInfo) Sys() any           { return nil }

func TestPluginShotBrowserUnavailableExitCode1AndJSON(t *testing.T) {
	dir := t.TempDir()
	writeMinimalTSXPlugin(t, dir, "shot-nobrowser")
	t.Setenv(shotBrowserEnvVar, filepath.Join(dir, "does-not-exist-chrome"))

	var out, errOut bytes.Buffer
	code := execute(t.Context(), []string{"plugin", "shot", dir, "--json"}, strings.NewReader(""), &out, &errOut)
	if code != 1 {
		t.Fatalf("expected exit code 1 for browser_unavailable, got %d (stdout=%q stderr=%q)", code, out.String(), errOut.String())
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("expected valid JSON error envelope on stdout, got %q (%v)", out.String(), err)
	}
	if payload.Error.Code != "browser_unavailable" {
		t.Fatalf("expected error.code=browser_unavailable, got %+v", payload)
	}
}

func TestPluginShotReadOnlyProxyBlocksWritesAndPreservesData(t *testing.T) {
	t.Parallel()
	var upstreamWrites atomic.Int64
	var upstreamReads atomic.Int64
	var lastViewHeader, lastScopeHeader string
	var mu sync.Mutex

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastViewHeader = r.Header.Get("X-Morning-View")
		lastScopeHeader = r.Header.Get("X-Morning-View-Scope")
		mu.Unlock()
		if r.Method == http.MethodGet ||
			r.URL.Path == "/api/v1/workspace/tables/nd_tbl1/rows/query" ||
			r.URL.Path == "/api/v1/workspace/tables/nd_tbl1/rows/window" ||
			r.URL.Path == "/api/v1/views/plugin/ro-demo/call" {
			upstreamReads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"ok\":true}","rows":[]}}`))
			return
		}
		upstreamWrites.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	client, err := platform.New(upstream.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	loopback, err := startShotLoopbackServer(shotTargetView{
		PluginName:   "ro-demo",
		PageID:       "main",
		DocumentHTML: []byte(`<!doctype html><html><body>ok</body></html>`),
		DocumentCSP:  "sandbox allow-scripts;",
		Upstream:     client,
	}, "light")
	if err != nil {
		t.Fatal(err)
	}
	defer loopback.Close()

	httpClient := &http.Client{Timeout: 5 * time.Second}

	badTokenResp, err := httpClient.Get(strings.Replace(loopback.HostURL(), loopback.token, "wrong-token", 1))
	if err != nil {
		t.Fatal(err)
	}
	_ = badTokenResp.Body.Close()
	if badTokenResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid token, got %d", badTokenResp.StatusCode)
	}

	blockedCases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"post table row", http.MethodPost, "/api/v1/workspace/tables/nd_tbl1/rows", `{"cells":{}}`},
		{"patch table row", http.MethodPatch, "/api/v1/workspace/tables/nd_tbl1/rows", `{"rowID":"r1"}`},
		{"delete table row", http.MethodDelete, "/api/v1/workspace/tables/nd_tbl1/rows/r1", ``},
		{"post delete table rows", http.MethodPost, "/api/v1/workspace/tables/nd_tbl1/rows/delete", `{"rowIDs":["r1"]}`},
		{"send channel message", http.MethodPost, "/api/v1/channels/ch_1/messages", `{"text":"hi"}`},
		{"kv put", http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:ro-demo:u:admin","key":"k","value":"v"}`},
		{"kv delete", http.MethodDelete, "/api/v1/views/kv?scope=plugin:ro-demo:u:admin&key=k", ``},
		{"control plane get", http.MethodGet, "/api/v1/plugins", ``},
	}
	for _, tc := range blockedCases {
		t.Run("blocked/"+tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, loopback.APIBaseURL()+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("%s %s: expected 403, got %d body=%s", tc.method, tc.path, resp.StatusCode, string(raw))
			}
		})
	}
	if upstreamWrites.Load() != 0 {
		t.Fatalf("blocked writes leaked to upstream server: count=%d", upstreamWrites.Load())
	}

	allowedCases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"table schema get", http.MethodGet, "/api/v1/workspace/tables/nd_tbl1", ``},
		{"table rows query", http.MethodPost, "/api/v1/workspace/tables/nd_tbl1/rows/query", `{}`},
		{"table rows window", http.MethodPost, "/api/v1/workspace/tables/nd_tbl1/rows/window", `{}`},
		{"readonly plugin fn", http.MethodPost, "/api/v1/views/plugin/ro-demo/call", `{"name":"readStats","args":{}}`},
	}
	for _, tc := range allowedCases {
		t.Run("allowed/"+tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, loopback.APIBaseURL()+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s %s: expected 200, got %d", tc.method, tc.path, resp.StatusCode)
			}
		})
	}
	if upstreamReads.Load() != int64(len(allowedCases)) {
		t.Fatalf("expected %d read-only upstream calls, got %d", len(allowedCases), upstreamReads.Load())
	}
	mu.Lock()
	gotView, gotScope := lastViewHeader, lastScopeHeader
	mu.Unlock()
	if gotView != "plugin:ro-demo" || gotScope != "write=0" {
		t.Fatalf("expected read-only view headers (plugin:ro-demo, write=0), got (%q, %q)", gotView, gotScope)
	}
}

func TestDriveCDPPageAndRunPluginShotWithSyntheticCDPMock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeMinimalTSXPlugin(t, dir, "shot-mock")
	outPNG := filepath.Join(dir, "capture.png")
	fakePNG := []byte("\x89PNG\r\n\x1a\nMOCKPNGDATA")

	var gotMethods []string
	var mu sync.Mutex
	cdpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		evalCount := 0
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(data, &req) != nil {
				continue
			}
			mu.Lock()
			gotMethods = append(gotMethods, req.Method)
			mu.Unlock()

			var result any = map[string]any{}
			switch req.Method {
			case "Page.navigate":
				ev1, _ := json.Marshal(map[string]any{
					"method": "Runtime.consoleAPICalled",
					"params": map[string]any{
						"type": "error",
						"args": []map[string]any{{"value": "console boom"}},
					},
				})
				_ = conn.Write(ctx, websocket.MessageText, ev1)
			case "Runtime.evaluate":
				evalCount++
				stateJSON := `{"ready":true,"errors":["iframe boom"],"pendingRequests":0}`
				if evalCount == 1 {
					stateJSON = `{"ready":true,"errors":["iframe boom"],"pendingRequests":1}`
				}
				result = map[string]any{"result": map[string]any{"value": stateJSON}}
			case "Page.captureScreenshot":
				result = map[string]any{"data": base64.StdEncoding.EncodeToString(fakePNG)}
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			_ = conn.Write(ctx, websocket.MessageText, resp)
		}
	}))
	defer cdpServer.Close()

	wsURL := "ws" + strings.TrimPrefix(cdpServer.URL, "http")
	res, err := runPluginShot(t.Context(), pluginShotOptions{
		Target:        dir,
		Theme:         "dark",
		Width:         1024,
		Height:        640,
		Out:           outPNG,
		JSON:          true,
		ReadyTimeout:  2 * time.Second,
		SettleTimeout: 2 * time.Second,
		ReadDirectory: plugin.ReadDirectory,
		FindBrowser:   func() (string, error) { return "/fake/chromium", nil },
		Capture: func(ctx context.Context, _, targetURL string, cfg shotCaptureConfig) (shotCaptureOutput, error) {
			return driveCDPPage(ctx, wsURL, targetURL, cfg)
		},
	})
	if err != nil {
		t.Fatalf("runPluginShot failed: %v", err)
	}
	if res.Path != outPNG || res.Width != 1024 || res.Height != 640 || res.Theme != "dark" || !res.Settled || res.PendingRequests != 0 {
		t.Fatalf("unexpected shot result: %+v", res)
	}
	if len(res.Errors) != 2 || res.Errors[0] != "iframe boom" || res.Errors[1] != "console boom" {
		t.Fatalf("expected merged iframe + CDP errors, got: %+v", res.Errors)
	}
	written, err := os.ReadFile(outPNG)
	if err != nil || !bytes.Equal(written, fakePNG) {
		t.Fatalf("written PNG mismatch: err=%v len=%d", err, len(written))
	}
}

func TestPluginDevWatchJSONTypesFoldingAndApprovalRequired(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeMinimalTSXPlugin(t, dir, "watch-json")

	bundleBefore, err := plugin.ReadDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr syncBuffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var logBatchSent atomic.Bool
	reloadedCh := make(chan struct{}, 4)
	var registerCalls atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- runDevWatch(ctx, devWatchOptions{
			Directory: dir,
			Interval:  15 * time.Millisecond,
			Debounce:  25 * time.Millisecond,
			JSON:      true,
			HostURL:   "http://127.0.0.1:5031",
			Stdout:    &stdout,
			Stderr:    &stderr,
			Validate:  plugin.ValidateLocalPackage,
			RegisterDev: func(_ context.Context, _ string) (string, error) {
				if registerCalls.Add(1) >= 2 {
					reloadedCh <- struct{}{}
				}
				return `{"name":"watch-json"}`, nil
			},
			FetchLogs: func(_ context.Context, _ string, since int64) ([]platform.PluginLogEntry, error) {
				if logBatchSent.Swap(true) || since > 0 {
					return nil, nil
				}
				ts := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
				return []platform.PluginLogEntry{
					{Seq: 1, Timestamp: ts, Source: "view", Level: "error", Frame: "main", Location: "src/app.tsx:8:5", Message: "boom"},
					{Seq: 2, Timestamp: ts, Source: "view", Level: "error", Frame: "main", Location: "src/app.tsx:8:5", Message: "boom"},
					{Seq: 3, Timestamp: ts, Source: "view", Level: "error", Frame: "main", Location: "src/app.tsx:8:5", Message: "boom"},
				}, nil
			},
		})
	}()

	waitForEvent := func(predicate func(string) bool, desc string) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			if predicate(stdout.String()) {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("watcher exited early while waiting for %s: %v stdout=%s stderr=%s", desc, err, stdout.String(), stderr.String())
			case <-deadline:
				t.Fatalf("timed out waiting for %s; stdout=%s stderr=%s", desc, stdout.String(), stderr.String())
			case <-time.After(15 * time.Millisecond):
			}
		}
	}

	waitForEvent(func(s string) bool {
		return strings.Contains(s, `"event":"loaded"`) && strings.Contains(s, `"event":"log"`)
	}, "loaded and folded log")

	for _, typeFile := range []string{"morning.d.ts", "morning-client.ts", "morning-jsx-preact.d.ts", "morning-jsx-react.d.ts"} {
		if _, err := os.Stat(filepath.Join(dir, ".morning", "types", typeFile)); err != nil {
			t.Fatalf("expected .morning/types/%s to be auto-generated: %v", typeFile, err)
		}
	}
	bundleAfterTypes, err := plugin.ReadDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundleAfterTypes.Files) != len(bundleBefore.Files) {
		t.Fatalf(".morning/types must be ignored by ReadDirectory: before=%d after=%d", len(bundleBefore.Files), len(bundleAfterTypes.Files))
	}

	appFile := filepath.Join(dir, "src", "app.tsx")
	origApp, err := os.ReadFile(appFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appFile, []byte("import { useState } from \"react\";\nexport default function App() {\n  const x = ;\n  return <div>{x}</div>;\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	locPattern := regexp.MustCompile(`src/app\.tsx:3:\d+`)
	waitForEvent(func(s string) bool {
		return strings.Contains(s, `"event":"status"`) && strings.Contains(s, `"code":"plugin_invalid"`) && locPattern.MatchString(s)
	}, "status error with file:line:col")

	if err := os.WriteFile(appFile, append(origApp, []byte("\n// ok\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForEvent(func(s string) bool { return strings.Contains(s, `"event":"reloaded"`) }, "reloaded event")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("watcher returned error on cancel: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	foundFoldedLog := false
	for _, line := range lines {
		var ev devWatchEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		if ev.Event == "log" && ev.Count == 3 && strings.Contains(ev.Formatted, "[main] src/app.tsx:8:5 boom ×3") {
			foundFoldedLog = true
		}
	}
	if !foundFoldedLog {
		t.Fatalf("expected folded ×3 log event in NDJSON stream, got:\n%s", stdout.String())
	}

	var approvalOut, approvalErr syncBuffer
	err = runDevWatch(t.Context(), devWatchOptions{
		Directory: dir,
		Interval:  20 * time.Millisecond,
		JSON:      true,
		HostURL:   "http://127.0.0.1:5031",
		Stdout:    &approvalOut,
		Stderr:    &approvalErr,
		Validate:  plugin.ValidateLocalPackage,
		RegisterDev: func(_ context.Context, _ string) (string, error) {
			return "", plugin.ErrApprovalRequired.New("needs host confirmation")
		},
	})
	if pluginExitCode(err) != 3 {
		t.Fatalf("expected exit code 3 for approval_required, got %d (err=%v)", pluginExitCode(err), err)
	}
	if !strings.Contains(approvalOut.String(), `"event":"approval_required"`) || !strings.Contains(approvalOut.String(), "http://127.0.0.1:5031/plugins?package=watch-json") {
		t.Fatalf("expected approval_required NDJSON with host UI URL, got: %s", approvalOut.String())
	}
	cmd := pluginCommands(func() (*platform.Client, error) { return nil, nil })
	devSub, _, err := cmd.Find([]string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	if devSub.Flags().Lookup("approve") != nil {
		t.Fatal("morning plugin dev must NEVER expose an --approve flag")
	}
}

func TestPluginDevCallAndLogsAndUnifiedExitCodes(t *testing.T) {
	var calledPaths []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calledPaths = append(calledPaths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/call":
			var in struct {
				Name string `json:"name"`
			}
			_ = json.UnmarshalRead(r.Body, &in)
			if in.Name == "demo-pkg.viewonly" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"common.not_found","message":"Installed function not found"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"sum\":42}"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/views/plugin/demo-pkg/call":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"from\":\"view\"}"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/plugins/demo-pkg/logs":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"name":"demo-pkg","items":[` +
				`{"seq":1,"timestamp":"2026-12-23T12:00:00Z","source":"view","level":"error","frame":"main","location":"src/app.tsx:4:2","message":"failed"},` +
				`{"seq":2,"timestamp":"2026-12-23T12:00:01Z","source":"view","level":"error","frame":"main","location":"src/app.tsx:4:2","message":"failed"}` +
				`]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	connect := func() (*platform.Client, error) { return platform.New(server.URL, "test-token") }

	var out bytes.Buffer
	callCmd := pluginCommands(connect)
	callCmd.SetOut(&out)
	callCmd.SetArgs([]string{"dev", "call", "demo-pkg", "calc", "--data", `{"a":20,"b":22}`, "--json"})
	if err := callCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("dev call failed: %v", err)
	}
	if !strings.Contains(out.String(), `"sum": 42`) && !strings.Contains(out.String(), `"sum":42`) {
		t.Fatalf("unexpected dev call JSON output: %s", out.String())
	}

	out.Reset()
	viewCallCmd := pluginCommands(connect)
	viewCallCmd.SetOut(&out)
	viewCallCmd.SetArgs([]string{"dev", "call", "demo-pkg", "viewonly", "--json"})
	if err := viewCallCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("dev call view fallback failed: %v", err)
	}
	if !strings.Contains(out.String(), `"view"`) {
		t.Fatalf("expected view fallback output, got: %s", out.String())
	}

	out.Reset()
	logsCmd := pluginCommands(connect)
	logsCmd.SetOut(&out)
	logsCmd.SetArgs([]string{"logs", "demo-pkg", "--json"})
	if err := logsCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin logs failed: %v", err)
	}
	if !strings.Contains(out.String(), "[main] src/app.tsx:4:2 failed ×2") {
		t.Fatalf("expected folded ×2 log in plugin logs JSON, got: %s", out.String())
	}

	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "plugin.json"), []byte(`{"name":"bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var invalidOut, invalidErr bytes.Buffer
	code := execute(t.Context(), []string{"plugin", "validate", "--offline", badDir, "--json"}, strings.NewReader(""), &invalidOut, &invalidErr)
	if code != 2 {
		t.Fatalf("expected exit code 2 for invalid package, got %d (stdout=%q stderr=%q)", code, invalidOut.String(), invalidErr.String())
	}
	if !strings.Contains(invalidOut.String(), `"code":"plugin_invalid"`) {
		t.Fatalf("expected plugin_invalid code in JSON output, got: %s", invalidOut.String())
	}
}

func writeMinimalTSXPlugin(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"` + name + `","version":"0.1.0","description":"TSX demo","ui":{"pages":[{"id":"main","entry":"src/app.tsx","title":"Main"}]}}`
	appTSX := `import { useState } from "react";
export default function App() {
  const [count, setCount] = useState(0);
  return <button onClick={() => setCount((c) => c + 1)}>Count: {count}</button>;
}
`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.tsx"), []byte(appTSX), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPhase3DM2DevWatchPendingApprovalOnMountAndReloadExits3(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeMinimalTSXPlugin(t, dir, "watch-m2")

	var mountOut, mountErr syncBuffer
	err := runDevWatch(t.Context(), devWatchOptions{
		Directory: dir,
		Interval:  15 * time.Millisecond,
		Debounce:  20 * time.Millisecond,
		JSON:      true,
		HostURL:   "http://127.0.0.1:5031",
		Stdout:    &mountOut,
		Stderr:    &mountErr,
		Validate:  plugin.ValidateLocalPackage,
		RegisterDev: func(_ context.Context, _ string) (string, error) {
			return `{"name":"watch-m2"}`, nil
		},
		CheckApproval: func(_ context.Context, _ string) (bool, []string, error) {
			return true, []string{"exec", "view"}, nil
		},
	})
	if pluginExitCode(err) != 3 {
		t.Fatalf("initial mount pending approval must exit 3, got %d (err=%v)", pluginExitCode(err), err)
	}
	if strings.Contains(mountOut.String(), `"event":"loaded"`) {
		t.Fatalf("pending approval on mount must not emit loaded event: %s", mountOut.String())
	}
	if !strings.Contains(mountOut.String(), `"event":"approval_required"`) || !strings.Contains(mountOut.String(), "http://127.0.0.1:5031/plugins?package=watch-m2") {
		t.Fatalf("expected approval_required event with /plugins?package=watch-m2, got: %s", mountOut.String())
	}

	var reloadOut, reloadErr syncBuffer
	var registerCount atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- runDevWatch(t.Context(), devWatchOptions{
			Directory: dir,
			Interval:  15 * time.Millisecond,
			Debounce:  20 * time.Millisecond,
			JSON:      true,
			HostURL:   "http://127.0.0.1:5031",
			Stdout:    &reloadOut,
			Stderr:    &reloadErr,
			Validate:  plugin.ValidateLocalPackage,
			RegisterDev: func(_ context.Context, _ string) (string, error) {
				if registerCount.Add(1) == 1 {
					return `{"name":"watch-m2"}`, nil
				}
				return "", plugin.ErrApprovalRequired.New("escalated capability")
			},
		})
	}()

	deadline := time.After(5 * time.Second)
	for !strings.Contains(reloadOut.String(), `"event":"loaded"`) {
		select {
		case err := <-done:
			t.Fatalf("watcher exited before initial load: %v out=%s", err, reloadOut.String())
		case <-deadline:
			t.Fatalf("timed out waiting for initial load: %s", reloadOut.String())
		case <-time.After(10 * time.Millisecond):
		}
	}

	appFile := filepath.Join(dir, "src", "app.tsx")
	orig, err := os.ReadFile(appFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appFile, append(orig, []byte("\nexport const bump = 1;\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if pluginExitCode(err) != 3 {
			t.Fatalf("reload capability escalation must exit 3, got %d (err=%v)", pluginExitCode(err), err)
		}
		if !strings.Contains(reloadOut.String(), `"event":"approval_required"`) || !strings.Contains(reloadOut.String(), "http://127.0.0.1:5031/plugins?package=watch-m2") {
			t.Fatalf("expected approval_required with /plugins?package=watch-m2 on reload, got: %s", reloadOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("watcher kept waiting instead of exiting 3 on reload approval_required; out=%s", reloadOut.String())
	}
}

func TestPhase3DM4ShotHostChannelAPIPrefixAndBackupHeader(t *testing.T) {
	t.Parallel()
	var gotPath, gotQuery string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Morning-Source", "backup")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"id":"s1"}]}}`))
	}))
	defer upstream.Close()

	client, err := platform.New(upstream.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	loopback, err := startShotLoopbackServer(shotTargetView{
		PluginName:   "ch-demo",
		PageID:       "main",
		DocumentHTML: []byte(`<!doctype html><html><body>ok</body></html>`),
		DocumentCSP:  "sandbox allow-scripts;",
		Upstream:     client,
	}, "light")
	if err != nil {
		t.Fatal(err)
	}
	defer loopback.Close()

	resp, err := http.Get(loopback.APIBaseURL() + "/api/v1/channels/ch_demo/sessions?limit=5")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on channel read via shot proxy, got %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Morning-Source") != "backup" {
		t.Fatalf("expected X-Morning-Source: backup preserved by shot proxy, got %q", resp.Header.Get("X-Morning-Source"))
	}
	mu.Lock()
	p, q := gotPath, gotQuery
	mu.Unlock()
	if p != "/api/v1/channels/ch_demo/sessions" || q != "limit=5" {
		t.Fatalf("unexpected forwarded channel request: path=%q query=%q", p, q)
	}

	hostHTML := renderShotHostHTML(loopback.token, "ch-demo", "light", jsontext.Value(`{"boardTable":"nd_123"}`), map[string]string{"tasks.data": "nd_456"})
	for _, snippet := range []string{
		`"/api/v1/channels/" + encodeURIComponent(channelID) + expanded + qs`,
		`expandChannelPath(rawPath, options.path)`,
		`resp.headers.get("X-Morning-Source") === "backup"`,
		`res.source ? { data: res.data, source: res.source } : { data: res.data }`,
		`msg.kind === "kv.list"`,
		`"kv.list"`,
		`pluginConfig: PLUGIN_CONFIG`,
		`pluginTemplates: PLUGIN_TEMPLATES`,
		`"boardTable":"nd_123"`,
		`"tasks.data":"nd_456"`,
	} {
		if !strings.Contains(hostHTML, snippet) {
			t.Fatalf("shot host HTML missing channel API parity snippet %q", snippet)
		}
	}
}

func TestPhase3DM6OnlineValidateInvalidPackageReturnsExitCode2AndLocation(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"online-broken","version":"0.1.0","description":"Broken","tools":{"calc":{"description":"Calc","script":"src/calc.ts","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"readOnly":true}}}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "calc.ts"), []byte("export default function calc() {\n  const x = ;\n  return { x };\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	home, err := os.MkdirTemp("", "m3d-m6-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	sockDir := filepath.Join(home, "run")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(sockDir, "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"common.invalid_argument","message":"Cannot bundle src/calc.ts: src/calc.ts:2:13: Unexpected \";\""}`))
	}))
	server.Listener = ln
	server.Start()
	defer server.Close()
	t.Setenv("MORNING_HOME", home)

	var jsonOut, jsonErr bytes.Buffer
	codeJSON := execute(t.Context(), []string{"plugin", "validate", dir, "--json"}, strings.NewReader(""), &jsonOut, &jsonErr)
	if codeJSON != 2 {
		t.Fatalf("online validate --json expected exit 2, got %d (stdout=%q stderr=%q)", codeJSON, jsonOut.String(), jsonErr.String())
	}
	var payload struct {
		Error struct {
			Code     string `json:"code"`
			Message  string `json:"message"`
			Location string `json:"location"`
		} `json:"error"`
	}
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON error output: %q (%v)", jsonOut.String(), err)
	}
	if payload.Error.Code != "plugin_invalid" || payload.Error.Location != "src/calc.ts:2:13" || !strings.Contains(payload.Error.Message, "src/calc.ts:2:13") {
		t.Fatalf("unexpected online validate JSON error payload: %+v", payload)
	}

	var textOut, textErr bytes.Buffer
	codeText := execute(t.Context(), []string{"plugin", "validate", dir}, strings.NewReader(""), &textOut, &textErr)
	if codeText != 2 || !strings.Contains(textErr.String(), "src/calc.ts:2:13") {
		t.Fatalf("online validate text expected exit 2 with location, got code=%d stderr=%q", codeText, textErr.String())
	}
}
