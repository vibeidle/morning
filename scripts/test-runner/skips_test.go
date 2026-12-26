package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempGoTestLog(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.jsonl")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp log: %v", err)
	}
	return path
}

func TestRunSkipsHardBudgetDisabledPreservesLegacyOutput(t *testing.T) {
	t.Parallel()
	logPath := writeTempGoTestLog(t,
		`{"Action":"pass","Package":"example.test/pkg","Test":"TestOverSoft","Elapsed":2.5}`,
		`{"Action":"pass","Package":"example.test/pkg","Elapsed":2.6}`,
	)

	var legacyOut, zeroOut, errBuf bytes.Buffer
	if code := runSkips([]string{"-budget", "1", "-enforce-budget=false", logPath}, &legacyOut, &errBuf); code != exitOK {
		t.Fatalf("legacy runSkips exit=%d, want %d; stderr=%s", code, exitOK, errBuf.String())
	}
	if code := runSkips([]string{"-budget", "1", "-enforce-budget=false", "-hard-budget", "0", logPath}, &zeroOut, &errBuf); code != exitOK {
		t.Fatalf("hard-budget=0 runSkips exit=%d, want %d; stderr=%s", code, exitOK, errBuf.String())
	}
	if legacyOut.String() != zeroOut.String() {
		t.Fatalf("hard-budget=0 changed legacy output:\nlegacy:\n%s\nzero:\n%s", legacyOut.String(), zeroOut.String())
	}
	if strings.Contains(zeroOut.String(), "hard-over-budget") {
		t.Fatalf("hard-budget=0 must not emit hard-over-budget lines:\n%s", zeroOut.String())
	}
}

func TestRunSkipsHardBudgetPassesWithinLimitAndIgnoresSubtests(t *testing.T) {
	t.Parallel()
	logPath := writeTempGoTestLog(t,
		`{"Action":"pass","Package":"example.test/pkg","Test":"TestBoundary","Elapsed":10.0}`,
		`{"Action":"pass","Package":"example.test/pkg","Test":"TestBoundary/subtest_slow","Elapsed":15.5}`,
		`{"Action":"pass","Package":"example.test/pkg","Elapsed":15.6}`,
	)

	var out, errBuf bytes.Buffer
	code := runSkips([]string{"-budget", "5", "-enforce-budget=false", "-hard-budget", "10", logPath}, &out, &errBuf)
	if code != exitOK {
		t.Fatalf("runSkips exit=%d, want %d; out=%s stderr=%s", code, exitOK, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "hard-over-budget total: 0\n") {
		t.Fatalf("missing hard-over-budget total: 0:\n%s", out.String())
	}
	if strings.Contains(out.String(), "hard-over-budget: ") {
		t.Fatalf("unexpected hard-over-budget violation:\n%s", out.String())
	}
}

func TestRunSkipsHardBudgetFailsEvenWhenSoftBudgetNotEnforced(t *testing.T) {
	t.Parallel()
	logPath := writeTempGoTestLog(t,
		`{"Action":"pass","Package":"example.test/pkg","Test":"TestFast","Elapsed":0.5}`,
		`{"Action":"pass","Package":"example.test/pkg","Test":"TestTooSlow","Elapsed":12.345}`,
		`{"Action":"pass","Package":"example.test/pkg","Elapsed":12.9}`,
	)

	var out, errBuf bytes.Buffer
	code := runSkips([]string{"-budget", "5", "-enforce-budget=false", "-hard-budget", "10", logPath}, &out, &errBuf)
	if code != exitFailure {
		t.Fatalf("runSkips exit=%d, want %d; out=%s stderr=%s", code, exitFailure, out.String(), errBuf.String())
	}
	wantLine := "hard-over-budget: 12.345s example.test/pkg TestTooSlow (pass)\n"
	if !strings.Contains(out.String(), wantLine) {
		t.Fatalf("missing expected line %q:\n%s", wantLine, out.String())
	}
	if !strings.Contains(out.String(), "hard-over-budget total: 1\n") {
		t.Fatalf("missing hard-over-budget total: 1:\n%s", out.String())
	}
}

func TestRunSkipsRequirePostgresTakesPrecedenceOverHardBudget(t *testing.T) {
	t.Parallel()
	logPath := writeTempGoTestLog(t,
		`{"Action":"output","Package":"example.test/pkg","Test":"TestPG","Output":"postgres unavailable\n"}`,
		`{"Action":"skip","Package":"example.test/pkg","Test":"TestPG","Elapsed":12.0}`,
		`{"Action":"pass","Package":"example.test/pkg","Elapsed":12.1}`,
	)

	var out, errBuf bytes.Buffer
	code := runSkips([]string{"-require-postgres", "-hard-budget", "10", logPath}, &out, &errBuf)
	if code != exitIncomplete {
		t.Fatalf("runSkips exit=%d, want %d; out=%s stderr=%s", code, exitIncomplete, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "hard-over-budget: 12.000s example.test/pkg TestPG (skip)\n") {
		t.Fatalf("expected hard-over-budget line even on incomplete postgres run:\n%s", out.String())
	}
}
