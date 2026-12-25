package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	collectorconfig "github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	defaultShotWidth         = 1280
	defaultShotHeight        = 800
	defaultShotReadyTimeout  = 10 * time.Second
	defaultShotSettleTimeout = 3 * time.Second
	shotBrowserEnvVar        = "MORNING_BROWSER"
	shotReadOnlyErrorCode    = "plugin.shot_read_only"
	browserUnavailableCode   = "browser_unavailable"
)

var (
	errBrowserUnavailable = errors.Define(
		browserUnavailableCode,
		errors.Unavailable,
		"No Chromium-based browser found",
		"Set MORNING_BROWSER to a Chrome, Chromium, or Edge executable path.",
	)
	errShotApprovalRequired = errors.Define(
		pluginApprovalRequiredCode,
		errors.PermissionDenied,
		"Plugin capability change requires administrator approval",
		"Confirm the package capabilities in the morning host UI before running it.",
	)
	devToolsWSURLPattern = regexp.MustCompile(`DevTools listening on (ws://[^\s]+)`)
)

type pluginShotOptions struct {
	Target        string
	Page          string
	Theme         string
	Width         int
	Height        int
	Out           string
	JSON          bool
	ReadyTimeout  time.Duration
	SettleTimeout time.Duration
	Connect       func() (*platform.Client, error)
	ReadDirectory func(string) (model.PluginBundle, error)
	FindBrowser   func() (string, error)
	Capture       func(ctx context.Context, browserPath, targetURL string, cfg shotCaptureConfig) (shotCaptureOutput, error)
}

type shotCaptureConfig struct {
	Width         int
	Height        int
	Theme         string
	ReadyTimeout  time.Duration
	SettleTimeout time.Duration
}

type shotCaptureOutput struct {
	PNG             []byte
	Settled         bool
	Errors          []string
	PendingRequests int
}

type pluginShotResult struct {
	Path            string   `json:"path"`
	Width           int      `json:"width"`
	Height          int      `json:"height"`
	Theme           string   `json:"theme"`
	Settled         bool     `json:"settled"`
	Errors          []string `json:"errors"`
	PendingRequests int      `json:"pendingRequests"`
}

type shotTargetView struct {
	PluginName      string
	PageID          string
	DocumentHTML    []byte
	DocumentCSP     string
	PluginConfig    jsontext.Value
	PluginTemplates map[string]string
	Upstream        *platform.Client
}

func fetchShotPluginViewConfig(ctx context.Context, client *platform.Client, pluginName string) (jsontext.Value, map[string]string) {
	if client == nil || pluginName == "" {
		return nil, nil
	}
	status, _, raw, err := client.ProxyViewRequest(ctx, http.MethodGet, "/api/v1/views/plugin/"+url.PathEscape(pluginName)+"/config", nil, http.Header{"Accept": {"application/json"}}, nil)
	if err != nil || status != http.StatusOK {
		return nil, nil
	}
	var env struct {
		Code string `json:"code"`
		Data struct {
			Config    jsontext.Value    `json:"config"`
			Templates map[string]string `json:"templates"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Code != "ok" {
		return nil, nil
	}
	return env.Data.Config, env.Data.Templates
}

func runPluginShot(ctx context.Context, opts pluginShotOptions) (pluginShotResult, error) {
	theme := cmp.Or(strings.ToLower(strings.TrimSpace(opts.Theme)), pluginview.SchemeLight)
	if theme != pluginview.SchemeLight && theme != pluginview.SchemeDark {
		return pluginShotResult{}, errors.ErrInvalidArgument.New("theme must be light or dark")
	}
	width := opts.Width
	if width == 0 {
		width = defaultShotWidth
	}
	height := opts.Height
	if height == 0 {
		height = defaultShotHeight
	}
	if width < 100 || width > 4096 || height < 100 || height > 4096 {
		return pluginShotResult{}, errors.ErrInvalidArgument.New("width and height must be between 100 and 4096")
	}
	readyTimeout := opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = defaultShotReadyTimeout
	}
	settleTimeout := opts.SettleTimeout
	if settleTimeout <= 0 {
		settleTimeout = defaultShotSettleTimeout
	}

	findBrowser := opts.FindBrowser
	if findBrowser == nil {
		findBrowser = discoverSystemChromium
	}
	browserPath, err := findBrowser()
	if err != nil {
		return pluginShotResult{}, err
	}

	targetView, cleanupTarget, err := resolveShotTargetView(ctx, opts.Target, opts.Page, theme, opts.Connect, opts.ReadDirectory)
	if err != nil {
		return pluginShotResult{}, err
	}
	defer cleanupTarget()

	loopback, err := startShotLoopbackServer(targetView, theme)
	if err != nil {
		return pluginShotResult{}, err
	}
	defer loopback.Close()

	captureFn := opts.Capture
	if captureFn == nil {
		captureFn = captureShotWithChromium
	}
	captured, err := captureFn(ctx, browserPath, loopback.HostURL(), shotCaptureConfig{
		Width:         width,
		Height:        height,
		Theme:         theme,
		ReadyTimeout:  readyTimeout,
		SettleTimeout: settleTimeout,
	})
	if err != nil {
		return pluginShotResult{}, err
	}

	outPath := strings.TrimSpace(opts.Out)
	if outPath == "" {
		outPath = filepath.Join(os.TempDir(), fmt.Sprintf("morning-shot-%s-%s.png", targetView.PluginName, targetView.PageID))
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return pluginShotResult{}, err
	}
	if err := writeFileAtomic(absOut, captured.PNG, 0o644); err != nil {
		return pluginShotResult{}, err
	}
	errs := captured.Errors
	if errs == nil {
		errs = []string{}
	}
	return pluginShotResult{
		Path:            absOut,
		Width:           width,
		Height:          height,
		Theme:           theme,
		Settled:         captured.Settled,
		Errors:          errs,
		PendingRequests: captured.PendingRequests,
	}, nil
}

func discoverSystemChromium() (string, error) {
	return findChromiumBrowser(runtime.GOOS, collectorconfig.ResolveBrowserPath(), os.Stat, exec.LookPath, collectorconfig.WindowsProgramDirs)
}

func findChromiumBrowser(
	goos string,
	envBrowser string,
	statFn func(string) (os.FileInfo, error),
	lookPathFn func(string) (string, error),
	winProgramDirsFn func() []string,
) (string, error) {
	isExecutable := func(candidate string) bool {
		if candidate == "" {
			return false
		}
		info, err := statFn(candidate)
		if err != nil || info.IsDir() {
			return false
		}
		if goos != "windows" && info.Mode()&0o111 == 0 {
			return false
		}
		return true
	}

	if explicit := strings.TrimSpace(envBrowser); explicit != "" {
		if isExecutable(explicit) {
			return explicit, nil
		}
		if resolved, err := lookPathFn(explicit); err == nil && isExecutable(resolved) {
			return resolved, nil
		}
		return "", errBrowserUnavailable.New("Configured MORNING_BROWSER executable was not found: " + explicit)
	}

	var candidates []string
	var lookupNames []string
	switch goos {
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		}
		lookupNames = []string{"google-chrome", "chromium", "chromium-browser", "microsoft-edge"}
	case "windows":
		for _, base := range winProgramDirsFn() {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(base, "Chromium", "Application", "chrome.exe"),
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
			)
		}
		lookupNames = []string{"chrome.exe", "chromium.exe", "msedge.exe"}
	default:
		candidates = []string{
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/microsoft-edge",
			"/usr/bin/microsoft-edge-stable",
		}
		lookupNames = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "microsoft-edge-stable"}
	}

	for _, candidate := range candidates {
		if isExecutable(candidate) {
			return candidate, nil
		}
	}
	for _, name := range lookupNames {
		if resolved, err := lookPathFn(name); err == nil && isExecutable(resolved) {
			return resolved, nil
		}
	}
	return "", errBrowserUnavailable.New("No Chrome, Chromium, or Microsoft Edge executable was found on this machine")
}

func resolveShotTargetView(
	ctx context.Context,
	target string,
	requestedPage string,
	theme string,
	connect func() (*platform.Client, error),
	readDirectory func(string) (model.PluginBundle, error),
) (shotTargetView, func(), error) {
	noop := func() {}
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return resolveShotLocalDir(ctx, target, requestedPage, theme, connect, readDirectory)
	}
	if connect == nil {
		return shotTargetView{}, noop, errors.ErrUnavailable.New("morning server connection is unavailable")
	}
	client, err := connect()
	if err != nil {
		return shotTargetView{}, noop, err
	}
	cleanup := func() { client.Close() }

	items, err := client.ListPluginsManagement(ctx)
	if err != nil {
		cleanup()
		return shotTargetView{}, noop, err
	}
	var item *platform.PluginManagementItem
	for i := range items {
		if items[i].Name == target {
			item = &items[i]
			break
		}
	}
	if item == nil {
		cleanup()
		return shotTargetView{}, noop, errors.ErrNotFound.New("Plugin not found: " + target)
	}
	if item.ApprovalRequired {
		cleanup()
		return shotTargetView{}, noop, errShotApprovalRequired.New("Plugin requires host UI approval before taking a screenshot: " + target)
	}
	if item.UI == nil || item.UI.Digest == "" {
		cleanup()
		return shotTargetView{}, noop, pluginInvalidError("Plugin has no loadable UI views: " + target)
	}
	entryID, err := selectManagementViewEntry(item.UI, requestedPage)
	if err != nil {
		cleanup()
		return shotTargetView{}, noop, err
	}
	docHTML, docCSP, err := client.FetchPluginViewDocument(ctx, item.Name, entryID, item.UI.Digest, theme, true)
	if err != nil {
		cleanup()
		return shotTargetView{}, noop, err
	}
	pluginCfg, pluginTemplates := fetchShotPluginViewConfig(ctx, client, item.Name)
	return shotTargetView{
		PluginName:      item.Name,
		PageID:          entryID,
		DocumentHTML:    docHTML,
		DocumentCSP:     docCSP,
		PluginConfig:    pluginCfg,
		PluginTemplates: pluginTemplates,
		Upstream:        client,
	}, cleanup, nil
}

func resolveShotLocalDir(
	ctx context.Context,
	dir string,
	requestedPage string,
	theme string,
	connect func() (*platform.Client, error),
	readDirectory func(string) (model.PluginBundle, error),
) (shotTargetView, func(), error) {
	noop := func() {}
	if readDirectory == nil {
		return shotTargetView{}, noop, errors.ErrUnavailable.New("Local plugin reader is unavailable")
	}
	bundle, err := readDirectory(dir)
	if err != nil {
		return shotTargetView{}, noop, pluginInvalidError(err.Error())
	}
	if bundle.Manifest.UI == nil || !bundle.Manifest.UI.HasViews() {
		return shotTargetView{}, noop, pluginInvalidError("Plugin directory declares no UI views")
	}
	entryID, entryPath, err := selectBundleViewEntry(bundle.Manifest.UI, requestedPage)
	if err != nil {
		return shotTargetView{}, noop, err
	}
	snapFiles := make(map[string][]byte, len(bundle.Files))
	maps.Copy(snapFiles, bundle.Files)
	doc, err := pluginview.BundleWeb(ctx, pluginview.Snapshot{
		Entry: entryPath,
		Files: snapFiles,
	})
	if err != nil {
		return shotTargetView{}, noop, pluginInvalidError(err.Error())
	}
	nonce := doc.Nonce()
	var buf bytes.Buffer
	if _, err := doc.WriteResponseWithOptions(&buf, pluginview.RenderOptions{
		Nonce:     nonce,
		Scheme:    theme,
		InlineKit: true,
	}); err != nil {
		return shotTargetView{}, noop, err
	}
	var upstream *platform.Client
	cleanup := noop
	if connect != nil {
		if client, connErr := connect(); connErr == nil {
			upstream = client
			cleanup = func() { client.Close() }
		}
	}
	pluginCfg, pluginTemplates := fetchShotPluginViewConfig(ctx, upstream, bundle.Manifest.Name)
	return shotTargetView{
		PluginName:      bundle.Manifest.Name,
		PageID:          entryID,
		DocumentHTML:    buf.Bytes(),
		DocumentCSP:     pluginview.Policy(nonce),
		PluginConfig:    pluginCfg,
		PluginTemplates: pluginTemplates,
		Upstream:        upstream,
	}, cleanup, nil
}

func selectManagementViewEntry(ui *platform.PluginManagementUI, requested string) (string, error) {
	if requested != "" {
		for _, p := range ui.Pages {
			if p.ID == requested {
				return p.ID, nil
			}
		}
		for _, p := range ui.Panels {
			if p.ID == requested {
				return p.ID, nil
			}
		}
		return "", pluginInvalidError("Declared UI page or panel not found: " + requested)
	}
	if len(ui.Pages) > 0 {
		return ui.Pages[0].ID, nil
	}
	if len(ui.Panels) > 0 {
		return ui.Panels[0].ID, nil
	}
	return "", pluginInvalidError("Plugin declares no UI pages or panels")
}

func selectBundleViewEntry(ui *model.PluginUI, requested string) (string, string, error) {
	if requested != "" {
		entry, _, _, ok := ui.Entry(requested)
		if !ok {
			return "", "", pluginInvalidError("Declared UI page or panel not found: " + requested)
		}
		if entry == "" {
			return "", "", pluginInvalidError("Declarative board page does not have a renderable view entry: " + requested)
		}
		return requested, entry, nil
	}
	for _, p := range ui.Pages {
		if p.Entry != "" {
			return p.ID, p.Entry, nil
		}
	}
	for _, p := range ui.Panels {
		if p.Entry != "" {
			return p.ID, p.Entry, nil
		}
	}
	return "", "", pluginInvalidError("Plugin declares no renderable UI pages or panels")
}

type shotLoopbackServer struct {
	listener net.Listener
	server   *http.Server
	token    string
	view     shotTargetView
	theme    string
}

func startShotLoopbackServer(view shotTargetView, theme string) (*shotLoopbackServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &shotLoopbackServer{
		listener: ln,
		token:    rand.Text(),
		view:     view,
		theme:    theme,
	}
	s.server = &http.Server{
		Handler:           http.HandlerFunc(s.serveHTTP),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = s.server.Serve(ln)
	}()
	return s, nil
}

func (s *shotLoopbackServer) HostURL() string {
	return "http://" + s.listener.Addr().String() + "/" + s.token + "/host"
}

func (s *shotLoopbackServer) APIBaseURL() string {
	return "http://" + s.listener.Addr().String() + "/" + s.token + "/api"
}

func (s *shotLoopbackServer) Close() {
	if s.server != nil {
		_ = s.server.Close()
	}
}

func (s *shotLoopbackServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/favicon.ico" && r.Method == http.MethodGet {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	reqToken, rest, ok := strings.Cut(trimmed, "/")
	if !ok || subtle.ConstantTimeCompare([]byte(reqToken), []byte(s.token)) != 1 {
		writeShotErrorJSON(w, http.StatusForbidden, "common.permission_denied", "Invalid or expired screenshot session token")
		return
	}
	switch {
	case rest == "host" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, renderShotHostHTML(s.token, s.view.PluginName, s.theme, s.view.PluginConfig, s.view.PluginTemplates))
	case rest == "view" && r.Method == http.MethodGet:
		if s.view.DocumentCSP != "" {
			w.Header().Set("Content-Security-Policy", s.view.DocumentCSP)
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(s.view.DocumentHTML)
	case strings.HasPrefix(rest, "api/"):
		apiPath := "/" + strings.TrimPrefix(rest, "api/")
		s.serveReadOnlyProxy(w, r, apiPath)
	default:
		writeShotErrorJSON(w, http.StatusNotFound, "common.not_found", "Screenshot route not found")
	}
}

func (s *shotLoopbackServer) serveReadOnlyProxy(w http.ResponseWriter, r *http.Request, apiPath string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeShotErrorJSON(w, http.StatusBadRequest, "common.invalid_argument", "Cannot read request body")
		return
	}
	if reason := checkShotReadOnlyPolicy(r.Method, apiPath, body, s.view.PluginName); reason != "" {
		writeShotErrorJSON(w, http.StatusForbidden, shotReadOnlyErrorCode, reason)
		return
	}
	if s.view.Upstream == nil {
		writeShotErrorJSON(w, http.StatusServiceUnavailable, "common.unavailable", "morning server is not connected for read-only API proxy")
		return
	}
	fwdHeaders := make(http.Header)
	fwdHeaders.Set("Accept", "application/json")
	if ct := r.Header.Get("Content-Type"); ct != "" {
		fwdHeaders.Set("Content-Type", ct)
	}
	fwdHeaders.Set("X-Morning-View", "plugin:"+s.view.PluginName)
	fwdHeaders.Set("X-Morning-View-Scope", "write=0")

	status, respHeaders, respBody, err := s.view.Upstream.ProxyViewRequest(r.Context(), r.Method, apiPath, r.URL.Query(), fwdHeaders, body)
	if err != nil {
		writeShotErrorJSON(w, http.StatusBadGateway, "common.upstream", errors.Describe(err).Text())
		return
	}
	if ct := respHeaders.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	if src := respHeaders.Get("X-Morning-Source"); src != "" {
		w.Header().Set("X-Morning-Source", src)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(respBody)
}

func writeShotErrorJSON(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	raw, _ := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message})
	_, _ = w.Write(raw)
}

// checkShotReadOnlyPolicy returns a non-empty denial reason if the request targets a blocked endpoint.
// Plugin ui.server handler read-only enforcement is delegated to the backend via X-Morning-View-Scope: write=0.
func checkShotReadOnlyPolicy(method, apiPath string, body []byte, pluginName string) string {
	cleanPath := path.Clean(apiPath)
	if !strings.HasPrefix(cleanPath, "/api/v1/") {
		return "Only /api/v1/ read-only endpoints are permitted in screenshot mode"
	}
	switch method {
	case http.MethodGet, http.MethodHead:
		for _, blocked := range []string{
			"/api/v1/apikeys",
			"/api/v1/plugins",
			"/api/v1/chat",
			"/api/v1/system",
			"/api/v1/lan-sharing",
			"/api/v1/remotes",
			"/api/v1/accounts",
			"/api/v1/automations",
		} {
			if cleanPath == blocked || strings.HasPrefix(cleanPath, blocked+"/") {
				return "Control-plane endpoint is blocked in screenshot mode: " + cleanPath
			}
		}
		return ""
	case http.MethodPost:
		if cleanPath == "/api/v1/workspace/search" || cleanPath == "/api/v1/messages/search" {
			return ""
		}
		if rest, ok := strings.CutPrefix(cleanPath, "/api/v1/workspace/tables/"); ok {
			parts := strings.Split(rest, "/")
			if len(parts) == 3 && parts[0] != "" && parts[1] == "rows" && (parts[2] == "query" || parts[2] == "window") {
				return ""
			}
			return "Table write operations are blocked in morning plugin shot read-only mode"
		}
		expectedCallPath := "/api/v1/views/plugin/" + pluginName + "/call"
		if cleanPath == expectedCallPath {
			var payload struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(body, &payload); err != nil || strings.TrimSpace(payload.Name) == "" {
				return "Plugin view handler call requires a valid handler name"
			}
			return ""
		}
		if strings.HasPrefix(cleanPath, "/api/v1/channels/") && strings.HasSuffix(cleanPath, "/messages") {
			return "Sending messages is blocked in morning plugin shot read-only mode"
		}
		return "Write POST endpoint is blocked in morning plugin shot read-only mode: " + cleanPath
	default:
		return fmt.Sprintf("HTTP %s is blocked in morning plugin shot read-only mode", method)
	}
}

func renderShotHostHTML(token, pluginName, theme string, pluginConfig jsontext.Value, pluginTemplates map[string]string) string {
	tokenJSON, _ := json.Marshal(token)
	pluginJSON, _ := json.Marshal(pluginName)
	themeJSON, _ := json.Marshal(theme)
	cfgJSON := pluginConfig
	if len(bytes.TrimSpace(cfgJSON)) == 0 {
		cfgJSON = jsontext.Value(`{}`)
	}
	tplJSON := []byte(`{}`)
	if len(pluginTemplates) > 0 {
		if encoded, err := json.Marshal(pluginTemplates); err == nil {
			tplJSON = encoded
		}
	}
	return fmt.Sprintf(`<!doctype html>
<html>
<head>
<meta charset="utf-8">
<link rel="icon" href="data:,">
<style>html,body{margin:0;padding:0;width:100%%;height:100%%;overflow:hidden}iframe{width:100vw;height:100vh;border:0;display:block}</style>
</head>
<body>
<iframe id="morning-shot-frame" src="/%s/view" sandbox="allow-scripts"></iframe>
<script>
(() => {
  const TOKEN = %s;
  const PLUGIN = %s;
  const THEME = %s;
  const PLUGIN_CONFIG = %s;
  const PLUGIN_TEMPLATES = %s;
  const API_PREFIX = "/" + TOKEN + "/api";
  const state = { ready: false, errors: [], pendingRequests: 0 };
  window.__morningShotState = state;
  const pushError = (msg) => {
    const text = String(msg || "").trim();
    if (text && state.errors.length < 100) state.errors.push(text);
  };
  const normPath = (p) => {
    const raw = String(p || "");
    if (!raw) return "/api/v1/";
    return raw.startsWith("/") ? raw : "/" + raw;
  };
  const validateChannelPath = (rawPath, allowEmpty) => {
    if (typeof rawPath !== "string") throw new Error("Unsupported channel API path.");
    if (rawPath === "") {
      if (allowEmpty) return "";
      throw new Error("Unsupported channel API path.");
    }
    if (!rawPath.startsWith("/") || rawPath.startsWith("//") || rawPath.startsWith("/api/") || rawPath.includes("..") || rawPath.includes("\\") || rawPath.includes("?") || rawPath.includes("#") || /[\u0000-\u001f\u007f]/.test(rawPath)) {
      throw new Error("Unsupported channel API path.");
    }
    return rawPath;
  };
  const expandChannelPath = (rawPath, pathParams) => {
    return rawPath.replace(/\{([A-Za-z0-9_]+)\}/g, (_, key) => {
      const raw = pathParams && typeof pathParams === "object" ? pathParams[key] : undefined;
      if (typeof raw !== "string" || !raw) throw new Error("Missing required parameter: " + key);
      return encodeURIComponent(raw);
    });
  };
  const serializeQuery = (input) => {
    if (input === undefined || input === null) return "";
    if (typeof input !== "object" || Array.isArray(input)) throw new Error("Query params must be a plain object.");
    const params = new URLSearchParams();
    for (const [k, v] of Object.entries(input)) {
      if (v === undefined || v === null) continue;
      if (typeof v === "object" && !Array.isArray(v)) params.set(k, JSON.stringify(v));
      else if (typeof v === "string" || typeof v === "number" || typeof v === "boolean") params.set(k, String(v));
      else throw new Error("Invalid query parameter value: " + k);
    }
    const qs = params.toString();
    return qs ? "?" + qs : "";
  };
  const doFetch = async (method, apiPath, body) => {
    state.pendingRequests += 1;
    try {
      const init = { method, headers: { "Accept": "application/json" } };
      if (body !== undefined) {
        init.headers["Content-Type"] = "application/json";
        init.body = typeof body === "string" ? body : JSON.stringify(body);
      }
      const resp = await fetch(API_PREFIX + normPath(apiPath), init);
      const text = await resp.text();
      let parsed = null;
      try { parsed = JSON.parse(text); } catch {}
      if (!resp.ok || !parsed || parsed.code !== "ok") {
        const errMsg = (parsed && parsed.message) || ("HTTP " + resp.status);
        const err = new Error(errMsg);
        err.status = resp.status;
        err.code = (parsed && parsed.code) || "";
        throw err;
      }
      const source = resp.headers.get("X-Morning-Source") === "backup" ? "backup" : undefined;
      return { data: parsed.data, source };
    } finally {
      state.pendingRequests = Math.max(0, state.pendingRequests - 1);
    }
  };
  window.addEventListener("message", (event) => {
    if (!event.data || event.data.type !== "morning-plugin-connect" || !event.ports || !event.ports[0]) return;
    const port = event.ports[0];
    port.onmessage = async (ev) => {
      const msg = ev.data || {};
      const reply = (payload) => port.postMessage({ type: "morning-plugin", id: msg.id, ...payload });
      if (msg.op === "lifecycle") {
        if (msg.action === "ready") {
          state.ready = true;
          reply({ value: { ok: true } });
        } else if (msg.action === "console" || msg.action === "error") {
          pushError(msg.text);
          reply({ value: { ok: true } });
        } else {
          reply({ value: { ok: true } });
        }
        return;
      }
      if (msg.op === "ui") {
        reply({ value: { ok: true } });
        return;
      }
      if (msg.op === "http") {
        try {
          let data;
          if (msg.kind === "api.get") {
            const rawPath = validateChannelPath(msg.path, true);
            const options = msg.options && typeof msg.options === "object" ? msg.options : {};
            const channelID = typeof options.channelID === "string" ? options.channelID.trim() : "";
            if (!channelID) throw new Error("channelID is required for plugin channel API requests.");
            const expanded = expandChannelPath(rawPath, options.path);
            const qs = serializeQuery(options.query);
            const res = await doFetch("GET", "/api/v1/channels/" + encodeURIComponent(channelID) + expanded + qs);
            data = res.source ? { data: res.data, source: res.source } : { data: res.data };
          } else if (msg.kind === "api.post") {
            const rawPath = validateChannelPath(msg.path, false);
            const options = msg.options && typeof msg.options === "object" ? msg.options : {};
            const channelID = typeof options.channelID === "string" ? options.channelID.trim() : "";
            if (!channelID) throw new Error("channelID is required for plugin channel API requests.");
            const expanded = expandChannelPath(rawPath, options.path);
            const rawBody = options.body && typeof options.body === "object" ? options.body : {};
            const body = rawPath === "/messages" ? { ...rawBody, stream: false } : rawPath === "/sync" ? { refresh: Boolean(rawBody.refresh) } : rawBody;
            const res = await doFetch("POST", "/api/v1/channels/" + encodeURIComponent(channelID) + expanded, body);
            data = res.source ? { data: res.data, source: res.source } : { data: res.data };
          } else if (msg.kind === "request") {
            const method = typeof msg.method === "string" ? msg.method.toUpperCase() : "GET";
            const rawPath = typeof msg.path === "string" ? msg.path : "";
            if (!["GET", "POST", "PUT", "PATCH", "DELETE"].includes(method) || !rawPath.startsWith("/api/v1/") || rawPath.includes("..")) {
              throw new Error("Unsupported request in shot mode.");
            }
            const qs = serializeQuery(msg.query);
            const res = await doFetch(method, rawPath + qs, msg.body);
            data = res.data;
          } else if (msg.kind === "table.getSchema") {
            const res = await doFetch("GET", "/api/v1/workspace/tables/" + encodeURIComponent(msg.tableID || ""));
            data = res.data;
          } else if (msg.kind === "table.queryWindow") {
            const res = await doFetch("POST", "/api/v1/workspace/tables/" + encodeURIComponent(msg.tableID || "") + "/rows/window", msg.query || {});
            data = res.data;
          } else if (msg.kind === "table.queryStats") {
            const res = await doFetch("POST", "/api/v1/workspace/tables/" + encodeURIComponent(msg.tableID || "") + "/rows/query", msg.query || {});
            data = res.data;
          } else if (msg.kind === "table.mutateRows") {
            const res = await doFetch("POST", "/api/v1/workspace/tables/" + encodeURIComponent(msg.tableID || "") + "/rows", msg.payload || {});
            data = res.data;
          } else if (msg.kind === "kv.get") {
            const q = new URLSearchParams({ scope: msg.scope === "shared" ? "plugin:" + PLUGIN + ":shared" : "plugin:" + PLUGIN + ":u:admin" });
            if (msg.key !== undefined) q.set("key", String(msg.key));
            const res = await doFetch("GET", "/api/v1/views/kv?" + q.toString());
            data = res.data;
          } else if (msg.kind === "kv.list") {
            const q = new URLSearchParams({ scope: msg.scope === "shared" ? "plugin:" + PLUGIN + ":shared" : "plugin:" + PLUGIN + ":u:admin" });
            if (msg.prefix) q.set("prefix", String(msg.prefix));
            if (msg.limit !== undefined) q.set("limit", String(msg.limit));
            if (msg.cursor) q.set("cursor", String(msg.cursor));
            const res = await doFetch("GET", "/api/v1/views/kv?" + q.toString());
            data = res.data;
          } else if (msg.kind === "kv.set") {
            const res = await doFetch("PUT", "/api/v1/views/kv", { scope: "plugin:" + PLUGIN + ":u:admin", key: msg.key, value: msg.value, expectedRevision: msg.expectedRevision || 0 });
            data = res.data;
          } else if (msg.kind === "kv.delete") {
            const res = await doFetch("DELETE", "/api/v1/views/kv?scope=" + encodeURIComponent("plugin:" + PLUGIN + ":u:admin") + "&key=" + encodeURIComponent(msg.key || ""));
            data = res.data;
          } else if (msg.kind === "call") {
            const res = await doFetch("POST", "/api/v1/views/plugin/" + encodeURIComponent(PLUGIN) + "/call", { name: msg.name, args: msg.args || {} });
            const rawOut = res.data && typeof res.data === "object" ? res.data.output : "";
            try { data = JSON.parse(rawOut); } catch { data = rawOut; }
          } else {
            throw new Error("Unsupported bridge op in shot mode: " + String(msg.kind));
          }
          reply({ value: data });
        } catch (err) {
          reply({ error: err && err.message ? err.message : String(err), status: err && err.status, code: err && err.code });
        }
        return;
      }
      reply({ error: "Unsupported op in shot mode: " + String(msg.op) });
    };
    port.postMessage({
      type: "morning-plugin",
      event: "theme",
      value: { colorScheme: THEME },
      capabilities: ["api.get", "api.post", "table.getSchema", "table.queryWindow", "table.queryStats", "kv.get", "kv.list", "call"],
      context: { slot: "page", contextRevision: 1, pluginConfig: PLUGIN_CONFIG, pluginTemplates: PLUGIN_TEMPLATES },
    });
  });
})();
</script>
</body>
</html>`, token, string(tokenJSON), string(pluginJSON), string(themeJSON), string(cfgJSON), string(tplJSON))
}

func captureShotWithChromium(ctx context.Context, browserPath, targetURL string, cfg shotCaptureConfig) (shotCaptureOutput, error) {
	profileDir, err := os.MkdirTemp("", "morning-shot-profile-*")
	if err != nil {
		return shotCaptureOutput{}, err
	}
	defer func() { _ = os.RemoveAll(profileDir) }()

	runCtx, cancel := context.WithTimeout(ctx, cfg.ReadyTimeout+cfg.SettleTimeout+15*time.Second)
	defer cancel()

	args := []string{
		"--headless=new",
		"--disable-gpu",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-extensions",
		"--disable-sync",
		"--mute-audio",
		"--remote-debugging-port=0",
		fmt.Sprintf("--window-size=%d,%d", cfg.Width, cfg.Height),
		"--user-data-dir=" + profileDir,
		"about:blank",
	}
	cmd := exec.CommandContext(runCtx, browserPath, args...)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return shotCaptureOutput{}, err
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return shotCaptureOutput{}, errors.ErrInternal.Wrap(err, "Failed to start Chromium browser")
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	browserWSURL, err := waitForDevToolsWSURL(runCtx, stderrPipe)
	if err != nil {
		return shotCaptureOutput{}, err
	}
	pageWSURL, err := resolveCDPPageWSURL(runCtx, browserWSURL)
	if err != nil {
		return shotCaptureOutput{}, err
	}
	return driveCDPPage(runCtx, pageWSURL, targetURL, cfg)
}

func waitForDevToolsWSURL(ctx context.Context, r io.Reader) (string, error) {
	ch := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			line := scanner.Text()
			if m := devToolsWSURLPattern.FindStringSubmatch(line); len(m) == 2 {
				ch <- m[1]
				_, _ = io.Copy(io.Discard, r)
				return
			}
		}
		if err := scanner.Err(); err != nil {
			errCh <- err
			return
		}
		errCh <- errors.ErrInternal.New("Chromium exited before exposing a DevTools endpoint")
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case wsURL := <-ch:
		return wsURL, nil
	case err := <-errCh:
		return "", err
	}
}

func resolveCDPPageWSURL(ctx context.Context, browserWSURL string) (string, error) {
	parsed, err := url.Parse(browserWSURL)
	if err != nil {
		return "", err
	}
	listURL := "http://" + parsed.Host + "/json/list"
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if err != nil {
			return "", err
		}
		resp, err := client.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				var targets []struct {
					Type                 string `json:"type"`
					WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
				}
				if json.Unmarshal(body, &targets) == nil {
					for _, t := range targets {
						if t.Type == "page" && t.WebSocketDebuggerURL != "" {
							return t.WebSocketDebuggerURL, nil
						}
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return "", errors.ErrInternal.New("Timed out waiting for a Chromium page target")
}

type cdpSession struct {
	conn      *websocket.Conn
	nextID    atomic.Int64
	mu        sync.Mutex
	pending   map[int64]chan cdpReply
	errors    []string
	readErr   error
	done      chan struct{}
	writeLock sync.Mutex
}

type cdpReply struct {
	Result jsontext.Value
	Err    error
}

func newCDPSession(ctx context.Context, wsURL string) (*cdpSession, error) {
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(32 << 20)
	s := &cdpSession{
		conn:    conn,
		pending: make(map[int64]chan cdpReply),
		done:    make(chan struct{}),
	}
	go s.readLoop(ctx)
	return s, nil
}

func (s *cdpSession) Close() {
	_ = s.conn.Close(websocket.StatusNormalClosure, "done")
}

func (s *cdpSession) readLoop(ctx context.Context) {
	defer close(s.done)
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			s.mu.Lock()
			s.readErr = err
			for id, ch := range s.pending {
				ch <- cdpReply{Err: err}
				delete(s.pending, id)
			}
			s.mu.Unlock()
			return
		}
		var msg struct {
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params jsontext.Value `json:"params"`
			Result jsontext.Value `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.ID > 0 {
			s.mu.Lock()
			ch := s.pending[msg.ID]
			delete(s.pending, msg.ID)
			s.mu.Unlock()
			if ch != nil {
				if msg.Error != nil {
					ch <- cdpReply{Err: errors.ErrInternal.New("CDP error: " + msg.Error.Message)}
				} else {
					ch <- cdpReply{Result: msg.Result}
				}
			}
			continue
		}
		s.handleEvent(msg.Method, msg.Params)
	}
}

func (s *cdpSession) handleEvent(method string, params jsontext.Value) {
	switch method {
	case "Runtime.consoleAPICalled":
		var payload struct {
			Type string `json:"type"`
			Args []struct {
				Value       any    `json:"value"`
				Description string `json:"description"`
			} `json:"args"`
		}
		if json.Unmarshal(params, &payload) == nil && payload.Type == "error" {
			parts := make([]string, 0, len(payload.Args))
			for _, a := range payload.Args {
				if a.Description != "" {
					parts = append(parts, a.Description)
				} else if a.Value != nil {
					parts = append(parts, fmt.Sprint(a.Value))
				}
			}
			if text := strings.TrimSpace(strings.Join(parts, " ")); text != "" {
				s.appendError(text)
			}
		}
	case "Runtime.exceptionThrown":
		var payload struct {
			ExceptionDetails struct {
				Text      string `json:"text"`
				Exception *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(params, &payload) == nil {
			text := payload.ExceptionDetails.Text
			if payload.ExceptionDetails.Exception != nil && payload.ExceptionDetails.Exception.Description != "" {
				text = payload.ExceptionDetails.Exception.Description
			}
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				s.appendError(trimmed)
			}
		}
	case "Log.entryAdded":
		var payload struct {
			Entry struct {
				Level string `json:"level"`
				Text  string `json:"text"`
			} `json:"entry"`
		}
		if json.Unmarshal(params, &payload) == nil && payload.Entry.Level == "error" {
			if trimmed := strings.TrimSpace(payload.Entry.Text); trimmed != "" {
				s.appendError(trimmed)
			}
		}
	}
}

func (s *cdpSession) appendError(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.errors, text) {
		s.errors = append(s.errors, text)
	}
}

func (s *cdpSession) collectedErrors() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.errors)
}

func (s *cdpSession) call(ctx context.Context, method string, params any) (jsontext.Value, error) {
	id := s.nextID.Add(1)
	ch := make(chan cdpReply, 1)
	s.mu.Lock()
	if s.readErr != nil {
		err := s.readErr
		s.mu.Unlock()
		return nil, err
	}
	s.pending[id] = ch
	s.mu.Unlock()

	reqBody, err := json.Marshal(struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}{ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	s.writeLock.Lock()
	writeErr := s.conn.Write(ctx, websocket.MessageText, reqBody)
	s.writeLock.Unlock()
	if writeErr != nil {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return nil, writeErr
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case reply := <-ch:
		return reply.Result, reply.Err
	}
}

func driveCDPPage(ctx context.Context, pageWSURL, targetURL string, cfg shotCaptureConfig) (shotCaptureOutput, error) {
	session, err := newCDPSession(ctx, pageWSURL)
	if err != nil {
		return shotCaptureOutput{}, err
	}
	defer session.Close()

	for _, step := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Runtime.enable", nil},
		{"Log.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{
			"width":             cfg.Width,
			"height":            cfg.Height,
			"deviceScaleFactor": 1,
			"mobile":            false,
		}},
		{"Emulation.setEmulatedMedia", map[string]any{
			"features": []map[string]string{
				{"name": "prefers-color-scheme", "value": cfg.Theme},
			},
		}},
		{"Page.navigate", map[string]any{"url": targetURL}},
	} {
		if _, err := session.call(ctx, step.method, step.params); err != nil {
			return shotCaptureOutput{}, err
		}
	}

	type pageShotState struct {
		Ready           bool     `json:"ready"`
		Errors          []string `json:"errors"`
		PendingRequests int      `json:"pendingRequests"`
	}
	evalState := func() (pageShotState, bool) {
		res, evalErr := session.call(ctx, "Runtime.evaluate", map[string]any{
			"expression":    `JSON.stringify(window.__morningShotState || {ready:false,errors:[],pendingRequests:0})`,
			"returnByValue": true,
		})
		if evalErr != nil {
			return pageShotState{}, false
		}
		var env struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		if json.Unmarshal(res, &env) != nil || env.Result.Value == "" {
			return pageShotState{}, false
		}
		var st pageShotState
		if json.Unmarshal([]byte(env.Result.Value), &st) != nil {
			return pageShotState{}, false
		}
		return st, true
	}

	readyDeadline := time.Now().Add(cfg.ReadyTimeout)
	var settleDeadline time.Time
	var settledSince time.Time
	var lastState pageShotState
	settled := false

	for {
		st, ok := evalState()
		if ok {
			lastState = st
			if st.Ready {
				if settleDeadline.IsZero() {
					settleDeadline = time.Now().Add(cfg.SettleTimeout)
				}
				if st.PendingRequests == 0 {
					if settledSince.IsZero() {
						settledSince = time.Now()
					}
					if time.Since(settledSince) >= 80*time.Millisecond {
						settled = true
						break
					}
				} else {
					settledSince = time.Time{}
				}
				if time.Now().After(settleDeadline) {
					settled = st.PendingRequests == 0
					break
				}
			}
		}
		if !lastState.Ready && time.Now().After(readyDeadline) {
			break
		}
		select {
		case <-ctx.Done():
			return shotCaptureOutput{}, ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}

	shotRes, err := session.call(ctx, "Page.captureScreenshot", map[string]any{
		"format": "png",
	})
	if err != nil {
		return shotCaptureOutput{}, err
	}
	var shotPayload struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(shotRes, &shotPayload); err != nil || shotPayload.Data == "" {
		return shotCaptureOutput{}, errors.ErrInternal.New("Chromium returned an empty screenshot")
	}
	pngBytes, err := base64.StdEncoding.DecodeString(shotPayload.Data)
	if err != nil {
		return shotCaptureOutput{}, errors.ErrInternal.Wrap(err, "Failed to decode screenshot PNG")
	}

	mergedErrors := make([]string, 0, len(lastState.Errors)+len(session.collectedErrors()))
	for _, e := range lastState.Errors {
		if trimmed := strings.TrimSpace(e); trimmed != "" && !slices.Contains(mergedErrors, trimmed) {
			mergedErrors = append(mergedErrors, trimmed)
		}
	}
	for _, e := range session.collectedErrors() {
		if trimmed := strings.TrimSpace(e); trimmed != "" && !slices.Contains(mergedErrors, trimmed) {
			mergedErrors = append(mergedErrors, trimmed)
		}
	}
	return shotCaptureOutput{
		PNG:             pngBytes,
		Settled:         settled,
		Errors:          mergedErrors,
		PendingRequests: lastState.PendingRequests,
	}, nil
}

func isBrowserUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	return stderrors.Is(err, errBrowserUnavailable) || errors.Describe(err).Code == browserUnavailableCode
}
