package main

import (
	"slices"
	"strings"
	"testing"
)

func TestTemplateOnlyPlan(t *testing.T) {
	t.Parallel()
	for _, file := range []string{
		".github/pull_request_template.md",
		".github/ISSUE_TEMPLATE.md",
		".github/ISSUE_TEMPLATE/task.md",
		".github/ISSUE_TEMPLATE/bug.yml",
		"CHANGELOG.md",
		"CLAUDE.md",
		"README.zh-CN.md",
	} {
		t.Run(file, func(t *testing.T) {
			p := selectPlan(&graph{module: "example.test/project"}, changeSet{paths: []string{file}}, "main", "base")
			if !p.manual || p.incomplete || p.all || len(p.packages) != 0 || p.web || p.swagger || p.integration || len(p.e2e) != 0 {
				t.Fatalf("template-only change selected automated checks: %+v", p)
			}
		})
	}
	p := selectPlan(&graph{module: "example.test/project"}, changeSet{paths: []string{".github/unknown-input"}}, "main", "base")
	if !p.incomplete || !p.all {
		t.Fatalf("unknown input no longer falls back to an incomplete full plan: %+v", p)
	}
}

func TestBuiltinAssetPlans(t *testing.T) {
	t.Parallel()
	const module = "example.test/project"
	g := &graph{module: module, packages: map[string]*graphPackage{}}
	for _, dir := range []string{"plugins", "internal/morning", "internal/morning/service/plugin", "internal/morning/service/task", "internal/morning/service/chat", "internal/desktop"} {
		g.packages[module+"/"+dir] = &graphPackage{relDir: dir, hasTests: true}
	}
	for _, path := range []string{"plugins/sample/src/lookup.js", "plugins/sample/plugin.json"} {
		p := selectPlan(g, changeSet{paths: []string{path}}, "main", "base")
		if p.incomplete || p.all || !p.postgres {
			t.Fatalf("built-in input has no bounded both-backend plan: %+v", p)
		}
		for _, pkg := range []string{"internal/morning/service/plugin", "internal/morning/service/task", "internal/morning/service/chat", "internal/desktop"} {
			if !slices.Contains(p.packages, module+"/"+pkg) {
				t.Fatalf("%s omits %s: %+v", path, pkg, p)
			}
		}
	}
}

func TestTestenvAndGateScriptRules(t *testing.T) {
	t.Parallel()
	g := &graph{module: "example.test/project"}

	for _, file := range []string{
		"scripts/testenv.sh",
		"scripts/testenv.compose.yaml",
		"scripts/testenv.Dockerfile",
	} {
		t.Run("testenv/"+file, func(t *testing.T) {
			p := selectPlan(g, changeSet{paths: []string{file}}, "main", "base")
			if !p.all || p.incomplete {
				t.Fatalf("%s must select a complete all-package plan: %+v", file, p)
			}
		})
	}

	t.Run("shell-checks", func(t *testing.T) {
		p := selectPlan(g, changeSet{paths: []string{"scripts/shell-checks.sh"}}, "main", "base")
		if p.incomplete || p.all || !p.web || len(p.packages) != 0 {
			t.Fatalf("scripts/shell-checks.sh should select web without incomplete fallback: %+v", p)
		}
	})

	for _, file := range []string{
		"scripts/release-check.sh",
		"scripts/release-selftest.sh",
		"scripts/release-verify.sh",
	} {
		t.Run("release/"+file, func(t *testing.T) {
			p := selectPlan(g, changeSet{paths: []string{file}}, "main", "base")
			if p.incomplete || p.all || p.web || p.swagger || p.integration || len(p.packages) != 0 {
				t.Fatalf("%s should match an explicit non-package rule without incomplete fallback: %+v", file, p)
			}
			if file == "scripts/release-verify.sh" {
				if len(p.reasons) == 0 || slices.ContainsFunc(p.reasons, func(r reason) bool {
					return strings.Contains(r.text, "release-selftest.sh")
				}) {
					t.Fatalf("scripts/release-verify.sh reason must not claim release-selftest.sh verifies it: %+v", p.reasons)
				}
				if !slices.ContainsFunc(p.reasons, func(r reason) bool {
					return strings.Contains(r.text, "scripts/test-runner")
				}) {
					t.Fatalf("scripts/release-verify.sh reason should reference scripts/test-runner: %+v", p.reasons)
				}
			}
		})
	}
}
