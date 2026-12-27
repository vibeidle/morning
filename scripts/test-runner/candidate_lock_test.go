package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func isolatedGitEnv(extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+2+len(extra))
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIT_CONFIG_GLOBAL=") || strings.HasPrefix(entry, "GIT_CONFIG_NOSYSTEM=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	return append(env, extra...)
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = isolatedGitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func TestGitConfigIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	tmp := t.TempDir()
	globalCfg := filepath.Join(tmp, "gitconfig")
	const cfgContent = "[core]\n\tfsmonitor = true\n\tuntrackedCache = true\n[init]\n\tdefaultBranch = host-global-branch\n"
	if err := os.WriteFile(globalCfg, []byte(cfgContent), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalCfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")

	headBytes, err := os.ReadFile(filepath.Join(repo, ".git", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(headBytes), "host-global-branch") {
		t.Fatalf("runGit leaked global init.defaultBranch into temp repo HEAD: %q", strings.TrimSpace(string(headBytes)))
	}

	gotFSMonitor, err := gitOutput(repo, "config", "--get", "core.fsmonitor")
	if err != nil {
		t.Fatalf("gitOutput config core.fsmonitor: %v", err)
	}
	if strings.TrimSpace(string(gotFSMonitor)) != "false" {
		t.Fatalf("gitOutput core.fsmonitor = %q, want false", strings.TrimSpace(string(gotFSMonitor)))
	}

	gotUntracked, err := gitOutput(repo, "config", "--get", "core.untrackedcache")
	if err != nil {
		t.Fatalf("gitOutput config core.untrackedcache: %v", err)
	}
	if strings.TrimSpace(string(gotUntracked)) != "false" {
		t.Fatalf("gitOutput core.untrackedcache = %q, want false", strings.TrimSpace(string(gotUntracked)))
	}
}

func TestCandidateLockWorktreeScope(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	lockScript, err := filepath.Abs("../candidate-lock.sh")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	wtA := filepath.Join(tmp, "wt-a")
	wtB := filepath.Join(tmp, "wt-b")
	if err := os.MkdirAll(wtA, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, wtA, "init", "-q")
	runGit(t, wtA, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "--allow-empty", "-m", "init")
	runGit(t, wtA, "worktree", "add", "-q", "-b", "wt-b", wtB)

	holder := exec.CommandContext(t.Context(), "bash", "-c", `
		set -eu
		ROOT="$1"
		. "$2"
		candidate_lock_init
		trap candidate_lock_release EXIT
		candidate_lock_acquire
		echo LOCKED
		read -r _
	`, "_", wtA, lockScript)
	holder.Dir = wtA
	holder.Env = isolatedGitEnv()
	holderIn, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	holderOut, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var holderErr bytes.Buffer
	holder.Stderr = &holderErr
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = holderIn.Close()
		_ = holder.Wait()
	})

	line, err := bufio.NewReader(holderOut).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LOCKED" {
		t.Fatalf("holder did not acquire lock: line=%q err=%v stderr=%s", line, err, holderErr.String())
	}

	crossStart := time.Now()
	cross := exec.CommandContext(t.Context(), "bash", "-c", `
		set -eu
		ROOT="$1"
		. "$2"
		candidate_lock_init
		candidate_lock_wait "$ROOT"
	`, "_", wtB, lockScript)
	cross.Dir = wtB
	cross.Env = isolatedGitEnv()
	if out, err := cross.CombinedOutput(); err != nil {
		t.Fatalf("cross-worktree scoped wait failed: %v\n%s", err, out)
	}
	if elapsed := time.Since(crossStart); elapsed > 500*time.Millisecond {
		t.Fatalf("cross-worktree scoped wait took %s, expected immediate return", elapsed)
	}

	startWaiter := func(dir, script string) (*exec.Cmd, *bytes.Buffer, <-chan error) {
		cmd := exec.CommandContext(t.Context(), "bash", "-c", script, "_", dir, lockScript)
		cmd.Dir = dir
		cmd.Env = isolatedGitEnv()
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		return cmd, &buf, done
	}

	_, sameBuf, sameDone := startWaiter(wtA, `
		set -eu
		ROOT="$1"
		. "$2"
		candidate_lock_init
		candidate_lock_wait "$ROOT"
	`)
	_, globalBuf, globalDone := startWaiter(wtB, `
		set -eu
		ROOT="$1"
		. "$2"
		candidate_lock_init
		candidate_lock_wait
	`)

	select {
	case err := <-sameDone:
		t.Fatalf("same-worktree scoped wait returned while lock was held: err=%v output=%s", err, sameBuf.String())
	case err := <-globalDone:
		t.Fatalf("cross-worktree global wait returned while lock was held: err=%v output=%s", err, globalBuf.String())
	case <-time.After(250 * time.Millisecond):
	}

	_, _ = holderIn.Write([]byte("release\n"))
	_ = holderIn.Close()
	if err := holder.Wait(); err != nil {
		t.Fatalf("holder exit: %v\n%s", err, holderErr.String())
	}

	for name, ch := range map[string]<-chan error{"same-worktree": sameDone, "cross-worktree-global": globalDone} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("%s waiter failed after release: %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s waiter did not exit after lock release", name)
		}
	}
	if !strings.Contains(sameBuf.String(), "candidate lock: waiting for worktree=") {
		t.Fatalf("same-worktree waiter did not emit waiting notice: %s", sameBuf.String())
	}
	if !strings.Contains(globalBuf.String(), "candidate lock: waiting for worktree=") {
		t.Fatalf("cross-worktree global waiter did not emit waiting notice: %s", globalBuf.String())
	}
}

func TestPrPostgresPrecheckAndFlags(t *testing.T) {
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
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "--allow-empty", "-m", "fixture")

	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staticSentinel := filepath.Join(work, "static-ran")
	checkStub := "#!/usr/bin/env bash\ntouch \"" + staticSentinel + "\"\n"
	if err := os.WriteFile(filepath.Join(scriptsDir, "check.sh"), []byte(checkStub), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGo := `#!/bin/bash
case "$1" in
  build) cp "$0" "$3" ;;
  plan) printf 'pkg\tfixture/pkg\0' ;;
  integration) echo fixture/pkg ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(work, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	testenvPath := filepath.Join(scriptsDir, "testenv.sh")

	runTestSh := func(extraEnv []string, args ...string) (int, string) {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{"scripts/test.sh"}, args...)...)
		cmd.Dir = repo
		cmd.Env = isolatedGitEnv("PATH="+work+":"+os.Getenv("PATH"), "TMPDIR="+work)
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("run test.sh %v: %v", args, err)
		return -1, ""
	}

	if err := os.WriteFile(testenvPath, []byte("#!/usr/bin/env bash\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := runTestSh(nil, "pr", "HEAD", "--postgres"); code != 2 {
		t.Fatalf("pr --postgres exit=%d, want 2\n%s", code, out)
	}
	if code, out := runTestSh(nil, "pr", "HEAD", "--plan"); code != 0 {
		t.Fatalf("pr --plan exit=%d, want 0\n%s", code, out)
	} else if !strings.Contains(out, "integration-postgres:") || !strings.Contains(out, "static: bash scripts/check.sh --static-only") {
		t.Fatalf("pr --plan missing expected steps:\n%s", out)
	}

	code, out := runTestSh([]string{"MORNING_TEST_POSTGRES_DSN="}, "pr", "HEAD")
	if code != 1 {
		t.Fatalf("pr without testenv exit=%d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, `bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"`) {
		t.Fatalf("pr without testenv missing remediation hint:\n%s", out)
	}
	if _, err := os.Stat(staticSentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("static ran before PG precheck failed")
	}

	testenvMismatch := "#!/usr/bin/env bash\ncase \"$1\" in\n  env) echo \"export MORNING_TEST_POSTGRES_DSN='postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable'\" ;;\n  *) exit 1 ;;\nesac\n"
	if err := os.WriteFile(testenvPath, []byte(testenvMismatch), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out = runTestSh([]string{"MORNING_TEST_POSTGRES_DSN=postgres://wrong"}, "pr", "HEAD")
	if code != 1 {
		t.Fatalf("pr with mismatched DSN exit=%d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, `bash scripts/testenv.sh up && eval "$(bash scripts/testenv.sh env)"`) {
		t.Fatalf("pr with mismatched DSN missing remediation hint:\n%s", out)
	}
	if _, err := os.Stat(staticSentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("static ran before PG DSN mismatch precheck failed")
	}
}

func TestPrHoldsGlobalLockAgainstCandidate(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	wtA := filepath.Join(work, "wt-a")
	wtB := filepath.Join(work, "wt-b")
	fakeBin := filepath.Join(work, "bin")
	stateDir := filepath.Join(work, "state")
	tmpDir := filepath.Join(work, "tmp")
	for _, dir := range []string{filepath.Join(wtA, "scripts"), fakeBin, stateDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wtA, "scripts", name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	checkStub := `#!/usr/bin/env bash
set -eu
if [ -n "${STATIC_ENTERED_FILE:-}" ]; then
  : > "$STATIC_ENTERED_FILE"
fi
if [ -n "${STATIC_RELEASE_FILE:-}" ]; then
  while [ ! -e "$STATIC_RELEASE_FILE" ]; do
    sleep 0.05
  done
fi
`
	if err := os.WriteFile(filepath.Join(wtA, "scripts", "check.sh"), []byte(checkStub), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, stub := range []string{"web-e2e.sh", "shell-checks.sh"} {
		if err := os.WriteFile(filepath.Join(wtA, "scripts", stub), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fakeGo := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  build) cp "$0" "$3" ;;
  plan|integration|test) exit 0 ;;
  skips)
    printf 'fail: 0\nover-budget total: 0\n'
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, wtA, "init", "-q")
	runGit(t, wtA, "add", "scripts")
	runGit(t, wtA, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")
	runGit(t, wtA, "worktree", "add", "-q", "-b", "wt-b", wtB)

	baseEnv := isolatedGitEnv("PATH="+fakeBin+":"+os.Getenv("PATH"), "TMPDIR="+tmpDir)
	startTestSh := func(dir string, extraEnv []string, args ...string) (*lockedBuffer, <-chan struct{}, func() error) {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{"scripts/test.sh"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(append([]string(nil), baseEnv...), extraEnv...)
		out := &lockedBuffer{}
		cmd.Stdout = out
		cmd.Stderr = out
		if err := cmd.Start(); err != nil {
			t.Fatalf("start test.sh %v: %v", args, err)
		}
		done := make(chan struct{})
		var waitErr error
		go func() {
			waitErr = cmd.Wait()
			close(done)
		}()
		return out, done, func() error {
			<-done
			return waitErr
		}
	}

	prEntered := filepath.Join(stateDir, "pr-static-entered")
	prRelease := filepath.Join(stateDir, "pr-static-release")
	candEntered := filepath.Join(stateDir, "candidate-static-entered")

	prOut, prDone, prWait := startTestSh(wtA, []string{
		"STATIC_ENTERED_FILE=" + prEntered,
		"STATIC_RELEASE_FILE=" + prRelease,
	}, "pr", "HEAD")
	t.Cleanup(func() {
		_ = os.WriteFile(prRelease, []byte("release\n"), 0o644)
		<-prDone
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(prEntered); err == nil {
			break
		}
		select {
		case <-prDone:
			t.Fatalf("pr exited before entering static: err=%v\n%s", prWait(), prOut.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for pr to enter static:\n%s", prOut.String())
		}
		time.Sleep(25 * time.Millisecond)
	}

	for _, args := range [][]string{{"unit"}, {"dev", "HEAD"}, {"pr", "HEAD", "--plan"}} {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{"scripts/test.sh"}, args...)...)
		cmd.Dir = wtB
		cmd.Env = baseEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cross-worktree %v failed while pr held lock: %v\n%s", args, err, out)
		}
		if strings.Contains(string(out), "candidate lock: waiting for worktree=") {
			t.Fatalf("cross-worktree %v waited on pr lock:\n%s", args, out)
		}
	}

	candOut, candDone, candWait := startTestSh(wtB, []string{
		"STATIC_ENTERED_FILE=" + candEntered,
	}, "candidate", "HEAD")
	t.Cleanup(func() {
		_ = os.WriteFile(prRelease, []byte("release\n"), 0o644)
		<-candDone
	})

	waitDeadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(candEntered); err == nil {
			t.Fatalf("candidate entered static while pr held global lock:\ncandidate:\n%s\npr:\n%s", candOut.String(), prOut.String())
		}
		select {
		case <-candDone:
			t.Fatalf("candidate exited while pr held global lock: err=%v\ncandidate:\n%s\npr:\n%s", candWait(), candOut.String(), prOut.String())
		default:
		}
		if strings.Contains(candOut.String(), "candidate lock: waiting for worktree=") {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("candidate did not emit waiting notice while pr held global lock:\ncandidate:\n%s\npr:\n%s", candOut.String(), prOut.String())
		}
		time.Sleep(25 * time.Millisecond)
	}

	select {
	case <-candDone:
		t.Fatalf("candidate exited before pr was released: err=%v\n%s", candWait(), candOut.String())
	case <-time.After(250 * time.Millisecond):
	}
	if _, err := os.Stat(candEntered); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("candidate entered static before pr was released:\n%s", candOut.String())
	}

	if err := os.WriteFile(prRelease, []byte("release\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case <-prDone:
		if err := prWait(); err != nil {
			t.Fatalf("pr failed after release: %v\n%s", err, prOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for pr to finish:\n%s", prOut.String())
	}

	select {
	case <-candDone:
		if err := candWait(); err != nil {
			t.Fatalf("candidate failed after pr release: %v\n%s", err, candOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for candidate to finish after pr release:\n%s", candOut.String())
	}

	if _, err := os.Stat(candEntered); err != nil {
		t.Fatalf("candidate did not enter static after pr released lock: %v\n%s", err, candOut.String())
	}
}
