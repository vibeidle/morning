//go:build darwin || linux

package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	api "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/internal/testutil/execjobtest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func serviceBundle(name string) model.PluginBundle {
	functions := map[string]model.PluginTool{}
	files := map[string][]byte{"marker": []byte("package directory")}
	for fn, expr := range map[string]string{
		"start_service":    "morning.exec.startService(input)",
		"stop_service":     "morning.exec.stopService(input)",
		"list_services":    "({services:morning.exec.listServices()})",
		"ro_start_service": "morning.exec.startService(input)",
		"ro_stop_service":  "morning.exec.stopService(input)",
	} {
		path := fn + ".js"
		files[path] = []byte("export default input => " + expr)
		readOnly := fn != "start_service" && fn != "stop_service"
		functions[fn] = model.PluginTool{
			Description:  fn,
			Script:       path,
			ReadOnly:     readOnly,
			InputSchema:  jsontext.Value(`{"type":"object"}`),
			OutputSchema: jsontext.Value(`{"type":"object"}`),
		}
	}
	return model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        name,
			Description: "Test managed services",
			Version:     "1.0.0",
			Permissions: []string{model.PluginPermExec},
			Tools:       functions,
		},
		Files: files,
	}
}

func waitUntil(t *testing.T, timeout time.Duration, check func() bool, failure string) {
	t.Helper()
	if timeout < 2*time.Second {
		timeout = 5 * time.Second
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for !check() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal(failure)
		}
	}
}

func readPIDFile(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(string(raw), "\n") {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

func newServicesHTTPServer(t *testing.T, f fixture) *api.Service {
	t.Helper()
	channels, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 5 * time.Second}, f.store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "svc-fixture"}, "", auth.Verifiers{
		Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
			if token == "viewer-token" {
				return &auth.Principal{Subject: "viewer-1", Kind: auth.APIKey, WorkspaceRead: true}, nil
			}
			return nil, errors.ErrUnauthenticated
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := baseconf.HTTPConfig{
		Addr:                     "127.0.0.1:0",
		ReadHeaderTimeoutSeconds: 5,
		ReadTimeoutSeconds:       5,
		WriteTimeoutSeconds:      10,
		IdleTimeoutSeconds:       5,
		ShutdownTimeoutSeconds:   5,
		MaxHeaderBytes:           1 << 20,
	}
	server, err := api.New(api.Deps{
		Config:      cfg,
		Logs:        logs,
		Auth:        authentication,
		Channels:    channels,
		CallTimeout: 2 * time.Second,
		Catalog:     f.catalog,
		Plugins:     f.service,
	})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func httpJSONRequest(t *testing.T, server *api.Service, bearerToken string, method, path string, wantCode int, out any) string {
	t.Helper()
	ctx := t.Context()
	if bearerToken == "" {
		ctx = auth.LocalContext(ctx)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, nil)
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	resp := httptest.NewRecorder()
	server.Handler().ServeHTTP(resp, req)
	if resp.Code != wantCode {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, resp.Code, wantCode, resp.Body.String())
	}
	if out != nil {
		var envelope struct {
			Data jsontext.Value `json:"data"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.Body.String()
}

func TestManagedServiceStartEnvStopAndList(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "svc-env"
		f := setup(t, h)
		f.service.jobGrace = 500 * time.Millisecond
		const fakeSock = "/tmp/morning-test-channel.sock"
		f.service.SetChannelSocketAddress(func() string { return fakeSock })
		install(t, f, serviceBundle(pkg))

		workDir := t.TempDir()
		customCwd := filepath.Join(workDir, "custom-cwd")
		if err := os.MkdirAll(customCwd, 0o755); err != nil {
			t.Fatal(err)
		}
		envOut := filepath.Join(workDir, "env.txt")
		pidFile := filepath.Join(workDir, "worker.pid")
		eofMarker := filepath.Join(workDir, "eof.txt")

		script := execjobtest.Script(t, workDir, "svc-worker", `
printf 'FOO=%s\nDATA=%s\nSUP=%s\nCHAN=%s\nUV=%s\nNPM=%s\nPWD=%s\n' \
  "$FOO" "$MORNING_PLUGIN_DATA_DIR" "$MORNING_SERVICE_SUPERVISED" "$MORNING_CHANNEL_ADDRESS" \
  "$UV_PYTHON_DOWNLOADS" "$NPM_CONFIG_IGNORE_SCRIPTS" "$(pwd)" > "$1"
printf '%s\n' "$$" > "$2"
while IFS= read -r _; do :; done
printf 'eof\n' > "$3"
`)

		in := map[string]any{
			"name": "worker",
			"argv": []string{script, envOut, pidFile, eofMarker},
			"cwd":  customCwd,
			"env": map[string]string{
				"FOO":                        "secret-bar-value",
				"MORNING_PLUGIN_DATA_DIR":    "/caller/override",
				"MORNING_SERVICE_SUPERVISED": "0",
				"MORNING_CHANNEL_ADDRESS":    "/caller/sock",
			},
		}
		started, res := execResult[model.PluginServiceStatus](t, f, pkg, "start_service", in)
		if !res.WriteAttempted || started.Package != pkg || started.Name != "worker" || started.Phase != model.PluginServicePhaseRunning || started.DesiredState != model.PluginServiceDesiredRunning {
			t.Fatalf("startService = %+v write=%v", started, res.WriteAttempted)
		}
		if started.Cwd != customCwd || started.StartedAt == nil {
			t.Fatalf("unexpected cwd/startedAt: %+v", started)
		}

		var pid1 int
		waitUntil(t, 5*time.Second, func() bool {
			pid1 = readPIDFile(pidFile)
			return pid1 > 0 && execjobtest.Alive(pid1)
		}, "managed service did not write PID file")

		rawEnvBytes, err := os.ReadFile(envOut)
		if err != nil {
			t.Fatal(err)
		}
		rawEnv := string(rawEnvBytes)
		realHome, err := filepath.EvalSymlinks(filepath.Dir(f.service.directory))
		if err != nil {
			t.Fatal(err)
		}
		wantDataDir := filepath.Join(realHome, "data", "plugins", pkg)
		realCwd, err := filepath.EvalSymlinks(customCwd)
		if err != nil {
			t.Fatal(err)
		}
		for _, wantLine := range []string{
			"FOO=secret-bar-value",
			"DATA=" + wantDataDir,
			"SUP=1",
			"CHAN=" + fakeSock,
			"UV=never",
			"NPM=true",
			"PWD=" + realCwd,
		} {
			if !strings.Contains(rawEnv, wantLine+"\n") {
				t.Fatalf("child env missing %q; got:\n%s", wantLine, rawEnv)
			}
		}

		type svcList struct {
			Services []model.PluginServiceStatus `json:"services"`
		}
		listed, listRes := execResult[svcList](t, f, pkg, "list_services", map[string]any{})
		if listRes.WriteAttempted || len(listed.Services) != 1 || listed.Services[0].Name != "worker" || listed.Services[0].Phase != model.PluginServicePhaseRunning {
			t.Fatalf("listServices = %+v write=%v", listed, listRes.WriteAttempted)
		}
		if strings.Contains(string(listRes.Output), "secret-bar-value") || strings.Contains(string(listRes.Output), `"env"`) {
			t.Fatalf("listServices leaked env: %s", listRes.Output)
		}

		server := newServicesHTTPServer(t, f)
		var httpList api.PluginServicesResp
		body := httpJSONRequest(t, server, "", "GET", "/api/v1/plugin-services", 200, &httpList)
		if len(httpList.Items) != 1 || httpList.Items[0].Package != pkg || httpList.Items[0].Name != "worker" || httpList.Items[0].Phase != model.PluginServicePhaseRunning {
			t.Fatalf("HTTP listServices = %+v", httpList)
		}
		if strings.Contains(body, "secret-bar-value") || strings.Contains(body, `"env"`) {
			t.Fatalf("HTTP listServices leaked env: %s", body)
		}

		httpJSONRequest(t, server, "viewer-token", "GET", "/api/v1/plugin-services", 403, nil)
		httpJSONRequest(t, server, "viewer-token", "POST", "/api/v1/plugins/"+pkg+"/services/worker/stop", 403, nil)
		httpJSONRequest(t, server, "viewer-token", "POST", "/api/v1/plugins/"+pkg+"/services/worker/restart", 403, nil)

		again, _ := execResult[model.PluginServiceStatus](t, f, pkg, "start_service", in)
		if again.Phase != model.PluginServicePhaseRunning {
			t.Fatalf("idempotent startService = %+v", again)
		}
		if curPID := readPIDFile(pidFile); curPID != pid1 {
			t.Fatalf("idempotent startService restarted process: pid %d -> %d", pid1, curPID)
		}

		in["env"] = map[string]string{"FOO": "updated-bar"}
		if _, err := execFunction(t, f, pkg, "start_service", in); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			pid2 := readPIDFile(pidFile)
			return pid2 > 0 && pid2 != pid1 && execjobtest.Alive(pid2) && !execjobtest.Alive(pid1)
		}, "hot-updated service did not replace process")

		stopped, stopRes := execResult[model.PluginServiceStatus](t, f, pkg, "stop_service", map[string]any{"name": "worker"})
		if !stopRes.WriteAttempted || stopped.Phase != model.PluginServicePhaseStopped || stopped.DesiredState != model.PluginServiceDesiredStopped {
			t.Fatalf("stopService = %+v write=%v", stopped, stopRes.WriteAttempted)
		}
		waitUntil(t, 5*time.Second, func() bool {
			_, statErr := os.Stat(eofMarker)
			return statErr == nil && !execjobtest.Alive(readPIDFile(pidFile))
		}, "stopService did not trigger stdin EOF exit")

		dbRow, err := f.store.PluginService(f.ctx, pkg, "worker")
		if err != nil || dbRow.DesiredState != model.PluginServiceDesiredStopped {
			t.Fatalf("DB row after stop = %+v err=%v", dbRow, err)
		}

		for _, badStart := range []map[string]any{
			{"name": "bad", "argv": []string{script}, "stdin": "x"},
			{"name": "bad", "argv": []string{script}, "allowBreakaway": true},
			{"name": "bad", "argv": []string{script}, "redactEnv": true},
			{"name": "BadUpper", "argv": []string{script}},
			{"name": "", "argv": []string{script}},
			{"name": "bad", "argv": []string{}},
			{"name": "bad", "argv": []string{"ok", "has\x00nul"}},
		} {
			if _, err := execFunction(t, f, pkg, "start_service", badStart); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("startService(%+v) err = %v, want ErrInvalidArgument", badStart, err)
			}
		}
		if _, err := execFunction(t, f, pkg, "stop_service", map[string]any{"name": "worker", "remove": true}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("stopService with remove err = %v, want ErrInvalidArgument", err)
		}

		f.service.SetChannelSocketAddress(func() string { return "" })
		envOut2 := filepath.Join(workDir, "env2.txt")
		pidFile2 := filepath.Join(workDir, "worker2.pid")
		eofMarker2 := filepath.Join(workDir, "eof2.txt")
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "worker-nosock",
			"argv": []string{script, envOut2, pidFile2, eofMarker2},
			"env":  map[string]string{"MORNING_CHANNEL_ADDRESS": "/spoofed"},
		}); err != nil {
			t.Fatalf("startService without socket failed: %v", err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return readPIDFile(pidFile2) > 0
		}, "worker-nosock did not start")
		rawEnv2, err := os.ReadFile(envOut2)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawEnv2), "CHAN=\n") {
			t.Fatalf("MORNING_CHANNEL_ADDRESS should be empty when socket unavailable; got:\n%s", rawEnv2)
		}

		sleepScript := execjobtest.Script(t, workDir, "sleeper", "while IFS= read -r _; do :; done\n")
		for i := 3; i <= servicesPerPackage; i++ {
			svcName := "svc-" + strconv.Itoa(i)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": svcName,
				"argv": []string{sleepScript},
			}); err != nil {
				t.Fatalf("startService %s failed: %v", svcName, err)
			}
		}
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "svc-overflow",
			"argv": []string{sleepScript},
		}); !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatalf("9th service err = %v, want ErrResourceExhausted", err)
		}
	})
}

func TestManagedServicePermissionsAndPolicyGuards(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "svc-perms"
		f := setup(t, h)
		install(t, f, serviceBundle(pkg))

		in := map[string]any{"name": "worker", "argv": []string{"/bin/sleep", "60"}}
		if res, err := execFunction(t, f, pkg, "ro_start_service", in); !errors.Is(err, errors.ErrPermissionDenied) || res.WriteAttempted {
			t.Fatalf("read-only startService: res=%+v err=%v", res, err)
		}
		if res, err := execFunction(t, f, pkg, "ro_stop_service", map[string]any{"name": "worker"}); !errors.Is(err, errors.ErrPermissionDenied) || res.WriteAttempted {
			t.Fatalf("read-only stopService: res=%+v err=%v", res, err)
		}
		if res, err := f.runtime.Run(f.ctx, runtime.Request{
			Code:  `export default input => morning.exec.startService(input)`,
			Input: raw(t, in),
		}); !errors.Is(err, errors.ErrPermissionDenied) || res.WriteAttempted {
			t.Fatalf("standalone startService: res=%+v err=%v", res, err)
		}

		noExec := serviceBundle("svc-noexec")
		noExec.Manifest.Permissions = nil
		install(t, f, noExec)
		for _, fn := range []string{"start_service", "stop_service", "list_services"} {
			if _, err := execFunction(t, f, "svc-noexec", fn, in); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("no-exec %s err = %v, want ErrPermissionDenied", fn, err)
			}
		}

		for _, code := range []string{
			`export default () => morning.exec.startService({name:"w", argv:["/usr/bin/true"]})`,
			`export default () => morning.exec.stopService({name:"w"})`,
		} {
			if _, err := f.runtime.RunHook(f.ctx, runtime.Request{Code: code}, nil); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("hook %s err = %v, want ErrPermissionDenied", code, err)
			}
		}

		for _, op := range []string{"exec.startService", "exec.stopService"} {
			dryCtx := morningtool.WithBackgroundGovernance(f.ctx, morningtool.RunPolicy{PermissionMode: model.ChatPermissionFullAccess, DryRun: true})
			if err := morningtool.CheckPolicyOperation(dryCtx, op, false); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("dry-run CheckPolicyOperation(%s) = %v, want ErrPermissionDenied", op, err)
			}
			stdCtx := morningtool.WithBackgroundGovernance(f.ctx, morningtool.RunPolicy{PermissionMode: model.ChatPermissionStandard})
			if err := morningtool.CheckPolicyOperation(stdCtx, op, false); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("standard bg CheckPolicyOperation(%s) = %v, want ErrPermissionDenied", op, err)
			}
			roCtx := morningtool.WithBackgroundGovernance(f.ctx, morningtool.RunPolicy{PermissionMode: model.ChatPermissionReadOnly})
			if err := morningtool.CheckPolicyOperation(roCtx, op, false); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("read_only bg CheckPolicyOperation(%s) = %v, want ErrPermissionDenied", op, err)
			}
		}

		inspected, err := f.service.InspectRuntime(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, prim := range []string{"morning.exec.startService", "morning.exec.stopService", "morning.exec.listServices"} {
			if !slices.Contains(inspected.BackendPrimitives, prim) {
				t.Fatalf("InspectRuntime missing %s in %v", prim, inspected.BackendPrimitives)
			}
		}
	})
}

func TestManagedServiceBackoffCircuitBreakerAndAdminRestart(t *testing.T) {
	t.Parallel()
	svcDefaults := New(nil, nil, nil, nil, "")
	if svcDefaults.serviceBackoffDuration() != time.Second ||
		svcDefaults.serviceMaxBackoffDuration() != 30*time.Second ||
		svcDefaults.serviceStableWindowDuration() != time.Minute ||
		svcDefaults.serviceMaxCrashesCount() != 5 {
		t.Fatalf("unexpected default supervision params")
	}
	delay := svcDefaults.serviceBackoffDuration()
	gotSeq := make([]time.Duration, 0, 7)
	for range 7 {
		gotSeq = append(gotSeq, delay)
		delay = min(delay*2, svcDefaults.serviceMaxBackoffDuration())
	}
	wantSeq := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	if !slices.Equal(gotSeq, wantSeq) {
		t.Fatalf("backoff progression = %v, want %v", gotSeq, wantSeq)
	}
	if got := extractServiceFailure("noise\n{\"code\":\"E_LOCK\",\"message\":\"busy\"}\n", nil, nil); got != "E_LOCK: busy" {
		t.Fatalf("structured failure = %q", got)
	}
	longLine := strings.Repeat("x", 700)
	if got := extractServiceFailure("first\n"+longLine+"\n", nil, nil); len(got) != maxServiceFailureBytes {
		t.Fatalf("truncated failure len = %d, want %d", len(got), maxServiceFailureBytes)
	}
	code7 := 7
	if got := extractServiceFailure("   \n", &code7, nil); got != "Service exited with code 7" {
		t.Fatalf("exit code failure = %q", got)
	}

	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "svc-backoff"
		f := setup(t, h)
		f.service.jobGrace = 300 * time.Millisecond
		f.service.serviceBackoff = 25 * time.Millisecond
		f.service.serviceMaxBackoff = 100 * time.Millisecond
		f.service.serviceStableWindow = 10 * time.Second
		install(t, f, serviceBundle(pkg))

		dir := t.TempDir()
		modeFile := filepath.Join(dir, "mode")
		countFile := filepath.Join(dir, "count")
		pidFile := filepath.Join(dir, "pid")
		if err := os.WriteFile(modeFile, []byte("crash"), 0o644); err != nil {
			t.Fatal(err)
		}
		script := execjobtest.Script(t, dir, "flaky", `
printf 'x' >> "$2"
mode="$(cat "$1")"
if [ "$mode" = "crash" ]; then
  printf '{"code":"E_CONFIG","message":"missing token"}\n' >&2
  exit 2
fi
printf '%s\n' "$$" > "$3"
while IFS= read -r _; do :; done
`)
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "crasher",
			"argv": []string{script, modeFile, countFile, pidFile},
		}); err != nil {
			t.Fatal(err)
		}

		var failedSnap model.PluginServiceStatus
		waitUntil(t, 5*time.Second, func() bool {
			list, err := f.service.ListServices(f.ctx)
			if err != nil || len(list) != 1 {
				return false
			}
			failedSnap = list[0]
			return failedSnap.Phase == model.PluginServicePhaseFailed
		}, "service did not trip to failed after 5 crashes")

		if failedSnap.RestartCount != 5 || failedSnap.Failure != "E_CONFIG: missing token" {
			t.Fatalf("failed snapshot = %+v", failedSnap)
		}
		runsBytes, err := os.ReadFile(countFile)
		if err != nil || len(runsBytes) != 5 {
			t.Fatalf("expected exactly 5 attempts before tripping, got %d (%v)", len(runsBytes), err)
		}
		logs, err := f.service.ListLogs(f.ctx, pkg, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(logs, func(e model.PluginLogEntry) bool {
			return e.Source == "service" && e.Frame == "crasher" && strings.Contains(e.Message, "E_CONFIG: missing token")
		}) {
			t.Fatalf("service diagnostic missing from plugin logs: %+v", logs)
		}

		if err := os.WriteFile(modeFile, []byte("stay"), 0o644); err != nil {
			t.Fatal(err)
		}
		server := newServicesHTTPServer(t, f)
		var restarted api.PluginServiceResp
		httpJSONRequest(t, server, "", "POST", "/api/v1/plugins/"+pkg+"/services/crasher/restart", 200, &restarted)
		if restarted.Phase != model.PluginServicePhaseRunning || restarted.RestartCount != 0 || restarted.Failure != "" || restarted.DesiredState != model.PluginServiceDesiredRunning {
			t.Fatalf("restarted service = %+v", restarted)
		}
		waitUntil(t, 5*time.Second, func() bool {
			pid := readPIDFile(pidFile)
			return pid > 0 && execjobtest.Alive(pid)
		}, "restarted service did not run")

		var stopped api.PluginServiceResp
		httpJSONRequest(t, server, "", "POST", "/api/v1/plugins/"+pkg+"/services/crasher/stop", 200, &stopped)
		if stopped.Phase != model.PluginServicePhaseStopped || stopped.DesiredState != model.PluginServiceDesiredStopped {
			t.Fatalf("stopped service = %+v", stopped)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !execjobtest.Alive(readPIDFile(pidFile))
		}, "admin stop did not terminate process")
	})

	t.Run("stable_window_resets_crash_count", func(t *testing.T) {
		t.Parallel()
		databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
			const pkg = "svc-stable"
			f := setup(t, h)
			f.service.jobGrace = 300 * time.Millisecond
			f.service.serviceBackoff = 20 * time.Millisecond
			f.service.serviceMaxBackoff = 50 * time.Millisecond
			f.service.serviceStableWindow = 80 * time.Millisecond
			f.service.serviceMaxCrashes = 2
			install(t, f, serviceBundle(pkg))

			dir := t.TempDir()
			countFile := filepath.Join(dir, "stable-count")
			script := execjobtest.Script(t, dir, "stable-exiter", `
printf 'x' >> "$1"
count="$(wc -c < "$1" | tr -d ' ')"
if [ "$count" -ge 3 ]; then
  while IFS= read -r _; do :; done
  exit 0
fi
sleep 0.12
exit 1
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "steady",
				"argv": []string{script, countFile},
			}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				rawCount, _ := os.ReadFile(countFile)
				list, err := f.service.ListServices(f.ctx)
				return len(rawCount) >= 3 && err == nil && len(list) == 1 && list[0].Phase == model.PluginServicePhaseRunning
			}, "stable window did not reset crash counter; service tripped prematurely")
		})
	})
}

func TestManagedServiceColdRestartStdinEOFAndLifecycle(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "svc-life"
		f := setup(t, h)
		f.service.jobGrace = 500 * time.Millisecond
		workDir := t.TempDir()
		srcDir := t.TempDir()
		bundle := serviceBundle(pkg)
		sourceFixtureDirectory(t, srcDir, bundle)
		if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
			t.Fatal(err)
		}

		pidFile := filepath.Join(workDir, "daemon.pid")
		lockFile := filepath.Join(workDir, "daemon.lock")
		eofFile := filepath.Join(workDir, "daemon.eof")
		svcScript := execjobtest.Script(t, workDir, "lock-daemon", `
if [ "$MORNING_SERVICE_SUPERVISED" != "1" ]; then
  printf '{"code":"E_UNSUP","message":"missing supervised env"}\n' >&2
  exit 9
fi
if [ -f "$2" ]; then
  printf '{"code":"E_LOCK","message":"lockfile still held"}\n' >&2
  exit 8
fi
printf '%s\n' "$$" > "$2"
printf '%s\n' "$$" > "$1"
while IFS= read -r _; do :; done
rm -f "$2"
printf 'eof\n' > "$3"
`)

		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "daemon",
			"argv": []string{svcScript, pidFile, lockFile, eofFile},
		}); err != nil {
			t.Fatal(err)
		}
		var pid1 int
		waitUntil(t, 5*time.Second, func() bool {
			pid1 = readPIDFile(pidFile)
			return pid1 > 0 && execjobtest.Alive(pid1)
		}, "daemon did not start")

		f.service.Close()
		waitUntil(t, 5*time.Second, func() bool {
			_, eofErr := os.Stat(eofFile)
			_, lockErr := os.Stat(lockFile)
			return !execjobtest.Alive(pid1) && eofErr == nil && os.IsNotExist(lockErr)
		}, "Close() did not gracefully stop service and release lock")

		rowAfterClose, err := f.store.PluginService(f.ctx, pkg, "daemon")
		if err != nil || rowAfterClose.DesiredState != model.PluginServiceDesiredRunning {
			t.Fatalf("Close() altered desired_state: %+v err=%v", rowAfterClose, err)
		}

		f.service = New(f.store, f.catalog, f.runtime, f.workspace, f.service.directory)
		f.service.jobGrace = 500 * time.Millisecond
		f.service.SetAutoApprove(true)
		t.Cleanup(f.service.Close)
		f.runtime.SetExecResolver(f.service)
		f.catalog.SetInstalledFunctions(f.service)
		f.service.StartManagedServices(f.ctx)

		var pid2 int
		waitUntil(t, 5*time.Second, func() bool {
			pid2 = readPIDFile(pidFile)
			list, lErr := f.service.ListServices(f.ctx)
			return pid2 > 0 && pid2 != pid1 && execjobtest.Alive(pid2) && lErr == nil && len(list) == 1 && list[0].Phase == model.PluginServicePhaseRunning
		}, "StartManagedServices did not restore daemon after cold restart")

		crashDir := t.TempDir()
		crashPID := filepath.Join(crashDir, "crash.pid")
		crashLock := filepath.Join(crashDir, "crash.lock")
		crashEOF := filepath.Join(crashDir, "crash.eof")
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		hostCmd := exec.Command(exe, "-test.run=^TestManagedServiceCrashHostHelper$")
		hostCmd.Env = append(os.Environ(),
			"MORNING_TEST_CRASH_HOST=1",
			"MORNING_TEST_CRASH_SCRIPT="+svcScript,
			"MORNING_TEST_CRASH_PID="+crashPID,
			"MORNING_TEST_CRASH_LOCK="+crashLock,
			"MORNING_TEST_CRASH_EOF="+crashEOF,
		)
		if err := hostCmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if hostCmd.Process != nil {
				_ = syscall.Kill(hostCmd.Process.Pid, syscall.SIGKILL)
			}
			_ = hostCmd.Wait()
		})
		var childPID int
		waitUntil(t, 10*time.Second, func() bool {
			childPID = readPIDFile(crashPID)
			return childPID > 0 && execjobtest.Alive(childPID)
		}, "real crash host did not start supervised service")
		_ = syscall.Kill(hostCmd.Process.Pid, syscall.SIGKILL)
		_ = hostCmd.Wait()
		waitUntil(t, 5*time.Second, func() bool {
			_, eErr := os.Stat(crashEOF)
			_, lErr := os.Stat(crashLock)
			return !execjobtest.Alive(childPID) && eErr == nil && os.IsNotExist(lErr)
		}, "SIGKILL of host did not trigger kernel stdin EOF exit and lock release")

		bundle.Manifest.Version = "2.0.0"
		bundle.Files["marker"] = []byte("v2")
		sourceFixtureDirectory(t, srcDir, bundle)
		if err := f.service.ApplyUpdates(withDeferIfBusy(f.ctx), []string{pkg}); err != nil {
			t.Fatalf("autoApprove auto-update with running managed service failed: %v", err)
		}
		v2Digest := bundleDigest(bundle)
		var pid3 int
		waitUntil(t, 5*time.Second, func() bool {
			pid3 = readPIDFile(pidFile)
			list, lErr := f.service.ListServices(f.ctx)
			return pid3 > 0 && pid3 != pid2 && execjobtest.Alive(pid3) && !execjobtest.Alive(pid2) &&
				lErr == nil && len(list) == 1 && list[0].Phase == model.PluginServicePhaseRunning && !list[0].DigestMismatch
		}, "autoApprove update did not stop old service and auto-resume new service")
		dbRowV2, err := f.store.PluginService(f.ctx, pkg, "daemon")
		if err != nil || dbRowV2.ApprovedDigest != v2Digest {
			t.Fatalf("approved_digest after autoApprove update = %q, want %q (err=%v)", dbRowV2.ApprovedDigest, v2Digest, err)
		}

		f.service.SetAutoApprove(false)
		bundle.Manifest.Version = "3.0.0"
		bundle.Files["marker"] = []byte("v3")
		sourceFixtureDirectory(t, srcDir, bundle)
		v3Digest := bundleDigest(bundle)
		if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v3Digest}); err != nil {
			t.Fatalf("approved upgrade failed: %v", err)
		}
		var pid4 int
		waitUntil(t, 5*time.Second, func() bool {
			pid4 = readPIDFile(pidFile)
			list, lErr := f.service.ListServices(f.ctx)
			return pid4 > 0 && pid4 != pid3 && execjobtest.Alive(pid4) && !execjobtest.Alive(pid3) &&
				lErr == nil && len(list) == 1 && list[0].Phase == model.PluginServicePhaseRunning && !list[0].DigestMismatch
		}, "approved upgrade did not auto-resume service")
		dbRowV3, err := f.store.PluginService(f.ctx, pkg, "daemon")
		if err != nil || dbRowV3.ApprovedDigest != v3Digest {
			t.Fatalf("approved_digest after approved upgrade = %q, want %q (err=%v)", dbRowV3.ApprovedDigest, v3Digest, err)
		}

		bundle.Manifest.Version = "4.0.0"
		bundle.Files["marker"] = []byte("v4-fail")
		sourceFixtureDirectory(t, srcDir, bundle)
		v4Digest := bundleDigest(bundle)
		var failOnce atomic.Bool
		failOnce.Store(true)
		cbName := "test:fail_plugin_update_" + t.Name()
		if err := h.Write().Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "plugin_packages" && failOnce.CompareAndSwap(true, false) {
				_ = tx.AddError(errors.ErrInternal.New("injected update failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Create().Remove(cbName) })
		if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v4Digest}); err == nil {
			t.Fatal("expected injected failure during update")
		}
		var pid5 int
		waitUntil(t, 5*time.Second, func() bool {
			pid5 = readPIDFile(pidFile)
			list, lErr := f.service.ListServices(f.ctx)
			return pid5 > 0 && pid5 != pid4 && execjobtest.Alive(pid5) &&
				lErr == nil && len(list) == 1 && list[0].Phase == model.PluginServicePhaseRunning && !list[0].DigestMismatch
		}, "rollback did not restore previously running service")
		dbRowRollback, err := f.store.PluginService(f.ctx, pkg, "daemon")
		if err != nil || dbRowRollback.ApprovedDigest != v3Digest {
			t.Fatalf("approved_digest after rollback = %q, want preserved %q", dbRowRollback.ApprovedDigest, v3Digest)
		}

		devDir := t.TempDir()
		const devPkg = "svc-dev"
		devBundle := serviceBundle(devPkg)
		sourceFixtureDirectory(t, devDir, devBundle)
		devDigest1 := bundleDigest(devBundle)
		f.service.SetAutoApprove(false)
		if _, err := f.service.InstallSourceWithOptions(f.ctx, devDir, model.PluginInstallSourceOptions{
			Mode:           "dev",
			ApprovedDigest: devDigest1,
		}); err != nil {
			t.Fatalf("install dev plugin: %v", err)
		}
		devPID := filepath.Join(workDir, "dev.pid")
		devLock := filepath.Join(workDir, "dev.lock")
		devEOF := filepath.Join(workDir, "dev.eof")
		if _, err := execFunction(t, f, devPkg, "start_service", map[string]any{
			"name": "dev-worker",
			"argv": []string{svcScript, devPID, devLock, devEOF},
		}); err != nil {
			t.Fatal(err)
		}
		var devPID1 int
		waitUntil(t, 5*time.Second, func() bool {
			devPID1 = readPIDFile(devPID)
			return devPID1 > 0 && execjobtest.Alive(devPID1)
		}, "dev-worker did not start")

		if err := os.WriteFile(filepath.Join(devDir, "marker"), []byte("unapproved-edit"), 0o644); err != nil {
			t.Fatal(err)
		}
		servicesAfterDrift, err := f.service.ListServices(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var devStatus model.PluginServiceStatus
		for _, item := range servicesAfterDrift {
			if item.Package == devPkg && item.Name == "dev-worker" {
				devStatus = item
			}
		}
		if devStatus.Phase != model.PluginServicePhaseStopped || !devStatus.DigestMismatch || devStatus.DesiredState != model.PluginServiceDesiredRunning {
			t.Fatalf("after unapproved disk edit: got %+v, want stopped + digestMismatch=true + desiredState=running", devStatus)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !execjobtest.Alive(devPID1)
		}, "unapproved disk edit did not stop running dev-worker")
		devRowDrift, err := f.store.PluginService(f.ctx, devPkg, "dev-worker")
		if err != nil || devRowDrift.ApprovedDigest != devDigest1 {
			t.Fatalf("unapproved edit altered approved_digest: %q want %q", devRowDrift.ApprovedDigest, devDigest1)
		}

		devBundle.Files["marker"] = []byte("unapproved-edit")
		devDigest2 := bundleDigest(devBundle)
		if _, err := f.service.Approve(f.ctx, devPkg, devDigest2, true); err != nil {
			t.Fatalf("Approve after drift: %v", err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			p := readPIDFile(devPID)
			list, lErr := f.service.ListServices(f.ctx)
			if p <= 0 || p == devPID1 || !execjobtest.Alive(p) || lErr != nil {
				return false
			}
			for _, item := range list {
				if item.Package == devPkg && item.Name == "dev-worker" {
					return item.Phase == model.PluginServicePhaseRunning && !item.DigestMismatch
				}
			}
			return false
		}, "Approve after drift did not auto-resume dev-worker")
		devRowApproved, err := f.store.PluginService(f.ctx, devPkg, "dev-worker")
		if err != nil || devRowApproved.ApprovedDigest != devDigest2 {
			t.Fatalf("approved_digest after Approve = %q, want %q", devRowApproved.ApprovedDigest, devDigest2)
		}

		if err := f.service.SetEnabled(f.ctx, pkg, false); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !execjobtest.Alive(pid5)
		}, "disable did not stop daemon")
		dbDisabled, err := f.store.PluginService(f.ctx, pkg, "daemon")
		if err != nil || dbDisabled.DesiredState != model.PluginServiceDesiredStopped {
			t.Fatalf("disable did not persist desired_state=stopped: %+v err=%v", dbDisabled, err)
		}
		if err := f.service.SetEnabled(f.ctx, pkg, true); err != nil {
			t.Fatal(err)
		}
		listAfterReenable, err := f.service.ListServices(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range listAfterReenable {
			if item.Package == pkg && item.Name == "daemon" && item.Phase != model.PluginServicePhaseStopped {
				t.Fatalf("re-enable silently restarted stopped service: %+v", item)
			}
		}

		if err := f.service.Uninstall(f.ctx, devPkg); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !execjobtest.Alive(readPIDFile(devPID))
		}, "uninstall did not stop dev-worker")
		remaining, err := f.store.PluginServices(f.ctx, devPkg)
		if err != nil || len(remaining) != 0 {
			t.Fatalf("plugin_services rows remained after uninstall: %+v err=%v", remaining, err)
		}
		finalList, err := f.service.ListServices(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range finalList {
			if item.Package == devPkg {
				t.Fatalf("in-memory service remained after uninstall: %+v", item)
			}
		}
	})
}

func TestManagedServiceCrashHostHelper(t *testing.T) {
	if os.Getenv("MORNING_TEST_CRASH_HOST") != "1" {
		return
	}
	script := os.Getenv("MORNING_TEST_CRASH_SCRIPT")
	pidPath := os.Getenv("MORNING_TEST_CRASH_PID")
	lockPath := os.Getenv("MORNING_TEST_CRASH_LOCK")
	eofPath := os.Getenv("MORNING_TEST_CRASH_EOF")
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)
		const pkg = "crash-host-pkg"
		install(t, f, serviceBundle(pkg))
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "daemon",
			"argv": []string{script, pidPath, lockPath, eofPath},
		}); err != nil {
			t.Fatal(err)
		}
		select {}
	})
}

func TestManagedServiceRetryRechecksDigestAndApproval(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)
		f.service.serviceBackoff = 150 * time.Millisecond
		f.service.serviceMaxBackoff = 300 * time.Millisecond

		const pkg = "svc-retry-drift"
		devDir := t.TempDir()
		bundle := serviceBundle(pkg)
		sourceFixtureDirectory(t, devDir, bundle)
		digest1 := bundleDigest(bundle)
		if _, err := f.service.InstallSourceWithOptions(f.ctx, devDir, model.PluginInstallSourceOptions{
			Mode:           "dev",
			ApprovedDigest: digest1,
		}); err != nil {
			t.Fatal(err)
		}

		workDir := t.TempDir()
		logFile := filepath.Join(workDir, "runs.log")
		script := execjobtest.Script(t, workDir, "retry-marker", `
cat marker >> "$1"
printf '\n' >> "$1"
exit 1
`)

		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "worker",
			"argv": []string{script, logFile},
		}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			raw, err := os.ReadFile(logFile)
			return err == nil && strings.Contains(string(raw), "package directory\n")
		}, "first attempt did not run")

		if err := os.WriteFile(filepath.Join(devDir, "marker"), []byte("second-content"), 0o644); err != nil {
			t.Fatal(err)
		}

		waitUntil(t, 5*time.Second, func() bool {
			f.service.mu.Lock()
			svc := f.service.services[pkg]["worker"]
			stopped := svc != nil && svc.phase == model.PluginServicePhaseStopped && svc.digestMismatch
			f.service.mu.Unlock()
			return stopped
		}, "retry loop did not halt on unapproved disk drift")

		rawLog, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(rawLog) != "package directory\n" {
			t.Fatalf("retry executed mutated package before approval: log=%q", string(rawLog))
		}
	})
}

func TestManagedServiceConcurrentRestartAndDisableSerialization(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)
		const pkg = "svc-race-disable"
		install(t, f, serviceBundle(pkg))

		workDir := t.TempDir()
		pidFile := filepath.Join(workDir, "cat.pid")
		script := execjobtest.Script(t, workDir, "cat-svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "daemon",
			"argv": []string{script, pidFile},
		}); err != nil {
			t.Fatal(err)
		}
		var pid1 int
		waitUntil(t, 5*time.Second, func() bool {
			pid1 = readPIDFile(pidFile)
			return pid1 > 0 && execjobtest.Alive(pid1)
		}, "initial daemon did not start")

		paused := make(chan struct{})
		release := make(chan struct{})
		var pauseOnce sync.Once
		cbName := "test:pause_restart_service_query"
		if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == (model.PluginService{}).TableName() {
				pauseOnce.Do(func() {
					close(paused)
					<-release
				})
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Read().Callback().Query().Remove(cbName)
		})

		restartErrCh := make(chan error, 1)
		go func() {
			_, err := f.service.RestartService(f.ctx, pkg, "daemon")
			restartErrCh <- err
		}()
		<-paused

		if err := f.service.SetEnabled(f.ctx, pkg, false); err != nil {
			close(release)
			t.Fatalf("SetEnabled(false) failed: %v", err)
		}
		close(release)
		restartErr := <-restartErrCh
		if !errors.Is(restartErr, errors.ErrUnavailable) {
			t.Fatalf("concurrent RestartService after disable err = %v, want ErrUnavailable", restartErr)
		}

		pkgRow, err := f.service.packageRow(f.ctx, pkg)
		if err != nil || pkgRow.Enabled {
			t.Fatalf("package row enabled = %v err=%v, want false", pkgRow.Enabled, err)
		}
		svcRow, err := f.store.PluginService(f.ctx, pkg, "daemon")
		if err != nil || svcRow.DesiredState != model.PluginServiceDesiredStopped {
			t.Fatalf("service desired_state = %q err=%v, want stopped", svcRow.DesiredState, err)
		}
		list, err := f.service.ListServices(f.ctx)
		if err != nil || len(list) != 1 || list[0].Phase != model.PluginServicePhaseStopped || list[0].DesiredState != model.PluginServiceDesiredStopped {
			t.Fatalf("ListServices after disable = %+v err=%v", list, err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !execjobtest.Alive(pid1) && !execjobtest.Alive(readPIDFile(pidFile))
		}, "disabled plugin still has a running service process")
	})
}

func TestManagedServiceUndoLocalAndApproveRemoveExec(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		workDir := t.TempDir()
		script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
while IFS= read -r _; do :; done
`)

		t.Run("undo_removes_exec", func(t *testing.T) {
			f.service.SetAutoApprove(true)
			const pkg = "local-undo-drop-exec"
			created, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
				Name:        pkg,
				Title:       "Undo Drop Exec",
				Description: "Starts without exec",
				Tools: map[string]model.PluginTool{
					"ping": {
						Description:  "ping",
						Script:       "ping.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Files: map[string]string{
					"ping.js": "export default () => ({ ok: true })",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.service.EditLocal(f.ctx, PluginEditInput{
				Name:          pkg,
				IfMatchDigest: created.Digest,
				Summary:       "add exec and start_service",
				Ops: []PluginEditOp{
					{Op: "putFile", Path: "start_service.js", Content: "export default input => morning.exec.startService(input)"},
					{
						Op: "patchManifest",
						Patch: jsontext.Value(`{
							"permissions": ["exec"],
							"tools": {
								"ping": {"description": "ping", "script": "ping.js", "readOnly": true, "inputSchema": {"type": "object"}, "outputSchema": {"type": "object"}},
								"start_service": {"description": "start", "script": "start_service.js", "inputSchema": {"type": "object"}, "outputSchema": {"type": "object"}}
							}
						}`),
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			pidFile := filepath.Join(workDir, "undo-drop.pid")
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "worker",
				"argv": []string{script, pidFile},
			}); err != nil {
				t.Fatal(err)
			}
			var pid1 int
			waitUntil(t, 5*time.Second, func() bool {
				pid1 = readPIDFile(pidFile)
				return pid1 > 0 && execjobtest.Alive(pid1)
			}, "worker did not start before UndoLocal")

			if _, err := f.service.UndoLocal(f.ctx, pkg); err != nil {
				t.Fatalf("UndoLocal failed: %v", err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(pid1)
			}, "UndoLocal removing exec did not stop running worker")

			row, err := f.store.PluginService(f.ctx, pkg, "worker")
			if err != nil || row.DesiredState != model.PluginServiceDesiredStopped {
				t.Fatalf("service row after UndoLocal drop exec = %+v err=%v", row, err)
			}
			list, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range list {
				if item.Package == pkg && item.Name == "worker" && (item.Phase != model.PluginServicePhaseStopped || item.DesiredState != model.PluginServiceDesiredStopped) {
					t.Fatalf("service status after UndoLocal drop exec = %+v, want stopped", item)
				}
			}
		})

		t.Run("undo_keeps_exec_resumes_with_restored_digest", func(t *testing.T) {
			f.service.SetAutoApprove(true)
			const pkg = "local-undo-keep-exec"
			created, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
				Name:        pkg,
				Title:       "Undo Keep Exec",
				Description: "Keeps exec across undo",
				Permissions: []string{model.PluginPermExec},
				Tools: map[string]model.PluginTool{
					"start_service": {
						Description:  "start",
						Script:       "start_service.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Files: map[string]string{
					"start_service.js": "export default input => morning.exec.startService(input)",
					"marker":           "v1",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			edited, err := f.service.EditLocal(f.ctx, PluginEditInput{
				Name:          pkg,
				IfMatchDigest: created.Digest,
				Summary:       "bump marker to v2",
				Ops:           []PluginEditOp{{Op: "putFile", Path: "marker", Content: "v2"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if edited.Digest == created.Digest {
				t.Fatal("expected distinct digest after edit")
			}
			pidFile := filepath.Join(workDir, "undo-keep.pid")
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "worker",
				"argv": []string{script, pidFile},
			}); err != nil {
				t.Fatal(err)
			}
			var pid1 int
			waitUntil(t, 5*time.Second, func() bool {
				pid1 = readPIDFile(pidFile)
				return pid1 > 0 && execjobtest.Alive(pid1)
			}, "worker did not start on v2")

			undone, err := f.service.UndoLocal(f.ctx, pkg)
			if err != nil {
				t.Fatalf("UndoLocal failed: %v", err)
			}
			if undone.Digest != created.Digest {
				t.Fatalf("undone digest = %q, want %q", undone.Digest, created.Digest)
			}
			waitUntil(t, 5*time.Second, func() bool {
				pid2 := readPIDFile(pidFile)
				list, lErr := f.service.ListServices(f.ctx)
				if pid2 <= 0 || pid2 == pid1 || !execjobtest.Alive(pid2) || execjobtest.Alive(pid1) || lErr != nil {
					return false
				}
				for _, item := range list {
					if item.Package == pkg && item.Name == "worker" {
						return item.Phase == model.PluginServicePhaseRunning && !item.DigestMismatch
					}
				}
				return false
			}, "UndoLocal keeping exec did not resume worker with restored digest")

			row, err := f.store.PluginService(f.ctx, pkg, "worker")
			if err != nil || row.ApprovedDigest != created.Digest || row.DesiredState != model.PluginServiceDesiredRunning {
				t.Fatalf("service row after UndoLocal keep exec = %+v err=%v, want digest %q", row, err, created.Digest)
			}
		})

		t.Run("approve_removes_exec_stops_service", func(t *testing.T) {
			f.service.SetAutoApprove(false)
			const devPkg = "dev-approve-drop-exec"
			devDir := t.TempDir()
			bundle := serviceBundle(devPkg)
			sourceFixtureDirectory(t, devDir, bundle)
			digest1 := bundleDigest(bundle)
			if _, err := f.service.InstallSourceWithOptions(f.ctx, devDir, model.PluginInstallSourceOptions{
				Mode:           "dev",
				ApprovedDigest: digest1,
			}); err != nil {
				t.Fatal(err)
			}
			pidFile := filepath.Join(workDir, "approve-drop.pid")
			if _, err := execFunction(t, f, devPkg, "start_service", map[string]any{
				"name": "worker",
				"argv": []string{script, pidFile},
			}); err != nil {
				t.Fatal(err)
			}
			var pid1 int
			waitUntil(t, 5*time.Second, func() bool {
				pid1 = readPIDFile(pidFile)
				return pid1 > 0 && execjobtest.Alive(pid1)
			}, "dev worker did not start")

			bundle.Manifest.Permissions = nil
			sourceFixtureDirectory(t, devDir, bundle)
			digest2 := bundleDigest(bundle)
			if _, err := f.service.Approve(f.ctx, devPkg, digest2, true); err != nil {
				t.Fatalf("Approve removing exec failed: %v", err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(pid1)
			}, "Approve removing exec did not stop running worker")

			row, err := f.store.PluginService(f.ctx, devPkg, "worker")
			if err != nil || row.DesiredState != model.PluginServiceDesiredStopped {
				t.Fatalf("service row after Approve drop exec = %+v err=%v", row, err)
			}
			list, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range list {
				if item.Package == devPkg && item.Name == "worker" && (item.Phase != model.PluginServicePhaseStopped || item.DesiredState != model.PluginServiceDesiredStopped) {
					t.Fatalf("service status after Approve drop exec = %+v, want stopped", item)
				}
			}
		})
	})
}

func TestManagedServiceListServicesMixedStoppedAndRunningAfterUpgrade(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)
		const pkg = "svc-mixed-upgrade"
		srcDir := t.TempDir()
		bundle := serviceBundle(pkg)
		sourceFixtureDirectory(t, srcDir, bundle)
		if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
			t.Fatal(err)
		}

		workDir := t.TempDir()
		pidA := filepath.Join(workDir, "a.pid")
		pidB := filepath.Join(workDir, "b.pid")
		script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
while IFS= read -r _; do :; done
`)
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "a",
			"argv": []string{script, pidA},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "b",
			"argv": []string{script, pidB},
		}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return readPIDFile(pidA) > 0 && execjobtest.Alive(readPIDFile(pidA)) && readPIDFile(pidB) > 0 && execjobtest.Alive(readPIDFile(pidB))
		}, "services a and b did not start")

		if _, err := execFunction(t, f, pkg, "stop_service", map[string]any{"name": "b"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !execjobtest.Alive(readPIDFile(pidB))
		}, "service b did not stop")

		f.service.SetAutoApprove(false)
		bundle.Manifest.Version = "2.0.0"
		bundle.Files["marker"] = []byte("v2")
		sourceFixtureDirectory(t, srcDir, bundle)
		v2Digest := bundleDigest(bundle)
		if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v2Digest}); err != nil {
			t.Fatalf("approved upgrade to v2 failed: %v", err)
		}

		var pidA2 int
		waitUntil(t, 5*time.Second, func() bool {
			pidA2 = readPIDFile(pidA)
			return pidA2 > 0 && execjobtest.Alive(pidA2)
		}, "service a did not resume on v2")

		rowA, err := f.store.PluginService(f.ctx, pkg, "a")
		if err != nil || rowA.ApprovedDigest != v2Digest {
			t.Fatalf("service a approved_digest = %q, want %q", rowA.ApprovedDigest, v2Digest)
		}

		type svcList struct {
			Services []model.PluginServiceStatus `json:"services"`
		}
		listed, listRes := execResult[svcList](t, f, pkg, "list_services", map[string]any{})
		if listRes.WriteAttempted {
			t.Fatal("read-only list_services marked WriteAttempted")
		}
		var seenA, seenB bool
		for _, item := range listed.Services {
			switch item.Name {
			case "a":
				seenA = true
				if item.Phase != model.PluginServicePhaseRunning || item.DesiredState != model.PluginServiceDesiredRunning || item.DigestMismatch {
					t.Fatalf("JS listServices stopped or flagged running service a: %+v", item)
				}
			case "b":
				seenB = true
				if item.Phase != model.PluginServicePhaseStopped || item.DesiredState != model.PluginServiceDesiredStopped || item.DigestMismatch {
					t.Fatalf("JS listServices unexpected stopped service b: %+v", item)
				}
			}
		}
		if !seenA || !seenB {
			t.Fatalf("JS listServices missing a/b: %+v", listed.Services)
		}

		server := newServicesHTTPServer(t, f)
		var httpList api.PluginServicesResp
		httpJSONRequest(t, server, "", "GET", "/api/v1/plugin-services", 200, &httpList)
		for _, item := range httpList.Items {
			if item.Package == pkg && item.Name == "a" {
				if item.Phase != model.PluginServicePhaseRunning || item.DigestMismatch {
					t.Fatalf("HTTP listServices stopped or flagged running service a: %+v", item)
				}
			}
		}
		if !execjobtest.Alive(pidA2) {
			t.Fatalf("service a process %d died after read-only listServices", pidA2)
		}
	})
}

func TestManagedServiceEditLocalGitFailureRollbackRestoresService(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)
		const pkg = "local-edit-git-fail"
		created, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
			Name:        pkg,
			Title:       "Edit Rollback",
			Description: "Tests EditLocal git failure rollback",
			Permissions: []string{model.PluginPermExec},
			Tools: map[string]model.PluginTool{
				"start_service": {
					Description:  "start",
					Script:       "start_service.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
			Files: map[string]string{
				"start_service.js": "export default input => morning.exec.startService(input)",
				"marker":           "v1",
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		workDir := t.TempDir()
		pidFile := filepath.Join(workDir, "worker.pid")
		script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
while IFS= read -r _; do :; done
`)
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "worker",
			"argv": []string{script, pidFile},
		}); err != nil {
			t.Fatal(err)
		}
		var pid1 int
		waitUntil(t, 5*time.Second, func() bool {
			pid1 = readPIDFile(pidFile)
			return pid1 > 0 && execjobtest.Alive(pid1)
		}, "worker did not start before EditLocal")

		f.service.SetAutoApprove(false)
		lockPath := filepath.Join(created.DirPath, ".git", "index.lock")
		if err := os.WriteFile(lockPath, []byte("locked"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(lockPath) })

		oldRow, err := f.service.packageRow(f.ctx, pkg)
		if err != nil {
			t.Fatal(err)
		}
		oldBundle, err := f.service.readBundleRaw(oldRow)
		if err != nil {
			t.Fatal(err)
		}
		candidate, _, err := applyEditOpsInMemory(oldBundle, []PluginEditOp{
			{Op: "putFile", Path: "marker", Content: "v2"},
		})
		if err != nil {
			t.Fatal(err)
		}
		candDigest := bundleDigest(candidate)
		approvedCtx, err := attachApprovedDigest(f.ctx, candidate, candDigest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.EditLocal(approvedCtx, PluginEditInput{
			Name:          pkg,
			IfMatchDigest: created.Digest,
			Summary:       "should fail git commit",
			Ops:           []PluginEditOp{{Op: "putFile", Path: "marker", Content: "v2"}},
		}); err == nil {
			t.Fatal("expected EditLocal to fail when .git/index.lock is held")
		}

		pkgAfter, err := f.service.packageRow(f.ctx, pkg)
		if err != nil || pkgAfter.Digest != created.Digest {
			t.Fatalf("package digest after rollback = %q err=%v, want %q", pkgAfter.Digest, err, created.Digest)
		}
		svcRow, err := f.store.PluginService(f.ctx, pkg, "worker")
		if err != nil || svcRow.ApprovedDigest != created.Digest || svcRow.DesiredState != model.PluginServiceDesiredRunning {
			t.Fatalf("service row after rollback = %+v err=%v, want approved_digest %q", svcRow, err, created.Digest)
		}
		waitUntil(t, 5*time.Second, func() bool {
			pid2 := readPIDFile(pidFile)
			list, lErr := f.service.ListServices(f.ctx)
			return pid2 > 0 && pid2 != pid1 && execjobtest.Alive(pid2) &&
				lErr == nil && len(list) == 1 && list[0].Phase == model.PluginServicePhaseRunning && !list[0].DigestMismatch
		}, "EditLocal git rollback did not restore running worker")
	})
}

func TestManagedServicePackageNamedServicesAndHTTPRoute(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		bundle := serviceBundle("services")
		if err := Validate(bundle); err != nil {
			t.Fatalf("Validate(services) failed: %v", err)
		}
		sum := sha256.Sum256([]byte("archive-bytes"))
		sri := "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
		manifestJSON := `{
			"schemaVersion": 1,
			"name": "services",
			"channels": {"stable": "1.0.0"},
			"versions": [
				{
					"version": "1.0.0",
					"archive": {
						"url": "https://cdn.example.com/plugins/services-1.0.0.tar.gz",
						"integrity": "` + sri + `"
					},
					"publishedAt": "2026-12-27T00:00:00Z"
				}
			]
		}`
		parsed, err := ParseReleaseManifestV1([]byte(manifestJSON), "https://cdn.example.com/plugins/manifest.json")
		if err != nil || parsed.Name != "services" {
			t.Fatalf("ParseReleaseManifestV1(services) = %+v err=%v", parsed, err)
		}

		f := setup(t, h)
		f.service.SetAutoApprove(true)
		install(t, f, bundle)

		workDir := t.TempDir()
		pidFile := filepath.Join(workDir, "services.pid")
		script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
while IFS= read -r _; do :; done
`)
		if _, err := execFunction(t, f, "services", "start_service", map[string]any{
			"name": "worker",
			"argv": []string{script, pidFile},
		}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			p := readPIDFile(pidFile)
			return p > 0 && execjobtest.Alive(p)
		}, "services package worker did not start")

		server := newServicesHTTPServer(t, f)
		var detail api.PluginDetailResp
		httpJSONRequest(t, server, "", "GET", "/api/v1/plugins/services", 200, &detail)
		if detail.Name != "services" {
			t.Fatalf("GET /api/v1/plugins/services returned detail.Name = %q, want services", detail.Name)
		}

		var httpList api.PluginServicesResp
		httpJSONRequest(t, server, "", "GET", "/api/v1/plugin-services", 200, &httpList)
		if len(httpList.Items) != 1 || httpList.Items[0].Package != "services" || httpList.Items[0].Name != "worker" || httpList.Items[0].Phase != model.PluginServicePhaseRunning {
			t.Fatalf("GET /api/v1/plugin-services = %+v", httpList)
		}
	})
}

func TestManagedServiceRestartRejectsReenableAndUsesLatestConfig(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		t.Run("cross_disable_reenable_rejected", func(t *testing.T) {
			f := setup(t, h)
			f.service.SetAutoApprove(true)
			const pkg = "svc-r2-reenable"
			install(t, f, serviceBundle(pkg))

			workDir := t.TempDir()
			pidFile := filepath.Join(workDir, "daemon.pid")
			script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "daemon",
				"argv": []string{script, pidFile},
			}); err != nil {
				t.Fatal(err)
			}
			var pid1 int
			waitUntil(t, 5*time.Second, func() bool {
				pid1 = readPIDFile(pidFile)
				return pid1 > 0 && execjobtest.Alive(pid1)
			}, "daemon did not start")

			paused := make(chan struct{})
			release := make(chan struct{})
			var pausedOnce atomic.Bool
			cbName := "test:r2_pause_restart_reenable"
			if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == (model.PluginService{}).TableName() {
					if pausedOnce.CompareAndSwap(false, true) {
						close(paused)
						<-release
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

			errCh := make(chan error, 1)
			go func() {
				_, err := f.service.RestartService(f.ctx, pkg, "daemon")
				errCh <- err
			}()
			<-paused

			if err := f.service.SetEnabled(f.ctx, pkg, false); err != nil {
				close(release)
				t.Fatalf("SetEnabled(false): %v", err)
			}
			if err := f.service.SetEnabled(f.ctx, pkg, true); err != nil {
				close(release)
				t.Fatalf("SetEnabled(true): %v", err)
			}
			close(release)

			restartErr := <-errCh
			if !errors.Is(restartErr, errors.ErrConflict) {
				t.Fatalf("stale RestartService across disable->enable err = %v, want ErrConflict", restartErr)
			}
			row, err := f.store.PluginService(f.ctx, pkg, "daemon")
			if err != nil || row.DesiredState != model.PluginServiceDesiredStopped {
				t.Fatalf("service row after stale restart = %+v err=%v, want stopped", row, err)
			}
			list, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range list {
				if item.Package == pkg && item.Name == "daemon" && (item.Phase != model.PluginServicePhaseStopped || item.DesiredState != model.PluginServiceDesiredStopped) {
					t.Fatalf("ListServices after stale restart = %+v, want stopped", item)
				}
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(pid1) && !execjobtest.Alive(readPIDFile(pidFile))
			}, "stale restart resurrected process")
		})

		t.Run("concurrent_hot_update_uses_latest_argv", func(t *testing.T) {
			f := setup(t, h)
			f.service.SetAutoApprove(true)
			const pkg = "svc-r2-hotconfig"
			install(t, f, serviceBundle(pkg))

			workDir := t.TempDir()
			logFile := filepath.Join(workDir, "argv.log")
			pidFile := filepath.Join(workDir, "daemon.pid")
			script := execjobtest.Script(t, workDir, "svc-log", `
printf '%s\n' "$1" >> "$2"
printf '%d\n' "$$" > "$3"
exec /bin/cat
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "daemon",
				"argv": []string{script, "old", logFile, pidFile},
			}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				raw, err := os.ReadFile(logFile)
				return err == nil && strings.Contains(string(raw), "old\n")
			}, "initial old service did not log")

			paused := make(chan struct{})
			release := make(chan struct{})
			var pausedOnce atomic.Bool
			cbName := "test:r2_pause_restart_config"
			if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == (model.PluginService{}).TableName() {
					if pausedOnce.CompareAndSwap(false, true) {
						close(paused)
						<-release
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

			errCh := make(chan error, 1)
			go func() {
				_, err := f.service.RestartService(f.ctx, pkg, "daemon")
				errCh <- err
			}()
			<-paused

			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "daemon",
				"argv": []string{script, "new", logFile, pidFile},
			}); err != nil {
				close(release)
				t.Fatalf("hot-update start_service failed: %v", err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				raw, err := os.ReadFile(logFile)
				return err == nil && strings.Contains(string(raw), "new\n")
			}, "hot-updated new service did not log")

			close(release)
			if err := <-errCh; err != nil {
				t.Fatalf("RestartService after hot-update failed: %v", err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				raw, err := os.ReadFile(logFile)
				return err == nil && strings.Count(string(raw), "new\n") >= 2
			}, "restarted service did not launch with new argv")

			rawLog, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(strings.TrimSpace(string(rawLog)), "old") || strings.Count(string(rawLog), "old\n") != 1 {
				t.Fatalf("concurrent RestartService reverted process back to old argv: log=%q", string(rawLog))
			}
			list, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range list {
				if item.Package == pkg && item.Name == "daemon" {
					if item.Phase != model.PluginServicePhaseRunning || !slices.Contains(item.Argv, "new") {
						t.Fatalf("unexpected service status after restart: %+v", item)
					}
				}
			}
		})
	})
}

func TestManagedServiceUndoLocalCancelRestoresRunningService(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)
		f.service.jobGrace = 600 * time.Millisecond

		const pkg = "local-undo-cancel"
		created, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
			Name:        pkg,
			Title:       "Undo Cancel Restore",
			Description: "Tests UndoLocal cancel restores running service",
			Permissions: []string{model.PluginPermExec},
			Tools: map[string]model.PluginTool{
				"start_service": {
					Description:  "start",
					Script:       "start_service.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
			Files: map[string]string{
				"start_service.js": "export default input => morning.exec.startService(input)",
				"marker":           "v1",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		edited, err := f.service.EditLocal(f.ctx, PluginEditInput{
			Name:          pkg,
			IfMatchDigest: created.Digest,
			Summary:       "update marker to v2",
			Ops:           []PluginEditOp{{Op: "putFile", Path: "marker", Content: "v2"}},
		})
		if err != nil {
			t.Fatal(err)
		}

		workDir := t.TempDir()
		pidFile := filepath.Join(workDir, "worker.pid")
		eofFile := filepath.Join(workDir, "worker.eof")
		releaseFile := filepath.Join(workDir, "worker.release")
		script := execjobtest.Script(t, workDir, "slow-eof", `
printf '%d\n' "$$" > "$1"
while IFS= read -r _; do :; done
printf 'eof\n' > "$2"
while [ ! -f "$3" ]; do sleep 0.05; done
`)
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "worker",
			"argv": []string{script, pidFile, eofFile, releaseFile},
		}); err != nil {
			t.Fatal(err)
		}
		var pid1 int
		waitUntil(t, 5*time.Second, func() bool {
			pid1 = readPIDFile(pidFile)
			return pid1 > 0 && execjobtest.Alive(pid1)
		}, "worker did not start before UndoLocal")

		undoCtx, cancelUndo := context.WithCancel(f.ctx)
		undoErrCh := make(chan error, 1)
		go func() {
			_, err := f.service.UndoLocal(undoCtx, pkg)
			undoErrCh <- err
		}()
		waitUntil(t, 5*time.Second, func() bool {
			_, err := os.Stat(eofFile)
			return err == nil
		}, "UndoLocal did not close service stdin for stop")

		cancelUndo()
		undoErr := <-undoErrCh
		_ = os.WriteFile(releaseFile, []byte("go"), 0o644)
		if !errors.Is(undoErr, context.Canceled) {
			t.Fatalf("canceled UndoLocal err = %v, want context.Canceled", undoErr)
		}

		pkgAfter, err := f.service.packageRow(f.ctx, pkg)
		if err != nil || pkgAfter.Digest != edited.Digest {
			t.Fatalf("package digest after canceled UndoLocal = %q err=%v, want %q", pkgAfter.Digest, err, edited.Digest)
		}
		svcRow, err := f.store.PluginService(f.ctx, pkg, "worker")
		if err != nil || svcRow.ApprovedDigest != edited.Digest || svcRow.DesiredState != model.PluginServiceDesiredRunning {
			t.Fatalf("service row after canceled UndoLocal = %+v err=%v", svcRow, err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			pid2 := readPIDFile(pidFile)
			list, lErr := f.service.ListServices(f.ctx)
			if pid2 <= 0 || pid2 == pid1 || !execjobtest.Alive(pid2) || lErr != nil {
				return false
			}
			for _, item := range list {
				if item.Package == pkg && item.Name == "worker" {
					return item.Phase == model.PluginServicePhaseRunning && item.DesiredState == model.PluginServiceDesiredRunning && !item.DigestMismatch
				}
			}
			return false
		}, "canceled UndoLocal did not restore running worker")
	})
}

func TestManagedServiceConcurrentListServicesDoesNotStopUpgradedV2(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		t.Run("running_a_and_stopped_b_upgraded_to_v2", func(t *testing.T) {
			f := setup(t, h)
			f.service.SetAutoApprove(true)
			const pkg = "svc-r2-list-a"
			srcDir := t.TempDir()
			bundle := serviceBundle(pkg)
			sourceFixtureDirectory(t, srcDir, bundle)
			if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
				t.Fatal(err)
			}

			workDir := t.TempDir()
			pidA := filepath.Join(workDir, "a.pid")
			pidB := filepath.Join(workDir, "b.pid")
			script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "a",
				"argv": []string{script, pidA},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "b",
				"argv": []string{script, pidB},
			}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return readPIDFile(pidA) > 0 && execjobtest.Alive(readPIDFile(pidA)) && readPIDFile(pidB) > 0 && execjobtest.Alive(readPIDFile(pidB))
			}, "a and b did not start")
			if _, err := execFunction(t, f, pkg, "stop_service", map[string]any{"name": "b"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(readPIDFile(pidB))
			}, "b did not stop")

			f.service.SetAutoApprove(false)
			paused := make(chan struct{})
			release := make(chan struct{})
			var pausedOnce atomic.Bool
			cbName := "test:r2_pause_list_upgrade_a"
			if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == (model.PluginService{}).TableName() {
					if pausedOnce.CompareAndSwap(false, true) {
						close(paused)
						<-release
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

			oldListErrCh := make(chan error, 1)
			go func() {
				_, err := f.service.ListServices(f.ctx)
				oldListErrCh <- err
			}()
			<-paused

			bundle.Manifest.Version = "2.0.0"
			bundle.Files["marker"] = []byte("v2")
			sourceFixtureDirectory(t, srcDir, bundle)
			v2Digest := bundleDigest(bundle)
			if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v2Digest}); err != nil {
				close(release)
				t.Fatalf("approved upgrade to v2 failed: %v", err)
			}
			var pidA2 int
			waitUntil(t, 5*time.Second, func() bool {
				pidA2 = readPIDFile(pidA)
				list, lErr := f.service.ListServices(f.ctx)
				if pidA2 <= 0 || !execjobtest.Alive(pidA2) || lErr != nil {
					return false
				}
				for _, item := range list {
					if item.Package == pkg && item.Name == "a" {
						return item.Phase == model.PluginServicePhaseRunning && !item.DigestMismatch
					}
				}
				return false
			}, "service a did not run on v2 before releasing stale list")

			close(release)
			if err := <-oldListErrCh; err != nil {
				t.Fatalf("stale ListServices err: %v", err)
			}

			afterList, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range afterList {
				if item.Package == pkg && item.Name == "a" {
					if item.Phase != model.PluginServicePhaseRunning || item.DigestMismatch {
						t.Fatalf("stale ListServices stopped upgraded v2 service a: %+v", item)
					}
				}
			}
			if !execjobtest.Alive(pidA2) {
				t.Fatalf("v2 service a process %d died after stale ListServices resumed", pidA2)
			}
		})

		t.Run("stopped_b_upgraded_and_restarted_on_v2", func(t *testing.T) {
			f := setup(t, h)
			f.service.SetAutoApprove(true)
			const pkg = "svc-r2-list-b"
			srcDir := t.TempDir()
			bundle := serviceBundle(pkg)
			sourceFixtureDirectory(t, srcDir, bundle)
			if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
				t.Fatal(err)
			}

			workDir := t.TempDir()
			pidB := filepath.Join(workDir, "b.pid")
			script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "b",
				"argv": []string{script, pidB},
			}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return readPIDFile(pidB) > 0 && execjobtest.Alive(readPIDFile(pidB))
			}, "b did not start")
			if _, err := execFunction(t, f, pkg, "stop_service", map[string]any{"name": "b"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(readPIDFile(pidB))
			}, "b did not stop")

			f.service.SetAutoApprove(false)
			paused := make(chan struct{})
			release := make(chan struct{})
			var pausedOnce atomic.Bool
			cbName := "test:r2_pause_list_upgrade_b"
			if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == (model.PluginService{}).TableName() {
					if pausedOnce.CompareAndSwap(false, true) {
						close(paused)
						<-release
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

			oldListErrCh := make(chan error, 1)
			go func() {
				_, err := f.service.ListServices(f.ctx)
				oldListErrCh <- err
			}()
			<-paused

			bundle.Manifest.Version = "2.0.0"
			bundle.Files["marker"] = []byte("v2")
			sourceFixtureDirectory(t, srcDir, bundle)
			v2Digest := bundleDigest(bundle)
			if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v2Digest}); err != nil {
				close(release)
				t.Fatalf("approved upgrade to v2 failed: %v", err)
			}
			if _, err := f.service.RestartService(f.ctx, pkg, "b"); err != nil {
				close(release)
				t.Fatalf("RestartService(b) on v2 failed: %v", err)
			}
			var pidB2 int
			waitUntil(t, 5*time.Second, func() bool {
				pidB2 = readPIDFile(pidB)
				return pidB2 > 0 && execjobtest.Alive(pidB2)
			}, "restarted v2 service b did not start")

			close(release)
			if err := <-oldListErrCh; err != nil {
				t.Fatalf("stale ListServices err: %v", err)
			}

			afterList, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range afterList {
				if item.Package == pkg && item.Name == "b" {
					if item.Phase != model.PluginServicePhaseRunning || item.DesiredState != model.PluginServiceDesiredRunning || item.DigestMismatch {
						t.Fatalf("stale ListServices stopped restarted v2 service b: %+v", item)
					}
				}
			}
			if !execjobtest.Alive(pidB2) {
				t.Fatalf("v2 service b process %d died after stale ListServices resumed", pidB2)
			}
		})
	})
}

func TestManagedServiceConcurrentListServicesPackageQueryBarrierDoesNotStopUpgradedV2(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		t.Run("running_a_and_stopped_b_upgraded_to_v2", func(t *testing.T) {
			f := setup(t, h)
			f.service.SetAutoApprove(true)
			const pkg = "svc-r3-pkg-a"
			srcDir := t.TempDir()
			bundle := serviceBundle(pkg)
			sourceFixtureDirectory(t, srcDir, bundle)
			if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
				t.Fatal(err)
			}

			workDir := t.TempDir()
			pidA := filepath.Join(workDir, "a.pid")
			pidB := filepath.Join(workDir, "b.pid")
			script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "a",
				"argv": []string{script, pidA},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "b",
				"argv": []string{script, pidB},
			}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return readPIDFile(pidA) > 0 && execjobtest.Alive(readPIDFile(pidA)) && readPIDFile(pidB) > 0 && execjobtest.Alive(readPIDFile(pidB))
			}, "a and b did not start")
			if _, err := execFunction(t, f, pkg, "stop_service", map[string]any{"name": "b"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(readPIDFile(pidB))
			}, "b did not stop")

			f.service.SetAutoApprove(false)
			paused := make(chan struct{})
			release := make(chan struct{})
			var pausedOnce atomic.Bool
			cbName := "test:r3_pause_pkg_upgrade_a"
			if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == (model.PluginPackage{}).TableName() {
					if pausedOnce.CompareAndSwap(false, true) {
						close(paused)
						<-release
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

			oldListErrCh := make(chan error, 1)
			go func() {
				_, err := f.service.ListServices(f.ctx)
				oldListErrCh <- err
			}()
			<-paused

			bundle.Manifest.Version = "2.0.0"
			bundle.Files["marker"] = []byte("v2")
			sourceFixtureDirectory(t, srcDir, bundle)
			v2Digest := bundleDigest(bundle)
			if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v2Digest}); err != nil {
				close(release)
				t.Fatalf("approved upgrade to v2 failed: %v", err)
			}
			var pidA2 int
			waitUntil(t, 5*time.Second, func() bool {
				pidA2 = readPIDFile(pidA)
				list, lErr := f.service.ListServices(f.ctx)
				if pidA2 <= 0 || !execjobtest.Alive(pidA2) || lErr != nil {
					return false
				}
				for _, item := range list {
					if item.Package == pkg && item.Name == "a" {
						return item.Phase == model.PluginServicePhaseRunning && !item.DigestMismatch
					}
				}
				return false
			}, "service a did not run on v2 before releasing stale package query")

			close(release)
			if err := <-oldListErrCh; err != nil {
				t.Fatalf("stale ListServices err: %v", err)
			}

			afterList, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range afterList {
				if item.Package == pkg && item.Name == "a" {
					if item.Phase != model.PluginServicePhaseRunning || item.DesiredState != model.PluginServiceDesiredRunning || item.DigestMismatch {
						t.Fatalf("stale package query stopped upgraded v2 service a: %+v", item)
					}
				}
			}
			if !execjobtest.Alive(pidA2) {
				t.Fatalf("v2 service a process %d died after stale package query resumed", pidA2)
			}
		})

		t.Run("stopped_b_upgraded_and_restarted_on_v2", func(t *testing.T) {
			f := setup(t, h)
			f.service.SetAutoApprove(true)
			const pkg = "svc-r3-pkg-b"
			srcDir := t.TempDir()
			bundle := serviceBundle(pkg)
			sourceFixtureDirectory(t, srcDir, bundle)
			if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
				t.Fatal(err)
			}

			workDir := t.TempDir()
			pidB := filepath.Join(workDir, "b.pid")
			script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "b",
				"argv": []string{script, pidB},
			}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return readPIDFile(pidB) > 0 && execjobtest.Alive(readPIDFile(pidB))
			}, "b did not start")
			if _, err := execFunction(t, f, pkg, "stop_service", map[string]any{"name": "b"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(readPIDFile(pidB))
			}, "b did not stop")

			f.service.SetAutoApprove(false)
			paused := make(chan struct{})
			release := make(chan struct{})
			var pausedOnce atomic.Bool
			cbName := "test:r3_pause_pkg_upgrade_b"
			if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == (model.PluginPackage{}).TableName() {
					if pausedOnce.CompareAndSwap(false, true) {
						close(paused)
						<-release
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

			oldListErrCh := make(chan error, 1)
			go func() {
				_, err := f.service.ListServices(f.ctx)
				oldListErrCh <- err
			}()
			<-paused

			bundle.Manifest.Version = "2.0.0"
			bundle.Files["marker"] = []byte("v2")
			sourceFixtureDirectory(t, srcDir, bundle)
			v2Digest := bundleDigest(bundle)
			if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v2Digest}); err != nil {
				close(release)
				t.Fatalf("approved upgrade to v2 failed: %v", err)
			}
			if _, err := f.service.RestartService(f.ctx, pkg, "b"); err != nil {
				close(release)
				t.Fatalf("RestartService(b) on v2 failed: %v", err)
			}
			var pidB2 int
			waitUntil(t, 5*time.Second, func() bool {
				pidB2 = readPIDFile(pidB)
				return pidB2 > 0 && execjobtest.Alive(pidB2)
			}, "restarted v2 service b did not start")

			close(release)
			if err := <-oldListErrCh; err != nil {
				t.Fatalf("stale ListServices err: %v", err)
			}

			afterList, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range afterList {
				if item.Package == pkg && item.Name == "b" {
					if item.Phase != model.PluginServicePhaseRunning || item.DesiredState != model.PluginServiceDesiredRunning || item.DigestMismatch {
						t.Fatalf("stale package query stopped restarted v2 service b: %+v", item)
					}
				}
			}
			if !execjobtest.Alive(pidB2) {
				t.Fatalf("v2 service b process %d died after stale package query resumed", pidB2)
			}
		})

		t.Run("genuine_unapproved_installed_tamper_stops_service", func(t *testing.T) {
			f := setup(t, h)
			f.service.SetAutoApprove(true)
			const pkg = "svc-r3-tamper"
			srcDir := t.TempDir()
			bundle := serviceBundle(pkg)
			sourceFixtureDirectory(t, srcDir, bundle)
			if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
				t.Fatal(err)
			}

			workDir := t.TempDir()
			pidFile := filepath.Join(workDir, "daemon.pid")
			script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
			if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
				"name": "daemon",
				"argv": []string{script, pidFile},
			}); err != nil {
				t.Fatal(err)
			}
			var pid1 int
			waitUntil(t, 5*time.Second, func() bool {
				pid1 = readPIDFile(pidFile)
				return pid1 > 0 && execjobtest.Alive(pid1)
			}, "daemon did not start")

			f.service.SetAutoApprove(false)
			installedMarker := filepath.Join(f.service.directory, pkg, "marker")
			if err := os.WriteFile(installedMarker, []byte("tampered-on-disk"), 0o644); err != nil {
				t.Fatal(err)
			}
			list, err := f.service.ListServices(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, item := range list {
				if item.Package == pkg && item.Name == "daemon" {
					found = true
					if item.Phase != model.PluginServicePhaseStopped || item.DesiredState != model.PluginServiceDesiredRunning || !item.DigestMismatch {
						t.Fatalf("unapproved installed tamper got %+v, want stopped + desiredState=running + digestMismatch=true", item)
					}
				}
			}
			if !found {
				t.Fatalf("daemon missing from ListServices: %+v", list)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return !execjobtest.Alive(pid1)
			}, "unapproved installed tamper did not stop running daemon")
		})
	})
}

func TestManagedServiceListServicesProjectionAfterUpgradeRemovesExec(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)
		const pkg = "svc-r3-drop-exec"
		srcDir := t.TempDir()
		bundle := serviceBundle(pkg)
		sourceFixtureDirectory(t, srcDir, bundle)
		if _, err := f.service.InstallSource(f.ctx, srcDir); err != nil {
			t.Fatal(err)
		}

		workDir := t.TempDir()
		pidFile := filepath.Join(workDir, "worker.pid")
		script := execjobtest.Script(t, workDir, "svc", `
printf '%d\n' "$$" > "$1"
exec /bin/cat
`)
		if _, err := execFunction(t, f, pkg, "start_service", map[string]any{
			"name": "worker",
			"argv": []string{script, pidFile},
		}); err != nil {
			t.Fatal(err)
		}
		var pid1 int
		waitUntil(t, 5*time.Second, func() bool {
			pid1 = readPIDFile(pidFile)
			return pid1 > 0 && execjobtest.Alive(pid1)
		}, "worker did not start")

		f.service.SetAutoApprove(false)
		bundle.Manifest.Version = "2.0.0"
		bundle.Manifest.Permissions = nil
		sourceFixtureDirectory(t, srcDir, bundle)
		v2Digest := bundleDigest(bundle)
		if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{pkg}, map[string]string{pkg: v2Digest}); err != nil {
			t.Fatalf("approved upgrade removing exec failed: %v", err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !execjobtest.Alive(pid1)
		}, "upgrade removing exec did not stop worker")

		dbRow, err := f.store.PluginService(f.ctx, pkg, "worker")
		if err != nil || dbRow.DesiredState != model.PluginServiceDesiredStopped {
			t.Fatalf("DB desired_state = %q err=%v, want stopped", dbRow.DesiredState, err)
		}
		list, err := f.service.ListServices(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, item := range list {
			if item.Package == pkg && item.Name == "worker" {
				found = true
				if item.DesiredState != model.PluginServiceDesiredStopped || item.Phase != model.PluginServicePhaseStopped || item.DigestMismatch {
					t.Fatalf("ListServices after upgrade removing exec = %+v, want desiredState=stopped phase=stopped digestMismatch=false", item)
				}
			}
		}
		if !found {
			t.Fatalf("worker missing from ListServices: %+v", list)
		}
	})
}
