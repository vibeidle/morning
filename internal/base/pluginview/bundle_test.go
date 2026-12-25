package pluginview

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestBundleSnapshotAssets(t *testing.T) {
	s := Snapshot{Entry: "index.html", Files: map[string][]byte{
		"index.html": []byte(`<link rel="stylesheet" href="style.css"><script type="module" src="js/main.js"></script><img alt="mark" src="mark.svg">`),
		"js/main.js": []byte(`import {label} from '../label.js'; document.body.append(label);`),
		"label.js":   []byte(`export const label = "snapshot-value";`),
		"style.css":  []byte(`@import './colors.css'; body { background-image: url('./mark.svg') }`),
		"colors.css": []byte(`body {color: rgb(1,2,3)}`),
		"mark.svg":   []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`),
	}}
	got, err := BundleWeb(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	first := s.Digest()
	responseBytes, _ := renderPreparedResponse(t, got, "TESTNONCE12345678901234567", SchemeLight)
	response := string(responseBytes)
	if strings.Contains(response, "Content-Security-Policy") {
		t.Fatalf("bundled view must not emit meta Content-Security-Policy: %s", response)
	}
	if !strings.Contains(response, "data:image/svg+xml;base64,") {
		t.Errorf("missing inline svg data URL in %s", response)
	}
	if !strings.Contains(response, "snapshot-value") || !strings.Contains(response, "rgb(1, 2, 3)") {
		t.Fatalf("missing imported label or css: %s", response)
	}
	if !strings.Contains(response, `<script type="module" nonce="TESTNONCE12345678901234567">`) {
		t.Fatalf("module script must emit native <script type=\"module\" nonce>: %s", response)
	}
	if strings.Contains(response, `document.createElement("script")`) {
		t.Fatalf("module script must not use DOMContentLoaded dynamic script wrapper: %s", response)
	}
	s.Files["label.js"] = []byte(`export const label="updated"`)
	if first == s.Digest() {
		t.Fatal("changed asset retained digest")
	}
}

func TestBundleClassicDeferPreservesDynamicScriptWrapper(t *testing.T) {
	t.Parallel()
	s := Snapshot{Entry: "index.html", Files: map[string][]byte{
		"index.html": []byte(`<head><script defer src="classic.js"></script><script type="module" src="mod.js"></script></head><body></body>`),
		"classic.js": []byte(`var classicGlobal = "kept";`),
		"mod.js":     []byte(`console.log("module-ok");`),
	}}
	doc, err := BundleWeb(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	respBytes, _ := renderPreparedResponse(t, doc, "NONCEABC123", SchemeDark)
	resp := string(respBytes)
	if !strings.Contains(resp, `script.nonce="NONCEABC123"`) || !strings.Contains(resp, `document.createElement("script")`) {
		t.Fatalf("classic defer script must retain DOMContentLoaded dynamic script wrapper with nonce: %s", resp)
	}
	if !strings.Contains(resp, `<script type="module" nonce="NONCEABC123">`) {
		t.Fatalf("module script must emit native <script type=\"module\" nonce>: %s", resp)
	}
	if !strings.Contains(resp, `@layer morning-base { :where(html) { color-scheme: dark; } }`) {
		t.Fatalf("missing dark scheme rule: %s", resp)
	}
}

func TestBundlePreservesExternalNonScriptAssetsAndRejectsExternalScripts(t *testing.T) {
	t.Parallel()
	s := Snapshot{Entry: "index.html", Files: map[string][]byte{
		"index.html": []byte(strings.Join([]string{
			`<head>`,
			`<link rel="stylesheet" href="https://cdn.example.com/app.css">`,
			`<link rel="icon" href="http://cdn.example.com/favicon.ico">`,
			`<link rel="stylesheet" href="local.css">`,
			`</head>`,
			`<body>`,
			`<img src="https://cdn.example.com/photo.png">`,
			`<img src="http://cdn.example.com/badge.png">`,
			`<img src="blob:https://example.com/avatar">`,
			`<img src="data:image/png;base64,AA==">`,
			`<video poster="https://cdn.example.com/poster.jpg"><source src="https://cdn.example.com/clip.mp4"></video>`,
			`<audio src="https://cdn.example.com/sound.mp3"></audio>`,
			`<img src="local.svg">`,
			`</body>`,
		}, "")),
		"local.css": []byte(`body{color:blue}`),
		"local.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`),
	}}
	got, err := BundleWeb(t.Context(), s)
	if err != nil {
		t.Fatalf("external non-script assets rejected: %v", err)
	}
	respBytes, _ := renderPreparedResponse(t, got, "", "")
	resp := string(respBytes)
	for _, preserved := range []string{
		`href="https://cdn.example.com/app.css"`,
		`href="http://cdn.example.com/favicon.ico"`,
		`src="https://cdn.example.com/photo.png"`,
		`src="http://cdn.example.com/badge.png"`,
		`src="blob:https://example.com/avatar"`,
		`src="data:image/png;base64,AA=="`,
		`poster="https://cdn.example.com/poster.jpg"`,
		`src="https://cdn.example.com/clip.mp4"`,
		`src="https://cdn.example.com/sound.mp3"`,
		`body {`,
		`color: blue;`,
		`data:image/svg+xml;base64,`,
	} {
		if !strings.Contains(resp, preserved) {
			t.Errorf("missing preserved/inlined asset %q in %s", preserved, resp)
		}
	}

	for _, bad := range []string{
		`<script src="https://cdn.example.com/a.js"></script>`,
		`<script src="http://127.0.0.1/a.js"></script>`,
		`<link rel="stylesheet" href="/etc/passwd">`,
		`<link rel="stylesheet" href="file:///etc/passwd">`,
		`<img src="../escape.png">`,
		`<img src="/abs.png">`,
	} {
		if _, err := BundleWeb(t.Context(), Snapshot{Entry: "index.html", Files: map[string][]byte{"index.html": []byte(bad)}}); err == nil {
			t.Errorf("disallowed asset reference accepted: %s", bad)
		}
	}
}

func TestBundleInjectsLayerOrderMinimalBaseAndKitStyles(t *testing.T) {
	t.Parallel()
	snap := Snapshot{
		Entry: "index.html",
		Files: map[string][]byte{
			"index.html": []byte(`<head><style>button{color:green}</style></head><body><button class="mk-btn">Go</button></body>`),
		},
	}

	prepared, err := BundleWeb(t.Context(), snap)
	if err != nil {
		t.Fatal(err)
	}
	const wantLayerOrder = "@layer morning-base, theme, base, morning-kit, components, utilities;"
	rawBytes, _ := renderPreparedResponse(t, prepared, "", "")
	doc := string(rawBytes)
	if !strings.Contains(doc, `data-morning-base="1"`) || !strings.Contains(doc, wantLayerOrder) || !strings.Contains(doc, "@layer morning-base {") || !strings.Contains(doc, `href="`+ViewKitCSSPath()+`"`) || !strings.Contains(doc, `src="`+ViewKitRuntimePath()+`"`) {
		t.Fatalf("BundleWeb must prepend layer order, ChannelBaseStyles, and external view-kit links: %s", doc)
	}

	root, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	head := findHead(root)
	if head == nil || head.FirstChild == nil || head.FirstChild.Data != "style" || attribute(head.FirstChild, "data-morning-base") != "1" {
		t.Fatalf("expected <style data-morning-base=\"1\"> as the very first element in <head>")
	}
	baseCSS := strings.TrimSpace(textContent(head.FirstChild))
	if !strings.HasPrefix(baseCSS, wantLayerOrder) {
		t.Fatalf("first CSS rule in <style data-morning-base> must be %q, got prefix: %.120q", wantLayerOrder, baseCSS)
	}

	inlineBytes, _ := renderPreparedResponseWithOptions(t, prepared, RenderOptions{InlineKit: true})
	inlineDoc := string(inlineBytes)
	if !strings.Contains(inlineDoc, wantLayerOrder) || !strings.Contains(inlineDoc, "@layer morning-kit {") {
		t.Fatalf("inlineKit BundleWeb must inline @layer morning-kit styles")
	}
}

func TestBundleRejectsNonSnapshotImports(t *testing.T) {
	for _, ref := range []string{"../../secret.js", "/etc/passwd", "file:///etc/passwd", "http://127.0.0.1:1/secret.js", "https://invalid.example/a.js", "../other-package/view.js", "a%2fb.js", "absent.js"} {
		t.Run(ref, func(t *testing.T) {
			_, err := BundleWeb(t.Context(), Snapshot{Entry: "index.html", Files: map[string][]byte{"index.html": []byte(`<script type="module" src="view.js"></script>`), "view.js": []byte(`import "` + ref + `";`)}})
			if err == nil {
				t.Fatal("non-snapshot import accepted")
			}
		})
	}
}

func TestBundleBoundsAndCancellation(t *testing.T) {
	s := Snapshot{Entry: "index.html", Files: map[string][]byte{"index.html": []byte(`<script type="module">import('./other.js')</script>`), "other.js": []byte(`export default 1`)}}
	if _, err := BundleWeb(t.Context(), s); err == nil {
		t.Fatal("dynamic import accepted")
	}
	s.Files["index.html"] = []byte(strings.Repeat("x", MaxOutput+1))
	if _, err := BundleWeb(t.Context(), s); err == nil {
		t.Fatal("oversize output accepted")
	}
	s.Files["index.html"] = []byte(`<h1>example</h1>`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := BundleWeb(ctx, s); err == nil {
		t.Fatal("canceled build succeeded")
	}
}

func TestWriteResponseHasIndependentSandboxPolicy(t *testing.T) {
	document, err := BundleWeb(t.Context(), Snapshot{Entry: "index.html", Files: map[string][]byte{"index.html": []byte(`<style>body{color:red}</style><script>window.executed=true</script>`)}})
	if err != nil {
		t.Fatal(err)
	}
	firstBytes, policy := renderPreparedResponse(t, document, "", "")
	secondBytes, other := renderPreparedResponse(t, document, "", "")
	first, second := string(firstBytes), string(secondBytes)
	if strings.Contains(first, "Content-Security-Policy") {
		t.Fatalf("bundled document must not emit meta CSP: %s", first)
	}
	if first == second || policy == other {
		t.Fatal("response nonce reused")
	}
	for _, required := range []string{
		"sandbox allow-scripts;",
		"default-src * data: blob:",
		"script-src 'nonce-",
		"'wasm-unsafe-eval'",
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
			t.Errorf("missing %s in %s", required, policy)
		}
	}
	for _, forbidden := range []string{"allow-same-origin", "allow-popups", "script-src data:", "style-src 'nonce-"} {
		if strings.Contains(policy, forbidden) {
			t.Errorf("unsafe policy %s", policy)
		}
	}
	for directive := range strings.SplitSeq(policy, ";") {
		trimmed := strings.TrimSpace(directive)
		if strings.HasPrefix(trimmed, "script-src ") && strings.Contains(trimmed, "blob:") {
			t.Fatalf("script-src must not include blob:: %s", trimmed)
		}
	}
	if strings.Contains(first, `src="data:text/javascript`) {
		t.Fatal("script remains a subresource")
	}
	if !strings.Contains(first, "window.executed = true") {
		t.Fatal("authored script lost")
	}
}

func TestClassicScriptCannotBypassImportValidation(t *testing.T) {
	t.Parallel()
	for _, code := range []string{`import("http://127.0.0.1:1/remote.js")`, `import("./local.js")`, `import x from "/etc/passwd"`} {
		_, err := BundleWeb(t.Context(), Snapshot{Entry: "index.html", Files: map[string][]byte{"index.html": []byte(`<script src="view.js"></script>`), "view.js": []byte(code), "local.js": []byte(`export default 1`)}})
		if err == nil {
			t.Fatalf("classic script bypassed import validation: %s", code)
		}
	}
}

// An existing parseable file distinguishes confinement from esbuild failing to read junk or a missing file.
func TestBundleRejectsExistingHostJavaScript(t *testing.T) {
	t.Parallel()
	const secret = "PRIVATE_HOST_JAVASCRIPT_MUST_NOT_ENTER_SNAPSHOT"
	outside := filepath.Join(t.TempDir(), "private.js")
	if err := os.WriteFile(outside, []byte(`document.body.textContent = "`+secret+`";`), 0600); err != nil {
		t.Fatal(err)
	}
	reference, err := json.Marshal(outside)
	if err != nil {
		t.Fatal(err)
	}
	document, err := BundleWeb(t.Context(), Snapshot{Entry: "index.html", Files: map[string][]byte{
		"index.html": []byte(`<script type="module" src="view.js"></script>`),
		"view.js":    []byte(`import ` + string(reference) + `;`),
	}})
	if document != nil {
		expanded, _ := renderPreparedResponse(t, document, "", "")
		if strings.Contains(string(expanded), secret) {
			t.Fatal("private filesystem JavaScript bundled outside frozen snapshot")
		}
	}
	if err == nil || !strings.Contains(err.Error(), "external or absolute asset reference") {
		t.Fatalf("host import must explicitly fail confinement: %v", err)
	}
}

func TestKitStylesZeroSpecificityTokensAndNonceInvariant(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("base.css"); !os.IsNotExist(err) {
		t.Fatalf("legacy base.css must be deleted, stat err = %v", err)
	}

	doc, err := BundleWeb(t.Context(), Snapshot{
		Entry: "index.html",
		Files: map[string][]byte{
			"index.html": []byte(`<head><link rel="stylesheet" href="author.css"><style>button{color:green}</style></head><body><button class="mk-btn">Go</button><script>console.log("ok")</script></body>`),
			"author.css": []byte(`button{background:purple}`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	respBytes, policy := renderPreparedResponse(t, doc, "", "")
	resp := string(respBytes)
	_, after, ok := strings.Cut(policy, "script-src 'nonce-")
	if !ok {
		t.Fatalf("missing script-src nonce in policy: %s", policy)
	}
	nonce, _, ok := strings.Cut(after, "'")
	if !ok || nonce == "" {
		t.Fatalf("malformed nonce in policy: %s", policy)
	}
	if policy != wantUnifiedPolicy(nonce) {
		t.Fatalf("unexpected policy:\ngot:  %s\nwant: %s", policy, wantUnifiedPolicy(nonce))
	}

	root, err := html.Parse(strings.NewReader(resp))
	if err != nil {
		t.Fatal(err)
	}
	var styles []*html.Node
	var scripts []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "style":
				styles = append(styles, n)
			case "script":
				scripts = append(scripts, n)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)

	if len(styles) < 3 {
		t.Fatalf("expected base + author.css + inline style nodes, got %d", len(styles))
	}
	if attribute(styles[0], "data-morning-base") != "1" {
		t.Fatalf("expected first <style> to be data-morning-base=1, got attrs=%+v", styles[0].Attr)
	}
	const wantLayerOrder = "@layer morning-base, theme, base, morning-kit, components, utilities;"
	firstStyleText := strings.TrimSpace(textContent(styles[0]))
	if !strings.HasPrefix(firstStyleText, wantLayerOrder) {
		t.Fatalf("first rule in data-morning-base must be %q, got: %.120q", wantLayerOrder, firstStyleText)
	}
	if !strings.Contains(resp, `href="`+ViewKitCSSPath()+`"`) {
		t.Fatalf("default response must link immutable kit.css asset")
	}
	inlineBytes, _ := renderPreparedResponseWithOptions(t, doc, RenderOptions{Nonce: nonce, InlineKit: true})
	if !strings.Contains(string(inlineBytes), "@layer morning-kit {") {
		t.Fatal("inlineKit data-morning-base must include @layer morning-kit")
	}
	for i, node := range styles {
		if got := attribute(node, "nonce"); got != "" {
			t.Errorf("style[%d] must not carry a nonce under style-src 'unsafe-inline', got %q", i, got)
		}
	}
	if len(scripts) < 3 {
		t.Fatalf("expected bridge + morning-kit + authored script nodes, got %d", len(scripts))
	}
	for i, node := range scripts {
		if got := attribute(node, "nonce"); got != nonce {
			t.Errorf("script[%d] nonce = %q, want %q", i, got, nonce)
		}
	}
}

func TestBundleTypeScriptJSXAndImportedCSS(t *testing.T) {
	t.Parallel()
	snap := Snapshot{
		Entry: "ui/index.html",
		Files: map[string][]byte{
			"ui/index.html": []byte(`<head></head><body><div id="root"></div><script type="module" src="app.tsx"></script></body>`),
			"ui/app.tsx": []byte(`
				import "./styles";
				import { greet } from "./helpers";
				import { Badge } from "./components/badge";
				const h = (tag: string, props: unknown, ...children: unknown[]) => ({ tag, props, children });
				(window as unknown as Record<string, unknown>).__out = [greet("morning"), <Badge label="ok" />];
			`),
			"ui/styles/index.css":     []byte(`.plugin-root { color: rgb(10, 20, 30); }`),
			"ui/helpers.ts":           []byte(`export function greet(name: string): string { return "hi:" + name; }`),
			"ui/components/badge.jsx": []byte(`export function Badge({ label }) { return <span className="plugin-root">{label}</span>; }`),
		},
	}

	doc, err := BundleWeb(t.Context(), snap)
	if err != nil {
		t.Fatalf("BundleWeb TS/TSX/JSX/CSS failed: %v", err)
	}
	respBytes, policy := renderPreparedResponse(t, doc, "", "")
	resp := string(respBytes)
	if !strings.Contains(policy, "sandbox allow-scripts") {
		t.Fatalf("unexpected policy: %s", policy)
	}
	if !strings.Contains(resp, `hi:`) || !strings.Contains(resp, `plugin-root`) {
		t.Fatalf("bundled TS/TSX/JSX/CSS output missing expected tokens: %s", resp)
	}

	root, err := html.Parse(strings.NewReader(resp))
	if err != nil {
		t.Fatal(err)
	}
	var styles []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "style" {
			styles = append(styles, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	if len(styles) < 2 {
		t.Fatalf("expected base style + emitted CSS style in <head>, got %d", len(styles))
	}
	if attribute(styles[0], "data-morning-base") != "1" {
		t.Fatalf("first <style> must be data-morning-base=1")
	}
	if !strings.Contains(textContent(styles[len(styles)-1]), "rgb(10, 20, 30)") {
		t.Fatalf("emitted CSS style must appear after base styles, got: %s", textContent(styles[len(styles)-1]))
	}
}

func TestBundleWebImportsEmbeddedMorningClient(t *testing.T) {
	t.Parallel()
	snap := Snapshot{
		Entry: "view/index.html",
		Files: map[string][]byte{
			"view/index.html":        []byte(`<head></head><body><script type="module" src="app.ts"></script></body>`),
			"view/morning-client.ts": []byte(MorningClientTS),
			"view/app.ts": []byte(`
				import { morningClient, isMorningUnauthorizedError } from "./morning-client";
				export async function boot(): Promise<void> {
					if (morningClient.available && morningClient.has("ui.toast")) {
						await morningClient.toast.info("ready:" + String(isMorningUnauthorizedError({ status: 401 })));
					}
				}
				void boot();
			`),
		},
	}

	doc, err := BundleWeb(t.Context(), snap)
	if err != nil {
		t.Fatalf("BundleWeb failed to bundle view importing embedded morning-client.ts: %v", err)
	}
	respBytes, _ := renderPreparedResponse(t, doc, "CLIENTNONCE123456789012345", SchemeLight)
	resp := string(respBytes)
	if !strings.Contains(resp, "MorningClientError") || !strings.Contains(resp, "bridge_unavailable") {
		t.Fatalf("bundled view output missing embedded morning-client symbols: %s", resp)
	}
}
