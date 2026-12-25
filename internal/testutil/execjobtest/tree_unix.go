//go:build darwin || linux

package execjobtest

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func Script(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func FIFO(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "barrier")
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func Until(t *testing.T, check func() bool, failure string) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !check() {
		select {
		case <-tick.C:
		case <-timer.C:
			t.Fatal(failure)
		}
	}
}

func Tree(t *testing.T) (argv []string, ready func() int) {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")
	barrier := FIFO(t, dir)
	child := Script(t, dir, "grandchild", "trap '' TERM\nprintf '%s\\n' \"$$\" > \"$1\"\nread -r unused < \"$2\"\n")
	parent := Script(t, dir, "parent", "trap 'exit 0' TERM\n\"$1\" \"$2\" \"$3\" &\nwait\n")
	readPID := func() int {
		data, _ := os.ReadFile(pidFile)
		if !strings.HasSuffix(string(data), "\n") {
			return 0
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return pid
	}
	t.Cleanup(func() {
		if pid := readPID(); pid > 0 && Alive(pid) {
			_ = unix.Kill(pid, unix.SIGKILL)
		}
	})
	return []string{parent, child, pidFile, barrier}, func() int {
		t.Helper()
		var pid int
		Until(t, func() bool { pid = readPID(); return pid > 0 && Alive(pid) }, "grandchild did not reach its barrier")
		return pid
	}
}

func Gone(t *testing.T, pid int) {
	t.Helper()
	Until(t, func() bool { return !Alive(pid) }, "grandchild still alive after job stop: "+strconv.Itoa(pid))
}

func Alive(pid int) bool {
	if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
		return false
	}
	return !zombie(pid)
}
