package desktop

import (
	"context"
	"encoding/json/v2"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/desktop/locales"
)

func TestWebWindowExternalLinks(t *testing.T) {
	for _, sample := range []struct {
		url  string
		want string
	}{
		{"https://example.com/", "https://example.com/"},
		{"HTTP://example.com/", "http://example.com/"},
		{"HtTpS://example.com/", "https://example.com/"},
		{"MAILTO:someone@example.com", "mailto:someone@example.com"},
		{"HTTP://", ""},
		{"httpx://example.com/", ""},
		{" https://example.com/", ""},
		{"javascript:alert(1)", ""},
		{"file:///etc/hosts", ""},
		{"data:text/plain,hello", ""},
		{"blob:https://example.com/id", ""},
		{"custom-app://x", ""},
		{"mygo://evil/", ""},
		{"http://mygo.localhost/not-an-app-page.js", ""},
		{"http://mygo.localhost/api/v1/me", ""},
		{"http://mygo.localhost/health", ""},
		{"%68ttps://example.com/", ""},
		{"https%3a//example.com/", ""},
		{"custom-app://x/mailto:someone@example.com", ""},
		{"//example.com/", ""},
	} {
		t.Run(sample.url, func(t *testing.T) {
			for _, popup := range []bool{false, true} {
				var opened []string
				allowed := handleWebNavigation(sample.url, popup, zerolog.Nop(), func(target string) error {
					opened = append(opened, target)
					return nil
				})
				var want []string
				if sample.want != "" {
					want = []string{sample.want}
				}
				if allowed || !slices.Equal(opened, want) {
					t.Errorf("popup=%v: in-window=%v, external=%q; want in-window=false, external=%q", popup, allowed, opened, want)
				}
			}
		})
	}
}

func TestWebWindowKeepsAppNavigation(t *testing.T) {
	for _, target := range []string{
		webPreviewOrigin + "/workspace?nodeID=example",
		webPreviewOrigin + "/assistant/session.1",
		webPreviewOrigin + "/bots",
		webPreviewOrigin + "/attention",
		webPreviewOrigin + "/admin/network",
		webPreviewOrigin + "/files/example.txt",
	} {
		if !handleWebNavigation(target, false, zerolog.Nop(), nil) {
			t.Errorf("in-window navigation refused for %s", target)
		}
	}
}

func TestWebActionsMenus(t *testing.T) {
	window := &mygo.Window{}
	logsOpened := false
	logError := fmt.Errorf("Finder could not open the folder")
	for _, locale := range []string{"en", "zh-Hans"} {
		messages := locales.In(locale)
		items := webActionsMenu(window, locale, func() { logsOpened = true }, webHistoryItems(func() *mygo.Window { return window }))
		if len(items) != 2 || items[0].Label != messages.WebWindowGo() || items[1].Label != messages.WebWindowHelp() {
			t.Fatalf("%s menu labels = %+v", locale, items)
		}
		goItems, helpItems := items[0].Submenu, items[1].Submenu
		if len(goItems) != 2 || goItems[0].Label != messages.WebWindowBack() || goItems[1].Label != messages.WebWindowForward() || goItems[0].Click == nil || goItems[1].Click == nil || goItems[0].Accelerator != "CmdOrCtrl+[" || goItems[1].Accelerator != "CmdOrCtrl+]" {
			t.Fatalf("%s navigation actions = %+v", locale, goItems)
		}
		if len(helpItems) != 2 || helpItems[0].Label != messages.WebWindowOpenLogs() || helpItems[0].Click == nil || helpItems[1].Label != messages.WebWindowAPIDocumentation() || helpItems[1].Click == nil {
			t.Fatalf("%s help actions = %+v", locale, helpItems)
		}
		helpItems[0].Click(helpItems[0], window)
	}
	if !logsOpened {
		t.Fatal("Help → Open log folder did not call the fixed host action")
	}
	bridge := &WebBridge{openLogs: func(context.Context) error { return logError }}
	if err := bridge.openLogs(context.Background()); !errors.Is(err, logError) {
		t.Fatalf("bridge discarded the log-folder error: %v", err)
	}
}

func TestWebWindowMenuHasNoLegacyAction(t *testing.T) {
	menu := webWindowMenu()
	if menu.Role != mygo.RoleWindowMenu || len(menu.Submenu) != 4 {
		t.Fatalf("Window menu = %+v", menu)
	}
	if menu.Submenu[0].Role != mygo.RoleMinimize || menu.Submenu[1].Role != mygo.RoleZoom || menu.Submenu[2].Type != mygo.MenuItemSeparator || menu.Submenu[3].Role != mygo.RoleFront {
		t.Fatalf("Window menu items = %+v", menu.Submenu)
	}
	for _, item := range menu.Submenu {
		lower := strings.ToLower(item.Label)
		if strings.Contains(lower, "legacy") || strings.Contains(item.Label, "旧版") {
			t.Errorf("Window menu retains legacy item %q", item.Label)
		}
	}
}

func TestWebWindowAppPopups(t *testing.T) {
	for _, sample := range []struct {
		target string
		allow  bool
	}{
		{webPreviewOrigin + "/files/example.txt", true},
		{webPreviewOrigin + "/docs", false},
		{webPreviewOrigin + "/docs/", false},
		{webPreviewOrigin + "/workspace", false},
		{webPreviewOrigin + "/docs/openapi.json", false},
		{webPreviewOrigin + "/files/", false},
		{webPreviewOrigin + "/files/%2fexample.txt", false},
		{webPreviewOrigin + "/files/../example.txt", false},
		{webPreviewOrigin + "/files/%2e%2e/example.txt", false},
		{webPreviewOrigin + "/files/dir%2fexample.txt", false},
		{webPreviewOrigin + "/files/a/../example.txt", false},
		{webPreviewOrigin + "/docs/../docs", false},
		{"mygo://other/files/example.txt", false},
		{"mygo://localhost:1234/files/example.txt", false},
		{"mygo://user@localhost/files/example.txt", false},
		{"mygo://other/docs", false},
		{"mygo://localhost:1234/docs", false},
		{"mygo://user@localhost/docs", false},
	} {
		t.Run(sample.target, func(t *testing.T) {
			allow := handleWebNavigation(sample.target, true, zerolog.Nop(), func(target string) error {
				t.Errorf("app popup reached the external opener: %q", target)
				return nil
			})
			if allow != sample.allow {
				t.Errorf("popup admitted = %v, want %v", allow, sample.allow)
			}
		})
	}
}

func TestWebWindowOpenHandler(t *testing.T) {
	for _, raw := range []string{webPreviewOrigin + "/docs", webPreviewOrigin + "/docs/"} {
		t.Run(raw, func(t *testing.T) {
			docsOpened := 0
			externalOpened := ""
			loaded := ""
			opts := handleWebWindowOpen(raw, zerolog.Nop(), func(target string) error {
				externalOpened = target
				return nil
			}, func() {
				docsOpened++
			}, func(target string) {
				loaded = target
			})
			if opts != nil || docsOpened != 1 || externalOpened != "" || loaded != "" {
				t.Fatalf("docs popup = (opts=%v docsOpened=%d external=%q loaded=%q), want nil window and docsOpened=1", opts, docsOpened, externalOpened, loaded)
			}
		})
	}
	t.Run("file popup loads in current page", func(t *testing.T) {
		target := webPreviewOrigin + "/files/example.txt"
		loaded := ""
		opts := handleWebWindowOpen(target, zerolog.Nop(), nil, func() {
			t.Error("file popup triggered docs opener")
		}, func(url string) {
			loaded = url
		})
		if opts != nil || loaded != target {
			t.Fatalf("file popup = (opts=%v loaded=%q), want nil and %q", opts, loaded, target)
		}
	})
	t.Run("external popup opens externally", func(t *testing.T) {
		target := "https://example.com/guide"
		externalOpened := ""
		opts := handleWebWindowOpen(target, zerolog.Nop(), func(url string) error {
			externalOpened = url
			return nil
		}, func() {
			t.Error("external popup triggered docs opener")
		}, func(url string) {
			t.Errorf("external popup loaded in page: %q", url)
		})
		if opts != nil || externalOpened != target {
			t.Fatalf("external popup = (opts=%v external=%q), want nil and %q", opts, externalOpened, target)
		}
	})
}

func TestWebWindowTitleFollowsPage(t *testing.T) {
	if got := webWindowTitle("morning — Workspace"); got != "morning — Workspace" {
		t.Fatalf("page title = %q", got)
	}
	if got := webWindowTitle(""); got != "morning" {
		t.Fatalf("empty page title = %q", got)
	}
}

func TestWebDocsTitleAndURLDetection(t *testing.T) {
	if got := webDocsTitle("en"); got != "morning API documentation" || strings.Contains(got, "API 文档") {
		t.Fatalf("en docs title = %q", got)
	}
	if got := webDocsTitle("zh-Hans"); got != "morning API 文档" || strings.Contains(got, "API documentation") {
		t.Fatalf("zh-Hans docs title = %q", got)
	}
	for _, sample := range []struct {
		raw  string
		want bool
	}{
		{webPreviewOrigin + "/docs", true},
		{webPreviewOrigin + "/docs/", true},
		{webPreviewOrigin + "/docs/openapi.json", false},
		{webPreviewOrigin + "/workspace", false},
		{"https://example.com/docs", false},
	} {
		if got := isWebDocsURL(sample.raw); got != sample.want {
			t.Errorf("isWebDocsURL(%q) = %v, want %v", sample.raw, got, sample.want)
		}
	}
}

func TestWebHistoryDispatchFallsBackWhenUnhandled(t *testing.T) {
	for _, back := range []bool{true, false} {
		wantEvent := "morning:history-forward"
		if back {
			wantEvent = "morning:history-back"
		}
		var sawScript string
		var fallbackCalled int
		triggerWebHistory(
			func(script string) (bool, error) {
				sawScript = script
				return true, nil
			},
			func() bool { return true },
			func() { fallbackCalled++ },
			back,
		)
		if !strings.Contains(sawScript, wantEvent) || !strings.Contains(sawScript, "cancelable: true") || fallbackCalled != 0 {
			t.Fatalf("handled back=%v: script=%q fallbackCalled=%d", back, sawScript, fallbackCalled)
		}
		triggerWebHistory(
			func(string) (bool, error) { return false, nil },
			func() bool { return true },
			func() { fallbackCalled++ },
			back,
		)
		if fallbackCalled != 1 {
			t.Fatalf("unhandled back=%v did not fall back to WebView history (calls=%d)", back, fallbackCalled)
		}
		triggerWebHistory(
			func(string) (bool, error) { return false, nil },
			func() bool { return false },
			func() { fallbackCalled++ },
			back,
		)
		if fallbackCalled != 1 {
			t.Fatalf("unhandled back=%v called fallback when canGo=false (calls=%d)", back, fallbackCalled)
		}
	}
}

func TestWebWindowErrorPagesFollowLocaleAndEscapeReason(t *testing.T) {
	for _, sample := range []struct{ locale, language, expected string }{
		{"en", `lang="en"`, "Open log folder"},
		{"zh-Hans", `lang="zh-Hans"`, "打开日志文件夹"},
	} {
		t.Run(sample.locale, func(t *testing.T) {
			offline := localizedWebOfflinePage(sample.locale)
			labels, _ := webStrings(sample.locale)
			if !strings.Contains(offline, sample.language) || !strings.Contains(offline, sample.expected) || !strings.Contains(offline, labels["offlineTitle"]) || !strings.Contains(offline, labels["offlineBody"]) || !strings.Contains(offline, `window.mygo.call('WebBridge.Reload')`) || strings.Contains(offline, "location.reload()") || !webFallbackControlsAreStyled(offline) {
				t.Fatalf("offline page missed locale or controls: %s", offline)
			}
			diagnostic := webDiagnosticPage(sample.locale, `<script>alert("x")</script>`)
			if !strings.Contains(diagnostic, sample.expected) || strings.Contains(diagnostic, `<script>alert`) || !strings.Contains(diagnostic, "&lt;script&gt;") || !webFallbackControlsAreStyled(diagnostic) {
				t.Fatalf("diagnostic page did not localize and escape its reason: %s", diagnostic)
			}
			if !strings.Contains(diagnostic, `window.mygo.call('WebBridge.Reload')`) || strings.Contains(diagnostic, "location.reload()") {
				t.Fatal("diagnostic Reload must navigate through the trusted bridge, not reload the HTML document")
			}
			for _, deadKey := range []string{"file", "close", "view", "downloaded", "downloadFailed"} {
				if _, exists := labels[deadKey]; exists {
					t.Errorf("webStrings(%q) retains retired key %q", sample.locale, deadKey)
				}
			}
		})
	}
	escapedOffline := renderWebOfflinePage(`en"><script>`, `<script>alert("t")</script>`, `<img src=x onerror=1>`, `<b>Reload</b>`, `<script>logs</script>`)
	if strings.Contains(escapedOffline, `<script>alert`) || strings.Contains(escapedOffline, `<img src=x`) || strings.Contains(escapedOffline, `<script>logs`) || !strings.Contains(escapedOffline, `&lt;script&gt;alert`) {
		t.Fatalf("offline page did not HTML-escape dynamic text: %s", escapedOffline)
	}
}

func TestWebWindowReloadTargetIsFixedAndTrusted(t *testing.T) {
	if !handleWebNavigation(webFallbackBaseURL, false, zerolog.Nop(), nil) {
		t.Fatal("fallback HTML base URL must be an allowed app root")
	}
	for _, sample := range []struct {
		origin string
		allow  bool
	}{
		{webPreviewOrigin, true},
		{"http://mygo.localhost", true},
		{"mygo://evil", false},
		{"mygo://localhost:1234", false},
		{"mygo://user@localhost", false},
		{"https://example.com", false},
	} {
		target, ok := webReloadTarget(sample.origin + "/offline?ignored=1")
		if ok != sample.allow {
			t.Errorf("reload origin %q allowed=%v, want %v", sample.origin, ok, sample.allow)
		}
		if ok && target != webPreviewOrigin+"/" {
			t.Errorf("reload target = %q, want fixed app root", target)
		}
	}
}

func webFallbackControlsAreStyled(page string) bool {
	return strings.Count(page, `class="action primary"`) == 1 && strings.Count(page, `class="action secondary"`) == 1 &&
		!strings.Contains(page, `<a href="">`) && strings.Contains(page, `font:16px system-ui`) &&
		strings.Contains(page, `--primary:#1c1c21`) && strings.Contains(page, `@media(prefers-color-scheme:dark)`) &&
		strings.Contains(page, `--primary:#ededf1`)
}

func TestWebWindowDownloadNoticeIsAnEvent(t *testing.T) {
	notice := webDownloadNotice{Type: "mygo:download", Message: "Downloaded report.pdf", Action: "Show in Finder", Path: "/tmp/Downloads/report.pdf"}
	encoded, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	var decoded webDownloadNotice
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != notice {
		t.Fatalf("download event = %+v, want %+v", decoded, notice)
	}
}

func TestWebWindowMenus(t *testing.T) {
	for _, sample := range []struct {
		development bool
		locale      string
		viewLabel   string
		devtools    bool
	}{
		{false, "en", "View", false}, {true, "en", "View", true}, {false, "zh-Hans", "显示", false},
	} {
		menu := webViewMenu(sample.development, nil, sample.locale)
		if len(menu) != 5 && !sample.development || len(menu) != 6 && sample.development {
			t.Fatalf("development=%v menu has %d entries", sample.development, len(menu))
		}
		if menu[0].Role != "" || menu[0].Label != locales.In(sample.locale).WebWindowReload() || menu[0].Accelerator != "CmdOrCtrl+R" || menu[0].Click == nil {
			t.Fatalf("reload menu item = %+v, want guarded CmdOrCtrl+R action", menu[0])
		}
		roles := make([]mygo.MenuRole, 0, len(menu)-1)
		for _, item := range menu[1:] {
			roles = append(roles, item.Role)
		}
		want := []mygo.MenuRole{mygo.RoleResetZoom, mygo.RoleZoomIn, mygo.RoleZoomOut, mygo.RoleToggleFullScreen}
		if sample.development {
			want = append(want, mygo.RoleToggleDevTools)
		}
		if !slices.Equal(roles, want) || locales.In(sample.locale).WebWindowView() != sample.viewLabel || locales.In(sample.locale).WebWindowFile() == "" || locales.In(sample.locale).WebWindowClose() == "" {
			t.Fatalf("unexpected menu for %+v", sample)
		}
	}
	if !strings.Contains(webReloadEventScript, `new Event("morning:reload", { cancelable: true })`) || !strings.Contains(webReloadEventScript, `WebBridge.Reload`) {
		t.Fatalf("reload script must dispatch cancelable morning:reload and preserve fallback reload: %s", webReloadEventScript)
	}
}

func TestWebWindowKeepsLoadedPageOnPostLaunchOutage(t *testing.T) {
	if !shouldLoadWebOfflinePage(true, false) {
		t.Fatal("launch-time outage before the Web app loads must still show the offline fallback page")
	}
	if shouldLoadWebOfflinePage(true, true) {
		t.Fatal("post-launch outage must not replace a loaded Web app page with the offline fallback page")
	}
	if shouldLoadWebOfflinePage(false, false) {
		t.Fatal("missing Web window must not attempt to load an offline fallback page")
	}
}

func TestWebEditMenu(t *testing.T) {
	redoAccel := "Shift+CmdOrCtrl+Z"
	if runtime.GOOS == "windows" {
		redoAccel = "Ctrl+Y"
	}
	for _, sample := range []struct {
		locale                                                      string
		edit, undo, redo, cut, copy, paste, pasteMatch, del, selAll string
		speech, startSpeaking, stopSpeaking                         string
	}{
		{
			locale: "en",
			edit:   "Edit", undo: "Undo", redo: "Redo", cut: "Cut", copy: "Copy", paste: "Paste",
			pasteMatch: "Paste and Match Style", del: "Delete", selAll: "Select All",
			speech: "Speech", startSpeaking: "Start Speaking", stopSpeaking: "Stop Speaking",
		},
		{
			locale: "zh-Hans",
			edit:   "编辑", undo: "撤销", redo: "重做", cut: "剪切", copy: "复制", paste: "粘贴",
			pasteMatch: "粘贴并匹配样式", del: "删除", selAll: "全选",
			speech: "语音", startSpeaking: "开始讲话", stopSpeaking: "停止讲话",
		},
	} {
		t.Run(sample.locale, func(t *testing.T) {
			built := mygo.NewMenu([]*mygo.MenuItem{webEditMenu(sample.locale)})
			edit := built.Items()[0]
			if edit.Role != mygo.RoleEditMenu || edit.Label != sample.edit {
				t.Fatalf("edit menu = role %q label %q, want %q / %q", edit.Role, edit.Label, mygo.RoleEditMenu, sample.edit)
			}
			type wantItem struct {
				role  mygo.MenuRole
				label string
				accel string
				sep   bool
			}
			want := []wantItem{
				{role: mygo.RoleUndo, label: sample.undo, accel: "CmdOrCtrl+Z"},
				{role: mygo.RoleRedo, label: sample.redo, accel: redoAccel},
				{sep: true},
				{role: mygo.RoleCut, label: sample.cut, accel: "CmdOrCtrl+X"},
				{role: mygo.RoleCopy, label: sample.copy, accel: "CmdOrCtrl+C"},
				{role: mygo.RolePaste, label: sample.paste, accel: "CmdOrCtrl+V"},
			}
			if runtime.GOOS == "darwin" {
				want = append(want,
					wantItem{role: mygo.RolePasteAndMatchStyle, label: sample.pasteMatch, accel: "Shift+Alt+CmdOrCtrl+V"},
					wantItem{role: mygo.RoleDelete, label: sample.del},
					wantItem{role: mygo.RoleSelectAll, label: sample.selAll, accel: "CmdOrCtrl+A"},
					wantItem{sep: true},
					wantItem{label: sample.speech},
				)
			} else {
				want = append(want,
					wantItem{role: mygo.RoleDelete, label: sample.del},
					wantItem{sep: true},
					wantItem{role: mygo.RoleSelectAll, label: sample.selAll, accel: "CmdOrCtrl+A"},
				)
			}
			if len(edit.Submenu) != len(want) {
				t.Fatalf("submenu count = %d, want %d", len(edit.Submenu), len(want))
			}
			for i, w := range want {
				got := edit.Submenu[i]
				if w.sep {
					if got.Type != mygo.MenuItemSeparator {
						t.Errorf("item %d type = %q, want separator", i, got.Type)
					}
					continue
				}
				if got.Role != w.role || got.Label != w.label || got.Accelerator != w.accel {
					t.Errorf("item %d = role %q label %q accel %q, want %q / %q / %q", i, got.Role, got.Label, got.Accelerator, w.role, w.label, w.accel)
				}
			}
			if runtime.GOOS == "darwin" {
				speech := edit.Submenu[len(edit.Submenu)-1].Submenu
				if len(speech) != 2 ||
					speech[0].Role != mygo.RoleStartSpeaking || speech[0].Label != sample.startSpeaking ||
					speech[1].Role != mygo.RoleStopSpeaking || speech[1].Label != sample.stopSpeaking {
					t.Fatalf("speech submenu = %+v", speech)
				}
			}
		})
	}
}

func TestWebWindowStartupWatchdogRequiresReady(t *testing.T) {
	if webStartupTimeout != 8*time.Second {
		t.Fatalf("startup watchdog timeout = %s, want 8s", webStartupTimeout)
	}
	expired := make(chan struct{}, 1)
	watchdog := newWebLoadWatchdog(20*time.Millisecond, func() { expired <- struct{}{} })
	watchdog.Start()
	watchdog.Ready()
	select {
	case <-expired:
		t.Fatal("ready page triggered diagnostic")
	case <-time.After(40 * time.Millisecond):
	}
	watchdog.Start()
	select {
	case <-expired:
	case <-time.After(time.Second):
		t.Fatal("page without ready signal did not trigger diagnostic")
	}
}

func TestWebPreviewNetworkRulesBlockExternalDocumentsOnly(t *testing.T) {
	t.Parallel()
	var rules []struct {
		Trigger struct {
			URLFilter    string   `json:"url-filter"`
			ResourceType []string `json:"resource-type"`
			IfFrameURL   []string `json:"if-frame-url"`
		} `json:"trigger"`
		Action struct {
			Type string `json:"type"`
		} `json:"action"`
	}
	if err := json.Unmarshal([]byte(webPreviewNetworkRules), &rules); err != nil {
		t.Fatalf("parse webPreviewNetworkRules: %v", err)
	}
	if len(rules) != 1 {
		t.Fatalf("rule count = %d, want 1 (external document navigation block only)", len(rules))
	}
	rule := rules[0]
	if rule.Action.Type != "block" {
		t.Fatalf("rule[0] action = %q, want block", rule.Action.Type)
	}
	if rule.Trigger.URLFilter != "^https?://" || !slices.Equal(rule.Trigger.ResourceType, []string{"document"}) || len(rule.Trigger.IfFrameURL) != 0 {
		t.Fatalf("rule[0] document block mismatch: %+v", rule.Trigger)
	}
}

func TestBuildScriptBundleATSAllowsWebContentHTTP(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	start := strings.Index(script, "make_bundle() {")
	if start < 0 {
		t.Fatal("scripts/build.sh is missing make_bundle()")
	}
	body := script[start:]
	if end := strings.Index(body, "\n}\n"); end >= 0 {
		body = body[:end]
	}
	const prefix = `plutil -insert NSAppTransportSecurity -xml '`
	idx := strings.Index(body, prefix)
	if idx < 0 {
		t.Fatal("make_bundle must insert NSAppTransportSecurity")
	}
	rest := body[idx+len(prefix):]
	xmlText, _, ok := strings.Cut(rest, `'`)
	if !ok {
		t.Fatal("unterminated NSAppTransportSecurity XML argument in make_bundle")
	}
	decoder := xml.NewDecoder(strings.NewReader(xmlText))
	values := make(map[string]string)
	var currentKey string
	for {
		token, err := decoder.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("parse NSAppTransportSecurity XML %q: %v", xmlText, err)
		}
		startElem, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		switch startElem.Name.Local {
		case "key":
			var key string
			if err := decoder.DecodeElement(&key, &startElem); err != nil {
				t.Fatalf("decode ATS key: %v", err)
			}
			currentKey = key
		case "true", "false":
			if currentKey != "" {
				values[currentKey] = startElem.Name.Local
				currentKey = ""
			}
		}
	}
	if values["NSAllowsLocalNetworking"] != "true" {
		t.Errorf("NSAllowsLocalNetworking = %q, want true", values["NSAllowsLocalNetworking"])
	}
	if values["NSAllowsArbitraryLoadsInWebContent"] != "true" {
		t.Errorf("NSAllowsArbitraryLoadsInWebContent = %q, want true", values["NSAllowsArbitraryLoadsInWebContent"])
	}
}

func TestShouldCompileContentRulesAndShowInFolderLabel(t *testing.T) {
	t.Parallel()
	if !shouldCompileContentRules("darwin") || !shouldCompileContentRules("windows") || shouldCompileContentRules("linux") {
		t.Fatalf("shouldCompileContentRules mismatch: darwin=%v windows=%v linux=%v",
			shouldCompileContentRules("darwin"), shouldCompileContentRules("windows"), shouldCompileContentRules("linux"))
	}
	if got := showInFolderLabel(locales.In("en"), "darwin"); got != "Show in Finder" {
		t.Errorf("en darwin label = %q, want Show in Finder", got)
	}
	if got := showInFolderLabel(locales.In("en"), "windows"); got != "Show in Explorer" {
		t.Errorf("en windows label = %q, want Show in Explorer", got)
	}
	if got := showInFolderLabel(locales.In("zh-Hans"), "darwin"); got != "在 Finder 中显示" {
		t.Errorf("zh-Hans darwin label = %q", got)
	}
	if got := showInFolderLabel(locales.In("zh-Hans"), "windows"); got != "在资源管理器中显示" {
		t.Errorf("zh-Hans windows label = %q", got)
	}
}
