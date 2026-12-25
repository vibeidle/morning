package main

import (
	"strings"
	"testing"
)

func TestUnusedNolintNames(t *testing.T) {
	const source = `package sample
const Example = "//nolint:staticcheck // literal"
/* //nolint:forbidgo // block comment */
//lint:ignore SA1000 Synthetic example.
//nolint:forbidigo // The gate checks usage separately.
//nolint:forbidigo, staticcheck // Mixed list.
const Other = 1 //nolint:forbidgo // Typo.
`
	failures := unusedNolintNames("sample.go", []byte(source), map[string]bool{"forbidigo": true})
	if len(failures) != 2 {
		t.Fatalf("want two unused names, got %v", failures)
	}
	for index, want := range []string{`sample.go:6:1: remove unused //nolint name "staticcheck"`, `sample.go:7:17: remove unused //nolint name "forbidgo"`} {
		if !strings.Contains(failures[index].Error(), want) {
			t.Errorf("want diagnostic containing %q, got %v", want, failures[index])
		}
	}
}
