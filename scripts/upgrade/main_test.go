package main

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/update"
)

func requireIntegration(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
}

func writeTest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
}

func releaseFixture(t *testing.T, tag string) string {
	t.Helper()
	return releaseFixtureFor(t, tag, runtime.GOOS, runtime.GOARCH)
}

func releaseFixtureFor(t *testing.T, tag, goos, goarch string) string {
	t.Helper()
	dir := t.TempDir()
	name := update.AssetName(goos, goarch)
	body := "#!/bin/sh\necho 'morning version " + tag + " go1.27 test/test'\n"
	writeTest(t, filepath.Join(dir, name), body)
	writeTest(t, filepath.Join(dir, "SHA256SUMS"), fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), name))
	return dir
}

func TestRemoteBinaryPlatformGate(t *testing.T) {
	t.Parallel()
	if err := checkRemoteBinaryPlatform("windows", "amd64"); err != nil {
		t.Fatalf("windows/amd64 rejected: %v", err)
	}
	for _, tc := range []struct {
		goos, goarch, want, forbid string
	}{
		{"darwin", "arm64", "morning_darwin_arm64.dmg", "Intel"},
		{"darwin", "amd64", "build from source on Intel Macs", "morning_darwin_arm64.dmg"},
		{"linux", "amd64", "mode=compose", "morning_darwin_arm64.dmg"},
		{"linux", "arm64", "mode=compose", "morning_darwin_arm64.dmg"},
		{"windows", "arm64", "windows/amd64", "morning_darwin_arm64.dmg"},
	} {
		err := checkRemoteBinaryPlatform(tc.goos, tc.goarch)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.forbid) {
			t.Fatalf("checkRemoteBinaryPlatform(%s, %s) = %v, want %q and not %q", tc.goos, tc.goarch, err, tc.want, tc.forbid)
		}
	}
}

// TestReleaseBinary runs serially because it sets PATH.
func TestReleaseBinary(t *testing.T) {
	requireUpgrade(t)
	requireIntegration(t)
	winAssets := releaseFixtureFor(t, "v1.2.3", "windows", "amd64")
	hostAssets := releaseFixture(t, "v1.2.3")
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "downloads")
	writeTest(t, filepath.Join(bin, "curl"), `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$DOWNLOAD_LOG"
while [ "$1" != '--output' ]; do shift; done
dest="$2"; url="$3"
cp "$RELEASE_FIXTURE/${url##*/}" "$dest"
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOWNLOAD_LOG", log)
	t.Setenv("RELEASE_FIXTURE", winAssets)

	winOp := operation{cfg: config{Mode: "binary", State: t.TempDir()}, target: "v1.2.3", dir: t.TempDir(), goos: "windows", goarch: "amd64", rec: record{OldVersion: "v1.2.2"}}
	if err := winOp.prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	requests, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"https://github.com/vibeidle/morning/releases/download/v1.2.3/morning_windows_amd64.exe", "https://github.com/vibeidle/morning/releases/download/v1.2.3/SHA256SUMS"} {
		if !strings.Contains(string(requests), part) {
			t.Fatalf("wrong release download: %s", requests)
		}
	}
	for _, tag := range []string{"latest", "main", "", "v1.2.2"} {
		winOp.target = tag
		if err := winOp.prepare(t.Context()); err == nil {
			t.Fatalf("target %q accepted", tag)
		}
		after, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(requests) {
			t.Fatalf("invalid target %q reached the download boundary", tag)
		}
	}

	hostOp := operation{cfg: config{Mode: "binary", State: t.TempDir()}, target: "v1.2.3", dir: t.TempDir(), rec: record{OldVersion: "v1.2.2"}}
	if err := hostOp.prepare(t.Context()); err == nil || !strings.Contains(err.Error(), "-local-artifacts") {
		t.Fatalf("remote binary prepare on %s/%s = %v, want clear platform guidance", runtime.GOOS, runtime.GOARCH, err)
	}
	afterHost, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterHost) != string(requests) {
		t.Fatalf("unsupported remote binary platform invoked curl")
	}

	hostOp.target = "v1.2.3"
	hostOp.localArtifacts = hostAssets
	hostOp.dir = t.TempDir()
	if err := hostOp.prepare(t.Context()); err != nil {
		t.Fatalf("local-artifacts prepare failed: %v", err)
	}
	hostOp.target = "v9.9.9"
	hostOp.localArtifacts = hostAssets
	hostOp.dir = t.TempDir()
	if err := hostOp.prepare(t.Context()); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("wrong artifact version passed: %v", err)
	}
}

// TestReleaseImage runs serially because it sets PATH.
func TestReleaseImage(t *testing.T) {
	requireUpgrade(t)
	requireIntegration(t)
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "commands")
	writeTest(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$DOCKER_LOG"
case "$1" in
pull) test "${PULL_FAIL:-}" != 1;;
image) echo sha256:fixed;;
run) echo "morning version ${IMAGE_VERSION:-v1.2.3} go1.27 linux/arm64";;
*) exit 90;;
esac
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_LOG", log)
	o := operation{cfg: config{Mode: "compose"}, target: "v1.2.3", rec: record{OldVersion: "v1.2.2"}}
	if err := o.prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "pull ghcr.io/vibeidle/morning:v1.2.3") || o.rec.NewImage != "sha256:fixed" {
		t.Fatalf("wrong image/tag: %s %+v", b, o.rec)
	}
	t.Setenv("PULL_FAIL", "1")
	if err := o.prepare(t.Context()); err == nil {
		t.Fatal("registry failure accepted")
	}
	t.Setenv("PULL_FAIL", "")
	t.Setenv("IMAGE_VERSION", "v9.0.0")
	if err := o.prepare(t.Context()); err == nil {
		t.Fatal("wrong image version accepted")
	}
}

func TestChecksum(t *testing.T) {
	t.Parallel()
	name := update.AssetName(runtime.GOOS, runtime.GOARCH)
	for _, kind := range []string{"valid", "bad", "missing", "duplicate"} {
		t.Run(kind, func(t *testing.T) {
			dir := releaseFixture(t, "v1.2.3")
			sums := filepath.Join(dir, "SHA256SUMS")
			b, err := os.ReadFile(sums)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "bad":
				writeTest(t, filepath.Join(dir, name), "other")
			case "missing":
				writeTest(t, sums, "")
			case "duplicate":
				writeTest(t, sums, string(b)+string(b))
			}
			if err := checksum(filepath.Join(dir, name), sums, name); (err == nil) != (kind == "valid") {
				t.Fatalf("checksum decision %s: %v", kind, err)
			}
		})
	}
}

// TestExclusiveLock runs serially because a child process can inherit the file lock between fork and exec and prevent immediate relocking after Close.
func TestExclusiveLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, err := lock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := lock(path); err == nil {
		second.Close()
		t.Fatal("concurrent upgrade accepted")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := lock(path)
	if err != nil {
		t.Fatal(err)
	}
	third.Close()
}

func TestDisk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := freeSpace(dir, 1); err != nil {
		t.Fatal(err)
	}
	if err := freeSpace(dir, ^uint64(0)); err == nil {
		t.Fatal("insufficient disk accepted")
	}
}

func TestRestoreAndInventory(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	home := fixtureDB(t, "CREATE TABLE channels(id TEXT); CREATE TABLE messages(id TEXT); INSERT INTO messages VALUES('fixed'); CREATE TABLE outbox(status TEXT); INSERT INTO outbox VALUES('done');")
	writeTest(t, filepath.Join(home, "attachment"), "synthetic bytes")
	makeSQLite(t, filepath.Join(home, "db", "workflow.db"), "CREATE TABLE runs(status TEXT)")
	o := operation{cfg: config{Backend: "sqlite", SQLitePath: "morning.db"}, dir: t.TempDir()}
	if err := o.backupVerify(t.Context(), home); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(o.dir, "restore-check", "attachment"))
	if err != nil || string(b) != "synthetic bytes" {
		t.Fatalf("restore omitted files: %s %v", b, err)
	}
	s, err := sqliteSnapshot(t.Context(), home, "morning.db")
	if err != nil {
		t.Fatal(err)
	}
	restored, err := sql.Open("sqlite", filepath.Join(o.dir, "restore-check", "morning.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var id, status string
	if err := restored.QueryRowContext(t.Context(), "SELECT id FROM messages").Scan(&id); err != nil || id != "fixed" {
		t.Fatalf("restored message = %q, want fixed: %v", id, err)
	}
	if err := restored.QueryRowContext(t.Context(), "SELECT status FROM outbox").Scan(&status); err != nil || status != "done" {
		t.Fatalf("restored outbox = %q, want done: %v", status, err)
	}
	after, err := sqliteSnapshot(t.Context(), filepath.Join(o.dir, "restore-check"), "morning.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := preservedCounts(s, after); err != nil {
		t.Fatal(err)
	}
	after.Counts["morning.db:messages"] = 0
	if err := preservedCounts(s, after); err == nil {
		t.Fatal("message loss accepted")
	}
	if err := os.Symlink("attachment", filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(home, filepath.Join(t.TempDir(), "copy")); err == nil {
		t.Fatal("external/symlink data silently omitted from backup")
	}
}

func TestCopyFailureAllowsRetry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dest := filepath.Join(dir, "binary.upgrade-new")
	if err := copyFile(t.TempDir(), dest, 0755); err == nil {
		t.Fatal("directory read unexpectedly succeeded")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("failed copy left partial replacement: %v", err)
	}
	src := filepath.Join(dir, "source")
	writeTest(t, src, "complete binary")
	if err := copyFile(src, dest, 0755); err != nil {
		t.Fatalf("failed copy blocked next replacement: %v", err)
	}
	if b, err := os.ReadFile(dest); err != nil || string(b) != "complete binary" {
		t.Fatalf("retry content: %s %v", b, err)
	}
}

func TestRollbackHint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	o := operation{configPath: filepath.Join(dir, "deployment.json"), dir: filepath.Join(dir, "upgrade-1")}
	err := o.hint(fmt.Errorf("post check WebSocket reconnect failed"))
	for _, part := range []string{"WebSocket", fmt.Sprintf("-config %q", o.configPath), fmt.Sprintf("-record %q rollback", filepath.Join(o.dir, "record.json")), "No data has been restored"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("missing failure recovery detail: %v", err)
		}
	}
}

func TestConfiguration(t *testing.T) {
	t.Parallel()
	base := config{Mode: "binary", State: t.TempDir(), Home: t.TempDir(), Binary: filepath.Join(t.TempDir(), "morning"), Start: []string{"true"}, Stop: []string{"true"}, Backend: "sqlite", URL: "http://127.0.0.1:8080", AdminKeyEnv: "ADMIN_KEY", CLI: []string{"morning-cli"}, CLIChannelID: "cli", CLISessionID: "s", CLIMessageID: "m", MessageContent: "synthetic", TestChannelID: "mock", TestSessionID: "room"}
	for _, tc := range []struct {
		name   string
		mutate func(*config)
		valid  bool
	}{
		{"binary", func(*config) {}, true},
		{"compose", func(c *config) {
			c.Mode = "compose"
			c.Project = "test-instance"
			c.ComposeFiles = []string{filepath.Join(t.TempDir(), "compose.yaml")}
		}, true},
		{"relative-state", func(c *config) { c.State = "relative" }, false},
		{"root-home", func(c *config) { c.Home = "/" }, false},
		{"recursive-backup", func(c *config) { c.State = c.Home + "/backup" }, false},
		{"external-sqlite", func(c *config) { c.SQLitePath = "../outside.db" }, false},
		{"unknown-backend", func(c *config) { c.Backend = "other" }, false},
		{"no-stop", func(c *config) { c.Stop = nil }, false},
		{"no-start", func(c *config) { c.Start = nil }, false},
		{"no-known-message", func(c *config) { c.CLIMessageID = "" }, false},
		{"no-test-source", func(c *config) { c.TestChannelID = "" }, false},
		{"negative-timeout", func(c *config) { c.TimeoutSeconds = -1 }, false},
		{"no-pg-restore", func(c *config) { c.Backend = "postgres" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			tc.mutate(&c)
			if err := c.validate(); (err == nil) != tc.valid {
				t.Fatalf("config %s accepted=%v, want %v: %v", tc.name, err == nil, tc.valid, err)
			}
		})
	}
}

// requireUpgrade skips POSIX shell script fixture tests on Windows; TestWindowsUpgradePrimitives covers native Windows primitives.
func requireUpgrade(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture requires /bin/sh; TestWindowsUpgradePrimitives covers native Windows lock, disk, and binary replacement")
	}
}
