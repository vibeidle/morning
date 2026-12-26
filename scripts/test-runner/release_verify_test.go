package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type releaseVerifyFixture struct {
	work      string
	repo      string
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
	tmpDir := filepath.Join(work, "tmp")
	for _, dir := range []string{scriptsDir, fakeBin, tmpDir} {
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

	for _, stub := range []string{"check.sh", "test.sh", "web-check.sh", "web-e2e.sh", "shell-checks.sh", "release-selftest.sh"} {
		body := "#!/usr/bin/env bash\nset -eu\n"
		if stub == "release-selftest.sh" {
			body += `if [ -n "${RV_MIDRUN_HOOK:-}" ] && [ -x "$RV_MIDRUN_HOOK" ]; then "$RV_MIDRUN_HOOK"; fi` + "\n"
		}
		body += "exit 0\n"
		if err := os.WriteFile(filepath.Join(scriptsDir, stub), []byte(body), 0o755); err != nil {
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
exit 0
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", "scripts")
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
		fakeBin:   fakeBin,
		dockerLog: dockerLog,
		goLog:     goLog,
		baseEnv:   baseEnv,
	}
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

	code, out := f.run(t, nil, "--plan")
	if code != 0 {
		t.Fatalf("release-verify.sh --plan exit=%d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "[1/10]") || !strings.Contains(out, "[10/10]") {
		t.Fatalf("plan output missing expected steps:\n%s", out)
	}
	if !strings.Contains(out, "E2E_BUILD_STATE=<work>/e2e-build") {
		t.Fatalf("plan output missing placeholder E2E_BUILD_STATE:\n%s", out)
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
	if code == 0 {
		t.Fatalf("release-verify.sh succeeded despite HEAD drifting mid-run:\n%s", out)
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
	if code == 0 {
		t.Fatalf("release-verify.sh succeeded despite working tree becoming dirty mid-run:\n%s", out)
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
	for _, step := range []string{"static: exit=0", "unit: exit=0", "integration: exit=0", "race-core: exit=0", "load: exit=0", "web: exit=0", "e2e-sqlite: exit=0", "e2e-postgres: exit=0", "shell-checks: exit=0", "release-selftest: exit=0"} {
		if !strings.Contains(receipt, step) {
			t.Fatalf("receipt missing step %q:\n%s", step, receipt)
		}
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
