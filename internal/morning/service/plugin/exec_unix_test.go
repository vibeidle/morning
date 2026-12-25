//go:build darwin || linux

package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	api "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/internal/testutil/execjobtest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func execBundle(name string) model.PluginBundle {
	functions := map[string]model.PluginTool{}
	files := map[string][]byte{"marker": []byte("package directory")}
	for function, expression := range map[string]string{
		"start": "morning.exec.start(input)", "wait": "morning.exec.wait(input)",
		"kill": "morning.exec.kill(input)", "list": "({jobs:morning.exec.list()})",
		"readonly": "morning.exec.start(input)", "readkill": "morning.exec.kill(input)",
	} {
		path := function + ".js"
		files[path] = []byte("export default input => " + expression)
		functions[function] = model.PluginTool{Description: function, Script: path, ReadOnly: function != "start" && function != "kill", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}
	}
	return model.PluginBundle{Manifest: model.PluginManifest{Name: name, Description: "Test exec jobs", Version: "1.0.0", Permissions: []string{model.PluginPermExec}, Tools: functions}, Files: files}
}

func execFunction(t *testing.T, f fixture, pkg, fn string, in any) (runtime.Result, error) {
	t.Helper()
	snapshot, err := f.service.Accept(f.ctx, pkg+"."+fn, raw(t, in))
	if err != nil {
		t.Fatal(err)
	}
	return f.service.Run(f.ctx, snapshot, nil)
}

func execResult[T any](t *testing.T, f fixture, pkg, fn string, in any) (T, runtime.Result) {
	t.Helper()
	var out T
	result, err := execFunction(t, f, pkg, fn, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(result.Output, &out); err != nil {
		t.Fatalf("decode %s: %s: %v", fn, result.Output, err)
	}
	return out, result
}

func startExec(t *testing.T, f fixture, pkg string, in map[string]any) (string, runtime.Result) {
	t.Helper()
	job, result := execResult[struct {
		JobID string `json:"jobID"`
	}](t, f, pkg, "start", in)
	if job.JobID == "" || !result.WriteAttempted {
		t.Fatalf("missing job ID or write attempt: %+v", result)
	}
	return job.JobID, result
}

func TestExecJobsCrossCalls(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-exec"
		f := setup(t, h)
		install(t, f, execBundle(pkg))
		dir := t.TempDir()
		barrier := execjobtest.FIFO(t, dir)
		canary := filepath.Join(dir, "shell-was-used")
		arg := "; touch " + canary
		script := execjobtest.Script(t, dir, "long-job", `test -f marker || exit 7
read -r message
printf 'begin:%s:%s:%s\n' "$MESSAGE" "$message" "$1"
read -r unused < "$2"
printf 'last\n'
printf 'diagnostic\n' >&2
exit 3
`)
		in := map[string]any{"argv": []string{script, arg, barrier}, "env": map[string]string{"MESSAGE": "env"}, "stdin": "input\n"}
		id, start := startExec(t, f, pkg, in)
		poll := map[string]any{"jobID": id, "timeoutSeconds": 0.005}
		first := "begin:env:input:" + arg + "\n"
		execjobtest.Until(t, func() bool {
			state, result := execResult[jobResult](t, f, pkg, "wait", poll)
			if state.Status != "running" || state.ExitCode != nil || result.WriteAttempted {
				t.Fatalf("poll returned %+v, write=%v", state, result.WriteAttempted)
			}
			return state.Stdout == first
		}, "job did not print its first line")
		var fd int
		execjobtest.Until(t, func() bool {
			var err error
			fd, err = unix.Open(barrier, unix.O_WRONLY|unix.O_NONBLOCK, 0)
			if err != nil && !errors.Is(err, unix.ENXIO) {
				t.Fatal(err)
			}
			return err == nil
		}, "job did not open the barrier")
		_, err := unix.Write(fd, []byte("continue\n"))
		closeErr := unix.Close(fd)
		if err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
		state, _ := execResult[jobResult](t, f, pkg, "wait", map[string]any{"jobID": id, "timeoutSeconds": 1})
		if state.Status != "exited" || state.ExitCode == nil || *state.ExitCode != 3 || state.Stdout != first+"last\n" || state.Stderr != "diagnostic\n" || state.Truncated {
			t.Fatalf("final job: %+v", state)
		}
		if _, err := os.Stat(canary); !os.IsNotExist(err) {
			t.Fatalf("argv was interpreted by a shell: %v", err)
		}
		assertExecReceipt(t, h, f, start.ReceiptID, "exec.start", id)
	})
}

func TestExecJobsStopTree(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		for _, action := range []string{"kill", "administrator", "disable", "update", "uninstall"} {
			t.Run(action, func(t *testing.T) {
				pkg := "local-exec-" + action
				f := setup(t, h)
				f.service.jobGrace = 25 * time.Millisecond
				if action == "administrator" {
					f.service.jobGrace = 1250 * time.Millisecond
				}
				bundle := execBundle(pkg)
				var directory string
				if action == "update" {
					directory = t.TempDir()
					sourceFixtureDirectory(t, directory, bundle)
					if _, err := f.service.InstallSource(f.ctx, directory); err != nil {
						t.Fatal(err)
					}
				} else {
					install(t, f, bundle)
				}
				argv, ready := execjobtest.Tree(t)
				id, _ := startExec(t, f, pkg, map[string]any{"argv": argv})
				pid := ready()
				switch action {
				case "kill":
					killed, result := execResult[model.PluginJob](t, f, pkg, "kill", map[string]any{"jobID": id})
					if !result.WriteAttempted || killed.Status != "killed" {
						t.Fatalf("kill result: %+v", result)
					}
					assertExecReceipt(t, h, f, result.ReceiptID, "exec.kill", id)
				case "administrator":
					checkAdminKill(t, f, pkg, id, argv)
				case "disable":
					if err := f.service.SetEnabled(f.ctx, pkg, false); err != nil {
						t.Fatal(err)
					}
				case "update":
					bundle.Manifest.Version = "2.0.0"
					sourceFixtureDirectory(t, directory, bundle)
					updates, err := f.service.CheckUpdates(f.ctx)
					if err != nil || updates[pkg].State != "available" {
						t.Fatalf("update not offered: %+v %v", updates, err)
					}
					jobs, err := f.service.ListJobs(f.ctx)
					if err != nil || len(jobs) != 1 || jobs[0].ID != id {
						t.Fatalf("check stopped running job: %+v %v", jobs, err)
					}
					if err := f.service.ApplyUpdates(f.ctx, []string{pkg}); err != nil {
						t.Fatal(err)
					}
				case "uninstall":
					if err := f.service.Uninstall(f.ctx, pkg); err != nil {
						t.Fatal(err)
					}
				}
				execjobtest.Gone(t, pid)
				killed, err := f.service.KillJob(f.ctx, pkg, id)
				if err != nil || killed.ID != id || killed.Status != "killed" {
					t.Fatalf("retained terminal job: %+v, %v", killed, err)
				}
				jobs, err := f.service.ListJobs(f.ctx)
				if err != nil || len(jobs) != 0 {
					t.Fatalf("running jobs: %+v, %v", jobs, err)
				}
			})
		}
	})
}

func checkAdminKill(t *testing.T, f fixture, pkg, jobID string, argv []string) {
	t.Helper()
	const ordinaryTimeout = time.Second
	channels, err := channel.New(4, channel.ToolConfig{Timeout: ordinaryTimeout, TimeoutMax: 3 * time.Second}, f.store, nil, nil)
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
	t.Cleanup(func() { logs.Close() })
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "exec-fixture"}, "", auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 5, WriteTimeoutSeconds: 10, IdleTimeoutSeconds: 5, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1 << 20}
	server, err := api.New(api.Deps{Config: cfg, Logs: logs, Auth: authentication, Channels: channels, CallTimeout: ordinaryTimeout, Catalog: f.catalog, Plugins: f.service})
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, want int, out any) {
		t.Helper()
		req := httptest.NewRequestWithContext(auth.LocalContext(t.Context()), method, path, nil)
		resp := httptest.NewRecorder()
		server.Handler().ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, resp.Code, want, resp.Body)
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
	}
	const listPath = "/api/v1/plugins/jobs"
	var jobs api.PluginJobsResp
	request("GET", listPath, 200, &jobs)
	if len(jobs.Items) != 1 || jobs.Items[0].Package != pkg || jobs.Items[0].JobID != jobID || jobs.Items[0].Status != "running" || jobs.Items[0].StartedAt.IsZero() || !slices.Equal(jobs.Items[0].Argv, argv) {
		t.Fatalf("administrator jobs: %+v", jobs)
	}
	request("POST", "/api/v1/plugins/local-other/jobs/"+jobID+"/kill", 404, nil)
	var stopped api.PluginJobResp
	request("POST", "/api/v1/plugins/"+pkg+"/jobs/"+jobID+"/kill", 200, &stopped)
	if stopped.JobID != jobID || stopped.Status != "killed" {
		t.Fatalf("administrator kill: %+v", stopped)
	}
	request("GET", listPath, 200, &jobs)
	if len(jobs.Items) != 0 {
		t.Fatalf("killed job still listed as running: %+v", jobs)
	}
}

func TestExecJobsShutdown(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-exec"
		f := setup(t, h)
		f.service.jobGrace = 25 * time.Millisecond
		install(t, f, execBundle(pkg))
		argv, ready := execjobtest.Tree(t)
		jobID, _ := startExec(t, f, pkg, map[string]any{"argv": argv})
		pid := ready()
		f.service.Close()
		execjobtest.Gone(t, pid)
		f.service = New(f.store, f.catalog, f.runtime, f.workspace, f.service.directory)
		f.service.SetAutoApprove(true)
		t.Cleanup(f.service.Close)
		f.runtime.SetExecResolver(f.service)
		f.catalog.SetInstalledFunctions(f.service)
		if _, err := execFunction(t, f, pkg, "wait", map[string]any{"jobID": jobID}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("old job ID survived restart: %v", err)
		}
	})
}

func TestExecJobsIsolationAccountingAndBounds(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const first, second = "local-exec", "local-other"
		f := setup(t, h)
		install(t, f, execBundle(first))
		install(t, f, execBundle(second))
		dir := t.TempDir()
		canary := filepath.Join(dir, "readonly-started")
		script := execjobtest.Script(t, dir, "canary", "printf 'started' > \"$1\"\n")
		in := map[string]any{"argv": []string{script, canary}}
		if result, err := execFunction(t, f, first, "readonly", in); !errors.Is(err, errors.ErrPermissionDenied) || result.WriteAttempted {
			t.Fatalf("read-only start: %+v, %v", result, err)
		}
		if result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default input => morning.exec.start(input)`, Input: raw(t, in)}); !errors.Is(err, errors.ErrPermissionDenied) || result.WriteAttempted {
			t.Fatalf("standalone start: %+v, %v", result, err)
		}
		if _, err := os.Stat(canary); !os.IsNotExist(err) {
			t.Fatalf("read-only start created file: %v", err)
		}
		badArgv := map[string]any{"argv": []any{script, canary, nil}}
		if result, err := execFunction(t, f, first, "start", badArgv); !errors.Is(err, errors.ErrInvalidArgument) || result.WriteAttempted {
			t.Fatalf("null argv element: %+v, %v", result, err)
		}
		stdout := execjobtest.Script(t, dir, "output", "printf 'discard%065535d!' 0\nprintf 'stderr' >&2\n")
		id, _ := startExec(t, f, first, map[string]any{"argv": []string{stdout}, "cwd": dir})
		byID := map[string]any{"jobID": id}
		for _, operation := range []string{"wait", "kill"} {
			if _, err := execFunction(t, f, second, operation, byID); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("foreign %s: %v", operation, err)
			}
		}
		if result, err := execFunction(t, f, first, "readkill", byID); !errors.Is(err, errors.ErrPermissionDenied) || result.WriteAttempted {
			t.Fatalf("read-only kill: %+v, %v", result, err)
		}
		type jobList struct {
			Jobs []model.PluginJob `json:"jobs"`
		}
		listed, _ := execResult[jobList](t, f, second, "list", map[string]any{})
		if len(listed.Jobs) != 0 {
			t.Fatalf("foreign list: %+v", listed)
		}
		state, _ := execResult[jobResult](t, f, first, "wait", byID)
		if state.Status != "exited" || state.ExitCode == nil || *state.ExitCode != 0 || !state.Truncated || state.Stdout != strings.Repeat("0", 65535)+"!" || state.Stderr != "stderr" {
			t.Fatalf("job tail: status=%s code=%v truncated=%t bytes=%d stderr=%q", state.Status, state.ExitCode, state.Truncated, len(state.Stdout), state.Stderr)
		}
		listed, _ = execResult[jobList](t, f, first, "list", map[string]any{})
		if len(listed.Jobs) != 1 || listed.Jobs[0].ID != id || listed.Jobs[0].Status != "exited" {
			t.Fatalf("own list: %+v", listed)
		}
		missing := map[string]any{"argv": []string{filepath.Join(dir, "missing")}}
		failedID, _ := startExec(t, f, first, missing)
		state, _ = execResult[jobResult](t, f, first, "wait", map[string]any{"jobID": failedID})
		if state.Status != "failed_to_start" || state.ExitCode != nil {
			t.Fatalf("missing executable: %+v", state)
		}
	})
}

func TestExecRunningSlots(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test: subprocess")
	}
	service := New(nil, nil, nil, nil, "")
	service.jobGrace = time.Millisecond
	t.Cleanup(service.Close)
	scope := execScope{name: "local-exec", directory: t.TempDir()}
	start := func(argv ...string) string {
		t.Helper()
		id, err := service.startJob(t.Context(), scope, execStartInput{Argv: argv})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	wait := func(id, status string) {
		t.Helper()
		result, err := service.waitJob(t.Context(), scope.name, id, nil)
		if err != nil || result.Status != status {
			t.Fatalf("wait %s: %+v %v", id, result, err)
		}
	}
	var finished []string
	for range 16 {
		id := start("/usr/bin/true")
		wait(id, jobExited)
		finished = append(finished, id)
	}
	wait(start("/usr/bin/true"), jobExited)
	failed := start(filepath.Join(scope.directory, "missing"))
	for range 16 {
		start("sleep", "60")
	}
	if _, err := service.startJob(t.Context(), scope, execStartInput{Argv: []string{"sleep", "60"}}); !errors.Is(err, errors.ErrResourceExhausted) {
		t.Fatalf("17th running job: %v", err)
	}
	for _, id := range finished {
		wait(id, jobExited)
	}
	wait(failed, jobStartFailed)
}

func assertExecReceipt(t *testing.T, h *database.Handle, f fixture, receiptID, name, jobID string) {
	t.Helper()
	rows, err := scriptdb.New(h).Receipt(f.ctx, receiptID, "principal:"+auth.LocalAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rows, func(row scriptmodel.Record) bool {
		return row.Name == name && row.Status == "succeeded" && row.WriteAttempted && strings.Contains(row.Output, jobID)
	}) {
		t.Fatalf("missing %s in receipt %+v", name, rows)
	}
}

// TestExecOfflineToolchainDefaults checks the child's actual environment: uv and npm stay offline unless the caller sets the variable.
func TestExecOfflineToolchainDefaults(t *testing.T) {
	t.Setenv("UV_PYTHON_DOWNLOADS", "automatic")
	if testing.Short() {
		t.Skip("integration test: subprocess")
	}
	service := New(nil, nil, nil, nil, "")
	t.Cleanup(service.Close)
	scope := execScope{name: "local-exec", directory: t.TempDir()}
	run := func(env map[string]string) string {
		t.Helper()
		id, err := service.startJob(t.Context(), scope, execStartInput{Argv: []string{"/bin/sh", "-c", `printf '%s|%s' "$UV_PYTHON_DOWNLOADS" "$NPM_CONFIG_IGNORE_SCRIPTS"`}, Env: env})
		if err != nil {
			t.Fatal(err)
		}
		result, err := service.waitJob(t.Context(), scope.name, id, nil)
		if err != nil || result.Status != jobExited {
			t.Fatalf("wait: %+v %v", result, err)
		}
		return result.Stdout
	}
	if got := run(nil); got != "never|true" {
		t.Fatalf("default env = %q, want never|true", got)
	}
	if got := run(map[string]string{"UV_PYTHON_DOWNLOADS": "manual", "NPM_CONFIG_IGNORE_SCRIPTS": "false"}); got != "manual|false" {
		t.Fatalf("explicit env = %q, want manual|false", got)
	}
}

func TestExecRequiresExplicitManifestDeclaration(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-noexec"
		f := setup(t, h)
		b := execBundle(pkg)
		b.Manifest.Permissions = nil
		install(t, f, b)
		if _, err := execFunction(t, f, pkg, "start", map[string]any{"argv": []string{"/usr/bin/true"}}); !errors.Is(err, errors.ErrPermissionDenied) || !strings.Contains(err.Error(), "exec") {
			t.Fatalf("exec.start without exec permission = %v, want permission denied mentioning exec", err)
		}
		if _, err := execFunction(t, f, pkg, "kill", map[string]any{"jobID": "missing"}); !errors.Is(err, errors.ErrPermissionDenied) || !strings.Contains(err.Error(), "exec") {
			t.Fatalf("exec.kill without exec permission = %v, want permission denied mentioning exec", err)
		}
	})
}

func TestExecInjectsStablePluginDataDir(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-datadir"
		f := setup(t, h)
		b := execBundle(pkg)
		install(t, f, b)
		dir := t.TempDir()
		writeScript := execjobtest.Script(t, dir, "write-data", `printf '%s' "$MORNING_PLUGIN_DATA_DIR"
printf 'persisted-v1' > "$MORNING_PLUGIN_DATA_DIR/state.txt"`)
		jobID, _ := startExec(t, f, pkg, map[string]any{
			"argv": []string{writeScript},
			"env":  map[string]any{"MORNING_PLUGIN_DATA_DIR": "/caller/override"},
		})
		res, _ := execResult[jobResult](t, f, pkg, "wait", map[string]any{"jobID": jobID, "timeoutSeconds": 5})
		if res.Status != jobExited {
			t.Fatalf("write-data failed: %+v", res)
		}
		realHome, err := filepath.EvalSymlinks(filepath.Dir(f.service.directory))
		if err != nil {
			t.Fatal(err)
		}
		wantDir := filepath.Join(realHome, "data", "plugins", pkg)
		if res.Stdout != wantDir {
			t.Fatalf("MORNING_PLUGIN_DATA_DIR = %q, want %q", res.Stdout, wantDir)
		}
		pkgDir := filepath.Join(realHome, filepath.Base(f.service.directory), pkg)
		if strings.HasPrefix(res.Stdout, pkgDir+string(filepath.Separator)) || res.Stdout == pkgDir {
			t.Fatalf("data dir %q must be outside package dir %q", res.Stdout, pkgDir)
		}
		b.Manifest.Version = "2.0.0"
		install(t, f, b)
		readScript := execjobtest.Script(t, dir, "read-data", `cat "$MORNING_PLUGIN_DATA_DIR/state.txt"`)
		jobID2, _ := startExec(t, f, pkg, map[string]any{
			"argv": []string{readScript},
			"env":  map[string]any{"MORNING_PLUGIN_DATA_DIR": ""},
		})
		res2, _ := execResult[jobResult](t, f, pkg, "wait", map[string]any{"jobID": jobID2, "timeoutSeconds": 5})
		if res2.Status != jobExited || res2.Stdout != "persisted-v1" {
			t.Fatalf("data did not survive reinstall: %+v", res2)
		}
		gotEnv := jobEnvironment(
			[]string{"PATH=/usr/bin", "MORNING_PLUGIN_DATA_DIR=/inherited/override"},
			wantDir,
			map[string]string{"MORNING_PLUGIN_DATA_DIR": "/caller/override", "CUSTOM": "1"},
		)
		var dataDirEntries []string
		for _, entry := range gotEnv {
			if strings.HasPrefix(entry, pluginDataDirEnv+"=") {
				dataDirEntries = append(dataDirEntries, entry)
			}
		}
		if len(dataDirEntries) != 1 || dataDirEntries[0] != pluginDataDirEnv+"="+wantDir {
			t.Fatalf("jobEnvironment data dir entries = %v, want single %s=%s", dataDirEntries, pluginDataDirEnv, wantDir)
		}
	})
}

func TestExecRejectsSymlinkedPluginDataPaths(t *testing.T) {
	t.Parallel()
	const pkg = "local-symlink-data"

	t.Run("symlinked-home", func(t *testing.T) {
		t.Parallel()
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(outside, "plugins"), 0o755); err != nil {
			t.Fatal(err)
		}
		linkHome := filepath.Join(t.TempDir(), "home-link")
		if err := os.Symlink(outside, linkHome); err != nil {
			t.Fatal(err)
		}
		service := New(nil, nil, nil, nil, filepath.Join(linkHome, "plugins"))
		t.Cleanup(service.Close)
		scope := execScope{name: pkg, directory: filepath.Join(outside, "plugins"), execAllowed: true}
		if _, err := service.startJob(t.Context(), scope, execStartInput{Argv: []string{"/usr/bin/true"}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("symlinked home err = %v, want ErrInvalidArgument", err)
		}
		if _, err := os.Lstat(filepath.Join(outside, "data", "plugins", pkg)); !os.IsNotExist(err) {
			t.Fatalf("unexpected data dir created in symlink target: %v", err)
		}
	})

	t.Run("symlinked-ancestor", func(t *testing.T) {
		t.Parallel()
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(outside, "nested", "plugins"), 0o755); err != nil {
			t.Fatal(err)
		}
		linkAncestor := filepath.Join(t.TempDir(), "ancestor-link")
		if err := os.Symlink(outside, linkAncestor); err != nil {
			t.Fatal(err)
		}
		service := New(nil, nil, nil, nil, filepath.Join(linkAncestor, "nested", "plugins"))
		t.Cleanup(service.Close)
		scope := execScope{name: pkg, directory: filepath.Join(outside, "nested", "plugins"), execAllowed: true}
		if _, err := service.startJob(t.Context(), scope, execStartInput{Argv: []string{"/usr/bin/true"}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("symlinked ancestor err = %v, want ErrInvalidArgument", err)
		}
		if _, err := os.Lstat(filepath.Join(outside, "nested", "data", "plugins", pkg)); !os.IsNotExist(err) {
			t.Fatalf("unexpected data dir created in symlink ancestor target: %v", err)
		}
	})

	for _, level := range []string{"data", "data-plugins", "data-plugins-pkg"} {
		t.Run("symlinked-"+level, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			outside := t.TempDir()
			if err := os.MkdirAll(filepath.Join(home, "plugins"), 0o755); err != nil {
				t.Fatal(err)
			}
			switch level {
			case "data":
				if err := os.Symlink(outside, filepath.Join(home, "data")); err != nil {
					t.Fatal(err)
				}
			case "data-plugins":
				if err := os.MkdirAll(filepath.Join(home, "data"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(home, "data", "plugins")); err != nil {
					t.Fatal(err)
				}
			case "data-plugins-pkg":
				if err := os.MkdirAll(filepath.Join(home, "data", "plugins"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(home, "data", "plugins", pkg)); err != nil {
					t.Fatal(err)
				}
			}
			service := New(nil, nil, nil, nil, filepath.Join(home, "plugins"))
			t.Cleanup(service.Close)
			scope := execScope{name: pkg, directory: filepath.Join(home, "plugins"), execAllowed: true}
			if _, err := service.startJob(t.Context(), scope, execStartInput{Argv: []string{"/usr/bin/true"}}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("symlinked %s err = %v, want ErrInvalidArgument", level, err)
			}
			entries, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("unexpected files created in symlink target for %s: %v", level, entries)
			}
		})
	}
}

func TestExecStartAllowBreakawayAndAudit(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-exec-breakaway"
		f := setup(t, h)
		install(t, f, execBundle(pkg))
		dir := t.TempDir()
		script := execjobtest.Script(t, dir, "ok", "printf 'ok:%s' \"$TOKEN\"\n")

		id, start := startExec(t, f, pkg, map[string]any{
			"argv":           []string{script},
			"env":            map[string]string{"TOKEN": "secret-val"},
			"redactEnv":      true,
			"allowBreakaway": true,
		})
		state, _ := execResult[jobResult](t, f, pkg, "wait", map[string]any{"jobID": id, "timeoutSeconds": 5})
		if state.Status != jobExited || state.ExitCode == nil || *state.ExitCode != 0 || state.Stdout != "ok:secret-val" {
			t.Fatalf("job result = %+v", state)
		}
		rows, err := scriptdb.New(h).Receipt(f.ctx, start.ReceiptID, "principal:"+auth.LocalAdmin)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(rows, func(row scriptmodel.Record) bool {
			return row.Name == "exec.start" &&
				row.Status == "succeeded" &&
				strings.Contains(row.Input, `"allowBreakaway":true`) &&
				!strings.Contains(row.Input, "secret-val")
		}) {
			t.Fatalf("exec.start audit missing allowBreakaway:true or leaked env secret: %+v", rows)
		}

		if result, err := execFunction(t, f, pkg, "start", map[string]any{"argv": []string{script}, "allowBreakaway": "true"}); !errors.Is(err, errors.ErrInvalidArgument) || result.WriteAttempted {
			t.Fatalf("non-boolean allowBreakaway = (%+v, %v), want ErrInvalidArgument", result, err)
		}
		if result, err := execFunction(t, f, pkg, "start", map[string]any{"argv": []string{script}, "allowBreakaway": nil}); !errors.Is(err, errors.ErrInvalidArgument) || result.WriteAttempted {
			t.Fatalf("null allowBreakaway = (%+v, %v), want ErrInvalidArgument", result, err)
		}
		if result, err := execFunction(t, f, pkg, "start", map[string]any{"argv": []string{script}, "unknownFlag": true}); !errors.Is(err, errors.ErrInvalidArgument) || result.WriteAttempted {
			t.Fatalf("unknown exec.start member = (%+v, %v), want ErrInvalidArgument", result, err)
		}
	})
}
