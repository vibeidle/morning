// Package mention parses canonical morning:// identity, session, and message mentions from text
// with rules aligned to web/src/lib/prompt-mentions.ts and CommonMark Markdown links.
package mention

import (
	neturl "net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
)

// Token represents one parsed structured mention token (@[Label](URI)) found in text.
type Token struct {
	Raw       string
	Label     string
	URI       string
	TargetURI string
	Kind      string
	Start     int
	End       int
}

var bareChannelURIPattern = regexp.MustCompile(`morning://channels/[^\s<>()\[\]{}"'` + "`" + `“”‘’「」『』，。；：、（）【】《》！？]+`)

// NormalizeTargetURI validates raw as a morning:// identity, session, or message URI and returns
// its canonical content_refs target URI (normalizing message URIs to their session URI).
// Returns isDirectIdentity=true for contact/group URIs and false for session URIs.
func NormalizeTargetURI(raw string) (canonical string, isDirectIdentity bool, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "morning://channels/") {
		return "", false, false
	}
	if norm, ref, err := uri.NormalizeIdentityURI(trimmed); err == nil {
		if base.ChannelID(ref.ChannelID).Validate() != nil {
			return "", false, false
		}
		return norm, true, true
	}
	if ref, err := uri.ParseSessionURI(trimmed); err == nil {
		if base.ChannelID(ref.ChannelID).Validate() != nil {
			return "", false, false
		}
		return uri.FormatSessionURI(ref.ChannelID, ref.SessionID), false, true
	}
	if ref, err := uri.ParseMessageURI(trimmed); err == nil {
		if base.ChannelID(ref.ChannelID).Validate() != nil {
			return "", false, false
		}
		return uri.FormatSessionURI(ref.ChannelID, ref.SessionID), false, true
	}
	return "", false, false
}

func scanPromptMentions(text string, fn func(start, end int, label, rawURI string)) {
	if text == "" || !strings.Contains(text, "@[") {
		return
	}
	i := 0
	for i < len(text) {
		rel := strings.Index(text[i:], "@[")
		if rel < 0 {
			break
		}
		start := i + rel
		labelStart := start + 2
		labelEnd := labelStart
		nestedAtOpen := -1
		nestedBracket := false
		for labelEnd < len(text) {
			ch := text[labelEnd]
			if ch == ']' || ch == '\n' || ch == '\r' {
				break
			}
			if ch == '@' && labelEnd+1 < len(text) && text[labelEnd+1] == '[' {
				nestedAtOpen = labelEnd
				break
			}
			if ch == '[' {
				nestedBracket = true
				break
			}
			labelEnd++
		}
		if nestedAtOpen >= 0 {
			i = nestedAtOpen
			continue
		}
		if nestedBracket || labelEnd >= len(text) || text[labelEnd] != ']' || labelEnd == labelStart || labelEnd+1 >= len(text) || text[labelEnd+1] != '(' {
			if labelEnd > labelStart {
				i = labelEnd
			} else {
				i = start + 2
			}
			continue
		}
		uriStart := labelEnd + 2
		uriEnd := uriStart
		depth := 0
		validURI := true
		for uriEnd < len(text) {
			r, size := utf8.DecodeRuneInString(text[uriEnd:])
			if r == '\n' || r == '\r' || unicode.IsSpace(r) {
				validURI = false
				break
			}
			if r == '(' {
				depth++
			} else if r == ')' {
				if depth == 0 {
					break
				}
				depth--
			}
			uriEnd += size
		}
		if !validURI || uriEnd >= len(text) || text[uriEnd] != ')' || uriEnd == uriStart {
			i = start + 2
			continue
		}
		fn(start, uriEnd+1, text[labelStart:labelEnd], text[uriStart:uriEnd])
		i = uriEnd + 1
	}
}

func isLibraryMentionURI(raw string) bool {
	return (len(raw) > len("library://") && strings.EqualFold(raw[:len("library://")], "library://")) ||
		(len(raw) > len("workspace://") && strings.EqualFold(raw[:len("workspace://")], "workspace://"))
}

func isBotMentionURI(raw string) bool {
	if len(raw) <= len("morning://bots/") || !strings.EqualFold(raw[:len("morning://bots/")], "morning://bots/") {
		return false
	}
	parsed, err := neturl.Parse(raw)
	if err != nil {
		return false
	}
	if !strings.EqualFold(parsed.Scheme, "morning") || !strings.EqualFold(parsed.Host, "bots") {
		return false
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	rest := strings.TrimPrefix(parsed.Path, "/")
	return rest != "" && !strings.Contains(rest, "/")
}

func parsePluginMentionName(raw string) (string, bool) {
	if len(raw) <= len("morning://plugins/") || !strings.EqualFold(raw[:len("morning://plugins/")], "morning://plugins/") {
		return "", false
	}
	parsed, err := neturl.Parse(raw)
	if err != nil {
		return "", false
	}
	if !strings.EqualFold(parsed.Scheme, "morning") || !strings.EqualFold(parsed.Host, "plugins") {
		return "", false
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	rest := strings.TrimPrefix(parsed.Path, "/")
	if rest == "" || strings.Contains(rest, "/") {
		return "", false
	}
	return rest, true
}

// PluginNames returns deduplicated plugin package names referenced via @[Label](morning://plugins/<name>) in order of appearance.
func PluginNames(text string) []string {
	if text == "" || !strings.Contains(text, "@[") {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	scanPromptMentions(text, func(_, _ int, _, rawURI string) {
		name, ok := parsePluginMentionName(rawURI)
		if !ok || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	})
	return out
}

// FormatPlainText replaces canonical @[Label](uri) mentions (library://, legacy workspace://, morning://bots/,
// morning://plugins/, and morning://channels/ identity/session/message URIs) with @Label while leaving ordinary
// text and non-mention Markdown links untouched.
func FormatPlainText(text string) string {
	if text == "" || !strings.Contains(text, "@[") {
		return text
	}
	var b strings.Builder
	cursor := 0
	scanPromptMentions(text, func(start, end int, label, rawURI string) {
		if !isLibraryMentionURI(rawURI) && !isBotMentionURI(rawURI) {
			if _, isPlugin := parsePluginMentionName(rawURI); !isPlugin {
				if _, _, ok := NormalizeTargetURI(rawURI); !ok {
					return
				}
			}
		}
		if b.Cap() == 0 {
			b.Grow(len(text))
		}
		b.WriteString(text[cursor:start])
		b.WriteByte('@')
		b.WriteString(label)
		cursor = end
	})
	if cursor == 0 {
		return text
	}
	b.WriteString(text[cursor:])
	return b.String()
}

// ParsePromptMentions parses canonical `@[Label](morning://...)` mention tokens from text using
// the same balanced-parenthesis and non-nested-bracket rules as web/src/lib/prompt-mentions.ts.
func ParsePromptMentions(text string) []Token {
	var out []Token
	scanPromptMentions(text, func(start, end int, label, rawURI string) {
		target, isIdentity, ok := NormalizeTargetURI(rawURI)
		if !ok {
			return
		}
		kind := "session"
		if isIdentity {
			if ref, err := uri.ParseIdentityURI(target); err == nil {
				kind = ref.Kind
			}
		}
		out = append(out, Token{
			Raw:       text[start:end],
			Label:     label,
			URI:       rawURI,
			TargetURI: target,
			Kind:      kind,
			Start:     start,
			End:       end,
		})
	})
	return out
}

// ExtractTargetURIs extracts all deduplicated canonical identity and session target URIs
// from structured @[Label](morning://...) mentions, CommonMark Markdown links and autolinks
// (via Goldmark), and bare morning://channels/... URIs in text. Message URIs are normalized
// to session URIs.
func ExtractTargetURIs(text string) []string {
	if text == "" || !strings.Contains(text, "morning://channels/") {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	var maskedSpans []MarkdownHrefSpan
	add := func(target string) {
		if target == "" || seen[target] {
			return
		}
		seen[target] = true
		out = append(out, target)
	}
	for _, tok := range ParsePromptMentions(text) {
		add(tok.TargetURI)
		maskedSpans = append(maskedSpans, MarkdownHrefSpan{Start: tok.Start, End: tok.End})
	}
	mdSpans, _, _ := parseMarkdownHrefs(text, false, false)
	for _, sp := range mdSpans {
		if target, _, ok := NormalizeTargetURI(sp.Value); ok {
			add(target)
		}
		maskedSpans = append(maskedSpans, sp)
	}
	for _, raw := range ExtractBareChannelURIsWithSpans(text, maskedSpans) {
		if target, _, ok := NormalizeTargetURI(raw); ok {
			add(target)
		}
	}
	return out
}
