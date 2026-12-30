package plugin

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestRealPathManifestHiddenCharsScannedAndMetadataURLsIgnored(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifestJSON := "{\n" +
		"  \"name\": \"manifest-hidden-demo\",\n" +
		"  \"version\": \"1.0.0\",\n" +
		"  \"description\": \"Safe\u200Bdescription\",\n" +
		"  \"homepage\": \"https://homepage.example.com/demo\",\n" +
		"  \"repository\": \"https://github.com/org/manifest-hidden-demo\",\n" +
		"  \"skills\": [{\"id\": \"helper\", \"name\": \"Helper\", \"description\": \"Helper skill\", \"file\": \"skills/helper.md\"}]\n" +
		"}\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifestJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "helper.md"), []byte("# Helper\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bundle, err := ReadDirectory(dir)
	if err != nil {
		t.Fatalf("ReadDirectory: %v", err)
	}
	if _, leaked := bundle.Files["plugin.json"]; leaked {
		t.Fatalf("plugin.json must remain excluded from bundle.Files")
	}

	res := scanBundle(bundle)
	if len(res.Domains) != 0 {
		t.Fatalf("metadata URLs in plugin.json must not enter Domains, got %v", res.Domains)
	}
	var hasManifestHidden bool
	for _, f := range res.Findings {
		if f.Category == scan.CategoryExternalNetwork {
			t.Fatalf("metadata URLs in plugin.json must not trigger external_network, got %+v", f)
		}
		if f.Category == scan.CategoryHiddenChars && f.File == "plugin.json" && f.Line == 4 {
			hasManifestHidden = true
		}
	}
	if !hasManifestHidden {
		t.Fatalf("expected hidden_chars finding at plugin.json:4 via ReadDirectory -> scanBundle, got %+v", res.Findings)
	}

	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		preview, err := f.service.PreviewSource(f.ctx, dir)
		if err != nil {
			t.Fatalf("PreviewSource: %v", err)
		}
		if len(preview.Domains) != 0 {
			t.Fatalf("PreviewSource Domains = %v, want empty", preview.Domains)
		}
		foundInPreview := false
		for _, finding := range preview.Findings {
			if finding.Category == scan.CategoryHiddenChars && finding.File == "plugin.json" && finding.Line == 4 {
				foundInPreview = true
			}
		}
		if !foundInPreview {
			t.Fatalf("expected hidden_chars finding at plugin.json:4 in PreviewSource, got %+v", preview.Findings)
		}

		inlineBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "inline-hidden-demo",
				Version:     "1.0.0",
				Description: "Inline\u200Bhidden",
				Homepage:    "https://inline.example.com/docs",
				Skills:      []model.PluginSkill{{ID: "s1", Name: "S1", Description: "Skill 1", File: "skills/s1.md"}},
			},
			Files: map[string][]byte{
				"skills/s1.md": []byte("# Skill\n"),
			},
		}
		inlinePreview, err := f.service.PreviewBundle(f.ctx, inlineBundle)
		if err != nil {
			t.Fatalf("PreviewBundle: %v", err)
		}
		if slices.Contains(inlinePreview.Domains, "inline.example.com") {
			t.Fatalf("inline manifest homepage must not enter Domains, got %v", inlinePreview.Domains)
		}
		foundInline := false
		for _, finding := range inlinePreview.Findings {
			if finding.Category == scan.CategoryHiddenChars && finding.File == "plugin.json" {
				foundInline = true
			}
		}
		if !foundInline {
			t.Fatalf("expected hidden_chars finding for inline manifest in PreviewBundle, got %+v", inlinePreview.Findings)
		}
	})

	escapedDir := t.TempDir()
	escapedManifest := "{\n" +
		"  \"name\": \"manifest-escaped-demo\",\n" +
		"  \"version\": \"1.0.0\",\n" +
		"  \"description\": \"Escaped\\u200bdescription\",\n" +
		"  \"homepage\": \"https://escaped.example.com/demo\",\n" +
		"  \"skills\": [{\"id\": \"helper\", \"name\": \"Helper\", \"description\": \"Helper skill\", \"file\": \"skills/helper.md\"}]\n" +
		"}\n"
	if err := os.WriteFile(filepath.Join(escapedDir, "plugin.json"), []byte(escapedManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(escapedDir, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(escapedDir, "skills", "helper.md"), []byte("# Helper\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapedBundle, err := ReadDirectory(escapedDir)
	if err != nil {
		t.Fatalf("ReadDirectory escaped: %v", err)
	}
	escapedRes := scanBundle(escapedBundle)
	if len(escapedRes.Domains) != 0 {
		t.Fatalf("escaped manifest homepage must not enter Domains, got %v", escapedRes.Domains)
	}
	foundEscaped := false
	for _, f := range escapedRes.Findings {
		if f.Category == scan.CategoryHiddenChars && f.File == "plugin.json" && f.Line == 4 {
			foundEscaped = true
		}
	}
	if !foundEscaped {
		t.Fatalf("expected hidden_chars finding at plugin.json:4 for JSON-escaped \\u200b, got %+v", escapedRes.Findings)
	}
}
