// Package scan provides zero-network, deterministic static path-ignore rules and security scanning for plugin packages.
package scan

import (
	"strings"
)

// IsIgnoredPackagePath reports whether a slash-separated package-relative path is ignored
// by package reading, stat watching, digest calculation, previewing, and write tools.
// Ignored paths include dot-prefixed files/directories (.git, .DS_Store, .morning, .bin, etc.),
// node_modules, and common editor temporary files/directories (*~, *.swp, *.swo, *.tmp) at any path segment.
func IsIgnoredPackagePath(relPath string) bool {
	cleaned := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "" || cleaned == "." {
		return false
	}
	for segment := range strings.SplitSeq(cleaned, "/") {
		if segment == "" || segment == "." {
			continue
		}
		if strings.HasPrefix(segment, ".") ||
			segment == "node_modules" ||
			strings.HasSuffix(segment, "~") ||
			strings.HasSuffix(segment, ".swp") ||
			strings.HasSuffix(segment, ".swo") ||
			strings.HasSuffix(segment, ".tmp") {
			return true
		}
	}
	return false
}
