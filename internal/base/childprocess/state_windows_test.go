package childprocess

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const testStillActive = 259

func TestWindowsChildProcessHelper(t *testing.T) {
	mode := os.Getenv("MORNING_CHILDPROCESS_TEST_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "sleep":
		time.Sleep(time.Hour)
	case "crash_with_grandchild":
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		grandchild := exec.Command(exe, "-test.run=^TestWindowsChildProcessHelper$")
		grandchild.Env = append(os.Environ(), "MORNING_CHILDPROCESS_TEST_MODE=sleep")
		grandchild.Stderr = os.Stderr
		if err := grandchild.Start(); err != nil {
			os.Exit(2)
		}
		if pidFile := os.Getenv("MORNING_CHILDPROCESS_GRANDCHILD_PID"); pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(grandchild.Process.Pid)), 0o644)
		}
		_, _ = fmt.Fprintln(os.Stderr, "leader-crashed")
		os.Exit(1)
	case "breakaway_grandchild":
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		grandchild := exec.Command(exe, "-test.run=^TestWindowsChildProcessHelper$")
		grandchild.Env = append(os.Environ(), "MORNING_CHILDPROCESS_TEST_MODE=sleep")
		grandchild.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
		if err := grandchild.Start(); err != nil {
			os.Exit(3)
		}
		if pidFile := os.Getenv("MORNING_CHILDPROCESS_GRANDCHILD_PID"); pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(grandchild.Process.Pid)), 0o644)
		}
		os.Exit(0)
	}
}

func windowsProcessAlive(pid int) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return false
	}
	return code == testStillActive
}

func TestWaitKillsUnresponsiveChildAfterGrace(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestWindowsChildProcessHelper$")
	cmd.Env = append(os.Environ(), "MORNING_CHILDPROCESS_TEST_MODE=sleep")
	if err := Start(cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}
	stop := make(chan struct{})
	start := time.Now()
	close(stop)
	stopped, err := Wait(cmd, stop, 80*time.Millisecond)
	elapsed := time.Since(start)
	if !stopped || err == nil {
		t.Fatalf("Wait = (%t, %v), want (true, non-nil)", stopped, err)
	}
	if elapsed < 60*time.Millisecond || elapsed >= 3*time.Second {
		t.Fatalf("Wait elapsed = %v, want ~80ms grace before TerminateJobObject", elapsed)
	}
}

func TestWaitTerminatesGrandchildHoldingStderrOnLeaderCrash(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cmd := exec.Command(exe, "-test.run=^TestWindowsChildProcessHelper$")
	cmd.Env = append(os.Environ(),
		"MORNING_CHILDPROCESS_TEST_MODE=crash_with_grandchild",
		"MORNING_CHILDPROCESS_GRANDCHILD_PID="+pidFile,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := Start(cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}
	stop := make(chan struct{})
	done := make(chan struct {
		stopped bool
		err     error
	}, 1)
	go func() {
		stopped, waitErr := Wait(cmd, stop, time.Second)
		done <- struct {
			stopped bool
			err     error
		}{stopped: stopped, err: waitErr}
	}()
	select {
	case result := <-done:
		if result.stopped || result.err == nil {
			t.Fatalf("Wait = (%t, %v), want (false, non-nil)", result.stopped, result.err)
		}
	case <-time.After(5 * time.Second):
		close(stop)
		t.Fatal("Wait hung when crashed leader left grandchild holding stderr pipe")
	}
	if !strings.Contains(stderr.String(), "leader-crashed") {
		t.Fatalf("stderr = %q, want leader-crashed", stderr.String())
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("ReadFile(pidFile): %v", err)
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || grandchildPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && windowsProcessAlive(grandchildPID) {
		time.Sleep(20 * time.Millisecond)
	}
	if windowsProcessAlive(grandchildPID) {
		t.Fatalf("grandchild pid %d survived leader crash cleanup", grandchildPID)
	}
}

func TestJobLimitFlags(t *testing.T) {
	t.Parallel()
	if got, want := jobLimitFlags(false), uint32(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE); got != want {
		t.Fatalf("jobLimitFlags(false) = %#x, want %#x", got, want)
	}
	if got, want := jobLimitFlags(true), uint32(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE|windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK); got != want {
		t.Fatalf("jobLimitFlags(true) = %#x, want %#x", got, want)
	}
}

func TestCreateJobBreakawayFlag(t *testing.T) {
	t.Parallel()
	for _, allowBreakaway := range []bool{false, true} {
		job, err := createJob(allowBreakaway)
		if err != nil {
			t.Fatalf("createJob(%t): %v", allowBreakaway, err)
		}
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		var retLen uint32
		err = windows.QueryInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
			&retLen,
		)
		_ = windows.CloseHandle(job)
		if err != nil {
			t.Fatalf("QueryInformationJobObject(%t): %v", allowBreakaway, err)
		}
		want := jobLimitFlags(allowBreakaway)
		if info.BasicLimitInformation.LimitFlags != want {
			t.Fatalf("createJob(%t) LimitFlags = %#x, want %#x", allowBreakaway, info.BasicLimitInformation.LimitFlags, want)
		}
	}
}

func TestStartWithAllowBreakawayAllowsBreakawayGrandchild(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "breakaway-grandchild.pid")
	cmd := exec.Command(exe, "-test.run=^TestWindowsChildProcessHelper$")
	cmd.Env = append(os.Environ(),
		"MORNING_CHILDPROCESS_TEST_MODE=breakaway_grandchild",
		"MORNING_CHILDPROCESS_GRANDCHILD_PID="+pidFile,
	)
	if err := Start(cmd, WithAllowBreakaway()); err != nil {
		t.Fatalf("Start(..., WithAllowBreakaway()): %v", err)
	}
	stop := make(chan struct{})
	stopped, err := Wait(cmd, stop, time.Second)
	if stopped || err != nil {
		t.Fatalf("Wait = (%t, %v), want (false, nil)", stopped, err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("ReadFile(pidFile): %v", err)
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || grandchildPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", raw, err)
	}
	t.Cleanup(func() {
		if proc, findErr := os.FindProcess(grandchildPID); findErr == nil {
			_ = proc.Kill()
		}
	})
	if !windowsProcessAlive(grandchildPID) {
		t.Fatalf("breakaway grandchild pid %d was terminated after leader exit", grandchildPID)
	}
}
