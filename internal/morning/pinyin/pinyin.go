// Package pinyin provides deterministic Chinese pinyin, initials, and search provenance matching.
package pinyin

import (
	"slices"
	"strings"
	"unicode"

	gopinyin "github.com/mozillazg/go-pinyin"
)

// MatchKind classifies how a directory query matched a field.
const (
	MatchKindExact     = "exact"
	MatchKindPrefix    = "prefix"
	MatchKindSubstring = "substring"
	MatchKindPinyin    = "pinyin"
	MatchKindInitials  = "initials"
)

// Key holds normalized lowercase full-pinyin and initials variants (newline-delimited, bounded).
type Key struct {
	Full     string
	Initials string
}

// NamedField pairs a semantic field name with its raw display value and precomputed key.
type NamedField struct {
	Name  string
	Value string
	Key   Key
}

// MatchResult describes which field and match strategy satisfied a query.
type MatchResult struct {
	Field string
	Kind  string
	Value string
}

var defaultArgs = func() gopinyin.Args {
	a := gopinyin.NewArgs()
	a.Style = gopinyin.Normal
	a.Heteronym = false
	a.Fallback = func(r rune, _ gopinyin.Args) []string {
		return nil
	}
	return a
}()

// polyphoneReadings lists high-frequency Chinese polyphone surnames and words (canonical reading first, alternates after).
var polyphoneReadings = map[rune][]string{
	'曾': {"zeng", "ceng"},
	'单': {"shan", "dan"},
	'解': {"xie", "jie"},
	'仇': {"qiu", "chou"},
	'乐': {"yue", "le"},
	'重': {"chong", "zhong"},
	'区': {"ou", "qu"},
	'查': {"zha", "cha"},
	'缪': {"miao", "miu"},
	'长': {"chang", "zhang"},
	'朝': {"chao", "zhao"},
	'贾': {"jia", "gu"},
	'盖': {"ge", "gai"},
	'柏': {"bai", "bo"},
	'盛': {"sheng", "cheng"},
	'尉': {"yu", "wei"},
	'朴': {"piao", "pu"},
	'覃': {"qin", "tan"},
	'折': {"she", "zhe"},
	'员': {"yun", "yuan"},
	'繁': {"po", "fan"},
	'种': {"chong", "zhong"},
	'都': {"du", "dou"},
	'行': {"xing", "hang"},
	'调': {"diao", "tiao"},
	'校': {"xiao", "jiao"},
	'藏': {"cang", "zang"},
}

const maxVariants = 4

// TruncateRunes trims s to at most maxRunes Unicode code points when maxRunes > 0.
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

// NormalizeQuery returns a trimmed lowercase query and an alphanumeric-only compact form for pinyin matching.
func NormalizeQuery(raw string) (lower string, compact string) {
	lower = strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return "", ""
	}
	var b strings.Builder
	b.Grow(len(lower))
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return lower, b.String()
}

// IsASCIIAlphaNumQuery reports whether q consists strictly of ASCII letters, digits, spaces, or common separators
// and contains at least one ASCII letter (eligible for pinyin/initials matching).
func IsASCIIAlphaNumQuery(q string) bool {
	hasLetter := false
	for _, r := range q {
		switch {
		case r >= 'a' && r <= 'z':
			hasLetter = true
		case r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9':
		case r == ' ' || r == '\'' || r == '-' || r == '_':
		default:
			return false
		}
	}
	return hasLetter
}

type tokenSlot struct {
	fullOptions []string
	initOptions []string
}

// Tokens builds bounded full-pinyin and initials keys for text (truncated to maxRunes if > 0).
func Tokens(text string, maxRunes int) Key {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return Key{}
	}
	trimmed = TruncateRunes(trimmed, maxRunes)

	var slots []tokenSlot
	var asciiWord strings.Builder
	flushASCII := func() {
		if asciiWord.Len() == 0 {
			return
		}
		w := asciiWord.String()
		slots = append(slots, tokenSlot{
			fullOptions: []string{w},
			initOptions: []string{w[:1]},
		})
		asciiWord.Reset()
	}

	hanCount := 0
	for _, r := range trimmed {
		switch {
		case r >= 'a' && r <= 'z':
			asciiWord.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			asciiWord.WriteRune(r + ('a' - 'A'))
		case r >= '0' && r <= '9':
			asciiWord.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushASCII()
			hanCount++
			readings := readingsForHan(r, hanCount <= 2)
			if len(readings) == 0 {
				continue
			}
			inits := make([]string, 0, len(readings))
			for _, rd := range readings {
				if rd != "" {
					inits = append(inits, rd[:1])
				}
			}
			slots = append(slots, tokenSlot{
				fullOptions: readings,
				initOptions: dedupeStrings(inits),
			})
		default:
			flushASCII()
		}
	}
	flushASCII()

	if len(slots) == 0 {
		return Key{}
	}
	fullVariants := expandVariants(slots, true, maxVariants)
	initVariants := expandVariants(slots, false, maxVariants)
	return Key{
		Full:     strings.Join(fullVariants, "\n"),
		Initials: strings.Join(initVariants, "\n"),
	}
}

func readingsForHan(r rune, allowAlternates bool) []string {
	if allowAlternates {
		if list, ok := polyphoneReadings[r]; ok && len(list) > 0 {
			return list
		}
	}
	res := gopinyin.SinglePinyin(r, defaultArgs)
	if len(res) == 0 || res[0] == "" {
		if list, ok := polyphoneReadings[r]; ok && len(list) > 0 {
			return list[:1]
		}
		return nil
	}
	primary := strings.ToLower(res[0])
	if allowAlternates {
		if list, ok := polyphoneReadings[r]; ok && len(list) > 0 {
			return list
		}
	}
	return []string{primary}
}

func dedupeStrings(in []string) []string {
	if len(in) <= 1 {
		return in
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		found := slices.Contains(out, s)
		if !found {
			out = append(out, s)
		}
	}
	return out
}

func expandVariants(slots []tokenSlot, full bool, limit int) []string {
	variants := []string{""}
	for _, slot := range slots {
		opts := slot.initOptions
		if full {
			opts = slot.fullOptions
		}
		if len(opts) == 0 {
			continue
		}
		if len(opts) == 1 {
			opt := opts[0]
			for i := range variants {
				variants[i] += opt
			}
			continue
		}
		next := make([]string, 0, min(len(variants)*len(opts), limit))
		for _, base := range variants {
			for _, opt := range opts {
				if len(next) >= limit {
					break
				}
				next = append(next, base+opt)
			}
			if len(next) >= limit {
				break
			}
		}
		variants = next
	}
	return dedupeStrings(variants)
}

// MatchKey reports whether query (already lowercased & compacted via NormalizeQuery) matches key via full pinyin or initials.
func MatchKey(key Key, compactQuery string) (kind string, matched bool) {
	if compactQuery == "" {
		return "", false
	}
	if key.Full != "" {
		for line := range strings.SplitSeq(key.Full, "\n") {
			if line != "" && strings.Contains(line, compactQuery) {
				return MatchKindPinyin, true
			}
		}
	}
	if key.Initials != "" {
		for line := range strings.SplitSeq(key.Initials, "\n") {
			if line != "" && strings.Contains(line, compactQuery) {
				return MatchKindInitials, true
			}
		}
	}
	return "", false
}

// MatchField checks literal (exact/prefix/substring) first, then pinyin/initials when query is ASCII alphanumeric.
func MatchField(value string, key Key, rawQuery string) (kind string, matched bool) {
	lowerQ, compactQ := NormalizeQuery(rawQuery)
	if lowerQ == "" {
		return "", false
	}
	lowerVal := strings.ToLower(strings.TrimSpace(value))
	if lowerVal != "" {
		switch {
		case lowerVal == lowerQ:
			return MatchKindExact, true
		case strings.HasPrefix(lowerVal, lowerQ):
			return MatchKindPrefix, true
		case strings.Contains(lowerVal, lowerQ):
			return MatchKindSubstring, true
		}
	}
	if compactQ != "" && IsASCIIAlphaNumQuery(rawQuery) {
		return MatchKey(key, compactQ)
	}
	return "", false
}

// MatchProvenance evaluates fields in priority order, preferring literal matches across all fields before pinyin/initials.
func MatchProvenance(fields []NamedField, rawQuery string) (MatchResult, bool) {
	lowerQ, compactQ := NormalizeQuery(rawQuery)
	if lowerQ == "" {
		return MatchResult{}, false
	}
	var bestLiteral *MatchResult
	for _, f := range fields {
		lowerVal := strings.ToLower(strings.TrimSpace(f.Value))
		if lowerVal == "" {
			continue
		}
		switch {
		case lowerVal == lowerQ:
			return MatchResult{Field: f.Name, Kind: MatchKindExact, Value: f.Value}, true
		case strings.HasPrefix(lowerVal, lowerQ):
			if bestLiteral == nil || bestLiteral.Kind == MatchKindSubstring {
				bestLiteral = &MatchResult{Field: f.Name, Kind: MatchKindPrefix, Value: f.Value}
			}
		case strings.Contains(lowerVal, lowerQ):
			if bestLiteral == nil {
				bestLiteral = &MatchResult{Field: f.Name, Kind: MatchKindSubstring, Value: f.Value}
			}
		}
	}
	if bestLiteral != nil {
		return *bestLiteral, true
	}
	if compactQ == "" || !IsASCIIAlphaNumQuery(rawQuery) {
		return MatchResult{}, false
	}
	var bestInitials *MatchResult
	for _, f := range fields {
		kind, ok := MatchKey(f.Key, compactQ)
		if !ok {
			continue
		}
		if kind == MatchKindPinyin {
			return MatchResult{Field: f.Name, Kind: MatchKindPinyin, Value: f.Value}, true
		}
		if bestInitials == nil {
			bestInitials = &MatchResult{Field: f.Name, Kind: MatchKindInitials, Value: f.Value}
		}
	}
	if bestInitials != nil {
		return *bestInitials, true
	}
	return MatchResult{}, false
}
