package main

import (
	"os/exec"
	"testing"
)

func TestStepSummary(test *testing.T) {
	output, err := exec.CommandContext(test.Context(), "bash", "testdata/step-summary.sh").CombinedOutput()
	if err != nil {
		test.Fatalf("step summary: %v\n%s", err, output)
	}
}
