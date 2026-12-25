// Package main implements test-runner, selecting test packages and summarizing go test -json logs with locatable results.
//
// Usage:
//
//	go run ./scripts/test-runner plan <base>
//	go run ./scripts/test-runner plan -z <base>
//	go run ./scripts/test-runner skips [-require-postgres] <log>
//	go run ./scripts/test-runner contracts
//	go run ./scripts/test-runner body-comments [directory...]
//	golangci-lint linters --json | go run ./scripts/test-runner nolint-names
//	go run ./scripts/test-runner shard -n <count> <package> <go test flag>...
//
// Human-readable plans go to stdout with reasons for every package and extra check; -z emits NUL-delimited
// kind\tvalue records, where kind is pkg, swagger, web, integration, e2e, all, or reason.
// For e2e records, value is the browser E2E database variant (sqlite or postgres), with one same-named record per variant,
// for the execution entry point to read. Incomplete package selection still emits a conservative plan but exits nonzero.
// The skips subcommand only reads logs; it neither runs tests nor changes plan selection.
// It returns 3 when PostgreSQL skips remain under -require-postgres, so callers mark the step incomplete
// rather than successful.
// The shard subcommand runs one package's tests as several go test processes and writes one -json stream for skips.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// Exit codes match the CLI output boundary: success 0, execution failure 1, and usage error 2;
// skips also uses 3 when required PostgreSQL execution is incomplete (skips are not passes).
const (
	exitOK         = 0
	exitFailure    = 1
	exitUsage      = 2
	exitIncomplete = 3
)

const usage = "usage: test-runner plan [-z] <base>\n       test-runner skips [-require-postgres] [-budget seconds] [-enforce-budget] <go test -json log>\n       test-runner integration [-postgres]\n       test-runner contracts [-root directory] [-verify-script]\n       test-runner body-comments [directory...]\n       test-runner nolint-names\n       test-runner shard -n count <package> <go test flag>..."

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches subcommands and returns an exit code; skips does not change plan behavior or output format.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "plan":
		return runPlan(args[1:], stdout, stderr)
	case "integration":
		return runIntegration(args[1:], stdout, stderr)
	case "skips":
		return runSkips(args[1:], stdout, stderr)
	case "contracts":
		return runContracts(args[1:], stdout, stderr)
	case "body-comments":
		if err := checkGoBodyComments(args[1:]); err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
		return exitOK
	case "nolint-names":
		if len(args) != 1 {
			fmt.Fprintln(stderr, usage)
			return exitUsage
		}
		if err := checkNolintNames(os.Stdin); err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
		return exitOK
	case "shard":
		return runShard(args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
}

// runPlan executes one plan subcommand and returns an exit code; arguments are those remaining after run removes the subcommand.
func runPlan(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	nulRecords := flags.Bool("z", false, "write NUL-separated kind/value records instead of a text plan")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	base := flags.Arg(0)

	root, err := gitRoot(".")
	if err != nil {
		fmt.Fprintf(stderr, "test-runner: %v\n", err)
		return exitFailure
	}
	mergeBase, err := gitMergeBase(root, base)
	if err != nil {
		fmt.Fprintf(stderr, "test-runner: cannot resolve a merge-base for %q: %v\n", base, err)
		return exitUsage
	}
	changes, err := collectChanges(root, mergeBase)
	if err != nil {
		fmt.Fprintf(stderr, "test-runner: %v\n", err)
		return exitFailure
	}
	p, incomplete := buildPlan(root, base, mergeBase, changes)
	if *nulRecords {
		p.writeRecords(stdout)
	} else {
		p.writeText(stdout)
	}
	if incomplete {
		fmt.Fprintln(stderr, "test-runner: package selection is incomplete; the conservative plan above must not be treated as a complete selection")
		return exitFailure
	}
	return exitOK
}

// buildPlan reads the current platform's package graph, computes a plan, and reports whether selection is complete.
// A go list failure falls back to all packages and marks selection incomplete; deliberate all-package path rules, such as go.mod, remain complete.
func buildPlan(root, baseRef, mergeBase string, changes changeSet) (*plan, bool) {
	g, err := loadGraph(root)
	if err != nil {
		p := newPlan(baseRef, mergeBase, "", changes)
		p.fallbackAll("go list failed: " + err.Error())
		return p, true
	}
	p := selectPlan(g, changes, baseRef, mergeBase)
	return p, p.incomplete
}

// writeText emits a human-readable plan: changed paths, packages, extra checks, and reasons.
func (p *plan) writeText(w io.Writer) {
	fmt.Fprintf(w, "base %s (merge-base of %s and HEAD)\n", shortSHA(p.mergeBase), p.baseRef)
	fmt.Fprintf(w, "changed paths: %d\n", len(p.changed))
	for _, file := range p.changed {
		line := "  " + file
		if sources := p.sources[file]; len(sources) > 0 {
			line += " (" + strings.Join(sources, ", ") + ")"
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintln(w)

	switch {
	case p.all:
		fmt.Fprintln(w, "go packages: all packages in the module (the consumer runs go test ./...)")
		fmt.Fprintf(w, "  why: %s\n", p.allWhy)
	case len(p.packages) == 0:
		fmt.Fprintln(w, "go packages: none")
	default:
		fmt.Fprintf(w, "go packages (%d):\n", len(p.packages))
		for _, importPath := range p.packages {
			line := "  " + p.relative(importPath)
			if p.noTests[importPath] {
				line += " (no test files)"
			}
			if why := p.pkgWhy[importPath]; why != "" {
				line += " — " + why
			}
			fmt.Fprintln(w, line)
		}
	}

	checks := p.checkList()
	if len(checks) == 0 {
		fmt.Fprintln(w, "additional checks: none")
	} else {
		fmt.Fprintln(w, "additional checks:")
		for _, name := range checks {
			fmt.Fprintf(w, "  %s — %s\n", name, p.checkWhy[name])
		}
	}
	// List E2E variants separately: database or sync path changes add a PostgreSQL variant, distinct from ordinary web checks.
	if len(p.e2e) == 0 {
		fmt.Fprintln(w, "E2E database variants: none")
	} else {
		fmt.Fprintf(w, "E2E database variants: %s\n", strings.Join(p.e2e, ", "))
	}

	var notes []string
	if p.postgres {
		notes = append(notes, "persistence: database and sync changes need a temporary PostgreSQL instance (dev --postgres); production inputs also append the PostgreSQL browser E2E variant (candidate)")
	}
	if p.manual {
		notes = append(notes, "manual: documentation and template changes need a content and link check")
	}
	if len(notes) > 0 {
		fmt.Fprintln(w, "notes:")
		for _, note := range notes {
			fmt.Fprintf(w, "  - %s\n", note)
		}
	}
}

// writeRecords emits NUL-delimited kind\tvalue records.
// An all record suppresses pkg records; they represent ./... and an explicit package list, respectively.
func (p *plan) writeRecords(w io.Writer) {
	write := func(kind, value string) {
		fmt.Fprintf(w, "%s\t%s\x00", kind, value)
	}
	if p.all {
		write("all", "1")
	} else {
		for _, importPath := range p.packages {
			write("pkg", importPath)
		}
	}
	for _, name := range p.checkList() {
		write(name, "1")
	}
	// Each e2e record is a database variant; executors run container E2E once per variant.
	for _, variant := range p.e2e {
		write("e2e", variant)
	}
	for _, reason := range p.sortedReasons() {
		if p.all && reason.scope == "pkg" {
			continue
		}
		write("reason", reason.scope+" "+reason.subject+": "+reason.text)
	}
}

// checkList returns extra check names in a fixed order.
func (p *plan) checkList() []string {
	var checks []string
	if p.swagger {
		checks = append(checks, "swagger")
	}
	if p.web {
		checks = append(checks, "web")
	}
	if p.integration {
		checks = append(checks, "integration")
	}
	return checks
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
