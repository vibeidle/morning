package desktop

import (
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/google/uuid"
	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
)

const webDefaultProbeID = "com.vibeidle.morning.w7-probe"

var webDefaultFixture = struct {
	start    chan struct{}
	tray     chan *mygo.Menu
	relaunch chan struct{}
	exited   chan struct{}
}{start: make(chan struct{}), tray: make(chan *mygo.Menu, 1), relaunch: make(chan struct{}, 1)}

func webDefaultProbeMain(tests *testing.M, home string) int {
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(os.Stderr, "Web default probe requires macOS")
		return 2
	}
	if os.Getenv("MORNING_WEB_DEFAULT_SECOND_INSTANCE") == "1" {
		if err := Run(context.Background(), home, func(context.Context, func()) error {
			return fmt.Errorf("second launch started a second service")
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	var config conf.Config
	settings := viper.New()
	config.SetDefaults(settings)
	if err := settings.Unmarshal(&config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	config.Home, config.AdminKey, config.Log.Level, config.Log.Dir = home, "1028-disposable", "disabled", filepath.Join(home, "logs")
	config.HTTP.Addr, config.HTTPAddrExplicit = "127.0.0.1:0", true
	if os.Getenv("MORNING_WEB_DEFAULT_BIND_FAILURE") == "1" {
		occupied, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer occupied.Close()
		config.HTTP.Addr, config.HTTPAddrExplicit = occupied.Addr().String(), false
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	webDefaultFixture.exited = make(chan struct{})
	result := make(chan int, 1)
	go func() { result <- tests.Run(); cancel() }()
	var service *morning.Service
	err := runDesktop(ctx, home, func(ctx context.Context, ready func()) error {
		select {
		case <-webDefaultFixture.start:
		case <-ctx.Done():
			return ctx.Err()
		}
		return daemon.RunService(ctx, home, func(ctx context.Context, controlReady func()) error {
			return morning.RunDesktop(ctx, config, func(running *morning.Service) {
				service = running
				controlReady()
				ready()
			})
		}, func(ctx context.Context) (string, error) { return service.BrowserAddress(ctx) })
	}, desktopHost{
		openExternal:    func(string) error { return fmt.Errorf("probe does not open external apps") },
		openPath:        func(string) error { return fmt.Errorf("probe does not open folders") },
		initialWebError: probeInitialWebError(),
		relaunch: func() {
			select {
			case webDefaultFixture.relaunch <- struct{}{}:
			default:
			}
			mygo.App.Quit()
		},
		newTray: func(options mygo.TrayOptions) (*mygo.Tray, error) {
			tray, err := mygo.NewTray(options)
			webDefaultFixture.tray <- options.Menu
			return tray, err
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	close(webDefaultFixture.exited)
	code := <-result
	if code == 0 {
		if _, err := daemon.Status(context.Background(), home); !stderrors.Is(err, daemon.ErrNotRunning) {
			fmt.Fprintf(os.Stderr, "Quit left the service available: %v\n", err)
			return 1
		}
		lock := filepath.Join(home, "run", "lock")
		if _, err := os.Stat(lock); err == nil {
			command := `open my $file, '+<', $ARGV[0] or die $!; flock($file, LOCK_EX|LOCK_NB) or die $!`
			if output, err := exec.Command("perl", "-MFcntl=:flock", "-e", command, lock).CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "Quit left the service lock held: %v (%s)\n", err, output)
				return 1
			}
		}
	}
	return code
}

func probeInitialWebError() error {
	switch os.Getenv("MORNING_WEB_DEFAULT_DIAGNOSTIC") {
	case "1", "reload":
		return fmt.Errorf("probe startup diagnostic")
	}
	return nil
}

func webDefaultMain[T any](t *testing.T, read func() T) T {
	t.Helper()
	result := make(chan T, 1)
	mygo.App.WhenReady(func() { result <- read() })
	select {
	case value := <-result:
		return value
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reading the real app")
	}
	var zero T
	return zero
}

func TestWebDefaultWindowProbe(t *testing.T) {
	if os.Getenv("MORNING_WEB_DEFAULT_PROBE") != "1" {
		t.Skip("requires a disposable macOS app bundle")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	plistPath := filepath.Join(bundle, "Contents", "Info.plist")
	verifyProbeBundlePlist(t, plistPath)
	var tray *mygo.Menu
	select {
	case tray = <-webDefaultFixture.tray:
	case <-time.After(5 * time.Second):
		t.Fatal("app did not create its tray")
	}
	window := webDefaultMain(t, func() *mygo.Window {
		var visible []*mygo.Window
		for _, candidate := range mygo.Windows() {
			if candidate.IsVisible() {
				visible = append(visible, candidate)
			}
		}
		if len(visible) != 1 || visible[0].Page() == nil || parsedWebOrigin(visible[0].Page().URL()) != webPreviewOrigin || mygo.App.ActivationPolicy() != mygo.ActivationPolicyRegular {
			return nil
		}
		return visible[0]
	})
	if window == nil {
		t.Fatal("launch did not open exactly one visible main window with a Dock icon")
	}
	probe := webPluginProbe{t: t, window: window}
	targetLocale := os.Getenv("MORNING_WEB_DEFAULT_LOCALE")
	if targetLocale != "en" && targetLocale != "zh-Hans" {
		t.Fatal("set MORNING_WEB_DEFAULT_LOCALE to the expected locale (en or zh-Hans)")
	}
	envFallback := os.Getenv("MORNING_WEB_DEFAULT_ENV_FALLBACK") == "1"
	if os.Getenv("MYGO_LOCALE") != "" && os.Getenv("MORNING_WEB_DEFAULT_SCREENSHOT_ONLY") != "1" && !envFallback {
		t.Fatal("the persisted-language phase must not use MYGO_LOCALE")
	}
	if os.Getenv("MORNING_WEB_DEFAULT_RELAUNCH") == "1" || envFallback {
		close(webDefaultFixture.start)
		probe.wait("Chat did not load after launch", `document.querySelector('main') && location.pathname === '/assistant'`)
		verifyDefaultProbeLocale(t, probe, tray, targetLocale)
		quitDefaultProbe(t, tray)
		return
	}
	locale := mygo.App.Locale()
	if os.Getenv("MORNING_WEB_DEFAULT_SCREENSHOT_ONLY") == "1" && locale != targetLocale {
		t.Fatalf("screenshot locale = %q, want %q", locale, targetLocale)
	}
	messages := locales.In(locale)
	switch os.Getenv("MORNING_WEB_DEFAULT_DIAGNOSTIC") {
	case "1", "reload":
		probe.wait("startup diagnostic was not shown while the service was held", `document.querySelector('h1')?.textContent === `+strconv.Quote(messages.WebWindowDiagnosticTitle()))
		if os.Getenv("MORNING_WEB_DEFAULT_DIAGNOSTIC") == "reload" {
			probe.eval(`document.querySelector('button.primary')?.click(); return true`)
			probe.wait("diagnostic Reload must navigate to the app's offline response", `document.querySelector('h1')?.textContent === `+strconv.Quote(messages.WebWindowOfflineTitle()))
		}
	default:
		probe.wait("default window did not show the offline page while the service was held", `document.querySelector('h1')?.textContent === `+strconv.Quote(messages.WebWindowOfflineTitle()))
	}
	close(webDefaultFixture.start)
	label, lang, homeHeading := "Settings", "en", "Chat"
	if locale == "zh-Hans" {
		label, lang, homeHeading = "设置", "zh-CN", "聊天"
	}
	probe.wait("Chat should load automatically when the socket is ready", `location.pathname === '/assistant' && document.documentElement.lang === `+strconv.Quote(lang)+` && document.querySelector('main h1')?.textContent.trim() === `+strconv.Quote(homeHeading))
	if !webLocaleHasButton(probe, label) || mygo.App.Locale() != locale {
		t.Fatalf("app and Web Chat did not launch in %s", locale)
	}
	menus := webDefaultMain(t, func() []*mygo.MenuItem { return mygo.App.Menu().Items() })
	if len(menus) != 7 || !slices.Equal([]mygo.MenuRole{menus[0].Role, menus[2].Role, menus[5].Role}, []mygo.MenuRole{mygo.RoleAppMenu, mygo.RoleEditMenu, mygo.RoleWindowMenu}) {
		t.Fatalf("Web menu roles = %v, want App, File, Edit, View, Go, Window, Help", menuRoles(menus))
	}
	editLabel, windowLabel := "Edit", "Window"
	if locale == "zh-Hans" {
		editLabel, windowLabel = "编辑", "窗口"
	}
	wantLabels := []string{messages.WebWindowFile(), editLabel, messages.WebWindowView(), messages.WebWindowGo(), windowLabel, messages.WebWindowHelp()}
	for index, want := range wantLabels {
		if got := menus[index+1].Label; got != want {
			t.Errorf("menu %d = %q, want %q", index+1, got, want)
		}
	}
	if preview := menuLabelsContaining(menus, "preview"); len(preview) != 0 {
		t.Fatalf("menu still says preview: %v", preview)
	}
	if legacy := menuLabelsMatching(menus, isLegacyMenuLabel); len(legacy) != 0 {
		t.Fatalf("menu still has a legacy item: %v", legacy)
	}
	if !slices.ContainsFunc(tray.Items(), func(item *mygo.MenuItem) bool {
		return item.Label == messages.TrayOpen() && item.IsEnabled()
	}) {
		t.Fatalf("tray Open does not match app locale %q", locale)
	}
	verifyDefaultProbeMenusAndTray(t, window, locale, tray)
	if count := webDefaultMain(t, func() int { return len(mygo.Windows()) }); count != 1 {
		t.Fatalf("launch created %d windows, want exactly one Web window", count)
	}
	verifyDefaultLogFailure(t, probe, tray)
	if os.Getenv("MORNING_WEB_DEFAULT_BIND_FAILURE") == "1" {
		_, err := daemon.BrowserAddress(t.Context(), os.Getenv("MORNING_HOME"))
		if err == nil || !strings.Contains(err.Error(), "address already in use") {
			t.Fatalf("wanted real HTTP bind failure with the Web window still up: %v", err)
		}
	}
	if out := os.Getenv("MORNING_WEB_DEFAULT_SHOTS"); out != "" {
		if err := os.MkdirAll(out, 0700); err != nil {
			t.Fatal(err)
		}
		data, err := window.CapturePage()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "home-"+locale+".png"), data, 0600); err != nil {
			t.Fatal(err)
		}
		if marker := os.Getenv("MORNING_WEB_DEFAULT_SCREENSHOT_READY"); marker != "" {
			ready := marker + ".ready"
			if err := os.WriteFile(ready, []byte(locale), 0600); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(ready)
			deadline := time.NewTimer(60 * time.Second)
			ticker := time.NewTicker(100 * time.Millisecond)
			defer deadline.Stop()
			defer ticker.Stop()
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				select {
				case <-ticker.C:
				case <-deadline.C:
					t.Fatal("timed out waiting for the parent menu-bar screenshot")
				}
			}
		}
	}
	probe.eval(`location.assign('/workspace'); return true`)
	probe.wait("Library before closing", `location.pathname === '/workspace' && document.querySelector('main') && Boolean(window.morningBridge)`)
	verifyReopen := func(t *testing.T) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if webDefaultMain(t, func() bool {
				windows := mygo.Windows()
				visible := 0
				for _, candidate := range windows {
					if candidate.IsVisible() {
						visible++
					}
				}
				return slices.Contains(windows, window) && len(windows) == 1 && visible == 1 && window.IsVisible() && mygo.App.ActivationPolicy() == mygo.ActivationPolicyRegular
			}) {
				if route := probe.eval(`return location.pathname`); route != "/workspace" {
					t.Fatalf("reopened window lost its route: %v", route)
				}
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatal("did not reopen the same Web window")
	}
	activate := func(t *testing.T, method string) {
		t.Helper()
		switch method {
		case "dock_reopen":
			if output, err := exec.CommandContext(t.Context(), "open", "-a", bundle).CombinedOutput(); err != nil {
				t.Fatalf("send app reopen event: %v (%s)", err, output)
			}
		case "tray_open":
			clicked := webDefaultMain(t, func() bool {
				for _, item := range tray.Items() {
					if item.Label == messages.TrayOpen() && item.Click != nil && item.IsEnabled() {
						item.Click(item, nil)
						return true
					}
				}
				return false
			})
			if !clicked {
				t.Fatal("tray is missing its enabled Open action")
			}
		case "second_launch":
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable)
			cmd.Env = append(os.Environ(), "MORNING_WEB_DEFAULT_SECOND_INSTANCE=1")
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("second launch did not exit cleanly: %v (%s)", err, output)
			}
		}
		verifyReopen(t)
	}
	if os.Getenv("MORNING_WEB_DEFAULT_SWITCH_ONLY") != "1" {
		for _, method := range []string{"dock_reopen", "tray_open", "second_launch"} {
			if !t.Run("closed/"+method, func(t *testing.T) {
				window.Close()
				if window.IsVisible() || mygo.App.ActivationPolicy() != mygo.ActivationPolicyAccessory {
					t.Fatal("close must leave the app as a tray-only process")
				}
				if _, err := daemon.Status(t.Context(), os.Getenv("MORNING_HOME")); err != nil {
					t.Fatalf("close stopped the service: %v", err)
				}
				activate(t, method)
			}) {
				return
			}
		}
	}
	if os.Getenv("MORNING_WEB_DEFAULT_SCREENSHOT_ONLY") != "1" {
		if locale == targetLocale {
			t.Fatalf("choose a target language other than the starting locale %q", locale)
		}
		selectDefaultProbeLocale(t, probe, tray, locale, targetLocale)
		return
	}
	quitDefaultProbe(t, tray)
}

func verifyDefaultLogFailure(t *testing.T, probe webPluginProbe, tray *mygo.Menu) {
	t.Helper()
	agent := tray.Items()[1]
	probe.wait("Home is ready before the log action", `!document.documentElement.hasAttribute('data-morning-fallback')`)
	if state := probe.eval(`(async () => {
const draft = document.createElement('textarea');
draft.value = 'unsaved probe text';
document.querySelector('main').append(draft);
try { await window.mygo.call('WebBridge.OpenLogs'); return 'unexpected success'; }
catch (err) {
  if (!String(err).includes('probe does not open folders')) return String(err);
  return location.pathname === '/assistant' && draft.isConnected && draft.value === 'unsaved probe text';
}
})()`); state != true {
		t.Fatalf("log-folder failure was not reported without navigating or losing the draft: %v", state)
	}
	if _, err := daemon.Status(t.Context(), os.Getenv("MORNING_HOME")); err != nil {
		t.Fatalf("log-folder failure stopped the service: %v", err)
	}
	if webDefaultMain(t, func() bool { return strings.Contains(agent.Label, locales.TrayAgentsUnavailable()) }) {
		t.Fatal("log-folder failure marked the tray service unavailable")
	}
}

func selectDefaultProbeLocale(t *testing.T, probe webPluginProbe, tray *mygo.Menu, currentLocale, targetLocale string) {
	t.Helper()
	currentMessages := locales.In(currentLocale)
	currentTag := "en"
	if currentLocale == "zh-Hans" {
		currentTag = "zh-CN"
	}
	targetChoice := "English"
	if targetLocale == "zh-Hans" {
		targetChoice = "简体中文"
	}
	keepEditingLabel, discardLabel := "Keep editing", "Discard changes"
	if currentLocale == "zh-Hans" {
		keepEditingLabel, discardLabel = "继续编辑", "放弃更改"
	}
	beforeSaved := readCFAppleLanguages(true)

	openLanguageAndChoose := func(t *testing.T) {
		t.Helper()
		settingsLabel := "Settings"
		if currentLocale == "zh-Hans" {
			settingsLabel = "设置"
		}
		if hasTrigger := probe.eval(`return Boolean([...document.querySelectorAll('button')].find(button => ["Language", "语言", "Change interface language", "更改界面语言"].includes(button.getAttribute("aria-label") || button.title)))`); hasTrigger != true {
			probe.eval(`([...document.querySelectorAll('button')].find(button => button.innerText.includes(` + strconv.Quote(settingsLabel) + `)))?.click(); return true`)
			probe.wait("Settings modal language trigger", `Boolean([...document.querySelectorAll('button')].find(button => ["Language", "语言", "Change interface language", "更改界面语言"].includes(button.getAttribute("aria-label") || button.title)))`)
		}
		if clicked := probe.eval(`(() => {
const trigger = [...document.querySelectorAll('button')].find(button => ["Language", "语言", "Change interface language", "更改界面语言"].includes(button.getAttribute("aria-label") || button.title));
if (!trigger) return JSON.stringify([...document.querySelectorAll('button')].map(button => [button.getAttribute("aria-label"), button.title, button.innerText.trim()]));
trigger.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0, pointerType: "mouse" }));
return "clicked";
})()`); clicked != "clicked" {
			t.Fatalf("Web language setting trigger not found: %v", clicked)
		}
		probe.wait("language choices did not open", `Array.from(document.querySelectorAll('[role="menuitemradio"]')).some(item=>item.textContent.trim()===`+strconv.Quote(targetChoice)+`)`)
		probe.eval(`Array.from(document.querySelectorAll('[role="menuitemradio"]')).find(item=>item.textContent.trim()===` + strconv.Quote(targetChoice) + `)?.click(); return true`)
	}

	dialogDone := make(chan dialogInteraction, 1)
	go func() {
		dialogDone <- clickNativeRestartDialog(t.Context(), currentMessages.Cancel())
	}()
	openLanguageAndChoose(t)
	cancelResult := <-dialogDone
	if cancelResult.err != nil {
		t.Fatalf("cancel restart dialog: %v", cancelResult.err)
	}
	verifyRestartDialogCopy(t, currentLocale, cancelResult)
	time.Sleep(250 * time.Millisecond)
	select {
	case <-webDefaultFixture.relaunch:
		t.Fatal("Cancel unexpectedly triggered relaunch")
	default:
	}
	if mygo.App.Locale() != currentLocale {
		t.Fatalf("Cancel changed app locale to %q, want %q", mygo.App.Locale(), currentLocale)
	}
	if gotTag := probe.eval(`return document.documentElement.lang`); gotTag != currentTag {
		t.Fatalf("Cancel changed document.documentElement.lang to %v, want %q", gotTag, currentTag)
	}
	if afterCancel := readCFAppleLanguages(true); !slices.Equal(afterCancel, beforeSaved) {
		t.Fatalf("Cancel modified saved AppleLanguages from %q to %q", beforeSaved, afterCancel)
	}
	verifyDefaultProbeMenusAndTray(t, probe.window, currentLocale, tray)

	draftETag := seedProbeDraftDocument(t, os.Getenv("MORNING_HOME"), "", "---\nprobe: v1\n---\n\nbody")
	probe.eval(`location.assign('/workspace?path=%2Fprobe-draft.md'); return true`)
	probe.wait("probe draft textarea did not load", `location.pathname === '/workspace' && Boolean(document.querySelector('textarea')) && document.querySelector('textarea').value.includes('probe: v1')`)
	_ = seedProbeDraftDocument(t, os.Getenv("MORNING_HOME"), draftETag, "---\nprobe: v2-server\n---\n\nbody")
	const unsavedText = "---\nprobe: unsaved-local-draft\n---\n\nbody"
	probe.eval(`(() => {
const el = document.querySelector('textarea');
const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
setter.call(el, ` + strconv.Quote(unsavedText) + `);
el.dispatchEvent(new Event('input', { bubbles: true }));
return true;
})()`)
	probe.wait("conflict alert did not stabilize unsaved draft", `Boolean(document.querySelector('[role="alert"]'))`)

	dialogDone = make(chan dialogInteraction, 1)
	go func() {
		dialogDone <- clickNativeRestartDialog(t.Context(), currentMessages.WebWindowRestartNow())
	}()
	openLanguageAndChoose(t)
	restartPrompt := <-dialogDone
	if restartPrompt.err != nil {
		t.Fatalf("confirm restart dialog (with draft): %v", restartPrompt.err)
	}
	verifyRestartDialogCopy(t, currentLocale, restartPrompt)
	probe.wait("leave guard dialog did not appear", `Array.from(document.querySelectorAll('button')).some(b => b.textContent.trim() === `+strconv.Quote(keepEditingLabel)+`)`)
	probe.eval(`Array.from(document.querySelectorAll('button')).find(b => b.textContent.trim() === ` + strconv.Quote(keepEditingLabel) + `)?.click(); return true`)
	probe.wait("leave guard dialog did not close after Keep editing", `!Array.from(document.querySelectorAll('button')).some(b => b.textContent.trim() === `+strconv.Quote(keepEditingLabel)+`)`)
	time.Sleep(250 * time.Millisecond)
	select {
	case <-webDefaultFixture.relaunch:
		t.Fatal("Keep editing unexpectedly triggered relaunch")
	default:
	}
	if mygo.App.Locale() != currentLocale {
		t.Fatalf("Keep editing changed app locale to %q, want %q", mygo.App.Locale(), currentLocale)
	}
	if afterKeep := readCFAppleLanguages(true); !slices.Equal(afterKeep, beforeSaved) {
		t.Fatalf("Keep editing modified saved AppleLanguages from %q to %q", beforeSaved, afterKeep)
	}
	if gotDraft := probe.eval(`return document.querySelector('textarea')?.value || ""`); gotDraft != unsavedText {
		t.Fatalf("Keep editing lost unsaved draft: got %v, want %q", gotDraft, unsavedText)
	}

	dialogDone = make(chan dialogInteraction, 1)
	go func() {
		dialogDone <- clickNativeRestartDialog(t.Context(), currentMessages.WebWindowRestartNow())
	}()
	openLanguageAndChoose(t)
	restartConfirm := <-dialogDone
	if restartConfirm.err != nil {
		t.Fatalf("confirm restart dialog (final): %v", restartConfirm.err)
	}
	verifyRestartDialogCopy(t, currentLocale, restartConfirm)
	probe.wait("leave guard dialog did not appear before discard", `Array.from(document.querySelectorAll('button')).some(b => b.textContent.trim() === `+strconv.Quote(discardLabel)+`)`)
	probe.eval(`Array.from(document.querySelectorAll('button')).find(b => b.textContent.trim() === ` + strconv.Quote(discardLabel) + `)?.click(); return true`)

	select {
	case <-webDefaultFixture.relaunch:
	case <-time.After(15 * time.Second):
		t.Fatal("Restart now did not trigger normal quit and relaunch")
	}
	if afterSave := readCFAppleLanguages(true); !slices.Equal(afterSave, []string{targetLocale}) {
		t.Fatalf("saved AppleLanguages after Restart now = %q, want %q", afterSave, []string{targetLocale})
	}
	if mygo.App.Locale() != currentLocale {
		t.Fatalf("Restart now unexpectedly relabeled live app locale to %q before exit (want %q)", mygo.App.Locale(), currentLocale)
	}
}

type dialogInteraction struct {
	texts   []string
	buttons []string
	err     error
}

func clickNativeRestartDialog(ctx context.Context, buttonTitle string) dialogInteraction {
	script := fmt.Sprintf(`
set AppleScript's text item delimiters to "|"
tell application "System Events"
	set proc to first application process whose unix id is %d and bundle identifier is %q
	repeat 120 times
		set targetContainer to missing value
		try
			if (count of windows of proc) > 0 then
				if (count of sheets of window 1 of proc) > 0 then
					set targetContainer to sheet 1 of window 1 of proc
				else
					repeat with winItem in windows of proc
						try
							if exists button %q of winItem then
								set targetContainer to winItem
								exit repeat
							end if
						end try
					end repeat
				end if
			end if
		end try
		if targetContainer is not missing value then
			set texts to {}
			try
				repeat with textItem in every static text of targetContainer
					set end of texts to (value of textItem) as text
				end repeat
			end try
			set btns to {}
			try
				repeat with btnItem in every button of targetContainer
					set end of btns to (name of btnItem) as text
				end repeat
			end try
			click button %q of targetContainer
			return (texts as text) & linefeed & (btns as text)
		end if
		delay 0.05
	end repeat
	error "restart dialog not found"
end tell
`, os.Getpid(), webDefaultProbeID, buttonTitle, buttonTitle)
	output, err := exec.CommandContext(ctx, "osascript", "-e", script).CombinedOutput()
	if err != nil {
		return dialogInteraction{err: fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(output)))}
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	var result dialogInteraction
	if len(lines) > 0 && lines[0] != "" {
		result.texts = strings.Split(lines[0], "|")
	}
	if len(lines) > 1 && lines[1] != "" {
		result.buttons = strings.Split(lines[1], "|")
	}
	return result
}

func verifyRestartDialogCopy(t *testing.T, currentLocale string, result dialogInteraction) {
	t.Helper()
	messages := locales.In(currentLocale)
	if !slices.Contains(result.texts, messages.WebWindowRestartLanguage()) {
		t.Errorf("%s restart dialog texts = %q, want %q", currentLocale, result.texts, messages.WebWindowRestartLanguage())
	}
	if !slices.Contains(result.buttons, messages.WebWindowRestartNow()) || !slices.Contains(result.buttons, messages.Cancel()) {
		t.Errorf("%s restart dialog buttons = %q, want %q and %q", currentLocale, result.buttons, messages.WebWindowRestartNow(), messages.Cancel())
	}
}

func seedProbeDraftDocument(t *testing.T, home, ifMatch, content string) string {
	t.Helper()
	client := socketClient(home)
	defer client.CloseIdleConnections()
	body := map[string]any{
		"requestID": uuid.Must(uuid.NewV7()).String(),
		"path":      "/probe-draft.md",
		"content":   content,
	}
	if ifMatch == "" {
		body["ifNoneMatch"] = "*"
	} else {
		body["ifMatch"] = ifMatch
	}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://socket/api/v1/workspace/files", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("seed probe draft document: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("seed probe draft document status = %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Data struct {
			Items []struct {
				ETag string `json:"etag"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Data.Items) == 0 || parsed.Data.Items[0].ETag == "" {
		t.Fatalf("seed probe draft document missing etag: %v (%s)", err, strings.TrimSpace(string(raw)))
	}
	return parsed.Data.Items[0].ETag
}

func verifyDefaultProbeLocale(t *testing.T, probe webPluginProbe, tray *mygo.Menu, locale string) {
	t.Helper()
	label, tag, heading := "Settings", "en", "Chat"
	if locale == "zh-Hans" {
		label, tag, heading = "设置", "zh-CN", "聊天"
	}
	probe.wait("saved Web locale did not survive relaunch", "mygo.locale === "+strconv.Quote(locale)+" && document.documentElement.lang === "+strconv.Quote(tag)+" && document.querySelector('main h1')?.textContent.trim() === "+strconv.Quote(heading))
	if !webLocaleHasButton(probe, label) || mygo.App.Locale() != locale {
		t.Fatalf("relaunch did not restore Web language %s", locale)
	}
	menus := webDefaultMain(t, func() []*mygo.MenuItem { return mygo.App.Menu().Items() })
	if len(menus) != 7 || len(menuLabelsContaining(menus, "preview")) != 0 || menus[5].Role != mygo.RoleWindowMenu {
		t.Fatalf("relaunch menu does not match %s: %v", locale, menuRoles(menus))
	}
	messages := locales.In(locale)
	if legacy := menuLabelsMatching(menus, isLegacyMenuLabel); len(legacy) != 0 {
		t.Fatalf("relaunch menu still has a legacy item in %s: %v", locale, legacy)
	}
	if !slices.ContainsFunc(tray.Items(), func(item *mygo.MenuItem) bool { return item.Label == messages.TrayOpen() && item.IsEnabled() }) {
		t.Fatalf("relaunch tray does not match %s", locale)
	}
	verifyDefaultProbeMenusAndTray(t, probe.window, locale, tray)
}

func verifyProbeBundlePlist(t *testing.T, plistPath string) {
	t.Helper()
	raw, err := exec.CommandContext(t.Context(), "plutil", "-convert", "json", "-o", "-", plistPath).Output()
	if err != nil {
		t.Fatalf("read probe bundle Info.plist: %v", err)
	}
	var info struct {
		Identifier    string   `json:"CFBundleIdentifier"`
		DevRegion     string   `json:"CFBundleDevelopmentRegion"`
		Localizations []string `json:"CFBundleLocalizations"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatalf("decode probe bundle Info.plist: %v", err)
	}
	if info.Identifier != webDefaultProbeID {
		t.Fatalf("probe requires an isolated %s app bundle, got %q", webDefaultProbeID, info.Identifier)
	}
	if info.DevRegion != "en" || !slices.Equal(info.Localizations, i18n.Languages()) {
		t.Fatalf("probe bundle localizations = dev %q langs %q, want dev %q langs %q", info.DevRegion, info.Localizations, "en", i18n.Languages())
	}
}

func verifyDefaultProbeMenusAndTray(t *testing.T, window *mygo.Window, locale string, tray *mygo.Menu) {
	t.Helper()
	messages := locales.In(locale)
	connecting := messages.TrayAgentsConnecting()
	var agentLabel string
	for deadline := time.Now().Add(6 * time.Second); ; {
		agentLabel = webDefaultMain(t, func() string { return tray.Items()[1].Label })
		if agentLabel != connecting && agentLabel != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tray Local Agents label stayed %q", agentLabel)
		}
		time.Sleep(50 * time.Millisecond)
	}
	trayLabels := webDefaultMain(t, func() []menuLabelEntry {
		var entries []menuLabelEntry
		for i, item := range tray.Items() {
			if item.Type == mygo.MenuItemSeparator {
				continue
			}
			entries = append(entries, menuLabelEntry{Path: fmt.Sprintf("tray[%d]", i), Label: item.Label})
		}
		return entries
	})
	for _, entry := range trayLabels {
		t.Logf("%s %s: %s", locale, entry.Path, entry.Label)
	}
	wantStopped := messages.TrayAgentsOff()
	if agentLabel != wantStopped {
		t.Errorf("tray Local Agents label = %q, want %q", agentLabel, wantStopped)
	}
	if violations := checkMenuLabelsForLocale(locale, trayLabels); len(violations) != 0 {
		t.Errorf("tray labels mixed with another language (%s): %v", locale, violations)
	}

	webDefaultMain(t, func() bool {
		mygo.App.SetActivationPolicy(mygo.ActivationPolicyRegular)
		window.Show()
		window.Focus()
		return true
	})
	for deadline := time.Now().Add(5 * time.Second); ; {
		if webDefaultMain(t, func() bool { return len(mygo.App.Menu().Items()) == 7 }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("focused 7-menu bar did not activate for %s", locale)
		}
		time.Sleep(30 * time.Millisecond)
	}

	menuEntries := readSystemMenuBarEntries(t)
	if len(menuEntries) == 0 {
		t.Fatalf("no menu bar items observed for %s", locale)
	}
	var topMenus []string
	for _, entry := range menuEntries {
		t.Logf("%s menu %s: %s", locale, entry.Path, entry.Label)
		if !strings.Contains(entry.Path, "/") {
			topMenus = append(topMenus, entry.Label)
		}
	}
	windowMenuLabel := "Window"
	if locale == "zh-Hans" {
		windowMenuLabel = "窗口"
	}
	wantTop := []string{"morning", messages.WebWindowFile(), messages.WebWindowEdit(), messages.WebWindowView(), messages.WebWindowGo(), windowMenuLabel, messages.WebWindowHelp()}
	if !slices.Equal(topMenus, wantTop) {
		t.Errorf("%s top-level OS menus = %q, want %q", locale, topMenus, wantTop)
	}
	editMenuPath := messages.WebWindowEdit() + "/"
	hasUndo, hasRedo := false, false
	for _, entry := range menuEntries {
		if entry.Path == editMenuPath+messages.WebWindowUndo() {
			hasUndo = true
		}
		if entry.Path == editMenuPath+messages.WebWindowRedo() {
			hasRedo = true
		}
	}
	if !hasUndo || !hasRedo {
		t.Errorf("%s Edit menu missing localized Undo/Redo (%q/%q)", locale, messages.WebWindowUndo(), messages.WebWindowRedo())
	}
	deviceNames := readSystemDeviceNames(t)
	if violations := checkMenuLabelsForLocale(locale, menuEntries, deviceNames...); len(violations) != 0 {
		t.Errorf("menu bar labels mixed with another language (%s):\n%s", locale, strings.Join(violations, "\n"))
	}
}

func readSystemDeviceNames(t *testing.T) []string {
	t.Helper()
	raw, err := exec.CommandContext(t.Context(), "system_profiler", "-json", "SPDisplaysDataType", "SPBluetoothDataType").Output()
	if err != nil {
		t.Logf("read system display/device names: %v", err)
		return nil
	}
	var profile struct {
		Displays []struct {
			Items []struct {
				Name string `json:"_name"`
			} `json:"spdisplays_ndrvs"`
		} `json:"SPDisplaysDataType"`
		Bluetooth []struct {
			Connected    []map[string]any `json:"device_connected"`
			NotConnected []map[string]any `json:"device_not_connected"`
		} `json:"SPBluetoothDataType"`
	}
	if err := json.Unmarshal(raw, &profile); err != nil {
		t.Logf("decode system display/device names: %v", err)
		return nil
	}
	var names []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, gpu := range profile.Displays {
		for _, disp := range gpu.Items {
			add(disp.Name)
		}
	}
	for _, bt := range profile.Bluetooth {
		for _, entry := range bt.Connected {
			for name := range entry {
				add(name)
			}
		}
		for _, entry := range bt.NotConnected {
			for name := range entry {
				add(name)
			}
		}
	}
	return names
}

func readSystemMenuBarEntries(t *testing.T) []menuLabelEntry {
	t.Helper()
	script := fmt.Sprintf(`
on walkMenu(m, prefix)
	tell application "System Events"
		set out to ""
		try
			set children to every menu item of m
		on error
			return ""
		end try
		repeat with entryItem in children
			set titleText to ""
			try
				set titleText to (name of entryItem) as text
			end try
			if titleText is not "" and titleText is not "missing value" then
				set p to prefix & "/" & titleText
				set out to out & p & tab & titleText & linefeed
				if titleText is not "Services" and titleText is not "服务" then
					try
						if (count of menus of entryItem) > 0 then
							set out to out & my walkMenu(menu 1 of entryItem, p)
						end if
					end try
				end if
			end if
		end repeat
		return out
	end tell
end walkMenu

tell application "System Events"
	set proc to first application process whose unix id is %d and bundle identifier is %q
	set frontmost of proc to true
	delay 0.25
	set out to ""
	set topItems to every menu bar item of menu bar 1 of proc
	repeat with i from 2 to (count of topItems)
		set topItem to item i of topItems
		set topName to ""
		try
			set topName to (name of topItem) as text
		end try
		if topName is not "" and topName is not "missing value" then
			set out to out & topName & tab & topName & linefeed
			try
				if (count of menus of topItem) > 0 then
					set out to out & my walkMenu(menu 1 of topItem, topName)
				end if
			end try
		end if
	end repeat
	return out
end tell
`, os.Getpid(), webDefaultProbeID)
	output, err := exec.CommandContext(t.Context(), "osascript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("read macOS menu bar: %v (%s)", err, output)
	}
	var entries []menuLabelEntry
	for line := range strings.SplitSeq(string(output), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		path, label, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		entries = append(entries, menuLabelEntry{Path: path, Label: label})
	}
	return entries
}

func quitDefaultProbe(t *testing.T, tray *mygo.Menu) {
	t.Helper()
	role := webDefaultMain(t, func() bool {
		for _, item := range tray.Items() {
			if item.Role == mygo.RoleQuit && item.IsEnabled() {
				return true
			}
		}
		return false
	})
	if !role {
		t.Fatal("tray lost its enabled Quit role")
	}
	if ready := os.Getenv("MORNING_WEB_DEFAULT_QUIT_READY"); ready != "" {
		if err := os.WriteFile(ready, []byte("ready"), 0600); err != nil {
			t.Fatal(err)
		}
		select {
		case <-webDefaultFixture.exited:
			return
		case <-time.After(30 * time.Second):
			t.Fatal("parent did not send the real Cmd+Q")
		}
	}
	if output, err := exec.CommandContext(t.Context(), "osascript", "-e", "tell application id \""+webDefaultProbeID+"\" to activate", "-e", "tell application \"System Events\" to keystroke \"q\" using command down").CombinedOutput(); err != nil {
		t.Fatalf("send real Cmd+Q: %v (%s)", err, output)
	}
}

func menuRoles(items []*mygo.MenuItem) []mygo.MenuRole {
	roles := make([]mygo.MenuRole, 0, len(items))
	for _, item := range items {
		roles = append(roles, item.Role)
	}
	return roles
}

func menuLabelsContaining(items []*mygo.MenuItem, fragment string) []string {
	var found []string
	var visit func([]*mygo.MenuItem)
	visit = func(items []*mygo.MenuItem) {
		for _, item := range items {
			if strings.Contains(strings.ToLower(item.Label), fragment) {
				found = append(found, item.Label)
			}
			visit(item.Submenu)
		}
	}
	visit(items)
	return found
}

func isLegacyMenuLabel(label string) bool {
	return strings.Contains(strings.ToLower(label), "legacy") || strings.Contains(label, "旧版")
}

func menuLabelsMatching(items []*mygo.MenuItem, matches func(string) bool) []string {
	var found []string
	var visit func([]*mygo.MenuItem)
	visit = func(items []*mygo.MenuItem) {
		for _, item := range items {
			if matches(item.Label) {
				found = append(found, item.Label)
			}
			visit(item.Submenu)
		}
	}
	visit(items)
	return found
}
