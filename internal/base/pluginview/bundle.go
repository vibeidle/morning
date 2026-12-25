package pluginview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"mime"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/evanw/esbuild/pkg/api"
	"golang.org/x/net/html"
)

const (
	MaxOutput    = 32 << 20
	BuildTimeout = 15 * time.Second

	builtinJSXNamespace   = "morning-builtin"
	builtinJSXCorePath    = "__morning_preact_core__"
	scriptEntryBootstrap  = "__morning_bootstrap__.js"
	scriptEntryImportPath = "__morning_entry__"
)

var builtinJSXModuleExports = map[string]string{
	"preact":                 `export { h, createElement, Fragment, Component, render, cloneElement, createContext, createRef, toChildArray, isValidElement, options, default } from "` + builtinJSXCorePath + `";`,
	"preact/hooks":           `export { useState, useReducer, useEffect, useLayoutEffect, useRef, useMemo, useCallback, useContext, useId, useErrorBoundary, useDebugValue } from "` + builtinJSXCorePath + `";`,
	"preact/jsx-runtime":     `export { jsx, jsxs, jsxDEV, Fragment } from "` + builtinJSXCorePath + `";`,
	"preact/jsx-dev-runtime": `export { jsx, jsxs, jsxDEV, Fragment } from "` + builtinJSXCorePath + `";`,
	"react":                  `export { default, h, createElement, Fragment, Component, PureComponent, cloneElement, createContext, createRef, forwardRef, memo, isValidElement, Children, useState, useReducer, useEffect, useLayoutEffect, useRef, useMemo, useCallback, useContext, useId, useDebugValue, startTransition, useTransition } from "` + builtinJSXCorePath + `";`,
	"react/jsx-runtime":      `export { jsx, jsxs, jsxDEV, Fragment } from "` + builtinJSXCorePath + `";`,
	"react/jsx-dev-runtime":  `export { jsx, jsxs, jsxDEV, Fragment } from "` + builtinJSXCorePath + `";`,
	"react-dom/client":       `import { createRoot, hydrateRoot } from "` + builtinJSXCorePath + `"; export { createRoot, hydrateRoot }; export default { createRoot, hydrateRoot };`,
}

const scriptEntryBootstrapSource = `import * as __morningEntry from "` + scriptEntryImportPath + `";
import { createElement as __morningCreateElement, isValidElement as __morningIsValidElement, render as __morningRender } from "preact";
const __morningDefault = __morningEntry.default;
if (typeof __morningDefault === "function" || __morningIsValidElement(__morningDefault)) {
  const __morningMount = () => {
    const root = document.getElementById("root");
    if (!root || root.childNodes.length > 0) return;
    const vnode = typeof __morningDefault === "function" ? __morningCreateElement(__morningDefault, null) : __morningDefault;
    __morningRender(vnode, root);
  };
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", __morningMount, { once: true });
  } else {
    __morningMount();
  }
}
`

const scriptEntryShellHTML = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"></head><body><div id="root"></div><script type="module"></script></body></html>`

func isScriptEntryPath(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".ts", ".tsx":
		return true
	default:
		return false
	}
}

// Snapshot contains declared view assets only, with no filesystem paths or credentials.
type Snapshot struct {
	Entry string
	Files map[string][]byte
}

// Digest binds the complete renderer input, including names and bytes, independently of manifest order.
func (s Snapshot) Digest() string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%d:%s", len(s.Entry), s.Entry)
	for _, name := range slices.Sorted(maps.Keys(s.Files)) {
		fmt.Fprintf(sum, "%d:%s:%d:", len(name), name, len(s.Files[name]))
		sum.Write(s.Files[name])
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// BundleWeb produces an opaque-origin pre-split document using only this authorized snapshot.
// The resolver never falls through to esbuild's filesystem or network resolution.
func BundleWeb(ctx context.Context, snapshot Snapshot) (*PreparedDocument, error) {
	ctx, cancel := context.WithTimeout(ctx, BuildTimeout)
	defer cancel()
	for name := range snapshot.Files {
		if !assetPath(name) {
			return nil, fmt.Errorf("invalid snapshot asset path: %s", name)
		}
	}
	source, ok := snapshot.Files[snapshot.Entry]
	if !ok {
		return nil, fmt.Errorf("missing view entry: %s", snapshot.Entry)
	}
	if len(source) > MaxOutput {
		return nil, fmt.Errorf("view entry exceeds %d bytes", MaxOutput)
	}
	b := webBuilder{ctx: ctx, snapshot: snapshot}
	var root *html.Node
	var err error
	if isScriptEntryPath(snapshot.Entry) {
		root, err = b.buildScriptEntryDocument()
		if err != nil {
			return nil, err
		}
	} else {
		root, err = html.Parse(bytes.NewReader(source))
		if err != nil {
			return nil, err
		}
		if err := b.walk(root); err != nil {
			return nil, err
		}
	}
	head := findHead(root)
	if head == nil {
		return nil, fmt.Errorf("view document has no head")
	}
	for _, css := range b.emittedCSS {
		styleNode := &html.Node{Type: html.ElementNode, Data: "style"}
		setText(styleNode, escapeRawText(css))
		head.AppendChild(styleNode)
	}
	prepared, err := prepareTree(root, PrepareOptions{})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("view build exceeded its deadline: %w", err)
	}
	return prepared, nil
}

func findHead(root *html.Node) *html.Node {
	var head *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "head" {
			head = n
			return
		}
		for c := n.FirstChild; c != nil && head == nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return head
}

func prependBaseStyles(head *html.Node, styles string) {
	baseStyle := &html.Node{
		Type: html.ElementNode,
		Data: "style",
		Attr: []html.Attribute{{Key: "data-morning-base", Val: "1"}},
	}
	setText(baseStyle, styles)
	head.InsertBefore(baseStyle, head.FirstChild)
}

type webBuilder struct {
	ctx         context.Context
	snapshot    Snapshot
	outputBytes int
	emittedCSS  []string
}

func loaderForScript(name string) api.Loader {
	switch path.Ext(name) {
	case ".ts":
		return api.LoaderTS
	case ".tsx":
		return api.LoaderTSX
	case ".jsx":
		return api.LoaderJSX
	default:
		return api.LoaderJS
	}
}

func loaderForAsset(name string) api.Loader {
	switch path.Ext(name) {
	case ".js", ".mjs":
		return api.LoaderJS
	case ".jsx":
		return api.LoaderJSX
	case ".ts":
		return api.LoaderTS
	case ".tsx":
		return api.LoaderTSX
	case ".css":
		return api.LoaderCSS
	case ".json":
		return api.LoaderJSON
	default:
		return api.LoaderDataURL
	}
}

var resolveExtensions = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".css", ".json"}

func (b *webBuilder) resolveSnapshotImport(importer, ref string) (string, error) {
	base, err := assetReference(importer, ref)
	if err != nil {
		return "", err
	}
	if _, ok := b.snapshot.Files[base]; ok {
		return base, nil
	}
	for _, ext := range resolveExtensions {
		candidate := base + ext
		if assetPath(candidate) {
			if _, ok := b.snapshot.Files[candidate]; ok {
				return candidate, nil
			}
		}
	}
	for _, ext := range resolveExtensions {
		candidate := base + "/index" + ext
		if assetPath(candidate) {
			if _, ok := b.snapshot.Files[candidate]; ok {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("missing declared snapshot asset: %s", base)
}

func assetPath(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "\\%\x00\r\n")
}
func assetReference(importer, ref string) (string, error) {
	u, err := url.Parse(ref)
	if err != nil || u.IsAbs() || u.Host != "" || strings.HasPrefix(ref, "/") || strings.ContainsAny(ref, "\\%\x00\r\n") {
		return "", fmt.Errorf("external or absolute asset reference is not supported: %s", ref)
	}
	name := path.Join(path.Dir(importer), u.Path)
	if !assetPath(name) {
		return "", fmt.Errorf("invalid asset reference: %s", ref)
	}
	return name, nil
}
func dataURL(kind string, data []byte) string {
	return "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(data)
}
func attribute(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
func setAttribute(n *html.Node, key, value string) {
	for i := range n.Attr {
		if n.Attr[i].Key == key {
			n.Attr[i].Val = value
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: value})
}
func textContent(n *html.Node) string {
	var out strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			out.WriteString(c.Data)
		}
	}
	return out.String()
}
func setText(n *html.Node, text string) {
	for n.FirstChild != nil {
		n.RemoveChild(n.FirstChild)
	}
	n.AppendChild(&html.Node{Type: html.TextNode, Data: text})
}

func isPassthroughAssetURL(ref string) bool {
	lower := strings.ToLower(ref)
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "data:") ||
		strings.HasPrefix(lower, "blob:")
}

func (b *webBuilder) walk(n *html.Node) error {
	if err := b.ctx.Err(); err != nil {
		return err
	}
	if n.Type == html.ElementNode {
		switch n.Data {
		case "script":
			kind := attribute(n, "type")
			if kind == "" || kind == "module" || kind == "text/javascript" || kind == "application/javascript" {
				name, source, loader := b.snapshot.Entry, textContent(n), api.LoaderJS
				if ref := attribute(n, "src"); ref != "" {
					var err error
					name, err = assetReference(b.snapshot.Entry, ref)
					if err != nil {
						return err
					}
					data, ok := b.snapshot.Files[name]
					if !ok {
						return fmt.Errorf("missing declared view asset: %s", name)
					}
					source = string(data)
					loader = loaderForScript(name)
				}
				built, err := b.build(name, source, loader, kind == "module")
				if err != nil {
					return err
				}
				setAttribute(n, "src", dataURL("text/javascript", []byte(built)))
				setText(n, "")
			}
		case "style":
			built, err := b.build(b.snapshot.Entry, textContent(n), api.LoaderCSS, true)
			if err != nil {
				return err
			}
			setText(n, built)
		case "link":
			ref := attribute(n, "href")
			if ref != "" && !isPassthroughAssetURL(ref) {
				name, err := assetReference(b.snapshot.Entry, ref)
				if err != nil {
					return err
				}
				data, ok := b.snapshot.Files[name]
				if !ok {
					return fmt.Errorf("missing declared view asset: %s", name)
				}
				kind := mime.TypeByExtension(path.Ext(name))
				if attribute(n, "rel") == "stylesheet" {
					built, err := b.build(name, string(data), api.LoaderCSS, true)
					if err != nil {
						return err
					}
					data = []byte(built)
					kind = "text/css"
				}
				setAttribute(n, "href", dataURL(kind, data))
			}
		default:
			for i, a := range n.Attr {
				if a.Key == "srcset" {
					return fmt.Errorf("web view srcset is unsupported; use a declared src asset")
				}
				if a.Key == "src" || a.Key == "poster" {
					if isPassthroughAssetURL(a.Val) {
						continue
					}
					name, err := assetReference(b.snapshot.Entry, a.Val)
					if err != nil {
						return err
					}
					data, ok := b.snapshot.Files[name]
					if !ok {
						return fmt.Errorf("missing declared view asset: %s", name)
					}
					kind := mime.TypeByExtension(path.Ext(name))
					if kind == "" {
						kind = "application/octet-stream"
					}
					n.Attr[i].Val = dataURL(kind, data)
				}
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if err := b.walk(c); err != nil {
			return err
		}
	}
	return nil
}

func (b *webBuilder) buildScriptEntryDocument() (*html.Node, error) {
	built, err := b.build(scriptEntryBootstrap, scriptEntryBootstrapSource, api.LoaderJS, true)
	if err != nil {
		return nil, err
	}
	root, err := html.Parse(strings.NewReader(scriptEntryShellHTML))
	if err != nil {
		return nil, err
	}
	scriptNode := findFirstElement(root, "script")
	if scriptNode == nil {
		return nil, fmt.Errorf("script entry shell is missing script element")
	}
	setAttribute(scriptNode, "src", dataURL("text/javascript", []byte(built)))
	setText(scriptNode, "")
	return root, nil
}

func findFirstElement(root *html.Node, tag string) *html.Node {
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == tag {
			found = n
			return
		}
		for c := n.FirstChild; c != nil && found == nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}

// build checks classic-script imports against the same snapshot as modules while preserving their globals.
func (b *webBuilder) build(name, source string, loader api.Loader, bundle bool) (string, error) {
	if !bundle {
		validation := webBuilder{ctx: b.ctx, snapshot: b.snapshot}
		if _, err := validation.build(name, source, loader, true); err != nil {
			return "", err
		}
	}
	plugin := api.Plugin{Name: "frozen-view-snapshot", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if args.Kind == api.ResolveJSDynamicImport {
				return api.OnResolveResult{}, fmt.Errorf("dynamic import is unsupported in Web plugin views")
			}
			if args.Path == scriptEntryImportPath && args.Importer == scriptEntryBootstrap {
				return api.OnResolveResult{Path: b.snapshot.Entry, Namespace: "snapshot"}, nil
			}
			if args.Namespace == builtinJSXNamespace && args.Path == builtinJSXCorePath {
				return api.OnResolveResult{Path: builtinJSXCorePath, Namespace: builtinJSXNamespace}, nil
			}
			if args.Kind == api.ResolveJSImportStatement || args.Kind == api.ResolveJSRequireCall {
				if _, ok := builtinJSXModuleExports[args.Path]; ok {
					return api.OnResolveResult{Path: args.Path, Namespace: builtinJSXNamespace}, nil
				}
				if !strings.HasPrefix(args.Path, "./") && !strings.HasPrefix(args.Path, "../") {
					u, parseErr := url.Parse(args.Path)
					if parseErr != nil || u.IsAbs() || u.Host != "" || strings.HasPrefix(args.Path, "/") || strings.ContainsAny(args.Path, "\\%\x00\r\n") {
						return api.OnResolveResult{}, fmt.Errorf("external or absolute asset reference is not supported: %s", args.Path)
					}
					return api.OnResolveResult{}, fmt.Errorf("bare package import is not supported: %s (only built-in preact/react JSX modules and relative snapshot imports are allowed)", args.Path)
				}
			}
			importer := args.Importer
			if importer == "" {
				importer = name
			}
			resolved, err := b.resolveSnapshotImport(importer, args.Path)
			if err != nil {
				return api.OnResolveResult{}, err
			}
			return api.OnResolveResult{Path: resolved, Namespace: "snapshot"}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: builtinJSXNamespace}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			if args.Path == builtinJSXCorePath {
				return api.OnLoadResult{Contents: new(BuiltinJSXRuntime), Loader: api.LoaderJS}, nil
			}
			exports, ok := builtinJSXModuleExports[args.Path]
			if !ok {
				return api.OnLoadResult{}, fmt.Errorf("unknown built-in JSX module: %s", args.Path)
			}
			return api.OnLoadResult{Contents: new(exports), Loader: api.LoaderJS}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "snapshot"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			if err := b.ctx.Err(); err != nil {
				return api.OnLoadResult{}, err
			}
			data, ok := b.snapshot.Files[args.Path]
			if !ok {
				return api.OnLoadResult{}, fmt.Errorf("snapshot asset is unavailable")
			}
			return api.OnLoadResult{Contents: new(string(data)), Loader: loaderForAsset(args.Path)}, nil
		})
	}}
	options := api.BuildOptions{
		Stdin:    &api.StdinOptions{Contents: source, Sourcefile: name, Loader: loader},
		Bundle:   bundle,
		Write:    false,
		LogLevel: api.LogLevelSilent,
		Plugins:  []api.Plugin{plugin},
		Platform: api.PlatformBrowser,
		Charset:  api.CharsetUTF8,
	}
	if bundle {
		options.Outdir = "/out"
	} else {
		options.Outfile = "view-output"
	}
	if loader != api.LoaderCSS {
		options.JSX = api.JSXAutomatic
		options.JSXImportSource = "preact"
		if bundle {
			options.Format = api.FormatIIFE
		}
	}
	build, err := api.Context(options)
	if err != nil {
		if len(err.Errors) > 0 {
			return "", fmt.Errorf("cannot prepare view build: %s", formatEsbuildError(err.Errors[0]))
		}
		return "", fmt.Errorf("cannot prepare view build: %v", err.Errors)
	}
	defer build.Dispose()
	stop := context.AfterFunc(b.ctx, build.Cancel)
	defer stop()
	result := build.Rebuild()
	if err := b.ctx.Err(); err != nil {
		return "", fmt.Errorf("view build deadline exceeded: %w", err)
	}
	if len(result.Errors) > 0 {
		return "", fmt.Errorf("view build: %s", formatEsbuildError(result.Errors[0]))
	}
	if loader == api.LoaderCSS {
		if len(result.OutputFiles) != 1 {
			return "", fmt.Errorf("web view stylesheet build produced %d outputs", len(result.OutputFiles))
		}
		output := result.OutputFiles[0].Contents
		b.outputBytes += len(output)
		if b.outputBytes > MaxOutput {
			return "", fmt.Errorf("view build exceeds %d output bytes", MaxOutput)
		}
		return string(output), nil
	}
	var jsOut []byte
	var cssOut []string
	for _, f := range result.OutputFiles {
		b.outputBytes += len(f.Contents)
		if b.outputBytes > MaxOutput {
			return "", fmt.Errorf("view build exceeds %d output bytes", MaxOutput)
		}
		switch path.Ext(f.Path) {
		case ".css":
			cssOut = append(cssOut, string(f.Contents))
		default:
			if jsOut != nil {
				return "", fmt.Errorf("web view script build produced multiple script outputs")
			}
			jsOut = f.Contents
		}
	}
	if jsOut == nil {
		return "", fmt.Errorf("web view script build produced no output")
	}
	b.emittedCSS = append(b.emittedCSS, cssOut...)
	return string(jsOut), nil
}

func formatEsbuildError(msg api.Message) string {
	if msg.Location != nil && msg.Location.Line > 0 {
		file := strings.TrimPrefix(msg.Location.File, "snapshot:")
		file = strings.TrimPrefix(file, builtinJSXNamespace+":")
		if file != "" {
			return fmt.Sprintf("%s:%d:%d: %s", file, msg.Location.Line, msg.Location.Column+1, msg.Text)
		}
	}
	return msg.Text
}
