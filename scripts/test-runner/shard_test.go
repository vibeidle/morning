package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const fakeShardPackage = "example.test/project/desktop"

// fakeTest is one top-level test of fakeGo's package; action is pass, fail, skip, or crash (the process stops).
type fakeTest struct {
	name, action string
	elapsed      float64
	output       string
}

// fakeGo answers go test -json for one package as the go command would: -list prints names, -run selects tests.
// The fault fields make it misbehave the way a broken partition would look from the stream.
type fakeGo struct {
	tests      []fakeTest
	buildFails bool   // every invocation fails to build
	drop       string // no -run process runs this test
	everywhere string // every -run process also runs this test
	hidden     string // runs with the first test, but -list does not print it
}

func (f *fakeGo) run(_ context.Context, args []string, out io.Writer) int {
	event := func(action, test, output string, elapsed float64) {
		data, _ := json.Marshal(map[string]any{"Action": action, "Package": fakeShardPackage, "Test": test, "Output": output, "Elapsed": elapsed})
		fmt.Fprintf(out, "%s\n", data)
	}
	event("start", "", "", 0)
	if f.buildFails {
		fmt.Fprintf(out, "# %s\ndesktop/view.go:3:1: syntax error\n", fakeShardPackage)
		event("output", "", "FAIL\t"+fakeShardPackage+" [build failed]\n", 0)
		event("fail", "", "", 0)
		return 1
	}
	if slices.Contains(args, "-list") {
		for _, test := range f.tests {
			if test.name != f.hidden {
				event("output", "", test.name+"\n", 0)
			}
		}
		event("output", "", "ok  \t"+fakeShardPackage+"\t0.1s\n", 0)
		event("pass", "", "", 0.1)
		return 0
	}
	pattern, sharded := regexp.MustCompile(".*"), false
	if i := slices.Index(args, "-run"); i >= 0 {
		pattern, sharded = regexp.MustCompile(args[i+1]), true
	}
	status := 0
	for _, test := range f.tests {
		selected := pattern.MatchString(test.name)
		if sharded {
			selected = (selected && test.name != f.drop && test.name != f.hidden) || test.name == f.everywhere ||
				(test.name == f.hidden && pattern.MatchString(f.tests[0].name))
		}
		if !selected {
			continue
		}
		event("run", test.name, "", 0)
		event("output", test.name, "=== RUN   "+test.name+"\n", 0)
		if test.output != "" {
			event("output", test.name, "    "+test.output+"\n", 0)
		}
		if test.action == "crash" {
			event("output", test.name, "panic: test timed out after 1m0s\n", 0)
			event("fail", test.name, "", test.elapsed)
			event("output", "", "FAIL\t"+fakeShardPackage+"\t60.0s\n", 0)
			event("fail", "", "", 60)
			return 1
		}
		event(test.action, test.name, "", test.elapsed)
		if test.action == "fail" {
			status = 1
		}
	}
	if status != 0 {
		event("output", "", "FAIL\n", 0)
		event("fail", "", "", 0.5)
		return status
	}
	event("output", "", "PASS\n", 0)
	event("pass", "", "", 0.5)
	return 0
}

var shardFlags = []string{"-short", "-race", "-count=1", "-json", "-timeout=60s"}

// shardRun runs fake's package as test.sh does: sharded into count processes, or in one go test process when count is 0.
// It returns the stream and the exit code.
func shardRun(t *testing.T, fake *fakeGo, count int) ([]byte, int) {
	t.Helper()
	var out bytes.Buffer
	if count == 0 {
		status := runUnsharded(t.Context(), fake.run, fakeShardPackage, shardFlags, &out)
		return out.Bytes(), status
	}
	clock := time.Unix(0, 0)
	now := func() time.Time { clock = clock.Add(2 * time.Second); return clock }
	status := shardPackage(t.Context(), fake.run, count, fakeShardPackage, shardFlags, &out, now)
	return out.Bytes(), status
}

// summarize runs skips with the unit budget, as test.sh does, and returns its output and exit code.
func summarize(t *testing.T, stream []byte) (string, int) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "unit.jsonl")
	if err := os.WriteFile(log, stream, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	status := run([]string{"skips", "-budget", "1", "-enforce-budget", log}, &out, &errOut)
	if errOut.Len() > 0 {
		t.Fatalf("skips stderr: %s", errOut.String())
	}
	return out.String(), status
}

func TestShardPartition(t *testing.T) {
	t.Parallel()
	names := []string{"TestA", "TestAB", "TestB", "Test_b", "Example", "ExampleShell", "FuzzName", "TestA2", "TestZ"}
	for count := 1; count <= len(names)+2; count++ {
		shards := partitionTests(names, count)
		if len(shards) != min(count, len(names)) {
			t.Fatalf("n=%d: %d shards", count, len(shards))
		}
		var all []string
		for i, shard := range shards {
			if len(shard) < len(names)/len(shards) || len(shard) > len(names)/len(shards)+1 {
				t.Fatalf("n=%d: shard %d has %d of %d tests", count, i, len(shard), len(names))
			}
			pattern := regexp.MustCompile(runPattern(shard))
			for _, name := range names {
				if got, want := pattern.MatchString(name), slices.Contains(shard, name); got != want {
					t.Fatalf("n=%d: pattern %s matches %s = %v", count, pattern, name, got)
				}
			}
			all = append(all, shard...)
		}
		slices.Sort(all)
		if want := slices.Sorted(slices.Values(names)); !slices.Equal(all, want) {
			t.Fatalf("n=%d: shards hold %v, want each of %v once", count, all, want)
		}
	}
}

// A sharded package reports as the same package in one process does: the same summary and exit codes,
// with one package result whose time is the whole run.
func TestShardSummary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tests []fakeTest
		want  []string
	}{
		{"passing", []fakeTest{
			{name: "TestHome", action: "pass", elapsed: 0.2},
			{name: "TestKeys", action: "pass", elapsed: 0.3},
			{name: "TestChat", action: "skip", output: "chat_test.go:12: subprocess test skipped in short mode"},
			{name: "ExampleShell", action: "pass"},
			{name: "TestRuns", action: "pass", elapsed: 0.1},
		}, []string{
			"pass: 1 packages, 4 tests",
			"skip pkg " + fakeShardPackage + " TestChat: chat_test.go:12: subprocess test skipped in short mode",
			"fail: 0",
			"over-budget total: 0",
		}},
		{"failing and over budget", []fakeTest{
			{name: "TestHome", action: "pass", elapsed: 0.2},
			{name: "TestKeys", action: "fail", elapsed: 0.3, output: "keys_test.go:40: missing \"Revoke\""},
			{name: "TestFiles", action: "pass", elapsed: 1.4},
			{name: "TestRuns", action: "skip", output: "runs_test.go:9: needs a database"},
			{name: "TestSystem", action: "pass", elapsed: 0.1},
		}, []string{
			"pass: 0 packages, 3 tests",
			"skip pkg " + fakeShardPackage + " TestRuns: runs_test.go:9: needs a database",
			"fail pkg " + fakeShardPackage + " TestKeys: keys_test.go:40: missing \"Revoke\"",
			"over-budget: 1.400s " + fakeShardPackage + " TestFiles (pass)",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGo{tests: tc.tests}
			plainStream, plainStatus := shardRun(t, fake, 0)
			plain, plainSummary := summarize(t, plainStream)
			for _, count := range []int{2, 3, 4} {
				stream, status := shardRun(t, fake, count)
				got, summaryStatus := summarize(t, stream)
				if status != plainStatus || summaryStatus != plainSummary {
					t.Fatalf("n=%d: exit %d and summary exit %d, unsharded %d and %d\n%s", count, status, summaryStatus, plainStatus, plainSummary, got)
				}
				if strings.Count(got, "package-time: ") != 1 || !strings.Contains(got, "package-time: 2.000s "+fakeShardPackage) {
					t.Fatalf("n=%d: want one package time of the whole run:\n%s", count, got)
				}
				if withoutPackageTime(got) != withoutPackageTime(plain) {
					t.Fatalf("n=%d: sharded summary\n%s\nunsharded\n%s", count, got, plain)
				}
				for _, line := range tc.want {
					if !strings.Contains(got, line+"\n") {
						t.Fatalf("n=%d: missing %q in\n%s", count, line, got)
					}
				}
			}
		})
	}
}

func withoutPackageTime(summary string) string {
	var lines []string
	for line := range strings.Lines(summary) {
		if !strings.HasPrefix(line, "package-time: ") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "")
}

// Tests that the processes did not run as listed, each once, fail the package by name.
func TestShardCoverage(t *testing.T) {
	t.Parallel()
	tests := []fakeTest{
		{name: "TestHome", action: "pass"}, {name: "TestKeys", action: "pass"},
		{name: "TestFiles", action: "pass"}, {name: "TestRuns", action: "pass"},
	}
	for _, tc := range []struct {
		name string
		fake fakeGo
		want string
	}{
		{"dropped", fakeGo{drop: "TestFiles"}, "test-runner shard: 1 listed tests did not run: TestFiles"},
		{"duplicated", fakeGo{everywhere: "TestKeys"}, "test-runner shard: 1 tests ran more than once: TestKeys"},
		{"unlisted", fakeGo{hidden: "TestRuns"}, "test-runner shard: 1 tests ran but were not listed: TestRuns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := tc.fake
			fake.tests = tests
			stream, status := shardRun(t, &fake, 2)
			got, summaryStatus := summarize(t, stream)
			if status != exitFailure || summaryStatus != exitOK {
				t.Fatalf("exit %d and summary exit %d, want %d and %d\n%s", status, summaryStatus, exitFailure, exitOK, got)
			}
			if !strings.Contains(got, "pass: 0 packages") || !strings.Contains(got, "fail pkg "+fakeShardPackage+" (package): "+tc.want) {
				t.Fatalf("want the package to fail with %q:\n%s", tc.want, got)
			}
		})
	}
	t.Run("stopped process", func(t *testing.T) {
		fake := &fakeGo{tests: append([]fakeTest{{name: "TestSystem", action: "crash", elapsed: 59}}, tests...)}
		stream, status := shardRun(t, fake, 2)
		got, summaryStatus := summarize(t, stream)
		if status != exitFailure || summaryStatus != exitFailure || !strings.Contains(got, "fail pkg "+fakeShardPackage+" TestSystem: panic: test timed out after 1m0s") {
			t.Fatalf("exit %d and summary exit %d:\n%s", status, summaryStatus, got)
		}
	})
}

// A package whose tests do not list, such as one that does not build, runs once and reports as it would unsharded.
func TestShardListingFails(t *testing.T) {
	t.Parallel()
	fake := &fakeGo{buildFails: true, tests: []fakeTest{{name: "TestHome", action: "pass"}}}
	stream, status := shardRun(t, fake, 4)
	plainStream, plainStatus := shardRun(t, fake, 0)
	if status != plainStatus || !bytes.Equal(stream, plainStream) {
		t.Fatalf("exit %d, unsharded %d; stream:\n%s\nunsharded:\n%s", status, plainStatus, stream, plainStream)
	}
	if got, _ := summarize(t, stream); status != 1 || strings.Count(got, "fail pkg ") != 1 || !strings.Contains(got, "raw: desktop/view.go:3:1: syntax error") {
		t.Fatalf("exit %d:\n%s", status, got)
	}
	var usageOut bytes.Buffer
	if code := run([]string{"shard", "-n", "4", fakeShardPackage, "-short"}, io.Discard, &usageOut); code != exitUsage {
		t.Fatalf("shard without -json: exit %d, want %d", code, exitUsage)
	}
}
