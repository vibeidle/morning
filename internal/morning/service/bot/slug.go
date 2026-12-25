package bot

import (
	"crypto/rand"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
)

const (
	slugMaxBytes   = 64
	slugAlphabet   = "abcdefghijklmnopqrstuvwxyz0123456789"
	maxDerivedDesc = 120
)

// SlugBase derives the deterministic Library directory name base from a Bot display name:
// NFKC -> contiguous runs of whitespace, control chars, or / \ # ? % ( ) [ ] replaced by '-'
// -> trim leading/trailing '-' and '.' -> truncate to 64 UTF-8 bytes at a rune boundary -> fallback to "bot".
func SlugBase(name string) string {
	normalized := norm.NFKC.String(name)
	var b strings.Builder
	b.Grow(len(normalized))
	prevSep := false
	for _, r := range normalized {
		if model.IsBotSlugForbiddenRune(r) {
			if !prevSep && b.Len() > 0 {
				b.WriteByte('-')
				prevSep = true
			}
			continue
		}
		b.WriteRune(r)
		prevSep = false
	}
	out := strings.Trim(b.String(), "-.")
	out = strings.TrimRight(truncateUTF8Bytes(out, slugMaxBytes), "-.")
	if out == "" {
		return "bot"
	}
	return out
}

// NextSlugCandidate returns the first unoccupied directory slug candidate in the deterministic sequence:
// base, base-2 .. base-99, then base-<4 random [a-z0-9]>, reserving suffix byte budget per candidate.
func NextSlugCandidate(base string, isTaken func(string) (bool, error)) (string, error) {
	return nextSlugCandidateWithRand(base, isTaken, randomSlugChars)
}

func nextSlugCandidateWithRand(base string, isTaken func(string) (bool, error), randFn func(int) string) (string, error) {
	check := func(cand string) (bool, error) {
		if !model.ValidBotSlug(cand) {
			return true, nil
		}
		return isTaken(cand)
	}
	taken, err := check(base)
	if err != nil {
		return "", err
	}
	if !taken {
		return base, nil
	}
	for n := 2; n <= 99; n++ {
		cand := slugWithSuffix(base, fmt.Sprintf("-%d", n))
		taken, err = check(cand)
		if err != nil {
			return "", err
		}
		if !taken {
			return cand, nil
		}
	}
	for range 32 {
		cand := slugWithSuffix(base, "-"+randFn(4))
		taken, err = check(cand)
		if err != nil {
			return "", err
		}
		if !taken {
			return cand, nil
		}
	}
	return "", fmt.Errorf("exhausted slug candidates for base %q", base)
}

func slugWithSuffix(base, suffix string) string {
	prefix := strings.TrimRight(truncateUTF8Bytes(base, slugMaxBytes-len(suffix)), "-.")
	if prefix == "" {
		prefix = "bot"
	}
	return prefix + suffix
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i, r := range s {
		next := i + utf8.RuneLen(r)
		if next > maxBytes {
			break
		}
		cut = next
	}
	return s[:cut]
}

// ExtractDescriptionFromSoul returns the first non-empty, non-heading line of soul
// with canonical @[Label](uri) mentions normalized to @Label, truncated to 120 runes.
func ExtractDescriptionFromSoul(soul string) string {
	for line := range strings.SplitSeq(soul, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		normalized := mention.FormatPlainText(trimmed)
		runes := []rune(normalized)
		if len(runes) > maxDerivedDesc {
			return string(runes[:maxDerivedDesc])
		}
		return normalized
	}
	return ""
}

func randomSlugChars(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	out := make([]byte, n)
	for i, b := range buf {
		out[i] = slugAlphabet[int(b)%len(slugAlphabet)]
	}
	return string(out)
}
