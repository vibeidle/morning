package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func repoRootDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func testBinaryPath(dir, name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name)
}

func TestChannelCreateScaffoldsAndRejectsT1(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lang      string
		transport string
		tier      string
		wantFile  string
	}{
		{"go-yamux-t2", "go", "yamux", "t2", "main.go"},
		{"go-stdio-t2", "go", "stdio", "t2", "main.go"},
		{"go-ws-t2", "go", "ws", "t2", "main.go"},
		{"ts-stdio-t2", "ts", "stdio", "t2", "channel.ts"},
		{"ts-ws-t2", "ts", "ws", "t2", "channel.ts"},
		{"py-stdio-t0", "python", "stdio", "t0", "channel.py"},
		{"py-stdio-t3", "python", "stdio", "t3", "channel.py"},
		{"py-ws-t2", "python", "ws", "t2", "channel.py"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outDir := filepath.Join(t.TempDir(), tc.name)
			var stdout, stderr bytes.Buffer
			code := execute(t.Context(), []string{
				"channel", "create", tc.name,
				"--lang", tc.lang,
				"--transport", tc.transport,
				"--tier", tc.tier,
				"--out", outDir,
			}, nil, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("create failed: code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
			if _, err := os.Stat(filepath.Join(outDir, tc.wantFile)); err != nil {
				t.Fatalf("missing generated file %s: %v", tc.wantFile, err)
			}
		})
	}

	var stdout, stderr bytes.Buffer
	if code := execute(t.Context(), []string{"channel", "create", "bad", "--lang", "python", "--transport", "stdio", "--tier", "t1", "--out", t.TempDir()}, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("T1 tier should be rejected with exit code 1, got code=%d stderr=%s", code, &stderr)
	}
	if !strings.Contains(stderr.String(), "T1") {
		t.Fatalf("expected T1 rejection message, got %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := execute(t.Context(), []string{"channel", "create", "badpy", "--lang", "python", "--transport", "yamux", "--out", t.TempDir()}, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("python+yamux should be rejected, got code=%d stderr=%s", code, &stderr)
	}
}

func TestChannelCheckRealPythonStdioLive(t *testing.T) {
	t.Parallel()
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 binary not installed; skipping live Python conformance test")
	}

	for _, tier := range []string{"t0", "t2", "t3"} {
		t.Run("tier_"+tier, func(t *testing.T) {
			t.Parallel()
			outDir := filepath.Join(t.TempDir(), "py-"+tier)
			var createOut, createErr bytes.Buffer
			if code := execute(t.Context(), []string{
				"channel", "create", "pydemo",
				"--lang", "python",
				"--transport", "stdio",
				"--tier", tier,
				"--out", outDir,
			}, nil, &createOut, &createErr); code != 0 {
				t.Fatalf("channel create failed: code=%d stderr=%s", code, &createErr)
			}

			script := filepath.Join(outDir, "channel.py")
			var checkOut, checkErr bytes.Buffer
			code := execute(t.Context(), []string{
				"channel", "check",
				"--transport", "stdio",
				"--tier", tier,
				"--json",
				"--", pythonPath, script,
			}, nil, &checkOut, &checkErr)
			if code != 0 {
				t.Fatalf("channel check failed for Python %s: code=%d stdout=%s stderr=%s", tier, code, &checkOut, &checkErr)
			}
			var env struct {
				Code string             `json:"code"`
				Data channelCheckReport `json:"data"`
			}
			if err := json.Unmarshal(checkOut.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal check envelope: %v\nraw=%s", err, &checkOut)
			}
			if env.Code != "ok" {
				t.Fatalf("expected envelope code ok, got %q raw=%s", env.Code, &checkOut)
			}
			report := env.Data
			if !report.Passed || report.Tier != tier || report.Transport != "stdio" || report.Uncovered != 0 {
				t.Fatalf("unexpected report: %+v", report)
			}
		})
	}

	t.Run("bad_stdout_hygiene_fails", func(t *testing.T) {
		t.Parallel()
		badScript := filepath.Join(t.TempDir(), "bad.py")
		if err := os.WriteFile(badScript, []byte("import sys\nprint('stray debug log on stdout', flush=True)\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		var checkOut, checkErr bytes.Buffer
		code := execute(t.Context(), []string{
			"channel", "check",
			"--transport", "stdio",
			"--json",
			"--", pythonPath, badScript,
		}, nil, &checkOut, &checkErr)
		if code == 0 {
			t.Fatalf("expected non-JSON stdout script to fail check, got stdout=%s", &checkOut)
		}
		var env struct {
			Code    string             `json:"code"`
			Message string             `json:"message"`
			Data    channelCheckReport `json:"data"`
		}
		if err := json.Unmarshal(checkOut.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal check failure envelope: %v\nraw=%s", err, &checkOut)
		}
		if env.Code != "common.invalid_argument" || env.Message == "" {
			t.Fatalf("unexpected failure envelope: %+v raw=%s", env, &checkOut)
		}
		report := env.Data
		if report.Passed {
			t.Fatalf("expected report.Passed=false, got %+v", report)
		}
		foundHygiene := false
		for _, c := range report.Checks {
			if c.Name == "stdout_hygiene" && c.Status == "fail" {
				foundHygiene = true
			}
		}
		if !foundHygiene {
			t.Fatalf("expected stdout_hygiene failure in report: %+v", report)
		}
	})

	t.Run("incompatible_initialize_version_rejected", func(t *testing.T) {
		t.Parallel()
		badInit := filepath.Join(t.TempDir(), "bad_init.py")
		src := `import json, sys
for line in sys.stdin:
    msg = json.loads(line)
    sys.stdout.write(json.dumps({"jsonrpc":"2.0","id":msg["id"],"result":{"protocolVersion":"wrong.v99"}}) + "\n")
    sys.stdout.flush()
`
		if err := os.WriteFile(badInit, []byte(src), 0o755); err != nil {
			t.Fatal(err)
		}
		var checkOut, checkErr bytes.Buffer
		code := execute(t.Context(), []string{
			"channel", "check",
			"--transport", "stdio",
			"--json",
			"--", pythonPath, badInit,
		}, nil, &checkOut, &checkErr)
		if code == 0 {
			t.Fatalf("incompatible protocolVersion unexpectedly passed: %s", &checkOut)
		}
		var env struct {
			Code    string              `json:"code"`
			Message string              `json:"message"`
			Data    *channelCheckReport `json:"data"`
		}
		if err := json.Unmarshal(checkOut.Bytes(), &env); err != nil || env.Code != "common.invalid_argument" || env.Message == "" || env.Data == nil || env.Data.Passed {
			t.Fatalf("expected failed report envelope for incompatible protocolVersion, got %+v err=%v raw=%s", env, err, &checkOut)
		}
	})

	t.Run("invalid_transport_emits_single_failure_envelope", func(t *testing.T) {
		t.Parallel()
		var out, stderr bytes.Buffer
		code := execute(t.Context(), []string{"channel", "check", "--json", "--transport", "invalid", "--", "ignored"}, nil, &out, &stderr)
		if code != 1 {
			t.Fatalf("code=%d want=1 stdout=%s stderr=%s", code, &out, &stderr)
		}
		var env struct {
			Code    string              `json:"code"`
			Message string              `json:"message"`
			Data    *channelCheckReport `json:"data"`
		}
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("expected single JSON envelope on stdout: %v raw=%s", err, &out)
		}
		if env.Code != "common.invalid_argument" || env.Message == "" || env.Data == nil || env.Data.Passed {
			t.Fatalf("unexpected invalid transport envelope: %+v raw=%s", env, &out)
		}
	})

	t.Run("parse_failure_respects_json_flag_in_any_order_and_boundary", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			args     []string
			wantJSON bool
		}{
			{"json-after-bad-flag", []string{"channel", "check", "--timeout", "oops", "--json", "--", "ignored"}, true},
			{"json-before-bad-flag", []string{"channel", "check", "--json", "--timeout", "oops", "--", "ignored"}, true},
			{"json-false-disables-envelope", []string{"channel", "check", "--timeout", "oops", "--json=false", "--", "ignored"}, false},
			{"json-after-dash-ignored", []string{"channel", "check", "--timeout", "oops", "--", "--json"}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var out, stderr bytes.Buffer
				code := execute(t.Context(), tc.args, nil, &out, &stderr)
				if code != 2 {
					t.Fatalf("%s: code=%d want=2 stdout=%s stderr=%s", tc.name, code, &out, &stderr)
				}
				if !tc.wantJSON {
					if strings.TrimSpace(out.String()) != "" {
						t.Fatalf("%s: expected empty stdout, got %q", tc.name, out.String())
					}
					return
				}
				var env struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				}
				if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Code != "common.invalid_argument" || env.Message == "" {
					t.Fatalf("%s: expected single invalid_argument envelope, err=%v env=%+v raw=%q", tc.name, err, env, out.String())
				}
			})
		}
	})
}

func TestChannelCheckNegativeIncompleteAndNonDeltaTargets(t *testing.T) {
	t.Parallel()
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}

	t.Run("incomplete_t2_missing_get_tools_refused", func(t *testing.T) {
		t.Parallel()
		script := filepath.Join(t.TempDir(), "incomplete_t2.py")
		src := `import json, sys
for line in sys.stdin:
    msg = json.loads(line)
    m = msg.get("method")
    rid = msg.get("id")
    if rid is None: continue
    if m == "initialize": res = {"protocolVersion": "morning.jsonrpc.v1"}
    elif m == "ping": res = {}
    elif m == "tools/list": res = {"tools": [{"name":"message.send"},{"name":"session.list"},{"name":"message.list"}]}
    elif m == "tools/call":
        args = (msg.get("params") or {}).get("arguments") or {}
        if args.get("after") or args.get("before") and args.get("before") != "END":
            sys.stdout.write(json.dumps({"jsonrpc":"2.0","id":rid,"error":{"code":400,"message":"bad cursor"}}) + "\n")
            sys.stdout.flush()
            continue
        res = {"data": {"items": [], "pagination": {"has_more_before": False, "has_more_after": False}, "total": 0}}
    else: res = {}
    sys.stdout.write(json.dumps({"jsonrpc":"2.0","id":rid,"result":res}) + "\n")
    sys.stdout.flush()
`
		if err := os.WriteFile(script, []byte(src), 0o755); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code := execute(t.Context(), []string{"channel", "check", "--transport", "stdio", "--tier", "t2", "--json", "--", pythonPath, script}, nil, &out, &stderr)
		if code == 0 {
			t.Fatalf("incomplete T2 target unexpectedly passed --tier t2: %s", &out)
		}
		var env struct {
			Code    string             `json:"code"`
			Message string             `json:"message"`
			Data    channelCheckReport `json:"data"`
		}
		if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Code != "common.invalid_argument" || env.Message == "" {
			t.Fatalf("unmarshal failure envelope: %v env=%+v raw=%s", err, env, &out)
		}
		report := env.Data
		if report.Passed || report.Tier == "t2" {
			t.Fatalf("expected tier != t2 and passed=false, got %+v", report)
		}
		foundUncovered := false
		for _, c := range report.Checks {
			if c.Name == "filter_hash_tamper" && c.Status == "uncovered" {
				foundUncovered = true
			}
		}
		if !foundUncovered {
			t.Fatalf("expected filter_hash_tamper to be marked uncovered, got %+v", report)
		}
	})

	t.Run("non_delta_t3_reports_uncovered_and_refuses_t3_pass", func(t *testing.T) {
		t.Parallel()
		outDir := filepath.Join(t.TempDir(), "py-t3-nodelta")
		var createOut, createErr bytes.Buffer
		if code := execute(t.Context(), []string{"channel", "create", "nodelta", "--lang", "python", "--transport", "stdio", "--tier", "t3", "--out", outDir}, nil, &createOut, &createErr); code != 0 {
			t.Fatalf("create failed: %s", &createErr)
		}
		script := filepath.Join(outDir, "channel.py")
		raw, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		patched := strings.Replace(string(raw), `delta_sent = False`, `delta_sent = True`, 1)
		if err := os.WriteFile(script, []byte(patched), 0o755); err != nil {
			t.Fatal(err)
		}

		var out, stderr bytes.Buffer
		code := execute(t.Context(), []string{"channel", "check", "--transport", "stdio", "--tier", "t3", "--json", "--", pythonPath, script}, nil, &out, &stderr)
		if code == 0 {
			t.Fatalf("non-delta T3 target unexpectedly passed --tier t3: %s", &out)
		}
		var env struct {
			Code    string             `json:"code"`
			Message string             `json:"message"`
			Data    channelCheckReport `json:"data"`
		}
		if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Code != "common.invalid_argument" || env.Message == "" {
			t.Fatalf("unmarshal failure envelope: %v env=%+v raw=%s", err, env, &out)
		}
		report := env.Data
		if report.Passed || report.Uncovered == 0 {
			t.Fatalf("expected passed=false and uncovered>0, got %+v", report)
		}
		foundUncovered := false
		for _, c := range report.Checks {
			if c.Name == "sync_delta_events" && c.Status == "uncovered" {
				foundUncovered = true
			}
		}
		if !foundUncovered {
			t.Fatalf("expected sync_delta_events=uncovered, got %+v", report)
		}
	})
}

func TestChannelCreatePythonWSNoRedirectBearerLeak(t *testing.T) {
	t.Parallel()
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	outDir := filepath.Join(t.TempDir(), "py-ws-redir")
	var createOut, createErr bytes.Buffer
	if code := execute(t.Context(), []string{"channel", "create", "pyws", "--lang", "python", "--transport", "ws", "--tier", "t2", "--out", outDir}, nil, &createOut, &createErr); code != 0 {
		t.Fatalf("create failed: %s", &createErr)
	}

	var targetHits atomic.Int32
	var leakedAuth atomic.Bool
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			leakedAuth.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	defer originSrv.Close()

	cmd := exec.Command(pythonPath, "-c", `
import importlib.util, sys
spec = importlib.util.spec_from_file_location("ch", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
try:
    mod.register(base_url=sys.argv[2], api_key="sk-secret-bearer")
    sys.exit(2)
except Exception as exc:
    if "Redirects are refused" not in str(exc) and "307" not in str(exc):
        sys.stderr.write(str(exc))
        sys.exit(3)
`, filepath.Join(outDir, "channel.py"), originSrv.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python WS redirect refusal failed: %v\noutput=%s", err, string(out))
	}
	if targetHits.Load() != 0 || leakedAuth.Load() {
		t.Fatalf("redirect target was contacted (hits=%d, leakedAuth=%v)", targetHits.Load(), leakedAuth.Load())
	}

	kwCmd := exec.Command(pythonPath, "-c", `
import importlib.util, sys
spec = importlib.util.spec_from_file_location("ch", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
def connect_v14(uri, *, additional_headers=None, subprotocols=None, max_size=None): pass
def connect_v13(uri, *, extra_headers=None, subprotocols=None, max_size=None): pass
hdrs = {"X-Channel-ID": "ch_1"}
k14 = mod._ws_connect_kwargs(connect_v14, hdrs)
assert k14.get("additional_headers") == hdrs and "extra_headers" not in k14, k14
k13 = mod._ws_connect_kwargs(connect_v13, hdrs)
assert k13.get("extra_headers") == hdrs and "additional_headers" not in k13, k13
`, filepath.Join(outDir, "channel.py"))
	if out, err := kwCmd.CombinedOutput(); err != nil {
		t.Fatalf("python WS header-kwarg compatibility check failed: %v\noutput=%s", err, string(out))
	}
}

func TestChannelCheckRealPythonWSLive(t *testing.T) {
	t.Parallel()
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 binary not installed; skipping live Python WS conformance test")
	}
	if err := exec.Command(pythonPath, "-c", "import websockets").Run(); err != nil {
		t.Skip("python3 websockets package not installed; skipping live Python WS conformance test")
	}

	for _, tier := range []string{"t0", "t2", "t3"} {
		t.Run("tier_"+tier, func(t *testing.T) {
			t.Parallel()
			outDir := filepath.Join(t.TempDir(), "py-ws-"+tier)
			var createOut, createErr bytes.Buffer
			if code := execute(t.Context(), []string{
				"channel", "create", "pywsdemo",
				"--lang", "python",
				"--transport", "ws",
				"--tier", tier,
				"--out", outDir,
			}, nil, &createOut, &createErr); code != 0 {
				t.Fatalf("channel create python/ws %s failed: code=%d stderr=%s", tier, code, &createErr)
			}

			script := filepath.Join(outDir, "channel.py")
			var checkOut, checkErr bytes.Buffer
			code := execute(t.Context(), []string{
				"channel", "check",
				"--transport", "ws",
				"--tier", tier,
				"--json",
				"--", pythonPath, script,
			}, nil, &checkOut, &checkErr)
			if code != 0 {
				t.Fatalf("channel check python/ws %s failed: code=%d stdout=%s stderr=%s", tier, code, &checkOut, &checkErr)
			}
			var env struct {
				Code string             `json:"code"`
				Data channelCheckReport `json:"data"`
			}
			if err := json.Unmarshal(checkOut.Bytes(), &env); err != nil || env.Code != "ok" {
				t.Fatalf("unmarshal check envelope: %v env=%+v\nraw=%s", err, env, &checkOut)
			}
			report := env.Data
			if !report.Passed || report.Tier != tier || report.Transport != "ws" || report.Uncovered != 0 {
				t.Fatalf("unexpected report: %+v", report)
			}
		})
	}
}

func TestChannelCreateAllGoAndTSScaffoldsBuildAndPassCheck(t *testing.T) {
	t.Parallel()
	root := repoRootDir(t)

	for _, tier := range []string{"t0", "t2", "t3"} {
		t.Run("go_stdio_"+tier, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "gostdio")
			var out, stderr bytes.Buffer
			if code := execute(t.Context(), []string{"channel", "create", "gostdio", "--lang", "go", "--transport", "stdio", "--tier", tier, "--out", dir}, nil, &out, &stderr); code != 0 {
				t.Fatalf("create go/stdio %s: %s", tier, &stderr)
			}
			bin := testBinaryPath(dir, "gostdio-bin")
			build := exec.Command("go", "build", "-o", bin, ".")
			build.Dir = dir
			if bOut, err := build.CombinedOutput(); err != nil {
				t.Fatalf("go build go/stdio %s failed: %v\n%s", tier, err, string(bOut))
			}
			out.Reset()
			stderr.Reset()
			if code := execute(t.Context(), []string{"channel", "check", "--transport", "stdio", "--tier", tier, "--json", "--", bin}, nil, &out, &stderr); code != 0 {
				t.Fatalf("check go/stdio %s failed: code=%d out=%s stderr=%s", tier, code, &out, &stderr)
			}
		})
	}

	t.Run("go_ws_t3", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "gows")
		var out, stderr bytes.Buffer
		if code := execute(t.Context(), []string{"channel", "create", "gows", "--lang", "go", "--transport", "ws", "--tier", "t3", "--out", dir}, nil, &out, &stderr); code != 0 {
			t.Fatalf("create go/ws t3: %s", &stderr)
		}
		bin := testBinaryPath(dir, "gows-bin")
		sumData, err := os.ReadFile(filepath.Join(root, "go.sum"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go.sum"), sumData, 0o644); err != nil {
			t.Fatal(err)
		}
		build := exec.Command("go", "build", "-mod=mod", "-o", bin, ".")
		build.Dir = dir
		if bOut, err := build.CombinedOutput(); err != nil {
			t.Fatalf("go build go/ws t3 failed: %v\n%s", err, string(bOut))
		}
		out.Reset()
		stderr.Reset()
		if code := execute(t.Context(), []string{"channel", "check", "--transport", "ws", "--tier", "t3", "--json", "--", bin}, nil, &out, &stderr); code != 0 {
			t.Fatalf("check go/ws t3 failed: code=%d out=%s stderr=%s", code, &out, &stderr)
		}
	})

	for _, tier := range []string{"t0", "t2", "t3"} {
		t.Run("go_yamux_"+tier, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "goyamux")
			var out, stderr bytes.Buffer
			if code := execute(t.Context(), []string{"channel", "create", "goyamux", "--lang", "go", "--transport", "yamux", "--tier", tier, "--out", dir}, nil, &out, &stderr); code != 0 {
				t.Fatalf("create go/yamux %s: %s", tier, &stderr)
			}
			modPath := filepath.Join(dir, "go.mod")
			modRaw, err := os.ReadFile(modPath)
			if err != nil {
				t.Fatal(err)
			}
			modRaw = append(modRaw, []byte("\nreplace github.com/vibeidle/morning => "+root+"\n")...)
			if err := os.WriteFile(modPath, modRaw, 0o644); err != nil {
				t.Fatal(err)
			}
			sumData, err := os.ReadFile(filepath.Join(root, "go.sum"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "go.sum"), sumData, 0o644); err != nil {
				t.Fatal(err)
			}
			bin := testBinaryPath(dir, "goyamux-bin")
			build := exec.Command("go", "build", "-mod=mod", "-o", bin, ".")
			build.Dir = dir
			if bOut, err := build.CombinedOutput(); err != nil {
				t.Fatalf("go build go/yamux %s failed: %v\n%s", tier, err, string(bOut))
			}
			out.Reset()
			stderr.Reset()
			if code := execute(t.Context(), []string{"channel", "check", "--transport", "yamux", "--tier", tier, "--json", "--", bin}, nil, &out, &stderr); code != 0 {
				t.Fatalf("check go/yamux %s failed: code=%d out=%s stderr=%s", tier, code, &out, &stderr)
			}
		})
	}

	if nodePath, err := exec.LookPath("node"); err == nil {
		for _, tc := range []struct {
			transport string
			tier      string
		}{
			{"stdio", "t0"},
			{"stdio", "t2"},
			{"stdio", "t3"},
			{"ws", "t2"},
			{"ws", "t3"},
		} {
			t.Run("ts_"+tc.transport+"_"+tc.tier, func(t *testing.T) {
				t.Parallel()
				dir := filepath.Join(t.TempDir(), "tsdemo")
				var out, stderr bytes.Buffer
				if code := execute(t.Context(), []string{"channel", "create", "tsdemo", "--lang", "ts", "--transport", tc.transport, "--tier", tc.tier, "--out", dir}, nil, &out, &stderr); code != 0 {
					t.Fatalf("create ts/%s %s: %s", tc.transport, tc.tier, &stderr)
				}
				out.Reset()
				stderr.Reset()
				if code := execute(t.Context(), []string{"channel", "check", "--transport", tc.transport, "--tier", tc.tier, "--json", "--", nodePath, filepath.Join(dir, "channel.ts")}, nil, &out, &stderr); code != 0 {
					t.Fatalf("check ts/%s %s failed: code=%d out=%s stderr=%s", tc.transport, tc.tier, code, &out, &stderr)
				}
			})
		}
	}
}

func TestChannelCheckDirectWebSocketSubprotocol(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream, err := channelrpc.AcceptWebSocket(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{
			Handler: func(_ context.Context, method string, _ jsontext.Value) (any, error) {
				switch method {
				case channelrpc.MethodInitialize:
					return channelrpc.InitializeResult{ProtocolVersion: channelrpc.Subprotocol}, nil
				case channelrpc.MethodPing:
					return map[string]any{}, nil
				case channelrpc.MethodToolsList:
					return map[string]any{"tools": []map[string]any{{"name": "channel.info"}, {"name": "message.send"}}}, nil
				case channelrpc.MethodChannelInfo:
					return map[string]any{"displayName": "WS Demo", "selfID": "u1"}, nil
				default:
					return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "not found"}
				}
			},
		})
		<-peer.Done()
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	var out, stderr bytes.Buffer
	code := execute(t.Context(), []string{"channel", "check", "--transport", "ws", "--tier", "t0", "--json", wsURL}, nil, &out, &stderr)
	if code != 0 {
		t.Fatalf("ws channel check failed: code=%d out=%s stderr=%s", code, &out, &stderr)
	}
	var env struct {
		Code string             `json:"code"`
		Data channelCheckReport `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Code != "ok" || !env.Data.Passed || env.Data.Tier != "t0" {
		t.Fatalf("unexpected ws report envelope: %+v err=%v raw=%s", env, err, &out)
	}
}

func TestChannelCheckYamuxURLDialsExactEndpoint(t *testing.T) {
	t.Parallel()
	startYamuxEndpoint := func(name string) (*httptest.Server, *atomic.Int32) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
				InsecureSkipVerify: true,
				Subprotocols:       []string{tunnel.SubprotocolYamux},
			})
			if err != nil {
				return
			}
			cfg := yamux.DefaultConfig()
			cfg.LogOutput = io.Discard
			mux, err := yamux.Server(websocket.NetConn(context.Background(), conn, websocket.MessageBinary), cfg, nil)
			if err != nil {
				_ = conn.Close(websocket.StatusInternalError, "")
				return
			}
			handler := http.NewServeMux()
			handler.HandleFunc("/tools", func(rw http.ResponseWriter, _ *http.Request) {
				rw.Header().Set("Content-Type", "application/json")
				_, _ = rw.Write([]byte(`{"code":"ok","data":{"items":[{"name":"channel.info"},{"name":"message.send"}]}}`))
			})
			handler.HandleFunc("/call", func(rw http.ResponseWriter, _ *http.Request) {
				rw.Header().Set("Content-Type", "application/json")
				_, _ = rw.Write([]byte(`{"code":"ok","data":{"displayName":"` + name + `","selfID":"u1"}}`))
			})
			httpSrv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
			_ = httpSrv.Serve(mux)
			_ = mux.Close()
		}))
		t.Cleanup(srv.Close)
		return srv, &hits
	}

	srvA, hitsA := startYamuxEndpoint("endpoint-A")
	srvB, hitsB := startYamuxEndpoint("endpoint-B")

	var out, stderr bytes.Buffer
	code := execute(t.Context(), []string{"channel", "check", "--transport", "yamux", "--tier", "t0", "--json", srvA.URL}, nil, &out, &stderr)
	if code != 0 {
		t.Fatalf("yamux URL check on A failed: code=%d out=%s stderr=%s", code, &out, &stderr)
	}
	if hitsA.Load() != 1 || hitsB.Load() != 0 {
		t.Fatalf("after checking A: hitsA=%d hitsB=%d, want 1 and 0", hitsA.Load(), hitsB.Load())
	}

	out.Reset()
	stderr.Reset()
	code = execute(t.Context(), []string{"channel", "check", "--transport", "yamux", "--tier", "t0", "--json", srvB.URL}, nil, &out, &stderr)
	if code != 0 {
		t.Fatalf("yamux URL check on B failed: code=%d out=%s stderr=%s", code, &out, &stderr)
	}
	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("after checking B: hitsA=%d hitsB=%d, want 1 and 1", hitsA.Load(), hitsB.Load())
	}
}

func TestChannelCreateWithUIScaffolds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		lang      string
		transport string
		mainFile  string
		wantToken string
	}{
		{"go-yamux-ui", "go", "yamux", "main.go", "svc.Files("},
		{"go-stdio-ui", "go", "stdio", "main.go", `"morning/file.read"`},
		{"go-ws-ui", "go", "ws", "main.go", `"morning/file.read"`},
		{"ts-stdio-ui", "ts", "stdio", "channel.ts", `"morning/file.read"`},
		{"ts-ws-ui", "ts", "ws", "channel.ts", `"morning/file.read"`},
		{"py-stdio-ui", "python", "stdio", "channel.py", `"morning/file.read"`},
		{"py-ws-ui", "python", "ws", "channel.py", `"morning/file.read"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outDir := filepath.Join(t.TempDir(), tc.name)
			var stdout, stderr bytes.Buffer
			code := execute(t.Context(), []string{
				"channel", "create", tc.name,
				"--lang", tc.lang,
				"--transport", tc.transport,
				"--with-ui",
				"--out", outDir,
			}, nil, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("create --with-ui failed: code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
			var res channelCreateResult
			if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
				t.Fatalf("unmarshal create result: %v", err)
			}
			if !res.WithUI {
				t.Fatalf("expected withUI=true in result: %+v", res)
			}
			uiBytes, err := os.ReadFile(filepath.Join(outDir, "ui", "index.html"))
			if err != nil {
				t.Fatalf("missing ui/index.html: %v", err)
			}
			uiText := string(uiBytes)
			for _, tag := range []string{"<mk-split-pane", "<mk-scroll-view", "mk-markdown", "<mk-composer", "window.morningKit"} {
				if !strings.Contains(uiText, tag) {
					t.Fatalf("ui/index.html missing %q", tag)
				}
			}
			mainBytes, err := os.ReadFile(filepath.Join(outDir, tc.mainFile))
			if err != nil {
				t.Fatalf("missing %s: %v", tc.mainFile, err)
			}
			mainText := string(mainBytes)
			if (!strings.Contains(mainText, "ui://manifest") && !strings.Contains(mainText, "svc.UI(")) || !strings.Contains(mainText, tc.wantToken) {
				t.Fatalf("%s missing ui://manifest/svc.UI or %s", tc.mainFile, tc.wantToken)
			}
		})
	}

	verifyStdioUI := func(t *testing.T, lang string, cmdBin string, cmdArgs []string, outDir string) {
		t.Helper()
		uiBytes, err := os.ReadFile(filepath.Join(outDir, "ui", "index.html"))
		if err != nil {
			t.Fatalf("read ui/index.html: %v", err)
		}
		wantSum := sha256.Sum256(uiBytes)
		wantSHA := hex.EncodeToString(wantSum[:])

		cmd := exec.CommandContext(t.Context(), cmdBin, cmdArgs...)
		cmd.Dir = outDir
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		if err := cmd.Start(); err != nil {
			t.Fatalf("start %s stdio: %v", lang, err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

		reader := bufio.NewReader(stdout)
		rpc := func(id int, method string, params any) map[string]jsontext.Value {
			req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
			if _, err := stdin.Write(append(req, '\n')); err != nil {
				t.Fatalf("write %s: %v (stderr=%s)", method, err, &errBuf)
			}
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read %s: %v (stderr=%s)", method, err, &errBuf)
			}
			var env map[string]jsontext.Value
			if err := json.Unmarshal(line, &env); err != nil {
				t.Fatalf("unmarshal %s: %v raw=%s", method, err, line)
			}
			if _, hasErr := env["error"]; hasErr {
				t.Fatalf("%s returned RPC error: %s", method, line)
			}
			return env
		}

		_ = rpc(1, "initialize", map[string]any{})
		listEnv := rpc(2, "resources/list", map[string]any{})
		var listRes struct {
			Resources []struct {
				URI      string `json:"uri"`
				Name     string `json:"name"`
				MIMEType string `json:"mimeType"`
			} `json:"resources"`
		}
		if err := json.Unmarshal(listEnv["result"], &listRes); err != nil {
			t.Fatalf("decode resources/list result: %v raw=%s", err, listEnv["result"])
		}
		if len(listRes.Resources) != 1 || listRes.Resources[0].URI != "ui://manifest" || listRes.Resources[0].MIMEType != "application/vnd.morning.ui-manifest+json" {
			t.Fatalf("unexpected %s resources/list: %+v", lang, listRes.Resources)
		}

		readResEnv := rpc(3, "resources/read", map[string]any{"uri": "ui://manifest"})
		var readRes struct {
			Contents []struct {
				URI      string `json:"uri"`
				MIMEType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"contents"`
		}
		if err := json.Unmarshal(readResEnv["result"], &readRes); err != nil || len(readRes.Contents) != 1 {
			t.Fatalf("decode resources/read result: %v raw=%s", err, readResEnv["result"])
		}
		var manifestWrap struct {
			UI struct {
				Document string `json:"document"`
				SHA256   string `json:"sha256"`
				Bridge   int    `json:"bridge"`
			} `json:"ui"`
		}
		if err := json.Unmarshal([]byte(readRes.Contents[0].Text), &manifestWrap); err != nil {
			t.Fatalf("decode UI manifest text: %v raw=%s", err, readRes.Contents[0].Text)
		}
		if manifestWrap.UI.Bridge != 1 || manifestWrap.UI.SHA256 != wantSHA || !strings.HasPrefix(manifestWrap.UI.Document, "media://file_") {
			t.Fatalf("unexpected %s UI manifest: %+v wantSHA=%s", lang, manifestWrap.UI, wantSHA)
		}

		fileID := strings.TrimPrefix(manifestWrap.UI.Document, "media://")
		readEnv := rpc(4, "morning/file.read", map[string]any{"fileID": fileID})
		var fileRes channelrpc.FileReadResult
		if err := json.Unmarshal(readEnv["result"], &fileRes); err != nil {
			t.Fatalf("decode morning/file.read: %v raw=%s", err, readEnv["result"])
		}
		decoded, err := base64.StdEncoding.DecodeString(fileRes.Data)
		if err != nil {
			t.Fatalf("decode base64: %v", err)
		}
		if !bytes.Equal(decoded, uiBytes) || !fileRes.EOF || fileRes.ContentType != "text/html; charset=utf-8" {
			t.Fatalf("%s morning/file.read mismatch: len=%d want=%d eof=%v ct=%q", lang, len(decoded), len(uiBytes), fileRes.EOF, fileRes.ContentType)
		}
		_ = stdin.Close()
	}

	if pyBin, err := exec.LookPath("python3"); err == nil {
		t.Run("live_python_stdio_with_ui", func(t *testing.T) {
			t.Parallel()
			outDir := filepath.Join(t.TempDir(), "py-ui-live")
			var stdout, stderr bytes.Buffer
			if code := execute(t.Context(), []string{"channel", "create", "pyui", "--lang", "python", "--transport", "stdio", "--with-ui", "--out", outDir}, nil, &stdout, &stderr); code != 0 {
				t.Fatalf("create failed: %s", &stderr)
			}
			verifyStdioUI(t, "python", pyBin, []string{filepath.Join(outDir, "channel.py")}, outDir)
		})
	}

	if nodeBin, err := exec.LookPath("node"); err == nil {
		t.Run("live_ts_stdio_with_ui", func(t *testing.T) {
			t.Parallel()
			outDir := filepath.Join(t.TempDir(), "ts-ui-live")
			var stdout, stderr bytes.Buffer
			if code := execute(t.Context(), []string{"channel", "create", "tsui", "--lang", "ts", "--transport", "stdio", "--with-ui", "--out", outDir}, nil, &stdout, &stderr); code != 0 {
				t.Fatalf("create failed: %s", &stderr)
			}
			verifyStdioUI(t, "ts", nodeBin, []string{filepath.Join(outDir, "channel.ts")}, outDir)
		})
	}

	t.Run("live_go_stdio_with_ui", func(t *testing.T) {
		t.Parallel()
		outDir := filepath.Join(t.TempDir(), "go-ui-live")
		var stdout, stderr bytes.Buffer
		if code := execute(t.Context(), []string{"channel", "create", "goui", "--lang", "go", "--transport", "stdio", "--with-ui", "--out", outDir}, nil, &stdout, &stderr); code != 0 {
			t.Fatalf("create failed: %s", &stderr)
		}
		bin := testBinaryPath(outDir, "goui-bin")
		buildCmd := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".")
		buildCmd.Dir = outDir
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("go build stdio --with-ui failed: %v\n%s", err, out)
		}
		verifyStdioUI(t, "go", bin, nil, outDir)
	})

	t.Run("live_go_yamux_with_ui_compiles", func(t *testing.T) {
		t.Parallel()
		outDir := filepath.Join(t.TempDir(), "go-yamux-ui")
		var stdout, stderr bytes.Buffer
		if code := execute(t.Context(), []string{"channel", "create", "goyamuxui", "--lang", "go", "--transport", "yamux", "--with-ui", "--out", outDir}, nil, &stdout, &stderr); code != 0 {
			t.Fatalf("create failed: %s", &stderr)
		}
		modPath := filepath.Join(outDir, "go.mod")
		modBytes, err := os.ReadFile(modPath)
		if err != nil {
			t.Fatal(err)
		}
		modText := string(modBytes) + "\nreplace github.com/vibeidle/morning => " + repoRootDir(t) + "\n"
		if err := os.WriteFile(modPath, []byte(modText), 0o644); err != nil {
			t.Fatal(err)
		}
		if sumBytes, err := os.ReadFile(filepath.Join(repoRootDir(t), "go.sum")); err == nil {
			_ = os.WriteFile(filepath.Join(outDir, "go.sum"), sumBytes, 0o644)
		}
		buildCmd := exec.CommandContext(t.Context(), "go", "build", "-mod=mod", "-o", testBinaryPath(outDir, "yamux-bin"), ".")
		buildCmd.Dir = outDir
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("go build yamux --with-ui failed: %v\n%s", err, out)
		}
	})
}
