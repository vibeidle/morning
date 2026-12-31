package desktop

import (
	"context"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

type mygoSchemeKey struct{}

const (
	mygoMediaCSPSource   = webPreviewOrigin + "/files/"
	mygoViewKitCSPSource = webPreviewOrigin + "/assets/view-kit/"
)

// appendMygoMediaCSP appends "mygo://localhost/files/" to img-src and media-src and
// "mygo://localhost/assets/view-kit/" to style-src (never adding a nonce to style-src)
// in a view-document Content-Security-Policy header, leaving script-src, connect-src,
// default-src, and all other directives unchanged.
func appendMygoMediaCSP(csp string) string {
	parts := strings.Split(csp, ";")
	changed := false
	for i, part := range parts {
		trimmed := strings.TrimSpace(part)
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		var source string
		switch strings.ToLower(fields[0]) {
		case "img-src", "media-src":
			source = mygoMediaCSPSource
		case "style-src":
			source = mygoViewKitCSPSource
		default:
			continue
		}
		if !slices.Contains(fields[1:], source) {
			prefix := ""
			if i > 0 {
				prefix = " "
			}
			parts[i] = prefix + trimmed + " " + source
			changed = true
		}
	}
	if !changed {
		return csp
	}
	return strings.Join(parts, ";")
}

const webPreviewOrigin = "mygo://localhost"
const webFallbackBaseURL = webPreviewOrigin + "/"
const webStartupGrace = 3 * time.Second

// webViewDocumentPattern admits only digest-addressed view documents; calls, files and state stay on the bridge.
const webViewDocumentPattern = `/api/v1/views/(?:channel/[^/]+|plugin/[^/]+/[^/]+)/[0-9a-f]{64}`

const webBridgePreload = `(() => {
  if (!/^(mygo:\/\/localhost|http:\/\/mygo\.localhost)$/.test(location.origin)) return;
  const api = window.mygo;
  const call = (method, args, signal) => api.callWith(method, args, signal ? { signal } : undefined);
  Object.defineProperty(window, "morningBridge", { value: Object.freeze({
    version: 1,
    localAdministrator: true,
    channel: (handler) => api.channel(handler),
    request: (method, path, headers, body, signal) => call("WebBridge.Request", [method, path, headers, body], signal),
    stream: (path, headers, body, channel) => api.call("WebBridge.Stream", path, headers, body, channel),
    events: (channel) => api.call("WebBridge.Events", channel),
    chooseFiles: (signal) => call("WebBridge.ChooseFiles", [], signal),
    uploadFile: (handle, channel, view, viewScope) => api.call("WebBridge.UploadFile", handle, view || "", viewScope || "", channel),
    uploadBytes: (name, contentType, body, signal, view, viewScope) => api.callWith("WebBridge.UploadBytes", [name, contentType, body, view || "", viewScope || ""], signal ? { signal } : undefined),
    saveChannelFile: (channelID, ref, sha256, name, view, signal, viewScope) => call("WebBridge.SaveChannelFile", [channelID, ref, sha256, name, view || "", viewScope || ""], signal),
    openExternal: (url) => api.call("WebBridge.OpenExternal", url),
    theme: () => api.call("WebBridge.Theme"),
    setTheme: (mode) => api.call("WebBridge.SetTheme", mode)
  }), enumerable: false });
})();`

var webReservedPrefixes = []string{"/api", "/docs", "/health", "/files", "/assets"}
var webDocsPath = regexp.MustCompile(`^/docs(?:/|$)(?:openapi\.json|scalar-init\.js|scalar\.js|scalar-reference\.js|scalar\.LICENSE)?$`)
var webViewDocument = regexp.MustCompile(`^` + webViewDocumentPattern + `$`)
var webViewKitAsset = regexp.MustCompile(`^/assets/view-kit/[0-9a-f]{8}/(?:runtime\.js|kit\.css)$`)

func isWebReservedPath(name string) bool {
	for _, prefix := range webReservedPrefixes {
		if name == prefix || strings.HasPrefix(name, prefix+"/") {
			return true
		}
	}
	return false
}

func isWebSPAPage(name string) bool {
	if isWebReservedPath(name) {
		return false
	}
	cleaned := path.Clean(name)
	return cleaned == "/" || strings.Contains(cleaned[1:], "/") || path.Ext(cleaned) == ""
}

func webPreviewHost(target *url.URL) bool {
	return target.User == nil && ((target.Scheme == "mygo" && target.Host == "localhost") ||
		(target.Scheme == "http" && target.Host == "mygo.localhost"))
}

func webCleanPath(target *url.URL) bool {
	return target.Path != "" && strings.HasPrefix(target.Path, "/") &&
		(path.Clean(target.Path) == target.Path || path.Clean(target.Path)+"/" == target.Path) &&
		!strings.ContainsAny(target.Path, "\\\x00") && !strings.Contains(strings.ToLower(target.EscapedPath()), "%2f")
}

func isPublicConsoleAsset(name string) bool {
	switch name {
	case "/favicon.svg", "/favicon.ico", "/apple-touch-icon.png", "/icon-192.png", "/icon-512.png", "/manifest.webmanifest", "/theme-init.js":
		return true
	default:
		return false
	}
}

func webPreviewPage(target *url.URL) bool {
	return webPreviewHost(target) && webCleanPath(target) && (isWebSPAPage(target.Path) || target.Path == "/docs" || target.Path == "/docs/")
}

func webScheme(upstream http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, request *http.Request) {
		target := request.URL
		if !webPreviewHost(target) || !webCleanPath(target) {
			http.NotFound(w, request)
			return
		}
		name := target.Path
		file := strings.HasPrefix(name, "/files/") && name != "/files/"
		viewKitAsset := name == "/assets/view-kit" || strings.HasPrefix(name, "/assets/view-kit/")
		asset := isPublicConsoleAsset(name) ||
			(viewKitAsset && webViewKitAsset.MatchString(name)) ||
			(!viewKitAsset && strings.HasPrefix(name, "/assets/") && !strings.HasSuffix(name, "/")) ||
			webDocsPath.MatchString(name)
		docsPage := name == "/docs" || name == "/docs/"
		spaPage := isWebSPAPage(name)
		if !((request.Method == http.MethodGet || request.Method == http.MethodHead) &&
			(file || asset || spaPage || docsPage || webViewDocument.MatchString(name))) {
			http.NotFound(w, request)
			return
		}
		forward := request.Clone(request.Context())
		if spaPage {
			forward.URL.Path = "/"
			forward.URL.RawPath = ""
		}
		forward.Body, forward.ContentLength = nil, 0
		forward.Header.Del("Content-Length")
		upstream.ServeHTTP(w, forward)
	}
}

func webSchemeProxy(client *http.Client) http.Handler {
	return webSchemeProxyLocale(client, func() string { return "en" })
}

func webSchemeProxyLocale(client *http.Client, locale func() string) http.Handler {
	return webSchemeProxyWithStartup(client, locale, nil, 0)
}

func waitForStartup(ctx context.Context, ready <-chan struct{}, grace time.Duration) {
	if ready == nil {
		return
	}
	select {
	case <-ready:
		return
	default:
	}
	if grace <= 0 {
		return
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-ready:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func webSchemeProxyWithStartup(client *http.Client, locale func() string, startupDone <-chan struct{}, startupGrace time.Duration) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: client.Transport,
		Rewrite: func(proxy *httputil.ProxyRequest) {
			proxy.SetURL(&url.URL{Scheme: "http", Host: "socket"})
			proxy.Out.Header.Del("Upgrade")
			if proxy.In.URL.Scheme == "mygo" {
				proxy.Out = proxy.Out.WithContext(context.WithValue(proxy.Out.Context(), mygoSchemeKey{}, true))
			}
			if proxy.In.URL.Path == "/docs" || proxy.In.URL.Path == "/docs/" {
				if lang := locale(); lang != "" {
					proxy.Out.Header.Set("Accept-Language", lang)
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request == nil || !webViewDocument.MatchString(resp.Request.URL.Path) {
				return nil
			}
			if isMygo, _ := resp.Request.Context().Value(mygoSchemeKey{}).(bool); !isMygo {
				return nil
			}
			if headers := resp.Header.Values("Content-Security-Policy"); len(headers) > 0 {
				updated := make([]string, len(headers))
				for i, h := range headers {
					updated[i] = appendMygoMediaCSP(h)
				}
				resp.Header["Content-Security-Policy"] = updated
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, request *http.Request, _ error) {
			w.Header().Set("Cache-Control", "no-store")
			if request.Method == http.MethodGet && (isWebSPAPage(request.URL.Path) || request.URL.Path == "/docs" || request.URL.Path == "/docs/") {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, localizedWebOfflinePage(locale()))
				return
			}
			http.Error(w, "morning is unavailable", http.StatusBadGateway)
		},
	}
	return webScheme(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		waitForStartup(request.Context(), startupDone, startupGrace)
		proxy.ServeHTTP(w, request)
	}))
}
