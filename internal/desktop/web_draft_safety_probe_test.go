package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/google/uuid"
	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
)

const webDraftSafetyProbeID = "com.vibeidle.morning.w7e-probe"
const webDraftSafetyProbeKey = "1040-ephemeral-draft-safety"

type draftSafetyController struct {
	mu      sync.Mutex
	home    string
	config  conf.Config
	cancel  context.CancelFunc
	stopped chan error
}

func (c *draftSafetyController) start(parent context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return nil
	}
	serviceCtx, cancel := context.WithCancel(parent)
	ready := make(chan struct{}, 1)
	stopped := make(chan error, 1)
	var service *morning.Service
	go func() {
		stopped <- daemon.RunService(serviceCtx, c.home, func(ctx context.Context, controlReady func()) error {
			return morning.RunDesktop(ctx, c.config, func(running *morning.Service) {
				service = running
				controlReady()
				select {
				case ready <- struct{}{}:
				default:
				}
			})
		}, func(ctx context.Context) (string, error) { return service.BrowserAddress(ctx) })
	}()
	select {
	case <-ready:
		c.cancel = cancel
		c.stopped = stopped
		return nil
	case err := <-stopped:
		cancel()
		if err == nil {
			err = fmt.Errorf("service exited before ready")
		}
		return err
	case <-time.After(15 * time.Second):
		cancel()
		return fmt.Errorf("timed out starting disposable service")
	}
}

func (c *draftSafetyController) stop() error {
	c.mu.Lock()
	cancel := c.cancel
	stopped := c.stopped
	c.cancel = nil
	c.stopped = nil
	c.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		return fmt.Errorf("timed out stopping disposable service")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := daemon.Status(context.Background(), c.home); stderrors.Is(err, daemon.ErrNotRunning) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("service socket still reachable after stop")
}

var webDraftSafetyFixture = struct {
	controller *draftSafetyController
	parentCtx  context.Context
	tray       chan *mygo.Menu
}{tray: make(chan *mygo.Menu, 1)}

func webDraftSafetyProbeMain(tests *testing.M, home string) int {
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(os.Stderr, "Web draft-safety probe requires macOS")
		return 2
	}
	var config conf.Config
	settings := viper.New()
	config.SetDefaults(settings)
	if err := settings.Unmarshal(&config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	config.Home = home
	config.AdminKey = webDraftSafetyProbeKey
	config.Log.Level = "disabled"
	config.Log.Dir = filepath.Join(home, "logs")
	config.HTTP.Addr = "127.0.0.1:0"
	config.HTTPAddrExplicit = true

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctrl := &draftSafetyController{home: home, config: config}
	if err := ctrl.start(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "initial service start:", err)
		return 1
	}
	defer func() { _ = ctrl.stop() }()
	webDraftSafetyFixture.controller = ctrl
	webDraftSafetyFixture.parentCtx = ctx

	result := make(chan int, 1)
	go func() {
		code := tests.Run()
		_ = ctrl.stop()
		result <- code
		cancel()
	}()

	err := runDesktop(ctx, home, func(ctx context.Context, _ func()) error {
		<-ctx.Done()
		return ctx.Err()
	}, desktopHost{
		openExternal: func(string) error { return fmt.Errorf("probe does not open external apps") },
		openPath:     func(string) error { return fmt.Errorf("probe does not open folders") },
		newTray: func(options mygo.TrayOptions) (*mygo.Tray, error) {
			tray, err := mygo.NewTray(options)
			webDraftSafetyFixture.tray <- options.Menu
			return tray, err
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return <-result
}

func probeAPIRequest(t *testing.T, client *http.Client, method, path string, body any) map[string]any {
	t.Helper()
	var reader io.Reader
	contentType := ""
	switch value := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(value)
		contentType = "text/plain"
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
		contentType = "application/json"
	}
	req, err := http.NewRequestWithContext(t.Context(), method, "http://socket/api/v1/"+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("%s %s -> %d: %s", method, path, resp.StatusCode, raw)
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode %s %s: %v (%s)", method, path, err, raw)
	}
	return envelope.Data
}

func TestWebDraftSafetyProbe(t *testing.T) {
	if os.Getenv("MORNING_WEB_DRAFT_SAFETY_PROBE") != "1" {
		t.Skip("requires a disposable macOS app bundle")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	id, err := exec.CommandContext(t.Context(), "plutil", "-extract", "CFBundleIdentifier", "raw", "-o", "-", filepath.Join(bundle, "Contents", "Info.plist")).Output()
	if err != nil || strings.TrimSpace(string(id)) != webDraftSafetyProbeID {
		t.Fatalf("probe requires an isolated %s app bundle: %v (%s)", webDraftSafetyProbeID, err, strings.TrimSpace(string(id)))
	}
	select {
	case <-webDraftSafetyFixture.tray:
	case <-time.After(10 * time.Second):
		t.Fatal("app did not create its tray")
	}
	window := webDefaultMain(t, func() *mygo.Window {
		for _, candidate := range mygo.Windows() {
			if candidate.IsVisible() && candidate.Page() != nil && parsedWebOrigin(candidate.Page().URL()) == webPreviewOrigin {
				return candidate
			}
		}
		return nil
	})
	if window == nil {
		t.Fatal("app window did not open")
	}
	probe := webPluginProbe{t: t, window: window}
	probe.wait("app loaded", `document.querySelector('main') && !document.documentElement.hasAttribute('data-morning-fallback')`)

	home := os.Getenv("MORNING_HOME")
	client := socketClient(home)
	defer client.CloseIdleConnections()

	reqID := func(int) string { return uuid.Must(uuid.NewV7()).String() }
	probeAPIRequest(t, client, http.MethodPost, "workspace/files/apply-patch", fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add Directory: /Probe1040\n*** End Patch\n", reqID(1)))
	created := probeAPIRequest(t, client, http.MethodPost, "workspace/tables", map[string]any{
		"requestID": reqID(2),
		"path":      "/Probe1040/Customers.data",
		"name":      "Customers",
		"fields": []map[string]any{
			{"name": "Name", "kind": "text", "primary": true},
			{"name": "Amount", "kind": "number"},
		},
	})
	tableID := created["items"].([]any)[0].(map[string]any)["nodeID"].(string)
	table := probeAPIRequest(t, client, http.MethodGet, "workspace/tables/"+tableID, nil)
	var nameFieldID, amountFieldID string
	for _, rawField := range table["fields"].([]any) {
		field := rawField.(map[string]any)
		switch field["name"] {
		case "Name":
			nameFieldID = field["id"].(string)
		case "Amount":
			amountFieldID = field["id"].(string)
		}
	}
	rowsBody := make([]map[string]any, 6)
	for i := range 6 {
		rowsBody[i] = map[string]any{nameFieldID: fmt.Sprintf("Customer %d", i+1), amountFieldID: (i + 1) * 100}
	}
	inserted := probeAPIRequest(t, client, http.MethodPost, "workspace/tables/"+tableID+"/rows", map[string]any{
		"requestID":        reqID(3),
		"ifDefinitionETag": table["definitionETag"],
		"rows":             rowsBody,
	})
	row5ID := inserted["items"].([]any)[4].(map[string]any)["rowID"].(string)
	row6ID := inserted["items"].([]any)[5].(map[string]any)["rowID"].(string)

	if err := window.Page().LoadURL(webPreviewOrigin + "/workspace?nodeID=" + tableID); err != nil {
		t.Fatal(err)
	}
	cellSel := fmt.Sprintf(`[role=gridcell][data-row=%q][data-field=%q]`, row5ID, nameFieldID)
	otherSel := fmt.Sprintf(`[role=gridcell][data-row=%q][data-field=%q]`, row6ID, amountFieldID)
	probe.wait("table loaded", fmt.Sprintf(`document.querySelector(%q)?.textContent.includes('Customer 5')`, cellSel))

	probe.eval(fmt.Sprintf(`document.querySelector(%q).dispatchEvent(new MouseEvent('dblclick',{bubbles:true})); return true;`, cellSel))
	probe.wait("cell editor opened", fmt.Sprintf(`Boolean(document.querySelector(%q + ' textarea, ' + %q + ' input'))`, cellSel, cellSel))
	draftText := "A3 Outage Draft"
	probe.eval(fmt.Sprintf(`(() => {
		const el = document.querySelector(%q + ' textarea, ' + %q + ' input');
		Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), 'value').set.call(el, %q);
		el.dispatchEvent(new Event('input', { bubbles: true }));
		return true;
	})()`, cellSel, cellSel, draftText))

	if err := webDraftSafetyFixture.controller.stop(); err != nil {
		t.Fatalf("stop disposable service: %v", err)
	}

	probe.eval(fmt.Sprintf(`document.querySelector(%q).click(); return true;`, otherSel))
	probe.wait("failed write keeps draft and Not saved button", fmt.Sprintf(`document.querySelector(%q)?.textContent.includes(%q) && Boolean(document.querySelector(%q + ' button[data-write-status]'))`, cellSel, draftText, cellSel))

	viewReload := webDefaultMain(t, func() *mygo.MenuItem {
		viewLabel := locales.In(mygo.App.Locale()).WebWindowView()
		for _, root := range mygo.App.Menu().Items() {
			if root.Label == viewLabel && len(root.Submenu) > 0 {
				return root.Submenu[0]
			}
		}
		return nil
	})
	if viewReload == nil || viewReload.Click == nil {
		t.Fatal("View -> Reload menu item missing")
	}
	webDefaultMain(t, func() bool {
		viewReload.Click(viewReload, window)
		return true
	})
	probe.wait("View -> Reload opens leave guard dialog", `Boolean(document.querySelector('[role=alertdialog]'))`)
	keepLabel := "Keep editing"
	if strings.HasPrefix(strings.ToLower(mygo.App.Locale()), "zh") {
		keepLabel = "继续编辑"
	}
	probe.eval(fmt.Sprintf(`[...document.querySelectorAll('[role=alertdialog] button')].find(b => b.textContent.trim() === %q)?.click(); return true;`, keepLabel))
	probe.wait("Keep editing closes guard and keeps draft", fmt.Sprintf(`!document.querySelector('[role=alertdialog]') && document.querySelector(%q)?.textContent.includes(%q)`, cellSel, draftText))

	offlineBanner := "Disconnected from the local service. Reconnecting…"
	if strings.HasPrefix(strings.ToLower(mygo.App.Locale()), "zh") {
		offlineBanner = "与本机服务断开连接，正在重新连接…"
	}
	probe.wait("page shows offline banner", fmt.Sprintf(`document.querySelector('main')?.innerText.includes(%q)`, offlineBanner))

	outageSeconds := 30
	if raw := os.Getenv("MORNING_WEB_DRAFT_OUTAGE_SECONDS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			outageSeconds = parsed
		}
	}
	deadline := time.Now().Add(time.Duration(outageSeconds) * time.Second)
	for time.Now().Before(deadline) {
		state := probe.eval(fmt.Sprintf(`return JSON.stringify({
			fallback: document.documentElement.hasAttribute('data-morning-fallback'),
			offline: document.querySelector('main')?.innerText.includes(%q) || false,
			draft: document.querySelector(%q)?.textContent.includes(%q) || false,
			mark: Boolean(document.querySelector(%q + ' button[data-write-status]')),
		})`, offlineBanner, cellSel, draftText, cellSel))
		if !strings.Contains(fmt.Sprint(state), `"fallback":false,"offline":true,"draft":true,"mark":true`) {
			t.Fatalf("page lost offline state or draft during outage: %v", state)
		}
		time.Sleep(time.Second)
	}

	if err := webDraftSafetyFixture.controller.start(webDraftSafetyFixture.parentCtx); err != nil {
		t.Fatalf("restart disposable service: %v", err)
	}
	probe.wait("offline banner clears after service returns", fmt.Sprintf(`!document.querySelector('main')?.innerText.includes(%q)`, offlineBanner))

	probe.eval(fmt.Sprintf(`document.querySelector(%q + ' button[data-write-status]').click(); return true;`, cellSel))
	retryLabel := "Retry"
	if strings.HasPrefix(strings.ToLower(mygo.App.Locale()), "zh") {
		retryLabel = "重试"
	}
	probe.wait("Retry action reachable from mark", fmt.Sprintf(`Boolean([...document.querySelectorAll('[role=dialog] button')].find(b => b.textContent.trim() === %q))`, retryLabel))
	probe.eval(fmt.Sprintf(`[...document.querySelectorAll('[role=dialog] button')].find(b => b.textContent.trim() === %q).click(); return true;`, retryLabel))
	probe.wait("Retry clears Not saved mark", fmt.Sprintf(`!document.querySelector(%q + ' button[data-write-status]') && document.querySelector(%q)?.textContent.includes(%q)`, cellSel, cellSel, draftText))

	freshClient := socketClient(home)
	defer freshClient.CloseIdleConnections()
	stored := probeAPIRequest(t, freshClient, http.MethodPost, "workspace/tables/"+tableID+"/rows/query", map[string]any{
		"rows":   []string{row5ID},
		"fields": []string{nameFieldID},
	})
	savedValue := stored["items"].([]any)[0].(map[string]any)["row"].(map[string]any)["values"].(map[string]any)[nameFieldID]
	if savedValue != draftText {
		t.Fatalf("API stored value = %q, want %q", savedValue, draftText)
	}

	probe.eval(`window.__beforeReload = true; return true;`)
	webDefaultMain(t, func() bool {
		viewReload.Click(viewReload, window)
		return true
	})
	probe.wait("clean View -> Reload reloads table with saved draft", fmt.Sprintf(`!window.__beforeReload && document.querySelector(%q)?.textContent.includes(%q)`, cellSel, draftText))
}
