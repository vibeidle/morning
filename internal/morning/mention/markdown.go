package mention

import (
	"bytes"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/parser"
	"github.com/yuin/goldmark/v2/text"
	"github.com/yuin/goldmark/v2/util"
)

// EscapeMarkdownURI percent-encodes spaces and disallowed URI bytes while
// preserving RFC 3986 unreserved/reserved ASCII (including '&') and valid %XX
// escapes, without emitting HTML entities such as &amp;.
func EscapeMarkdownURI(raw []byte) string {
	var out strings.Builder
	limit := len(raw)
	n := 0
	copied := false
	for i := 0; i < limit; {
		c := raw[i]
		if isUnescapedMarkdownURIByte(c) {
			i++
			continue
		}
		if c == '%' && i+2 < limit && util.IsHexDecimal(raw[i+1]) && util.IsHexDecimal(raw[i+2]) {
			i += 3
			continue
		}
		if c == ' ' {
			if !copied {
				out.Grow(limit + 16)
				copied = true
			}
			out.Write(raw[n:i])
			out.WriteString("%20")
			i++
			n = i
			continue
		}
		r, size := utf8.DecodeRune(raw[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		if !copied {
			out.Grow(limit + 16)
			copied = true
		}
		out.Write(raw[n:i])
		out.WriteString(url.QueryEscape(string(raw[i : i+size])))
		i += size
		n = i
	}
	if !copied {
		return string(raw)
	}
	if n < limit {
		out.Write(raw[n:])
	}
	return out.String()
}

func isUnescapedMarkdownURIByte(c byte) bool {
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
		return true
	}
	switch c {
	case '!', '#', '$', '&', '\'', '(', ')', '*', '+', ',', '-', '.', '/', ':', ';', '=', '?', '@', '_', '~':
		return true
	default:
		return false
	}
}

// MarkdownHrefSpan describes the exact destination byte span and escaped target
// of a CommonMark inline link/image or link reference definition parsed by Goldmark.
type MarkdownHrefSpan struct {
	Start          int
	End            int
	Value          string
	Angle          bool
	EmptyLink      bool
	EmptyLinkStart int
	EmptyLinkEnd   int
}

// MarkdownTextSegment describes a non-link, non-code AST text segment in source.
type MarkdownTextSegment struct {
	Start     int
	Stop      int
	LineBreak bool
}

func isUnescapedAt(src []byte, idx int) bool {
	bs := 0
	for i := idx - 1; i >= 0 && src[i] == '\\'; i-- {
		bs++
	}
	return bs%2 == 0
}

// EmptyInlineLinkStart returns the opening '[' index of an unescaped empty inline
// link whose closing bracket is at closeBracket.
func EmptyInlineLinkStart(src []byte, closeBracket int) (int, bool) {
	i := closeBracket - 1
	for i >= 0 && (src[i] == ' ' || src[i] == '\t') {
		i--
	}
	if i < 0 || src[i] != '[' || !isUnescapedAt(src, i) {
		return 0, false
	}
	if i > 0 && src[i-1] == '!' && isUnescapedAt(src, i-1) {
		return 0, false
	}
	return i, true
}

func hasWhitespaceOnlyLabel(link *ast.Link, src []byte) bool {
	for child := link.FirstChild(); child != nil; child = child.NextSibling() {
		t, ok := child.(*ast.Text)
		if !ok {
			return false
		}
		if len(bytes.Trim(t.Value.Bytes(src), " \t")) > 0 {
			return false
		}
	}
	return true
}

func newCommonMarkParser(linkOverride, autoLinkOverride parser.InlineParser) parser.Parser {
	linkParser := linkOverride
	if linkParser == nil {
		linkParser = parser.NewLinkParser()
	}
	autoLinkParser := autoLinkOverride
	if autoLinkParser == nil {
		autoLinkParser = parser.NewAutoLinkParser()
	}
	return parser.New(
		parser.WithDefaultParsers(false),
		parser.WithBlockParsers(
			util.Prioritized(parser.NewSetextHeadingParser(), 100),
			util.Prioritized(parser.NewThematicBreakParser(), 200),
			util.Prioritized(parser.NewListParser(), 300),
			util.Prioritized(parser.NewListItemParser(), 400),
			util.Prioritized(parser.NewCodeBlockParser(), 500),
			util.Prioritized(parser.NewATXHeadingParser(), 600),
			util.Prioritized(parser.NewFencedCodeBlockParser(), 700),
			util.Prioritized(parser.NewBlockquoteParser(), 800),
			util.Prioritized(parser.NewHTMLBlockParser(), 900),
			util.Prioritized(parser.NewParagraphParser(), 1000),
		),
		parser.WithInlineParsers(
			util.Prioritized(parser.NewCodeSpanParser(), 100),
			util.Prioritized(linkParser, 200),
			util.Prioritized(autoLinkParser, 300),
			util.Prioritized(parser.NewRawHTMLParser(), 400),
			util.Prioritized(parser.NewEmphasisParser(), 500),
		),
		parser.WithParagraphTransformers(
			util.Prioritized(parser.LinkReferenceParagraphTransformer, 100),
		),
	)
}

type linkParser struct {
	inner  parser.InlineParser
	spans  *[]MarkdownHrefSpan
	strict bool
}

func (p *linkParser) Trigger() []byte { return p.inner.Trigger() }

func (p *linkParser) CloseBlock(n ast.Node, r text.Reader, c parser.Context) {
	p.inner.(parser.CloseBlocker).CloseBlock(n, r, c)
}

func (p *linkParser) Parse(n ast.Node, r text.Reader, c parser.Context) ast.Node {
	_, before := r.Position()
	node := p.inner.Parse(n, r, c)
	if node == nil {
		return nil
	}
	var dest text.SingleLineValue
	inline := false
	var linkNode *ast.Link
	switch v := node.(type) {
	case *ast.Link:
		dest = v.Destination
		inline = v.Reference == nil
		linkNode = v
	case *ast.Image:
		dest = v.Destination
		inline = v.Reference == nil
	}
	if !inline || dest.IsEmpty() {
		return node
	}
	_, after := r.Position()
	if before.Start >= after.Start {
		return node
	}
	src := r.Source()
	escapedValue := EscapeMarkdownURI([]byte(dest.Value(src)))
	idx := dest.Index()
	if !dest.IsOwned() && idx.Start >= before.Start && idx.Stop <= after.Start && idx.Start < idx.Stop {
		start := idx.Start
		end := idx.Stop
		angle := start > before.Start && src[start-1] == '<' && end < after.Start && src[end] == '>'
		sp := MarkdownHrefSpan{Start: start, End: end, Value: escapedValue, Angle: angle}
		if linkNode != nil && linkNode.Title.IsEmpty() && hasWhitespaceOnlyLabel(linkNode, src) {
			if before.Start < len(src) && src[before.Start] == ']' {
				if openIdx, ok := EmptyInlineLinkStart(src, before.Start); ok {
					sp.EmptyLink = true
					sp.EmptyLinkStart = openIdx
					sp.EmptyLinkEnd = after.Start
				}
			} else if openIdx := linkNode.Pos(); openIdx >= 0 && openIdx < len(src) && src[openIdx] == '[' && isUnescapedAt(src, openIdx) {
				sp.EmptyLink = true
				sp.EmptyLinkStart = openIdx
				sp.EmptyLinkEnd = after.Start
			}
		}
		*p.spans = append(*p.spans, sp)
	} else if !p.strict {
		*p.spans = append(*p.spans, MarkdownHrefSpan{
			Start: before.Start,
			End:   after.Start,
			Value: escapedValue,
		})
	}
	return node
}

type channelAutoLinkParser struct {
	inner parser.InlineParser
	spans *[]MarkdownHrefSpan
}

func (p *channelAutoLinkParser) Trigger() []byte { return p.inner.Trigger() }

func (p *channelAutoLinkParser) Parse(n ast.Node, r text.Reader, c parser.Context) ast.Node {
	_, before := r.Position()
	node := p.inner.Parse(n, r, c)
	if node == nil {
		return nil
	}
	auto, ok := node.(*ast.AutoLink)
	if !ok || auto.Destination.IsOwned() {
		return node
	}
	_, after := r.Position()
	if before.Start >= after.Start {
		return node
	}
	rawURL := auto.Destination.Bytes(r.Source())
	if !bytes.HasPrefix(rawURL, []byte("morning://channels/")) {
		return node
	}
	*p.spans = append(*p.spans, MarkdownHrefSpan{
		Start: before.Start,
		End:   after.Start,
		Value: EscapeMarkdownURI(rawURL),
		Angle: true,
	})
	return node
}

// HasMarkdownLinks reports whether content may contain CommonMark inline links
// or link reference definitions.
func HasMarkdownLinks(content string) bool {
	return strings.Contains(content, "](") || strings.Contains(content, "]:")
}

// ParseMarkdownHrefs parses CommonMark inline links/images and link reference
// definitions with Goldmark, returning exact destination byte spans sorted by Start
// and optional non-link/non-code AST text segments when collectText is true.
func ParseMarkdownHrefs(content string, collectText bool) ([]MarkdownHrefSpan, []MarkdownTextSegment, error) {
	return parseMarkdownHrefs(content, collectText, true)
}

func parseMarkdownHrefs(content string, collectText bool, strict bool) ([]MarkdownHrefSpan, []MarkdownTextSegment, error) {
	if !HasMarkdownLinks(content) {
		return nil, nil, nil
	}
	source := []byte(content)
	spans := []MarkdownHrefSpan{}
	p := newCommonMarkParser(&linkParser{inner: parser.NewLinkParser(), spans: &spans, strict: strict}, nil)
	tree := p.Parse(source)
	var textSegs []MarkdownTextSegment
	err := ast.Walk(tree, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.LinkReferenceDefinition:
			if node.Destination.IsEmpty() {
				return ast.WalkSkipChildren, nil
			}
			idx := node.Destination.Index()
			if node.Destination.IsOwned() || idx.Start < 0 || idx.Stop > len(source) || idx.Start >= idx.Stop {
				if strict {
					return ast.WalkStop, fmt.Errorf("accepted Markdown reference destination is missing")
				}
				return ast.WalkSkipChildren, nil
			}
			start := idx.Start
			destEnd := idx.Stop
			angle := start > 0 && source[start-1] == '<' && destEnd < len(source) && source[destEnd] == '>'
			spans = append(spans, MarkdownHrefSpan{
				Start: start,
				End:   destEnd,
				Value: EscapeMarkdownURI([]byte(node.Destination.Value(source))),
				Angle: angle,
			})
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock, *ast.HTMLBlock, *ast.CodeSpan, *ast.Link, *ast.Image, *ast.AutoLink, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			if collectText && !node.Value.IsOwned() {
				seg := node.Value.Index()
				if seg.Start < seg.Stop {
					textSegs = append(textSegs, MarkdownTextSegment{
						Start:     seg.Start,
						Stop:      seg.Stop,
						LineBreak: node.SoftLineBreak() || node.HardLineBreak(),
					})
				}
			}
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(spans, func(a, b MarkdownHrefSpan) int { return a.Start - b.Start })
	return spans, textSegs, nil
}

func parseChannelAutoLinks(content string) []MarkdownHrefSpan {
	if !strings.Contains(content, "<morning://channels/") {
		return nil
	}
	source := []byte(content)
	spans := []MarkdownHrefSpan{}
	p := newCommonMarkParser(nil, &channelAutoLinkParser{inner: parser.NewAutoLinkParser(), spans: &spans})
	p.Parse(source)
	slices.SortFunc(spans, func(a, b MarkdownHrefSpan) int { return a.Start - b.Start })
	return spans
}

func maskHrefSpans(text string, spans []MarkdownHrefSpan) string {
	if len(spans) == 0 {
		return text
	}
	buf := []byte(text)
	for _, sp := range spans {
		start := max(0, sp.Start)
		end := min(len(buf), sp.End)
		for j := start; j < end; j++ {
			buf[j] = ' '
		}
	}
	return string(buf)
}

// ExtractBareChannelURIsWithSpans extracts channel URIs outside pre-parsed Markdown
// link spans, preserving exact destinations inside CommonMark <morning://channels/...>
// autolinks and stripping trailing sentence punctuation from bare channel URIs.
func ExtractBareChannelURIsWithSpans(content string, spans []MarkdownHrefSpan) []string {
	if content == "" || !strings.Contains(content, "morning://channels/") {
		return nil
	}
	masked := maskHrefSpans(content, spans)
	if !strings.Contains(masked, "morning://channels/") {
		return nil
	}
	var out []string
	autoSpans := parseChannelAutoLinks(masked)
	if len(autoSpans) > 0 {
		for _, sp := range autoSpans {
			out = append(out, sp.Value)
		}
		masked = maskHrefSpans(masked, autoSpans)
	}
	if strings.Contains(masked, "morning://channels/") {
		for _, match := range bareChannelURIPattern.FindAllString(masked, -1) {
			cleaned := strings.TrimRight(match, ".,;:!?")
			if cleaned != "" {
				out = append(out, cleaned)
			}
		}
	}
	return out
}

// ExtractDocumentTargetURIs extracts deduplicated canonical identity and session
// target URIs from a Markdown document using the same Goldmark link, autolink,
// and bare-URI boundary as library document writes.
func ExtractDocumentTargetURIs(content string) []string {
	if content == "" || !strings.Contains(content, "morning://channels/") {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		target, _, ok := NormalizeTargetURI(raw)
		if !ok || seen[target] {
			return
		}
		seen[target] = true
		out = append(out, target)
	}
	mdSpans, _, _ := parseMarkdownHrefs(content, false, false)
	for _, sp := range mdSpans {
		add(sp.Value)
	}
	for _, raw := range ExtractBareChannelURIsWithSpans(content, mdSpans) {
		add(raw)
	}
	return out
}
