//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStepSummary(test *testing.T) {
	if testing.Short() {
		test.Skip("integration test: database or subprocess")
	}
	cmd := exec.CommandContext(test.Context(), "bash", "testdata/step-summary.sh")
	cmd.Env = isolatedGitEnv()
	output, err := cmd.CombinedOutput()
	if err != nil {
		test.Fatalf("step summary: %v\n%s", err, output)
	}
}

func TestPrParallelLanesAndOrdering(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	scriptsDir := filepath.Join(repo, "scripts")
	fakeBin := filepath.Join(work, "bin")
	eventsLog := filepath.Join(work, "events.log")
	skipsArgsLog := filepath.Join(work, "skips-args.log")
	dockerArgsLog := filepath.Join(work, "docker-args.log")
	for _, dir := range []string{scriptsDir, fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	checkStub := "#!/usr/bin/env bash\nset -eu\nprintf 'static:%s\\n' \"$*\" >> \"" + eventsLog + "\"\n[ ! -e \"" + filepath.Join(work, "fail-static") + "\" ]\n"
	if err := os.WriteFile(filepath.Join(scriptsDir, "check.sh"), []byte(checkStub), 0o755); err != nil {
		t.Fatal(err)
	}

	webStub := `#!/usr/bin/env bash
set -eu
printf 'web:%s\n' "$*" >> "` + eventsLog + `"
if [ "${1:-}" = "--test-only" ] && [ -e "` + filepath.Join(work, "fail-web-test") + `" ]; then exit 1; fi
if [ "${1:-}" = "--build-only" ] && [ -e "` + filepath.Join(work, "fail-web-build") + `" ]; then exit 1; fi
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "web-check.sh"), []byte(webStub), 0o755); err != nil {
		t.Fatal(err)
	}

	testenvStub := `#!/usr/bin/env bash
case "${1:-}" in
  env)
    if [ "${2:-}" = "--container" ]; then
      echo "export MORNING_TEST_POSTGRES_DSN='postgres://postgres:pw@pg:5432/morning_test?sslmode=disable'"
    else
      echo "export MORNING_TEST_POSTGRES_DSN='postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable'"
    fi
    ;;
  network)
    echo "morning-fixture_default"
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "testenv.sh"), []byte(testenvStub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "testenv.Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeGo := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  build) cp "$0" "$3" ;;
  env)
    case "${2:-}" in
      GOCACHE) echo "/host/GOCACHE" ;;
      GOMODCACHE) echo "/host/GOMODCACHE" ;;
      *) echo "/tmp" ;;
    esac
    ;;
  plan) printf 'pkg\tfixture/pkg\0web\t1\0' ;;
  integration) echo "fixture/pkg" ;;
  test)
    if [[ " $* " == *' -short '* ]]; then
      printf 'go-unit\n' >> "` + eventsLog + `"
      echo "unit"
      if [ -e "` + filepath.Join(work, "fail-go-unit") + `" ]; then exit 1; fi
    else
      printf 'go-sqlite\n' >> "` + eventsLog + `"
      echo "integration-sqlite"
      if [ -e "` + filepath.Join(work, "fail-go-sqlite") + `" ]; then exit 1; fi
    fi
    ;;
  skips)
    label="$(cat "${!#}")"
    printf '%s:%s\n' "$label" "$*" >> "` + skipsArgsLog + `"
    if [ "$label" = "unit" ] && [ -e "` + filepath.Join(work, "fail-hard-budget") + `" ]; then
      printf 'fail: 0\nover-budget total: 1\nhard-over-budget: 26.500s fixture/pkg TestSlow (pass)\nhard-over-budget total: 1\n'
      exit 1
    fi
    printf 'fail: 0\nover-budget total: 0\nhard-over-budget total: 0\n'
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeDocker := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  compose|image) exit 0 ;;
  run)
    printf '%s\n' "$*" >> "` + dockerArgsLog + `"
    printf 'go-postgres\n' >> "` + eventsLog + `"
    echo "integration-postgres"
    if [ -e "` + filepath.Join(work, "fail-postgres") + `" ]; then exit 7; fi
    ;;
  *) exit 0 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", "scripts")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

	runPr := func() (int, string) {
		_ = os.Remove(eventsLog)
		_ = os.Remove(skipsArgsLog)
		_ = os.Remove(dockerArgsLog)
		cmd := exec.CommandContext(t.Context(), "bash", "scripts/test.sh", "pr", "HEAD")
		cmd.Dir = repo
		cmd.Env = isolatedGitEnv(
			"PATH="+fakeBin+":"+os.Getenv("PATH"),
			"TMPDIR="+work,
			"CI=",
			"MORNING_TEST_POSTGRES_DSN=postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable",
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("run test.sh pr: %v", err)
		return -1, ""
	}

	code, out := runPr()
	if code != 0 {
		t.Fatalf("pr green run exit=%d, want 0\n%s", code, out)
	}

	eventsRaw, err := os.ReadFile(eventsLog)
	if err != nil {
		t.Fatalf("read events log: %v", err)
	}
	events := strings.Split(strings.TrimSpace(string(eventsRaw)), "\n")
	if len(events) != 6 {
		t.Fatalf("expected 6 lane/phase events, got %d: %v", len(events), events)
	}
	if events[len(events)-1] != "web:--build-only" {
		t.Fatalf("web:--build-only must run last after Phase A, got events: %v", events)
	}
	if !strings.Contains(string(eventsRaw), "web:--test-only\n") {
		t.Fatalf("missing web:--test-only in events: %s", string(eventsRaw))
	}

	dockerArgsRaw, err := os.ReadFile(dockerArgsLog)
	if err != nil {
		t.Fatalf("read docker args log: %v", err)
	}
	dockerArgs := string(dockerArgsRaw)
	if !strings.Contains(dockerArgs, "-v morning-gocache:/gocache") {
		t.Fatalf("docker run missing named gocache volume mount:\n%s", dockerArgs)
	}
	if strings.Contains(dockerArgs, "/host/GOCACHE") {
		t.Fatalf("docker run must not bind-mount host GOCACHE:\n%s", dockerArgs)
	}
	if !strings.Contains(dockerArgs, "-v /host/GOMODCACHE:/gomodcache") {
		t.Fatalf("docker run missing host GOMODCACHE mount:\n%s", dockerArgs)
	}

	skipsArgsRaw, err := os.ReadFile(skipsArgsLog)
	if err != nil {
		t.Fatalf("read skips args log: %v", err)
	}
	skipsArgs := string(skipsArgsRaw)
	for _, want := range []string{
		"unit:skips -budget 1 -enforce-budget=false -hard-budget 25 ",
		"integration-sqlite:skips -budget 5 -enforce-budget=false -hard-budget 30 ",
		"integration-postgres:skips -require-postgres -budget 5 -enforce-budget=false -hard-budget 30 ",
	} {
		if !strings.Contains(skipsArgs, want) {
			t.Fatalf("skips args missing %q:\n%s", want, skipsArgs)
		}
	}

	summaryIdx := strings.Index(out, "Step summary (skip means uncovered, not passed):\n")
	if summaryIdx < 0 {
		t.Fatalf("missing Step summary:\n%s", out)
	}
	summary := out[summaryIdx:]
	wantOrder := []string{
		"static: exit=0",
		"unit: exit=0",
		"integration-sqlite: exit=0",
		"integration-postgres: exit=0",
		"web-test: exit=0",
		"web-build: exit=0",
	}
	lastPos := -1
	for _, token := range wantOrder {
		pos := strings.Index(summary, token)
		if pos <= lastPos {
			t.Fatalf("expected %q after index %d in deterministic summary:\n%s", token, lastPos, summary)
		}
		lastPos = pos
	}

	failureCases := []struct {
		name       string
		trigger    string
		wantStep   string
		wantLog    string
		wantDetail string
	}{
		{
			name:     "static",
			trigger:  "fail-static",
			wantStep: "static: exit=1",
			wantLog:  "lane-static-1-static.log",
		},
		{
			name:       "go-hard-budget",
			trigger:    "fail-hard-budget",
			wantStep:   "unit: exit=1",
			wantLog:    "lane-go-1-unit.jsonl",
			wantDetail: "  hard-over-budget: 26.500s fixture/pkg TestSlow (pass)\n",
		},
		{
			name:     "go-unit",
			trigger:  "fail-go-unit",
			wantStep: "unit: exit=1",
			wantLog:  "lane-go-1-unit.jsonl",
		},
		{
			name:     "go-sqlite",
			trigger:  "fail-go-sqlite",
			wantStep: "integration-sqlite: exit=1",
			wantLog:  "lane-go-2-integration-sqlite.jsonl",
		},
		{
			name:     "integration-postgres",
			trigger:  "fail-postgres",
			wantStep: "integration-postgres: exit=7",
			wantLog:  "lane-postgres-1-integration-postgres.jsonl",
		},
		{
			name:     "web-test",
			trigger:  "fail-web-test",
			wantStep: "web-test: exit=1",
			wantLog:  "lane-web-test-1-web-test.log",
		},
		{
			name:     "web-build",
			trigger:  "fail-web-build",
			wantStep: "web-build: exit=1",
			wantLog:  "-web-build.log",
		},
	}

	for _, tc := range failureCases {
		triggerPath := filepath.Join(work, tc.trigger)
		if err := os.WriteFile(triggerPath, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out = runPr()
		_ = os.Remove(triggerPath)
		if code != 1 {
			t.Fatalf("%s failure exit=%d, want 1\n%s", tc.name, code, out)
		}
		summaryPos := strings.Index(out, "Step summary (skip means uncovered, not passed):\n")
		if summaryPos < 0 {
			t.Fatalf("%s missing Step summary:\n%s", tc.name, out)
		}
		failSummary := out[summaryPos:]
		if !strings.Contains(failSummary, tc.wantStep) {
			t.Fatalf("%s Step summary missing %q:\n%s", tc.name, tc.wantStep, failSummary)
		}
		if !strings.Contains(failSummary, "  log: ") || !strings.Contains(failSummary, tc.wantLog) {
			t.Fatalf("%s Step summary missing log path containing %q:\n%s", tc.name, tc.wantLog, failSummary)
		}
		if tc.wantDetail != "" && !strings.Contains(failSummary, tc.wantDetail) {
			t.Fatalf("%s Step summary missing detail %q:\n%s", tc.name, tc.wantDetail, failSummary)
		}
		if !strings.Contains(out, "Raw failure logs:") {
			t.Fatalf("%s missing Raw failure logs:\n%s", tc.name, out)
		}
	}
}

func TestQuickInnerLoopAndWebCheckFlags(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	webCheck := exec.CommandContext(t.Context(), "bash", filepath.Join(repoRoot, "scripts/web-check.sh"), "--bogus")
	out, err := webCheck.CombinedOutput()
	if err == nil {
		t.Fatalf("web-check.sh --bogus succeeded, want exit 2:\n%s", out)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("web-check.sh --bogus err=%v, want exit 2:\n%s", err, out)
	}

	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	scriptsDir := filepath.Join(repo, "scripts")
	pkgDir := filepath.Join(repo, "pkg", "demo")
	fakeBin := filepath.Join(work, "bin")
	goLog := filepath.Join(work, "go-args.log")
	for _, dir := range []string{scriptsDir, pkgDir, fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "demo.go"), []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

	fakeGo := `#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "` + goLog + `"
case "${1:-}" in
  build) cp "$0" "$3" ;;
  test) echo "quick-go" ;;
  skips) printf 'fail: 0\nover-budget total: 0\nhard-over-budget total: 0\n' ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	runQuick := func(args ...string) (int, string) {
		_ = os.Remove(goLog)
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{"scripts/test.sh", "quick"}, args...)...)
		cmd.Dir = repo
		cmd.Env = isolatedGitEnv("PATH="+fakeBin+":"+os.Getenv("PATH"), "TMPDIR="+work, "CI=")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("run test.sh quick: %v", err)
		return -1, ""
	}

	code, res := runQuick("HEAD")
	if code != 0 || !strings.Contains(res, "no directly touched Go or Web files") {
		t.Fatalf("clean quick exit=%d, want 0 with no-op message:\n%s", code, res)
	}

	if err := os.WriteFile(filepath.Join(pkgDir, "demo.go"), []byte("package demo\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, res = runQuick()
	if code != 0 {
		t.Fatalf("dirty quick exit=%d, want 0:\n%s", code, res)
	}
	argsBytes, err := os.ReadFile(goLog)
	if err != nil {
		t.Fatalf("read go log: %v", err)
	}
	argsText := string(argsBytes)
	if strings.Contains(argsText, "-race") {
		t.Fatalf("quick must not run with -race:\n%s", argsText)
	}
	if !strings.Contains(argsText, "test -short -count=1") || !strings.Contains(argsText, "./pkg/demo") {
		t.Fatalf("quick did not run direct Go package:\n%s", argsText)
	}
	if !strings.Contains(argsText, "skips -budget 1 -enforce-budget=false -hard-budget 3") {
		t.Fatalf("quick did not enforce local -hard-budget 3:\n%s", argsText)
	}
}

func TestPrInterruptKillsDescendantsBeforeLockRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	scriptsDir := filepath.Join(repo, "scripts")
	fakeBin := filepath.Join(work, "bin")
	stateDir := filepath.Join(work, "state")
	tmpDir := filepath.Join(work, "tmp")
	for _, dir := range []string{scriptsDir, fakeBin, stateDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	childPidFile := filepath.Join(stateDir, "static.pid")
	enteredFile := filepath.Join(stateDir, "static.entered")
	releaseFile := filepath.Join(stateDir, "static.release")
	completedFile := filepath.Join(stateDir, "static.completed")

	checkStub := `#!/usr/bin/env bash
set -eu
printf '%s\n' "$$" > "` + childPidFile + `"
: > "` + enteredFile + `"
while [ ! -e "` + releaseFile + `" ]; do
  sleep 0.05
done
printf 'completed\n' > "` + completedFile + `"
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "check.sh"), []byte(checkStub), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGo := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  build) cp "$0" "$3" ;;
  plan|integration|test) exit 0 ;;
  skips) printf 'fail: 0\nover-budget total: 0\nhard-over-budget total: 0\n' ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", "scripts")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

	cmd := exec.CommandContext(t.Context(), "/bin/bash", "scripts/test.sh", "pr", "HEAD")
	cmd.Dir = repo
	cmd.Env = isolatedGitEnv(
		"PATH="+fakeBin+":"+os.Getenv("PATH"),
		"TMPDIR="+tmpDir,
		"CI=",
	)
	out := &lockedBuffer{}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start test.sh pr: %v", err)
	}

	waitForFile(t, enteredFile, 5*time.Second)

	pidRaw, err := os.ReadFile(childPidFile)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(pidRaw)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", string(pidRaw), err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("cleanup\n"), 0o644)
		if proc, err := os.FindProcess(childPID); err == nil {
			_ = proc.Kill()
		}
	})

	lockDir := filepath.Join(repo, ".git", "morning-candidate.lock")
	waitForFile(t, lockDir, 5*time.Second)

	pidAlive := func(pid int) bool {
		return exec.CommandContext(t.Context(), "/bin/bash", "-c", `kill -0 "$1" 2>/dev/null`, "_", strconv.Itoa(pid)).Run() == nil
	}

	if !pidAlive(childPID) {
		t.Fatalf("expected child PID %d to be alive before SIGTERM", childPID)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to test.sh: %v", err)
	}

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case waitErr := <-waitDone:
		if waitErr == nil {
			t.Fatalf("test.sh pr exited 0 after SIGTERM, want non-zero:\n%s", out.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("timed out waiting for test.sh pr after SIGTERM:\n%s", out.String())
	}

	if _, err := os.Stat(lockDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("candidate lock still present after test.sh exited: err=%v\n%s", err, out.String())
	}
	if pidAlive(childPID) {
		t.Fatalf("static lane child PID %d is still alive after test.sh exited and released lock:\n%s", childPID, out.String())
	}

	if err := os.WriteFile(releaseFile, []byte("open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(completedFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("terminated static lane child still wrote completion marker after barrier opened")
	}
}

func TestPrInterruptWholeProcessGroupKillsTrappingChildBeforeLockRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	scriptsDir := filepath.Join(repo, "scripts")
	fakeBin := filepath.Join(work, "bin")
	stateDir := filepath.Join(work, "state")
	tmpDir := filepath.Join(work, "tmp")
	for _, dir := range []string{scriptsDir, fakeBin, stateDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	blockFirstRoundFile := filepath.Join(stateDir, "block-round-1")
	childPidFile := filepath.Join(stateDir, "static.pid")
	enteredFile := filepath.Join(stateDir, "static.entered")
	termFile := filepath.Join(stateDir, "term")
	releaseFile := filepath.Join(stateDir, "static.release")
	doneFile := filepath.Join(stateDir, "done")
	if err := os.WriteFile(blockFirstRoundFile, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	checkStub := `#!/usr/bin/env bash
set -u
if [ -e "` + blockFirstRoundFile + `" ]; then
  rm -f "` + blockFirstRoundFile + `"
  trap 'touch "` + termFile + `"' TERM
  printf '%s\n' "$$" > "` + childPidFile + `"
  : > "` + enteredFile + `"
  while [ ! -e "` + releaseFile + `" ]; do
    sleep 0.05 || true
  done
  printf 'done\n' > "` + doneFile + `"
fi
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "check.sh"), []byte(checkStub), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGo := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  build) cp "$0" "$3" ;;
  plan|integration|test) exit 0 ;;
  skips) printf 'fail: 0\nover-budget total: 0\nhard-over-budget total: 0\n' ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", "scripts")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

	cmdEnv := isolatedGitEnv(
		"PATH="+fakeBin+":"+os.Getenv("PATH"),
		"TMPDIR="+tmpDir,
		"CI=",
	)
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "scripts/test.sh", "pr", "HEAD")
	cmd.Dir = repo
	cmd.Env = cmdEnv
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out := &lockedBuffer{}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start test.sh pr: %v", err)
	}
	parentPID := cmd.Process.Pid

	waitForFile(t, enteredFile, 5*time.Second)

	pidRaw, err := os.ReadFile(childPidFile)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(pidRaw)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", string(pidRaw), err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("cleanup\n"), 0o644)
		_ = syscall.Kill(-parentPID, syscall.SIGKILL)
		_ = syscall.Kill(childPID, syscall.SIGKILL)
	})

	lockDir := filepath.Join(repo, ".git", "morning-candidate.lock")
	waitForFile(t, lockDir, 5*time.Second)

	pidAlive := func(pid int) bool {
		if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
			return false
		}
		statOut, err := exec.CommandContext(t.Context(), "ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			return false
		}
		stat := strings.TrimSpace(string(statOut))
		return stat != "" && !strings.ContainsAny(stat, "Zz")
	}

	if !pidAlive(childPID) {
		t.Fatalf("expected child PID %d to be alive before SIGTERM", childPID)
	}

	if err := syscall.Kill(-parentPID, syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to test.sh process group -%d: %v", parentPID, err)
	}

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case waitErr := <-waitDone:
		if waitErr == nil {
			t.Fatalf("test.sh pr exited 0 after process-group SIGTERM, want exit 130:\n%s", out.String())
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); !ok || exitErr.ExitCode() != 130 {
			t.Fatalf("test.sh pr err=%v, want exit 130:\n%s", waitErr, out.String())
		}
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-parentPID, syscall.SIGKILL)
		t.Fatalf("timed out waiting for test.sh pr after process-group SIGTERM:\n%s", out.String())
	}

	if _, err := os.Stat(lockDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("candidate lock still present after test.sh exited: err=%v\n%s", err, out.String())
	}

	childAliveAfterExit := pidAlive(childPID)

	round2 := exec.CommandContext(t.Context(), "/bin/bash", "scripts/test.sh", "pr", "HEAD")
	round2.Dir = repo
	round2.Env = cmdEnv
	round2Out, round2Err := round2.CombinedOutput()
	if round2Err != nil {
		t.Fatalf("second test.sh pr round failed: %v\n%s", round2Err, round2Out)
	}

	if err := os.WriteFile(releaseFile, []byte("open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)

	_, termErr := os.Stat(termFile)
	_, doneErr := os.Stat(doneFile)
	if childAliveAfterExit || !errors.Is(doneErr, os.ErrNotExist) {
		t.Fatalf("whole-process-group SIGTERM leaked trapping static child PID %d past lock release: childAliveAfterExit=%v doneWritten=%v termTrapped=%v\n%s",
			childPID, childAliveAfterExit, doneErr == nil, termErr == nil, out.String())
	}
	if termErr != nil {
		t.Fatalf("expected static child to observe SIGTERM before SIGKILL escalation: %v\n%s", termErr, out.String())
	}
}

func TestPrInterruptDuringLaneRegistrationKillsTrappingChildBeforeLockRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	testShData, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "test.sh"))
	if err != nil {
		t.Fatal(err)
	}
	lockShData, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "candidate-lock.sh"))
	if err != nil {
		t.Fatal(err)
	}

	pauseLine := 0
	testShLines := strings.Split(string(testShData), "\n")
	for i, line := range testShLines {
		if strings.TrimSpace(line) == "static_pid=$!" && i+1 < len(testShLines) && strings.TrimSpace(testShLines[i+1]) == "set +m" {
			pauseLine = i + 2
			break
		}
	}
	if pauseLine == 0 {
		t.Fatalf("failed to locate static_pid=$! followed by set +m in scripts/test.sh")
	}

	cases := []struct {
		name   string
		killPG bool
	}{
		{name: "parent_sigterm", killPG: false},
		{name: "process_group_sigterm", killPG: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			work := t.TempDir()
			repo := filepath.Join(work, "repo")
			scriptsDir := filepath.Join(repo, "scripts")
			fakeBin := filepath.Join(work, "bin")
			stateDir := filepath.Join(work, "state")
			tmpDir := filepath.Join(work, "tmp")
			for _, dir := range []string{scriptsDir, fakeBin, stateDir, tmpDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			if err := os.WriteFile(filepath.Join(scriptsDir, "test.sh"), testShData, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(scriptsDir, "candidate-lock.sh"), lockShData, 0o755); err != nil {
				t.Fatal(err)
			}

			blockFirstRoundFile := filepath.Join(stateDir, "block-round-1")
			childPidFile := filepath.Join(stateDir, "static.pid")
			enteredFile := filepath.Join(stateDir, "static.entered")
			termFile := filepath.Join(stateDir, "term")
			releaseFile := filepath.Join(stateDir, "static.release")
			doneFile := filepath.Join(stateDir, "done")
			pausedFile := filepath.Join(stateDir, "paused")
			goFile := filepath.Join(stateDir, "go")
			bashEnvFile := filepath.Join(stateDir, "bash-env.sh")

			if err := os.WriteFile(blockFirstRoundFile, []byte("1\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			bashEnv := "unset BASH_ENV\n" +
				"PS4='+$LINENO ${static_pid:+$(if [ \"$LINENO\" = " + strconv.Itoa(pauseLine) + " ]; then touch \"$STATE/paused\"; while [ ! -e \"$STATE/go\" ]; do sleep .05; done; fi)} '\n" +
				"set -x\n"
			if err := os.WriteFile(bashEnvFile, []byte(bashEnv), 0o644); err != nil {
				t.Fatal(err)
			}

			checkStub := `#!/usr/bin/env bash
set -u
if [ -e "` + blockFirstRoundFile + `" ]; then
  rm -f "` + blockFirstRoundFile + `"
  trap 'touch "` + termFile + `"' TERM
  printf '%s\n' "$$" > "` + childPidFile + `"
  : > "` + enteredFile + `"
  while [ ! -e "` + releaseFile + `" ]; do
    sleep 0.05 || true
  done
  printf 'done\n' > "` + doneFile + `"
fi
`
			if err := os.WriteFile(filepath.Join(scriptsDir, "check.sh"), []byte(checkStub), 0o755); err != nil {
				t.Fatal(err)
			}

			fakeGo := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  build) cp "$0" "$3" ;;
  plan|integration|test) exit 0 ;;
  skips) printf 'fail: 0\nover-budget total: 0\nhard-over-budget total: 0\n' ;;
  *) exit 2 ;;
esac
`
			if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
				t.Fatal(err)
			}

			runGit(t, repo, "init", "-q")
			runGit(t, repo, "add", "scripts")
			runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

			baseEnv := isolatedGitEnv(
				"PATH="+fakeBin+":"+os.Getenv("PATH"),
				"TMPDIR="+tmpDir,
				"CI=",
			)
			round1Env := append(append([]string{}, baseEnv...),
				"BASH_ENV="+bashEnvFile,
				"STATE="+stateDir,
			)

			cmd := exec.CommandContext(t.Context(), "/bin/bash", "scripts/test.sh", "pr", "HEAD")
			cmd.Dir = repo
			cmd.Env = round1Env
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			out := &lockedBuffer{}
			cmd.Stdout = out
			cmd.Stderr = out
			if err := cmd.Start(); err != nil {
				t.Fatalf("start round 1 test.sh pr: %v", err)
			}
			parentPID := cmd.Process.Pid

			var childPID int
			t.Cleanup(func() {
				_ = os.WriteFile(goFile, []byte("cleanup\n"), 0o644)
				_ = os.WriteFile(releaseFile, []byte("cleanup\n"), 0o644)
				_ = syscall.Kill(-parentPID, syscall.SIGKILL)
				if childPID > 0 {
					_ = syscall.Kill(-childPID, syscall.SIGKILL)
					_ = syscall.Kill(childPID, syscall.SIGKILL)
				}
			})

			waitForFile(t, pausedFile, 5*time.Second)
			waitForFile(t, enteredFile, 5*time.Second)
			lockDir := filepath.Join(repo, ".git", "morning-candidate.lock")
			waitForFile(t, lockDir, 5*time.Second)

			pidRaw, err := os.ReadFile(childPidFile)
			if err != nil {
				t.Fatalf("read child pid: %v", err)
			}
			childPID, err = strconv.Atoi(strings.TrimSpace(string(pidRaw)))
			if err != nil {
				t.Fatalf("parse child pid %q: %v", string(pidRaw), err)
			}

			pidAlive := func(pid int) bool {
				if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
					return false
				}
				statOut, err := exec.CommandContext(t.Context(), "ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
				if err != nil {
					return false
				}
				stat := strings.TrimSpace(string(statOut))
				return stat != "" && !strings.ContainsAny(stat, "Zz")
			}

			if !pidAlive(childPID) {
				t.Fatalf("expected child PID %d to be alive while parent paused before ACTIVE_PIDS registration", childPID)
			}

			round2 := exec.CommandContext(t.Context(), "/bin/bash", "scripts/test.sh", "pr", "HEAD")
			round2.Dir = repo
			round2.Env = baseEnv
			round2Out := &lockedBuffer{}
			round2.Stdout = round2Out
			round2.Stderr = round2Out
			if err := round2.Start(); err != nil {
				t.Fatalf("start round 2 test.sh pr: %v", err)
			}
			round2Done := make(chan error, 1)
			go func() { round2Done <- round2.Wait() }()
			t.Cleanup(func() {
				if round2.Process != nil {
					_ = round2.Process.Kill()
				}
			})

			lockWaitDeadline := time.Now().Add(5 * time.Second)
			for !strings.Contains(round2Out.String(), "candidate lock: waiting for") {
				if time.Now().After(lockWaitDeadline) {
					t.Fatalf("timed out waiting for round 2 lock wait message:\nround2:\n%s\nround1:\n%s", round2Out.String(), out.String())
				}
				time.Sleep(25 * time.Millisecond)
			}

			if tc.killPG {
				if err := syscall.Kill(-parentPID, syscall.SIGTERM); err != nil {
					t.Fatalf("send SIGTERM to process group -%d: %v", parentPID, err)
				}
			} else {
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatalf("send SIGTERM to parent PID %d: %v", parentPID, err)
				}
			}
			if err := os.WriteFile(goFile, []byte("go\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			round1Done := make(chan error, 1)
			go func() { round1Done <- cmd.Wait() }()
			select {
			case waitErr := <-round1Done:
				if waitErr == nil {
					t.Fatalf("round 1 exited 0 after SIGTERM, want exit 130:\n%s", out.String())
				}
				if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); !ok || exitErr.ExitCode() != 130 {
					t.Fatalf("round 1 err=%v, want exit 130:\n%s", waitErr, out.String())
				}
			case <-time.After(10 * time.Second):
				_ = syscall.Kill(-parentPID, syscall.SIGKILL)
				t.Fatalf("timed out waiting for round 1 after SIGTERM:\n%s", out.String())
			}

			childAliveAfterRound1 := pidAlive(childPID)

			select {
			case round2Err := <-round2Done:
				if round2Err != nil {
					t.Fatalf("round 2 failed after round 1 released lock: %v\n%s", round2Err, round2Out.String())
				}
			case <-time.After(10 * time.Second):
				_ = round2.Process.Kill()
				t.Fatalf("timed out waiting for round 2:\n%s", round2Out.String())
			}

			if _, err := os.Stat(lockDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("candidate lock still present after round 2 exited: err=%v", err)
			}

			if err := os.WriteFile(releaseFile, []byte("open\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			time.Sleep(250 * time.Millisecond)

			_, termErr := os.Stat(termFile)
			_, doneErr := os.Stat(doneFile)
			if childAliveAfterRound1 || !errors.Is(doneErr, os.ErrNotExist) {
				t.Fatalf("SIGTERM during lane registration leaked trapping static child PID %d past lock release: childAliveAfterRound1=%v doneWritten=%v termTrapped=%v\nround1:\n%s",
					childPID, childAliveAfterRound1, doneErr == nil, termErr == nil, out.String())
			}
			if termErr != nil {
				t.Fatalf("expected static child to observe SIGTERM before SIGKILL escalation: %v\nround1:\n%s", termErr, out.String())
			}
		})
	}
}

func TestQuickNestedModuleAndNonASCIIPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("look up go binary: %v", err)
	}

	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	scriptsDir := filepath.Join(repo, "scripts")
	fakeBin := filepath.Join(work, "bin")
	realRunner := filepath.Join(work, "real-test-runner")
	for _, dir := range []string{scriptsDir, fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	buildRunner := exec.CommandContext(t.Context(), realGo, "build", "-o", realRunner, "./scripts/test-runner")
	buildRunner.Dir = repoRoot
	if out, err := buildRunner.CombinedOutput(); err != nil {
		t.Fatalf("build real test-runner: %v\n%s", err, out)
	}

	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	nestedDst := filepath.Join(repo, "tools", "nativecheck")
	if err := os.CopyFS(nestedDst, os.DirFS(filepath.Join(repoRoot, "tools", "nativecheck"))); err != nil {
		t.Fatalf("copy tools/nativecheck: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.test/fixture\n\ngo 1.27.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "web", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	goWrapper := `#!/usr/bin/env bash
set -eu
if [ "${1:-}" = "build" ] && [ "${2:-}" = "-o" ] && [ "${4:-}" = "./scripts/test-runner" ]; then
  cp "` + realRunner + `" "$3"
  exit 0
fi
exec "` + realGo + `" "$@"
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(goWrapper), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "core.quotepath", "true")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

	runQuick := func(args ...string) (int, string) {
		cmd := exec.CommandContext(t.Context(), "/bin/bash", append([]string{"scripts/test.sh", "quick"}, args...)...)
		cmd.Dir = repo
		cmd.Env = isolatedGitEnv("PATH="+fakeBin+":"+os.Getenv("PATH"), "TMPDIR="+work, "CI=")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("run test.sh quick %v: %v", args, err)
		return -1, ""
	}

	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# fixture updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := runQuick()
	if code != 0 || !strings.Contains(out, "no directly touched Go or Web files; nothing to run") {
		t.Fatalf("docs-only quick exit=%d, want 0 no-op:\n%s", code, out)
	}
	runGit(t, repo, "checkout", "--", "README.md")

	nativeTestPath := filepath.Join(nestedDst, "main_test.go")
	origNativeTest, err := os.ReadFile(nativeTestPath)
	if err != nil {
		t.Fatal(err)
	}
	failingNativeTest := strings.Replace(
		string(origNativeTest),
		"func TestNativeOwners(t *testing.T) {\n",
		"func TestNativeOwners(t *testing.T) {\n\tt.Fatal(\"review canary\")\n",
		1,
	)
	if failingNativeTest == string(origNativeTest) {
		t.Fatalf("failed to inject canary into tools/nativecheck/main_test.go")
	}
	if err := os.WriteFile(nativeTestPath, []byte(failingNativeTest), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out = runQuick()
	if code == 0 {
		t.Fatalf("quick with failing tools/nativecheck canary exited 0, want non-zero:\n%s", out)
	}
	if !strings.Contains(out, "tools/nativecheck") || !strings.Contains(out, "TestNativeOwners") {
		t.Fatalf("quick output did not run nested module TestNativeOwners:\n%s", out)
	}
	if err := os.WriteFile(nativeTestPath, origNativeTest, 0o644); err != nil {
		t.Fatal(err)
	}

	nonASCIIWeb := filepath.Join(repo, "web", "src", "表格.test.tsx")
	nonASCIIGo := filepath.Join(repo, "演示_test.go")
	if err := os.WriteFile(nonASCIIWeb, []byte("export {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonASCIIGo, []byte("package fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out = runQuick("--plan")
	if code != 0 {
		t.Fatalf("quick --plan with non-ASCII files exit=%d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "quick Go packages: .") {
		t.Fatalf("quick --plan missed non-ASCII root Go file:\n%s", out)
	}
	if !strings.Contains(out, "web/src/表格.test.tsx") {
		t.Fatalf("quick --plan missed non-ASCII Web file:\n%s", out)
	}
}
