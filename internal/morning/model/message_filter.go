package model

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	MaxMessageFilterGroups        = 20
	MaxMessageFilterContains      = 20
	MaxMessageFilterContainsRunes = 128
	MaxMessageFilterPrefixes      = 10
	MaxMessageFilterPrefixRunes   = 64
)

// NormalizeMessageFilters validates and normalizes message filter groups across all write paths.
// Blank entries inside contains/prefixes/ignorePrefixes return ErrInvalidArgument immediately.
// Only originally all-empty entries (e.g. [{}] or [{"mentionSelf":false}]) collapse to a non-nil empty slice []MessageFilter{}.
func NormalizeMessageFilters(filters []MessageFilter) ([]MessageFilter, error) {
	if len(filters) == 0 {
		return []MessageFilter{}, nil
	}
	if len(filters) > MaxMessageFilterGroups {
		return nil, errors.ErrInvalidArgument.Newf("Message filters cannot exceed %d groups", MaxMessageFilterGroups)
	}

	out := make([]MessageFilter, 0, len(filters))
	hasEmptyEntry := false
	for _, f := range filters {
		origAllEmpty := !f.MentionSelf && !f.DirectOnly && len(f.Contains) == 0 && len(f.Prefixes) == 0 && len(f.IgnorePrefixes) == 0

		contains, err := normalizeContainsTerms(f.Contains)
		if err != nil {
			return nil, err
		}
		prefixes, err := normalizePrefixTerms("prefixes", f.Prefixes)
		if err != nil {
			return nil, err
		}
		ignorePrefixes, err := normalizePrefixTerms("ignorePrefixes", f.IgnorePrefixes)
		if err != nil {
			return nil, err
		}

		if origAllEmpty {
			hasEmptyEntry = true
			continue
		}
		out = append(out, MessageFilter{
			MentionSelf:    f.MentionSelf,
			DirectOnly:     f.DirectOnly,
			Contains:       contains,
			Prefixes:       prefixes,
			IgnorePrefixes: ignorePrefixes,
		})
	}
	if hasEmptyEntry {
		return []MessageFilter{}, nil
	}
	return out, nil
}

func normalizeContainsTerms(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > MaxMessageFilterContains {
		return nil, errors.ErrInvalidArgument.Newf("Message filter contains cannot exceed %d entries", MaxMessageFilterContains)
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if strings.ContainsRune(item, 0) {
			return nil, errors.ErrInvalidArgument.New("Message filter contains entries cannot contain NUL")
		}
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			return nil, errors.ErrInvalidArgument.New("Message filter contains entries must not be empty")
		}
		if utf8.RuneCountInString(trimmed) > MaxMessageFilterContainsRunes {
			return nil, errors.ErrInvalidArgument.Newf("Message filter contains entries cannot exceed %d characters", MaxMessageFilterContainsRunes)
		}
		key := strings.ToLower(trimmed)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

func normalizePrefixTerms(field string, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > MaxMessageFilterPrefixes {
		return nil, errors.ErrInvalidArgument.Newf("Message filter %s cannot exceed %d entries", field, MaxMessageFilterPrefixes)
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if strings.ContainsRune(item, 0) {
			return nil, errors.ErrInvalidArgument.Newf("Message filter %s entries cannot contain NUL", field)
		}
		trimmed := strings.TrimLeftFunc(item, unicode.IsSpace)
		if trimmed == "" {
			return nil, errors.ErrInvalidArgument.Newf("Message filter %s entries must not be empty", field)
		}
		if utf8.RuneCountInString(trimmed) > MaxMessageFilterPrefixRunes {
			return nil, errors.ErrInvalidArgument.Newf("Message filter %s entries cannot exceed %d characters", field, MaxMessageFilterPrefixRunes)
		}
		key := strings.ToLower(trimmed)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

// HasContentConditions reports whether any filter entry requires Stage 2 message body evaluation.
func HasContentConditions(filters []MessageFilter) bool {
	for _, f := range filters {
		if len(f.Contains) > 0 || len(f.Prefixes) > 0 || len(f.IgnorePrefixes) > 0 {
			return true
		}
	}
	return false
}

// NeedsDirectCheck reports whether any filter entry requires a direct-chat session check.
func NeedsDirectCheck(filters []MessageFilter) bool {
	for _, f := range filters {
		if f.DirectOnly {
			return true
		}
	}
	return false
}

func matchesFilterMetadata(f MessageFilter, m MessageInput, directState DirectState) bool {
	if f.MentionSelf && !m.IsMentionSelf {
		return false
	}
	if f.DirectOnly && directState != DirectStateDirect {
		return false
	}
	return true
}

// MatchesMessageMetadataFilters evaluates only Stage 1 metadata conditions (OR across entries, AND within each entry).
// An empty filter slice adds no conditions and always matches.
func MatchesMessageMetadataFilters(filters []MessageFilter, m MessageInput, directState DirectState) bool {
	if len(filters) == 0 {
		return true
	}
	for _, f := range filters {
		if matchesFilterMetadata(f, m, directState) {
			return true
		}
	}
	return false
}

func matchedPrefixRuneLen(p string) int {
	return utf8.RuneCountInString(strings.ToLower(strings.TrimLeftFunc(p, unicode.IsSpace)))
}

func matchesFilterContent(f MessageFilter, content string) (bool, string) {
	if len(f.IgnorePrefixes) > 0 || len(f.Prefixes) > 0 {
		trimmedLeftLower := strings.ToLower(strings.TrimLeftFunc(content, unicode.IsSpace))
		for _, p := range f.IgnorePrefixes {
			norm := strings.ToLower(strings.TrimLeftFunc(p, unicode.IsSpace))
			if norm != "" && strings.HasPrefix(trimmedLeftLower, norm) {
				return false, ""
			}
		}
		if len(f.Contains) > 0 && !matchesAnyContains(f.Contains, content) {
			return false, ""
		}
		if len(f.Prefixes) > 0 {
			best := ""
			bestRunes := 0
			for _, p := range f.Prefixes {
				norm := strings.ToLower(strings.TrimLeftFunc(p, unicode.IsSpace))
				if norm != "" && strings.HasPrefix(trimmedLeftLower, norm) {
					r := utf8.RuneCountInString(norm)
					if r > bestRunes {
						best = p
						bestRunes = r
					}
				}
			}
			if best == "" {
				return false, ""
			}
			return true, best
		}
		return true, ""
	}
	if len(f.Contains) > 0 && !matchesAnyContains(f.Contains, content) {
		return false, ""
	}
	return true, ""
}

func matchesAnyContains(terms []string, content string) bool {
	lower := strings.ToLower(content)
	for _, kw := range terms {
		norm := strings.ToLower(strings.TrimSpace(kw))
		if norm != "" && strings.Contains(lower, norm) {
			return true
		}
	}
	return false
}

// MatchMessageFilters evaluates both Stage 1 metadata and Stage 2 content conditions.
// It returns all matching OR entry indices and the longest matched configured prefix string across matching entries,
// comparing matched prefix lengths by lowercased rune count rather than UTF-8 byte length.
func MatchMessageFilters(filters []MessageFilter, m MessageInput, directState DirectState) ([]int, string) {
	matches := []int{}
	bestPrefix := ""
	bestRunes := 0
	for i, filter := range filters {
		if !matchesFilterMetadata(filter, m, directState) {
			continue
		}
		ok, prefix := matchesFilterContent(filter, m.Content)
		if !ok {
			continue
		}
		matches = append(matches, i)
		if r := matchedPrefixRuneLen(prefix); r > bestRunes {
			bestPrefix = prefix
			bestRunes = r
		}
	}
	return matches, bestPrefix
}

// MatchingMessageFilters returns every matching OR entry using DirectStateUnresolved.
func MatchingMessageFilters(filters []MessageFilter, m MessageInput) []int {
	matches, _ := MatchMessageFilters(filters, m, DirectStateUnresolved)
	return matches
}

// MatchesMessageFilters tests OR conditions using DirectStateUnresolved; an empty list adds no conditions.
func MatchesMessageFilters(filters []MessageFilter, m MessageInput) bool {
	if len(filters) == 0 {
		return true
	}
	matches, _ := MatchMessageFilters(filters, m, DirectStateUnresolved)
	return len(matches) > 0
}
