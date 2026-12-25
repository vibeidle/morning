package desktop

import (
	"html/template"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/desktop/locales"
)

const webPreviewNetworkRules = `[
  {"trigger":{"url-filter":"^https?://","resource-type":["document"]},"action":{"type":"block"}}
]`

func shouldCompileContentRules(goos string) bool {
	return goos == "darwin" || goos == "windows"
}

func newWebPreviewWindow(options mygo.WindowOptions, logger zerolog.Logger, openExternal func(string) error, openDocs func()) (*mygo.Window, error) {
	options.Page.PreloadScript = webBridgePreload
	options.Page.PreloadAllFrames = false
	options.Page.SwipeNavigation = true
	if shouldCompileContentRules(runtime.GOOS) {
		rules, err := mygo.CompileContentRules("morning-web-network", webPreviewNetworkRules)
		if err != nil {
			return nil, err
		}
		options.Page.ContentRules = []*mygo.ContentRules{rules}
	}
	window := mygo.NewWindow(options)
	window.Page().OnWillNavigate(func(event *mygo.NavigateEvent) {
		if !handleWebNavigation(event.URL, false, logger, openExternal) {
			event.PreventDefault()
		}
	})
	window.Page().SetWindowOpenHandler(func(request mygo.WindowOpenRequest) *mygo.WindowOptions {
		return handleWebWindowOpen(request.URL, logger, openExternal, openDocs, func(target string) {
			_ = window.Page().LoadURL(target)
		})
	})
	return window, nil
}

func handleWebWindowOpen(raw string, logger zerolog.Logger, openExternal func(string) error, openDocs func(), loadURL func(string)) *mygo.WindowOptions {
	if isWebDocsURL(raw) {
		if openDocs != nil {
			openDocs()
		}
		return nil
	}
	parsed, err := url.Parse(raw)
	allowed := handleWebNavigation(raw, true, logger, openExternal)
	if err != nil || !allowed {
		return nil
	}
	if webPreviewFile(parsed) && loadURL != nil {
		loadURL(raw)
	}
	return nil
}

func handleWebNavigation(raw string, popup bool, logger zerolog.Logger, openExternal func(string) error) bool {
	parsed, err := url.Parse(raw)
	if err == nil && webPreviewNavigation(parsed, popup) {
		return true
	}
	if err == nil && webPreviewHost(parsed) {
		logger.Debug().Str("scheme", parsed.Scheme).Msg("Refused Web window navigation")
		return false
	}
	if target := externalWebURL(raw); target != "" {
		if openExternal != nil {
			_ = openExternal(target)
		}
		return false
	}
	scheme := "invalid"
	if err == nil {
		scheme = parsed.Scheme
	}
	logger.Debug().Str("scheme", scheme).Msg("Refused Web window navigation")
	return false
}

func webPreviewNavigation(parsed *url.URL, popup bool) bool {
	if !popup {
		return webPreviewPage(parsed) || webPreviewFile(parsed)
	}
	return webPreviewFile(parsed)
}

func webReloadTarget(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || !webPreviewHost(parsed) {
		return "", false
	}
	return webPreviewOrigin + "/", true
}

func webPreviewFile(parsed *url.URL) bool {
	return webPreviewHost(parsed) && webCleanPath(parsed) && strings.HasPrefix(parsed.Path, "/files/") && len(parsed.Path) > len("/files/")
}

func externalWebURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(raw) != raw {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Opaque != "" || parsed.Host == "" {
			return ""
		}
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		return parsed.String()
	case "mailto":
		if parsed.Opaque == "" && parsed.Path == "" {
			return ""
		}
		parsed.Scheme = "mailto"
		return parsed.String()
	default:
		return ""
	}
}

func parsedWebOrigin(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func webWindowTitle(pageTitle string) string {
	if pageTitle == "" {
		return "morning"
	}
	return pageTitle
}

func isWebDocsURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && webPreviewHost(parsed) && webCleanPath(parsed) && (parsed.Path == "/docs" || parsed.Path == "/docs/")
}

func webDocsTitle(locale string) string {
	return "morning " + locales.In(locale).WebWindowAPIDocumentation()
}

const webStartupTimeout = 8 * time.Second

type webLoadWatchdog struct {
	mu         sync.Mutex
	timer      *time.Timer
	generation uint64
	timeout    time.Duration
	onTimeout  func()
}

func newWebLoadWatchdog(timeout time.Duration, onTimeout func()) *webLoadWatchdog {
	return &webLoadWatchdog{timeout: timeout, onTimeout: onTimeout}
}

func (watchdog *webLoadWatchdog) Start() {
	watchdog.mu.Lock()
	defer watchdog.mu.Unlock()
	watchdog.generation++
	generation := watchdog.generation
	if watchdog.timer != nil {
		watchdog.timer.Stop()
	}
	watchdog.timer = time.AfterFunc(watchdog.timeout, func() {
		watchdog.mu.Lock()
		if watchdog.generation != generation {
			watchdog.mu.Unlock()
			return
		}
		watchdog.timer = nil
		watchdog.generation++
		watchdog.mu.Unlock()
		watchdog.onTimeout()
	})
}

func (watchdog *webLoadWatchdog) Ready() {
	watchdog.mu.Lock()
	watchdog.generation++
	if watchdog.timer != nil {
		watchdog.timer.Stop()
		watchdog.timer = nil
	}
	watchdog.mu.Unlock()
}

func showInFolderLabel(messages locales.Messages, goos string) string {
	if goos == "windows" {
		return messages.WebWindowShowInExplorer()
	}
	return messages.WebWindowShowInFolder()
}

func webStrings(locale string) (map[string]string, string) {
	messages := locales.In(locale)
	language := "en"
	if strings.HasPrefix(strings.ToLower(locale), "zh") {
		language = "zh-Hans"
	}
	return map[string]string{
		"reload": messages.WebWindowReload(), "actual": messages.WebWindowActualSize(), "zoomIn": messages.WebWindowZoomIn(), "zoomOut": messages.WebWindowZoomOut(), "fullscreen": messages.WebWindowFullScreen(), "devtools": messages.WebWindowDeveloperTools(),
		"offlineTitle": messages.WebWindowOfflineTitle(), "offlineBody": messages.WebWindowOfflineBody(), "reloadPage": messages.WebWindowReloadPage(), "openLogs": messages.WebWindowOpenLogs(), "diagnosticTitle": messages.WebWindowDiagnosticTitle(), "diagnosticBody": messages.WebWindowDiagnosticBody(), "notReady": messages.WebWindowNotReady(), "showInFolder": showInFolderLabel(messages, runtime.GOOS),
	}, language
}

func webHistoryEventScript(back bool) string {
	eventName := "morning:history-forward"
	if back {
		eventName = "morning:history-back"
	}
	return `return !window.dispatchEvent(new Event("` + eventName + `", { cancelable: true }))`
}

func triggerWebHistory(dispatch func(string) (bool, error), canGo func() bool, goStep func(), back bool) {
	if handled, err := dispatch(webHistoryEventScript(back)); err == nil && handled {
		return
	}
	if canGo() {
		goStep()
	}
}

func webHistoryItems(window func() *mygo.Window) [2]*mygo.MenuItem {
	traverse := func(back bool) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) {
			target := window()
			if target == nil {
				return
			}
			page := target.Page()
			triggerWebHistory(
				func(script string) (bool, error) {
					value, err := page.Eval(script)
					return value == true, err
				},
				func() bool {
					if back {
						return page.CanGoBack()
					}
					return page.CanGoForward()
				},
				func() {
					if back {
						page.GoBack()
					} else {
						page.GoForward()
					}
				},
				back,
			)
		}
	}
	return [2]*mygo.MenuItem{
		{Accelerator: "CmdOrCtrl+[", Disabled: true, Click: traverse(true)},
		{Accelerator: "CmdOrCtrl+]", Disabled: true, Click: traverse(false)},
	}
}

func webActionsMenu(window *mygo.Window, locale string, openLogFolder func(), historyItems [2]*mygo.MenuItem) []*mygo.MenuItem {
	messages := locales.In(locale)
	historyItems[0].SetLabel(messages.WebWindowBack())
	historyItems[1].SetLabel(messages.WebWindowForward())
	return []*mygo.MenuItem{
		{Label: messages.WebWindowGo(), Submenu: historyItems[:]},
		{Label: messages.WebWindowHelp(), Submenu: []*mygo.MenuItem{
			{Label: messages.WebWindowOpenLogs(), Click: func(*mygo.MenuItem, *mygo.Window) { openLogFolder() }},
			{Label: messages.WebWindowAPIDocumentation(), Click: func(*mygo.MenuItem, *mygo.Window) { _ = window.Page().LoadURL(webPreviewOrigin + "/docs") }},
		}},
	}
}

func webWindowMenu() *mygo.MenuItem {
	return &mygo.MenuItem{Role: mygo.RoleWindowMenu, Submenu: []*mygo.MenuItem{{Role: mygo.RoleMinimize}, {Role: mygo.RoleZoom}, mygo.Separator(), {Role: mygo.RoleFront}}}
}

const webReloadEventScript = `(() => {
	if (document.documentElement?.hasAttribute("data-morning-fallback")) {
		if (window.mygo?.call) void window.mygo.call("WebBridge.Reload");
		return;
	}
	if (window.dispatchEvent(new Event("morning:reload", { cancelable: true }))) {
		location.reload();
	}
})()`

func reloadWebPage(page *mygo.Page) {
	if page == nil {
		return
	}
	if _, err := page.Eval(webReloadEventScript); err != nil {
		page.Reload()
	}
}

func webEditMenu(locale string) *mygo.MenuItem {
	messages := locales.In(locale)
	items := []*mygo.MenuItem{
		{Role: mygo.RoleUndo, Label: messages.WebWindowUndo()},
		{Role: mygo.RoleRedo, Label: messages.WebWindowRedo()},
		mygo.Separator(),
		{Role: mygo.RoleCut, Label: messages.WebWindowCut()},
		{Role: mygo.RoleCopy, Label: messages.WebWindowCopy()},
		{Role: mygo.RolePaste, Label: messages.WebWindowPaste()},
	}
	if runtime.GOOS == "darwin" {
		items = append(items,
			&mygo.MenuItem{Role: mygo.RolePasteAndMatchStyle, Label: messages.WebWindowPasteAndMatchStyle()},
			&mygo.MenuItem{Role: mygo.RoleDelete, Label: messages.WebWindowDelete()},
			&mygo.MenuItem{Role: mygo.RoleSelectAll, Label: messages.WebWindowSelectAll()},
			mygo.Separator(),
			&mygo.MenuItem{Label: messages.WebWindowSpeech(), Submenu: []*mygo.MenuItem{
				{Role: mygo.RoleStartSpeaking, Label: messages.WebWindowStartSpeaking()},
				{Role: mygo.RoleStopSpeaking, Label: messages.WebWindowStopSpeaking()},
			}},
		)
	} else {
		items = append(items,
			&mygo.MenuItem{Role: mygo.RoleDelete, Label: messages.WebWindowDelete()},
			mygo.Separator(),
			&mygo.MenuItem{Role: mygo.RoleSelectAll, Label: messages.WebWindowSelectAll()},
		)
	}
	return &mygo.MenuItem{Role: mygo.RoleEditMenu, Label: messages.WebWindowEdit(), Submenu: items}
}

func webViewMenu(development bool, page *mygo.Page, locale string) []*mygo.MenuItem {
	labels, _ := webStrings(locale)
	items := []*mygo.MenuItem{
		{Label: labels["reload"], Accelerator: "CmdOrCtrl+R", Click: func(*mygo.MenuItem, *mygo.Window) { reloadWebPage(page) }},
		{Role: mygo.RoleResetZoom, Label: labels["actual"]},
		{Role: mygo.RoleZoomIn, Label: labels["zoomIn"]},
		{Role: mygo.RoleZoomOut, Label: labels["zoomOut"]},
		{Role: mygo.RoleToggleFullScreen, Label: labels["fullscreen"]},
	}
	if development {
		items = append(items, &mygo.MenuItem{Role: mygo.RoleToggleDevTools, Label: labels["devtools"]})
	}
	return items
}

const webFallbackStyles = `:root{color-scheme:light dark;--background:#fff;--foreground:#1c1c21;--muted:#f1f1f4;--primary:#1c1c21;--primary-foreground:#fff;--border:#e5e5ea}@media(prefers-color-scheme:dark){:root{--background:#19191b;--foreground:#ededf1;--muted:#27272b;--primary:#ededf1;--primary-foreground:#18181b;--border:#2e2e34}}body{font:16px system-ui,sans-serif;background:var(--background);color:var(--foreground);margin:0;min-height:100vh;display:grid;place-items:center}.card{max-width:32rem;padding:2rem;border:1px solid var(--border);border-radius:1rem;background:color-mix(in srgb,var(--background) 94%,var(--foreground) 6%)}.actions{display:flex;flex-wrap:wrap;gap:.5rem}.action{display:inline-flex;align-items:center;justify-content:center;height:32px;padding:0 16px;border:1px solid transparent;border-radius:6px;font:500 14px system-ui,sans-serif;text-decoration:none;cursor:pointer}.primary{background:var(--primary);color:var(--primary-foreground)}.secondary{background:var(--muted);color:var(--foreground);border-color:var(--border)}.action:focus-visible{outline:2px solid #707079;outline-offset:2px}@media(prefers-color-scheme:dark){.action:focus-visible{outline-color:#a1a1aa}}`

func renderWebOfflinePage(language, title, body, reloadLabel, openLogsLabel string) string {
	return `<!doctype html><html lang="` + template.HTMLEscapeString(language) + `" data-morning-fallback="offline"><meta charset="utf-8"><meta name="color-scheme" content="light dark"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + template.HTMLEscapeString(title) + `</title><style>` + webFallbackStyles + `</style><main class="card"><h1>` + template.HTMLEscapeString(title) + `</h1><p>` + template.HTMLEscapeString(body) + `</p><div class="actions"><button class="action primary" onclick="window.mygo.call('WebBridge.Reload')">` + template.HTMLEscapeString(reloadLabel) + `</button> <button class="action secondary" onclick="window.mygo.call('WebBridge.OpenLogs')">` + template.HTMLEscapeString(openLogsLabel) + `</button></div></main><script>window.mygo.call('WebBridge.Ready')</script></html>`
}

func localizedWebOfflinePage(locale string) string {
	labels, language := webStrings(locale)
	return renderWebOfflinePage(language, labels["offlineTitle"], labels["offlineBody"], labels["reloadPage"], labels["openLogs"])
}

func webDiagnosticPage(locale, reason string) string {
	labels, language := webStrings(locale)
	return `<!doctype html><html lang="` + language + `" data-morning-fallback="diagnostic"><meta charset="utf-8"><meta name="color-scheme" content="light dark"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + template.HTMLEscapeString(labels["diagnosticTitle"]) + `</title><style>` + webFallbackStyles + `</style><main class="card"><h1>` + template.HTMLEscapeString(labels["diagnosticTitle"]) + `</h1><p>` + template.HTMLEscapeString(labels["diagnosticBody"]) + `</p><pre>` + template.HTMLEscapeString(reason) + `</pre><div class="actions"><button class="action primary" onclick="window.mygo.call('WebBridge.Reload')">` + template.HTMLEscapeString(labels["reloadPage"]) + `</button> <button class="action secondary" onclick="window.mygo.call('WebBridge.OpenLogs')">` + template.HTMLEscapeString(labels["openLogs"]) + `</button></div></main><script>window.mygo.call('WebBridge.Ready')</script></html>`
}
