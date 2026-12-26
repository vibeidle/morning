//go:build darwin || linux

package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
		body := httpJSONRequest(t, server, "", "GET", "/api/v1/plugins/services", 200, &httpList)
		if len(httpList.Items) != 1 || httpList.Items[0].Package != pkg || httpList.Items[0].Name != "worker" || httpList.Items[0].Phase != model.PluginServicePhaseRunning {
			t.Fatalf("HTTP listServices = %+v", httpList)
		}
		if strings.Contains(body, "secret-bar-value") || strings.Contains(body, `"env"`) {
			t.Fatalf("HTTP listServices leaked env: %s", body)
		}

		httpJSONRequest(t, server, "viewer-token", "GET", "/api/v1/plugins/services", 403, nil)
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

		orphanDir := t.TempDir()
		orphanPID := filepath.Join(orphanDir, "orphan.pid")
		orphanLock := filepath.Join(orphanDir, "orphan.lock")
		orphanEOF := filepath.Join(orphanDir, "orphan.eof")
		helperCmd := exec.Command("/bin/sh", "-c", `
exec 3>&1
(
  sleep 60
) | MORNING_SERVICE_SUPERVISED=1 "$1" "$2" "$3" "$4" &
wait
`, "sh", svcScript, orphanPID, orphanLock, orphanEOF)
		helperCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := helperCmd.Start(); err != nil {
			t.Fatal(err)
		}
		var childPID int
		waitUntil(t, 5*time.Second, func() bool {
			childPID = readPIDFile(orphanPID)
			return childPID > 0 && execjobtest.Alive(childPID)
		}, "orphan simulation child did not start")
		_ = syscall.Kill(helperCmd.Process.Pid, syscall.SIGKILL)
		_ = helperCmd.Wait()
		rPipe, wPipe, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		directDir := t.TempDir()
		directPID := filepath.Join(directDir, "direct.pid")
		directLock := filepath.Join(directDir, "direct.lock")
		directEOF := filepath.Join(directDir, "direct.eof")
		directCmd := exec.Command(svcScript, directPID, directLock, directEOF)
		directCmd.Env = append(os.Environ(), "MORNING_SERVICE_SUPERVISED=1")
		directCmd.Stdin = rPipe
		if err := directCmd.Start(); err != nil {
			_ = rPipe.Close()
			_ = wPipe.Close()
			t.Fatal(err)
		}
		_ = rPipe.Close()
		var dPID int
		waitUntil(t, 5*time.Second, func() bool {
			dPID = readPIDFile(directPID)
			return dPID > 0 && execjobtest.Alive(dPID)
		}, "direct stdin-eof child did not start")
		_ = wPipe.Close()
		waitUntil(t, 5*time.Second, func() bool {
			_, eErr := os.Stat(directEOF)
			_, lErr := os.Stat(directLock)
			return eErr == nil && os.IsNotExist(lErr)
		}, "closing stdin write end did not trigger clean EOF exit and lock release")
		_ = directCmd.Wait()
		if execjobtest.Alive(childPID) {
			_ = syscall.Kill(-helperCmd.Process.Pid, syscall.SIGKILL)
		}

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
