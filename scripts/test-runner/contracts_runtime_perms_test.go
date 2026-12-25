package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckRuntimeFilePermissions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/update/release/main.go", "package main\nimport \"os\"\nfunc f(){ _ = os.WriteFile(\"k\", nil, 0600) }\n")
	write("internal/desktop/good.go", "package desktop\nimport \"os\"\nfunc f(){ _ = os.MkdirAll(\"d\", 0755); _ = os.WriteFile(\"f\", nil, 0644) }\n")
	if err := checkRuntimeFilePermissions(root); err != nil {
		t.Fatalf("allowed files failed: %v", err)
	}
	write("internal/morning/bad.go", "package morning\nimport \"os\"\nfunc f(){ _ = os.WriteFile(\"f\", nil, 0o600); _ = os.MkdirAll(\"d\", 0700) }\n")
	err := checkRuntimeFilePermissions(root)
	if err == nil || !strings.Contains(err.Error(), "internal/morning/bad.go") || !strings.Contains(err.Error(), "0o600") || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("expected restrictive permission findings, got: %v", err)
	}
}

func TestCheckMorning20OpenAPIContract(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	specPath := filepath.Join(root, applicationSpec)
	if err := os.MkdirAll(filepath.Dir(specPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, []byte(`{"paths":{"/api/v1/views/plugin/{name}/{sha}":{}},"components":{"schemas":{"http.PluginResp":{"properties":{"name":{}}}}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkMorning20OpenAPIContract(root); err != nil {
		t.Fatalf("clean spec failed: %v", err)
	}
	if err := os.WriteFile(specPath, []byte(`{"paths":{"/api/v1/plugin-views":{}},"components":{"schemas":{"http.PluginResp":{"properties":{"execution":{},"surfaces":{}}}}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	err := checkMorning20OpenAPIContract(root)
	if err == nil || !strings.Contains(err.Error(), "/api/v1/plugin-views") || !strings.Contains(err.Error(), "execution") || !strings.Contains(err.Error(), "surfaces") {
		t.Fatalf("expected OpenAPI regression findings, got: %v", err)
	}
}
