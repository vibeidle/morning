package llm

import "strings"

// CleanModelName strips redundant OpenRouter-style "<Vendor>: " prefixes from model display names
// while keeping the vendor prefix for bare DeepSeek family codes (e.g. "DeepSeek: R1" -> "DeepSeek R1").
func CleanModelName(name string) string {
	trimmed := strings.TrimSpace(name)
	prefix, rest, ok := strings.Cut(trimmed, ": ")
	if !ok {
		return trimmed
	}
	prefix = strings.TrimSpace(prefix)
	rest = strings.TrimSpace(rest)
	if prefix == "" || rest == "" {
		return trimmed
	}
	if strings.EqualFold(prefix, "DeepSeek") && isBareDeepSeekCode(rest) {
		return prefix + " " + rest
	}
	return rest
}

func isBareDeepSeekCode(rest string) bool {
	upper := strings.ToUpper(rest)
	for _, code := range []string{"R1", "V2", "V3", "V4"} {
		if !strings.HasPrefix(upper, code) {
			continue
		}
		if len(upper) == len(code) {
			return true
		}
		switch upper[len(code)] {
		case ' ', '.', '-', '_':
			return true
		}
	}
	return false
}
