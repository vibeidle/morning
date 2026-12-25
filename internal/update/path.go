package update

import (
	"path/filepath"
	"strings"
)

func normalizePathEntry(p string) string {
	cleaned := strings.TrimSpace(p)
	if cleaned == "" {
		return ""
	}
	cleaned = strings.TrimRight(cleaned, `\/`)
	if cleaned == "" {
		return p
	}
	return filepath.Clean(cleaned)
}

func appendPathEntry(current, dir string) (string, bool) {
	want := normalizePathEntry(dir)
	if want == "" {
		return current, false
	}
	var kept []string
	for part := range strings.SplitSeq(current, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(normalizePathEntry(trimmed), want) {
			return current, false
		}
		kept = append(kept, trimmed)
	}
	kept = append(kept, dir)
	return strings.Join(kept, ";"), true
}

func removePathEntry(current, dir string) (string, bool) {
	want := normalizePathEntry(dir)
	if want == "" {
		return current, false
	}
	var kept []string
	removed := false
	for part := range strings.SplitSeq(current, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(normalizePathEntry(trimmed), want) {
			removed = true
			continue
		}
		kept = append(kept, trimmed)
	}
	if !removed {
		return current, false
	}
	return strings.Join(kept, ";"), true
}
