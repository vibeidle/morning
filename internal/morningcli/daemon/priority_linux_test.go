package daemon

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func init() {
	if os.Getenv("MORNING_TEST_PRIORITY_CHILD") == "1" {
		runtime.LockOSThread()
	}
}

// TestLowerPriorityAllThreads reserves the child's initial OS thread so lowerPriority runs on a different thread.
func TestLowerPriorityAllThreads(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: subprocess")
	}
	t.Parallel()
	if os.Getenv("MORNING_TEST_PRIORITY_CHILD") != "1" {
		before, err := unix.Getpriority(unix.PRIO_PROCESS, os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLowerPriorityAllThreads$", "-test.v")
		cmd.Env = append(os.Environ(), "MORNING_TEST_PRIORITY_CHILD=1", "HOME="+t.TempDir(), "GORACE=atexit_sleep_ms=0")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("priority child: %v\n%s", err, output)
		} else {
			t.Logf("%s", output)
		}
		if after, err := unix.Getpriority(unix.PRIO_PROCESS, os.Getpid()); err != nil || after != before {
			t.Fatalf("parent priority changed: before=%d after=%d err=%v", before, after, err)
		}
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if unix.Gettid() == os.Getpid() {
		t.Fatal("priority test must run outside the initial thread")
	}
	before, err := unix.Getpriority(unix.PRIO_PROCESS, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := lowerPriority(); err != nil {
		t.Fatal(err)
	}
	threads, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Fatal(err)
	}
	for _, thread := range threads {
		tid, err := strconv.Atoi(thread.Name())
		if err != nil {
			t.Fatal(err)
		}
		priority, err := unix.Getpriority(unix.PRIO_PROCESS, tid)
		if err == unix.ESRCH {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if priority >= before {
			t.Errorf("thread %d nice=%d; parent nice=%d (caller=%d, process=%d)", tid, 20-priority, 20-before, unix.Gettid(), os.Getpid())
		}
	}
	t.Logf("checked %d threads; parent nice=%d (caller=%d, process=%d)", len(threads), 20-before, unix.Gettid(), os.Getpid())
}
