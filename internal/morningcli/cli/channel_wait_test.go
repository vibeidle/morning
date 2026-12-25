package cli

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/testutil"
)

func TestWaitForStatusFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	if mode := os.Getenv("MORNING_STATUS_WAIT_CHILD"); mode != "" {
		t.Cleanup(func() { t.Log("status wait cleanup ran") })
		var exited chan int
		if mode == "exit" {
			cmd := exec.CommandContext(testutil.Context(t), os.Args[0], "-test.run=^$")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited = make(chan int, 1)
			go func() {
				_ = cmd.Wait()
				exited <- cmd.ProcessState.ExitCode()
			}()
		}
		waitForStatus(t, t.TempDir(), exited, func(status *ipc.Status) bool {
			return status.Channel.State == ipc.ChannelOnline
		})
		t.Fatal("missing daemon unexpectedly ready")
	}
	for _, tc := range []struct {
		name, timeout, want string
	}{
		{"missing", "1s", "status did not satisfy the condition: context deadline exceeded"},
		{"exit", "10m", "foreground daemon exited before status satisfied the condition: 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(testutil.Context(t), os.Args[0], "-test.run=^TestWaitForStatusFailure$", "-test.v", "-test.timeout="+tc.timeout)
			cmd.Env = append(os.Environ(), "MORNING_STATUS_WAIT_CHILD="+tc.name)
			output, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.want) || !strings.Contains(string(output), "status wait cleanup ran") || strings.Contains(string(output), "panic: test timed out") {
				t.Fatalf("status wait child %s: %v\n%s", tc.name, err, output)
			}
		})
	}
}
