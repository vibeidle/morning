package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNeutralWorkspaceAndHostDispatch(t *testing.T) {
	root := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("plugins/third/plugin.json", `{"name":"third","tools":{"run":{}}}`)
	write("internal/desktop/uri.go", `package desktop; func resolveURI(name string) bool { return name=="third.run" }`)
	write("internal/morning/db/workspace_rows.go", `package db; const path="/data/third/items.data"`)
	write("internal/script/prompt.go", `package script; const prompt="Discover third.run for the report"`)
	err := checkPackagePolicy(root)
	for _, want := range []string{"uri.go:1", "workspace_rows.go:1", "prompt.go:1", "third.run", "belongs to"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %s in %v", want, err)
		}
	}
	write("internal/desktop/uri.go", `package desktop; func resolveURI(name string) bool { return name!="" }`)
	write("internal/morning/db/workspace_rows.go", `package db; const query="select json_extract(record,'$.in_progress'), jsonb_extract_path(r,'ok')"`)
	write("internal/script/prompt.go", "package script\n// Discover third.run for the report.\nconst prompt=\"search_tools\"")
	write("internal/script/sample_test.go", `package script; const method="third.run"`)
	write("internal/morning/testdata/test.go", `package example; const method="third.run"`)
	if err := checkPackagePolicy(root); err != nil {
		t.Fatal(err)
	}
}

func TestPackagePolicyEmptyPluginsAndDesktopHostFiles(t *testing.T) {
	write := func(root, name, data string) {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}

	emptyRoot := t.TempDir()
	write(emptyRoot, "plugins/builtin.go", "package plugins\n")
	write(emptyRoot, "internal/morning/db/rows.go", `package db; const value = ""`)
	write(emptyRoot, "internal/script/prompt.go", `package script; const prompt = "hello"`)
	write(emptyRoot, "internal/desktop/dispatch.go", `package desktop; func dispatchLabel() string { return "preview" }`)
	if err := checkPackagePolicy(emptyRoot); err != nil {
		t.Fatalf("empty plugin set should pass, got: %v", err)
	}

	noFuncRoot := t.TempDir()
	write(noFuncRoot, "plugins/third/plugin.json", `{"name":"third","tools":{}}`)
	write(noFuncRoot, "internal/morning/db/rows.go", `package db; const ok = "unrelated"; const bad = "/data/third/items.data"`)
	write(noFuncRoot, "internal/script/prompt.go", `package script; const ok = "hello"`)
	write(noFuncRoot, "internal/desktop/dispatch.go", `package desktop; func dispatchPlugin() string { return "third" }`)
	write(noFuncRoot, "internal/desktop/routes.go", `package desktop; func helper() string { return "third" }`)
	write(noFuncRoot, "internal/desktop/workspace_page.go", `package desktop; func helper() string { return "third" }`)
	err := checkPackagePolicy(noFuncRoot)
	if err == nil {
		t.Fatal("expected violations for package name and pool path")
	}
	for _, want := range []string{"rows.go:1", "dispatch.go:1"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %s in error, got: %v", want, err)
		}
	}
	for _, unwanted := range []string{"routes.go", "workspace_page.go", "prompt.go"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected diagnostic for %s in error: %v", unwanted, err)
		}
	}
}
