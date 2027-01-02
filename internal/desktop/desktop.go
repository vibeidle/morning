// Package desktop hosts the macOS and Windows app window, tray and updater.
package desktop

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	stderrors "errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/protocol"
	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Run owns the main thread. The Web window uses the local administrator socket
// through its bridge. The single-instance lock uses the canonical home as part
// of the app name; the visible name is restored after locking. On a locale
// change, Run updates the tray's explicit labels; the toolkit translates menu
// roles itself.
func Run(ctx context.Context, home string, run func(context.Context, func()) error) error {
	return runDesktop(ctx, home, run, desktopHost{
		openExternal:     mygo.Shell.OpenExternal,
		openPath:         mygo.Shell.OpenPath,
		newTray:          mygo.NewTray,
		relaunch:         func() { mygo.App.Relaunch() },
		webViewAvailable: mygo.WebViewAvailable,
		showMessage:      mygo.Dialog.Message,
	})
}

func activateWebWindow(available bool, showWeb, focusWeb, showDiagnostic func()) {
	if !available {
		showDiagnostic()
		return
	}
	showWeb()
	focusWeb()
}

func shouldLoadWebOfflinePage(hasWindow, appLoaded bool) bool {
	return hasWindow && !appLoaded
}

func shouldAutoReloadFallback(kind string, serviceConnected bool) bool {
	return kind == "offline" && serviceConnected
}

func isSchemaErrorReport(description *errors.Report) bool {
	return description != nil && strings.HasPrefix(description.Code, "schema.")
}

func describeDesktopError(err error) *errors.Report {
	if e, ok := errors.AsType[uiError](err); ok {
		return errors.Describe(errors.ErrUnavailable.New(e(locales.In("en"))))
	}
	return errors.Describe(err)
}

func webErrorFallbackHTML(locale string, description *errors.Report) string {
	if isSchemaErrorReport(description) {
		return webDiagnosticPage(locale, description.Text())
	}
	return localizedWebOfflinePage(locale)
}

type webSchemaErrorState struct {
	mu   sync.RWMutex
	last *errors.Report
}

func (s *webSchemaErrorState) record(description *errors.Report) {
	s.mu.Lock()
	if isSchemaErrorReport(description) {
		s.last = description
	} else {
		s.last = nil
	}
	s.mu.Unlock()
}

func (s *webSchemaErrorState) clear() {
	s.mu.Lock()
	s.last = nil
	s.mu.Unlock()
}

func (s *webSchemaErrorState) current() *errors.Report {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.last
}

func preservedSchemaFallbackHTML(kind string, serviceConnected bool, locale string, description *errors.Report) (string, bool) {
	if kind != "offline" || serviceConnected || !isSchemaErrorReport(description) {
		return "", false
	}
	return webErrorFallbackHTML(locale, description), true
}

func wrapWebSchemeSchemaFallback(next http.Handler, locale func() string, schemaError func() *errors.Report) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || schemaError == nil || (!isWebSPAPage(request.URL.Path) && request.URL.Path != "/docs" && request.URL.Path != "/docs/") {
			next.ServeHTTP(w, request)
			return
		}
		rw := &schemaFallbackResponseWriter{
			ResponseWriter: w,
			locale:         locale,
			schemaError:    schemaError,
		}
		next.ServeHTTP(rw, request)
		rw.finish()
	})
}

type schemaFallbackResponseWriter struct {
	http.ResponseWriter
	locale        func() string
	schemaError   func() *errors.Report
	wroteHeader   bool
	intercept     bool
	pendingReport *errors.Report
	buf           bytes.Buffer
}

func (w *schemaFallbackResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *schemaFallbackResponseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if statusCode == http.StatusBadGateway {
		if report := w.schemaError(); isSchemaErrorReport(report) {
			w.intercept = true
			w.pendingReport = report
			return
		}
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *schemaFallbackResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.intercept {
		return w.buf.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *schemaFallbackResponseWriter) finish() {
	if !w.intercept {
		return
	}
	if strings.Contains(w.buf.String(), `data-morning-fallback="offline"`) {
		lang := "en"
		if w.locale != nil {
			lang = w.locale()
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Del("Content-Length")
		w.ResponseWriter.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w.ResponseWriter, webErrorFallbackHTML(lang, w.pendingReport))
		return
	}
	w.ResponseWriter.WriteHeader(http.StatusBadGateway)
	_, _ = w.ResponseWriter.Write(w.buf.Bytes())
}

// TestWebActionsWindowProbe records shell actions without opening external apps.
type desktopHost struct {
	openExternal     func(string) error
	openPath         func(string) error
	newTray          func(mygo.TrayOptions) (*mygo.Tray, error)
	relaunch         func()
	webViewAvailable func() bool
	showMessage      func(mygo.MessageOptions) (mygo.MessageResult, error)
	initialWebError  error
	hidden           bool
}

const (
	webView2DownloadURL          = "https://developer.microsoft.com/microsoft-edge/webview2/"
	sessionEndingShutdownTimeout = 4 * time.Second
)

var desktopProtocolBodyLimits = protocol.BodyLimits{
	MaxRequestBodyBytes:         1 << 20,
	MaxInFlightRequestBodyBytes: 4 << 20,
}

func checkWebViewAvailability(
	goos, locale string,
	available func() bool,
	showMessage func(mygo.MessageOptions) (mygo.MessageResult, error),
	openExternal func(string) error,
	logger zerolog.Logger,
) error {
	if goos != "windows" {
		return nil
	}
	if available == nil {
		available = mygo.WebViewAvailable
	}
	if available() {
		return nil
	}
	logger.Error().Msg("Microsoft Edge WebView2 Runtime is unavailable")
	if showMessage == nil {
		showMessage = mygo.Dialog.Message
	}
	messages := locales.In(locale)
	res, err := showMessage(mygo.MessageOptions{
		Type:          mygo.MessageError,
		Title:         messages.WebViewUnavailableTitle(),
		Message:       messages.WebViewUnavailableTitle(),
		Detail:        messages.WebViewUnavailableDetail(),
		Buttons:       []string{messages.WebViewUnavailableDownload(), messages.Cancel()},
		DefaultButton: 0,
		CancelButton:  1,
	})
	if err == nil && res.Button == 0 && openExternal != nil {
		_ = openExternal(webView2DownloadURL)
	}
	return displayedError{err: errors.ErrUnavailable.New("Microsoft Edge WebView2 Runtime is required to run the desktop app on Windows.")}
}

func withWebView2UserDataFolder(goos, home string, open func() (*mygo.Window, error)) (*mygo.Window, error) {
	if goos != "windows" {
		return open()
	}
	existing, hadEnv := os.LookupEnv("WEBVIEW2_USER_DATA_FOLDER")
	if hadEnv && existing != "" {
		return open()
	}
	profileDir := filepath.Join(home, "desktop", "webview2")
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.Setenv("WEBVIEW2_USER_DATA_FOLDER", profileDir); err != nil {
		return nil, err
	}
	defer func() {
		if hadEnv {
			_ = os.Setenv("WEBVIEW2_USER_DATA_FOLDER", existing)
		} else {
			_ = os.Unsetenv("WEBVIEW2_USER_DATA_FOLDER")
		}
	}()
	return open()
}

func handleBeforeQuit(e *mygo.QuitEvent, done <-chan struct{}, cancel func(), timeout time.Duration, onAsyncQuit func()) bool {
	select {
	case <-done:
		return true
	default:
	}
	if e != nil && e.SessionEnding {
		cancel()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
		return true
	}
	if e != nil {
		e.PreventDefault()
	}
	onAsyncQuit()
	return false
}

func runDesktop(ctx context.Context, home string, run func(context.Context, func()) error, host desktopHost) error {
	if ctx.Err() != nil {
		return nil
	}
	if err := available(ctx); err != nil {
		return err
	}
	applyLaunchProcessLocale()
	if err := os.MkdirAll(filepath.Join(home, "logs"), 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(home, "desktop", "cache"), 0755); err != nil {
		return err
	}
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return err
	}
	logfile, err := openDesktopLogFile(home)
	if err != nil {
		return err
	}
	defer logfile.Close()
	logger := zerolog.New(logfile).With().Timestamp().Logger()
	previous := log.Writer()
	log.SetOutput(logfile)
	defer log.SetOutput(previous)
	mygo.App.SetName(fmt.Sprintf("Morning-%x", sha256.Sum256([]byte(home))))
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	mygo.App.SetName("morning")
	mygo.App.SetVersion(version.Current())
	mygo.App.SetPath(mygo.PathUserData, filepath.Join(home, "desktop"))
	mygo.App.SetPath(mygo.PathCache, filepath.Join(home, "desktop", "cache"))
	mygo.App.SetPath(mygo.PathLogs, filepath.Join(home, "logs"))
	mygo.Updater.JudgeStart()
	if rolledBack := mygo.Updater.RolledBack(); rolledBack != "" {
		logger.Warn().Str("version", rolledBack).Msg("Desktop update was rolled back to the previous version")
	}
	loadAppearance(home, mygo.Theme, logger)
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	type localAgentToggle struct {
		agent   string
		enabled bool
	}
	done := make(chan struct{})
	toggleAgent := make(chan localAgentToggle, 4)
	toggleSharing := make(chan bool, 1)
	failed := make(chan error, 1)
	var webWindow *mygo.Window
	var trayState trayLabels
	client := socketClient(home)
	defer client.CloseIdleConnections()
	startupDone := make(chan struct{})
	finishStartup := sync.OnceFunc(func() { close(startupDone) })
	defer finishStartup()
	var schemaErrors webSchemaErrorState
	webSchemeHandler := wrapWebSchemeSchemaFallback(
		webSchemeProxyWithStartup(client, mygo.App.Locale, startupDone, webStartupGrace),
		mygo.App.Locale,
		schemaErrors.current,
	)
	if err := protocol.SetBodyLimits(desktopProtocolBodyLimits); err != nil {
		return err
	}
	if err := protocol.Handle("mygo", webSchemeHandler); err != nil {
		return err
	}
	updater := newLiveDesktopUpdateController(func(err error) {
		xlog.WithError(logger.Error(), err).Msg("Desktop update failed")
	})
	bridge := &WebBridge{client: client, downloads: make(chan webDownloadNotice, 16), testTracker: &desktopTestTracker{}, updates: updater}
	bridge.browserAddress = func(ctx context.Context) (string, error) { return daemon.BrowserAddress(ctx, home) }
	bridge.openBrowser = host.openExternal
	bridge.copyText = func(text string) error { mygo.Clipboard.WriteText(text); return nil }
	mygo.Bind(bridge)
	control := *client
	control.Timeout = 5 * time.Second
	var quitting bool
	var restart bool
	var openLogs func() error
	var activationError error
	var webFallbackLoaded bool
	var webAppLoaded bool
	var serviceConnected bool
	bridge.historyItems = webHistoryItems(func() *mygo.Window { return webWindow })
	bridge.themeSource = mygo.Theme.Source
	bridge.setThemeSource = func(source mygo.ThemeSource) error {
		if err := saveAppearance(home, source); err != nil {
			return err
		}
		mygo.App.WhenReady(func() {
			mygo.Theme.SetSource(source)
			if webWindow != nil {
				_ = webWindow.SetBackgroundColor(windowBackgroundColor(source))
			}
		})
		return nil
	}
	bridge.requestRestart = func() {
		mygo.App.WhenReady(func() {
			restart = true
			mygo.App.Quit()
		})
	}
	reportDesktopError := func(err error) {
		description := errors.Describe(err)
		mygo.App.WhenReady(func() {
			mygo.Dialog.Error(locales.ChangeFailed(), cmp.Or(description.Detail, description.Message))
		})
	}
	setFallbackMenu := func() {
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{{Role: mygo.RoleAppMenu}, webEditMenu(mygo.App.Locale()), webWindowMenu()}))
	}
	setWebWindowMenu := func() {
		locale := mygo.App.Locale()
		messages := locales.In(locale)
		items := []*mygo.MenuItem{
			{Role: mygo.RoleAppMenu},
			{Label: messages.WebWindowFile(), Submenu: []*mygo.MenuItem{{Role: mygo.RoleClose, Label: messages.WebWindowClose()}}},
			webEditMenu(locale),
			{Label: messages.WebWindowView(), Submenu: webViewMenu(mygo.IsDev(), webWindow.Page(), locale)},
		}
		actions := webActionsMenu(webWindow, locale, func() {
			if err := openLogs(); err != nil {
				reportDesktopError(err)
			}
		}, bridge.historyItems)
		items = append(items, actions[0], webWindowMenu(), actions[1])
		mygo.App.SetMenu(mygo.NewMenu(items))
	}
	readyEntered := false
	var result error
	var quit sync.Once

	show := func() {
		if host.hidden {
			return
		}
		activateWebWindow(webWindow != nil,
			func() {
				mygo.App.SetActivationPolicy(mygo.ActivationPolicyRegular)
				webWindow.Show()
			},
			func() { webWindow.Focus() },
			func() {
				if activationError != nil {
					mygo.Dialog.Error(locales.In(mygo.App.Locale()).WebWindowDiagnosticTitle(), activationError.Error())
				}
			},
		)
	}
	reportError := func(err error) {
		select {
		case failed <- err:
		default:
		}
	}
	openLogs = func() error {
		return host.openPath(filepath.Join(home, "logs"))
	}
	bridge.openLogs = func(context.Context) error {
		return openLogs()
	}
	errorPage := func(err error) {
		if quitting {
			return
		}
		description := describeDesktopError(err)
		schemaErrors.record(description)
		logger.Error().Str("code", description.Code).Str("detail", description.Detail).Msg(description.Message)
		if shouldLoadWebOfflinePage(webWindow != nil, webAppLoaded) {
			webFallbackLoaded = true
			webWindow.Page().LoadHTML(webErrorFallbackHTML(mygo.App.Locale(), description), webFallbackBaseURL)
		}
	}
	openWebWindow := func() {
		if webWindow != nil {
			if !host.hidden {
				webWindow.Show()
				webWindow.Focus()
			}
			return
		}
		opened, err := withWebView2UserDataFolder(runtime.GOOS, home, func() (*mygo.Window, error) {
			return newWebPreviewWindow(mygo.WindowOptions{
				Hidden:               host.hidden,
				Title:                "morning",
				Width:                1200,
				Height:               780,
				MinWidth:             640,
				MinHeight:            480,
				URL:                  webPreviewOrigin + "/",
				TitleBarStyle:        mygo.TitleBarHiddenInset,
				TitleBarHeight:       44,
				TrafficLightPosition: &mygo.Point{X: 16, Y: 15},
				BackgroundColor:      windowBackgroundColor(mygo.Theme.Source()),
			}, logger, host.openExternal, func() {
				address, err := daemon.BrowserAddress(ctx, home)
				result := WebBrowserAddress{Address: address}
				if err != nil {
					result = WebBrowserAddress{Error: err.Error()}
				}
				if err := openAPIDocs(result, host.openExternal); err != nil {
					xlog.WithError(logger.Warn(), err).Msg("Could not open API documentation in browser")
				}
			})
		})
		if err != nil {
			activationError = err
			xlog.WithError(logger.Error(), err).Msg("Could not apply Web window content rules")
			mygo.Dialog.Error(locales.In(mygo.App.Locale()).WebWindowDiagnosticTitle(), err.Error())
			return
		}
		webWindow = opened
		webWindow.OnFileDrop(func(event *mygo.FileDropEvent) {
			_ = bridge.webFileDrop(ctx, webWindow, event)
		})
		webWindow.OnClose(func(event *mygo.CloseEvent) {
			bridge.forgetWebFiles(webWindow.ID())
			if !quitting && !event.Quitting {
				event.PreventDefault()
				webWindow.Hide()
				mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
			}
		})
		watchdog := newWebLoadWatchdog(webStartupTimeout, func() {
			mygo.App.WhenReady(func() {
				if webWindow != nil {
					labels, _ := webStrings(mygo.App.Locale())
					webFallbackLoaded = true
					webWindow.Page().LoadHTML(webDiagnosticPage(mygo.App.Locale(), labels["notReady"]), webFallbackBaseURL)
				}
			})
		})
		syncDocsPage := func(rawURL string) {
			if !isWebDocsURL(rawURL) {
				return
			}
			watchdog.Ready()
			page := webWindow.Page()
			bridge.historyItems[0].SetEnabled(page.CanGoBack())
			bridge.historyItems[1].SetEnabled(page.CanGoForward())
			webWindow.SetTitle(webDocsTitle(mygo.App.Locale()))
		}
		webWindow.Page().OnDidNavigate(func(rawURL string) {
			bridge.forgetWebFiles(webWindow.ID())
			if isWebDocsURL(rawURL) {
				syncDocsPage(rawURL)
				return
			}
			watchdog.Start()
		})
		webWindow.Page().OnDidFinishLoad(func() {
			if webWindow != nil {
				syncDocsPage(webWindow.Page().URL())
			}
		})
		bridge.ready = func(ctx context.Context) {
			caller := mygo.CallerPage(ctx)
			mygo.App.WhenReady(func() {
				if webWindow != nil && caller == webWindow.Page() && parsedWebOrigin(caller.URL()) == webPreviewOrigin {
					if fallback, err := caller.Eval("return document.documentElement.getAttribute('data-morning-fallback') || ''"); err == nil {
						kind, _ := fallback.(string)
						webFallbackLoaded = kind != ""
						if !webFallbackLoaded {
							webAppLoaded = true
							schemaErrors.clear()
						} else if shouldAutoReloadFallback(kind, serviceConnected) {
							if err := webWindow.Page().LoadURL(webPreviewOrigin + "/"); err != nil {
								reportError(err)
							}
						} else if html, ok := preservedSchemaFallbackHTML(kind, serviceConnected, mygo.App.Locale(), schemaErrors.current()); ok {
							webWindow.Page().LoadHTML(html, webFallbackBaseURL)
						}
					}
					watchdog.Ready()
				}
			})
		}
		webWindow.Page().OnPageTitleUpdated(func(event *mygo.TitleEvent) {
			webWindow.SetTitle(webWindowTitle(event.Title))
			event.PreventDefault()
		})
		webWindow.Page().OnDidFailLoad(func(event *mygo.LoadError) {
			watchdog.Ready()
			webFallbackLoaded = true
			webWindow.Page().LoadHTML(webDiagnosticPage(mygo.App.Locale(), event.Description), webFallbackBaseURL)
		})
		setWebWindowMenu()
		webWindow.OnFocus(setWebWindowMenu)
		webWindow.OnBlur(setFallbackMenu)
		webWindow.Page().OnRenderProcessGone(func(string) {
			if err := webWindow.Page().LoadURL(webPreviewOrigin + "/"); err != nil {
				reportError(err)
			}
		})
		webWindow.Page().OnWillDownload(func(*mygo.DownloadEvent) {})
		webWindow.Page().OnDownloadDone(func(download *mygo.Download) {
			notice := downloadNotice(download.Path, download.Err)
			select {
			case bridge.downloads <- notice:
			default:
				logger.Warn().Msg("Dropped Web download notice because the page event queue is full")
			}
		})
		if host.initialWebError != nil {
			activationError = host.initialWebError
			webFallbackLoaded = true
			webWindow.Page().LoadHTML(webDiagnosticPage(mygo.App.Locale(), host.initialWebError.Error()), webFallbackBaseURL)
		}
		webWindow.OnClosed(func() {
			watchdog.Ready()
			for _, item := range bridge.historyItems {
				item.SetEnabled(false)
			}
			webWindow = nil
			setFallbackMenu()
		})
		if !host.hidden {
			mygo.App.SetActivationPolicy(mygo.ActivationPolicyRegular)
			webWindow.Show()
			webWindow.Focus()
		}
	}
	mygo.App.OnSecondInstance(func([]string, string) { show() })
	mygo.App.OnActivate(func(bool) { show() })
	mygo.App.OnNotificationClick(func(string) { show() })
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if handleBeforeQuit(e, done, cancel, sessionEndingShutdownTimeout, func() {
			quit.Do(func() {
				cancel()
				go func() {
					<-done
					mygo.App.WhenReady(func() {
						if restart {
							if host.relaunch != nil {
								host.relaunch()
							} else {
								mygo.App.Relaunch()
							}
						} else {
							mygo.App.Quit()
						}
					})
				}()
			})
		}) {
			quitting = true
		}
	})
	mygo.App.WhenReady(func() {
		readyEntered = true
		if err := checkWebViewAvailability(runtime.GOOS, mygo.App.Locale(), host.webViewAvailable, host.showMessage, host.openExternal, logger); err != nil {
			finishStartup()
			result = err
			close(done)
			mygo.App.Quit()
			return
		}
		openWebWindow()
		if webWindow == nil {
			setFallbackMenu()
		}
		specs := base.LocalAgentSpecs()
		agentSubmenu := make([]*mygo.MenuItem, 0, len(specs))
		agentItems := make(map[string]*mygo.MenuItem, len(specs))
		for _, spec := range specs {
			agentKey := spec.Agent
			child := &mygo.MenuItem{Label: spec.Title, Type: mygo.MenuItemCheckbox, Disabled: true, Click: func(item *mygo.MenuItem, _ *mygo.Window) {
				select {
				case toggleAgent <- localAgentToggle{agent: agentKey, enabled: item.IsChecked()}:
				default:
				}
			}}
			agentSubmenu = append(agentSubmenu, child)
			agentItems[agentKey] = child
		}
		agentsMenu := &mygo.MenuItem{Label: locales.TrayAgentsConnecting(), Submenu: agentSubmenu}
		applyAgentLabels := func() {
			agentsMenu.SetLabel(trayState.agentsLabel())
			for _, spec := range specs {
				child := agentItems[spec.Agent]
				label, checked, enabled := trayState.agentItemState(spec)
				child.SetLabel(label)
				child.SetChecked(checked)
				child.SetEnabled(enabled)
			}
		}
		sharing := &mygo.MenuItem{Label: locales.TraySharingConnecting(), Type: mygo.MenuItemCheckbox, Disabled: true, Click: func(item *mygo.MenuItem, _ *mygo.Window) {
			select {
			case toggleSharing <- item.IsChecked():
			default:
			}
		}}
		restartUpdate := &mygo.MenuItem{Label: locales.TrayRestartUpdate(), Disabled: true, Click: func(*mygo.MenuItem, *mygo.Window) { restart = true; mygo.App.Quit() }}
		updater.setOnReady(func() { mygo.App.WhenReady(func() { restartUpdate.SetEnabled(true) }) })
		openItem := &mygo.MenuItem{Label: locales.TrayOpen(), Click: func(*mygo.MenuItem, *mygo.Window) { show() }}
		logsItem := &mygo.MenuItem{Label: locales.TrayOpenLogs(), Click: func(*mygo.MenuItem, *mygo.Window) {
			if err := openLogs(); err != nil {
				reportDesktopError(err)
			}
		}}
		tray, trayErr := host.newTray(trayOptions(mygo.NewMenu([]*mygo.MenuItem{
			openItem, agentsMenu, sharing, restartUpdate, logsItem, {Role: mygo.RoleQuit},
		})))
		if trayErr != nil {
			finishStartup()
			result = trayErr
			close(done)
			mygo.App.Quit()
			return
		}
		if tray != nil {
			tray.SetAccessibilityLabel("morning")
			if runtime.GOOS == "windows" {
				tray.OnClick(func() { show() })
			}
		}
		mygo.App.OnLocaleChanged(func(string) {
			if webWindow != nil && webWindow.IsFocused() {
				setWebWindowMenu()
			} else {
				setFallbackMenu()
			}
			openItem.SetLabel(locales.TrayOpen())
			logsItem.SetLabel(locales.TrayOpenLogs())
			restartUpdate.SetLabel(locales.TrayRestartUpdate())
			applyAgentLabels()
			sharing.SetLabel(trayState.sharingLabel())
		})
		go func() {
			defer finishStartup()
			defer close(done)
			var updates sync.WaitGroup
			updates.Go(func() {
				backgroundUpdates(lifetime, updater)
			})
			defer updates.Wait()
			var notifyOnce sync.Once
			var serviceDone chan error
			var stopService context.CancelFunc

			defer func() {
				if stopService != nil {
					stopService()
					if serviceDone != nil {
						<-serviceDone
					}
				}
			}()
			connected := false

			setError := func(err error) {
				connected = false
				schemaErrors.record(describeDesktopError(err))
				mygo.App.WhenReady(func() {
					serviceConnected = false
					trayState.agent, trayState.sharing = trayUnavailable, trayUnavailable
					applyAgentLabels()
					sharing.SetEnabled(false)
					sharing.SetLabel(trayState.sharingLabel())
					errorPage(err)
				})
			}
			connect := func() error {
				logger.Info().Msg("Desktop socket connect started")
				if serviceDone != nil {
					select {
					case <-serviceDone:
						serviceDone = nil
					default:
					}
				}
				if _, err := daemon.Status(lifetime, home); err != nil {
					if !errors.Is(err, daemon.ErrNotRunning) {
						return err
					}
					if serviceDone != nil {
						return uiError(locales.Messages.ServiceStillStopping)
					}
					serviceCtx, stop := context.WithCancel(lifetime)
					stopService = stop
					ready := make(chan struct{}, 1)
					serviceDone = make(chan error, 1)
					go func() { serviceDone <- run(serviceCtx, func() { ready <- struct{}{} }) }()
					select {
					case <-ready:
					case err := <-serviceDone:
						serviceDone = nil
						if !errors.Is(err, daemon.ErrAlreadyRunning) {
							if err == nil {
								err = uiError(locales.Messages.ServiceStoppedBeforeReady)
							}
							return err
						}
					case <-lifetime.Done():
						return lifetime.Err()
					}
				}
				if err := socketJSON(lifetime, &control, "GET", "/api/v1/chat/config", nil, nil); err != nil {
					return err
				}
				schemaErrors.clear()
				finishStartup()
				mygo.App.WhenReady(func() {
					serviceConnected = true
					if webWindow != nil && webFallbackLoaded {
						if err := webWindow.Page().LoadURL(webPreviewOrigin + "/"); err != nil {
							reportError(err)
						}
					}
				})
				notifyOnce.Do(func() {
					updates.Go(func() {
						runner := &desktopNotificationRunner{
							dial: func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
								return dialWebEvents(ctx, bridge.client)
							},
							show: showMygoNotification,
							onClick: func(link string) {
								go navigateFromNotificationClick(
									lifetime,
									link,
									func() { mygo.App.WhenReady(func() { show() }) },
									func(ctx context.Context) bool {
										pageCh := make(chan *mygo.Page, 1)
										mygo.App.WhenReady(func() {
											if webWindow != nil {
												pageCh <- webWindow.Page()
											} else {
												pageCh <- nil
											}
										})
										select {
										case page := <-pageCh:
											return allowWebPageLeave(ctx, page)
										case <-ctx.Done():
											return false
										}
									},
									func(validLink string) {
										mygo.App.WhenReady(func() {
											if webWindow != nil {
												_ = webWindow.Page().LoadURL(webPreviewOrigin + validLink)
											}
										})
									},
								)
							},
							logger: logger,
							skipRecent: func(payload model.NotificationEventPayload) bool {
								if bridge.testTracker == nil {
									return false
								}
								return bridge.testTracker.shouldSkip(payload, time.Now())
							},
						}
						runner.run(lifetime)
					})
				})

				connected = true
				return nil
			}
			if err := connect(); err != nil {
				setError(err)
				finishStartup()
			}
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			refreshSharing := func() error {
				var state model.LANSharing
				if err := socketJSON(lifetime, &control, "GET", "/api/v1/lan-sharing", nil, &state); err != nil {
					return err
				}
				mygo.App.WhenReady(func() {
					trayState.sharing = trayReady
					trayState.sharingState = state
					label, checked, enabled := sharingMenu(state)
					sharing.SetLabel(label)
					sharing.SetChecked(checked)
					sharing.SetEnabled(enabled)
				})
				return nil
			}

			refreshAgent := func() error {
				items, err := readLocalAgents(lifetime, &control)
				if err != nil {
					return err
				}
				mygo.App.WhenReady(func() {
					trayState.agent, trayState.agents = trayReady, items
					applyAgentLabels()
				})
				return nil
			}
			connectedTicks := 0
			pollFailures := 0
			for {
				select {
				case <-lifetime.Done():
					return
				case err := <-serviceDone:
					serviceDone = nil
					connectedTicks = 0
					if err == nil {
						err = uiError(locales.Messages.LocalServiceStopped)
					}
					setError(err)
				case err := <-failed:
					connectedTicks = 0
					setError(err)
				case req := <-toggleAgent:
					if !connected {
						continue
					}
					if err := finishTrayOperation(setLocalAgentEnabled(lifetime, &control, req.agent, req.enabled), reportDesktopError, refreshAgent); err != nil {
						connectedTicks = 0
						setError(err)
					}
				case enabled := <-toggleSharing:
					if !connected {
						continue
					}
					err := socketJSON(lifetime, &control, "PUT", "/api/v1/lan-sharing", map[string]bool{"enabled": enabled}, nil)

					if err := finishTrayOperation(err, reportDesktopError, refreshSharing); err != nil {
						connectedTicks = 0
						setError(err)
					}
				case <-tick.C:
					req, err := http.NewRequestWithContext(lifetime, "GET", "http://socket/health", nil)
					if err == nil {
						var response *http.Response
						response, err = control.Do(req)
						if response != nil {
							response.Body.Close()
							if response.StatusCode != 200 {
								err = uiError(locales.Messages.ConnectionLost)
							}
						}
					}
					if !connected {
						if err == nil {
							if err := connect(); err != nil {
								setError(err)
							} else {
								connectedTicks = 0
								pollFailures = 0
							}
						}
						continue
					}
					if err != nil {
						connectedTicks = 0
						pollFailures = 0
						setError(uiError(locales.Messages.ConnectionLost))
						continue
					}
					connectedTicks++
					if connectedTicks%5 != 0 {
						continue
					}
					if err := refreshSharing(); err != nil {
						pollFailures++
						if pollFailures >= 3 {
							connectedTicks = 0
							pollFailures = 0
							setError(err)
						} else {
							xlog.WithError(logger.Warn(), err).Int("attempt", pollFailures).Msg("tray sharing poll failed")
						}
						continue
					}
					if err := refreshAgent(); err != nil {
						pollFailures++
						if pollFailures >= 3 {
							connectedTicks = 0
							pollFailures = 0
							setError(err)
						} else {
							xlog.WithError(logger.Warn(), err).Int("attempt", pollFailures).Msg("tray agent poll failed")
						}
						continue
					}
					pollFailures = 0
				}
			}
		}()
	})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			mygo.App.Quit()
		case <-done:
		}
	}()
	runErr := mygo.App.Run()
	cancel()
	if !readyEntered {
		close(done)
	}
	<-done
	<-watcherDone
	if result != nil {
		return result
	}
	return runErr
}

func openDesktopLogFile(home string) (*os.File, error) {
	path := filepath.Join(home, "logs", "desktop.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0644)
	return file, nil
}

const wsfVisible = 0x0001

func windowStationVisible(flags uint32) bool {
	return flags&wsfVisible != 0
}

type displayedError struct {
	err error
}

func (e displayedError) Error() string { return e.err.Error() }
func (e displayedError) Unwrap() error { return e.err }

// ErrorDisplayed reports whether desktop.Run already displayed a native dialog for err.
func ErrorDisplayed(err error) bool {
	_, ok := stderrors.AsType[displayedError](err)
	return ok
}

func available(ctx context.Context) error {
	return availableForOS(ctx, runtime.GOOS, os.Getenv, desktopSessionAvailable)
}

func availableForOS(ctx context.Context, goos string, getenv func(string) string, sessionAvailable func(context.Context) string) error {
	reason := ""
	switch {
	case goos != "darwin" && goos != "windows":
		reason = "this app supports macOS and Windows only"
	case getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != "":
		reason = "SSH session"
	default:
		reason = sessionAvailable(ctx)
	}
	if reason != "" {
		return errors.ErrUnavailable.New("Cannot start the desktop app (" + reason + "); use morning server or morning server start.")
	}
	return nil
}
