package main

import (
	"os"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/txtar"
)

func TestNativeOwners(t *testing.T) {
	archive, err := txtar.ParseFile("testdata/owners.txtar")
	if err != nil {
		t.Fatal(err)
	}
	files, err := txtar.FS(archive)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, files); err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, dir, owners, desktop+"/...")
}
