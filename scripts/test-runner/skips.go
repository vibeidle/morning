package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// The skips subcommand only reads go test -json logs and emits locatable pass / skip / fail summaries.
// It neither runs tests nor changes plans; Bash entry points use it to list skips without parsing JSON themselves.
//
//	go run ./scripts/test-runner skips [-require-postgres] <log>
//
// Output line prefixes are fixed for entry points and manual lookup:
//
//	pass: N packages, M tests
//	skip: N
//	skip pkg <pkg> (no test files)
//	skip pkg <pkg> <test>: <reason>
//	postgres-skip pkg <pkg> <test>: <reason>
//	incomplete: <N> PostgreSQL skips while MORNING_TEST_REQUIRE_POSTGRES=1
//	fail: N
//	fail pkg <pkg> <test>: <detail>
//	raw: <line>
//
// PostgreSQL skips under -require-postgres exit with 3, indicating required coverage is incomplete;
// the summary is still emitted, and callers separately record the go test exit code.
const (
	// maxOutputLines limits retained output lines per package or test to avoid keeping full logs in memory;
	// PostgreSQL classification state is recorded separately before dropping lines and is unaffected by this display limit.
	maxOutputLines = 40
	// maxRawLines limits retained non-JSON lines; excess lines only produce a truncation notice.
	maxRawLines = 200
	// maxTextLen limits single-line and joined reason lengths so one output cannot fill the summary.
	maxTextLen = 400
)

// goTestEvent contains the go test -json event fields needed by the summary.
type goTestEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Output  string  `json:"Output"`
	Elapsed float64 `json:"Elapsed"`
}

// skipEntry is a skip record; noTestFiles and postgres classify it in the summary.
type skipEntry struct {
	pkg         string
	test        string
	reason      string
	noTestFiles bool
	postgres    bool
}

// failEntry is a failure record; detail retains output lines containing failed assertions.
type failEntry struct {
	pkg    string
	test   string
	detail string
}

// testSummary summarizes one go test -json log.
type testSummary struct {
	passedPackages int
	passedTests    int
	skips          []skipEntry
	fails          []failEntry
	raw            []string
	rawDropped     int
	postgresSkips  int
	timings        []goTestEvent
}

// runSkips generates one summary and returns an exit code; argument and file errors return 2 and 1, respectively.
// The entry point records test results using the actual go test exit code; this returns 3 only when -require-postgres
// still has PostgreSQL skips, or 1 when soft budget enforcement or -hard-budget fails.
func runSkips(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("skips", flag.ContinueOnError)
	flags.SetOutput(stderr)
	budget := flags.Float64("budget", 0, "report top-level tests over this many seconds")
	enforceBudget := flags.Bool("enforce-budget", false, "fail when a top-level test exceeds the budget")
	hardBudget := flags.Float64("hard-budget", 0, "fail when a top-level test exceeds this many seconds")
	requirePostgres := flags.Bool("require-postgres", false,
		"mark PostgreSQL skips as incomplete because MORNING_TEST_REQUIRE_POSTGRES=1 was set")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	f, err := os.Open(flags.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "test-runner: %v\n", err)
		return exitFailure
	}
	defer f.Close()
	summary, err := parseGoTestLog(f)
	if err != nil {
		fmt.Fprintf(stderr, "test-runner: %v\n", err)
		return exitFailure
	}
	summary.write(stdout, *requirePostgres)
	overBudget := false
	if *budget > 0 {
		overBudget = summary.writeBudget(stdout, *budget, *enforceBudget)
	}
	hardOverBudget := false
	if *hardBudget > 0 {
		hardOverBudget = summary.writeHardBudget(stdout, *hardBudget)
	}
	if *requirePostgres && summary.postgresSkips > 0 {
		return exitIncomplete
	}
	if (*enforceBudget && overBudget) || hardOverBudget {
		return exitFailure
	}
	return exitOK
}

// outputBuffer buffers a package's or test's output; lines retains only the first maxOutputLines lines for display,
// while postgres accumulates before lines are dropped, so skip classification does not depend on the display limit.
type outputBuffer struct {
	lines    []string
	postgres bool
}

// append retains display lines up to the limit and checks whether this output mentions PostgreSQL before dropping lines.
func (b *outputBuffer) append(output string) {
	for line := range strings.SplitSeq(strings.TrimRight(output, "\n"), "\n") {
		if mentionsPostgres(line) {
			b.postgres = true
		}
		if len(b.lines) < maxOutputLines {
			b.lines = append(b.lines, line)
		}
	}
}

// meaningful removes test framework status lines, leaving output for reasons and failed assertions.
func (b *outputBuffer) meaningful() []string {
	if b == nil {
		return nil
	}
	return meaningfulLines(b.lines)
}

// sawPostgres reports whether the package or test emitted PostgreSQL information before display buffering dropped lines.
func (b *outputBuffer) sawPostgres() bool {
	return b != nil && b.postgres
}

// parseGoTestLog decodes go test -json line by line, preserving non-JSON lines unchanged.
// output events are buffered by package and test to supply reasons and failed assertions in later skip / fail events;
// events are already ordered, so no timestamp reordering is needed.
func parseGoTestLog(r io.Reader) (*testSummary, error) {
	scanner := bufio.NewScanner(r)
	// The line limit matches individual -json event sizes to avoid truncating long race report lines into parse errors.
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	summary := &testSummary{}
	buffers := make(map[string]*outputBuffer)
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
			summary.addRaw(line)
			continue
		}
		var event goTestEvent
		if err := json.Unmarshal([]byte(trimmed), &event); err != nil {
			summary.addRaw(line)
			continue
		}
		if (event.Action == "pass" || event.Action == "fail" || event.Action == "skip") && !strings.Contains(event.Test, "/") {
			summary.timings = append(summary.timings, event)
		}
		key := event.Package + "\x00" + event.Test
		switch event.Action {
		case "output":
			if buffers[key] == nil {
				buffers[key] = &outputBuffer{}
			}
			buffers[key].append(event.Output)
		case "start":
			// Clear package buffers when packages start so reused -run filters do not retain previous output.
			delete(buffers, event.Package+"\x00")
			delete(buffers, key)
		case "run":
			// When a same-named test reruns, discard previous output and its PostgreSQL state.
			delete(buffers, key)
		case "pass":
			if event.Test == "" {
				summary.passedPackages++
			} else {
				summary.passedTests++
			}
			delete(buffers, key)
		case "skip":
			summary.addSkip(event, buffers[key])
			delete(buffers, key)
		case "fail":
			summary.addFail(event, buffers[key])
			delete(buffers, key)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	sort.Slice(summary.skips, func(i, j int) bool {
		if summary.skips[i].pkg != summary.skips[j].pkg {
			return summary.skips[i].pkg < summary.skips[j].pkg
		}
		return summary.skips[i].test < summary.skips[j].test
	})
	sort.Slice(summary.fails, func(i, j int) bool {
		if summary.fails[i].pkg != summary.fails[j].pkg {
			return summary.fails[i].pkg < summary.fails[j].pkg
		}
		return summary.fails[i].test < summary.fails[j].test
	})
	return summary, nil
}

// addSkip records a skip; package skips come from packages without test files and package-level t.Skip.
func (s *testSummary) addSkip(event goTestEvent, buffer *outputBuffer) {
	lines := buffer.meaningful()
	entry := skipEntry{pkg: event.Package, test: event.Test}
	for _, line := range lines {
		if strings.Contains(line, "[no test files]") {
			entry.noTestFiles = true
		}
	}
	// Classification uses the full reason, with truncation affecting only display; postgres segments in subtest names also identify the backend.
	entry.reason = joinTruncated(lines)
	if entry.reason == "" {
		entry.reason = "(no reason given)"
	}
	// append already examined output beyond the buffer: display keeps only the first maxOutputLines lines without affecting classification.
	entry.postgres = hasPostgresSegment(event.Test) || buffer.sawPostgres()
	if entry.postgres {
		s.postgresSkips++
	}
	s.skips = append(s.skips, entry)
}

// hasPostgresSegment checks test name paths for a postgres segment, such as TestDB/postgres or
// TestX/case/postgres; when the name identifies the backend, the skip reason need not repeat postgres.
func hasPostgresSegment(test string) bool {
	for segment := range strings.SplitSeq(test, "/") {
		if strings.EqualFold(segment, "postgres") {
			return true
		}
	}
	return false
}

// addFail records a failure; example and assertion output stay in detail, while the summary does not retain raw logs.
// Do not add a package-level fail when the package already has failed tests, avoiding duplicate failures.
func (s *testSummary) addFail(event goTestEvent, buffer *outputBuffer) {
	if event.Test == "" {
		for _, entry := range s.fails {
			if entry.pkg == event.Package && entry.test != "" {
				return
			}
		}
	}
	s.fails = append(s.fails, failEntry{
		pkg:    event.Package,
		test:   event.Test,
		detail: joinTruncated(buffer.meaningful()),
	})
}

// addRaw retains non-JSON lines such as go: downloading and compilation failures; beyond the limit, only the count is retained.
func (s *testSummary) addRaw(line string) {
	if len(s.raw) >= maxRawLines {
		s.rawDropped++
		return
	}
	s.raw = append(s.raw, truncate(strings.TrimRight(line, "\r")))
}

// write emits the summary, marking PostgreSQL skips incomplete when requirePostgres is true.
func (s *testSummary) write(w io.Writer, requirePostgres bool) {
	fmt.Fprintf(w, "pass: %d packages, %d tests\n", s.passedPackages, s.passedTests)
	fmt.Fprintf(w, "skip: %d\n", len(s.skips))
	for _, entry := range s.skips {
		switch {
		case entry.noTestFiles:
			fmt.Fprintf(w, "skip pkg %s (no test files)\n", entry.pkg)
		case entry.test == "":
			fmt.Fprintf(w, "skip pkg %s (package): %s\n", entry.pkg, entry.reason)
		case entry.postgres:
			fmt.Fprintf(w, "postgres-skip pkg %s %s: %s\n", entry.pkg, entry.test, entry.reason)
		default:
			fmt.Fprintf(w, "skip pkg %s %s: %s\n", entry.pkg, entry.test, entry.reason)
		}
	}
	if requirePostgres && s.postgresSkips > 0 {
		fmt.Fprintf(w, "incomplete: %d PostgreSQL skips while MORNING_TEST_REQUIRE_POSTGRES=1\n", s.postgresSkips)
	}
	fmt.Fprintf(w, "fail: %d\n", len(s.fails))
	for _, entry := range s.fails {
		if entry.test == "" {
			// Package-level failures have no test name: retain the package name and mark the result as package-level, such as compilation failure.
			if entry.detail == "" {
				fmt.Fprintf(w, "fail pkg %s (package): (no output)\n", entry.pkg)
				continue
			}
			fmt.Fprintf(w, "fail pkg %s (package): %s\n", entry.pkg, entry.detail)
			continue
		}
		if entry.detail == "" {
			fmt.Fprintf(w, "fail pkg %s %s: (no output)\n", entry.pkg, entry.test)
			continue
		}
		fmt.Fprintf(w, "fail pkg %s %s: %s\n", entry.pkg, entry.test, entry.detail)
	}
	if len(s.raw) == 0 && s.rawDropped == 0 {
		return
	}
	fmt.Fprintf(w, "raw: %d lines without a JSON event", len(s.raw)+s.rawDropped)
	if s.rawDropped > 0 {
		fmt.Fprintf(w, " (%d dropped)", s.rawDropped)
	}
	fmt.Fprintln(w)
	for _, line := range s.raw {
		fmt.Fprintf(w, "raw: %s\n", line)
	}
}

// mentionsPostgres checks whether an output line mentions PostgreSQL. Like meaningfulLines, it ignores
// test framework status lines so echoes such as === RUN TestDB/postgres cannot change classification by themselves.
func mentionsPostgres(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || isFrameworkStatusLine(trimmed) {
		return false
	}
	return strings.Contains(strings.ToLower(trimmed), "postgres")
}

// meaningfulLines removes the test framework's own status lines, retaining only reasons and assertion output.
func meaningfulLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || isFrameworkStatusLine(trimmed) {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

// isFrameworkStatusLine identifies go test's own status lines, which are neither reasons nor assertions.
func isFrameworkStatusLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "=== RUN") ||
		strings.HasPrefix(trimmed, "=== PAUSE") ||
		strings.HasPrefix(trimmed, "=== CONT") ||
		strings.HasPrefix(trimmed, "--- SKIP:") ||
		strings.HasPrefix(trimmed, "--- PASS:") ||
		strings.HasPrefix(trimmed, "--- FAIL:")
}

// joinTruncated joins output lines with / and limits total length so one record cannot overwhelm the summary.
func joinTruncated(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return truncate(strings.Join(lines, " / "))
}

// truncate applies a byte limit and truncates at a rune boundary, preserving a readable prefix.
func truncate(s string) string {
	if len(s) <= maxTextLen {
		return s
	}
	cut := maxTextLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// writeBudget reports top-level tests and the ten slowest packages, returning whether budgets were exceeded; it does not sum parallel test times as total elapsed time.
func (s *testSummary) writeBudget(w io.Writer, budget float64, enforce bool) bool {
	slices.SortFunc(s.timings, func(a, b goTestEvent) int { return cmp.Compare(b.Elapsed, a.Elapsed) })
	mode := "report only"
	if enforce {
		mode = "enforced"
	}
	fmt.Fprintf(w, "budget: %s, top-level tests > %.0fs\n", mode, budget)
	count := 0
	for _, event := range s.timings {
		if event.Test != "" && event.Elapsed > budget {
			fmt.Fprintf(w, "over-budget: %.3fs %s %s (%s)\n", event.Elapsed, event.Package, event.Test, event.Action)
			count++
		}
	}
	fmt.Fprintf(w, "over-budget total: %d\nslowest packages:\n", count)
	overBudget := count > 0
	count = 0
	for _, event := range s.timings {
		if event.Test == "" {
			fmt.Fprintf(w, "package-time: %.3fs %s (%s)\n", event.Elapsed, event.Package, event.Action)
			count++
			if count == 10 {
				break
			}
		}
	}
	return overBudget
}

// writeHardBudget reports top-level tests exceeding hardBudget seconds and returns whether any test violated it.
func (s *testSummary) writeHardBudget(w io.Writer, hardBudget float64) bool {
	slices.SortStableFunc(s.timings, func(a, b goTestEvent) int { return cmp.Compare(b.Elapsed, a.Elapsed) })
	count := 0
	for _, event := range s.timings {
		if event.Test != "" && event.Elapsed > hardBudget {
			fmt.Fprintf(w, "hard-over-budget: %.3fs %s %s (%s)\n", event.Elapsed, event.Package, event.Test, event.Action)
			count++
		}
	}
	fmt.Fprintf(w, "hard-over-budget total: %d\n", count)
	return count > 0
}
