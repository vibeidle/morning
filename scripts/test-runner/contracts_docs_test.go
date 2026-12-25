package main

import (
	"strings"
	"testing"
)

func TestCheckReadmeParity(t *testing.T) {
	t.Parallel()
	good := t.TempDir()
	writeArchFiles(t, good, map[string]string{
		"README.md":       "# Title\n\n| A | B |\n| --- | --- |\n\n```sh\necho hi\n```\n",
		"README.zh-CN.md": "# 标题\n\n| 甲 | 乙 |\n| --- | --- |\n\n```sh\necho hi\n```\n",
	})
	if err := checkReadmeParity(good); err != nil {
		t.Fatalf("matching READMEs failed: %v", err)
	}

	lineCount := t.TempDir()
	writeArchFiles(t, lineCount, map[string]string{
		"README.md":       "# Title\n\nBody\n",
		"README.zh-CN.md": "# 标题\n",
	})
	if err := checkReadmeParity(lineCount); err == nil || !strings.Contains(err.Error(), "identical line counts") {
		t.Fatalf("expected line count mismatch, got %v", err)
	}

	structure := t.TempDir()
	writeArchFiles(t, structure, map[string]string{
		"README.md":       "# Title\n\n## Section\n| A | B |\n",
		"README.zh-CN.md": "# 标题\n\n### 小节\n| 甲 | 乙 | 丙 |\n",
	})
	err := checkReadmeParity(structure)
	if err == nil {
		t.Fatal("expected structural mismatch")
	}
	for _, want := range []string{"line 3:", "line 4:"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
}

func TestCheckMarkdownLinksTracked(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"docs/target.md": "# Target\n",
		"docs/guide.md": `# Guide

Valid [target](target.md#section), [dir](../docs/), [ext](https://example.com/a), [mail](mailto:a@example.com), [anchor](#guide).
Inline code ` + "`[ignored](missing.md#L12)`" + ` and ` + "`[ignored](.local/notes.md)`" + ` are skipped.

` + "```markdown" + `
[fenced](missing.md#L99)
[fenced-local](../.local/secret.md)
` + "```" + `

Bad line link: [line](target.md#L42)
Bad local link: [notes](../.local/private.md)
Bad missing link: [gone](missing.md)
`,
	})
	tracked := []string{"docs/target.md", "docs/guide.md"}
	err := checkMarkdownLinksTracked(root, tracked)
	if err == nil {
		t.Fatal("expected markdown link violations")
	}
	for _, want := range []string{
		"docs/guide.md:11:",
		"docs/guide.md:12:",
		"docs/guide.md:13:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{":3:", ":4:", ":7:", ":8:"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Fatalf("unexpected violation at %s in:\n%v", unwanted, err)
		}
	}
}
