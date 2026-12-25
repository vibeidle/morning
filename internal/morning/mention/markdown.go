package mention

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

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
		seg := t.Segment
		if len(bytes.Trim(src[seg.Start:seg.Stop], " \t")) > 0 {
			return false
		}
	}
	return true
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
	var dest []byte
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
	if !inline || len(dest) == 0 {
		return node
	}
	_, after := r.Position()
	if before.Start >= after.Start {
		return node
	}
	src := r.Source()
	offset := bytes.Index(src[before.Start:after.Start], dest)
	if offset >= 0 {
		start := before.Start + offset
		end := start + len(dest)
		angle := start > before.Start && src[start-1] == '<' && end < after.Start && src[end] == '>'
		sp := MarkdownHrefSpan{Start: start, End: end, Value: string(util.URLEscape(dest, true)), Angle: angle}
		if linkNode != nil && len(linkNode.Title) == 0 && before.Start < len(src) && src[before.Start] == ']' && hasWhitespaceOnlyLabel(linkNode, src) {
			if openIdx, ok := EmptyInlineLinkStart(src, before.Start); ok {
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
			Value: string(util.URLEscape(dest, true)),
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
	if !ok || auto.AutoLinkType != ast.AutoLinkURL {
		return node
	}
	_, after := r.Position()
	if before.Start >= after.Start {
		return node
	}
	rawURL := auto.URL(r.Source())
	if !bytes.HasPrefix(rawURL, []byte("morning://channels/")) {
		return node
	}
	*p.spans = append(*p.spans, MarkdownHrefSpan{
		Start: before.Start,
		End:   after.Start,
		Value: string(util.URLEscape(rawURL, true)),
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
	parsers := parser.DefaultInlineParsers()
	parsers[1] = util.Prioritized(&linkParser{inner: parser.NewLinkParser(), spans: &spans, strict: strict}, 200)
	p := parser.NewParser(
		parser.WithBlockParsers(parser.DefaultBlockParsers()...),
		parser.WithInlineParsers(parsers...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
	)
	tree := p.Parse(text.NewReader(source))
	var textSegs []MarkdownTextSegment
	err := ast.Walk(tree, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.LinkReferenceDefinition:
			if len(node.Destination) == 0 {
				return ast.WalkSkipChildren, nil
			}
			start := node.Pos()
			end := len(source)
			if lines := node.Lines(); lines.Len() > 0 {
				end = lines.At(lines.Len() - 1).Stop
			}
			colon := -1
			for i := start; i+1 < end; i++ {
				if source[i] == '\\' {
					i++
					continue
				}
				if source[i] == ']' && source[i+1] == ':' {
					colon = i + 2
					break
				}
			}
			if colon < 0 {
				if strict {
					return ast.WalkStop, fmt.Errorf("accepted Markdown reference has no source destination")
				}
				return ast.WalkSkipChildren, nil
			}
			offset := bytes.Index(source[colon:end], node.Destination)
			if offset < 0 {
				if strict {
					return ast.WalkStop, fmt.Errorf("accepted Markdown reference destination is missing")
				}
				spans = append(spans, MarkdownHrefSpan{
					Start: colon,
					End:   end,
					Value: string(util.URLEscape(node.Destination, true)),
				})
				return ast.WalkSkipChildren, nil
			}
			start = colon + offset
			destEnd := start + len(node.Destination)
			angle := start > colon && source[start-1] == '<' && destEnd < len(source) && source[destEnd] == '>'
			spans = append(spans, MarkdownHrefSpan{
				Start: start,
				End:   destEnd,
				Value: string(util.URLEscape(node.Destination, true)),
				Angle: angle,
			})
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock, *ast.FencedCodeBlock, *ast.HTMLBlock, *ast.CodeSpan, *ast.Link, *ast.Image, *ast.AutoLink, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			if collectText {
				seg := node.Segment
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
	parsers := parser.DefaultInlineParsers()
	parsers[2] = util.Prioritized(&channelAutoLinkParser{inner: parser.NewAutoLinkParser(), spans: &spans}, 300)
	p := parser.NewParser(
		parser.WithBlockParsers(parser.DefaultBlockParsers()...),
		parser.WithInlineParsers(parsers...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
	)
	p.Parse(text.NewReader(source))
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
// and bare-URI boundary as workspace document writes.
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
