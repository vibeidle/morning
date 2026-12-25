package pluginview

import (
	"bytes"
	"compress/gzip"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"

	"golang.org/x/net/html"
)

var nonceAttribute = regexp.MustCompile(`nonce="([^"]+)"`)

func renderPreparedResponse(tb testing.TB, doc *PreparedDocument, nonce, scheme string) ([]byte, string) {
	tb.Helper()
	return renderPreparedResponseWithOptions(tb, doc, RenderOptions{Nonce: ResolveNonce(nonce), Scheme: scheme})
}

func renderPreparedResponseWithOptions(tb testing.TB, doc *PreparedDocument, opts RenderOptions) ([]byte, string) {
	tb.Helper()
	resolvedNonce := opts.Nonce
	if resolvedNonce == "" {
		resolvedNonce = doc.Nonce()
	} else {
		resolvedNonce = ResolveNonce(resolvedNonce)
	}
	opts.Nonce = resolvedNonce
	var buf bytes.Buffer
	n, err := doc.WriteResponseWithOptions(&buf, opts)
	if err != nil {
		tb.Fatalf("WriteResponseWithOptions failed: %v", err)
	}
	if int(n) != doc.ContentLengthWithOptions(opts) {
		tb.Fatalf("WriteResponseWithOptions bytes = %d, ContentLengthWithOptions = %d", n, doc.ContentLengthWithOptions(opts))
	}
	return buf.Bytes(), Policy(resolvedNonce)
}

func wantUnifiedPolicy(nonce string) string {
	return strings.Join([]string{
		"sandbox allow-scripts",
		"default-src * data: blob:",
		"script-src 'nonce-" + nonce + "' 'wasm-unsafe-eval'",
		"style-src * 'unsafe-inline' data: blob:",
		"img-src * data: blob:",
		"media-src * data: blob:",
		"font-src * data: blob:",
		"connect-src * data: blob:",
		"worker-src blob:",
		"object-src 'none'",
		"form-action 'none'",
		"frame-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'self'",
	}, "; ")
}

func TestPrepareDocumentNoncesScriptsAndEmitsUnifiedPolicy(t *testing.T) {
	t.Parallel()
	document := []byte(`<!doctype html><html><head><link rel="stylesheet" href="https://cdn.example.com/app.css"><link rel="stylesheet" href="data:text/css;base64,cHt9"><style>body{color:red}</style></head><body><script>window.ran = 1</script><script type="module">import.meta</script><p style="color:green">ok</p></body></html>`)
	prepared, err := PrepareDocument(document, PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, policy := renderPreparedResponse(t, prepared, "", "")
	page := string(pageBytes)
	matches := nonceAttribute.FindAllStringSubmatch(page, -1)
	if len(matches) != 4 {
		t.Fatalf("want a nonce on bridge + morning-kit + two scripts, got %d: %s", len(matches), page)
	}
	nonce := matches[0][1]
	for _, match := range matches {
		if match[1] != nonce {
			t.Fatalf("one response must use one nonce: %s", page)
		}
	}
	if want := wantUnifiedPolicy(nonce); policy != want {
		t.Fatalf("unified policy mismatch:\ngot:  %s\nwant: %s", policy, want)
	}
	for _, required := range []string{
		"sandbox allow-scripts",
		"script-src 'nonce-" + nonce + "' 'wasm-unsafe-eval';",
		"style-src * 'unsafe-inline' data: blob:",
		"connect-src * data: blob:",
		"worker-src blob:",
		"object-src 'none'",
		"form-action 'none'",
		"frame-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'self'",
	} {
		if !strings.Contains(policy, required) {
			t.Errorf("policy lacks %q: %s", required, policy)
		}
	}
	for _, forbidden := range []string{
		"allow-same-origin",
		"allow-top-navigation",
		"allow-popups",
		"style-src 'nonce-",
	} {
		if strings.Contains(policy, forbidden) {
			t.Errorf("policy must not contain %q: %s", forbidden, policy)
		}
	}
	for directive := range strings.SplitSeq(policy, ";") {
		trimmed := strings.TrimSpace(directive)
		if strings.HasPrefix(trimmed, "script-src ") && strings.Contains(trimmed, "blob:") {
			t.Fatalf("script-src must never include blob: (prevents nonce bypass): %s", trimmed)
		}
	}
	if !strings.Contains(page, `href="https://cdn.example.com/app.css"`) || !strings.Contains(page, "p{}") {
		t.Fatalf("stylesheets were not preserved/inlined: %s", page)
	}
	if strings.Contains(page, `<style nonce=`) {
		t.Fatalf("styles must not be forced to carry a nonce: %s", page)
	}
	if !strings.Contains(page, `@layer morning-base { :where(html) { color-scheme: light; } }`) {
		t.Fatalf("default scheme must inject light color-scheme inside @layer morning-base: %s", page)
	}
	darkBytes, darkPolicy := renderPreparedResponse(t, prepared, "", SchemeDark)
	darkPage := string(darkBytes)
	if !strings.Contains(darkPage, `@layer morning-base { :where(html) { color-scheme: dark; } }`) {
		t.Fatalf("dark scheme must inject dark color-scheme inside @layer morning-base: %s", darkPage)
	}
	if nonceAttribute.FindStringSubmatch(darkPage)[1] == nonce || darkPolicy == policy {
		t.Fatalf("each response must use a fresh nonce")
	}
}

func TestPrepareDocumentRejectsExternalScripts(t *testing.T) {
	t.Parallel()
	for _, document := range []string{
		`<script src="https://example.com/a.js"></script>`,
		`<script src="http://127.0.0.1/a.js"></script>`,
		`<script src="/api/v1/me"></script>`,
		`<script src="data:text/html;base64,PHA+"></script>`,
	} {
		if doc, err := PrepareDocument([]byte(document), PrepareOptions{}); err == nil {
			page, _ := renderPreparedResponse(t, doc, "", "")
			t.Errorf("external script accepted: %s -> %s", document, page)
		}
	}
}

func TestPrepareDocumentAddsBridgeAndBaseStyles(t *testing.T) {
	t.Parallel()
	prepared, err := PrepareDocument([]byte(`<!doctype html><title>Channel view</title><script>window.x = "</script" + ">"</script><p>body</p>`), PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	const wantLayerOrder = "@layer morning-base, theme, base, morning-kit, components, utilities;"

	extBytes, extPolicy := renderPreparedResponse(t, prepared, "", SchemeDark)
	extPage := string(extBytes)
	for _, token := range []string{
		`data-morning-base="1"`,
		wantLayerOrder,
		"@layer morning-base {",
		"--morning-background",
		"light-dark(#ffffff, #19191b)",
		"--morning-foreground",
		"light-dark(#1c1c21, #ededf1)",
		"@layer morning-base { :where(html) { color-scheme: dark; } }",
		`href="` + ViewKitCSSPath() + `"`,
		`src="` + ViewKitRuntimePath() + `"`,
		`typeof window.morning==="undefined"`,
		`morning-view-inline-fallback`,
		"<p>body</p>",
	} {
		if !strings.Contains(extPage, token) {
			t.Fatalf("external-kit prepared document lacks %q: %s", token, extPage)
		}
	}
	if strings.Contains(extPage, "@layer morning-kit {") || strings.Contains(extPage, `data-morning-kit="1"`) {
		t.Fatalf("default external-kit document must not inline kit.css or kit.js")
	}

	extRoot, err := html.Parse(strings.NewReader(extPage))
	if err != nil {
		t.Fatal(err)
	}
	extHead := findHead(extRoot)
	var extHeadEls []*html.Node
	for c := extHead.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			extHeadEls = append(extHeadEls, c)
		}
	}
	if len(extHeadEls) < 6 {
		t.Fatalf("expected style[data-morning-base], kit.css link, runtime.js script, fallback check script, title, and author script in <head>, got %d", len(extHeadEls))
	}
	if extHeadEls[0].Data != "style" || attribute(extHeadEls[0], "data-morning-base") != "1" || !strings.HasPrefix(strings.TrimSpace(textContent(extHeadEls[0])), wantLayerOrder) {
		t.Fatalf("head[0] must be <style data-morning-base=\"1\"> starting with LayerOrder")
	}
	if extHeadEls[1].Data != "link" || attribute(extHeadEls[1], "rel") != "stylesheet" || attribute(extHeadEls[1], "href") != ViewKitCSSPath() {
		t.Fatalf("head[1] must be <link rel=\"stylesheet\" href=%q>, got <%s> attrs=%+v", ViewKitCSSPath(), extHeadEls[1].Data, extHeadEls[1].Attr)
	}
	if extHeadEls[2].Data != "script" || attribute(extHeadEls[2], "src") != ViewKitRuntimePath() {
		t.Fatalf("head[2] must be <script src=%q>, got <%s> attrs=%+v", ViewKitRuntimePath(), extHeadEls[2].Data, extHeadEls[2].Attr)
	}
	if extHeadEls[3].Data != "script" || attribute(extHeadEls[3], "src") != "" || !strings.Contains(textContent(extHeadEls[3]), "morning-view-inline-fallback") {
		t.Fatalf("head[3] must be inline fallback check <script>, got <%s> attrs=%+v", extHeadEls[3].Data, extHeadEls[3].Attr)
	}
	extMatches := nonceAttribute.FindAllStringSubmatch(extPage, -1)
	if len(extMatches) != 3 {
		t.Fatalf("runtime.js, fallback check, and author script must each carry the nonce, got %d", len(extMatches))
	}
	for i, m := range extMatches {
		if m[1] != extMatches[0][1] {
			t.Fatalf("external script[%d] nonce mismatch: got %q, want %q", i, m[1], extMatches[0][1])
		}
	}
	if extPolicy != wantUnifiedPolicy(extMatches[0][1]) {
		t.Fatalf("unexpected external policy: %s", extPolicy)
	}

	pageBytes, policy := renderPreparedResponseWithOptions(t, prepared, RenderOptions{Scheme: SchemeDark, InlineKit: true})
	page := string(pageBytes)
	for _, token := range []string{
		"api: Object.freeze",
		"files: Object.freeze",
		"url(ref)",
		"document.baseURI",
		"ui: Object.freeze",
		"kv: Object.freeze",
		"openEntity(",
		"onEvent(",
		"publishContext(",
		"onDraftInsert(",
		"data-morning-docked",
		"instanceof ErrorEvent",
		`data-morning-base="1"`,
		`data-morning-kit="1"`,
		"morningKit",
		wantLayerOrder,
		"@layer morning-base {",
		"@layer morning-kit {",
		"--morning-background",
		"light-dark(#ffffff, #19191b)",
		"--morning-foreground",
		"light-dark(#1c1c21, #ededf1)",
		"@layer morning-base { :where(html) { color-scheme: dark; } }",
		"<p>body</p>",
	} {
		if !strings.Contains(page, token) {
			t.Fatalf("inlineKit prepared document lacks %q: %s", token, page)
		}
	}
	root, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	head := findHead(root)
	if head == nil || head.FirstChild == nil || head.FirstChild.Data != "style" || attribute(head.FirstChild, "data-morning-base") != "1" {
		t.Fatalf("inlineKit prepared Channel document must prepend <style data-morning-base=\"1\"> as first <head> element")
	}
	if !strings.HasPrefix(strings.TrimSpace(textContent(head.FirstChild)), wantLayerOrder) {
		t.Fatalf("inlineKit prepared Channel document must start <style data-morning-base> with %q", wantLayerOrder)
	}
	var headElements []*html.Node
	for c := head.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			headElements = append(headElements, c)
		}
	}
	if len(headElements) < 5 {
		t.Fatalf("expected style[data-morning-base], bridge script, kit script, title, and author script in <head>, got %d", len(headElements))
	}
	if headElements[0].Data != "style" || attribute(headElements[0], "data-morning-base") != "1" {
		t.Fatalf("head[0] = <%s>, want <style data-morning-base=\"1\">", headElements[0].Data)
	}
	if headElements[1].Data != "script" || attribute(headElements[1], "data-morning-kit") != "" || !strings.Contains(textContent(headElements[1]), "morning-plugin-connect") {
		t.Fatalf("head[1] must be bridge <script>, got <%s> attrs=%+v", headElements[1].Data, headElements[1].Attr)
	}
	if headElements[2].Data != "script" || attribute(headElements[2], "data-morning-kit") != "1" || !strings.Contains(textContent(headElements[2]), "morningKit") {
		t.Fatalf("head[2] must be <script data-morning-kit=\"1\"> immediately after bridge, got <%s> attrs=%+v", headElements[2].Data, headElements[2].Attr)
	}
	authorScriptIdx := -1
	for i := 3; i < len(headElements); i++ {
		if headElements[i].Data == "script" && strings.Contains(textContent(headElements[i]), "window.x") {
			authorScriptIdx = i
			break
		}
	}
	if authorScriptIdx < 0 {
		t.Fatalf("author script must follow <script data-morning-kit=\"1\"> in <head>")
	}
	if strings.Contains(page, "channel: Object.freeze") || strings.Contains(page, "entities: Object.freeze") {
		t.Fatalf("prepared document must not expose removed channel.* or entities.* bridge namespaces")
	}
	matches := nonceAttribute.FindAllStringSubmatch(page, -1)
	if len(matches) != 3 {
		t.Fatalf("bridge, morning-kit, and channel script must each carry the nonce (without noncing styles), got %d: %s", len(matches), page)
	}
	for i, m := range matches {
		if m[1] != matches[0][1] {
			t.Fatalf("script[%d] nonce mismatch: got %q, want %q", i, m[1], matches[0][1])
		}
	}
	if policy != wantUnifiedPolicy(matches[0][1]) {
		t.Fatalf("unexpected policy: %s", policy)
	}
}

func TestChannelBaseStylesZeroSpecificityAndMinimalDefaults(t *testing.T) {
	t.Parallel()
	trimmed := strings.TrimSpace(ChannelBaseStyles)
	const layerPrefix = "@layer morning-base {"
	if !strings.HasPrefix(trimmed, layerPrefix) || !strings.HasSuffix(trimmed, "}") {
		t.Fatalf("channel_base.css must wrap all rules in @layer morning-base { ... }, got:\n%s", trimmed)
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, layerPrefix), "}"))
	var selectors []string
	for block := range strings.SplitSeq(inner, "}") {
		header, _, ok := strings.Cut(block, "{")
		if !ok {
			continue
		}
		selector := strings.TrimSpace(header)
		if selector == "" {
			continue
		}
		selectors = append(selectors, selector)
		if !strings.HasPrefix(selector, ":where(") {
			t.Errorf("channel_base.css selector must use :where() zero specificity, got %q", selector)
		}
	}
	if len(selectors) != 5 {
		t.Fatalf("channel_base.css selector count = %d (%q), want 5 minimal document-level selectors", len(selectors), selectors)
	}
	for _, want := range []string{
		"background: var(--morning-background, #ffffff);",
		"background: var(--morning-background, light-dark(#ffffff, #19191b));",
		"color: var(--morning-foreground, #1c1c21);",
		"color: var(--morning-foreground, light-dark(#1c1c21, #ededf1));",
	} {
		if !strings.Contains(ChannelBaseStyles, want) {
			t.Errorf("channel_base.css missing fallback declaration %q", want)
		}
	}
}

var (
	cssCommentRe   = regexp.MustCompile(`/\*[\s\S]*?\*/`)
	morningTokenRe = regexp.MustCompile(`--morning-([a-z0-9-]+)`)
)

// TestKitStylesLayerZeroSpecificityStableTokensAndNoBareElements verifies that kit.css contains
// an @layer morning-base zero-specificity :where() primer followed by @layer morning-kit with
// .mk-* / mk-* primitives wrapped in :where(...) while keeping pseudo-elements outside :where(...).
func TestKitStylesLayerZeroSpecificityStableTokensAndNoBareElements(t *testing.T) {
	t.Parallel()
	trimmed := strings.TrimSpace(KitStyles)
	layers := extractTopLevelLayers(t, cssCommentRe.ReplaceAllString(trimmed, ""))
	if len(layers) != 2 || layers[0].name != "morning-base" || layers[1].name != "morning-kit" {
		t.Fatalf("kit.css top-level layers = %+v, want [@layer morning-base, @layer morning-kit]", layers)
	}

	stableTokens := map[string]struct{}{
		"background": {}, "foreground": {}, "muted": {}, "muted-foreground": {}, "faint": {},
		"card": {}, "card-foreground": {}, "popover": {}, "popover-foreground": {},
		"border": {}, "border-subtle": {}, "input": {}, "ring": {},
		"hover": {}, "active": {}, "selected": {},
		"primary": {}, "primary-foreground": {}, "primary-soft": {},
		"destructive": {}, "destructive-foreground": {}, "destructive-soft": {},
		"success": {}, "success-soft": {}, "warning": {}, "warning-soft": {},
		"scrim": {}, "mark": {},
		"shadow-popover": {}, "shadow-dialog": {},
		"radius-control": {}, "radius-card": {}, "radius-dialog": {},
	}
	if len(stableTokens) != 33 {
		t.Fatalf("stable token count = %d, want 33", len(stableTokens))
	}
	for _, match := range morningTokenRe.FindAllStringSubmatch(trimmed, -1) {
		token := match[1]
		if _, ok := stableTokens[token]; !ok {
			t.Errorf("kit.css references non-stable token --morning-%s", token)
		}
	}

	for _, requiredPrimer := range []string{
		":where(h1, h2, h3, h4, h5, h6)",
		":where(button)",
		":where(table)",
		":where(th, td)",
	} {
		if !strings.Contains(layers[0].body, requiredPrimer) {
			t.Errorf("kit.css @layer morning-base primer missing %q", requiredPrimer)
		}
	}
	primerSelectors := extractKitSelectors(t, layers[0].body)
	if len(primerSelectors) == 0 {
		t.Fatal("kit.css @layer morning-base primer parsed zero selectors")
	}
	for _, sel := range primerSelectors {
		if !strings.HasPrefix(sel, ":where(") {
			t.Errorf("primer selector must be wrapped in :where(...), got %q", sel)
			continue
		}
		closeIdx := matchingParen(sel, len(":where(")-1)
		if closeIdx < 0 {
			t.Errorf("unbalanced :where(...) in primer selector %q", sel)
			continue
		}
		tail := strings.TrimSpace(sel[closeIdx+1:])
		if tail != "" && !strings.HasPrefix(tail, "::") {
			t.Errorf("primer selector has non-pseudo-element suffix outside :where(): %q (suffix %q)", sel, tail)
		}
		body := sel[len(":where("):closeIdx]
		if strings.Contains(body, "::") {
			t.Errorf("primer selector must not place pseudo-elements inside :where(...): %q", sel)
		}
	}

	for _, required := range []string{
		".mk-page", ".mk-stack", ".mk-row", ".mk-card", ".mk-strip", ".mk-divider", ".mk-kv", ".mk-toolbar",
		".mk-btn", `[data-variant="primary"]`, `[data-variant="secondary"]`, `[data-variant="ghost"]`, `[data-variant="danger"]`,
		`[data-size="sm"]`, `[data-size="md"]`,
		".mk-input", ".mk-select", ".mk-textarea", ".mk-checkbox",
		`.mk-switch[role="switch"]`, `[aria-checked="true"]`, `[aria-checked="false"]`,
		".mk-badge", ".mk-dot", ".mk-callout",
		`[data-tone="neutral"]`, `[data-tone="success"]`, `[data-tone="warning"]`, `[data-tone="danger"]`,
		".mk-table", ".mk-empty", ".mk-skeleton", ".mk-spinner", ".mk-code", ".mk-kbd",
		".mk-dialog", "::backdrop",
		`.mk-tabs [role="tablist"]`, `.mk-tabs [role="tab"]`, `[aria-selected="true"]`,
		".mk-menu[popover]",
	} {
		if !strings.Contains(layers[1].body, required) {
			t.Errorf("kit.css @layer morning-kit missing required component/variant %q", required)
		}
	}

	selectors := extractKitSelectors(t, layers[1].body)
	if len(selectors) == 0 {
		t.Fatal("kit.css parsed zero selectors")
	}
	for _, sel := range selectors {
		if !strings.HasPrefix(sel, ":where(") {
			t.Errorf("kit.css selector must be wrapped in :where(...), got %q", sel)
			continue
		}
		closeIdx := matchingParen(sel, len(":where(")-1)
		if closeIdx < 0 {
			t.Errorf("unbalanced :where(...) in selector %q", sel)
			continue
		}
		tail := strings.TrimSpace(sel[closeIdx+1:])
		if tail != "" && !strings.HasPrefix(tail, "::") {
			t.Errorf("kit.css selector has non-pseudo-element suffix outside :where(): %q (suffix %q)", sel, tail)
		}
		body := sel[len(":where("):closeIdx]
		if strings.Contains(body, "::") {
			t.Errorf("kit.css selector must not place pseudo-elements inside :where(...) (invalid per CSS Selectors Level 4): %q", sel)
		}
		for _, part := range splitTopLevelCommas(body) {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if !strings.Contains(part, ".mk-") && !strings.HasPrefix(part, "mk-") {
				t.Errorf("kit.css @layer morning-kit selector part must be anchored on .mk-* or mk-* custom element, got %q in %q", part, sel)
			}
		}
	}
}

type cssLayerBlock struct {
	name string
	body string
}

func extractTopLevelLayers(t *testing.T, css string) []cssLayerBlock {
	t.Helper()
	var layers []cssLayerBlock
	i := 0
	for i < len(css) {
		for i < len(css) && (css[i] == ' ' || css[i] == '\t' || css[i] == '\n' || css[i] == '\r') {
			i++
		}
		if i >= len(css) {
			break
		}
		brace := strings.IndexByte(css[i:], '{')
		if brace < 0 {
			t.Fatalf("unexpected trailing CSS outside @layer block: %q", css[i:])
		}
		prelude := strings.TrimSpace(css[i : i+brace])
		name, ok := strings.CutPrefix(prelude, "@layer ")
		if !ok {
			t.Fatalf("expected @layer block in kit.css, got %q", prelude)
		}
		blockStart := i + brace + 1
		depth := 1
		j := blockStart
		for j < len(css) && depth > 0 {
			switch css[j] {
			case '{':
				depth++
			case '}':
				depth--
			}
			j++
		}
		if depth != 0 {
			t.Fatalf("unbalanced braces in kit.css layer %q", name)
		}
		layers = append(layers, cssLayerBlock{name: strings.TrimSpace(name), body: strings.TrimSpace(css[blockStart : j-1])})
		i = j
	}
	return layers
}

func extractKitSelectors(t *testing.T, css string) []string {
	t.Helper()
	var selectors []string
	var walk func(s string)
	walk = func(s string) {
		i := 0
		for i < len(s) {
			for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
				i++
			}
			if i >= len(s) {
				break
			}
			brace := strings.IndexByte(s[i:], '{')
			if brace < 0 {
				break
			}
			prelude := strings.TrimSpace(s[i : i+brace])
			blockStart := i + brace + 1
			depth := 1
			j := blockStart
			for j < len(s) && depth > 0 {
				switch s[j] {
				case '{':
					depth++
				case '}':
					depth--
				}
				j++
			}
			if depth != 0 {
				t.Fatalf("unbalanced braces in kit.css near %q", prelude)
			}
			block := s[blockStart : j-1]
			switch {
			case strings.HasPrefix(prelude, "@media"):
				walk(block)
			case strings.HasPrefix(prelude, "@keyframes"):
			case strings.HasPrefix(prelude, "@"):
				t.Errorf("unexpected at-rule %q inside @layer morning-kit", prelude)
			default:
				selectors = append(selectors, prelude)
			}
			i = j
		}
	}
	walk(css)
	return selectors
}

func matchingParen(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func splitTopLevelCommas(s string) []string {
	var parts []string
	depth := 0
	inBracket := false
	start := 0
	for i := range len(s) {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case '[':
			inBracket = true
		case ']':
			inBracket = false
		case ',':
			if depth == 0 && !inBracket {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func TestCacheEvictsLeastRecentlyUsedWithinBounds(t *testing.T) {
	t.Parallel()
	docOf := func(n int) *PreparedDocument {
		return &PreparedDocument{segments: [][]byte{bytes.Repeat([]byte("a"), n)}, baseLen: n}
	}
	cache := NewCache(2, 10)
	a, b, c, d, huge := docOf(4), docOf(4), docOf(4), docOf(8), docOf(11)
	cache.Add("a", a)
	cache.Add("b", b)
	if _, ok := cache.Get("a"); !ok {
		t.Fatal("a missing")
	}
	cache.Add("c", c)
	if _, ok := cache.Get("b"); ok {
		t.Fatal("least recently used entry survived the entry bound")
	}
	cache.Add("d", d)
	if _, ok := cache.Get("a"); ok {
		t.Fatal("entry survived the byte bound")
	}
	if value, ok := cache.Get("d"); !ok || value != d {
		t.Fatal("newest entry missing")
	}
	cache.Add("huge", huge)
	if _, ok := cache.Get("huge"); ok {
		t.Fatal("entry larger than the byte bound was cached")
	}
	if _, ok := cache.Get("d"); !ok {
		t.Fatal("an oversized entry evicted cached documents")
	}
}

func TestSandboxCSPContract(t *testing.T) {
	t.Parallel()
	const nonce = "CONTRACTNONCE1234567890ABC"
	csp := Policy(nonce)
	if !strings.HasPrefix(csp, "sandbox allow-scripts;") {
		t.Fatalf("CSP must start with sandbox allow-scripts;, got %q", csp)
	}
	directives := map[string]string{}
	for part := range strings.SplitSeq(csp, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		name, value, _ := strings.Cut(trimmed, " ")
		directives[name] = strings.TrimSpace(value)
	}
	scriptSrc := directives["script-src"]
	if !strings.Contains(scriptSrc, "'nonce-"+nonce+"'") || !strings.Contains(scriptSrc, "'wasm-unsafe-eval'") {
		t.Fatalf("script-src missing nonce or wasm-unsafe-eval: %q", scriptSrc)
	}
	for _, forbidden := range []string{"blob:", "'unsafe-inline'", "'unsafe-eval'"} {
		if strings.Contains(scriptSrc, forbidden) {
			t.Fatalf("script-src must not allow %s: %q", forbidden, scriptSrc)
		}
	}
	for directive, want := range map[string]string{
		"object-src":      "'none'",
		"form-action":     "'none'",
		"frame-src":       "'none'",
		"base-uri":        "'none'",
		"frame-ancestors": "'self'",
	} {
		if got := directives[directive]; got != want {
			t.Errorf("CSP %s = %q, want %q", directive, got, want)
		}
	}
}

func TestBridgeTableNamespaceAndInlineAutoHeightSlots(t *testing.T) {
	t.Parallel()
	prepared, err := PrepareDocument([]byte(`<!doctype html><html><body>hello</body></html>`), PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	runtimeAsset, ok := ViewKitAssetByPath(ViewKitHash(), "runtime.js")
	if !ok {
		t.Fatal("missing view-kit runtime.js asset")
	}
	inlineBytes, _ := renderPreparedResponseWithOptions(t, prepared, RenderOptions{InlineKit: true})
	for name, content := range map[string]string{
		"runtime.js": string(runtimeAsset.Raw),
		"inlineKit":  string(inlineBytes),
	} {
		for _, want := range []string{
			`ctx.slot === "entity.detail" || ctx.slot === "dashboard.widget" || ctx.slot === "record.detail"`,
			`"table.getSchema"`,
			`"table.queryWindow"`,
			`"table.queryStats"`,
			`"table.mutateRows"`,
			`action: "openRecord"`,
			`"json-envelope"`,
		} {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing %q", name, want)
			}
		}
	}
}

func gunzipBytes(tb testing.TB, gz []byte) []byte {
	tb.Helper()
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		tb.Fatalf("gzip.NewReader failed: %v", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		tb.Fatalf("gunzip read failed: %v", err)
	}
	return out
}

func TestViewKitAssetsHashAndGzipDecompression(t *testing.T) {
	t.Parallel()
	hash := ViewKitHash()
	if len(hash) != 8 {
		t.Fatalf("ViewKitHash() = %q, want 8 hex chars", hash)
	}
	if ViewKitRuntimePath() != "/assets/view-kit/"+hash+"/runtime.js" {
		t.Fatalf("ViewKitRuntimePath() = %q", ViewKitRuntimePath())
	}
	if ViewKitCSSPath() != "/assets/view-kit/"+hash+"/kit.css" {
		t.Fatalf("ViewKitCSSPath() = %q", ViewKitCSSPath())
	}
	for _, name := range []string{"runtime.js", "kit.css"} {
		asset, ok := ViewKitAssetByPath(hash, name)
		if !ok || asset == nil {
			t.Fatalf("ViewKitAssetByPath(%q, %q) not found", hash, name)
		}
		if len(asset.Gzip) == 0 || len(asset.Gzip) >= len(asset.Raw) {
			t.Fatalf("%s gzip size = %d vs raw = %d", name, len(asset.Gzip), len(asset.Raw))
		}
		if got := gunzipBytes(t, asset.Gzip); !bytes.Equal(got, asset.Raw) {
			t.Fatalf("%s gunzip mismatch", name)
		}
	}
	for _, bad := range []struct{ sha, file string }{
		{"00000000", "runtime.js"},
		{strings.ToUpper(hash), "runtime.js"},
		{hash, "kit.js"},
		{hash, "bridge.js"},
		{hash, "other.css"},
	} {
		if _, ok := ViewKitAssetByPath(bad.sha, bad.file); ok {
			t.Errorf("ViewKitAssetByPath(%q, %q) unexpectedly matched", bad.sha, bad.file)
		}
	}
}

func TestPreparedDocumentStableNonceGzipCacheAndAccounting(t *testing.T) {
	t.Parallel()
	raw := []byte(`<!doctype html><html><head><title>Large</title></head><body><script>window.v = 1;</script><p>` + strings.Repeat("hello-morning-", 2000) + `</p></body></html>`)
	doc1, err := PrepareDocument(raw, PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	doc2, err := PrepareDocument(raw, PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	firstNonce := doc1.Nonce()
	secondNonce := doc1.Nonce()
	if firstNonce == "" || firstNonce != secondNonce {
		t.Fatalf("document nonce must be non-empty and stable")
	}
	if doc1.Nonce() == doc2.Nonce() {
		t.Fatalf("distinct prepared documents must have independent nonces")
	}
	if doc1.ETag(SchemeLight, false, true) == doc2.ETag(SchemeLight, false, true) {
		t.Fatalf("distinct nonces must yield distinct ETags")
	}
	if doc1.ETag(SchemeLight, false, true) == doc1.ETag(SchemeDark, false, true) {
		t.Fatalf("light and dark ETags must differ")
	}
	if doc1.ETag(SchemeLight, false, true) == doc1.ETag(SchemeLight, true, true) {
		t.Fatalf("externalKit and inlineKit ETags must differ")
	}
	if doc1.ETag(SchemeLight, false, true) == doc1.ETag(SchemeLight, false, false) {
		t.Fatalf("gzip and identity ETags must differ")
	}

	baseSize := doc1.ByteSize()
	cache := NewCache(4, 1<<20)
	cache.Add("k1", doc1)
	if cache.Size() != baseSize {
		t.Fatalf("initial cache.Size() = %d, want %d", cache.Size(), baseSize)
	}

	for _, tc := range []struct {
		scheme    string
		inlineKit bool
	}{
		{SchemeLight, false},
		{SchemeDark, false},
		{SchemeLight, true},
		{SchemeDark, true},
	} {
		gz1, err := doc1.Gzipped(tc.scheme, tc.inlineKit)
		if err != nil {
			t.Fatal(err)
		}
		gz2, err := doc1.Gzipped(tc.scheme, tc.inlineKit)
		if err != nil {
			t.Fatal(err)
		}
		if &gz1[0] != &gz2[0] {
			t.Fatalf("repeat Gzipped(%s, %t) did not reuse cached buffer", tc.scheme, tc.inlineKit)
		}
		plain, _ := renderPreparedResponseWithOptions(t, doc1, RenderOptions{
			Nonce:     doc1.Nonce(),
			Scheme:    tc.scheme,
			InlineKit: tc.inlineKit,
		})
		if got := gunzipBytes(t, gz1); !bytes.Equal(got, plain) {
			t.Fatalf("gunzipped (%s, inline=%t) did not match plain rendered response", tc.scheme, tc.inlineKit)
		}
	}
	if doc1.ByteSize() <= baseSize {
		t.Fatalf("ByteSize did not grow after caching gzip variants: base=%d now=%d", baseSize, doc1.ByteSize())
	}
	if cache.Size() != doc1.ByteSize() {
		t.Fatalf("cache.Size() = %d, want %d after lazy gzip accounting", cache.Size(), doc1.ByteSize())
	}

	tightCache := NewCache(4, baseSize+10)
	tightCache.Add("other", doc2)
	doc3, err := PrepareDocument(raw, PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tightCache = NewCache(4, baseSize*2+10)
	tightCache.Add("old", doc2)
	tightCache.Add("new", doc3)
	if _, err := doc3.Gzipped(SchemeLight, true); err != nil {
		t.Fatal(err)
	}
	if tightCache.Size() > baseSize*2+10 {
		t.Fatalf("tightCache exceeded byte budget after gzip growth: %d > %d", tightCache.Size(), baseSize*2+10)
	}
	if _, ok := tightCache.Get("old"); ok {
		t.Fatalf("LRU entry was not evicted when gzip cache growth exceeded budget")
	}

	raceDoc, err := PrepareDocument(raw, PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raceCache := NewCache(4, baseSize*4)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		raceCache.Add("race", raceDoc)
	}()
	go func() {
		defer wg.Done()
		if _, err := raceDoc.Gzipped(SchemeLight, false); err != nil {
			t.Errorf("concurrent Gzipped failed: %v", err)
		}
	}()
	wg.Wait()
	if got, want := raceCache.Size(), raceDoc.ByteSize(); got != want {
		t.Fatalf("raceCache.Size() = %d, want %d after concurrent Add + Gzipped", got, want)
	}
}

func BenchmarkWriteResponse850KB(b *testing.B) {
	payload := strings.Repeat("const x=1;\n", 75000)
	raw := []byte(`<!doctype html><html><head><meta charset="utf-8"><style>body{margin:0}</style></head><body><div id="root"></div><script type="module">` + payload + `</script></body></html>`)
	prepared, err := PrepareDocument(raw, PrepareOptions{})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(prepared.ByteSize()))
	b.ResetTimer()
	for b.Loop() {
		n, err := prepared.WriteResponse(io.Discard, "BENCHMARKNONCE1234567890AB", SchemeDark)
		if err != nil || n == 0 {
			b.Fatal(err)
		}
	}
}
