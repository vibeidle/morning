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

type releaseVerifyFixture struct {
	work      string
	repo      string
	stateDir  string
	fakeBin   string
	dockerLog string
	goLog     string
	baseEnv   []string
}

func setupReleaseVerifyFixture(t *testing.T) *releaseVerifyFixture {
	t.Helper()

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

	for _, name := range []string{"release-verify.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	testenvStub := `#!/usr/bin/env bash
case "${1:-}" in
  env)
    echo "export MORNING_TEST_POSTGRES_DSN='postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable'"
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

	stubBodies := map[string]string{
		"check.sh": `#!/usr/bin/env bash
set -eu
if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" static "$@"; fi
exit 0
`,
		"test.sh": `#!/usr/bin/env bash
set -eu
if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" "${1:-unit}" "$@"; fi
exit 0
`,
		"web-check.sh": `#!/usr/bin/env bash
set -eu
step=web
case "${1:-}" in
  --build-only) step=web-build ;;
  --test-only) step=web-test ;;
esac
if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" "$step" "$@"; fi
exit 0
`,
		"web-e2e.sh": `#!/usr/bin/env bash
set -eu
if [ "${1:-}" = "--build-only" ]; then
  if [ -z "${E2E_BUILD_STATE:-}" ]; then exit 2; fi
  printf 'morning-e2e:fixture\nlinux/arm64\n' > "$E2E_BUILD_STATE"
  if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" e2e-image "$@"; fi
  exit 0
fi
step="e2e-${E2E_DATABASE:-sqlite}"
if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" "$step" "$@"; fi
exit 0
`,
		"shell-checks.sh": `#!/usr/bin/env bash
set -eu
if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" shell-checks "$@"; fi
exit 0
`,
		"release-selftest.sh": `#!/usr/bin/env bash
set -eu
if [ -n "${RV_MIDRUN_HOOK:-}" ] && [ -x "$RV_MIDRUN_HOOK" ]; then "$RV_MIDRUN_HOOK"; fi
if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" release-selftest "$@"; fi
exit 0
`,
	}
	for name, body := range stubBodies {
		if err := os.WriteFile(filepath.Join(scriptsDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	dockerLog := filepath.Join(work, "docker.log")
	fakeDocker := `#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "` + dockerLog + `"
exit 0
`
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}

	goLog := filepath.Join(work, "go.log")
	fakeGo := `#!/usr/bin/env bash
set -eu
printf '%s %s\n' "$(git rev-parse HEAD)" "$*" >> "` + goLog + `"
if [ -n "${RV_STEP_HOOK:-}" ] && [ -x "$RV_STEP_HOOK" ]; then "$RV_STEP_HOOK" race-core "$@"; fi
exit 0
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("/bin/\n/web/e2e-artifacts/\n/.local/\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", ".gitignore", "scripts")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "commit A")
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")

	baseEnv := append(os.Environ(),
		"PATH="+fakeBin+":"+os.Getenv("PATH"),
		"TMPDIR="+tmpDir,
		"MORNING_TEST_POSTGRES_DSN=postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable",
	)
	return &releaseVerifyFixture{
		work:      work,
		repo:      repo,
		stateDir:  stateDir,
		fakeBin:   fakeBin,
		dockerLog: dockerLog,
		goLog:     goLog,
		baseEnv:   baseEnv,
	}
}

func (f *releaseVerifyFixture) writeHook(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(f.stateDir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *releaseVerifyFixture) run(t *testing.T, extraEnv []string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/bash", append([]string{"scripts/release-verify.sh"}, args...)...)
	cmd.Dir = f.repo
	cmd.Env = append(append([]string(nil), f.baseEnv...), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode(), string(out)
	}
	t.Fatalf("run release-verify.sh %v: %v", args, err)
	return -1, ""
}

func TestReleaseVerifyPlanDoesNotTouchWorkOrDocker(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	f := setupReleaseVerifyFixture(t)
	literalWork := filepath.Join(f.repo, "<work>")
	if err := os.MkdirAll(literalWork, 0o755); err != nil {
		t.Fatal(err)
	}
	canaryPath := filepath.Join(literalWork, "canary")
	e2eBuildPath := filepath.Join(literalWork, "e2e-build")
	if err := os.WriteFile(canaryPath, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e2eBuildPath, []byte("test-image\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	defaultBudgetEnv := []string{
		"GOMAXPROCS=",
		"GO_TEST_P=",
		"GO_TEST_PARALLEL=",
		"MORNING_VITEST_MAX_WORKERS=",
		"SHELL_CHECKS_JOBS=",
	}

	code, out := f.run(t, defaultBudgetEnv, "--plan")
	if code != 0 {
		t.Fatalf("release-verify.sh --plan exit=%d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "[1/11]") || !strings.Contains(out, "[11/11]") {
		t.Fatalf("default --plan output missing 11 planned steps:\n%s", out)
	}
	if !strings.Contains(out, "Phase 1 (4 parallel lanes):") {
		t.Fatalf("default --plan output missing 4 parallel lanes header:\n%s", out)
	}
	for _, oldLane := range []string{"Phase 1 (5 parallel lanes):", "[lane: static]", "[lane: web-and-shell]", "[lane: e2e]"} {
		if strings.Contains(out, oldLane) {
			t.Fatalf("default --plan output must not contain old lane marker %q:\n%s", oldLane, out)
		}
	}
	wantOrder := []string{
		"[1/11] web-build: bash scripts/web-check.sh --build-only",
		"[2/11] e2e-image: env E2E_BUILD_STATE=<work>/e2e-build MORNING_BUILD_SKIP_WEB=1 bash scripts/web-e2e.sh --build-only",
		"[lane: static-and-web]",
		"[3/11] static: GOMAXPROCS=4 bash scripts/check.sh --static-only",
		"[4/11] web-test: env MORNING_VITEST_MAX_WORKERS=6 bash scripts/web-check.sh --test-only",
		"[lane: go-unit]",
		"[5/11] unit: GOMAXPROCS=4 env GO_TEST_P=4 GO_TEST_PARALLEL=4 bash scripts/test.sh unit",
		"[6/11] race-core: GOMAXPROCS=4 env -u MORNING_TEST_POSTGRES_DSN -u MORNING_TEST_REQUIRE_POSTGRES",
		"[7/11] release-selftest: GOMAXPROCS=4 bash scripts/release-selftest.sh",
		"[lane: go-integration]",
		"[8/11] integration: GOMAXPROCS=4 env GO_TEST_P=3 GO_TEST_PARALLEL=3 bash scripts/test.sh integration",
		"[lane: browser]",
		"[9/11] e2e-sqlite: env E2E_DATABASE=sqlite E2E_BUILD_STATE=<work>/e2e-build E2E_STATE_FILE=<work>/e2e-sqlite.env",
		"[10/11] e2e-postgres: env E2E_DATABASE=postgres E2E_BUILD_STATE=<work>/e2e-build E2E_STATE_FILE=<work>/e2e-postgres.env",
		"[11/11] shell-checks: env E2E_BUILD_STATE=<work>/e2e-build SHELL_CHECKS_ARTIFACT_DIR=<work>/shell-checks SHELL_CHECKS_JOBS=4 bash scripts/shell-checks.sh",
	}
	lastIdx := -1
	for _, snippet := range wantOrder {
		idx := strings.Index(out, snippet)
		if idx < 0 {
			t.Fatalf("default --plan output missing %q:\n%s", snippet, out)
		}
		if idx <= lastIdx {
			t.Fatalf("default --plan output out of order at %q:\n%s", snippet, out)
		}
		lastIdx = idx
	}
	if strings.Contains(out, " load:") {
		t.Fatalf("default --plan must exclude opt-in load step:\n%s", out)
	}

	codeLoad, outLoad := f.run(t, defaultBudgetEnv, "--plan", "--with-load")
	if codeLoad != 0 {
		t.Fatalf("release-verify.sh --plan --with-load exit=%d, want 0\n%s", codeLoad, outLoad)
	}
	if !strings.Contains(outLoad, "[1/12]") || !strings.Contains(outLoad, "[12/12]") {
		t.Fatalf("--plan --with-load missing 12 planned steps:\n%s", outLoad)
	}
	wantLoadOrder := []string{
		"[lane: go-integration]",
		"[8/12] integration: GOMAXPROCS=4 env GO_TEST_P=3 GO_TEST_PARALLEL=3 bash scripts/test.sh integration",
		"[9/12] load: GOMAXPROCS=4 env GO_TEST_P=3 GO_TEST_PARALLEL=3 bash scripts/test.sh load --postgres",
		"[lane: browser]",
		"[10/12] e2e-sqlite:",
		"[11/12] e2e-postgres:",
		"[12/12] shell-checks:",
	}
	lastIdx = -1
	for _, snippet := range wantLoadOrder {
		idx := strings.Index(outLoad, snippet)
		if idx < 0 {
			t.Fatalf("--plan --with-load output missing %q:\n%s", snippet, outLoad)
		}
		if idx <= lastIdx {
			t.Fatalf("--plan --with-load output out of order at %q:\n%s", snippet, outLoad)
		}
		lastIdx = idx
	}

	if _, err := os.Stat(canaryPath); err != nil {
		t.Fatalf("--plan deleted or broke <work>/canary: %v", err)
	}
	if _, err := os.Stat(e2eBuildPath); err != nil {
		t.Fatalf("--plan deleted or broke <work>/e2e-build: %v", err)
	}
	if data, err := os.ReadFile(f.dockerLog); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		t.Fatalf("--plan must not invoke docker, got:\n%s", string(data))
	}
}

func TestReleaseVerifyReverifiesAfterLockWait(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	f := setupReleaseVerifyFixture(t)
	lockEntered := filepath.Join(f.work, "lock-entered")
	lockRelease := filepath.Join(f.work, "lock-release")

	holderScript := `set -eu
ROOT="$PWD"
. scripts/candidate-lock.sh
candidate_lock_init
candidate_lock_acquire
trap 'candidate_lock_release' EXIT
: > "$1"
while [ ! -e "$2" ]; do
  sleep 0.05
done
`
	holder := exec.CommandContext(t.Context(), "/bin/bash", "-c", holderScript, "_", lockEntered, lockRelease)
	holder.Dir = f.repo
	holder.Env = f.baseEnv
	holderOut := &lockedBuffer{}
	holder.Stdout = holderOut
	holder.Stderr = holderOut
	if err := holder.Start(); err != nil {
		t.Fatalf("start lock holder: %v", err)
	}
	holderDone := make(chan struct{})
	var holderErr error
	go func() {
		holderErr = holder.Wait()
		close(holderDone)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(lockRelease, []byte("release\n"), 0o644)
		<-holderDone
	})

	waitForFile(t, lockEntered, 5*time.Second)

	rv := exec.CommandContext(t.Context(), "/bin/bash", "scripts/release-verify.sh")
	rv.Dir = f.repo
	rv.Env = f.baseEnv
	rvOut := &lockedBuffer{}
	rv.Stdout = rvOut
	rv.Stderr = rvOut
	if err := rv.Start(); err != nil {
		t.Fatalf("start release-verify.sh: %v", err)
	}
	rvDone := make(chan error, 1)
	go func() { rvDone <- rv.Wait() }()

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(rvOut.String(), "candidate lock: waiting") {
		if time.Now().After(deadline) {
			t.Fatalf("release-verify.sh did not wait on candidate lock:\n%s\nholder:\n%s", rvOut.String(), holderOut.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	if err := os.WriteFile(filepath.Join(f.repo, "commit-b.txt"), []byte("B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.repo, "add", "commit-b.txt")
	runGit(t, f.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "commit B")

	if err := os.WriteFile(lockRelease, []byte("release\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	<-holderDone
	if holderErr != nil {
		t.Fatalf("lock holder failed: %v\n%s", holderErr, holderOut.String())
	}

	rvErr := <-rvDone
	if rvErr == nil {
		t.Fatalf("release-verify.sh succeeded after HEAD advanced past origin/main while waiting for lock:\n%s", rvOut.String())
	}
	if !strings.Contains(rvOut.String(), "not an ancestor of origin/main") {
		t.Fatalf("expected ancestor rejection after lock wait, got:\n%s", rvOut.String())
	}
	receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
	if len(receipts) != 0 {
		t.Fatalf("must not write any receipt when HEAD changed while waiting for lock, got: %v", receipts)
	}
	if data, err := os.ReadFile(f.goLog); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		t.Fatalf("must not execute verification steps for unmerged HEAD, got go log:\n%s", string(data))
	}
}

func TestReleaseVerifyRejectsHeadDriftAndDirtyTreeMidRun(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	f := setupReleaseVerifyFixture(t)

	commitHook := filepath.Join(f.work, "midrun-commit.sh")
	commitHookBody := `#!/usr/bin/env bash
set -eu
printf 'drift\n' > drift.txt
git add drift.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgSign=false -c core.hooksPath=/dev/null commit -q -m "midrun drift"
`
	if err := os.WriteFile(commitHook, []byte(commitHookBody), 0o755); err != nil {
		t.Fatal(err)
	}

	code, out := f.run(t, []string{"RV_MIDRUN_HOOK=" + commitHook}, "--allow-unmerged")
	if code != 1 {
		t.Fatalf("release-verify.sh exit=%d, want 1 despite HEAD drifting mid-run:\n%s", code, out)
	}
	if !strings.Contains(out, "HEAD changed during verification") {
		t.Fatalf("missing HEAD drift diagnostic:\n%s", out)
	}
	receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
	if len(receipts) != 0 {
		t.Fatalf("must not write receipt after HEAD drift, got: %v", receipts)
	}

	runGit(t, f.repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	dirtyHook := filepath.Join(f.work, "midrun-dirty.sh")
	dirtyHookBody := "#!/usr/bin/env bash\nset -eu\nprintf 'dirty\\n' > dirty-midrun.txt\n"
	if err := os.WriteFile(dirtyHook, []byte(dirtyHookBody), 0o755); err != nil {
		t.Fatal(err)
	}

	code, out = f.run(t, []string{"RV_MIDRUN_HOOK=" + dirtyHook})
	if code != 1 {
		t.Fatalf("release-verify.sh exit=%d, want 1 despite working tree becoming dirty mid-run:\n%s", code, out)
	}
	if !strings.Contains(out, "working tree became dirty during verification") {
		t.Fatalf("missing dirty-tree diagnostic:\n%s", out)
	}
	receipts, _ = filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
	if len(receipts) != 0 {
		t.Fatalf("must not write receipt after tree became dirty, got: %v", receipts)
	}

	if err := os.Remove(filepath.Join(f.repo, "dirty-midrun.txt")); err != nil {
		t.Fatal(err)
	}
	wantSHA := strings.TrimSpace(runGitOutput(t, f.repo, "rev-parse", "HEAD"))
	wantShort := strings.TrimSpace(runGitOutput(t, f.repo, "rev-parse", "--short", "HEAD"))

	code, out = f.run(t, nil)
	if code != 0 {
		t.Fatalf("clean release-verify.sh exit=%d, want 0\n%s", code, out)
	}
	receiptPath := filepath.Join(f.repo, ".local", "release-receipts", wantShort+".txt")
	receiptBytes, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("read receipt %s: %v\n%s", receiptPath, err, out)
	}
	receipt := string(receiptBytes)
	if !strings.Contains(receipt, "commit: "+wantSHA+"\n") {
		t.Fatalf("receipt missing full SHA %s:\n%s", wantSHA, receipt)
	}
	if !strings.Contains(receipt, "retries: 0\n") {
		t.Fatalf("clean receipt missing retries: 0:\n%s", receipt)
	}
	for _, step := range []string{"web-build: exit=0", "e2e-image: exit=0", "static: exit=0", "release-selftest: exit=0", "unit: exit=0", "race-core: exit=0", "integration: exit=0", "web-test: exit=0", "shell-checks: exit=0", "e2e-sqlite: exit=0", "e2e-postgres: exit=0"} {
		if !strings.Contains(receipt, step) {
			t.Fatalf("receipt missing step %q:\n%s", step, receipt)
		}
	}
	if strings.Contains(receipt, "load: exit=") {
		t.Fatalf("default receipt must not contain opt-in load step:\n%s", receipt)
	}

	if err := os.RemoveAll(filepath.Join(f.repo, ".local")); err != nil {
		t.Fatal(err)
	}
	code, out = f.run(t, nil, "--with-load")
	if code != 0 {
		t.Fatalf("release-verify.sh --with-load exit=%d, want 0\n%s", code, out)
	}
	receiptBytes, err = os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("read --with-load receipt %s: %v", receiptPath, err)
	}
	if !strings.Contains(string(receiptBytes), "load: exit=0") {
		t.Fatalf("--with-load receipt missing load step:\n%s", string(receiptBytes))
	}
}

func TestReleaseVerifyPhase0PrecedesParallelPhase1Lanes(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	f := setupReleaseVerifyFixture(t)
	hook := f.writeHook(t, "parallel-barrier.sh", `#!/usr/bin/env bash
set -eu
step="$1"
state="`+f.stateDir+`"
wait_all_lanes() {
  local i=0
  while [ "$i" -lt 100 ]; do
    if [ -f "$state/barrier-static" ] && [ -f "$state/barrier-unit" ] && [ -f "$state/barrier-integration" ] && [ -f "$state/barrier-e2e" ]; then
      return 0
    fi
    sleep 0.05
    i=$((i + 1))
  done
  echo "$step timed out waiting for all 4 parallel Phase 1 lanes" >&2
  exit 1
}
case "$step" in
  web-build)
    : > "$state/web-build.done"
    ;;
  e2e-image)
    [ -f "$state/web-build.done" ] || { echo "e2e-image started before web-build finished" >&2; exit 1; }
    [ "${MORNING_BUILD_SKIP_WEB:-0}" = "1" ] || { echo "e2e-image missing MORNING_BUILD_SKIP_WEB=1" >&2; exit 1; }
    : > "$state/e2e-image.done"
    ;;
  static)
    [ -f "$state/web-build.done" ] && [ -f "$state/e2e-image.done" ] || { echo "static started before Phase 0 finished" >&2; exit 1; }
    : > "$state/barrier-static"
    wait_all_lanes
    : > "$state/static.done"
    ;;
  web-test)
    [ -f "$state/static.done" ] || { echo "web-test started before static finished in static-and-web lane" >&2; exit 1; }
    ;;
  unit)
    [ -f "$state/web-build.done" ] && [ -f "$state/e2e-image.done" ] || { echo "unit started before Phase 0 finished" >&2; exit 1; }
    : > "$state/barrier-unit"
    wait_all_lanes
    : > "$state/unit.done"
    ;;
  race-core)
    [ -f "$state/unit.done" ] || { echo "race-core started before unit finished in go-unit lane" >&2; exit 1; }
    : > "$state/race-core.done"
    ;;
  release-selftest)
    [ -f "$state/race-core.done" ] || { echo "release-selftest started before race-core finished in go-unit lane" >&2; exit 1; }
    ;;
  integration)
    [ -f "$state/web-build.done" ] && [ -f "$state/e2e-image.done" ] || { echo "integration started before Phase 0 finished" >&2; exit 1; }
    : > "$state/barrier-integration"
    wait_all_lanes
    ;;
  e2e-sqlite)
    [ -f "$state/web-build.done" ] && [ -f "$state/e2e-image.done" ] || { echo "e2e-sqlite started before Phase 0 finished" >&2; exit 1; }
    case "${E2E_STATE_FILE:-}" in
      */e2e-sqlite.env) ;;
      *) echo "e2e-sqlite missing isolated E2E_STATE_FILE: ${E2E_STATE_FILE:-}" >&2; exit 1 ;;
    esac
    : > "$state/barrier-e2e"
    wait_all_lanes
    : > "$state/e2e-sqlite.done"
    ;;
  e2e-postgres)
    [ -f "$state/e2e-sqlite.done" ] || { echo "e2e-postgres started before e2e-sqlite finished in browser lane" >&2; exit 1; }
    case "${E2E_STATE_FILE:-}" in
      */e2e-postgres.env) ;;
      *) echo "e2e-postgres missing isolated E2E_STATE_FILE: ${E2E_STATE_FILE:-}" >&2; exit 1 ;;
    esac
    : > "$state/e2e-postgres.done"
    ;;
  shell-checks)
    [ -f "$state/e2e-postgres.done" ] || { echo "shell-checks started before e2e-postgres finished in browser lane" >&2; exit 1; }
    ;;
  *)
    [ -f "$state/web-build.done" ] && [ -f "$state/e2e-image.done" ] || { echo "$step started before Phase 0 finished" >&2; exit 1; }
    ;;
esac
`)

	code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook}, "--no-retry")
	if code != 0 {
		t.Fatalf("parallel barrier verification exit=%d, want 0\n%s", code, out)
	}
	wantShort := strings.TrimSpace(runGitOutput(t, f.repo, "rev-parse", "--short", "HEAD"))
	receiptBytes, err := os.ReadFile(filepath.Join(f.repo, ".local", "release-receipts", wantShort+".txt"))
	if err != nil {
		t.Fatalf("read parallel barrier receipt: %v\n%s", err, out)
	}
	receipt := string(receiptBytes)
	if !strings.Contains(receipt, "retries: 0\n") || strings.Contains(receipt, "retried_step:") {
		t.Fatalf("parallel barrier receipt must record retries: 0 without retry:\n%s", receipt)
	}
}

func TestReleaseVerifyPhase0FailureAbortsBeforePhase1(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	f := setupReleaseVerifyFixture(t)
	phase1Log := filepath.Join(f.stateDir, "phase1-ran.log")
	hook := f.writeHook(t, "phase0-fail.sh", `#!/usr/bin/env bash
set -eu
step="$1"
case "$step" in
  web-build) exit 0 ;;
  e2e-image) exit 9 ;;
  *) printf '%s\n' "$step" >> "`+phase1Log+`" ;;
esac
`)

	code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook})
	if code != 1 {
		t.Fatalf("expected exit 1 when Phase 0 e2e-image fails, got %d:\n%s", code, out)
	}
	if data, err := os.ReadFile(phase1Log); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		t.Fatalf("Phase 1 steps must not run after Phase 0 failure, got:\n%s", string(data))
	}
	receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
	if len(receipts) != 0 {
		t.Fatalf("must not write receipt when Phase 0 fails, got: %v", receipts)
	}
}

func TestReleaseVerifyD3SingleStepRetry(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	t.Run("single_failure_passes_on_solo_retry", func(t *testing.T) {
		t.Parallel()
		f := setupReleaseVerifyFixture(t)
		hook := f.writeHook(t, "retry-pass.sh", `#!/usr/bin/env bash
set -eu
step="$1"
count_file="`+f.stateDir+`/count-$step"
cnt=0
if [ -f "$count_file" ]; then cnt="$(cat "$count_file")"; fi
cnt=$((cnt + 1))
printf '%s\n' "$cnt" > "$count_file"
if [ "$step" = "shell-checks" ] && [ "$cnt" -eq 1 ]; then
  echo "transient shell-checks flake" >&2
  exit 7
fi
exit 0
`)

		code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook})
		if code != 0 {
			t.Fatalf("expected exit 0 after successful solo retry, got %d\n%s", code, out)
		}
		wantShort := strings.TrimSpace(runGitOutput(t, f.repo, "rev-parse", "--short", "HEAD"))
		receiptBytes, err := os.ReadFile(filepath.Join(f.repo, ".local", "release-receipts", wantShort+".txt"))
		if err != nil {
			t.Fatalf("read receipt after retry: %v\n%s", err, out)
		}
		receipt := string(receiptBytes)
		for _, want := range []string{
			"retries: 1\n",
			"retried_step: shell-checks\n",
			"shell-checks: exit=0 ",
			"(attempt1=exit:7 ",
			"; retry1=exit:0 ",
		} {
			if !strings.Contains(receipt, want) {
				t.Fatalf("receipt missing %q:\n%s", want, receipt)
			}
		}
		cntRaw, err := os.ReadFile(filepath.Join(f.stateDir, "count-shell-checks"))
		if err != nil || strings.TrimSpace(string(cntRaw)) != "2" {
			t.Fatalf("expected shell-checks to run exactly twice, got %q (err=%v)", strings.TrimSpace(string(cntRaw)), err)
		}
	})

	t.Run("single_failure_fails_again_on_retry", func(t *testing.T) {
		t.Parallel()
		f := setupReleaseVerifyFixture(t)
		hook := f.writeHook(t, "retry-fail.sh", `#!/usr/bin/env bash
set -eu
step="$1"
count_file="`+f.stateDir+`/count-$step"
cnt=0
if [ -f "$count_file" ]; then cnt="$(cat "$count_file")"; fi
cnt=$((cnt + 1))
printf '%s\n' "$cnt" > "$count_file"
if [ "$step" = "web-test" ]; then
  exit 3
fi
exit 0
`)

		code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook})
		if code != 1 {
			t.Fatalf("expected exit 1 when retry also fails, got %d:\n%s", code, out)
		}
		cntRaw, err := os.ReadFile(filepath.Join(f.stateDir, "count-web-test"))
		if err != nil || strings.TrimSpace(string(cntRaw)) != "2" {
			t.Fatalf("expected web-test to run twice (attempt1 + retry1), got %q (err=%v)", strings.TrimSpace(string(cntRaw)), err)
		}
		if !strings.Contains(out, "attempt1=exit:3") || !strings.Contains(out, "retry1=exit:3") {
			t.Fatalf("summary missing attempt1 and retry1 results:\n%s", out)
		}
		receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
		if len(receipts) != 0 {
			t.Fatalf("must not write receipt when retry fails, got: %v", receipts)
		}
	})

	t.Run("two_failures_never_retry", func(t *testing.T) {
		t.Parallel()
		f := setupReleaseVerifyFixture(t)
		hook := f.writeHook(t, "two-fail.sh", `#!/usr/bin/env bash
set -eu
step="$1"
count_file="`+f.stateDir+`/count-$step"
cnt=0
if [ -f "$count_file" ]; then cnt="$(cat "$count_file")"; fi
cnt=$((cnt + 1))
printf '%s\n' "$cnt" > "$count_file"
if [ "$step" = "web-test" ] || [ "$step" = "unit" ]; then
  exit 4
fi
exit 0
`)

		code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook})
		if code != 1 {
			t.Fatalf("expected exit 1 when two steps fail, got %d:\n%s", code, out)
		}
		for _, step := range []string{"web-test", "unit"} {
			cntRaw, err := os.ReadFile(filepath.Join(f.stateDir, "count-"+step))
			if err != nil || strings.TrimSpace(string(cntRaw)) != "1" {
				t.Fatalf("expected %s to run only once with >1 failures, got %q (err=%v)", step, strings.TrimSpace(string(cntRaw)), err)
			}
		}
		receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
		if len(receipts) != 0 {
			t.Fatalf("must not write receipt when two steps fail, got: %v", receipts)
		}
	})

	t.Run("no_retry_flag_disables_retry", func(t *testing.T) {
		t.Parallel()
		f := setupReleaseVerifyFixture(t)
		hook := f.writeHook(t, "no-retry.sh", `#!/usr/bin/env bash
set -eu
step="$1"
count_file="`+f.stateDir+`/count-$step"
cnt=0
if [ -f "$count_file" ]; then cnt="$(cat "$count_file")"; fi
cnt=$((cnt + 1))
printf '%s\n' "$cnt" > "$count_file"
if [ "$step" = "shell-checks" ]; then
  exit 5
fi
exit 0
`)

		code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook}, "--no-retry")
		if code != 1 {
			t.Fatalf("expected exit 1 with --no-retry, got %d:\n%s", code, out)
		}
		cntRaw, err := os.ReadFile(filepath.Join(f.stateDir, "count-shell-checks"))
		if err != nil || strings.TrimSpace(string(cntRaw)) != "1" {
			t.Fatalf("expected shell-checks to run only once with --no-retry, got %q (err=%v)", strings.TrimSpace(string(cntRaw)), err)
		}
		receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
		if len(receipts) != 0 {
			t.Fatalf("must not write receipt with --no-retry failure, got: %v", receipts)
		}
	})

	t.Run("dirty_tree_or_head_drift_blocks_retry", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"dirty", "head_drift"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				f := setupReleaseVerifyFixture(t)
				mutate := `printf 'dirty\n' > dirty-before-retry.txt`
				if mode == "head_drift" {
					mutate = `printf 'drift\n' > drift-before-retry.txt
git add drift-before-retry.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgSign=false -c core.hooksPath=/dev/null commit -q -m "drift before retry"`
				}
				hook := f.writeHook(t, "mutate-"+mode+".sh", `#!/usr/bin/env bash
set -eu
step="$1"
count_file="`+f.stateDir+`/count-$step"
cnt=0
if [ -f "$count_file" ]; then cnt="$(cat "$count_file")"; fi
cnt=$((cnt + 1))
printf '%s\n' "$cnt" > "$count_file"
if [ "$step" = "shell-checks" ]; then
  `+mutate+`
  exit 6
fi
exit 0
`)

				code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook}, "--allow-unmerged")
				if code != 1 {
					t.Fatalf("expected exit 1 when %s occurs before retry, got %d:\n%s", mode, code, out)
				}
				cntRaw, err := os.ReadFile(filepath.Join(f.stateDir, "count-shell-checks"))
				if err != nil || strings.TrimSpace(string(cntRaw)) != "1" {
					t.Fatalf("expected retry to be refused on %s, got count=%q (err=%v)\n%s", mode, strings.TrimSpace(string(cntRaw)), err, out)
				}
				receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
				if len(receipts) != 0 {
					t.Fatalf("must not write receipt when retry is refused (%s), got: %v", mode, receipts)
				}
			})
		}
	})
}

func assertInterruptKillsTrappingChildBeforeLockRelease(
	t *testing.T,
	f *releaseVerifyFixture,
	hook string,
	childPidFile, enteredFile, termFile, releaseFile, doneFile string,
	killPG bool,
	wantOutputContains string,
) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "/bin/bash", "scripts/release-verify.sh")
	cmd.Dir = f.repo
	cmd.Env = append(append([]string(nil), f.baseEnv...), "RV_STEP_HOOK="+hook)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out := &lockedBuffer{}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start release-verify.sh: %v", err)
	}
	parentPID := cmd.Process.Pid

	var childPID int
	var contenderPID int
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("cleanup\n"), 0o644)
		_ = syscall.Kill(-parentPID, syscall.SIGKILL)
		if childPID > 0 {
			_ = syscall.Kill(-childPID, syscall.SIGKILL)
			_ = syscall.Kill(childPID, syscall.SIGKILL)
		}
		if contenderPID > 0 {
			_ = syscall.Kill(contenderPID, syscall.SIGKILL)
		}
	})

	waitForFile(t, enteredFile, 10*time.Second)
	lockDir := filepath.Join(f.repo, ".git", "morning-candidate.lock")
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
		t.Fatalf("expected trapping child PID %d to be alive before SIGTERM", childPID)
	}

	contenderResult := filepath.Join(f.stateDir, "contender.result")
	contenderScript := `set -eu
ROOT="$PWD"
child_pid="$1"
release_file="$2"
result_file="$3"
. scripts/candidate-lock.sh
candidate_lock_init
trap 'candidate_lock_release' EXIT
candidate_lock_acquire
alive=0
kill0_rc=1
if kill -0 "$child_pid" 2>/dev/null; then
  kill0_rc=0
  stat="$(ps -o stat= -p "$child_pid" 2>/dev/null | tr -d '[:space:]' || true)"
  case "$stat" in
    ''|*[Zz]*) ;;
    *) alive=1 ;;
  esac
fi
: > "$release_file"
printf 'alive=%s kill0_rc=%s\n' "$alive" "$kill0_rc" > "$result_file"
`
	contender := exec.CommandContext(t.Context(), "/bin/bash", "-c", contenderScript, "_", strconv.Itoa(childPID), releaseFile, contenderResult)
	contender.Dir = f.repo
	contender.Env = f.baseEnv
	contenderOut := &lockedBuffer{}
	contender.Stdout = contenderOut
	contender.Stderr = contenderOut
	if err := contender.Start(); err != nil {
		t.Fatalf("start candidate-lock contender: %v", err)
	}
	contenderPID = contender.Process.Pid
	contenderDone := make(chan error, 1)
	go func() { contenderDone <- contender.Wait() }()

	waitDeadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(contenderOut.String(), "candidate lock: waiting") {
		if time.Now().After(waitDeadline) {
			t.Fatalf("contender did not wait on candidate lock before SIGTERM:\n%s\nrelease-verify:\n%s", contenderOut.String(), out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	if killPG {
		if err := syscall.Kill(-parentPID, syscall.SIGTERM); err != nil {
			t.Fatalf("send SIGTERM to process group -%d: %v", parentPID, err)
		}
	} else {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("send SIGTERM to parent PID %d: %v", parentPID, err)
		}
	}

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case waitErr := <-waitDone:
		if waitErr == nil {
			t.Fatalf("release-verify.sh exited 0 after SIGTERM, want exit 130:\n%s", out.String())
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); !ok || exitErr.ExitCode() != 130 {
			t.Fatalf("release-verify.sh err=%v, want exit 130:\n%s", waitErr, out.String())
		}
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-parentPID, syscall.SIGKILL)
		t.Fatalf("timed out waiting for release-verify.sh after SIGTERM:\n%s", out.String())
	}

	select {
	case contenderErr := <-contenderDone:
		if contenderErr != nil {
			t.Fatalf("candidate-lock contender failed: %v\n%s\nrelease-verify:\n%s", contenderErr, contenderOut.String(), out.String())
		}
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(contenderPID, syscall.SIGKILL)
		t.Fatalf("timed out waiting for candidate-lock contender:\n%s\nrelease-verify:\n%s", contenderOut.String(), out.String())
	}

	if _, err := os.Stat(lockDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("candidate lock still present after contender exited: err=%v\n%s", err, out.String())
	}

	resultRaw, err := os.ReadFile(contenderResult)
	if err != nil {
		t.Fatalf("read contender result: %v\ncontender:\n%s", err, contenderOut.String())
	}
	resultText := strings.TrimSpace(string(resultRaw))

	time.Sleep(250 * time.Millisecond)

	childAliveAfterExit := pidAlive(childPID)
	_, termErr := os.Stat(termFile)
	_, doneErr := os.Stat(doneFile)
	if !strings.HasPrefix(resultText, "alive=0 ") || childAliveAfterExit || !errors.Is(doneErr, os.ErrNotExist) {
		t.Fatalf("SIGTERM leaked trapping child PID %d past lock release: contender=%q childAliveAfterExit=%v doneWritten=%v termTrapped=%v\n%s",
			childPID, resultText, childAliveAfterExit, doneErr == nil, termErr == nil, out.String())
	}
	if termErr != nil {
		t.Fatalf("expected trapping child to observe SIGTERM before SIGKILL escalation: %v\n%s", termErr, out.String())
	}
	receipts, _ := filepath.Glob(filepath.Join(f.repo, ".local", "release-receipts", "*.txt"))
	if len(receipts) != 0 {
		t.Fatalf("must not write receipt after SIGTERM, got: %v", receipts)
	}
	if wantOutputContains != "" && !strings.Contains(out.String(), wantOutputContains) {
		t.Fatalf("output missing %q:\n%s", wantOutputContains, out.String())
	}
}

func TestReleaseVerifyInterruptKillsTrappingLaneBeforeLockRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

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

			f := setupReleaseVerifyFixture(t)
			childPidFile := filepath.Join(f.stateDir, "static.pid")
			enteredFile := filepath.Join(f.stateDir, "static.entered")
			termFile := filepath.Join(f.stateDir, "term")
			releaseFile := filepath.Join(f.stateDir, "static.release")
			doneFile := filepath.Join(f.stateDir, "done")

			hook := f.writeHook(t, "trap-static.sh", `#!/usr/bin/env bash
set -u
if [ "$1" = "static" ]; then
  trap 'touch "`+termFile+`"' TERM
  printf '%s\n' "$$" > "`+childPidFile+`"
  : > "`+enteredFile+`"
  while [ ! -e "`+releaseFile+`" ]; do
    sleep 0.05 || true
  done
  printf 'done\n' > "`+doneFile+`"
fi
exit 0
`)

			assertInterruptKillsTrappingChildBeforeLockRelease(
				t, f, hook, childPidFile, enteredFile, termFile, releaseFile, doneFile, tc.killPG, "",
			)
		})
	}
}

func TestReleaseVerifyInterruptKillsTrappingRetryBeforeLockRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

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

			f := setupReleaseVerifyFixture(t)
			childPidFile := filepath.Join(f.stateDir, "retry.pid")
			enteredFile := filepath.Join(f.stateDir, "retry.entered")
			termFile := filepath.Join(f.stateDir, "retry.term")
			releaseFile := filepath.Join(f.stateDir, "retry.release")
			doneFile := filepath.Join(f.stateDir, "retry.done")
			countFile := filepath.Join(f.stateDir, "web-test.count")

			hook := f.writeHook(t, "trap-retry-web-test.sh", `#!/usr/bin/env bash
set -u
if [ "$1" = "web-test" ]; then
  cnt=0
  if [ -f "`+countFile+`" ]; then cnt="$(cat "`+countFile+`")"; fi
  cnt=$((cnt + 1))
  printf '%s\n' "$cnt" > "`+countFile+`"
  if [ "$cnt" -eq 1 ]; then
    exit 7
  fi
  trap 'touch "`+termFile+`"' TERM
  printf '%s\n' "$$" > "`+childPidFile+`"
  : > "`+enteredFile+`"
  while [ ! -e "`+releaseFile+`" ]; do
    sleep 0.05 || true
  done
  printf 'done\n' > "`+doneFile+`"
fi
exit 0
`)

			assertInterruptKillsTrappingChildBeforeLockRelease(
				t, f, hook, childPidFile, enteredFile, termFile, releaseFile, doneFile, tc.killPG,
				"Retrying single failed Phase 1 step solo: web-test",
			)
		})
	}
}

func TestReleaseVerifyE2EKeepStackRetainsStateFilesAndCleanupOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	cases := []struct {
		name              string
		failFirstSQLite   bool
		wantEnvFileCount  int
		wantRetrySuffix   bool
		wantRetriesHeader string
	}{
		{
			name:              "normal_pass",
			failFirstSQLite:   false,
			wantEnvFileCount:  2,
			wantRetrySuffix:   false,
			wantRetriesHeader: "retries: 0\n",
		},
		{
			name:              "retry_pass",
			failFirstSQLite:   true,
			wantEnvFileCount:  3,
			wantRetrySuffix:   true,
			wantRetriesHeader: "retries: 1\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			repoRoot, err := filepath.Abs("../..")
			if err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			repo := filepath.Join(work, "repo")
			scriptsDir := filepath.Join(repo, "scripts")
			deployDir := filepath.Join(repo, "deploy")
			fakeBin := filepath.Join(work, "bin")
			stateDir := filepath.Join(work, "state")
			tmpDir := filepath.Join(work, "tmp")
			for _, dir := range []string{scriptsDir, deployDir, fakeBin, stateDir, tmpDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			for _, name := range []string{"release-verify.sh", "candidate-lock.sh", "web-e2e.sh"} {
				data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte("services:\n  morning:\n    image: test\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(deployDir, ".env.example"), []byte("MORNING_ADMIN_KEY=fixture\nMORNING_PUBLIC_URL=\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("/bin/\n/web/e2e-artifacts/\n/.local/\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			testenvStub := `#!/usr/bin/env bash
case "${1:-}" in
  env)
    echo "export MORNING_TEST_POSTGRES_DSN='postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable'"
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
			for _, name := range []string{"build.sh", "check.sh", "test.sh", "web-check.sh", "shell-checks.sh", "release-selftest.sh"} {
				if err := os.WriteFile(filepath.Join(scriptsDir, name), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			dockerLog := filepath.Join(stateDir, "docker.log")
			builtImages := filepath.Join(stateDir, "images")
			sqliteCount := filepath.Join(stateDir, "sqlite-playwright.count")
			failFirstFlag := "0"
			if tc.failFirstSQLite {
				failFirstFlag = "1"
			}
			fakeDocker := `#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "` + dockerLog + `"
case "${1:-}" in
  version)
    echo arm64
    ;;
  compose)
    if [ "${2:-}" = version ]; then
      echo "Docker Compose version v2.0.0"
      exit 0
    fi
    if printf '%s\n' "$*" | grep -Fq ' config '; then
      url=""
      if [ -f .env ]; then
        url="$(sed -n 's/^MORNING_PUBLIC_URL=//p' .env | tail -n 1)"
      fi
      printf '{"services":{"morning":{"environment":{"MORNING_PUBLIC_URL":"%s"}}}}\n' "$url"
      exit 0
    fi
    if printf '%s\n' "$*" | grep -Fq 'exec -T postgres '; then
      echo "1"
      exit 0
    fi
    if printf '%s\n' "$*" | grep -Fq 'exec -T runner npx playwright test'; then
      if [ "` + failFirstFlag + `" = "1" ] && [ "${E2E_DATABASE:-}" = "sqlite" ]; then
        cnt=0
        if [ -f "` + sqliteCount + `" ]; then cnt="$(cat "` + sqliteCount + `")"; fi
        cnt=$((cnt + 1))
        printf '%s\n' "$cnt" > "` + sqliteCount + `"
        if [ "$cnt" -eq 1 ]; then
          mkdir -p "${E2E_ARTIFACT_DIR:?}"
          printf 'attempt1-trace\n' > "$E2E_ARTIFACT_DIR/trace.txt"
          exit 7
        fi
      fi
      exit 0
    fi
    exit 0
    ;;
  build)
    while [ "$#" -gt 0 ]; do
      if [ "$1" = "-t" ]; then
        shift
        printf '%s\n' "$1" >> "` + builtImages + `"
      fi
      shift
    done
    exit 0
    ;;
  image)
    if [ "${2:-}" = inspect ]; then
      if [ -f "` + builtImages + `" ] && grep -Fxq "$3" "` + builtImages + `"; then
        exit 0
      fi
      exit 1
    fi
    exit 0
    ;;
  network)
    echo "172.17.0.1"
    ;;
  *)
    exit 0
    ;;
esac
`
			if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(fakeDocker), 0o755); err != nil {
				t.Fatal(err)
			}

			fakeGo := `#!/usr/bin/env bash
set -eu
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    mkdir -p "$(dirname "$1")"
    printf '#!/bin/sh\nexit 0\n' > "$1"
    chmod +x "$1"
  fi
  shift
done
exit 0
`
			if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
				t.Fatal(err)
			}

			runGit(t, repo, "init", "-q")
			runGit(t, repo, "add", ".gitignore", "scripts", "deploy")
			runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "commit A")
			runGit(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")

			lastRunEnv := filepath.Join(repo, "bin", "e2e", "last-run.env")
			if err := os.MkdirAll(filepath.Dir(lastRunEnv), 0o755); err != nil {
				t.Fatal(err)
			}
			const sentinel = "SENTINEL=untouched\n"
			if err := os.WriteFile(lastRunEnv, []byte(sentinel), 0o644); err != nil {
				t.Fatal(err)
			}

			cmd := exec.CommandContext(t.Context(), "/bin/bash", "scripts/release-verify.sh")
			cmd.Dir = repo
			cmd.Env = append(append([]string(nil), os.Environ()...),
				"PATH="+fakeBin+":"+os.Getenv("PATH"),
				"TMPDIR="+tmpDir,
				"MORNING_TEST_POSTGRES_DSN=postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable",
				"E2E_KEEP_STACK=1",
			)
			outBytes, err := cmd.CombinedOutput()
			out := string(outBytes)
			if err != nil {
				t.Fatalf("E2E_KEEP_STACK=1 release-verify.sh failed: %v\n%s", err, out)
			}

			for _, want := range []string{
				"web-e2e.sh: E2E_KEEP_STACK=1, retained stacks:",
				"  morning: http://host.docker.internal:",
				"  Fake model: http://host.docker.internal:",
				"web-e2e.sh: Manual cleanup for this run",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("stdout missing %q:\n%s", want, out)
				}
			}
			if got := strings.Count(out, "web-e2e.sh: E2E_KEEP_STACK=1, retained stacks:"); got != tc.wantEnvFileCount {
				t.Fatalf("expected retained stacks header %d times (once per attempt), got %d:\n%s", tc.wantEnvFileCount, got, out)
			}
			if got := strings.Count(out, "web-e2e.sh: Manual cleanup for this run"); got != tc.wantEnvFileCount {
				t.Fatalf("expected manual cleanup header %d times (once per attempt), got %d:\n%s", tc.wantEnvFileCount, got, out)
			}

			envFiles := map[string]struct{}{}
			for line := range strings.SplitSeq(out, "\n") {
				fields := strings.Fields(line)
				for i := 0; i+1 < len(fields); i++ {
					if fields[i] == "--env-file" {
						envFiles[fields[i+1]] = struct{}{}
					}
				}
			}
			if len(envFiles) != tc.wantEnvFileCount {
				t.Fatalf("expected %d distinct --env-file paths in stdout, got %d (%v):\n%s",
					tc.wantEnvFileCount, len(envFiles), envFiles, out)
			}

			repoReal, err := filepath.EvalSymlinks(repo)
			if err != nil {
				t.Fatal(err)
			}
			persistentPrefix := filepath.Join(repoReal, "bin", "e2e", "release-verify-")
			hasSQLite := false
			hasPostgres := false
			hasRetrySQLite := false
			for path := range envFiles {
				if !strings.HasPrefix(path, persistentPrefix) {
					t.Fatalf("--env-file %q is not under persistent directory prefix %q", path, persistentPrefix)
				}
				if got := strings.Count(out, "parameters saved in "+path+")"); got != 1 {
					t.Fatalf("expected manual cleanup for %s to appear once, got %d:\n%s", path, got, out)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("referenced --env-file %q is not readable after exit 0: %v", path, err)
				}
				content := string(raw)
				switch filepath.Base(path) {
				case "e2e-sqlite.env":
					hasSQLite = true
					if !strings.Contains(content, "E2E_DATABASE=sqlite\n") {
						t.Fatalf("expected sqlite env content in %s, got:\n%s", path, content)
					}
				case "e2e-postgres.env":
					hasPostgres = true
					if !strings.Contains(content, "E2E_DATABASE=postgres\n") {
						t.Fatalf("expected postgres env content in %s, got:\n%s", path, content)
					}
				case "e2e-sqlite-retry1.env":
					hasRetrySQLite = true
					if !strings.Contains(content, "E2E_DATABASE=sqlite\n") {
						t.Fatalf("expected sqlite retry env content in %s, got:\n%s", path, content)
					}
				default:
					t.Fatalf("unexpected --env-file basename: %s", path)
				}
			}
			if !hasSQLite || !hasPostgres || hasRetrySQLite != tc.wantRetrySuffix {
				t.Fatalf("unexpected env file set: sqlite=%v postgres=%v retrySQLite=%v (want retry=%v)",
					hasSQLite, hasPostgres, hasRetrySQLite, tc.wantRetrySuffix)
			}

			gotSentinel, err := os.ReadFile(lastRunEnv)
			if err != nil || string(gotSentinel) != sentinel {
				t.Fatalf("bin/e2e/last-run.env was modified: got=%q err=%v", string(gotSentinel), err)
			}

			wantShort := strings.TrimSpace(runGitOutput(t, repo, "rev-parse", "--short", "HEAD"))
			receiptBytes, err := os.ReadFile(filepath.Join(repo, ".local", "release-receipts", wantShort+".txt"))
			if err != nil {
				t.Fatalf("read receipt: %v\n%s", err, out)
			}
			if !strings.Contains(string(receiptBytes), tc.wantRetriesHeader) {
				t.Fatalf("receipt missing %q:\n%s", tc.wantRetriesHeader, string(receiptBytes))
			}

			dockerLogBytes, err := os.ReadFile(dockerLog)
			if err != nil {
				t.Fatalf("read docker log: %v", err)
			}
			if strings.Contains(string(dockerLogBytes), " down -v") || strings.Contains(string(dockerLogBytes), "image rm") {
				t.Fatalf("E2E_KEEP_STACK=1 must not tear down stacks or remove image:\n%s", string(dockerLogBytes))
			}
		})
	}
}

func TestReleaseVerifyRetryPreservesAttempt1Artifacts(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	steps := []struct {
		name   string
		envVar string
	}{
		{name: "e2e-sqlite", envVar: "E2E_ARTIFACT_DIR"},
		{name: "shell-checks", envVar: "SHELL_CHECKS_ARTIFACT_DIR"},
	}

	for _, st := range steps {
		t.Run(st.name+"_retry_fail_keeps_both", func(t *testing.T) {
			t.Parallel()

			f := setupReleaseVerifyFixture(t)
			dirsLog := filepath.Join(f.stateDir, "artifact-dirs.log")
			hook := f.writeHook(t, "artifacts-fail-"+st.name+".sh", `#!/usr/bin/env bash
set -eu
if [ "$1" = "`+st.name+`" ]; then
  count_file="`+f.stateDir+`/count"
  cnt=0
  if [ -f "$count_file" ]; then cnt="$(cat "$count_file")"; fi
  cnt=$((cnt + 1))
  printf '%s\n' "$cnt" > "$count_file"
  dir="${`+st.envVar+`:?}"
  mkdir -p "$dir"
  printf 'attempt-%s\n' "$cnt" > "$dir/artifact-$cnt.txt"
  printf '%s\n' "$dir" >> "`+dirsLog+`"
  exit 6
fi
exit 0
`)

			code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook})
			if code != 1 {
				t.Fatalf("expected exit 1 on persistent failure, got %d:\n%s", code, out)
			}
			rawDirs, err := os.ReadFile(dirsLog)
			if err != nil {
				t.Fatalf("read artifact dirs log: %v\n%s", err, out)
			}
			dirs := strings.Split(strings.TrimSpace(string(rawDirs)), "\n")
			if len(dirs) != 2 {
				t.Fatalf("expected 2 artifact dirs recorded, got %v", dirs)
			}
			if dirs[0] == dirs[1] {
				t.Fatalf("attempt1 and retry1 must use separate artifact directories, both used %q", dirs[0])
			}
			if _, err := os.Stat(filepath.Join(dirs[0], "artifact-1.txt")); err != nil {
				t.Fatalf("attempt1 artifact was not preserved at %s: %v", dirs[0], err)
			}
			if _, err := os.Stat(filepath.Join(dirs[1], "artifact-2.txt")); err != nil {
				t.Fatalf("retry1 artifact was not preserved at %s: %v", dirs[1], err)
			}
		})

		t.Run(st.name+"_retry_pass_cleans_both", func(t *testing.T) {
			t.Parallel()

			f := setupReleaseVerifyFixture(t)
			dirsLog := filepath.Join(f.stateDir, "artifact-dirs.log")
			hook := f.writeHook(t, "artifacts-pass-"+st.name+".sh", `#!/usr/bin/env bash
set -eu
if [ "$1" = "`+st.name+`" ]; then
  count_file="`+f.stateDir+`/count"
  cnt=0
  if [ -f "$count_file" ]; then cnt="$(cat "$count_file")"; fi
  cnt=$((cnt + 1))
  printf '%s\n' "$cnt" > "$count_file"
  dir="${`+st.envVar+`:?}"
  mkdir -p "$dir"
  printf 'attempt-%s\n' "$cnt" > "$dir/artifact-$cnt.txt"
  printf '%s\n' "$dir" >> "`+dirsLog+`"
  if [ "$cnt" -eq 1 ]; then
    exit 6
  fi
fi
exit 0
`)

			code, out := f.run(t, []string{"RV_STEP_HOOK=" + hook})
			if code != 0 {
				t.Fatalf("expected exit 0 when retry passes, got %d:\n%s", code, out)
			}
			rawDirs, err := os.ReadFile(dirsLog)
			if err != nil {
				t.Fatalf("read artifact dirs log: %v\n%s", err, out)
			}
			dirs := strings.Split(strings.TrimSpace(string(rawDirs)), "\n")
			if len(dirs) != 2 {
				t.Fatalf("expected 2 artifact dirs recorded, got %v", dirs)
			}
			if dirs[0] == dirs[1] {
				t.Fatalf("attempt1 and retry1 must use separate artifact directories, both used %q", dirs[0])
			}
			for _, dir := range dirs {
				if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected artifact dir %s to be cleaned after retry succeeded, stat err=%v", dir, err)
				}
			}
		})
	}
}

func runGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for file %s", path)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestWebE2EBuildOnlyAndStateFile(t *testing.T) {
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
	deployDir := filepath.Join(repo, "deploy")
	fakeBin := filepath.Join(work, "bin")
	stateDir := filepath.Join(work, "state")
	for _, dir := range []string{scriptsDir, deployDir, fakeBin, stateDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"web-e2e.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(deployDir, "compose.yaml"), []byte("services:\n  morning:\n    image: test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployDir, ".env.example"), []byte("MORNING_ADMIN_KEY=fixture\nMORNING_PUBLIC_URL=\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	buildLog := filepath.Join(stateDir, "build.log")
	buildStub := `#!/usr/bin/env bash
set -eu
printf 'skip_web=%s args=%s\n' "${MORNING_BUILD_SKIP_WEB:-0}" "$*" >> "` + buildLog + `"
exit 0
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "build.sh"), []byte(buildStub), 0o755); err != nil {
		t.Fatal(err)
	}

	dockerLog := filepath.Join(stateDir, "docker.log")
	builtImages := filepath.Join(stateDir, "images")
	fakeDocker := `#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "` + dockerLog + `"
case "${1:-}" in
  version)
    echo arm64
    ;;
  compose)
    if [ "${2:-}" = version ]; then
      echo "Docker Compose version v2.0.0"
      exit 0
    fi
    if printf '%s\n' "$*" | grep -Fq ' config '; then
      url=""
      if [ -f .env ]; then
        url="$(sed -n 's/^MORNING_PUBLIC_URL=//p' .env | tail -n 1)"
      fi
      printf '{"services":{"morning":{"environment":{"MORNING_PUBLIC_URL":"%s"}}}}\n' "$url"
      exit 0
    fi
    exit 0
    ;;
  build)
    while [ "$#" -gt 0 ]; do
      if [ "$1" = "-t" ]; then
        shift
        printf '%s\n' "$1" >> "` + builtImages + `"
      fi
      shift
    done
    exit 0
    ;;
  image)
    if [ "${2:-}" = inspect ]; then
      if [ -f "` + builtImages + `" ] && grep -Fxq "$3" "` + builtImages + `"; then
        exit 0
      fi
      exit 1
    fi
    exit 0
    ;;
  network)
    echo "172.17.0.1"
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGo := `#!/usr/bin/env bash
set -eu
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    mkdir -p "$(dirname "$1")"
    printf '#!/bin/sh\nexit 0\n' > "$1"
    chmod +x "$1"
  fi
  shift
done
exit 0
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")

	runE2E := func(extraEnv []string, args ...string) (int, string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "/bin/bash", append([]string{"scripts/web-e2e.sh"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(append([]string(nil), os.Environ()...),
			"PATH="+fakeBin+":"+os.Getenv("PATH"),
			"TMPDIR="+work,
		)
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("run web-e2e.sh %v: %v", args, err)
		return -1, ""
	}

	code, out := runE2E([]string{"E2E_BUILD_STATE="}, "--build-only")
	if code != 2 {
		t.Fatalf("--build-only without E2E_BUILD_STATE exit=%d, want 2\n%s", code, out)
	}

	buildState := filepath.Join(stateDir, "e2e-build")
	code, out = runE2E([]string{"E2E_BUILD_STATE=" + buildState, "MORNING_BUILD_SKIP_WEB=1"}, "--build-only")
	if code != 0 {
		t.Fatalf("--build-only exit=%d, want 0\n%s", code, out)
	}
	stateRaw, err := os.ReadFile(buildState)
	if err != nil {
		t.Fatalf("read E2E_BUILD_STATE: %v", err)
	}
	stateLines := strings.Split(strings.TrimSpace(string(stateRaw)), "\n")
	if len(stateLines) != 2 || !strings.HasPrefix(stateLines[0], "morning-e2e:") || stateLines[1] != "linux/arm64" {
		t.Fatalf("unexpected E2E_BUILD_STATE content: %q", string(stateRaw))
	}
	buildLogRaw, err := os.ReadFile(buildLog)
	if err != nil || !strings.Contains(string(buildLogRaw), "skip_web=1 args=linux arm64") {
		t.Fatalf("expected build.sh to inherit MORNING_BUILD_SKIP_WEB=1, got %q (err=%v)", string(buildLogRaw), err)
	}
	if _, err := os.Stat(filepath.Join(repo, "bin", "e2e", "last-run.env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--build-only must not write bin/e2e/last-run.env")
	}

	dockerBefore, _ := os.ReadFile(dockerLog)
	code, out = runE2E([]string{"E2E_BUILD_STATE=" + buildState}, "--build-only")
	if code != 0 {
		t.Fatalf("idempotent second --build-only exit=%d, want 0\n%s", code, out)
	}
	buildLogAfter, _ := os.ReadFile(buildLog)
	if string(buildLogAfter) != string(buildLogRaw) {
		t.Fatalf("idempotent --build-only re-ran build.sh:\n%s", string(buildLogAfter))
	}
	dockerAfter, _ := os.ReadFile(dockerLog)
	if strings.Contains(string(dockerAfter[len(dockerBefore):]), "build --platform") {
		t.Fatalf("idempotent --build-only re-ran docker build:\n%s", string(dockerAfter[len(dockerBefore):]))
	}

	customStateFile := filepath.Join(stateDir, "isolated", "sqlite.env")
	dockerBefore, _ = os.ReadFile(dockerLog)
	code, out = runE2E([]string{
		"E2E_BUILD_STATE=" + buildState,
		"E2E_STATE_FILE=" + customStateFile,
		"E2E_ARTIFACT_DIR=" + filepath.Join(stateDir, "artifacts"),
	})
	if code != 0 {
		t.Fatalf("shared-image E2E run with E2E_STATE_FILE exit=%d, want 0\n%s", code, out)
	}
	if _, err := os.Stat(customStateFile); err != nil {
		t.Fatalf("expected isolated E2E_STATE_FILE %s to be written: %v", customStateFile, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "bin", "e2e", "last-run.env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("E2E_STATE_FILE override must not write default bin/e2e/last-run.env")
	}
	buildLogFinal, _ := os.ReadFile(buildLog)
	if string(buildLogFinal) != string(buildLogRaw) {
		t.Fatalf("SHARED_IMAGE=1 run must not invoke build.sh:\n%s", string(buildLogFinal))
	}
	dockerFinal, _ := os.ReadFile(dockerLog)
	if strings.Contains(string(dockerFinal[len(dockerBefore):]), "build --platform") {
		t.Fatalf("SHARED_IMAGE=1 run must not invoke docker build:\n%s", string(dockerFinal[len(dockerBefore):]))
	}
}
