package main

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"
)

// runContracts checks committed inputs without generating files or running tests.
func runContracts(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("contracts", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "repository containing the specifications and resources")
	verifyScript := flags.Bool("verify-script", false, "print the release verification script for the offline selftest")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: test-runner contracts [-root directory] [-verify-script]")
		return exitUsage
	}
	if *verifyScript {
		workflow, err := readReleaseWorkflow(filepath.Join(*root, ".github/workflows/release.yml"))
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
		script, err := releaseVerifyScript(workflow)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
		fmt.Fprint(stdout, script)
		return exitOK
	}
	checks := []struct {
		name, file string
		check      func(string) error
	}{
		{"optional reason enums", applicationSpec, checkOptionalReasonSchemas},
		{"conflict responses", applicationSpec, checkRunConflictResponseSchemas},
		{"contact resources", applicationSpec, checkContactGroupRespSchema},
		{"query parameters", applicationSpec, checkProcessingQuerySchema},
		{"message arrays", applicationSpec, checkMessageSchemas},
		{"operation responses", applicationSpec, checkResponseSchemasBelongToTheirOperations},
		{"required read fields", applicationSpec + " / " + channelSpec, checkReadContractRequiredFields},
		{"message pagination", applicationSpec + " / " + channelSpec, checkMessagePaginationSpecification},
		{"nullable updates", applicationSpec, checkNullableRequestSchemas},
		{"names and categories", applicationSpec, checkOpenAPINamingAndCategories},
		{"OpenAPI hygiene and Swag annotations", applicationSpec + " / " + channelSpec, checkOpenAPIHygiene},
		{"pagination envelopes", applicationSpec, checkPaginationEnvelopeSpecification},
		{"host resource routes and fields", applicationSpec, checkHostResourceContract},
		{"Channel standard tool parity", channelSpec, checkChannelStandardToolsParity},
		{"workspace and package policy ownership", "production Go", checkPackagePolicy},
		{"service peer isolation (C-DEP-05)", "internal/morning/service", checkServicePeerImports},
		{"foundation package reachability", "pkg / internal/base", checkNoOrphanFoundationPackages},
		{"package-level error constructors (C-ERR-04/13)", "internal / pkg", checkNoPackageLevelErrorConstructors},
		{"model and DTO anonymous struct embedding", "internal / pkg", checkNoAnonymousStructEmbedding},
		{"service SQL dialect isolation", "internal/morning/service", checkNoDialectInServices},
		{"persisted model time normalization and tags", "internal/morning", checkPersistedModelTimeAndTags},
		{"error text comparisons (C-ERR-04)", "production Go", checkNoErrorTextComparison},
		{"package naming and forbidden directories", "production Go", checkPackageNamingAndForbiddenDirs},
		{"package doc comments", "production Go", checkPackageDocComments},
		{"database model and transaction invariants", "internal", checkDatabaseInvariants},
		{"no clause.Locking dialect branch", "internal/**/db", checkNoLockingDialectBranch},
		{"configuration package invariants", "conf", checkConfInvariants},
		{"shared ID contract", "internal/base/model / pkg/id", checkSharedIDContract},
		{"Bash 3.2 script compatibility", "scripts/*.sh", checkBash32Compat},
		{"structured error log fields (C-ERR-11)", "production Go", checkNoRawErrorLogField},
		{"runtime file permissions (0755/0644)", "production Go", checkRuntimeFilePermissions},
		{"morning 2.0 OpenAPI invariants", applicationSpec, checkMorning20OpenAPIContract},
		{"upgrade environment calls", "scripts/upgrade", checkUpgradeEnvCalls},
		{"operation documentation and sensitive fields", applicationSpec, checkOperationDocumentation},
		{"subsessions", channelSpec, checkChannelSubsessions},
		{"Scalar distribution", "internal/base/scalar", checkScalarDistribution},
		{"release policy", ".github/workflows/release.yml", checkReleaseWorkflow},
		{"repository language", "tracked files", checkRepositoryLanguage},
		{"README parity", "README.md / README.zh-CN.md", checkReadmeParity},
		{"markdown links", "tracked Markdown", checkMarkdownLinks},
		{"comment paths", "source comments", checkCommentPaths},
	}
	result := exitOK
	for _, c := range checks {
		if err := c.check(*root); err != nil {
			fmt.Fprintf(stderr, "%s: %s: %v\n", c.file, c.name, err)
			result = exitFailure
		}
	}
	if result == exitOK {
		fmt.Fprintln(stdout, "Static contracts: OpenAPI, Channel, Scalar, release workflow, architecture contracts, repository language and comment paths OK")
	}
	return result
}
