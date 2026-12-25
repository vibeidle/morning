package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// The shard subcommand runs one package's top-level tests as several go test processes over disjoint sets
// and writes one go test -json stream, so that skips summarizes the package as if it had run in one process:
//
//	go run ./scripts/test-runner shard -n <count> <package> <go test flag>...
//
// It lists the tests with the given flags plus -list, deals them round-robin into at most count sets, and runs
// each set concurrently with the given flags plus an anchored -run pattern. Every process keeps the flags, so the
// timeout and per-test events are unchanged. Each process has its own process-wide state, such as mygo's shared
// text system that keeps its Testers serial within one process.
//
// The merged stream keeps every test and output event of every process, in process order, and replaces the
// processes' package start and result events with one start and one result whose Elapsed is the whole wall time.
// The result fails, and the exit code is 1, when any process fails or when the top-level tests that ran do not
// equal the listed tests, each exactly once. When listing fails (a build failure) or finds no tests, the package
// runs once unsharded, and its stream and exit code pass through unchanged.

// goCommand runs go with args, writing stdout and stderr to out, and returns the exit code (-1 when go does not start).
type goCommand func(ctx context.Context, args []string, out io.Writer) int

// listedName matches the lines -list prints for tests, examples and fuzz targets; benchmarks do not run without -bench.
var listedName = regexp.MustCompile(`^(Test|Example|Fuzz)[^\s]*$`)

// runShard parses the shard command line and runs the package with the go command on PATH.
func runShard(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("shard", flag.ContinueOnError)
	flags.SetOutput(stderr)
	count := flags.Int("n", 0, "number of processes")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if *count < 1 || flags.NArg() < 1 || !slices.Contains(flags.Args()[1:], "-json") {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	return shardPackage(context.Background(), execGo, *count, flags.Arg(0), flags.Args()[1:], stdout, time.Now)
}

// execGo runs the go command on PATH in the current directory with the inherited environment.
func execGo(ctx context.Context, args []string, out io.Writer) int {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	if err != nil {
		fmt.Fprintf(out, "test-runner shard: %v\n", err)
		return -1
	}
	return 0
}

// shardResult is one process's combined output and exit code.
type shardResult struct {
	output []byte
	status int
}

// shardPackage lists, partitions, runs and merges one package; now times the whole run.
func shardPackage(ctx context.Context, goCmd goCommand, count int, pkg string, goFlags []string, w io.Writer, now func() time.Time) int {
	start := now()
	var listing bytes.Buffer
	listArgs := append(append([]string{"test"}, goFlags...), "-list", ".", pkg)
	if goCmd(ctx, listArgs, &listing) != 0 {
		return runUnsharded(ctx, goCmd, pkg, goFlags, w)
	}
	listed := listedTests(listing.Bytes(), pkg)
	if len(listed) == 0 {
		return runUnsharded(ctx, goCmd, pkg, goFlags, w)
	}
	shards := partitionTests(listed, count)
	results := make([]shardResult, len(shards))
	var wg sync.WaitGroup
	for i, names := range shards {
		wg.Go(func() {
			var out bytes.Buffer
			args := append(append([]string{"test"}, goFlags...), "-run", runPattern(names), pkg)
			results[i] = shardResult{status: goCmd(ctx, args, &out)}
			results[i].output = out.Bytes()
		})
	}
	wg.Wait()
	return mergeShards(w, pkg, listed, results, now().Sub(start))
}

// runUnsharded runs the package in one process and passes its stream through, as without sharding.
func runUnsharded(ctx context.Context, goCmd goCommand, pkg string, goFlags []string, w io.Writer) int {
	return goCmd(ctx, append(append([]string{"test"}, goFlags...), pkg), w)
}

// listedTests reads the names that go test -json -list printed for pkg, in listing order.
func listedTests(log []byte, pkg string) []string {
	var names []string
	for line := range bytes.Lines(log) {
		var event goTestEvent
		if json.Unmarshal(line, &event) != nil || event.Action != "output" || event.Package != pkg || event.Test != "" {
			continue
		}
		if name := strings.TrimSpace(event.Output); listedName.MatchString(name) {
			names = append(names, name)
		}
	}
	return names
}

// partitionTests deals names round-robin into at most count non-empty sets, so tests of one file spread across processes.
func partitionTests(names []string, count int) [][]string {
	shards := make([][]string, min(count, len(names)))
	for i, name := range names {
		shards[i%len(shards)] = append(shards[i%len(shards)], name)
	}
	return shards
}

// runPattern is a -run pattern that selects exactly the named top-level tests; names never contain '/'.
func runPattern(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

// shardEvent is a go test -json event written by the merge.
type shardEvent struct {
	Time    time.Time `json:"Time"`
	Action  string    `json:"Action"`
	Package string    `json:"Package"`
	Output  string    `json:"Output,omitempty"`
	Elapsed float64   `json:"Elapsed,omitempty"`
}

// mergeShards writes the processes' streams as one package stream and returns the exit code.
// Coverage errors come first in the package's output, so the summary's bounded detail keeps them.
func mergeShards(w io.Writer, pkg string, listed []string, results []shardResult, elapsed time.Duration) int {
	failed := false
	ran := make(map[string]int)
	var kept bytes.Buffer
	for _, result := range results {
		failed = failed || result.status != 0
		for line := range bytes.Lines(result.output) {
			var event goTestEvent
			if json.Unmarshal(line, &event) == nil && event.Package == pkg {
				if event.Test == "" && (event.Action == "start" || event.Action == "pass" || event.Action == "fail" || event.Action == "skip") {
					// The merge writes the package's start and result once; a failed process already exited nonzero.
					continue
				}
				if event.Action == "run" && !strings.Contains(event.Test, "/") {
					ran[event.Test]++
				}
			}
			kept.Write(line)
			if !bytes.HasSuffix(line, []byte("\n")) {
				kept.WriteByte('\n')
			}
		}
	}
	problems := shardCoverage(listed, ran)
	bw := bufio.NewWriter(w)
	defer bw.Flush()
	encoder := json.NewEncoder(bw)
	emit := func(action, output string, elapsed float64) {
		_ = encoder.Encode(shardEvent{Time: time.Now(), Action: action, Package: pkg, Output: output, Elapsed: elapsed})
	}
	emit("start", "", 0)
	for _, problem := range problems {
		emit("output", "test-runner shard: "+problem+"\n", 0)
	}
	_, _ = bw.Write(kept.Bytes())
	if failed || len(problems) > 0 {
		emit("fail", "", elapsed.Seconds())
		return exitFailure
	}
	emit("pass", "", elapsed.Seconds())
	return exitOK
}

// shardCoverage compares the top-level tests that ran with the listed tests: each must run exactly once, nothing else may run.
// Tests after a process stopped, such as on a timeout, are reported as not run beside that process's own failure.
func shardCoverage(listed []string, ran map[string]int) []string {
	var missing, repeated, unlisted []string
	for _, name := range listed {
		switch n := ran[name]; {
		case n == 0:
			missing = append(missing, name)
		case n > 1:
			repeated = append(repeated, name)
		}
	}
	for name := range ran {
		if !slices.Contains(listed, name) {
			unlisted = append(unlisted, name)
		}
	}
	slices.Sort(unlisted)
	var problems []string
	add := func(what string, names []string) {
		if len(names) > 0 {
			problems = append(problems, fmt.Sprintf("%d %s: %s", len(names), what, strings.Join(names, ", ")))
		}
	}
	add("listed tests did not run", missing)
	add("tests ran more than once", repeated)
	add("tests ran but were not listed", unlisted)
	return problems
}
