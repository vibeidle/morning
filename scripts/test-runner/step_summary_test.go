package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStepSummary(test *testing.T) {
	output, err := exec.CommandContext(test.Context(), "bash", "testdata/step-summary.sh").CombinedOutput()
	if err != nil {
		test.Fatalf("step summary: %v\n%s", err, output)
	}
}

func TestPrParallelLanesAndOrdering(t *testing.T) {
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	scriptsDir := filepath.Join(repo, "scripts")
	fakeBin := filepath.Join(work, "bin")
	eventsLog := filepath.Join(work, "events.log")
	for _, dir := range []string{scriptsDir, fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	checkStub := "#!/usr/bin/env bash\nset -eu\nprintf 'static:%s\\n' \"$*\" >> \"" + eventsLog + "\"\n[ ! -e \"" + filepath.Join(work, "fail-static") + "\" ]\n"
	if err := os.WriteFile(filepath.Join(scriptsDir, "check.sh"), []byte(checkStub), 0o755); err != nil {
		t.Fatal(err)
	}

	webStub := "#!/usr/bin/env bash\nset -eu\nprintf 'web:%s\\n' \"$*\" >> \"" + eventsLog + "\"\nif [ \"${1:-}\" = \"--test-only\" ] && [ -e \"" + filepath.Join(work, "fail-web-test") + "\" ]; then exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(scriptsDir, "web-check.sh"), []byte(webStub), 0o755); err != nil {
		t.Fatal(err)
	}

	testenvStub := `#!/usr/bin/env bash
case "${1:-}" in
  env)
    if [ "${2:-}" = "--container" ]; then
      echo "export MORNING_TEST_POSTGRES_DSN='postgres://postgres:pw@pg:5432/morning_test?sslmode=disable'"
    else
      echo "export MORNING_TEST_POSTGRES_DSN='postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable'"
    fi
    ;;
  network)
    echo "morning-fixture_default"
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(scriptsDir, "testenv.sh"), []byte(testenvStub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "testenv.Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeGo := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  build) cp "$0" "$3" ;;
  env) echo "/tmp" ;;
  plan) printf 'pkg\tfixture/pkg\0web\t1\0' ;;
  integration) echo "fixture/pkg" ;;
  test)
    if [[ " $* " == *' -short '* ]]; then
      printf 'go-unit\n' >> "` + eventsLog + `"
      echo "unit"
    else
      printf 'go-sqlite\n' >> "` + eventsLog + `"
      echo "integration-sqlite"
    fi
    ;;
  skips)
    label="$(cat "${!#}")"
    if [ "$label" = "unit" ] && [ -e "` + filepath.Join(work, "fail-hard-budget") + `" ]; then
      printf 'fail: 0\nover-budget total: 1\nhard-over-budget: 18.500s fixture/pkg TestSlow (pass)\nhard-over-budget total: 1\n'
      exit 1
    fi
    printf 'fail: 0\nover-budget total: 0\nhard-over-budget total: 0\n'
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeDocker := `#!/usr/bin/env bash
set -eu
case "${1:-}" in
  compose|image) exit 0 ;;
  run)
    printf 'go-postgres\n' >> "` + eventsLog + `"
    echo "integration-postgres"
    ;;
  *) exit 0 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", "scripts")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

	runPr := func() (int, string) {
		_ = os.Remove(eventsLog)
		cmd := exec.CommandContext(t.Context(), "bash", "scripts/test.sh", "pr", "HEAD")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"PATH="+fakeBin+":"+os.Getenv("PATH"),
			"TMPDIR="+work,
			"CI=",
			"MORNING_TEST_POSTGRES_DSN=postgres://postgres:pw@127.0.0.1:54321/morning_test?sslmode=disable",
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("run test.sh pr: %v", err)
		return -1, ""
	}

	code, out := runPr()
	if code != 0 {
		t.Fatalf("pr green run exit=%d, want 0\n%s", code, out)
	}

	eventsRaw, err := os.ReadFile(eventsLog)
	if err != nil {
		t.Fatalf("read events log: %v", err)
	}
	events := strings.Split(strings.TrimSpace(string(eventsRaw)), "\n")
	if len(events) != 6 {
		t.Fatalf("expected 6 lane/phase events, got %d: %v", len(events), events)
	}
	if events[len(events)-1] != "web:--build-only" {
		t.Fatalf("web:--build-only must run last after Phase A, got events: %v", events)
	}
	if !strings.Contains(string(eventsRaw), "web:--test-only\n") {
		t.Fatalf("missing web:--test-only in events: %s", string(eventsRaw))
	}

	summaryIdx := strings.Index(out, "Step summary (skip means uncovered, not passed):\n")
	if summaryIdx < 0 {
		t.Fatalf("missing Step summary:\n%s", out)
	}
	summary := out[summaryIdx:]
	wantOrder := []string{
		"static: exit=0",
		"unit: exit=0",
		"integration-sqlite: exit=0",
		"integration-postgres: exit=0",
		"web-test: exit=0",
		"web-build: exit=0",
	}
	lastPos := -1
	for _, token := range wantOrder {
		pos := strings.Index(summary, token)
		if pos <= lastPos {
			t.Fatalf("expected %q after index %d in deterministic summary:\n%s", token, lastPos, summary)
		}
		lastPos = pos
	}

	if err := os.WriteFile(filepath.Join(work, "fail-hard-budget"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = runPr()
	if code != 1 {
		t.Fatalf("pr hard-budget failure exit=%d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "  hard-over-budget: 18.500s fixture/pkg TestSlow (pass)\n") {
		t.Fatalf("Step summary missing hard-over-budget detail:\n%s", out)
	}
	if !strings.Contains(out, "Raw failure logs:") {
		t.Fatalf("missing Raw failure logs on failure:\n%s", out)
	}
	_ = os.Remove(filepath.Join(work, "fail-hard-budget"))

	if err := os.WriteFile(filepath.Join(work, "fail-web-test"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = runPr()
	if code != 1 {
		t.Fatalf("pr web-test failure exit=%d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "web-test: exit=1") {
		t.Fatalf("Step summary missing web-test failure:\n%s", out)
	}
}

func TestQuickInnerLoopAndWebCheckFlags(t *testing.T) {
	t.Parallel()

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	webCheck := exec.CommandContext(t.Context(), "bash", filepath.Join(repoRoot, "scripts/web-check.sh"), "--bogus")
	out, err := webCheck.CombinedOutput()
	if err == nil {
		t.Fatalf("web-check.sh --bogus succeeded, want exit 2:\n%s", out)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("web-check.sh --bogus err=%v, want exit 2:\n%s", err, out)
	}

	work := t.TempDir()
	repo := filepath.Join(work, "repo")
	scriptsDir := filepath.Join(repo, "scripts")
	pkgDir := filepath.Join(repo, "pkg", "demo")
	fakeBin := filepath.Join(work, "bin")
	goLog := filepath.Join(work, "go-args.log")
	for _, dir := range []string{scriptsDir, pkgDir, fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"test.sh", "candidate-lock.sh"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "demo.go"), []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "fixture")

	fakeGo := `#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "` + goLog + `"
case "${1:-}" in
  build) cp "$0" "$3" ;;
  test) echo "quick-go" ;;
  skips) printf 'fail: 0\nover-budget total: 0\nhard-over-budget total: 0\n' ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}

	runQuick := func(args ...string) (int, string) {
		_ = os.Remove(goLog)
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{"scripts/test.sh", "quick"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "PATH="+fakeBin+":"+os.Getenv("PATH"), "TMPDIR="+work, "CI=")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		t.Fatalf("run test.sh quick: %v", err)
		return -1, ""
	}

	code, res := runQuick("HEAD")
	if code != 0 || !strings.Contains(res, "no directly touched Go or Web files") {
		t.Fatalf("clean quick exit=%d, want 0 with no-op message:\n%s", code, res)
	}

	if err := os.WriteFile(filepath.Join(pkgDir, "demo.go"), []byte("package demo\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, res = runQuick()
	if code != 0 {
		t.Fatalf("dirty quick exit=%d, want 0:\n%s", code, res)
	}
	argsBytes, err := os.ReadFile(goLog)
	if err != nil {
		t.Fatalf("read go log: %v", err)
	}
	argsText := string(argsBytes)
	if strings.Contains(argsText, "-race") {
		t.Fatalf("quick must not run with -race:\n%s", argsText)
	}
	if !strings.Contains(argsText, "test -short -count=1") || !strings.Contains(argsText, "./pkg/demo") {
		t.Fatalf("quick did not run direct Go package:\n%s", argsText)
	}
	if !strings.Contains(argsText, "skips -budget 1 -enforce-budget=false -hard-budget 3") {
		t.Fatalf("quick did not enforce local -hard-budget 3:\n%s", argsText)
	}
}
