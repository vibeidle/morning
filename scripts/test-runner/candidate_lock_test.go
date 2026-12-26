package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func TestCandidateLockWorktreeScope(t *testing.T) {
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
	if out, err := cross.CombinedOutput(); err != nil {
		t.Fatalf("cross-worktree scoped wait failed: %v\n%s", err, out)
	}
	if elapsed := time.Since(crossStart); elapsed > 500*time.Millisecond {
		t.Fatalf("cross-worktree scoped wait took %s, expected immediate return", elapsed)
	}

	startWaiter := func(dir, script string) (*exec.Cmd, *bytes.Buffer, <-chan error) {
		cmd := exec.CommandContext(t.Context(), "bash", "-c", script, "_", dir, lockScript)
		cmd.Dir = dir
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
		cmd.Env = append(os.Environ(), "PATH="+work+":"+os.Getenv("PATH"), "TMPDIR="+work)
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
