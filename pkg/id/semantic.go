package id

import "strings"

// ValidTool checks a directly declarable model tool ID.
func ValidTool(s string) bool { return ValidSemantic(s) && !strings.Contains(s, "-") }

// ValidToolName checks a catalog tool name: one or more ValidTool segments joined by dots, at most 64 bytes.
// Dotted names such as doc.edit are reached through call({name}); providers only see ValidTool IDs.
func ValidToolName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for segment := range strings.SplitSeq(s, ".") {
		if !ValidTool(segment) {
			return false
		}
	}
	return true
}

// ValidPackageName checks a plugin package name (no dots allowed so <package>.<function> splits uniquely on the first dot).
func ValidPackageName(s string) bool { return ValidSemantic(s) }

// ValidPackageKey checks a manifest-local function key (dots allowed within the package namespace).
func ValidPackageKey(s string) bool { return ValidSemantic(strings.ReplaceAll(s, ".", "_")) }

// ValidSemantic checks manually named semantic IDs: 1-64 bytes, starting with a lowercase letter,
// followed by lowercase letters, digits, underscores, or hyphens.
func ValidSemantic(s string) bool {
	if len(s) == 0 || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
