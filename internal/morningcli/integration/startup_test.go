package integration_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/testutil"
)

func TestMorningStartupExit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	if os.Getenv("MORNING_STARTUP_EXIT_CHILD") == "1" {
		t.Cleanup(func() { t.Log("startup cleanup ran") })
		launchMorning(t, "postgres", "not a DSN", t.TempDir())
		t.Fatal("invalid database configuration unexpectedly started")
	}
	cmd := exec.CommandContext(testutil.Context(t), os.Args[0], "-test.run=^TestMorningStartupExit$", "-test.v", "-test.timeout=10m")
	cmd.Env = append(os.Environ(), "MORNING_STARTUP_EXIT_CHILD=1")
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "morning exited before becoming healthy: exit status 1") || !strings.Contains(string(output), "startup cleanup ran") || strings.Contains(string(output), "panic: test timed out") {
		t.Fatalf("startup child: %v\n%s", err, output)
	}
}
