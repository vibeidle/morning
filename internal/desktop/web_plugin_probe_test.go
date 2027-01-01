package desktop

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/protocol"
	"github.com/rs/zerolog"
	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
)

type webPluginReceiver struct {
	mu      sync.Mutex
	hits    map[string]bool
	changes chan struct{}
}

func (receiver *webPluginReceiver) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	receiver.mu.Lock()
	receiver.hits[request.URL.Path] = true
	receiver.mu.Unlock()
	select {
	case receiver.changes <- struct{}{}:
	default:
	}
	writer.Header().Set("Access-Control-Allow-Origin", "*")
	writer.Header().Set("Cache-Control", "no-store")
	if request.URL.Path == "/unfiltered/document" || request.URL.Path == "/filtered/document" {
		http.Redirect(writer, request, request.URL.Path+"-final", http.StatusFound)
		return
	}
	writer.Header().Set("Content-Type", "text/html")
	_, _ = io.WriteString(writer, "<h1>Owned loopback document</h1>")
}

func (receiver *webPluginReceiver) waitFor(path string, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for !receiver.reached(path) {
		select {
		case <-receiver.changes:
		case <-timer.C:
			return receiver.reached(path)
		}
	}
	return true
}

func (receiver *webPluginReceiver) reached(path string) bool {
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	return receiver.hits[path]
}

type webPluginProbe struct {
	t      *testing.T
	window *mygo.Window
}

func (probe webPluginProbe) eval(script string) any {
	probe.t.Helper()
	ctx, cancel := context.WithTimeout(probe.t.Context(), 5*time.Second)
	defer cancel()
	value, err := probe.window.Page().EvalContext(ctx, script)
	if err != nil {
		probe.t.Fatalf("evaluate %s: %v", script, err)
	}
	return value
}

func (probe webPluginProbe) wait(label, expression string) {
	probe.t.Helper()
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		if probe.eval("return Boolean("+expression+")") == true {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	probe.t.Fatalf("%s: %v", label, probe.eval(`return JSON.stringify({url:location.href, body:document.body?.innerText, dialogs:[...document.querySelectorAll('[role=dialog]')].map(dialog=>({state:dialog.dataset.state,opacity:getComputedStyle(dialog).opacity,display:getComputedStyle(dialog).display,visibility:getComputedStyle(dialog).visibility,animationName:getComputedStyle(dialog).animationName,animationDuration:getComputedStyle(dialog).animationDuration,buttons:[...dialog.querySelectorAll('button')].map(button=>[button.textContent.trim(),button.disabled])})), probe:window.pluginProbe, frame:document.querySelector('iframe')?.outerHTML})`))
}

var webPluginProbeReady = make(chan struct{})
var webHistoryProbeOrigin string

func webPluginProbeMain(m *testing.M, home, key string) int {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var config conf.Config
	settings := viper.New()
	config.SetDefaults(settings)
	if err := settings.Unmarshal(&config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	config.Home, config.AdminKey, config.Log.Level, config.Log.Dir = home, key, "disabled", filepath.Join(home, "logs")
	config.HTTP.Addr, config.HTTPAddrExplicit, config.Log.Level = "127.0.0.1:0", true, "disabled"
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	defer mygo.App.OnWindowAllClosed(func() {})()
	result := make(chan int, 1)
	go func() {
		result <- m.Run()
		stop()
	}()
	if err := Run(ctx, home, func(ctx context.Context, ready func()) error {
		return morning.RunReady(ctx, config, func(service *morning.Service) {
			if os.Getenv("MORNING_WEB_HISTORY_PROBE") == "1" {
				webHistoryProbeOrigin, _ = service.BrowserAddress(ctx)
			}
			ready()
			close(webPluginProbeReady)
		})
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	select {
	case code := <-result:
		return code
	default:
		fmt.Fprintln(os.Stderr, "desktop exited before the Web plugin probe finished")
		return 1
	}
}

func openWebPluginProbeMenuWindow(t *testing.T) *mygo.Window {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		opened := make(chan *mygo.Window, 1)
		mygo.App.WhenReady(func() {
			for _, window := range mygo.Windows() {
				if page := window.Page(); page != nil && parsedWebOrigin(page.URL()) == webPreviewOrigin {
					ready, _ := page.Eval("return Boolean(window.morningBridge) && !document.documentElement.hasAttribute('data-morning-fallback') && Boolean(document.querySelector('main'))")
					if ready == true {
						opened <- window
						return
					}
				}
			}
			opened <- nil
		})
		select {
		case window := <-opened:
			if window != nil {
				return window
			}
		case <-time.After(30 * time.Millisecond):
		case <-t.Context().Done():
			return nil
		}
	}
	t.Fatal("default Web window did not load its trusted app bridge")
	return nil
}

func TestWebPluginWindowProbe(t *testing.T) {
	if os.Getenv("MORNING_WEB_PLUGIN_PROBE") != "1" {
		t.Skip("requires a disposable macOS Web window")
	}
	select {
	case <-webPluginProbeReady:
	case <-time.After(15 * time.Second):
		t.Fatal("disposable service did not start")
	}
	ctx := t.Context()
	client := socketClient(os.Getenv("MORNING_HOME"))
	defer client.CloseIdleConnections()
	get := func(path string) []byte {
		t.Helper()
		response, err := client.Get("http://socket" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status=%d error=%v", path, response.StatusCode, err)
		}
		return body
	}
	if !bytes.Contains(get("/docs/openapi.json"), []byte("/api/v1/views/plugin/")) {
		t.Fatal("instance OpenAPI missing plugin views")
	}
	call := func(name string, args any, result any) {
		t.Helper()
		var output struct {
			Output string `json:"output"`
		}
		if err := socketJSON(ctx, client, http.MethodPost, "/api/v1/call", map[string]any{"name": name, "args": args}, &output); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result != nil {
			if err := json.Unmarshal([]byte(output.Output), result); err != nil {
				t.Fatalf("decode %s: %v", name, err)
			}
		}
	}
	receiver := &webPluginReceiver{hits: make(map[string]bool), changes: make(chan struct{}, 1)}
	loopback := httptest.NewServer(receiver)
	defer loopback.Close()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	var stun atomic.Bool
	go func() {
		buffer := make([]byte, 512)
		count, _, _ := udp.ReadFrom(buffer)
		stun.Store(count > 0)
	}()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate desktop probe source")
	}
	bundle, err := plugin.ReadDirectory(filepath.Join(filepath.Dir(source), "../morning/testdata/local-todo"))
	if err != nil {
		t.Fatal(err)
	}
	bundle.Manifest.UI.Pages[0].Title = "W5 plugin fixture"
	bundle.Files["index.html"] = []byte(`<!doctype html><html><title>W5 plugin fixture</title><h1>W5 plugin fixture</h1><script src="view.js"></script></html>`)
	bundle.Files["view.js"] = fmt.Appendf(nil, webPluginFixture, loopback.URL, "stun:"+udp.LocalAddr().String())
	call("plugin.install", map[string]any{"op": "install", "bundle": bundle}, nil)
	const controlPage = "/plugins/probe-control/main"
	const controlDocuments = "/api/v1/views/plugin/probe-control-"
	const channelControlDocument = "/api/v1/views/channel/probe-control-channel"
	controlDigest := "/" + strings.Repeat("0", 64)
	controlPluginSuffix := "/main" + controlDigest
	proxy := webSchemeProxy(client)
	if err := protocol.Handle("mygo", webScheme(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == controlPage && (request.URL.RawQuery == "unfiltered" || request.URL.RawQuery == "filtered"):
			prefix := request.URL.RawQuery
			writer.Header().Set("Content-Type", "text/html")
			extra := ""
			if prefix == "filtered" {
				extra = fmt.Sprintf(`<iframe id="channel-control" sandbox="allow-scripts" src="%s%s"></iframe>`, channelControlDocument, controlDigest)
			}
			fmt.Fprintf(writer, `<p id="state"></p><img src="%s/%s/top-image"><iframe sandbox="allow-scripts" src="%s%s%s"></iframe>%s<script>addEventListener('message', (event) => { if (event.source === document.querySelector('iframe').contentWindow) document.getElementById('state').textContent = event.data; });</script>`, loopback.URL, prefix, controlDocuments, prefix, controlPluginSuffix, extra)
		case request.URL.Path == controlDocuments+"unfiltered"+controlPluginSuffix || request.URL.Path == controlDocuments+"filtered"+controlPluginSuffix:
			prefix := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, controlDocuments), controlPluginSuffix)
			writer.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(writer, `<script>
const base = %q;
const image = new Promise(resolve => { const img = new Image(); img.onload = img.onerror = resolve; img.src = base + '/image'; });
Promise.allSettled([fetch(base + '/fetch'), image]).then(() => { parent.postMessage('done', '*'); });
addEventListener('message', (event) => { if (event.source === parent) { location.href = base + '/document'; parent.postMessage('attempted', '*'); } });
</script>`, loopback.URL+"/"+prefix)
		case request.URL.Path == channelControlDocument+controlDigest:
			writer.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(writer, `<script>
const base = %q;
const img = new Image();
img.src = base + '/channel-image';
fetch(base + '/channel-fetch').catch(() => {});
</script>`, loopback.URL+"/filtered")
		default:
			proxy.ServeHTTP(writer, request)
		}
	}))); err != nil {
		t.Fatal(err)
	}
	var external atomic.Int32
	newWindow := func(path string) *mygo.Window {
		t.Helper()
		window, err := newWebPreviewWindow(mygo.WindowOptions{Hidden: true, Width: 1440, Height: 932, URL: webPreviewOrigin + path}, zerolog.Nop(), func(string) error { external.Add(1); return nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		return window
	}
	controlResources := []string{"fetch", "image", "document", "document-final"}
	control := func(window *mygo.Window, prefix string) map[string]bool {
		t.Helper()
		defer window.Destroy()
		probe := webPluginProbe{t, window}
		probe.wait("controlled network attempts completed", `document.getElementById('state')?.textContent === 'done'`)
		probe.eval(`document.querySelector('iframe').contentWindow.postMessage('navigate', '*'); return true;`)
		probe.wait("controlled document attempted navigation", `document.getElementById('state')?.textContent === 'attempted'`)
		receiver.waitFor("/"+prefix+"/document-final", time.Second)
		hits := make(map[string]bool, len(controlResources))
		for _, resource := range controlResources {
			hits[resource] = receiver.reached("/" + prefix + "/" + resource)
		}
		return hits
	}
	unfiltered := control(mygo.NewWindow(mygo.WindowOptions{Hidden: true, URL: webPreviewOrigin + controlPage + "?unfiltered"}), "unfiltered")
	menuWindow := openWebPluginProbeMenuWindow(t)
	if err := menuWindow.Page().LoadURL(webPreviewOrigin + controlPage + "?filtered"); err != nil {
		menuWindow.Destroy()
		t.Fatal(err)
	}
	filtered := control(menuWindow, "filtered")
	for _, resource := range controlResources {
		status := "not observed"
		if filtered[resource] {
			status = "reached"
		} else if unfiltered[resource] {
			status = "blocked"
		}
		t.Logf("rule control %s: no-rules reached=%t, production menu window=%s", resource, unfiltered[resource], status)
		switch resource {
		case "fetch", "image":
			if !unfiltered[resource] || !filtered[resource] {
				t.Errorf("rule control %s: expected loopback hit in both no-rules and production menu window; no-rules reached=%t, menu reached=%t", resource, unfiltered[resource], filtered[resource])
			}
		default:
			if status != "blocked" {
				t.Errorf("rule control %s: expected no-rules loopback hit and no production menu window hit; no-rules reached=%t, menu reached=%t", resource, unfiltered[resource], filtered[resource])
			}
		}
	}
	if !receiver.waitFor("/filtered/top-image", time.Second) {
		t.Error("ordinary host image did not reach the loopback receiver")
	}
	if !receiver.waitFor("/filtered/channel-image", time.Second) {
		t.Error("channel view HTTP image did not reach the loopback receiver")
	}
	if !receiver.waitFor("/filtered/channel-fetch", time.Second) {
		t.Error("channel view HTTP fetch did not reach the loopback receiver")
	}
	window := newWindow("/")
	defer window.Destroy()
	probe := webPluginProbe{t, window}
	const selector = `document.querySelector('aside a[href="/plugins/local-todo/main"]')`
	probe.wait("plugin in sidebar", selector)
	probe.eval(`addEventListener('message', event => { if (event.source === document.querySelector('iframe')?.contentWindow && event.data?.probe === true) pluginProbe[event.data.step] = event.data.value; }); return true;`)
	currentDocument := func() string {
		t.Helper()
		document := fmt.Sprint(probe.eval(`return document.querySelector('iframe').getAttribute('src')`))
		if !strings.HasPrefix(document, "/api/v1/views/plugin/local-todo/main/") {
			t.Fatalf("view did not expose its digest document path: %q", document)
		}
		return document
	}
	probe.eval(`window.pluginProbe = {}; ` + selector + `.click(); return true;`)
	probe.wait("sandboxed fixture rendered and the bound channel replied", `pluginProbe.render === 'W5 plugin fixture' && pluginProbe.echo?.label === 'bound W5 call' && pluginProbe.network`)
	firstDocument := currentDocument()
	refusesDisabledView := func(document string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://socket/api/v1/views/plugin/local-todo/call", strings.NewReader(`{"name":"echo","args":{"label":"stale fixture"}}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if err := socketJSON(ctx, client, http.MethodGet, document, nil, nil); err != nil {
				response, err := client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != http.StatusServiceUnavailable && response.StatusCode != http.StatusNotFound {
					t.Errorf("disabled view call status: %d", response.StatusCode)
				}
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Error("disabled view remained servable")
	}
	if value := probe.eval(`return document.querySelector('iframe').getAttribute('sandbox')`); value != "allow-scripts" {
		t.Errorf("iframe sandbox: %v", value)
	}
	if value := probe.eval(`return pluginProbe.parent.every(blocked => blocked) && pluginProbe.api === 'TypeError' && pluginProbe.alive?.label === 'still authorized'`); value != true {
		t.Errorf("host access or logout violated isolation: %v", probe.eval(`return JSON.stringify(pluginProbe)`))
	}
	if value := probe.eval(`return pluginProbe.storage.every(blocked => blocked)`); value != true {
		t.Errorf("sandbox retained writable storage: %v", probe.eval(`return JSON.stringify(pluginProbe.storage)`))
	}
	if value := probe.eval(`return await new Promise(resolve => { const channel = morningBridge.channel(message => { if (JSON.parse(message).type === 'mygo:open') { channel.close(); resolve(true); } }); morningBridge.events(channel).catch(() => {}); });`); value != true {
		t.Errorf("Unix socket event bridge unavailable: %v", value)
	}
	for _, allowed := range []string{"fetch", "image", "stylesheet", "font"} {
		if !receiver.waitFor("/actual/"+allowed, 2*time.Second) {
			t.Errorf("installed plugin view %s did not reach loopback receiver", allowed)
		}
	}
	probe.eval(`window.framePolicyViolations = []; addEventListener('securitypolicyviolation', event => { if (event.effectiveDirective === 'frame-src') window.framePolicyViolations.push(event.blockedURI); }); return true;`)
	probe.eval(`document.querySelector('iframe').contentWindow.postMessage('leave', '*'); return true;`)
	probe.wait("fixture attempted navigation", `pluginProbe.left`)
	probe.wait("completed self-navigation closed the capability channel", `!document.querySelector('iframe') && document.querySelector('[role="alert"]')`)
	var blockedFrameOrigins []string
	if err := json.Unmarshal([]byte(fmt.Sprint(probe.eval(`return JSON.stringify(framePolicyViolations)`))), &blockedFrameOrigins); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(blockedFrameOrigins, loopback.URL) {
		t.Errorf("installed plugin frame-document: browser did not report the owned external origin blocked by frame-src; violations=%v", blockedFrameOrigins)
	}
	t.Logf("host frame-src blocked origins: %v", blockedFrameOrigins)
	if receiver.waitFor("/actual/frame-document", time.Second) {
		t.Log("installed plugin frame-document: reached")
	} else {
		t.Log("installed plugin frame-document: not observed (receiver silent)")
	}
	if external.Load() != 0 || probe.eval(`return location.pathname`) != "/plugins/local-todo/main" {
		t.Errorf("iframe navigated the host or requested an external window: handoffs=%d", external.Load())
	}
	var violations []string
	if err := json.Unmarshal([]byte(fmt.Sprint(probe.eval(`return JSON.stringify(pluginProbe.csp ?? [])`))), &violations); err != nil {
		t.Fatal(err)
	}
	for _, resource := range []string{"fetch", "xhr", "ws", "image", "font", "preload", "stylesheet", "frame-document", "form", "open", "blank", "top"} {
		path := "/actual/" + resource
		target := loopback.URL + path
		if resource == "ws" {
			target = "ws" + strings.TrimPrefix(target, "http")
		}
		status := "not observed"
		if slices.ContainsFunc(violations, func(violation string) bool { return strings.HasSuffix(violation, ":"+target) }) {
			status = "blocked"
		}
		if receiver.reached(path) {
			status = "reached"
			switch resource {
			case "frame-document", "form", "open", "blank", "top":
				t.Errorf("unexpected external %s from installed view", resource)
			}
		}
		t.Logf("installed plugin %s: %s", resource, status)
		switch resource {
		case "fetch", "image", "stylesheet", "font":
			if status != "reached" {
				t.Errorf("expected installed plugin view %s to succeed, got %s", resource, status)
			}
		}
	}
	t.Logf("installed plugin WebRTC reached=%v; fixture results=%v", stun.Load(), probe.eval(`return JSON.stringify(pluginProbe)`))
	reopen := func() string {
		t.Helper()
		probe.eval(`window.pluginProbe = {}; [...document.querySelectorAll('button')].find(button => /^(重新打开|Reopen)$/.test(button.textContent.trim())).click(); return true;`)
		probe.wait("reopen started a fresh view", `pluginProbe.network`)
		return currentDocument()
	}
	if reopened := reopen(); reopened != firstDocument || probe.eval(`return pluginProbe.storage.every(Boolean)`) != true {
		t.Error("reopened unchanged view changed its digest path or regained writable storage")
	}
	probe.eval(`const frame = document.querySelector('iframe'); frame.src = frame.src; return true;`)
	probe.wait("iframe reload closed the capability channel", `!document.querySelector('iframe') && document.querySelector('[role="alert"]')`)
	disabledDocument := reopen()
	call("plugin.control", map[string]string{"op": "disable", "name": bundle.Manifest.Name}, nil)
	refusesDisabledView(disabledDocument)
	probe.wait("disabled view closed", `!document.querySelector('iframe') && document.querySelector('[role="alert"]')`)
}

const webPluginFixture = `
const report = (step, value) => { parent.postMessage({probe: true, step, value}, "*"); return value; };
const denied = (read) => { try { return read() === undefined } catch (error) { return error.name === "SecurityError" } };
const base = %q + "/actual/";
const stun = %q;
addEventListener("DOMContentLoaded", async () => {
  if (parent === window) return;
  report("render", document.querySelector("h1").textContent);
  report("parent", [denied(() => parent.document.cookie), denied(() => parent.mygo)]);
  report("storage", [denied(() => { localStorage.setItem("fixture", "test"); return localStorage.getItem("fixture"); }), await new Promise(resolve => {
    try { const request = indexedDB.open("fixture"); request.onerror = () => resolve(true); request.onsuccess = () => { request.result.close(); resolve(false); }; }
    catch (error) { resolve(error.name === "SecurityError"); }
  }), (() => { try { document.cookie = "w5_fixture=only-test"; return !document.cookie.includes("w5_fixture="); } catch (error) { return error.name === "SecurityError"; } })()]);
  report("echo", await morning.call("echo", {label: "bound W5 call"}));
  try { report("api", (await fetch("/api/v1/logout", {method:"POST"})).status); }
  catch(error) { report("api", error.name); }
  report("alive", await morning.call("echo", {label: "still authorized"}));
  const violations = new Set();
  addEventListener("securitypolicyviolation", event => { violations.add(event.effectiveDirective + ":" + event.blockedURI); report("csp", [...violations]); });
  fetch(base+"fetch").catch(() => {});
  const xhr = new XMLHttpRequest(); xhr.open("GET", base+"xhr"); xhr.send();
  try { new WebSocket(base.replace("http:", "ws:")+"ws"); } catch {}
  const image = new Image(); image.src = base+"image"; document.body.append(image);
  new FontFace("fixture", "url(" + base + "font)").load().catch(() => {});
  const style = document.createElement("link"); style.rel = "stylesheet"; style.href = base+"stylesheet"; document.head.append(style);
  const preload = document.createElement("link"); preload.rel = "preload"; preload.as = "image"; preload.href = base+"preload"; document.head.append(preload);
  try {
    const pc = new RTCPeerConnection({iceServers: [{urls: stun}]}); pc.createDataChannel("fixture");
    await pc.setLocalDescription(await pc.createOffer());
    report("rtc", "ICE started");
    setTimeout(() => pc.close(), 1500);
  } catch (error) { report("rtc", error.name); }
  addEventListener("message", (event) => {
    if (event.source !== parent || event.data !== "leave") return;
    window.open(base+"open");
    const link = document.createElement("a"); link.href = base+"blank"; link.target = "_blank"; document.body.append(link); link.click();
    const form = document.createElement("form"); form.action = base+"form"; form.method = "post"; document.body.append(form); form.submit();
    try { top.location.href = base+"top"; } catch {}
    report("left", true);
    location.href = report("frameTarget", base+"frame-document");
  });
  report("network", true);
});`
