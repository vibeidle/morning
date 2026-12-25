package desktop

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/i18n"
)

// launchProcessLocale resolves the process language at launch using the same
// precedence as mygo: MYGO_LOCALE, then the app's saved language choice, then
// the user's system languages, matched against the app's supported catalogs.
// A non-empty MYGO_LOCALE prevents falling back to the saved language choice
// even when MYGO_LOCALE does not normalize to a language tag, matching mygo's
// loadLocale.
func launchProcessLocale(envLocale string, savedLanguages, systemLanguages, supported []string) string {
	if len(supported) == 0 {
		supported = []string{"en"}
	}
	raw := envLocale
	if strings.TrimSpace(raw) == "" && len(savedLanguages) > 0 {
		raw = savedLanguages[0]
	}
	override := i18n.Normalize(raw)
	preferred := make([]string, 0, len(systemLanguages)+1)
	if override != "" {
		preferred = append(preferred, override)
	}
	for _, tag := range systemLanguages {
		if normalized := i18n.Normalize(tag); normalized != "" && !slices.Contains(preferred, normalized) {
			preferred = append(preferred, normalized)
		}
	}
	if matched := i18n.Match(preferred, supported); matched != "" {
		return matched
	}
	return supported[0]
}
