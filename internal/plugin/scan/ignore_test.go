package scan

import "testing"

func TestIsIgnoredPackagePathChecksAllSegments(t *testing.T) {
	ignored := []string{
		".git/config",
		"src/.hidden/app.js",
		"node_modules/pkg/index.js",
		"src/node_modules/a.js",
		"scratch.tmp/notes.txt",
		"dir/nested.tmp/file.ts",
		"backup~/index.html",
		"sub/editor.swp/file.js",
		"sub/editor.swo/file.js",
		"file.tmp",
		"file~",
		"file.swp",
		"file.swo",
	}
	for _, p := range ignored {
		if !IsIgnoredPackagePath(p) {
			t.Fatalf("expected path %q to be ignored", p)
		}
	}
	allowed := []string{
		"plugin.json",
		"src/index.html",
		"src/style.css",
		"assets/tmp/logo.svg",
		"src/template.ts",
	}
	for _, p := range allowed {
		if IsIgnoredPackagePath(p) {
			t.Fatalf("expected path %q not to be ignored", p)
		}
	}
}
