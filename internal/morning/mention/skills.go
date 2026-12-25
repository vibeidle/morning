package mention

import (
	"strings"
	"unicode"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
)

// SkillIDs scans one or more text segments for standalone /<skillID> tokens outside
// fenced code blocks (including blockquote-prefixed fences) and inline code spans
// (including multiline spans within a paragraph), deduplicating across segments in first-seen order.
func SkillIDs(texts ...string) []base.SkillID {
	var out []base.SkillID
	var seen map[base.SkillID]bool
	for _, text := range texts {
		if !strings.Contains(text, "/") {
			continue
		}
		if seen == nil {
			seen = map[base.SkillID]bool{}
		}
		extractSkillMentionsInto(text, seen, &out)
	}
	return out
}

func extractSkillMentionsInto(text string, seen map[base.SkillID]bool, out *[]base.SkillID) {
	var (
		fenceChar       byte
		fenceLen        int
		fenceQuoteDepth int
		segment         strings.Builder
		segDepth        int
	)
	flush := func() {
		if segment.Len() == 0 {
			return
		}
		scanSkillMentionsSegment(segment.String(), seen, out)
		segment.Reset()
	}

	for line := range strings.SplitSeq(text, "\n") {
		if fenceChar != 0 {
			depth, inner := stripBlockquotePrefix(line, fenceQuoteDepth)
			if depth < fenceQuoteDepth {
				fenceChar, fenceLen, fenceQuoteDepth = 0, 0, 0
			} else {
				if ch, n, rest, ok := parseFenceLine(inner); ok && ch == fenceChar && n >= fenceLen && strings.Trim(rest, " \t\r") == "" {
					fenceChar, fenceLen, fenceQuoteDepth = 0, 0, 0
				}
				continue
			}
		}

		depth, inner := stripBlockquotePrefix(line, -1)
		if ch, n, rest, ok := parseFenceLine(inner); ok && (ch != '`' || !strings.ContainsRune(rest, '`')) {
			flush()
			fenceChar, fenceLen, fenceQuoteDepth = ch, n, depth
			continue
		}
		if strings.Trim(inner, " \t\r") == "" {
			flush()
			continue
		}
		if segment.Len() > 0 && depth != segDepth {
			flush()
		}
		if segment.Len() > 0 {
			segment.WriteByte('\n')
		}
		segDepth = depth
		segment.WriteString(inner)
	}
	flush()
}

// stripBlockquotePrefix removes up to maxDepth CommonMark blockquote markers (">")
// from the start of a line; maxDepth < 0 removes all leading markers.
func stripBlockquotePrefix(line string, maxDepth int) (depth int, inner string) {
	rest := line
	for maxDepth < 0 || depth < maxDepth {
		i := 0
		for i < len(rest) && i < 3 && rest[i] == ' ' {
			i++
		}
		if i >= len(rest) || rest[i] != '>' {
			break
		}
		i++
		if i < len(rest) && rest[i] == ' ' {
			i++
		}
		rest = rest[i:]
		depth++
	}
	return depth, rest
}

func parseFenceLine(line string) (ch byte, count int, rest string, ok bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, "", false
	}
	ch = line[i]
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	if j-i < 3 {
		return 0, 0, "", false
	}
	return ch, j - i, line[j:], true
}

func scanSkillMentionsSegment(segment string, seen map[base.SkillID]bool, out *[]base.SkillID) {
	prevSpace := true
	for i := 0; i < len(segment); {
		if segment[i] == '`' {
			n := 0
			for i+n < len(segment) && segment[i+n] == '`' {
				n++
			}
			if end := findClosingBackticks(segment, i+n, n); end >= 0 {
				i = end + n
			} else {
				i += n
			}
			prevSpace = false
			continue
		}
		if segment[i] == '/' && prevSpace {
			j := i + 1
			for j < len(segment) && isSkillIDChar(segment[j]) {
				j++
			}
			if j > i+1 {
				if j < len(segment) && segment[j] == '/' {
					i = j
					prevSpace = false
					continue
				}
				raw := segment[i+1 : j]
				trimmed := strings.TrimRight(raw, ".")
				hadTrailingDot := len(trimmed) < len(raw)
				validBoundary := hadTrailingDot || j == len(segment)
				if !validBoundary {
					r, _ := utf8.DecodeRuneInString(segment[j:])
					validBoundary = unicode.IsSpace(r) || isSkillBoundaryPunct(r)
				}
				if trimmed != "" && validBoundary {
					id := base.SkillID(trimmed)
					if id.Validate() == nil && !seen[id] {
						seen[id] = true
						*out = append(*out, id)
					}
				}
				i = j
				prevSpace = false
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(segment[i:])
		prevSpace = unicode.IsSpace(r)
		i += size
	}
}

func findClosingBackticks(line string, from, count int) int {
	for i := from; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		if n == count {
			return i
		}
		i += n
	}
	return -1
}

func isSkillIDChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '.' || b == '_' || b == '-'
}

func isSkillBoundaryPunct(r rune) bool {
	switch r {
	case ',', '.', '。', '，', ';', '；', ')', '）', ']', ':', '：', '?', '？', '!', '！':
		return true
	}
	return false
}
