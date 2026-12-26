package main

import (
	"slices"
	"strings"
)

// effect is a path rule's additional effect on the plan.
// all means falling back to all packages; packages lists literal supplemental targets, and prefixes expands to actual packages in the current graph.
type effect struct {
	all         bool
	swagger     bool
	web         bool
	integration bool
	postgres    bool
	manual      bool
	packages    []string
	prefixes    []string
	why         string
}

// because returns a copy with an explanation so multiple rules can reuse the same targets.
func (e effect) because(why string) effect {
	e.why = why
	return e
}

// pathRule supplies inputs outside the import graph.
// Rules form a union without short-circuiting; productionOnly rules apply only outside _test.go and testdata changes.
type pathRule struct {
	match          func(string) bool
	productionOnly bool
	effect         effect
}

var (
	// postgresTargets lists inputs for both SQLite and PostgreSQL validation: database dialects and type mappings,
	// migration and query implementations, persistent models, and server sync paths that drive sync writes.
	// Test inputs retain only targeted PostgreSQL hints; production inputs also add a browser E2E variant:
	// if these changes are validated on just one dialect, failures in container delivery can only surface in
	// the test stack with the postgres profile (MORNING_DATABASE_BACKEND=postgres, migrations, and sync writes).
	// Sync boundaries: internal/morning/service/channel owns sync ingestion and writes;
	// written entities are in model, commits in db, and dialects in pkg/database, so they share one path group.
	// Client SDK and CLI sync implementations are not dialect inputs; SDK and integration scenarios cover both databases.
	postgresTargets = effect{
		postgres: true,
		why:      "database and sync paths need SQLite and PostgreSQL; only production changes append browser E2E variants",
	}

	// channelTargets lists actual packages on both sides of the Channel contract; SDK and server maintain independent DTOs and must not import each other.
	channelTargets = effect{
		swagger:     true,
		web:         true,
		integration: true,
		packages: []string{
			"internal/base/channelclient",
			"internal/morning",
			"internal/morning/http",
			"internal/morning/service/channel",
			"internal/morningcli/agentchannel",
			"internal/morningcli/integration",
		},
		prefixes: []string{"pkg/channel"},
	}

	// swaggerTargets lists packages scanned by Swag and used by documentation runtime tests.
	swaggerTargets = effect{
		swagger:  true,
		web:      true,
		packages: []string{"internal/morning/docs", "internal/morning/http"},
	}

	// integrationTargets lists integration packages that build cmd/morning at runtime.
	integrationTargets = effect{
		integration: true,
		packages:    []string{"internal/morningcli/integration"},
	}
)

// pathRules is the path table: rules are declared in order and combined by union.
var pathRules = []pathRule{
	{
		match:  hasPathPrefix("plugins/"),
		effect: effect{packages: []string{"plugins", "internal/morning", "internal/morning/service/plugin", "internal/morning/service/task", "internal/morning/service/chat", "internal/desktop"}, postgres: true, why: "built-in method assets and shared sources affect startup, execution, Automation and result cards"},
	},
	{
		match:  isOneOf("scripts/test.sh", "scripts/candidate-lock.sh", "scripts/check.sh", "scripts/fmt.sh"),
		effect: effect{why: "gate scripts do not select application packages"},
	},
	{
		match:  isOneOf("scripts/testenv.sh", "scripts/testenv.compose.yaml", "scripts/testenv.Dockerfile"),
		effect: effect{all: true, why: "PostgreSQL test middleware and container image changes must run all packages including PostgreSQL integration"},
	},
	{
		match:  isOneOf("scripts/build.sh", "scripts/web-e2e.sh", "scripts/shell-checks.sh"),
		effect: effect{web: true, why: "build, E2E, and shell-checks scripts provide the artifacts and runtime"},
	},
	{
		match:  isOneOf("scripts/release-check.sh", "scripts/release-selftest.sh"),
		effect: effect{why: "release gate scripts are verified by scripts/release-selftest.sh and do not select application packages"},
	},
	{
		match:  isOneOf("scripts/release-verify.sh"),
		effect: effect{why: "release verification script is tested by scripts/test-runner and does not select application packages"},
	},
	{
		match:  isOneOf("scripts/web-check.sh", "scripts/scalar-update.sh"),
		effect: effect{web: true, why: "these scripts build or check console assets"},
	},
	{
		match:  isOneOf("scripts/swagger-gen.sh"),
		effect: swaggerTargets.because("the generator supplies the HTTP contract and console types"),
	},
	{
		productionOnly: true,
		match: func(file string) bool {
			return strings.HasPrefix(file, "scripts/swagger-nullable/") && strings.HasSuffix(file, ".go")
		},
		effect: swaggerTargets.because("swagger-gen.sh runs this tool outside the Go import graph"),
	},
	{
		productionOnly: true,
		match: func(file string) bool {
			return strings.HasPrefix(file, "scripts/scalar-update/") && strings.HasSuffix(file, ".go")
		},
		effect: effect{web: true, why: "scalar-update.sh runs this console asset tool outside the Go import graph"},
	},
	{
		match:  isOneOf("go.mod", "go.sum", "go.work", "go.work.sum"),
		effect: effect{all: true, why: "module and toolchain inputs affect every package"},
	},
	{
		match:  hasPathPrefix(".github/workflows/"),
		effect: effect{all: true, why: "workflow changes cannot be verified by local package tests"},
	},
	{
		match:  isOneOf("docs/channel/openapi.json"),
		effect: channelTargets.because("the channel contract is verified by the SDK and the server integration, not by imports"),
	},
	{
		productionOnly: true,
		match:          hasPathPrefix("pkg/channel/", "pkg/tunnel/", "internal/base/channelclient/", "internal/morning/service/channel/"),
		effect:         channelTargets.because("the SDK and the server keep independent DTOs; compatibility is proven at run time"),
	},
	{
		productionOnly: true,
		match:          hasPathPrefix("internal/base/model/", "internal/base/http/", "pkg/errors/", "internal/morning/http/"),
		effect:         swaggerTargets.because("swag scans these packages and the generated spec feeds the console types"),
	},
	{
		match:  hasPathPrefix("internal/morning/docs/"),
		effect: swaggerTargets.because("embedded documents have runtime rendering tests"),
	},
	{
		// Runtime images, deployment Compose, and E2E stacks have no Go package owner: images package only prebuilt binaries,
		// so only browser E2E in containers can detect failures in these inputs.
		match:  matchesAny(isOneOf("Dockerfile", ".dockerignore"), hasPathPrefix("deploy/", "web/e2e/compose")),
		effect: effect{web: true, why: "the runtime image, the deployment compose and the E2E stack are only verified by the container browser E2E"},
	},
	{
		// The PostgreSQL variant's override is applied only to that variant; running only the baseline SQLite variant
		// never loads this file, so broken backend, DSN, or data directory settings cannot surface.
		match:  isOneOf("web/e2e/compose.morning.postgres.yaml"),
		effect: effect{web: true, postgres: true}.because("this override decides the database of the PostgreSQL E2E variant and is loaded only by that variant"),
	},
	{
		// Deployment Compose defines the PostgreSQL service itself, including image, healthcheck, and volumes; the PostgreSQL E2E
		// variant reuses it directly. Changes here also require that variant, or the changed input never enters the tested stack.
		match:  isOneOf("deploy/compose.yaml"),
		effect: effect{web: true, postgres: true}.because("the deployment compose defines the PostgreSQL service that the PostgreSQL E2E variant reuses"),
	},
	{
		match:  hasPathPrefix("web/", "internal/morning/webui/", "internal/base/scalar/"),
		effect: effect{web: true, why: "TypeScript sources and embedded assets are not connected by Go imports"},
	},
	{
		productionOnly: true,
		match:          hasPathPrefix("internal/morning/service/"),
		effect:         effect{web: true, why: "services are consumed through interfaces, so console effects stay outside the import graph"},
	},
	{
		productionOnly: true,
		match:          hasPathPrefix("internal/morningcli/"),
		effect:         integrationTargets.because("CLI behavior crosses process and HTTP boundaries"),
	},
	{
		// Only test-specific sources enter the browser stack; CLI projection and recovery are verified by Go integration tests.
		productionOnly: true,
		match:          hasPathPrefix("internal/morningcli/integration/testsource/"),
		effect:         effect{web: true, why: "the browser E2E stack runs testsource outside the Go import graph"},
	},
	{
		// Sync path: server sync ingestion lives in service/channel, with writes in the db and model packages above.
		match:  hasPathPrefix("pkg/database/", "internal/morning/db/", "internal/morning/model/", "internal/agent/db/", "internal/agent/model/", "internal/workflow/db/", "internal/workflow/model/", "internal/morning/service/channel/"),
		effect: postgresTargets,
	},
	{
		match:  manualOnly,
		effect: effect{manual: true, why: "content and links need a manual check; no test reads this file"},
	},
}

// hasPathPrefix matches repository-relative path prefixes.
func hasPathPrefix(prefixes ...string) func(string) bool {
	return func(file string) bool {
		for _, prefix := range prefixes {
			if strings.HasPrefix(file, prefix) {
				return true
			}
		}
		return false
	}
}

// matchesAny combines matchers and matches if any one does.
func matchesAny(matchers ...func(string) bool) func(string) bool {
	return func(file string) bool {
		for _, match := range matchers {
			if match(file) {
				return true
			}
		}
		return false
	}
}

// isOneOf matches fixed repository-relative paths.
func isOneOf(files ...string) func(string) bool {
	return func(file string) bool {
		return slices.Contains(files, file)
	}
}

// manualOnly identifies inputs requiring only manual checks: ordinary docs, root documentation, and PR/Issue templates.
func manualOnly(file string) bool {
	if strings.HasPrefix(file, "scripts/") && strings.HasSuffix(file, ".md") {
		return true
	}
	if file == ".github/pull_request_template.md" || file == ".github/ISSUE_TEMPLATE.md" || file == ".github/CONTRIBUTING.md" || file == ".github/SECURITY.md" || strings.HasPrefix(file, ".github/ISSUE_TEMPLATE/") {
		return true
	}
	if strings.HasPrefix(file, "docs/") {
		return strings.HasSuffix(file, ".md")
	}
	return isOneOf("README.md", "README.zh-CN.md", "CONTRIBUTING.md", "CHANGELOG.md", "AGENTS.md", "CLAUDE.md", "LICENSE", "NOTICE")(file)
}
