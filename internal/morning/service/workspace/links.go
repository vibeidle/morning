package workspace

import (
	"bytes"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/yuin/goldmark/util"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
)

type reference struct {
	node base.WorkspaceNodeID
	row  base.WorkspaceRowID
}

func parseReference(format, value string) (reference, error) {
	switch format {
	case "file-ref":
		id, err := uri.ParseFileURI(value)
		if err != nil {
			return reference{}, model.WorkspaceFailure("invalid_field", "Invalid "+format+" identity")
		}
		return reference{node: id}, nil
	case "row-ref":
		ref, err := uri.ParseRowURI(value)
		if err != nil {
			return reference{}, model.WorkspaceFailure("invalid_field", "Invalid "+format+" identity")
		}
		return reference{node: ref.NodeID, row: ref.RowID}, nil
	case "identity-ref", "session-ref", "message-ref":
		if err := uri.ValidateFormat(format, value); err != nil {
			return reference{}, model.WorkspaceFailure("invalid_field", "Invalid "+format+" identity")
		}
		return reference{}, nil
	default:
		return reference{}, model.WorkspaceFailure("invalid_field", "Invalid "+format+" identity")
	}
}

type hrefSpan = mention.MarkdownHrefSpan

func hasMarkdownLinks(content string) bool {
	return mention.HasMarkdownLinks(content)
}

// markdownHrefs returns exact destination byte spans for parser-recognized links, including references
// with escaped labels, plus a post-parse AST Text-node fallback for absolute Library paths containing
// spaces or parentheses when resolvePath confirms a real node exists.
func markdownHrefs(content string, resolvePath func(string) (bool, error)) ([]hrefSpan, error) {
	spans, textSegs, err := mention.ParseMarkdownHrefs(content, resolvePath != nil)
	if err != nil || len(spans) == 0 && len(textSegs) == 0 {
		return spans, err
	}
	if resolvePath != nil && len(textSegs) > 0 {
		source := []byte(content)
		type byteRun struct{ start, end int }
		runs := make([]byteRun, 0, len(textSegs))
		cur := byteRun{start: textSegs[0].Start, end: textSegs[0].Stop}
		prevBreak := textSegs[0].LineBreak
		for _, seg := range textSegs[1:] {
			if !prevBreak && (seg.Start == cur.end || (seg.Start == cur.end+1 && source[cur.end] == '\\')) {
				cur.end = seg.Stop
			} else {
				runs = append(runs, cur)
				cur = byteRun{start: seg.Start, end: seg.Stop}
			}
			prevBreak = seg.LineBreak
		}
		runs = append(runs, cur)
		for _, run := range runs {
			fallback, err := fallbackMarkdownHrefs(source, run.start, run.end, resolvePath)
			if err != nil {
				return nil, err
			}
			spans = append(spans, fallback...)
		}
	}
	slices.SortFunc(spans, func(a, b hrefSpan) int { return a.Start - b.Start })
	return spans, nil
}

func hasOpenBracketOnLine(source []byte, closeBracket int) bool {
	lineStart := bytes.LastIndexByte(source[:closeBracket], '\n') + 1
	for i := lineStart; i < closeBracket; i++ {
		if source[i] == '\\' {
			i++
			continue
		}
		if source[i] == '[' {
			return true
		}
	}
	return false
}

func unescapeFallbackDest(raw string) string {
	if !strings.ContainsRune(raw, '\\') {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) && (raw[i+1] == '(' || raw[i+1] == ')' || raw[i+1] == '\\') {
			i++
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func fallbackMarkdownHrefs(source []byte, runStart, runEnd int, resolvePath func(string) (bool, error)) ([]hrefSpan, error) {
	var out []hrefSpan
	i := runStart
	for i+2 < runEnd {
		rel := bytes.Index(source[i:runEnd], []byte("](/"))
		if rel < 0 {
			break
		}
		pos := i + rel
		if !hasOpenBracketOnLine(source, pos) {
			i = pos + 3
			continue
		}
		destStart := pos + 2
		depth := 0
		var candidates []int
		for j := destStart; j < runEnd; j++ {
			ch := source[j]
			if ch == '\n' || ch == '\r' {
				break
			}
			if ch == '\\' && j+1 < runEnd && (source[j+1] == '(' || source[j+1] == ')' || source[j+1] == '\\') {
				j++
				continue
			}
			if ch == ']' && j+1 < runEnd && source[j+1] == '(' {
				break
			}
			if ch == '(' {
				depth++
				continue
			}
			if ch == ')' {
				if depth > 0 {
					depth--
					continue
				}
				candidates = append(candidates, j)
				if len(candidates) >= 8 {
					break
				}
			}
		}
		matched := false
		for _, destEnd := range slices.Backward(candidates) {

			unescaped := unescapeFallbackDest(string(source[destStart:destEnd]))
			escaped := string(util.URLEscape([]byte(unescaped), true))
			u, err := url.Parse(escaped)
			if err != nil || u.Scheme != "" || u.Host != "" || u.RawQuery != "" || u.Path == "" {
				continue
			}
			if u.Fragment != "" && base.WorkspaceRowID(u.Fragment).Validate() != nil {
				continue
			}
			p, err := relativePath("", escaped)
			if err != nil {
				continue
			}
			ok, err := resolvePath(p)
			if err != nil {
				return nil, err
			}
			if ok {
				span := hrefSpan{Start: destStart, End: destEnd, Value: escaped}
				if openIdx, isEmpty := mention.EmptyInlineLinkStart(source, pos); isEmpty && destEnd+1 <= len(source) {
					span.EmptyLink = true
					span.EmptyLinkStart = openIdx
					span.EmptyLinkEnd = destEnd + 1
				}
				out = append(out, span)
				i = destEnd + 1
				matched = true
				break
			}
		}
		if !matched {
			i = pos + 3
		}
	}
	return out, nil
}

func relativePath(document, href string) (string, error) {
	u, e := url.Parse(href)
	if e != nil || u.Scheme != "" || u.Host != "" || u.RawQuery != "" {
		return "", fmt.Errorf("not a virtual path")
	}
	parts := []string{}
	if !strings.HasPrefix(u.Path, "/") {
		parts = strings.Split(strings.TrimPrefix(path.Dir(document), "/"), "/")
		if len(parts) == 1 && parts[0] == "" {
			parts = nil
		}
	}
	for segment := range strings.SplitSeq(strings.TrimPrefix(u.EscapedPath(), "/"), "/") {
		v, e := url.PathUnescape(segment)
		if e != nil || strings.ContainsAny(v, "/\\\x00\r\n") {
			return "", fmt.Errorf("invalid path segment")
		}
		switch v {
		case "", ".":
			continue
		case "..":
			if len(parts) == 0 {
				return "", fmt.Errorf("path escapes the virtual root")
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, v)
		}
	}
	return "/" + strings.Join(parts, "/"), nil
}

// linkResolver caches and batch-preloads workspace link targets within one transaction.
type linkResolver struct {
	w                *db.WorkspaceTx
	identityResolved map[string]string
	identityFetched  map[string]bool
	nodesByID        map[base.WorkspaceNodeID]db.WorkspaceNodeSummary
	nodesFetched     map[base.WorkspaceNodeID]bool
	rowsExist        map[base.WorkspaceNodeID]map[base.WorkspaceRowID]bool
	rowsFetched      map[base.WorkspaceNodeID]map[base.WorkspaceRowID]bool
	pathNodeID       map[string]base.WorkspaceNodeID
	pathFetched      map[string]bool
}

func newLinkResolver(w *db.WorkspaceTx) *linkResolver {
	return &linkResolver{
		w:                w,
		identityResolved: map[string]string{},
		identityFetched:  map[string]bool{},
		nodesByID:        map[base.WorkspaceNodeID]db.WorkspaceNodeSummary{},
		nodesFetched:     map[base.WorkspaceNodeID]bool{},
		rowsExist:        map[base.WorkspaceNodeID]map[base.WorkspaceRowID]bool{},
		rowsFetched:      map[base.WorkspaceNodeID]map[base.WorkspaceRowID]bool{},
		pathNodeID:       map[string]base.WorkspaceNodeID{},
		pathFetched:      map[string]bool{},
	}
}

func (r *linkResolver) preloadSpans(spans []hrefSpan) error {
	if len(spans) == 0 {
		return nil
	}
	var identityURIs []string
	seenID := map[string]bool{}
	var nodeIDs []base.WorkspaceNodeID
	seenNode := map[base.WorkspaceNodeID]bool{}
	rowsByTable := map[base.WorkspaceNodeID][]base.WorkspaceRowID{}
	seenRow := map[batchRow]bool{}

	for _, span := range spans {
		href := span.Value
		if !strings.HasPrefix(href, "morning://") {
			continue
		}
		u, err := url.Parse(href)
		if err != nil {
			continue
		}
		switch u.Host {
		case "channels":
			if canonical, _, err := uri.NormalizeIdentityURI(href); err == nil {
				if !r.identityFetched[canonical] && !seenID[canonical] {
					seenID[canonical] = true
					identityURIs = append(identityURIs, canonical)
				}
			}
		case "files":
			if id, err := uri.ParseFileURI(href); err == nil {
				if !r.nodesFetched[id] && !seenNode[id] {
					seenNode[id] = true
					nodeIDs = append(nodeIDs, id)
				}
			}
		case "tables":
			if ref, err := uri.ParseRowURI(href); err == nil {
				if !r.nodesFetched[ref.NodeID] && !seenNode[ref.NodeID] {
					seenNode[ref.NodeID] = true
					nodeIDs = append(nodeIDs, ref.NodeID)
				}
				key := batchRow{table: ref.NodeID, row: ref.RowID}
				if !r.rowsFetched[ref.NodeID][ref.RowID] && !seenRow[key] {
					seenRow[key] = true
					rowsByTable[ref.NodeID] = append(rowsByTable[ref.NodeID], ref.RowID)
				}
			}
		}
	}

	for chunk := range slices.Chunk(identityURIs, refBatchChunkSize) {
		resolved, err := r.w.ResolveIdentityURIs(chunk)
		if err != nil {
			return err
		}
		for _, u := range chunk {
			r.identityFetched[u] = true
			if res, ok := resolved[u]; ok {
				r.identityResolved[u] = res
			}
		}
	}
	for chunk := range slices.Chunk(nodeIDs, refBatchChunkSize) {
		loaded, err := r.w.WorkspaceNodesWithPaths(chunk)
		if err != nil {
			return err
		}
		for _, id := range chunk {
			r.nodesFetched[id] = true
			if info, ok := loaded[id]; ok {
				r.nodesByID[id] = info
			}
		}
	}
	for tid, rids := range rowsByTable {
		if r.rowsExist[tid] == nil {
			r.rowsExist[tid] = map[base.WorkspaceRowID]bool{}
		}
		if r.rowsFetched[tid] == nil {
			r.rowsFetched[tid] = map[base.WorkspaceRowID]bool{}
		}
		for chunk := range slices.Chunk(rids, refBatchChunkSize) {
			found, err := r.w.WorkspaceRowsExistByID(tid, chunk)
			if err != nil {
				return err
			}
			for _, rid := range chunk {
				r.rowsFetched[tid][rid] = true
				if found[rid] {
					r.rowsExist[tid][rid] = true
				}
			}
		}
	}
	return nil
}

func (r *linkResolver) resolveIdentity(canonical string) (string, bool, error) {
	if !r.identityFetched[canonical] {
		resolved, found, err := r.w.ResolveIdentityURI(canonical)
		if err != nil {
			return "", false, err
		}
		r.identityFetched[canonical] = true
		if found {
			r.identityResolved[canonical] = resolved
		}
	}
	res, ok := r.identityResolved[canonical]
	return res, ok, nil
}

func (r *linkResolver) lookupNodeSummary(id base.WorkspaceNodeID) (db.WorkspaceNodeSummary, bool, error) {
	if !r.nodesFetched[id] {
		loaded, err := r.w.WorkspaceNodesWithPaths([]base.WorkspaceNodeID{id})
		if err != nil {
			return db.WorkspaceNodeSummary{}, false, err
		}
		r.nodesFetched[id] = true
		if info, ok := loaded[id]; ok {
			r.nodesByID[id] = info
		}
	}
	info, ok := r.nodesByID[id]
	return info, ok, nil
}

func (r *linkResolver) lookupNodeByPath(p string) (base.WorkspaceNodeID, bool, error) {
	if !r.pathFetched[p] {
		node, err := r.w.Node(model.WorkspaceTarget{Path: p})
		if err != nil {
			if b := business(err); b != nil && b.Code == "not_found" {
				r.pathFetched[p] = true
				return "", false, nil
			}
			return "", false, err
		}
		r.pathFetched[p] = true
		r.pathNodeID[p] = node.ID
		if !r.nodesFetched[node.ID] {
			nodePath, err := r.w.Path(node)
			if err != nil {
				return "", false, err
			}
			r.nodesFetched[node.ID] = true
			r.nodesByID[node.ID] = db.WorkspaceNodeSummary{ID: node.ID, Kind: node.Kind, Path: nodePath}
		}
	}
	id, ok := r.pathNodeID[p]
	return id, ok && id != "", nil
}

func (r *linkResolver) rowExists(tid base.WorkspaceNodeID, rid base.WorkspaceRowID) (bool, error) {
	if !r.rowsFetched[tid][rid] {
		_, ok, err := r.w.Row(tid, rid)
		if err != nil {
			return false, err
		}
		if r.rowsFetched[tid] == nil {
			r.rowsFetched[tid] = map[base.WorkspaceRowID]bool{}
		}
		if r.rowsExist[tid] == nil {
			r.rowsExist[tid] = map[base.WorkspaceRowID]bool{}
		}
		r.rowsFetched[tid][rid] = true
		if ok {
			r.rowsExist[tid][rid] = true
		}
	}
	return r.rowsExist[tid][rid], nil
}

type resolvedHrefPair struct {
	canonical   string
	displayed   string
	normLink    *model.WorkspaceLink
	displayLink *model.WorkspaceLink
}

func (r *linkResolver) resolveHrefPair(document, href string, displayOnly bool) (resolvedHrefPair, error) {
	u, err := url.Parse(href)
	if err != nil {
		return resolvedHrefPair{canonical: href, displayed: href}, nil
	}
	link := &model.WorkspaceLink{Input: href}
	if u.Scheme == "morning" && u.Host == "channels" {
		if ref, parseErr := uri.ParseMessageURI(href); parseErr == nil {
			canonical := uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
			link.Reference = canonical
			link.State = "resolved"
			dLink := *link
			dLink.Input = canonical
			return resolvedHrefPair{canonical: canonical, displayed: canonical, normLink: link, displayLink: &dLink}, nil
		}
		if ref, parseErr := uri.ParseSessionURI(href); parseErr == nil {
			canonical := uri.FormatSessionURI(ref.ChannelID, ref.SessionID)
			link.Reference = canonical
			link.State = "resolved"
			dLink := *link
			dLink.Input = canonical
			return resolvedHrefPair{canonical: canonical, displayed: canonical, normLink: link, displayLink: &dLink}, nil
		}
		if canonical, _, parseErr := uri.NormalizeIdentityURI(href); parseErr == nil {
			resolved, found, existsErr := r.resolveIdentity(canonical)
			if existsErr != nil {
				return resolvedHrefPair{}, existsErr
			}
			if found {
				link.Reference = resolved
				link.State = "resolved"
				dLink := *link
				dLink.Input = resolved
				return resolvedHrefPair{canonical: resolved, displayed: resolved, normLink: link, displayLink: &dLink}, nil
			}
			link.Reference = canonical
			link.State = "broken"
			dLink := *link
			dLink.Input = canonical
			return resolvedHrefPair{canonical: canonical, displayed: canonical, normLink: link, displayLink: &dLink}, nil
		}
		return resolvedHrefPair{canonical: href, displayed: href}, nil
	}
	var ref reference
	formal := u.Scheme == "morning" && (u.Host == "files" || u.Host == "tables")
	if formal {
		format := "file-ref"
		if u.Host == "tables" {
			format = "row-ref"
		}
		ref, err = parseReference(format, href)
		if err != nil {
			return resolvedHrefPair{}, err
		}
	} else {
		if u.Scheme != "" || u.Host != "" || u.RawQuery != "" || u.Path == "" {
			return resolvedHrefPair{canonical: href, displayed: href}, nil
		}
		if u.Fragment != "" && base.WorkspaceRowID(u.Fragment).Validate() != nil {
			return resolvedHrefPair{canonical: href, displayed: href}, nil
		}
		p, e := relativePath(document, href)
		if e != nil {
			link.State = "unresolved"
			dLink := *link
			return resolvedHrefPair{canonical: href, displayed: href, normLink: link, displayLink: &dLink}, nil
		}
		nodeID, found, e := r.lookupNodeByPath(p)
		if e != nil {
			return resolvedHrefPair{}, e
		}
		if !found {
			link.State = "unresolved"
			dLink := *link
			return resolvedHrefPair{canonical: href, displayed: href, normLink: link, displayLink: &dLink}, nil
		}
		ref.node = nodeID
		ref.row = base.WorkspaceRowID(u.Fragment)
	}
	link.Reference = "morning://files/" + string(ref.node)
	if ref.row != "" {
		link.Reference = "morning://tables/" + string(ref.node) + "/rows/" + string(ref.row)
	}
	summary, found, err := r.lookupNodeSummary(ref.node)
	if err != nil {
		return resolvedHrefPair{}, err
	}
	if !found {
		link.State = "broken"
		if displayOnly {
			dLink := *link
			dLink.Input = link.Reference
			return resolvedHrefPair{canonical: link.Reference, displayed: link.Reference, normLink: link, displayLink: &dLink}, nil
		}
		return resolvedHrefPair{}, model.WorkspaceFailure("not_found", "New formal link target is missing")
	}
	if ref.row != "" {
		ok, e := r.rowExists(summary.ID, ref.row)
		if e != nil {
			return resolvedHrefPair{}, e
		}
		if !ok {
			if !formal {
				link.State = "unresolved"
				link.Reference = ""
				dLink := *link
				return resolvedHrefPair{canonical: href, displayed: href, normLink: link, displayLink: &dLink}, nil
			}
			link.State = "broken"
			if displayOnly {
				dLink := *link
				dLink.Input = link.Reference
				return resolvedHrefPair{canonical: link.Reference, displayed: link.Reference, normLink: link, displayLink: &dLink}, nil
			}
			return resolvedHrefPair{}, model.WorkspaceFailure("not_found", "New row link target is missing")
		}
	}
	link.Path = summary.Path
	link.State = "resolved"
	pathOnly := link.Path
	if ref.row != "" {
		link.Path += "#" + string(ref.row)
	}
	dLink := *link
	dLink.Input = link.Reference
	return resolvedHrefPair{
		canonical:   link.Reference,
		displayed:   displayHref(pathOnly, ref.row),
		normLink:    link,
		displayLink: &dLink,
	}, nil
}

func displayHref(p string, row base.WorkspaceRowID) string {
	u := url.URL{Path: p}
	value := strings.NewReplacer("(", "%28", ")", "%29").Replace(u.EscapedPath())
	if row != "" {
		value += "#" + string(row)
	}
	return value
}

func (r *linkResolver) pathExists(p string) (bool, error) {
	_, ok, err := r.lookupNodeByPath(p)
	return ok, err
}

func (r *linkResolver) transformLinks(document, content string, display bool, existing ...string) (string, []model.WorkspaceLink, []hrefSpan, error) {
	if !hasMarkdownLinks(content) {
		return content, []model.WorkspaceLink{}, nil, nil
	}
	spans, err := markdownHrefs(content, r.pathExists)
	if err != nil {
		return "", nil, nil, err
	}
	if len(spans) == 0 {
		return content, []model.WorkspaceLink{}, spans, nil
	}
	if err := r.preloadSpans(spans); err != nil {
		return "", nil, nil, err
	}
	var known map[string]bool
	isKnown := func(val string) (bool, error) {
		if known == nil {
			known = map[string]bool{}
			for _, old := range existing {
				prior, e := markdownHrefs(old, r.pathExists)
				if e != nil {
					return false, e
				}
				for _, h := range prior {
					known[h.Value] = true
				}
			}
		}
		return known[val], nil
	}
	links := []model.WorkspaceLink{}
	var out strings.Builder
	cursor := 0
	for _, span := range spans {
		if span.Start < cursor {
			continue
		}
		pair, err := r.resolveHrefPair(document, span.Value, display)
		if err != nil && !display && strings.HasPrefix(span.Value, "morning://") {
			if e := business(err); e != nil && e.Code == "not_found" {
				ok, kErr := isKnown(span.Value)
				if kErr != nil {
					return "", nil, nil, kErr
				}
				if ok {
					pair, err = r.resolveHrefPair(document, span.Value, true)
				}
			}
		}
		if err != nil {
			return "", nil, nil, err
		}
		if !display && span.EmptyLink && pair.normLink != nil && strings.HasPrefix(pair.canonical, "morning://") && span.EmptyLinkStart >= cursor && span.EmptyLinkEnd <= len(content) {
			out.WriteString(content[cursor:span.EmptyLinkStart])
			out.WriteString("<" + pair.canonical + ">")
			links = append(links, *pair.normLink)
			cursor = span.EmptyLinkEnd
			continue
		}
		replaceStart, replaceEnd := span.Start, span.End
		if span.Angle && pair.normLink != nil && pair.normLink.State == "resolved" && replaceStart > cursor && replaceEnd < len(content) {
			replaceStart--
			replaceEnd++
		}
		out.WriteString(content[cursor:replaceStart])
		if pair.normLink != nil {
			if display {
				out.WriteString(pair.displayed)
				links = append(links, *pair.normLink)
			} else {
				out.WriteString(pair.canonical)
				links = append(links, *pair.normLink)
			}
		} else {
			out.WriteString(content[replaceStart:replaceEnd])
		}
		cursor = replaceEnd
	}
	out.WriteString(content[cursor:])
	return out.String(), links, spans, nil
}

// transformBoth parses Markdown once and computes both canonical stored content and displayed
// presentation + links in one pass so write paths avoid redundant Goldmark AST passes.
func (r *linkResolver) transformBoth(document, content string, existing ...string) (canonical string, displayed string, normLinks []model.WorkspaceLink, displayLinks []model.WorkspaceLink, spans []hrefSpan, err error) {
	if !hasMarkdownLinks(content) {
		return content, content, []model.WorkspaceLink{}, []model.WorkspaceLink{}, nil, nil
	}
	spans, err = markdownHrefs(content, r.pathExists)
	if err != nil {
		return "", "", nil, nil, nil, err
	}
	if len(spans) == 0 {
		return content, content, []model.WorkspaceLink{}, []model.WorkspaceLink{}, spans, nil
	}
	if err = r.preloadSpans(spans); err != nil {
		return "", "", nil, nil, nil, err
	}
	var known map[string]bool
	isKnown := func(val string) (bool, error) {
		if known == nil {
			known = map[string]bool{}
			for _, old := range existing {
				prior, e := markdownHrefs(old, r.pathExists)
				if e != nil {
					return false, e
				}
				for _, h := range prior {
					known[h.Value] = true
				}
			}
		}
		return known[val], nil
	}
	normLinks = []model.WorkspaceLink{}
	displayLinks = []model.WorkspaceLink{}
	var canonOut, dispOut strings.Builder
	cursor := 0
	for _, span := range spans {
		if span.Start < cursor {
			continue
		}
		pair, resolveErr := r.resolveHrefPair(document, span.Value, false)
		if resolveErr != nil && strings.HasPrefix(span.Value, "morning://") {
			if e := business(resolveErr); e != nil && e.Code == "not_found" {
				ok, kErr := isKnown(span.Value)
				if kErr != nil {
					return "", "", nil, nil, nil, kErr
				}
				if ok {
					pair, resolveErr = r.resolveHrefPair(document, span.Value, true)
				}
			}
		}
		if resolveErr != nil {
			return "", "", nil, nil, nil, resolveErr
		}
		if span.EmptyLink && pair.normLink != nil && strings.HasPrefix(pair.canonical, "morning://") && span.EmptyLinkStart >= cursor && span.EmptyLinkEnd <= len(content) {
			canonOut.WriteString(content[cursor:span.EmptyLinkStart])
			dispOut.WriteString(content[cursor:span.EmptyLinkStart])
			autolink := "<" + pair.canonical + ">"
			canonOut.WriteString(autolink)
			dispOut.WriteString(autolink)
			normLinks = append(normLinks, *pair.normLink)
			cursor = span.EmptyLinkEnd
			continue
		}
		replaceStart, replaceEnd := span.Start, span.End
		if span.Angle && pair.normLink != nil && pair.normLink.State == "resolved" && replaceStart > cursor && replaceEnd < len(content) {
			replaceStart--
			replaceEnd++
		}
		canonOut.WriteString(content[cursor:replaceStart])
		dispOut.WriteString(content[cursor:replaceStart])
		if pair.normLink != nil {
			canonOut.WriteString(pair.canonical)
			dispOut.WriteString(pair.displayed)
			normLinks = append(normLinks, *pair.normLink)
			displayLinks = append(displayLinks, *pair.displayLink)
		} else {
			raw := content[replaceStart:replaceEnd]
			canonOut.WriteString(raw)
			dispOut.WriteString(raw)
		}
		cursor = replaceEnd
	}
	canonOut.WriteString(content[cursor:])
	dispOut.WriteString(content[cursor:])
	return canonOut.String(), dispOut.String(), normLinks, displayLinks, spans, nil
}

func presentNodeWithResolver(r *linkResolver, node model.WorkspaceNode) (model.WorkspaceNodeView, []hrefSpan, error) {
	p, err := r.w.Path(node)
	if err != nil {
		return model.WorkspaceNodeView{}, nil, err
	}
	view := model.WorkspaceNodeView{Node: node, Path: p, ETag: db.WorkspaceETag(node)}
	var spans []hrefSpan
	if node.Kind == "document" {
		view.Node.Content, view.Links, spans, err = r.transformLinks(p, node.Content, true)
		if err != nil {
			return view, nil, err
		}
		hash, err := digest([]any{node.ID, node.Revision, view.Node.Content, view.Links})
		if err != nil {
			return view, nil, err
		}
		view.ETag = hash
	}
	return view, spans, nil
}

func presentNode(w *db.WorkspaceTx, node model.WorkspaceNode) (model.WorkspaceNodeView, error) {
	view, _, err := presentNodeWithResolver(newLinkResolver(w), node)
	return view, err
}

func guardNode(w *db.WorkspaceTx, node model.WorkspaceNode, etag string) (model.WorkspaceNodeView, error) {
	view, err := presentNode(w, node)
	if err != nil {
		return view, err
	}
	if etag == "" || etag != view.ETag {
		return view, &model.WorkspaceError{Code: "etag_conflict", Message: "Read the current displayed document before writing", CurrentETag: view.ETag}
	}
	return view, nil
}

// finalizeDocumentSave performs one-pass link normalization, single persistence, identity ref sync,
// and ETag computation for single-document write operations (WriteFile, EditDocument, single-section patch).
func finalizeDocumentSave(
	w *db.WorkspaceTx,
	node model.WorkspaceNode,
	docPath string,
	rawText string,
	existingContent string,
	destination string,
	isCreate bool,
	item *model.WorkspaceWriteItem,
) (model.WorkspaceNode, error) {
	resolver := newLinkResolver(w)
	var canonical, displayed string
	var normLinks, displayLinks []model.WorkspaceLink
	var spans []hrefSpan
	var err error
	if isCreate {
		canonical, displayed, normLinks, displayLinks, spans, err = resolver.transformBoth(docPath, rawText)
		if err != nil {
			return node, err
		}
		node, err = w.CreateNode(docPath, "document", canonical)
		if err != nil {
			return node, err
		}
		hasSelfUnresolved := false
		for _, l := range normLinks {
			if l.State == "unresolved" {
				if target, pErr := relativePath(docPath, l.Input); pErr == nil && target == docPath {
					hasSelfUnresolved = true
					break
				}
			}
		}
		if hasSelfUnresolved {
			resolver = newLinkResolver(w)
			canonical, displayed, normLinks, displayLinks, spans, err = resolver.transformBoth(docPath, rawText)
			if err != nil {
				return node, err
			}
			node, err = w.SaveNode(node, canonical, "")
			if err != nil {
				return node, err
			}
		}
	} else {
		canonical, displayed, normLinks, displayLinks, spans, err = resolver.transformBoth(docPath, rawText, existingContent)
		if err != nil {
			return node, err
		}
		previous := node.Revision
		node, err = w.SaveNode(node, canonical, destination)
		if err != nil {
			return node, err
		}
		if destination != "" {
			newPath, pErr := w.Path(node)
			if pErr != nil {
				return node, pErr
			}
			if newPath != docPath {
				docPath = newPath
				resolver = newLinkResolver(w)
				displayed, displayLinks, _, err = resolver.transformLinks(docPath, node.Content, true)
				if err != nil {
					return node, err
				}
			}
		}
		item.Status = "applied"
		if node.Revision == previous {
			item.Status = "unchanged"
		}
	}
	if len(displayed) > 4<<20 {
		return node, model.WorkspaceLimit("document", "bytes", len(displayed), 4<<20)
	}
	if err = syncDocumentIdentityRefsWithSpans(w, node.ID, normLinks, rawText, spans); err != nil {
		return node, err
	}
	etag, err := digest([]any{node.ID, node.Revision, displayed, displayLinks})
	if err != nil {
		return node, err
	}
	item.NodeID = node.ID
	item.ETag = etag
	if len(normLinks) > 0 {
		item.NormalizedLinks = normLinks
	} else {
		item.NormalizedLinks = nil
	}
	if isCreate {
		item.Status = "applied"
	}
	return node, nil
}

type patchWriteObserver struct {
	onTransform func(stage, docPath string)
	onSaveNode  func(stage string, nodeID base.WorkspaceNodeID)
}

type pendingDocument struct {
	docPath         string
	oldPath         string
	rawContent      string
	previousContent string
	moveTo          string
	patchLine       int
	isCreate        bool
	unchanged       bool
	item            *model.WorkspaceWriteItem
}

type patchExecState struct {
	pending  map[base.WorkspaceNodeID]pendingDocument
	observer *patchWriteObserver
}

func newPatchExecState(observer *patchWriteObserver) *patchExecState {
	return &patchExecState{
		pending:  map[base.WorkspaceNodeID]pendingDocument{},
		observer: observer,
	}
}

// finalizeDocuments resolves forward links only after every atomic-unit target exists, then returns commit-time guards.
func finalizeDocuments(w *db.WorkspaceTx, result *model.WorkspaceWriteResult) error {
	return finalizeDocumentsWithState(w, result, nil)
}

func finalizeDocumentItem(
	w *db.WorkspaceTx,
	resolver *linkResolver,
	node model.WorkspaceNode,
	item *model.WorkspaceWriteItem,
	pd pendingDocument,
	hasPending bool,
	state *patchExecState,
) error {
	var p, rawContent, existing, moveTo string
	var err error
	if hasPending {
		if pd.moveTo != "" {
			p = pd.moveTo
		} else {
			p, err = w.Path(node)
			if err != nil {
				return err
			}
		}
		rawContent = pd.rawContent
		existing = pd.previousContent
		moveTo = pd.moveTo
	} else {
		p, err = w.Path(node)
		if err != nil {
			return err
		}
		rawContent = node.Content
		existing = rawContent
	}
	if state != nil && state.observer != nil && state.observer.onTransform != nil {
		state.observer.onTransform("finalizeDocuments", p)
	}
	canonical, displayed, normLinks, displayLinks, spans, err := resolver.transformBoth(p, rawContent, existing)
	if err != nil {
		return err
	}
	if state != nil && state.observer != nil && state.observer.onSaveNode != nil {
		state.observer.onSaveNode("finalizeDocuments", node.ID)
	}
	previousRevision := node.Revision
	node, err = w.SaveNode(node, canonical, moveTo)
	if err != nil {
		return err
	}
	if len(displayed) > 4<<20 {
		return model.WorkspaceLimit("document", "bytes", len(displayed), 4<<20)
	}
	if err = syncDocumentIdentityRefsWithSpans(w, node.ID, normLinks, rawContent, spans); err != nil {
		return err
	}
	if len(normLinks) > 0 {
		item.NormalizedLinks = normLinks
	} else {
		item.NormalizedLinks = nil
	}
	if hasPending && !pd.isCreate {
		if node.Revision == previousRevision {
			item.Status = "unchanged"
		} else {
			item.Status = "applied"
		}
	}
	etag, err := digest([]any{node.ID, node.Revision, displayed, displayLinks})
	if err != nil {
		return err
	}
	item.ETag = etag
	return nil
}

func finalizePendingDocument(w *db.WorkspaceTx, node model.WorkspaceNode, pd pendingDocument, state *patchExecState) error {
	resolver := newLinkResolver(w)
	if pd.moveTo != "" {
		resolver.pathFetched[pd.oldPath] = true
		resolver.pathFetched[pd.moveTo] = true
		resolver.pathNodeID[pd.moveTo] = node.ID
		resolver.nodesFetched[node.ID] = true
		resolver.nodesByID[node.ID] = db.WorkspaceNodeSummary{ID: node.ID, Kind: "document", Path: pd.moveTo}
	}
	delete(state.pending, node.ID)
	item := pd.item
	if item == nil {
		item = &model.WorkspaceWriteItem{NodeID: node.ID, Status: "applied"}
	}
	return finalizeDocumentItem(w, resolver, node, item, pd, true, state)
}

func finalizeDocumentsWithState(w *db.WorkspaceTx, result *model.WorkspaceWriteResult, state *patchExecState) (err error) {
	deleted := map[base.WorkspaceNodeID]bool{}
	for _, item := range result.Items {
		if item.Status == "applied" && item.RowID == "" && (item.Action == "delete" || item.Action == "rmdir") {
			deleted[item.NodeID] = true
		}
	}
	var current *model.WorkspaceWriteItem
	var currentLine int
	defer func() {
		if err != nil && current != nil {
			current.Status = "failed"
			current.Error = business(err)
			if current.Error != nil && current.Error.PatchLine == 0 && currentLine > 0 {
				current.Error.PatchLine = currentLine
			}
		}
	}()
	resolver := newLinkResolver(w)
	if state != nil {
		for id, pd := range state.pending {
			if pd.moveTo != "" && !deleted[id] {
				resolver.pathFetched[pd.oldPath] = true
			}
		}
		for id, pd := range state.pending {
			if pd.moveTo != "" && !deleted[id] {
				resolver.pathFetched[pd.moveTo] = true
				resolver.pathNodeID[pd.moveTo] = id
				resolver.nodesFetched[id] = true
				resolver.nodesByID[id] = db.WorkspaceNodeSummary{ID: id, Kind: "document", Path: pd.moveTo}
			}
		}
	}
	for i := range result.Items {
		item := &result.Items[i]
		if item.NodeID == "" || item.Status != "applied" && item.Status != "unchanged" || !slices.Contains([]string{"write", "move", "add", "update", "mkdir", "movedir"}, item.Action) || item.RowID != "" {
			continue
		}
		if deleted[item.NodeID] {
			item.ETag, item.NormalizedLinks = "", nil
			continue
		}
		current = item
		currentLine = 0
		node, err := w.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: item.NodeID}})
		if err != nil {
			return err
		}
		if node.Kind == "document" {
			var pd pendingDocument
			var hasPending bool
			if state != nil {
				pd, hasPending = state.pending[node.ID]
				if hasPending {
					currentLine = pd.patchLine
					delete(state.pending, node.ID)
				}
			}
			if err := finalizeDocumentItem(w, resolver, node, item, pd, hasPending, state); err != nil {
				return err
			}
			continue
		}
		item.ETag = db.WorkspaceETag(node)
	}
	return nil
}
