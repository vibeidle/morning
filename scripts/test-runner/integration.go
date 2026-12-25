package main

import (
	"flag"
	"fmt"
	"io"
	"slices"
)

// runIntegration selects packages from actual test imports without maintaining a domain package list; pure logic in mixed packages reruns with the package.
func runIntegration(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("integration", flag.ContinueOnError)
	flags.SetOutput(stderr)
	postgres := flags.Bool("postgres", false, "select tests that reach the PostgreSQL entry")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	g, err := loadGraph(".")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailure
	}
	for _, name := range integrationPackages(g, *postgres) {
		fmt.Fprintln(stdout, name)
	}
	return exitOK
}

func integrationPackages(g *graph, postgres bool) []string {
	var packages []string
	for name, pkg := range g.packages {
		for _, dep := range pkg.testDeps {
			if postgres {
				entry := g.module + "/pkg/database/databasetest"
				helper := g.packages[dep]
				// Imported helpers include their production dependencies, never their own tests.
				if dep == entry || (helper != nil && slices.Contains(helper.prodDeps, entry)) {
					packages = append(packages, name)
					break
				}
				continue
			}
			if dep == "database/sql" || dep == "os/exec" || dep == "gorm.io/gorm" ||
				dep == "github.com/jackc/pgx/v5" || (dep == g.module+"/pkg/database" || dep == g.module+"/pkg/database/databasetest") ||
				dep == g.module+"/internal/morning/db/dbtest" ||
				dep == g.module+"/internal/testutil/channeltest" ||
				dep == g.module+"/internal/morningcli/provider/providertest" || dep == g.module+"/internal/morningcli/store" ||
				dep == g.module+"/pkg/tunnel" {
				packages = append(packages, name)
				break
			}
		}
	}
	slices.Sort(packages)
	return packages
}
