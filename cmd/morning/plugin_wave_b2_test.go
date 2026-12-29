package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morningcli/platform"
)

func TestWaveB2CLIPackVersionsAndSwitch(t *testing.T) {
	noVerDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(noVerDir, "plugin.json"), []byte(`{
		"name": "pack-demo",
		"description": "Missing version",
		"ui": { "pages": [{ "id": "main", "title": "Main", "entry": "index.html" }] }
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noVerDir, "index.html"), []byte("<h1>Hi</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runPluginPack(t.Context(), pluginPackOptions{Dir: noVerDir, Out: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("pack without version should fail with version error, got: %v", err)
	}

	validDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(validDir, "plugin.json"), []byte(`{
		"name": "pack-demo",
		"version": "1.2.3",
		"description": "Packable demo plugin",
		"engines": { "morning": ">=0.9.0" },
		"ui": { "pages": [{ "id": "main", "title": "Main", "entry": "index.html" }] }
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(validDir, "index.html"), []byte("<h1>Pack 1.2.3</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	tgzRes, err := runPluginPack(t.Context(), pluginPackOptions{
		Dir:       validDir,
		Out:       outDir,
		BaseURL:   "https://cdn.example/releases/",
		Changelog: "First release",
	})
	if err != nil {
		t.Fatalf("runPluginPack(tar.gz): %v", err)
	}
	if tgzRes.Format != "tar.gz" || !strings.HasSuffix(tgzRes.File, "pack-demo-1.2.3.tar.gz") || !strings.HasPrefix(tgzRes.Integrity, "sha256-") {
		t.Fatalf("unexpected tar.gz pack result: %+v", tgzRes)
	}
	rawTgz, err := os.ReadFile(tgzRes.File)
	if err != nil {
		t.Fatalf("read packed tar.gz: %v", err)
	}
	if got := plugin.ComputeSRI256(rawTgz); got != tgzRes.Integrity {
		t.Fatalf("SRI mismatch: got %q want %q", got, tgzRes.Integrity)
	}
	manifestDoc := plugin.ReleaseManifestV1{
		SchemaVersion: 1,
		Name:          tgzRes.Name,
		Channels:      map[string]string{"latest": tgzRes.Version},
		Versions:      []plugin.ReleaseManifestVersion{tgzRes.ManifestEntry},
	}
	manifestBytes, err := json.Marshal(manifestDoc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plugin.ParseReleaseManifestV1(manifestBytes, "https://cdn.example/manifest.json"); err != nil {
		t.Fatalf("manifestEntry failed Release Manifest v1 validation: %v", err)
	}

	zipRes, err := runPluginPack(t.Context(), pluginPackOptions{
		Dir:    validDir,
		Format: "zip",
		Out:    outDir,
	})
	if err != nil || zipRes.Format != "zip" || !strings.HasSuffix(zipRes.File, "pack-demo-1.2.3.zip") {
		t.Fatalf("runPluginPack(zip): %+v err=%v", zipRes, err)
	}

	inPlaceFirst, err := runPluginPack(t.Context(), pluginPackOptions{
		Dir: validDir,
		Out: validDir,
	})
	if err != nil {
		t.Fatalf("first in-place pack: %v", err)
	}
	inPlaceSecond, err := runPluginPack(t.Context(), pluginPackOptions{
		Dir: validDir,
		Out: validDir,
	})
	if err != nil {
		t.Fatalf("second in-place pack: %v", err)
	}
	if inPlaceFirst.Integrity != inPlaceSecond.Integrity || inPlaceFirst.Size != inPlaceSecond.Size {
		t.Fatalf("consecutive in-place pack included previous archive: first=%+v second=%+v", inPlaceFirst, inPlaceSecond)
	}

	customFile := filepath.Join(t.TempDir(), "dist", "morning-plugin-telegram-v0.0.1.tar.gz")
	customFileRes, err := runPluginPack(t.Context(), pluginPackOptions{
		Dir: validDir,
		Out: customFile,
	})
	if err != nil || customFileRes.File != customFile {
		t.Fatalf("pack --out full file path failed: res=%+v err=%v", customFileRes, err)
	}
	if _, err := os.Stat(customFile); err != nil {
		t.Fatalf("custom output archive missing at %s: %v", customFile, err)
	}

	trailingDir := filepath.Join(t.TempDir(), "out-dir") + string(filepath.Separator)
	trailingDirRes, err := runPluginPack(t.Context(), pluginPackOptions{
		Dir: validDir,
		Out: trailingDir,
	})
	if err != nil || !strings.HasSuffix(trailingDirRes.File, filepath.Join("out-dir", "pack-demo-1.2.3.tar.gz")) {
		t.Fatalf("pack --out trailing slash dir failed: res=%+v err=%v", trailingDirRes, err)
	}

	var lastMethod, lastPath string
	var lastBody jsontext.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.Path
		if r.Body != nil {
			var raw bytes.Buffer
			_, _ = raw.ReadFrom(r.Body)
			lastBody = jsontext.Value(raw.Bytes())
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/plugins/pack-demo/versions":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"name":"pack-demo","sourceKind":"http","sourceSpec":"https://cdn.example/manifest.json","currentVersion":"1.2.3","pinned":false,"channels":{"latest":"1.2.3"},"versions":[{"version":"1.2.3","current":true}]}}`))
		case "/api/v1/plugins/pack-demo/switch-version":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"name":"pack-demo","dryRun":true,"switched":false,"toVersion":"1.0.0","target":"1.0.0","sourceSpec":"https://cdn.example/manifest.json#1.0.0","revision":"1.0.0","digest":"abc","approvalRequired":false}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	connect := func() (*platform.Client, error) {
		return platform.New(srv.URL, "test-token")
	}

	cmd := pluginCommands(connect)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"versions", "pack-demo"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("plugin versions failed: %v (out=%s)", err, out.String())
	}
	if lastMethod != http.MethodGet || lastPath != "/api/v1/plugins/pack-demo/versions" || !strings.Contains(out.String(), `"currentVersion": "1.2.3"`) {
		t.Fatalf("unexpected versions output: method=%s path=%s out=%s", lastMethod, lastPath, out.String())
	}

	out.Reset()
	cmd2 := pluginCommands(connect)
	cmd2.SetOut(&out)
	cmd2.SetErr(&out)
	cmd2.SetArgs([]string{"switch", "pack-demo", "1.0.0", "--dry-run"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("plugin switch --dry-run failed: %v (out=%s)", err, out.String())
	}
	if lastMethod != http.MethodPost || lastPath != "/api/v1/plugins/pack-demo/switch-version" || !strings.Contains(string(lastBody), `"dryRun":true`) || !strings.Contains(string(lastBody), `"target":"1.0.0"`) {
		t.Fatalf("unexpected switch request: method=%s path=%s body=%s out=%s", lastMethod, lastPath, string(lastBody), out.String())
	}
}
