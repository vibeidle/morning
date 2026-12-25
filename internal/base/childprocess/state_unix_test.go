//go:build darwin || linux

package childprocess

import (
	"bufio"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func startShellProcess(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "ready\n" {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		t.Fatalf("child readiness = %q, %v", line, err)
	}
	return cmd
}

func TestWaitReturnsImmediatelyAfterGracefulSIGTERM(t *testing.T) {
	t.Parallel()
	cmd := startShellProcess(t, `trap 'exit 0' TERM; echo ready; sleep 10 & wait $!`)
	stop := make(chan struct{})
	start := time.Now()
	close(stop)
	stopped, err := Wait(cmd, stop, 3*time.Second)
	elapsed := time.Since(start)
	if !stopped || err != nil {
		t.Fatalf("Wait = (%t, %v), want (true, nil)", stopped, err)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("Wait slept %v after graceful SIGTERM exit, want < 500ms", elapsed)
	}
}

func TestWaitKillsUnresponsiveChildAfterGrace(t *testing.T) {
	t.Parallel()
	cmd := startShellProcess(t, `trap '' TERM; echo ready; sleep 10`)
	stop := make(chan struct{})
	start := time.Now()
	close(stop)
	stopped, err := Wait(cmd, stop, 80*time.Millisecond)
	elapsed := time.Since(start)
	if !stopped || err == nil {
		t.Fatalf("Wait = (%t, %v), want (true, non-nil)", stopped, err)
	}
	if elapsed < 60*time.Millisecond || elapsed >= 2*time.Second {
		t.Fatalf("Wait elapsed = %v, want ~80ms grace before SIGKILL", elapsed)
	}
}

func TestApplyStartOptions(t *testing.T) {
	t.Parallel()
	if cfg := applyStartOptions(nil); cfg.allowBreakaway {
		t.Fatalf("default allowBreakaway = true, want false")
	}
	if cfg := applyStartOptions([]Option{nil, WithAllowBreakaway()}); !cfg.allowBreakaway {
		t.Fatalf("WithAllowBreakaway allowBreakaway = false, want true")
	}
}

func TestStartWithAllowBreakawayNoOpOnUnix(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("/bin/sh", "-c", `trap 'exit 0' TERM; echo ready; sleep 10 & wait $!`)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := Start(cmd, WithAllowBreakaway()); err != nil {
		t.Fatalf("Start(..., WithAllowBreakaway()): %v", err)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatalf("SysProcAttr = %+v, want Setpgid=true", cmd.SysProcAttr)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "ready\n" {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		t.Fatalf("child readiness = %q, %v", line, err)
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil || pgid != cmd.Process.Pid {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		t.Fatalf("child pgid = %d (err=%v), want pid %d", pgid, err, cmd.Process.Pid)
	}
	stop := make(chan struct{})
	close(stop)
	stopped, err := Wait(cmd, stop, 3*time.Second)
	if !stopped || err != nil {
		t.Fatalf("Wait = (%t, %v), want (true, nil)", stopped, err)
	}
}
