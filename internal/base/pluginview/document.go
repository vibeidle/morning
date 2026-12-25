package pluginview

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/net/html"
)

const (
	// SchemeLight is the default initial color-scheme injected for first-frame paint.
	SchemeLight = "light"
	// SchemeDark is the dark initial color-scheme injected for first-frame paint.
	SchemeDark = "dark"

	policyPrefix = "sandbox allow-scripts; default-src * data: blob:; script-src 'nonce-"
	policySuffix = "' 'wasm-unsafe-eval'; style-src * 'unsafe-inline' data: blob:; img-src * data: blob:; media-src * data: blob:; font-src * data: blob:; connect-src * data: blob:; worker-src blob:; object-src 'none'; form-action 'none'; frame-src 'none'; base-uri 'none'; frame-ancestors 'self'"

	inlineFallbackCheckScript = `if(typeof window.morning==="undefined"&&window.parent&&window.parent!==window){window.parent.postMessage({type:"morning-view-inline-fallback"},"*")}`
)

var (
	kitLinkPrefix       = []byte(`<link rel="stylesheet" href="`)
	kitLinkSuffix       = []byte(`"><script nonce="`)
	kitSrcAttr          = []byte(`" src="`)
	kitFallbackOpen     = []byte(`"></script><script nonce="`)
	kitFallbackClose    = []byte(`">` + inlineFallbackCheckScript + `</script>`)
	inlineScriptOpen    = []byte(`<script nonce="`)
	inlineScriptMid     = []byte(`">`)
	inlineKitScriptOpen = []byte(`</script><script nonce="`)
	inlineKitScriptAttr = []byte(`" data-morning-kit="1">`)
	inlineScriptClose   = []byte(`</script>`)
)

// NormalizeScheme maps an optional scheme query value to "dark" or "light".
func NormalizeScheme(scheme string) string {
	if scheme == SchemeDark {
		return SchemeDark
	}
	return SchemeLight
}

// PrepareOptions configures shared view document preparation.
type PrepareOptions struct{}

// RenderOptions configures how a prepared view document is assembled into HTML.
type RenderOptions struct {
	Nonce     string
	Scheme    string
	InlineKit bool
}

type slotKind uint8

const (
	slotNonce slotKind = iota
	slotScheme
	slotKitStyle
	slotKitRuntime
)

type cachedGzipVariant struct {
	built bool
	data  []byte
}

// PreparedDocument holds a pre-parsed, pre-split view HTML document with a stable per-process
// nonce and lazy per-variant pre-compressed gzip cache.
type PreparedDocument struct {
	segments      [][]byte
	slots         []slotKind
	baseLen       int
	nonceCnt      int
	schemeCnt     int
	kitStyleCnt   int
	kitRuntimeCnt int
	nonce         string
	contentHash   string

	mu        sync.Mutex
	gzipCache [4]cachedGzipVariant
	gzipBytes atomic.Int64
	onGrow    []func()
}

// ByteSize returns the total HTML and cached gzip byte length stored in memory for cache accounting.
func (d *PreparedDocument) ByteSize() int {
	if d == nil {
		return 0
	}
	return d.baseLen + int(d.gzipBytes.Load())
}

// Nonce returns this document's stable per-process cryptographic CSP nonce.
func (d *PreparedDocument) Nonce() string {
	if d == nil {
		return ResolveNonce("")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.nonce == "" {
		d.nonce = rand.Text()
	}
	return d.nonce
}

// ETag returns a strong ETag covering the document content digest, stable process nonce,
// view-kit build hash, CSP policy version, color-scheme, kit delivery mode, and gzip encoding.
func (d *PreparedDocument) ETag(scheme string, inlineKit, gzipped bool) string {
	if d == nil {
		return ""
	}
	bundle := loadViewKit()
	scheme = NormalizeScheme(scheme)
	mode := "external"
	if inlineKit {
		mode = "inline"
	}
	sum := sha256.New()
	_, _ = io.WriteString(sum, d.contentHash)
	sum.Write([]byte{0})
	_, _ = io.WriteString(sum, d.Nonce())
	sum.Write([]byte{0})
	_, _ = io.WriteString(sum, bundle.hash)
	sum.Write([]byte{0})
	_, _ = io.WriteString(sum, bundle.cspHash)
	sum.Write([]byte{0})
	_, _ = io.WriteString(sum, scheme)
	sum.Write([]byte{0})
	_, _ = io.WriteString(sum, mode)
	tag := hex.EncodeToString(sum.Sum(nil))[:32]
	if gzipped {
		return `"` + tag + `-gz"`
	}
	return `"` + tag + `"`
}

func variantIndex(scheme string, inlineKit bool) int {
	idx := 0
	if NormalizeScheme(scheme) == SchemeDark {
		idx |= 1
	}
	if inlineKit {
		idx |= 2
	}
	return idx
}

func (d *PreparedDocument) addGrowListener(fn func()) {
	if d == nil || fn == nil {
		return
	}
	d.mu.Lock()
	d.onGrow = append(d.onGrow, fn)
	d.mu.Unlock()
}

// Gzipped returns the lazily built and cached gzip-compressed HTML bytes for scheme and kit mode
// rendered with the document's stable per-process nonce.
func (d *PreparedDocument) Gzipped(scheme string, inlineKit bool) ([]byte, error) {
	if d == nil {
		return nil, nil
	}
	idx := variantIndex(scheme, inlineKit)
	d.mu.Lock()
	if d.gzipCache[idx].built {
		data := d.gzipCache[idx].data
		d.mu.Unlock()
		return data, nil
	}
	d.mu.Unlock()

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := d.WriteResponseWithOptions(gz, RenderOptions{
		Nonce:     d.Nonce(),
		Scheme:    scheme,
		InlineKit: inlineKit,
	}); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	compressed := bytes.Clone(buf.Bytes())

	d.mu.Lock()
	if d.gzipCache[idx].built {
		data := d.gzipCache[idx].data
		d.mu.Unlock()
		return data, nil
	}
	d.gzipCache[idx] = cachedGzipVariant{built: true, data: compressed}
	d.gzipBytes.Add(int64(len(compressed)))
	listeners := slices.Clone(d.onGrow)
	d.mu.Unlock()

	for _, fn := range listeners {
		fn()
	}
	return compressed, nil
}

// ResolveNonce returns nonce if valid for CSP attributes, or a fresh cryptographic nonce otherwise.
func ResolveNonce(nonce string) string {
	if !validNonce(nonce) {
		return rand.Text()
	}
	return nonce
}

// Policy returns the unified opaque-origin sandbox CSP header for nonce.
func Policy(nonce string) string {
	return policy(ResolveNonce(nonce))
}

func kitStyleLength(inlineKit bool) int {
	if !inlineKit {
		return 0
	}
	return len(loadViewKit().escapedKitStyles)
}

func kitRuntimeLength(nonceLen int, inlineKit bool) int {
	bundle := loadViewKit()
	if inlineKit {
		return len(inlineScriptOpen) + nonceLen + len(inlineScriptMid) + len(bundle.escapedBridgeScript) +
			len(inlineKitScriptOpen) + nonceLen + len(inlineKitScriptAttr) + len(bundle.escapedKitScript) +
			len(inlineScriptClose)
	}
	return len(kitLinkPrefix) + len(bundle.cssPath) + len(kitLinkSuffix) + nonceLen +
		len(kitSrcAttr) + len(bundle.runtimePath) + len(kitFallbackOpen) + nonceLen + len(kitFallbackClose)
}

func writeKitRuntime(w io.Writer, nonceBytes []byte, inlineKit bool) (int64, error) {
	bundle := loadViewKit()
	var parts [][]byte
	if inlineKit {
		parts = [][]byte{
			inlineScriptOpen, nonceBytes, inlineScriptMid, bundle.escapedBridgeScript,
			inlineKitScriptOpen, nonceBytes, inlineKitScriptAttr, bundle.escapedKitScript,
			inlineScriptClose,
		}
	} else {
		parts = [][]byte{
			kitLinkPrefix, []byte(bundle.cssPath), kitLinkSuffix, nonceBytes,
			kitSrcAttr, []byte(bundle.runtimePath), kitFallbackOpen, nonceBytes, kitFallbackClose,
		}
	}
	var written int64
	for _, p := range parts {
		n, err := w.Write(p)
		written += int64(n)
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// ContentLength returns the exact byte length of the assembled external-kit HTML for nonce and scheme.
func (d *PreparedDocument) ContentLength(nonce, scheme string) int {
	return d.ContentLengthWithOptions(RenderOptions{Nonce: ResolveNonce(nonce), Scheme: scheme})
}

// ContentLengthWithOptions returns the exact byte length of the assembled HTML for opts.
func (d *PreparedDocument) ContentLengthWithOptions(opts RenderOptions) int {
	if d == nil {
		return 0
	}
	nonce := opts.Nonce
	if nonce == "" {
		nonce = d.Nonce()
	} else {
		nonce = ResolveNonce(nonce)
	}
	scheme := NormalizeScheme(opts.Scheme)
	return d.baseLen +
		d.nonceCnt*len(nonce) +
		d.schemeCnt*len(scheme) +
		d.kitStyleCnt*kitStyleLength(opts.InlineKit) +
		d.kitRuntimeCnt*kitRuntimeLength(len(nonce), opts.InlineKit)
}

// WriteResponse writes the pre-split external-kit document segments directly to w.
func (d *PreparedDocument) WriteResponse(w io.Writer, nonce, scheme string) (int64, error) {
	return d.WriteResponseWithOptions(w, RenderOptions{Nonce: ResolveNonce(nonce), Scheme: scheme})
}

// WriteResponseWithOptions writes the pre-split document segments directly to w without allocating an intermediate document buffer.
func (d *PreparedDocument) WriteResponseWithOptions(w io.Writer, opts RenderOptions) (int64, error) {
	if d == nil || len(d.segments) == 0 {
		return 0, nil
	}
	nonce := opts.Nonce
	if nonce == "" {
		nonce = d.Nonce()
	} else {
		nonce = ResolveNonce(nonce)
	}
	scheme := NormalizeScheme(opts.Scheme)
	var written int64
	n, err := w.Write(d.segments[0])
	written += int64(n)
	if err != nil {
		return written, err
	}
	nonceBytes := []byte(nonce)
	schemeBytes := []byte(scheme)
	bundle := loadViewKit()
	for i, slot := range d.slots {
		switch slot {
		case slotNonce:
			n, err = w.Write(nonceBytes)
			written += int64(n)
		case slotScheme:
			n, err = w.Write(schemeBytes)
			written += int64(n)
		case slotKitStyle:
			if opts.InlineKit {
				n, err = w.Write(bundle.escapedKitStyles)
				written += int64(n)
			}
		case slotKitRuntime:
			var rn int64
			rn, err = writeKitRuntime(w, nonceBytes, opts.InlineKit)
			written += rn
		}
		if err != nil {
			return written, err
		}
		n, err = w.Write(d.segments[i+1])
		written += int64(n)
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

var closingRawText = regexp.MustCompile(`(?i)</(script|style)`)

func escapeRawText(text string) string {
	return closingRawText.ReplaceAllStringFunc(text, func(match string) string { return "<\\" + match[1:] })
}

func javaScript(n *html.Node) bool {
	kind := attribute(n, "type")
	return kind == "" || kind == "module" || kind == "text/javascript" || kind == "application/javascript"
}

func hasAttribute(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func validNonce(nonce string) bool {
	if nonce == "" {
		return false
	}
	for i := range len(nonce) {
		c := nonce[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func policy(nonce string) string {
	return policyPrefix + nonce + policySuffix
}

// PrepareDocument parses raw HTML once, validates and inlines script/stylesheet data URLs,
// prepends the layered base styles and view-kit runtime slots, and pre-splits the rendered bytes
// around nonce, color-scheme, and kit delivery mode slots.
func PrepareDocument(rawHTML []byte, opts PrepareOptions) (*PreparedDocument, error) {
	root, err := html.Parse(bytes.NewReader(rawHTML))
	if err != nil {
		return nil, err
	}
	return prepareTree(root, opts)
}

// prepareTree transforms an already-parsed HTML tree into a pre-split PreparedDocument.
// Both BundleWeb (plugin views) and PrepareDocument (Channel views) share this pipeline.
func prepareTree(root *html.Node, _ PrepareOptions) (*PreparedDocument, error) {
	head := findHead(root)
	if head == nil {
		return nil, fmt.Errorf("view document has no head")
	}

	nonceToken := "__MORNING_NONCE_" + rand.Text() + "__"
	schemeToken := "__MORNING_SCHEME_" + rand.Text() + "__"
	kitStyleToken := "__MORNING_KIT_STYLE_" + rand.Text() + "__"
	kitRuntimeToken := "__MORNING_KIT_RUNTIME_" + rand.Text() + "__"
	expectedNonces := 0

	var walk func(*html.Node) error
	walk = func(n *html.Node) error {
		if n.Type == html.ElementNode {
			if n.Data == "script" && javaScript(n) {
				src := attribute(n, "src")
				switch {
				case src == "":
					setAttribute(n, "nonce", nonceToken)
					expectedNonces++
				case strings.HasPrefix(src, "data:text/javascript;base64,"):
					code, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(src, "data:text/javascript;base64,"))
					if err != nil {
						return err
					}
					isModule := attribute(n, "type") == "module"
					isDefer := hasAttribute(n, "defer")
					switch {
					case isModule:
						n.Attr = []html.Attribute{
							{Key: "type", Val: "module"},
							{Key: "nonce", Val: nonceToken},
						}
						setText(n, escapeRawText(string(code)))
						expectedNonces++
					case isDefer:
						text, err := json.Marshal(string(code))
						if err != nil {
							return err
						}
						wrapped := `addEventListener("DOMContentLoaded",()=>{const script=document.createElement("script");script.nonce="` + nonceToken + `";script.textContent=` + string(text) + `;document.head.append(script)},{once:true});`
						n.Attr = []html.Attribute{{Key: "nonce", Val: nonceToken}}
						setText(n, escapeRawText(wrapped))
						expectedNonces += 2
					default:
						n.Attr = []html.Attribute{{Key: "nonce", Val: nonceToken}}
						setText(n, escapeRawText(string(code)))
						expectedNonces++
					}
				default:
					return fmt.Errorf("view script is not inline")
				}
			}
			if n.Data == "link" && strings.EqualFold(attribute(n, "rel"), "stylesheet") {
				src := attribute(n, "href")
				if after, ok := strings.CutPrefix(src, "data:text/css;base64,"); ok {
					css, err := base64.StdEncoding.DecodeString(after)
					if err != nil {
						return err
					}
					n.Data = "style"
					n.Attr = nil
					setText(n, escapeRawText(string(css)))
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return nil, err
	}

	kitRuntimeNode := &html.Node{
		Type: html.CommentNode,
		Data: kitRuntimeToken,
	}
	head.InsertBefore(kitRuntimeNode, head.FirstChild)
	prependBaseStyles(head, LayerOrder+"\n"+ChannelBaseStyles+"\n@layer morning-base { :where(html) { color-scheme: "+schemeToken+"; } }"+kitStyleToken)

	var output bytes.Buffer
	if err := html.Render(&output, root); err != nil {
		return nil, err
	}

	doc, err := splitPrepared(
		output.Bytes(),
		[]byte(nonceToken),
		[]byte(schemeToken),
		[]byte(kitStyleToken),
		[]byte("<!--"+kitRuntimeToken+"-->"),
		expectedNonces,
	)
	if err != nil {
		return nil, err
	}
	if doc.ContentLengthWithOptions(RenderOptions{Nonce: doc.nonce, Scheme: SchemeLight, InlineKit: true}) > MaxOutput {
		return nil, fmt.Errorf("view document exceeds %d bytes", MaxOutput)
	}
	return doc, nil
}

type slotMarker struct {
	token []byte
	kind  slotKind
}

func splitPrepared(rendered, nonceMarker, schemeMarker, kitStyleMarker, kitRuntimeMarker []byte, expectedNonces int) (*PreparedDocument, error) {
	markers := []slotMarker{
		{token: nonceMarker, kind: slotNonce},
		{token: schemeMarker, kind: slotScheme},
		{token: kitStyleMarker, kind: slotKitStyle},
		{token: kitRuntimeMarker, kind: slotKitRuntime},
	}
	doc := &PreparedDocument{
		segments: make([][]byte, 0, expectedNonces+4),
		slots:    make([]slotKind, 0, expectedNonces+3),
		nonce:    rand.Text(),
	}
	rest := rendered
	for len(rest) > 0 {
		bestIdx := -1
		var bestMarker slotMarker
		for _, m := range markers {
			idx := bytes.Index(rest, m.token)
			if idx >= 0 && (bestIdx < 0 || idx < bestIdx) {
				bestIdx = idx
				bestMarker = m
			}
		}
		if bestIdx < 0 {
			break
		}
		seg := rest[:bestIdx:bestIdx]
		doc.segments = append(doc.segments, seg)
		doc.baseLen += len(seg)
		doc.slots = append(doc.slots, bestMarker.kind)
		switch bestMarker.kind {
		case slotNonce:
			doc.nonceCnt++
		case slotScheme:
			doc.schemeCnt++
		case slotKitStyle:
			doc.kitStyleCnt++
		case slotKitRuntime:
			doc.kitRuntimeCnt++
		}
		rest = rest[bestIdx+len(bestMarker.token):]
	}
	tail := rest[:len(rest):len(rest)]
	doc.segments = append(doc.segments, tail)
	doc.baseLen += len(tail)
	if doc.nonceCnt != expectedNonces || doc.schemeCnt != 1 || doc.kitStyleCnt != 1 || doc.kitRuntimeCnt != 1 {
		return nil, fmt.Errorf("view document template marker mismatch")
	}
	doc.contentHash = computeDocumentHash(doc.segments, doc.slots)
	return doc, nil
}

func computeDocumentHash(segments [][]byte, slots []slotKind) string {
	sum := sha256.New()
	var lenBuf [8]byte
	for i, seg := range segments {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(seg)))
		sum.Write(lenBuf[:])
		sum.Write(seg)
		if i < len(slots) {
			sum.Write([]byte{byte(slots[i])})
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}
