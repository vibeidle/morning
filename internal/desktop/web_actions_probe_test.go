package desktop

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/egoist/mygo"
	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
)

var actionsFixture = struct {
	home, bindAddress, locale string
	ready                     chan struct{}
	openedBrowser, openedLog  chan string
	tray                      chan *mygo.Menu
	browserQueries            atomic.Int32
}{
	ready: make(chan struct{}), openedBrowser: make(chan string, 8), openedLog: make(chan string, 8), tray: make(chan *mygo.Menu, 1),
}

func webActionsProbeMain(tests *testing.M, home string) int {
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(os.Stderr, "Web actions probe requires macOS")
		return 2
	}
	locale := os.Getenv("MORNING_WEB_ACTIONS_LOCALE")
	if locale != "en" && locale != "zh-Hans" {
		fmt.Fprintln(os.Stderr, "set MORNING_WEB_ACTIONS_LOCALE to en or zh-Hans")
		return 2
	}
	var config conf.Config
	settings := viper.New()
	config.SetDefaults(settings)
	if err := settings.Unmarshal(&config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	config.Home, config.AdminKey, config.Log.Dir = home, "1016-disposable", filepath.Join(home, "logs")
	config.HTTP.Addr, config.HTTPAddrExplicit, config.Log.Level = "127.0.0.1:0", true, "disabled"
	if os.Getenv("MORNING_WEB_ACTIONS_BIND_FAILURE") == "1" {
		occupied, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer occupied.Close()
		config.HTTP.Addr, config.HTTPAddrExplicit = occupied.Addr().String(), false
		actionsFixture.bindAddress = config.HTTP.Addr
	}
	actionsFixture.home, actionsFixture.locale = home, locale
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.WhenReady(func() { mygo.App.SetLocale(locale) })
	host := desktopHost{
		hidden: true,
		openExternal: func(url string) error {
			actionsFixture.openedBrowser <- url
			return nil
		},
		openPath: func(path string) error {
			actionsFixture.openedLog <- path
			return nil
		},
		newTray: func(options mygo.TrayOptions) (*mygo.Tray, error) {
			tray, err := mygo.NewTray(options)
			actionsFixture.tray <- options.Menu
			return tray, err
		},
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	result := make(chan int, 1)
	go func() {
		result <- tests.Run()
		stop()
	}()
	var service *morning.Service
	if err := runDesktop(ctx, home, func(ctx context.Context, ready func()) error {
		return daemon.RunService(ctx, home, func(ctx context.Context, controlReady func()) error {
			return morning.RunDesktop(ctx, config, func(running *morning.Service) {
				service = running
				controlReady()
				ready()
				close(actionsFixture.ready)
			})
		}, func(ctx context.Context) (string, error) {
			actionsFixture.browserQueries.Add(1)
			return service.BrowserAddress(ctx)
		})
	}, host); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	select {
	case code := <-result:
		return code
	case <-time.After(8 * time.Second):
		fmt.Fprintln(os.Stderr, "desktop exited before the Web actions probe finished")
		return 1
	}
}

func webActionsReceive[Value any](test *testing.T, label string, source <-chan Value) Value {
	test.Helper()
	select {
	case value := <-source:
		return value
	case <-time.After(8 * time.Second):
		test.Fatalf("%s did not arrive", label)
		var zero Value
		return zero
	}
}

func webActionsMenuClick(test *testing.T, window *mygo.Window, menuLabel, itemLabel, accelerator string) {
	test.Helper()
	clicked := make(chan bool, 1)
	mygo.App.WhenReady(func() {
		for _, menu := range mygo.App.Menu().Items() {
			if menu.Label != menuLabel {
				continue
			}
			for _, item := range menu.Submenu {
				if item.Label == itemLabel && item.IsEnabled() && item.Accelerator == accelerator && item.Click != nil {
					item.Click(item, window)
					clicked <- true
					return
				}
			}
		}
		clicked <- false
	})
	if !webActionsReceive(test, menuLabel+" → "+itemLabel, clicked) {
		test.Fatalf("registered menu action %s → %s (%s) is missing or disabled", menuLabel, itemLabel, accelerator)
	}
}

func TestWebActionsWindowProbe(test *testing.T) {
	if os.Getenv("MORNING_WEB_ACTIONS_PROBE") != "1" {
		test.Skip("requires a disposable macOS Web window")
	}
	webActionsReceive(test, "disposable service readiness", actionsFixture.ready)
	tray := webActionsReceive(test, "registered tray", actionsFixture.tray).Items()
	if len(tray) != 6 || tray[0].Label != locales.TrayOpen() || tray[1].Type != mygo.MenuItemCheckbox || tray[2].Type != mygo.MenuItemCheckbox ||
		tray[3].Label != locales.TrayRestartUpdate() || tray[4].Label != locales.TrayOpenLogs() || tray[5].Role != mygo.RoleQuit {
		test.Fatal("tray no longer offers Open, Agent sessions, LAN sharing, update, Open logs and Quit")
	}
	window := openWebPluginProbeMenuWindow(test)
	defer window.Destroy()
	clipboard, err := mygo.Clipboard.Read()
	if err != nil {
		test.Fatalf("save clipboard: %v", err)
	}
	test.Cleanup(func() {
		if len(clipboard.Items()) == 0 {
			mygo.Clipboard.Clear()
		} else if err := mygo.Clipboard.Write(clipboard); err != nil {
			test.Errorf("restore clipboard: %v", err)
		}
	})
	probe := webPluginProbe{test, window}
	messages := locales.In(actionsFixture.locale)
	labels := loadWebProbeLabels(test, actionsFixture.locale)
	menu := mygo.App.Menu().Items()
	if len(menu) != 7 || !slices.Equal([]mygo.MenuRole{menu[0].Role, menu[2].Role, menu[5].Role}, []mygo.MenuRole{mygo.RoleAppMenu, mygo.RoleEditMenu, mygo.RoleWindowMenu}) ||
		menu[1].Label != messages.WebWindowFile() || menu[3].Label != messages.WebWindowView() {
		test.Fatal("registered Web menu no longer includes App, File, Edit, View and Window plus Go and Help")
	}
	if legacy := menuLabelsMatching(menu, isLegacyMenuLabel); len(legacy) != 0 {
		test.Fatalf("menu still has a legacy item: %v", legacy)
	}
	test.Logf("%s: App, File, Edit, View, Window and all six tray entries retained", actionsFixture.locale)
	probe.wait("Chat is the first app page", fmt.Sprintf(`location.href === %q && document.querySelector('main')`, webPreviewOrigin+"/assistant"))
	assertWebActionsHistory(test, probe, labels, false, false)
	settings := fmt.Sprintf(`[...document.querySelectorAll('button')].find(node => node.getAttribute('aria-label') === %q || node.textContent.includes(%q))`, labels.Settings, labels.Settings)
	probe.wait("Settings trigger", settings)
	probe.eval(settings + `.click(); return true`)
	probe.wait("System settings page", fmt.Sprintf(`location.pathname === '/admin/system' && document.querySelector('main h1')?.textContent === %q`, labels.SystemTitle))
	test.Run("navigation menu actions", func(test *testing.T) {
		probe := webPluginProbe{test, window}
		webDefaultMain(test, func() bool {
			mygo.App.SetActivationPolicy(mygo.ActivationPolicyRegular)
			window.Show()
			window.Focus()
			return true
		})
		for _, keyboard := range []bool{false, true} {
			assertWebActionsHistory(test, probe, labels, true, false)
			invokeWebHistoryMenu(test, messages.WebWindowGo(), messages.WebWindowBack(), "[", keyboard)
			probe.wait("Back returned to app Chat", fmt.Sprintf(`location.href === %q`, webPreviewOrigin+"/assistant"))
			assertWebActionsHistory(test, probe, labels, false, true)
			invokeWebHistoryMenu(test, messages.WebWindowGo(), messages.WebWindowForward(), "]", keyboard)
			probe.wait("Forward returned to System settings", fmt.Sprintf(`location.href === %q && document.querySelector('main h1')?.textContent === %q`, webPreviewOrigin+"/admin/system", labels.SystemTitle))
			assertWebActionsHistory(test, probe, labels, true, false)
			test.Logf("Go Back → Chat → Go Forward → System settings (keyboard=%t)", keyboard)
		}
	})
	test.Run("forged browser address", func(test *testing.T) { checkWebActionsForgedAddress(test, probe) })
	test.Run("frame actions rejected", func(test *testing.T) { checkWebActionsFrameRejection(test, probe) })
	assertWebActionsHistory(test, probe, labels, false, false)
	if err := window.Page().LoadURL(webPreviewOrigin + "/admin/network"); err != nil {
		test.Fatal(err)
	}
	probe.wait("Gateway settings and its access scope row", `location.pathname === '/admin/network' && `+webProbeFindText("h2,h3", labels.ListenScope)+` && document.querySelector('main input')?.value && document.querySelector('main button')`)
	if actionsFixture.bindAddress == "" {
		test.Run("listening", func(test *testing.T) { checkWebActionsAddress(test, webPluginProbe{test, window}, labels) })
	} else {
		test.Run("bind failure", func(test *testing.T) {
			probe := webPluginProbe{test, window}
			probe.wait("bind failure shown while Gateway settings remain usable", fmt.Sprintf(`(() => {
const main = document.querySelector('main');
return main.innerText.includes(%q) && Boolean(main.querySelector('input')?.value) &&
Array.from(main.querySelectorAll('[role="alert"]')).some(alert => alert.textContent.includes(%q) && alert.textContent.includes('address already in use'));
})()`, labels.AddressUnavailable, actionsFixture.bindAddress))
			test.Logf("bind failure at %s shown: %v", actionsFixture.bindAddress, probe.eval(`return document.querySelector('main [role="alert"]').textContent`))
		})
	}
	if shots := os.Getenv("MORNING_WEB_ACTIONS_SHOTS"); shots != "" {
		captureWebActions(test, probe, shots)
	}
	test.Run("log actions", func(test *testing.T) {
		probe := webPluginProbe{test, window}
		if err := window.Page().LoadURL(webPreviewOrigin + "/admin/about"); err != nil {
			test.Fatal(err)
		}
		probe.wait("About page and Open log folder button", `location.pathname === '/admin/about' && `+webProbeFindText("main button", labels.OpenLogFolder))
		wantLogs := filepath.Join(actionsFixture.home, "logs")
		for _, entry := range []string{"Settings", "Help"} {
			if entry == "Settings" {
				probe.eval(webProbeFindText("main button", labels.OpenLogFolder) + `.click(); return true`)
			} else {
				webActionsMenuClick(test, window, messages.WebWindowHelp(), messages.WebWindowOpenLogs(), "")
			}
			if path := webActionsReceive(test, entry+" log action", actionsFixture.openedLog); path != wantLogs {
				test.Errorf("%s → Open log folder opened %q, want %q", entry, path, wantLogs)
			} else {
				test.Logf("%s → Open log folder opened %s", entry, path)
			}
		}
	})
	test.Run("document external link opens default browser and app link stays in-app", func(test *testing.T) {
		probe := webPluginProbe{test, window}
		externalListener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			test.Fatal(err)
		}
		externalServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		})}
		go func() { _ = externalServer.Serve(externalListener) }()
		defer externalServer.Close()
		externalURL := "http://" + externalListener.Addr().String() + "/health?probe=1046"

		client := socketClient(actionsFixture.home)
		defer client.CloseIdleConnections()
		var targetResp, docResp struct {
			Status string `json:"status"`
			Items  []struct {
				NodeID string `json:"nodeID"`
			} `json:"items"`
		}
		if err := socketJSON(test.Context(), client, http.MethodPut, "/api/v1/library/files", map[string]any{
			"requestID":   uuid.NewV7().String(),
			"path":        "/ProbeTarget.md",
			"content":     "Probe target body\n",
			"ifNoneMatch": "*",
		}, &targetResp); err != nil || targetResp.Status != "committed" || len(targetResp.Items) == 0 {
			test.Fatalf("seed target doc: %v %+v", err, targetResp)
		}
		targetID := targetResp.Items[0].NodeID
		if err := socketJSON(test.Context(), client, http.MethodPut, "/api/v1/library/files", map[string]any{
			"requestID":   uuid.NewV7().String(),
			"path":        "/ProbeLinks.md",
			"content":     fmt.Sprintf("[External loopback](%s) and [App doc](%s/library?nodeID=%s)\n", externalURL, webPreviewOrigin, targetID),
			"ifNoneMatch": "*",
		}, &docResp); err != nil || docResp.Status != "committed" || len(docResp.Items) == 0 {
			test.Fatalf("seed links doc: %v %+v", err, docResp)
		}
		docID := docResp.Items[0].NodeID
		docURL := webPreviewOrigin + "/library?nodeID=" + docID
		if err := window.Page().LoadURL(docURL); err != nil {
			test.Fatal(err)
		}
		probe.wait("visual editor rendered links", `document.querySelector('.ProseMirror a')`)
		probe.eval(`const link = [...document.querySelectorAll('.ProseMirror a')].find(a => a.textContent === 'External loopback'); link.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0, metaKey: true })); return true`)
		if actual := webActionsReceive(test, "document external link browser opener", actionsFixture.openedBrowser); actual != externalURL {
			test.Fatalf("document Cmd-click opened %q, want %q", actual, externalURL)
		}
		if got := fmt.Sprint(probe.eval(`return location.href`)); got != docURL {
			test.Fatalf("app window navigated away to %q, want %q", got, docURL)
		}
		probe.eval(`const link = [...document.querySelectorAll('.ProseMirror a')].find(a => a.textContent === 'App doc'); link.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0, metaKey: true })); return true`)
		probe.wait("app link navigated in-app", fmt.Sprintf(`location.href === %q`, webPreviewOrigin+"/library?nodeID="+targetID))
		if len(actionsFixture.openedBrowser) != 0 {
			test.Fatalf("in-app link unexpectedly called external opener: %q", <-actionsFixture.openedBrowser)
		}
		if err := window.Page().LoadURL(webPreviewOrigin + "/admin/system"); err != nil {
			test.Fatal(err)
		}
		probe.wait("System settings restored before docs check", `location.pathname === '/admin/system'`)
	})
	test.Run("help menu opens API documentation with localized title and working Back after reload", func(test *testing.T) {
		probe := webPluginProbe{test, window}
		wantTitle := webDocsTitle(actionsFixture.locale)
		forbidTitle := "API 文档"
		if actionsFixture.locale == "zh-Hans" {
			forbidTitle = "API documentation"
		}
		beforeURL := fmt.Sprint(probe.eval(`return location.href`))
		webActionsMenuClick(test, window, messages.WebWindowHelp(), messages.WebWindowAPIDocumentation(), "")
		probe.wait("Help opened API documentation", `/^\/docs\/?$/.test(location.pathname) && document.querySelector('script[src="/docs/scalar-init.js"]')`)
		if gotTitle := fmt.Sprint(probe.eval(`return document.title`)); gotTitle != wantTitle || strings.Contains(gotTitle, forbidTitle) {
			test.Fatalf("docs document.title = %q, want %q (must not contain %q)", gotTitle, wantTitle, forbidTitle)
		}
		if winTitle := webDefaultMain(test, func() bool { return window.Title() == wantTitle }); !winTitle {
			test.Fatalf("docs window title did not match %q", wantTitle)
		}
		for _, keyboard := range []bool{false, true} {
			probe.eval(`window.__docsReloadMarker = true; return true`)
			webActionsMenuClick(test, window, messages.WebWindowView(), messages.WebWindowReload(), "CmdOrCtrl+R")
			probe.wait("docs reloaded", `/^\/docs\/?$/.test(location.pathname) && !window.__docsReloadMarker && document.querySelector('script[src="/docs/scalar-init.js"]')`)
			if gotTitle := fmt.Sprint(probe.eval(`return document.title`)); gotTitle != wantTitle || strings.Contains(gotTitle, forbidTitle) {
				test.Fatalf("reloaded docs document.title = %q, want %q", gotTitle, wantTitle)
			}
			for deadline := time.Now().Add(5 * time.Second); ; {
				ok := webDefaultMain(test, func() bool {
					for _, root := range mygo.App.Menu().Items() {
						if root.Label == messages.WebWindowGo() && len(root.Submenu) == 2 {
							return root.Submenu[0].IsEnabled() && !root.Submenu[1].IsEnabled()
						}
					}
					return false
				})
				if ok {
					break
				}
				if time.Now().After(deadline) {
					test.Fatalf("Go menu on reloaded /docs did not enable Back and disable Forward")
				}
				time.Sleep(20 * time.Millisecond)
			}
			invokeWebHistoryMenu(test, messages.WebWindowGo(), messages.WebWindowBack(), "[", keyboard)
			probe.wait("Back from reloaded /docs returned to previous page", fmt.Sprintf(`location.href === %q`, beforeURL))
			assertWebActionsHistory(test, probe, labels, true, true)
			if !keyboard {
				invokeWebHistoryMenu(test, messages.WebWindowGo(), messages.WebWindowForward(), "]", false)
				probe.wait("Forward returned to /docs", `/^\/docs\/?$/.test(location.pathname) && document.querySelector('script[src="/docs/scalar-init.js"]')`)
			}
			test.Logf("Help → /docs → Reload → Go Back (keyboard=%t) returned to %s with title %q", keyboard, beforeURL, wantTitle)
		}
	})
}

func assertWebActionsHistory(test *testing.T, probe webPluginProbe, _ webProbeLabels, back, forward bool) {
	test.Helper()
	messages := locales.In(actionsFixture.locale)
	probe.wait("zero visible header history buttons", `![...document.querySelectorAll('header button[aria-label]')].some(button => /^(Back|Forward|后退|前进)$/.test(button.getAttribute('aria-label') || ''))`)
	for _, item := range []struct {
		menuLabel, shortcut string
		enabled             bool
	}{{messages.WebWindowBack(), "[", back}, {messages.WebWindowForward(), "]", forward}} {
		for deadline := time.Now().Add(5 * time.Second); ; {
			matches := webDefaultMain(test, func() bool {
				for _, root := range mygo.App.Menu().Items() {
					if root.Label == messages.WebWindowGo() && slices.ContainsFunc(root.Submenu, func(menu *mygo.MenuItem) bool {
						return menu.Label == item.menuLabel && menu.Accelerator == "CmdOrCtrl+"+item.shortcut && menu.Click != nil && menu.IsEnabled() == item.enabled
					}) {
						return true
					}
				}
				return false
			})
			if matches {
				break
			}
			if time.Now().After(deadline) {
				test.Fatalf("Go → %s (⌘%s) did not become enabled=%t", item.menuLabel, item.shortcut, item.enabled)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func invokeWebHistoryMenu(t *testing.T, menuLabel, itemLabel, shortcut string, keyboard bool) {
	t.Helper()
	action := fmt.Sprintf(`click menu item %q of menu 1 of menu bar item %q of menu bar 1`, itemLabel, menuLabel)
	if keyboard {
		action = fmt.Sprintf(`keystroke %q using command down`, shortcut)
	}
	script := fmt.Sprintf(`tell application "System Events"
		tell (first application process whose unix id is %d)
			set frontmost to true
			%s
		end tell
	end tell`, os.Getpid(), action)
	if output, err := exec.CommandContext(t.Context(), "osascript", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("Go → %s (keyboard=%t): %v (%s)", itemLabel, keyboard, err, output)
	}
}

func checkWebActionsForgedAddress(test *testing.T, probe webPluginProbe) {
	test.Helper()
	clipboard := mygo.Clipboard.ReadText()
	beforeQueries := actionsFixture.browserQueries.Load()
	beforeOpeners := len(actionsFixture.openedBrowser)
	for _, method := range []string{"CopyBrowserAddress", "OpenBrowserAddress"} {
		_, err := probe.window.Page().EvalContext(test.Context(), fmt.Sprintf(`mygo.call("WebBridge.%s", "https://attacker.invalid/forged")`, method))
		if err == nil {
			test.Errorf("%s accepted a forged browser address", method)
		}
	}
	if got := mygo.Clipboard.ReadText(); got != clipboard {
		test.Errorf("forged Copy changed clipboard to %q", got)
	}
	if got := len(actionsFixture.openedBrowser); got != beforeOpeners {
		test.Errorf("forged Open invoked opener %d times", got-beforeOpeners)
	}
	if got := actionsFixture.browserQueries.Load(); got != beforeQueries+2 {
		test.Errorf("forged actions made %d address queries, want 2", got-beforeQueries)
	}
}

func checkWebActionsFrameRejection(test *testing.T, probe webPluginProbe) {
	test.Helper()
	client := socketClient(actionsFixture.home)
	defer client.CloseIdleConnections()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		test.Fatal("could not locate desktop probe source")
	}
	bundle, err := plugin.ReadDirectory(filepath.Join(filepath.Dir(source), "../morning/testdata/local-todo"))
	if err != nil {
		test.Fatal(err)
	}
	bundle.Manifest.UI.Pages[0].Title = "W5 bridge-boundary probe"
	bundle.Files["index.html"] = []byte(`<!doctype html><html><title>W5 bridge-boundary probe</title><h1>W5 bridge-boundary probe</h1><script src="view.js"></script></html>`)
	bundle.Files["view.js"] = []byte(`parent.postMessage({w6FrameProbe:"ready"}, "*"); addEventListener("message", event => { const {secret, calls} = event.data; for (const [name, args] of calls) window.webkit.messageHandlers.mygo.postMessage(secret + JSON.stringify({t:"call",id:Math.random()*100000|0,k:"w5-frame-probe",m:"WebBridge."+name,a:args})); parent.postMessage({w6FrameProbe:"sent"}, "*"); });`)
	var install struct {
		Output string `json:"output"`
	}
	if err := socketJSON(test.Context(), client, http.MethodPost, "/api/v1/call", map[string]any{"name": "plugin.install", "args": map[string]any{"op": "install", "bundle": bundle}}, &install); err != nil {
		test.Fatalf("install W5 probe plugin: %v", err)
	}
	if strings.Contains(strings.ToLower(install.Output), "error") {
		test.Fatalf("install W5 probe plugin returned %s", install.Output)
	}
	probe.eval(`
window.w6Captured = [];
const handler = window.webkit.messageHandlers.mygo;
const post = handler.postMessage.bind(handler);
Object.defineProperty(handler, "postMessage", {configurable:true, value: message => { window.w6Captured.push(message); post(message); }});
return true;
`)
	probe.eval(`mygo.call("WebBridge.BrowserAddress").catch(()=>{}); return true`)
	probe.wait("capture trusted bridge envelope", `w6Captured.some(message => message.includes('WebBridge.BrowserAddress'))`)
	for deadline := time.Now().Add(3 * time.Second); actionsFixture.browserQueries.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if actionsFixture.browserQueries.Load() == 0 {
		test.Fatal("trusted BrowserAddress did not reach its host callback")
	}
	secret, _, _ := strings.Cut(fmt.Sprint(probe.eval(`return w6Captured.find(message => message.includes('WebBridge.BrowserAddress'))`)), `{"t":"call",`)
	if secret == "" {
		test.Fatal("trusted bridge call did not expose its envelope prefix")
	}
	beforeQueries := actionsFixture.browserQueries.Load()
	beforeLogs := len(actionsFixture.openedLog)
	beforeOpeners := len(actionsFixture.openedBrowser)
	clipboard := mygo.Clipboard.ReadText()
	calls := `[["BrowserAddress",[]],["CopyBrowserAddress",["https://attacker.invalid/frame"]],["OpenBrowserAddress",["https://attacker.invalid/frame"]],["OpenLogs",[]]]`
	probe.eval(fmt.Sprintf(`window.w6SameOriginFrame = document.createElement("iframe"); w6SameOriginFrame.src = %q; document.body.append(w6SameOriginFrame); return true`, webPreviewOrigin+"/"))
	probe.wait("same-origin subframe loaded", `w6SameOriginFrame.contentWindow.location.origin === location.origin && w6SameOriginFrame.contentWindow.webkit?.messageHandlers?.mygo`)
	probe.eval(fmt.Sprintf(`
const secret = %q, calls = %s, target = w6SameOriginFrame.contentWindow.webkit.messageHandlers.mygo;
for (const [name, args] of calls) target.postMessage(secret + JSON.stringify({t:"call",id:Math.random()*100000|0,k:"same-origin-frame-probe",m:"WebBridge."+name,a:args}));
return true`, secret, calls))
	if err := probe.window.Page().LoadURL(webPreviewOrigin + "/"); err != nil {
		test.Fatalf("reload app to show W5 probe plugin: %v", err)
	}
	probe.wait("W5 probe plugin in sidebar", `document.querySelector('aside a[href="/plugins/local-todo/main"]')`)
	if err := probe.window.Page().LoadURL(webPreviewOrigin + "/plugins/local-todo/main"); err != nil {
		test.Fatalf("open W5 probe plugin view: %v", err)
	}
	probe.wait("W5 plugin route opened", `location.pathname === '/plugins/local-todo/main'`)
	probe.eval(`window.w6PluginMessages = []; addEventListener("message", event => { if (event.data?.w6FrameProbe) window.w6PluginMessages.push(event.data.w6FrameProbe); }); return true`)
	probe.wait("W5 plugin frame loaded", `document.querySelector('iframe[sandbox="allow-scripts"]')?.getAttribute('src')?.includes('/api/v1/views/plugin/')`)
	probe.wait("W5 plugin fixture script executed", `w6PluginMessages.includes('ready')`)
	probe.eval(fmt.Sprintf(`document.querySelector('iframe[sandbox="allow-scripts"]').contentWindow.postMessage({secret:%q,calls:%s}, "*"); return true`, secret, calls))
	probe.wait("W5 plugin fixture attempted bridge calls", `w6PluginMessages.includes('sent')`)
	time.Sleep(750 * time.Millisecond)
	if got := actionsFixture.browserQueries.Load(); got != beforeQueries {
		test.Errorf("subframes reached BrowserAddress host callback %d times", got-beforeQueries)
	}
	if got := len(actionsFixture.openedLog); got != beforeLogs {
		test.Errorf("subframes reached OpenLogs host callback %d times", got-beforeLogs)
	}
	if got := len(actionsFixture.openedBrowser); got != beforeOpeners {
		test.Errorf("subframes reached browser opener %d times", got-beforeOpeners)
	}
	if got := mygo.Clipboard.ReadText(); got != clipboard {
		test.Errorf("subframe Copy changed clipboard to %q", got)
	}
	if err := probe.window.Page().LoadURL(webPreviewOrigin + "/admin/system"); err != nil {
		test.Fatalf("restore Settings after frame probe: %v", err)
	}
	probe.wait("Settings restored after frame probe", `location.pathname === '/admin/system'`)
}

func checkWebActionsAddress(test *testing.T, probe webPluginProbe, labels webProbeLabels) {
	test.Helper()
	address, err := daemon.BrowserAddress(test.Context(), actionsFixture.home)
	if err != nil || !strings.HasPrefix(address, "http://127.0.0.1:") || strings.HasSuffix(address, ":0") {
		test.Fatalf("configured 127.0.0.1:0, daemon reported %q (%v)", address, err)
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Get(address + "/health")
	if err != nil {
		test.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		test.Fatalf("daemon address %q /health: HTTP %d", address, response.StatusCode)
	}
	probe.wait("Gateway shows the daemon's assigned address", fmt.Sprintf(`Array.from(document.querySelectorAll('main p, main code')).some(node => node.textContent.trim() === %q)`, address))
	probe.eval(webProbeByLabel("main button", labels.CopyLocalAddress) + `.click(); return true`)
	probe.wait("Copy confirmation toast", webProbeFindText("[data-sonner-toast]", labels.Copied))
	if actual := mygo.Clipboard.ReadText(); actual != address {
		test.Error("Copy did not write the daemon address to the clipboard")
	}
	probe.eval(webProbeFindText("main button", labels.OpenInBrowser) + `.click(); return true`)
	if actual := webActionsReceive(test, "external browser opener", actionsFixture.openedBrowser); actual != address {
		test.Errorf("Open in browser received %q, want %q", actual, address)
	}
	test.Logf("Settings, clipboard and external browser opener: %s (/health 200; Copy toast observed)", address)
}

func captureWebActions(test *testing.T, probe webPluginProbe, dir string) {
	test.Helper()
	state := "listening"
	if actionsFixture.bindAddress != "" {
		state = "bind-failure"
	}
	for _, theme := range []string{"light", "dark"} {
		probe.eval(fmt.Sprintf(`localStorage.setItem('morning-theme', %q);
document.documentElement.classList.toggle('dark', %t); document.activeElement?.blur(); return true`, theme, theme == "dark"))
		probe.wait("appearance applied", fmt.Sprintf(`document.documentElement.classList.contains('dark') === %t`, theme == "dark"))
		image, err := probe.window.CapturePage()
		if err != nil {
			test.Fatal(err)
		}
		path := filepath.Join(dir, actionsFixture.locale+"-"+state+"-"+theme+".png")
		if err := os.WriteFile(path, image, 0600); err != nil {
			test.Fatal(err)
		}
		test.Logf("captured %s (%d bytes, Web document lang=%v)", path, len(image), probe.eval(`return document.documentElement.lang`))
	}
}
