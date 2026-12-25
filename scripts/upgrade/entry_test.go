package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/update"
)

// Exercise main's exit status and stderr as well as execute's lock/config/record handling.
// It runs serially because it changes os.Args.
func TestUpgradeCommand(t *testing.T) {
	if os.Getenv("UPGRADE_ENTRY_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"upgrade"}, os.Args[i+1:]...)
			main()
			return
		}
	}
	t.Fatal("missing command arguments")
}

type entryFixture struct {
	mu                    sync.Mutex
	process               *os.Process
	cfg                   config
	configPath, assets    string
	oldBinary, newBinary  string
	running               atomic.Bool
	starts, stops, rounds atomic.Int64
	postHealth            atomic.Int64
	sends                 *atomic.Int64
	onStart, onStop       func() error
	onQuiet               func(int64) error
	busyAPI               string
	busyRound             int64
}

func newEntryFixture(t *testing.T, postFailure string) *entryFixture {
	requireUpgrade(t)
	t.Helper()
	normal, sends := checkFixture(t, "")
	f := &entryFixture{cfg: normal.cfg, sends: sends}
	f.cfg.Mode, f.cfg.Backend = "binary", "sqlite"
	f.cfg.State, f.cfg.Home = t.TempDir(), t.TempDir()
	if err := os.Chmod(f.cfg.State, 0755); err != nil {
		t.Fatal(err)
	}
	f.cfg.SQLitePath = "db/morning.db"
	f.cfg.MinFreeBytes, f.cfg.TimeoutSeconds = 1, 15
	f.configPath = filepath.Join(t.TempDir(), "deployment.json")
	f.assets = releaseFixture(t, "v1.2.3")
	f.cfg.Binary = filepath.Join(t.TempDir(), "morning")
	name := update.AssetName(runtime.GOOS, runtime.GOARCH)
	if err := copyFile(filepath.Join(releaseFixture(t, "v1.2.2"), name), f.cfg.Binary, 0755); err != nil {
		t.Fatal(err)
	}
	f.oldBinary = readEntryFile(t, f.cfg.Binary)
	f.newBinary = readEntryFile(t, filepath.Join(f.assets, name))
	makeSQLite(t, filepath.Join(f.cfg.Home, f.cfg.SQLitePath), `
CREATE TABLE channels(id TEXT);
CREATE TABLE messages(id TEXT, content TEXT); INSERT INTO messages VALUES('fixed', 'retained content');
CREATE TABLE outbox(status TEXT); INSERT INTO outbox VALUES('draft'), ('done');
CREATE TABLE outbox_targets(status TEXT); INSERT INTO outbox_targets VALUES('pending');
CREATE TABLE outbox_candidates(content TEXT); INSERT INTO outbox_candidates VALUES('retained candidate');
CREATE TABLE tool_calls(status TEXT); INSERT INTO tool_calls VALUES('succeeded');`)
	makeSQLite(t, filepath.Join(f.cfg.Home, "db/workflow.db"), `
CREATE TABLE runs(status TEXT); INSERT INTO runs VALUES('succeeded');
CREATE TABLE step_runs(status TEXT); INSERT INTO step_runs VALUES('succeeded');
CREATE TABLE agent_session_entries(status TEXT, execution TEXT);
INSERT INTO agent_session_entries VALUES('succeeded', '{"status":"interrupted"}');`)
	if err := os.Mkdir(filepath.Join(f.cfg.Home, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	writeTest(t, filepath.Join(f.cfg.Home, "files", "opaque.db"), "ordinary attachment, not SQLite")
	f.running.Store(true)
	upstream, err := url.Parse(normal.cfg.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	failureProxy := proxy
	if postFailure != "" {
		failed, failedSends := checkFixture(t, postFailure)
		f.sends = failedSends
		upstream, err = url.Parse(failed.cfg.URL)
		if err != nil {
			t.Fatal(err)
		}
		failureProxy = httputil.NewSingleHostReverseProxy(upstream)
		if postFailure == "morning-cli reconnect/read" {
			cli := filepath.Join(t.TempDir(), "cli")
			writeTest(t, cli, fmt.Sprintf("#!/bin/sh\nif grep -q v1.2.3 %q; then %q \"$@\"; kill -INT \"$PPID\"; else exec %q \"$@\"; fi\n", f.cfg.Binary, failed.cfg.CLI[0], normal.cfg.CLI[0]))
			f.cfg.CLI = []string{cli}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/entry/stop":
			f.stops.Add(1)
			f.running.Store(false)
			if f.onStop != nil {
				if err := f.onStop(); err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
			}
			return
		case "/entry/start":
			f.starts.Add(1)
			if f.onStart != nil {
				if err := f.onStart(); err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
			}
			f.running.Store(true)
			return
		}
		if !f.running.Load() {
			w.WriteHeader(503)
			return
		}
		if r.URL.Path == "/api/v1/runs" {
			n := f.rounds.Add(1)
			if f.onQuiet != nil {
				if err := f.onQuiet(n); err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
			}
		}
		if r.Method == "GET" && (r.URL.Path == "/api/v1/runs" || r.URL.Path == "/api/v1/outbox" || r.URL.Path == "/api/v1/toolcalls") {
			items := "[]"
			if r.URL.Path == f.busyAPI && f.rounds.Load() >= f.busyRound {
				items = `[{"id":"in-flight"}]`
			}
			fmt.Fprintf(w, `{"code":0,"data":{"items":%s}}`, items)
			return
		}
		binary, err := os.ReadFile(f.cfg.Binary)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		upgraded := string(binary) == f.newBinary
		if r.URL.Path == "/docs/openapi.json" && !(upgraded && postFailure == "version/spec") {
			v := "v1.2.2"
			if upgraded {
				v = "v1.2.3"
			}
			fmt.Fprintf(w, `{"info":{"version":%q},"paths":{"/api/v1/login":{},"/api/v1/events":{},"/api/v1/outbox":{},"/api/v1/runs":{},"/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}":{}}}`, v)
			return
		}
		if r.URL.Path == "/health" && upgraded && postFailure == "health" && f.starts.Load() >= 2 {
			if f.postHealth.Add(1) == 1 {
				proxy.ServeHTTP(w, r)
				return
			}
		}
		if upgraded && (postFailure != "health" || f.starts.Load() >= 2) {
			failureProxy.ServeHTTP(w, r)
			if postFailure == "message read" && r.URL.Path == messagePath(f.cfg) {
				w.(http.Flusher).Flush()
				if err := f.process.Signal(os.Interrupt); err != nil {
					t.Errorf("cancel entry at failed message read: %v", err)
				}
			}
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.cfg.URL = server.URL
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.Stop = []string{curl, "--fail", "--silent", server.URL + "/entry/stop"}
	f.cfg.Start = []string{curl, "--fail", "--silent", server.URL + "/entry/start"}
	return f
}

func readEntryFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (f *entryFixture) run(t *testing.T, receipt string) (string, int) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	f.mu.Lock()
	err := writeJSON(f.configPath, f.cfg)
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^TestUpgradeCommand$", "--", "-config", f.configPath}
	if receipt == "" {
		args = append(args, "-tag", "v1.2.3", "-local-artifacts", f.assets, "upgrade")
	} else {
		args = append(args, "-record", receipt, "rollback")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), "UPGRADE_ENTRY_CHILD=1")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	f.mu.Lock()
	err = cmd.Start()
	f.process = cmd.Process
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	out := output.String()
	if err == nil {
		return out, 0
	}
	if e, ok := errors.AsType[*exec.ExitError](err); ok && ctx.Err() == nil {
		return out, e.ExitCode()
	}
	t.Fatalf("entry subprocess did not finish normally: %v\n%s", err, out)
	return "", -1
}

func (f *entryFixture) receipt(t *testing.T) (string, record) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(f.cfg.State, "upgrade-*", "record.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("want one durable record, got %v: %v", paths, err)
	}
	var rec record
	if err := readJSON(paths[0], &rec); err != nil {
		t.Fatal(err)
	}
	return paths[0], rec
}

func (f *entryFixture) assertBoundary(t *testing.T, starts, stops, sends int64, binary string) {
	t.Helper()
	if f.starts.Load() != starts || f.stops.Load() != stops || f.sends.Load() != sends {
		t.Fatalf("wrong lifecycle/send boundary: starts=%d stops=%d sends=%d; want %d/%d/%d", f.starts.Load(), f.stops.Load(), f.sends.Load(), starts, stops, sends)
	}
	if got := readEntryFile(t, f.cfg.Binary); got != binary {
		t.Fatalf("installed binary content changed across forbidden boundary: %q", got)
	}
}

func (f *entryFixture) execSQL(path, query string) error {
	db, err := sql.Open("sqlite", filepath.Join(f.cfg.Home, path))
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(query)
	return err
}

// TestEntryUpgradeAndRollback runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST through newEntryFixture.
func TestEntryUpgradeAndRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	f := newEntryFixture(t, "")
	before, err := hashes(f.cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	if out, code := f.run(t, ""); code != 0 {
		t.Fatalf("normal upgrade failed (%d): %s", code, out)
	}
	f.assertBoundary(t, 2, 2, 1, f.newBinary)
	path, rec := f.receipt(t)
	if rec.Phase != "upgraded" || rec.OldVersion != "v1.2.2" || rec.NewVersion != "v1.2.3" || rec.Before.Counts["db/morning.db:messages"] != 1 || rec.After.Counts["db/morning.db:outbox"] != 2 || !maps.Equal(rec.Before.Counts, rec.After.Counts) {
		t.Fatalf("upgrade record lost state or inventory: %+v", rec)
	}
	for _, dir := range []string{f.cfg.Home, filepath.Join(filepath.Dir(path), "backup"), filepath.Join(filepath.Dir(path), "restore-check")} {
		got, err := hashes(dir)
		if err != nil || !maps.Equal(got, before) {
			t.Fatalf("backup/restore lost fixed file content at %s: %v", dir, err)
		}
	}
	attachment := uploadSQLite(t, f.cfg.Home)
	wantAttachment := readEntryFile(t, filepath.Join(f.cfg.Home, attachment))
	if out, code := f.run(t, path); code != 0 {
		t.Fatalf("compatible rollback with a new SQLite attachment failed (%d): %s", code, out)
	}
	f.assertBoundary(t, 4, 4, 2, f.oldBinary)
	_, rec = f.receipt(t)
	if rec.Phase != "rolled-back" || !maps.Equal(rec.RollbackBefore.Counts, rec.RollbackAfter.Counts) || rec.RollbackAfter.Counts["db/morning.db:messages"] != 1 {
		t.Fatalf("rollback record/inventory incorrect: %+v", rec)
	}
	if got := readEntryFile(t, filepath.Join(f.cfg.Home, attachment)); got != wantAttachment {
		t.Fatal("version rollback restored old data or changed the newly uploaded attachment")
	}
	db, err := sql.Open("sqlite", filepath.Join(f.cfg.Home, f.cfg.SQLitePath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var content string
	if err := db.QueryRowContext(t.Context(), "SELECT content FROM messages WHERE id='fixed'").Scan(&content); err != nil {
		t.Fatal(err)
	}
	if content != "retained content" {
		t.Fatalf("upgrade/rollback changed the fixed message sample: %q", content)
	}
}

// TestEntryPreflightRefusals runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST through newEntryFixture.
func TestEntryPreflightRefusals(t *testing.T) {
	for _, kind := range []string{"lock", "disk", "api-run", "api-outbox", "api-toolcall"} {
		for _, round := range []int64{1, 2} {
			if (kind == "lock" || kind == "disk") && round == 2 {
				continue
			}
			t.Run(fmt.Sprintf("%s/round-%d", kind, round), func(t *testing.T) {
				f := newEntryFixture(t, "")
				want := "in-flight work / queue backlog"
				switch kind {
				case "lock":
					held, err := lock(filepath.Join(f.cfg.State, "upgrade.lock"))
					if err != nil {
						t.Fatal(err)
					}
					defer held.Close()
					want = "exclusive lock"
				case "disk":
					f.cfg.MinFreeBytes = 1 << 63
					want = "insufficient disk space"
				case "api-run":
					f.busyAPI = "/api/v1/runs"
				case "api-outbox":
					f.busyAPI = "/api/v1/outbox"
				case "api-toolcall":
					f.busyAPI = "/api/v1/toolcalls"
				}
				f.busyRound = round
				before, err := hashes(f.cfg.Home)
				if err != nil {
					t.Fatal(err)
				}
				out, code := f.run(t, "")
				if code != 1 || !strings.Contains(out, want) {
					t.Fatalf("%s refusal not returned by command: exit=%d\n%s", kind, code, out)
				}
				f.assertBoundary(t, 0, 0, 0, f.oldBinary)
				after, err := hashes(f.cfg.Home)
				if err != nil || !maps.Equal(before, after) {
					t.Fatalf("preflight refusal changed data files: %v", err)
				}
				if round == 2 {
					_, rec := f.receipt(t)
					if rec.Phase != "prepared" {
						t.Fatalf("late preflight crossed prepared phase: %s", rec.Phase)
					}
				} else if paths, err := filepath.Glob(filepath.Join(f.cfg.State, "upgrade-*", "record.json")); err != nil || len(paths) != 0 {
					t.Fatalf("early preflight wrote a success record: %v %v", paths, err)
				}
			})
		}
	}
}

// TestEntryLiveWorkRefusals runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST through newEntryFixture.
func TestEntryLiveWorkRefusals(t *testing.T) {
	for _, tc := range []struct{ name, db, sql string }{
		{"chat-running", "workflow", `UPDATE agent_session_entries SET status='running'`},
		{"chat-pending", "workflow", `UPDATE agent_session_entries SET status='pending'`},
		{"chat-execution", "workflow", `UPDATE agent_session_entries SET execution='{"status":"running"}'`},
		{"run", "workflow", `UPDATE runs SET status='running'`},
		{"step-running", "workflow", `UPDATE step_runs SET status='running'`},
		{"step-pending", "workflow", `UPDATE step_runs SET status='pending'`},
		{"tool-call", "morning", `UPDATE tool_calls SET status='running'`},
		{"outbox-running", "morning", `UPDATE outbox SET status='running'`},
		{"outbox-pending", "morning", `UPDATE outbox SET status='pending'`},
		{"outbox-scheduled", "morning", `UPDATE outbox SET status='scheduled'`},
		{"target-running", "morning", `UPDATE outbox_targets SET status='running'`},
	} {
		for _, round := range []int64{1, 2} {
			t.Run(fmt.Sprintf("%s/round-%d", tc.name, round), func(t *testing.T) {
				f := newEntryFixture(t, "")
				f.onQuiet = func(n int64) error {
					if n == round {
						return f.execSQL("db/"+tc.db+".db", tc.sql)
					}
					return nil
				}
				out, code := f.run(t, "")
				if code != 1 || !strings.Contains(out, "in-flight work / queue backlog: db/"+tc.db+".db:") {
					t.Fatalf("live work refusal not returned: exit=%d\n%s", code, out)
				}
				f.assertBoundary(t, 0, 0, 0, f.oldBinary)
				if round == 2 {
					_, rec := f.receipt(t)
					if rec.Phase != "prepared" {
						t.Fatalf("live recheck crossed prepared phase: %s", rec.Phase)
					}
				}
			})
		}
	}
}

// TestEntryRestoreMismatch runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST through newEntryFixture.
func TestEntryRestoreMismatch(t *testing.T) {
	f := newEntryFixture(t, "")
	f.onStop = func() error {
		paths, err := filepath.Glob(filepath.Join(f.cfg.State, "upgrade-*"))
		if err != nil || len(paths) != 1 {
			return fmt.Errorf("unexpected operation paths: %v: %w", paths, err)
		}
		dir := filepath.Join(paths[0], "restore-check")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "unexpected-file"), []byte("restore mismatch"), 0600)
	}
	out, code := f.run(t, "")
	if code != 1 || !strings.Contains(out, "backup restore file checksums differ") {
		t.Fatalf("restore mismatch accepted: exit=%d\n%s", code, out)
	}
	f.assertBoundary(t, 1, 1, 0, f.oldBinary)
	if !f.running.Load() {
		t.Fatal("restore refusal did not restart the old service")
	}
	path, rec := f.receipt(t)
	if rec.Phase != "prepared" {
		t.Fatalf("unverified backup was marked installable: %s", rec.Phase)
	}
	if got := readEntryFile(t, filepath.Join(filepath.Dir(path), "backup", "files", "opaque.db")); got != "ordinary attachment, not SQLite" {
		t.Fatalf("failed restore changed backup content: %q", got)
	}
}

func assertRollbackHint(t *testing.T, f *entryFixture, out, receipt string) {
	t.Helper()
	want := fmt.Sprintf("go run ./scripts/upgrade -config %q -record %q rollback", f.configPath, receipt)
	if !strings.Contains(out, want) || !strings.Contains(out, "No data has been restored") {
		t.Fatalf("post-replacement failure lost the executable rollback command %q:\n%s", want, out)
	}
}

// TestEntryInventoryFailure runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST through newEntryFixture.
func TestEntryInventoryFailure(t *testing.T) {
	f := newEntryFixture(t, "")
	f.onStart = func() error { return f.execSQL(f.cfg.SQLitePath, "DELETE FROM messages") }
	out, code := f.run(t, "")
	if code != 1 || !strings.Contains(out, "persisted inventory changed: db/morning.db:messages before=1 after=0") {
		t.Fatalf("lost inventory was accepted: exit=%d\n%s", code, out)
	}
	f.assertBoundary(t, 1, 2, 0, f.newBinary)
	path, rec := f.receipt(t)
	if rec.Phase != "schema-captured" || rec.Before.Counts["db/morning.db:messages"] != 1 || rec.After.Counts["db/morning.db:messages"] != 0 {
		t.Fatalf("inventory failure record incorrect: %+v", rec)
	}
	assertRollbackHint(t, f, out, path)
}

// TestEntryPostCheckFailures runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST through newEntryFixture.
func TestEntryPostCheckFailures(t *testing.T) {
	for _, fail := range []string{"health", "version/spec", "login", "message read", "WebSocket reconnect", "morning-cli reconnect/read", "persistent queue", "source"} {
		t.Run(fail, func(t *testing.T) {
			f := newEntryFixture(t, fail)
			out, code := f.run(t, "")
			stage := fail
			if fail == "source" {
				stage = "persistent queue"
			}
			if code != 1 || !strings.Contains(out, "post check "+stage+":") {
				t.Fatalf("failed post-check accepted or failed at wrong stage: exit=%d\n%s", code, out)
			}
			sends := int64(0)
			if fail == "persistent queue" {
				sends = 1
			}
			f.assertBoundary(t, 2, 2, sends, f.newBinary)
			path, rec := f.receipt(t)
			if rec.Phase != "schema-captured" || rec.After.Counts["db/morning.db:messages"] != 1 {
				t.Fatalf("failed post-check marked success or lost inventory: %+v", rec)
			}
			assertRollbackHint(t, f, out, path)
		})
	}
}

// TestEntryRollbackSchemaRefusals runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST through newEntryFixture.
func TestEntryRollbackSchemaRefusals(t *testing.T) {
	for _, drift := range []string{"history", "current"} {
		t.Run(drift, func(t *testing.T) {
			f := newEntryFixture(t, "")
			if drift == "history" {
				f.onStart = func() error {
					return f.execSQL(f.cfg.SQLitePath, "CREATE TABLE IF NOT EXISTS upgraded_schema(id TEXT)")
				}
			}
			if out, code := f.run(t, ""); code != 0 {
				t.Fatalf("upgrade setup failed (%d): %s", code, out)
			}
			path, before := f.receipt(t)
			f.onStart = nil
			query := "CREATE TABLE upgraded_schema(id TEXT)"
			if drift == "history" {
				query = "DROP TABLE upgraded_schema"
			}
			if err := f.execSQL(f.cfg.SQLitePath, query); err != nil {
				t.Fatal(err)
			}
			out, code := f.run(t, path)
			if code != 1 || !strings.Contains(out, "rollback refused: schema changed (db/morning.db:table:upgraded_schema)") {
				t.Fatalf("incompatible %s schema accepted: exit=%d\n%s", drift, code, out)
			}
			starts, stops := int64(2), int64(2)
			if drift == "current" {
				starts, stops = 3, 3
			}
			f.assertBoundary(t, starts, stops, 1, f.newBinary)
			_, after := f.receipt(t)
			if after.Phase != "upgraded" || !maps.Equal(before.Before.Schema, after.Before.Schema) || !maps.Equal(before.After.Schema, after.After.Schema) || len(after.RollbackAfter.Schema) != 0 {
				t.Fatalf("refused rollback rewrote operation history: %+v", after)
			}
		})
	}
}

// TestEntrySharedBinaryTargetCLIAgentRefusalBeforeStop runs serially because newEntryFixture sets env vars.
func TestEntrySharedBinaryTargetCLIAgentRefusalBeforeStop(t *testing.T) {
	for _, tc := range []struct {
		name     string
		relative bool
	}{
		{name: "absolute"},
		{name: "relative", relative: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEntryFixture(t, "")
			oldScript := "#!/bin/sh\nif [ \"$1\" = version ]; then\n  echo 'morning version v1.2.2 deadbeef'\n  exit 0\nfi\nif [ \"$1\" = agent-session ] && [ \"$2\" = status ] && [ \"$3\" = --help ]; then\n  printf 'Usage:\\n  morning agent-session status [flags]\\n\\nAvailable flags:\\n  --json\\n'\n  exit 0\nfi\nif [ \"$1\" = agent-session ] && [ \"$2\" = status ] && [ \"$3\" = --json ]; then\n  echo '{\"code\":0,\"data\":{\"channel\":{\"state\":\"online\"},\"platform\":{\"state\":\"verified\"}}}'\n  exit 0\nfi\nif [ \"$1\" = channel ]; then\n  echo '{\"code\":0,\"data\":{\"id\":\"m\",\"content\":\"fixed content\"}}'\n  exit 0\nfi\nexit 2\n"
			writeTest(t, f.cfg.Binary, oldScript)
			f.oldBinary = oldScript
			if tc.relative {
				t.Chdir(filepath.Dir(f.cfg.Binary))
				f.cfg.CLI = []string{"./" + filepath.Base(f.cfg.Binary)}
			} else {
				f.cfg.CLI = []string{f.cfg.Binary}
			}
			f.cfg.CLIAgent = ""

			assetName := update.AssetName(runtime.GOOS, runtime.GOARCH)
			newScript := "#!/bin/sh\nif [ \"$1\" = version ]; then\n  echo 'morning version v1.2.3 deadbeef'\n  exit 0\nfi\nif [ \"$1\" = agent-session ] && [ \"$2\" = status ] && [ \"$3\" = --help ]; then\n  printf 'Usage:\\n  morning agent-session status [flags]\\n\\nAvailable flags:\\n  --agent string\\n  --json\\n'\n  exit 0\nfi\nexit 2\n"
			writeTest(t, filepath.Join(f.assets, assetName), newScript)
			sum := sha256.Sum256([]byte(newScript))
			if err := os.WriteFile(filepath.Join(f.assets, "SHA256SUMS"), []byte(hex.EncodeToString(sum[:])+"  "+assetName+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			out, code := f.run(t, "")
			if code != 1 || !strings.Contains(out, "cliAgent") {
				t.Fatalf("expected actionable cliAgent preflight failure before stop/install, exit=%d\n%s", code, out)
			}
			f.assertBoundary(t, 0, 0, 0, f.oldBinary)
		})
	}
}
