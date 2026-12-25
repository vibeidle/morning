package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	markdownLinkPattern       = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	markdownLineNumberAnchor  = regexp.MustCompile(`#L[0-9]+`)
	markdownLocalPathFragment = regexp.MustCompile(`(?:^|/)\.local(?:/|$)`)
)

// checkReadmeParity verifies that README.md and README.zh-CN.md keep identical line counts and
// per-line structural skeletons (blank lines, heading levels, code fences, and table column counts).
func checkReadmeParity(root string) error {
	enRaw, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return err
	}
	zhRaw, err := os.ReadFile(filepath.Join(root, "README.zh-CN.md"))
	if err != nil {
		return err
	}
	enLines := strings.Split(strings.TrimSuffix(string(enRaw), "\n"), "\n")
	zhLines := strings.Split(strings.TrimSuffix(string(zhRaw), "\n"), "\n")
	if len(enLines) != len(zhLines) {
		return fmt.Errorf("README.md (%d lines) and README.zh-CN.md (%d lines) must have identical line counts", len(enLines), len(zhLines))
	}
	var problems []error
	for i := range enLines {
		enSig := readmeLineSignature(enLines[i])
		zhSig := readmeLineSignature(zhLines[i])
		if enSig != zhSig {
			problems = append(problems, fmt.Errorf("README.md vs README.zh-CN.md line %d: structural mismatch (%s vs %s)", i+1, enSig, zhSig))
		}
	}
	return errors.Join(problems...)
}

func readmeLineSignature(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "blank"
	}
	if marker, size := markdownFence(trimmed); size >= 3 {
		return fmt.Sprintf("fence:%c", marker)
	}
	if strings.HasPrefix(trimmed, "#") {
		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}
		if level <= 6 && (level == len(trimmed) || trimmed[level] == ' ' || trimmed[level] == '\t') {
			return fmt.Sprintf("h%d", level)
		}
	}
	if strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
		return fmt.Sprintf("table:%d", strings.Count(trimmed, "|"))
	}
	return "text"
}

// checkMarkdownLinks verifies tracked Markdown files contain no #L<num> links, no .local/ links,
// and no broken relative file links (ignoring code fences and inline code spans).
func checkMarkdownLinks(root string) error {
	tracked, err := gitOutput(root, "ls-files", "-z")
	if err != nil {
		return err
	}
	return checkMarkdownLinksTracked(root, splitNUL(tracked))
}

func checkMarkdownLinksTracked(root string, tracked []string) error {
	trackedFiles := make(map[string]bool, len(tracked))
	trackedDirs := make(map[string]bool, len(tracked))
	for _, rel := range tracked {
		clean := path.Clean(filepath.ToSlash(rel))
		trackedFiles[clean] = true
		for dir := path.Dir(clean); dir != "." && dir != "/"; dir = path.Dir(dir) {
			trackedDirs[dir] = true
		}
	}
	var problems []error
	for _, rel := range tracked {
		if !strings.HasSuffix(rel, ".md") || excludedSource(rel) {
			continue
		}
		source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		prose := markdownProse(string(source))
		dir := path.Dir(rel)
		for i, line := range strings.Split(prose, "\n") {
			for _, match := range markdownLinkPattern.FindAllStringSubmatch(line, -1) {
				target := match[1]
				if markdownLineNumberAnchor.MatchString(target) {
					problems = append(problems, fmt.Errorf("%s:%d: markdown link %q must not cite line numbers (#L...)", rel, i+1, target))
				}
				targetPath := target
				if cut, _, ok := strings.Cut(targetPath, "#"); ok {
					targetPath = cut
				}
				if cut, _, ok := strings.Cut(targetPath, "?"); ok {
					targetPath = cut
				}
				if markdownLocalPathFragment.MatchString(targetPath) {
					problems = append(problems, fmt.Errorf("%s:%d: public markdown link %q must not reference .local/", rel, i+1, target))
				}
				if isExternalOrAnchorLink(target) || targetPath == "" {
					continue
				}
				resolved := path.Clean(path.Join(dir, targetPath))
				if resolved == ".." || strings.HasPrefix(resolved, "../") || strings.HasPrefix(targetPath, "/") {
					problems = append(problems, fmt.Errorf("%s:%d: relative markdown link %q escapes repository root", rel, i+1, target))
					continue
				}
				if !trackedFiles[resolved] && !trackedDirs[resolved] {
					problems = append(problems, fmt.Errorf("%s:%d: broken relative markdown link %q (resolved %q not in tracked files)", rel, i+1, target, resolved))
				}
			}
		}
	}
	return errors.Join(problems...)
}

func isExternalOrAnchorLink(target string) bool {
	if strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		return true
	}
	if colon := strings.IndexByte(target, ':'); colon > 0 {
		slash := strings.IndexByte(target, '/')
		if slash < 0 || colon < slash {
			return true
		}
	}
	return false
}
