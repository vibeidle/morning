package main

import (
	"slices"
	"testing"
)

func TestIntegrationPackages(t *testing.T) {
	t.Parallel()
	const module = "example.test/project"
	const entry = module + "/pkg/database/databasetest"
	g := &graph{module: module, packages: map[string]*graphPackage{
		module + "/collector":                  {testDeps: []string{module + "/internal/morningcli/store"}},
		module + "/server":                     {testDeps: []string{entry}},
		module + "/store":                      {testDeps: []string{"database/sql", entry}},
		module + "/sync":                       {testDeps: []string{module + "/internal/morning/db/dbtest"}},
		module + "/indirect":                   {testDeps: []string{"database/sql", module + "/newhelper"}},
		module + "/unrelated":                  {testDeps: []string{"os/exec", module + "/server"}},
		module + "/newhelper":                  {prodDeps: []string{module + "/internal/morning/db/dbtest", entry}},
		module + "/internal/morning/db/dbtest": {prodDeps: []string{entry}},
	}}
	for _, tc := range []struct {
		name     string
		postgres bool
		want     []string
	}{
		{"sqlite", false, []string{module + "/collector", module + "/indirect", module + "/server", module + "/store", module + "/sync", module + "/unrelated"}},
		{"postgres", true, []string{module + "/indirect", module + "/server", module + "/store", module + "/sync"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := integrationPackages(g, tc.postgres); !slices.Equal(got, tc.want) {
				t.Fatalf("integration packages = %v, want %v", got, tc.want)
			}
		})
	}
}
