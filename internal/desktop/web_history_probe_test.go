package desktop

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"github.com/vibeidle/morning/internal/desktop/locales"
)

const webHistoryProbeKey = "1015-ephemeral-history-fixture"

func TestWebHistoryWindowProbe(t *testing.T) {
	if os.Getenv("MORNING_WEB_HISTORY_PROBE") != "1" {
		t.Skip("requires a disposable macOS Web window")
	}
	select {
	case <-webPluginProbeReady:
	case <-time.After(15 * time.Second):
		t.Fatal("disposable service did not start")
	}
	origin := strings.TrimSuffix(webHistoryProbeOrigin, "/")
	locale := mygo.App.Locale()
	labels := loadWebProbeLabels(t, locale)
	home := os.Getenv("MORNING_HOME")
	ready, err := json.Marshal(map[string]string{"origin": origin})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "native-ready.json"), ready, 0600); err != nil {
		t.Fatal(err)
	}
	specRequest, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/docs/openapi.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Do(specRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	spec, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 || !strings.Contains(string(spec), `"/api/v1/workspace/files"`) || !strings.Contains(string(spec), `"/api/v1/workspace/tables"`) {
		t.Fatalf("instance OpenAPI missing Library: %v status=%d", err, response.StatusCode)
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate history probe source")
	}
	tempRoot, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	relativeHome, err := filepath.Rel(tempRoot, home)
	if err != nil {
		t.Fatal(err)
	}
	seed := exec.CommandContext(t.Context(), "python3.14", filepath.Join(filepath.Dir(source), "../../scripts/testdata/plain_library.py"))
	seed.Env = append(os.Environ(), "MORNING_HOME="+filepath.Join("/tmp", relativeHome), "SHELL_BASE_URL="+origin, "E2E_ADMIN_KEY="+webHistoryProbeKey)
	if output, err := seed.CombinedOutput(); err != nil {
		t.Fatalf("seed Library: %v\n%s", err, output)
	} else {
		t.Logf("Library seeded through public API: %s", strings.TrimSpace(string(output)))
	}
	window := openWebPluginProbeMenuWindow(t)
	if window == nil {
		t.Fatal("Web menu action did not focus a window")
	}
	defer window.Close()
	probe := webPluginProbe{t, window}
	if err := window.Page().LoadURL(webPreviewOrigin + "/workspace"); err != nil {
		t.Fatal(err)
	}
	rowAction := fmt.Sprintf(`document.querySelector(%q)`, fmt.Sprintf(`button[aria-label^=%q]`, labels.RowMenu+" "))
	fullPage := webProbeFindText("button", labels.FullPage)
	assertPageHeader := func(title string) {
		t.Helper()
		probe.wait("one page header, title and zero visible history buttons for "+title, fmt.Sprintf(`(() => {
			const headings = document.querySelectorAll('h1:not([contenteditable] *)');
			const labels = buttons().map(([label]) => label);
			return document.querySelectorAll('header[role=region]').length === 1 && headings.length === 1 && headings[0].textContent.trim() === %q &&
				!labels.some(label => /^(Back|Forward|后退|前进)$/.test(label));
		})()`, title))
	}
	probe.wait("Library route and header", `location.pathname === '/workspace' && document.querySelector('header[role=region]') && `+webProbeByLabel("aside", labels.Library))
	probe.eval(`window.clickText = (selector, text) => [...document.querySelectorAll(selector)].find(element => element.textContent.trim() === text).click(); window.crumb = () => document.querySelector('header [aria-current=page]')?.textContent.trim(); window.buttons = () => [...document.querySelectorAll('header button[aria-label]')].map(button => [button.getAttribute('aria-label'), button.disabled]); return true;`)
	menu := func() string {
		var items []string
		for _, root := range mygo.App.Menu().Items() {
			for _, item := range root.Submenu {
				items = append(items, fmt.Sprintf("%s/%s:%s:%v", root.Label, item.Label, item.Accelerator, item.IsEnabled()))
			}
		}
		return strings.Join(items, ", ")
	}
	goItem := func(index int) *mygo.MenuItem {
		for _, root := range mygo.App.Menu().Items() {
			if root.Label == locales.In(mygo.App.Locale()).WebWindowGo() && len(root.Submenu) > index {
				return root.Submenu[index]
			}
		}
		return nil
	}
	goMenus := 0
	for _, root := range mygo.App.Menu().Items() {
		if root.Label == locales.In(mygo.App.Locale()).WebWindowGo() {
			goMenus++
		}
	}
	if goMenus != 1 {
		t.Fatalf("Web window has %d Go menus, want one", goMenus)
	}
	t.Run("HistoryState rejects foreign main frame and child frames lack bridge", func(t *testing.T) {
		t.Setenv("MYGO_ENV", "production")
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(writer, `<!doctype html><p id="result">pending</p><script>
const callHistory = () => typeof window.mygo?.call === 'function' ? window.mygo.call('WebBridge.HistoryState', true, false).then(() => 'accepted', error => 'refused: ' + error) : Promise.resolve('refused: bridge unavailable');
callHistory().then(result => { document.getElementById('result').textContent = result; });
</script><iframe id="same-origin" srcdoc="&lt;p&gt;same origin&lt;/p&gt;"></iframe><iframe id="plugin" sandbox="allow-scripts" srcdoc="&lt;script&gt;parent.postMessage({id:'plugin',result:typeof window.mygo === 'undefined' ? 'refused: bridge unavailable' : 'bridge exposed'},'*');&lt;/script&gt;"></iframe><p id="plugin-result"></p><script>addEventListener('message',event=>{if(event.data.id==='plugin')document.getElementById('plugin-result').textContent=event.data.result});</script>`)
		}))
		defer server.Close()
		for _, sample := range []struct {
			name, message  string
			trustedOrigins []string
		}{
			{"runtime", "this page is not allowed to call Go methods (see PageOptions.TrustedOrigins)", []string{webPreviewOrigin}},
			{"method", "not a trusted Web window", []string{server.URL}},
		} {
			t.Run(sample.name, func(t *testing.T) {
				foreign := mygo.NewWindow(mygo.WindowOptions{Hidden: true, URL: server.URL, Page: mygo.PageOptions{TrustedOrigins: sample.trustedOrigins}})
				defer foreign.Destroy()
				probe := webPluginProbe{t, foreign}
				probe.wait("foreign main frame attempted HistoryState", `document.querySelector('#result')?.textContent !== 'pending' && document.querySelector('#plugin-result')?.textContent`)
				result := fmt.Sprint(probe.eval(`return JSON.stringify({origin:location.origin,main:document.querySelector('#result').textContent,sameFrameBridge:typeof document.querySelector('#same-origin').contentWindow.mygo,pluginFrame:document.querySelector('#plugin-result').textContent})`))
				want := fmt.Sprintf(`"main":%q`, "refused: CallError: "+sample.message)
				if !strings.Contains(result, want) || !strings.Contains(result, `"sameFrameBridge":"undefined"`) || !strings.Contains(result, `"pluginFrame":"refused: bridge unavailable"`) {
					t.Fatalf("foreign or frame HistoryState call was not refused: %s", result)
				}
			})
		}
	})
	t.Log("launch", probe.eval(`return JSON.stringify(buttons())`), menu())
	if item := goItem(0); item == nil || item.IsEnabled() {
		t.Fatal("Go → Back is enabled on the first page")
	}
	if item := goItem(1); item == nil || item.IsEnabled() {
		t.Fatal("Go → Forward is enabled on the first page")
	}
	probe.wait("Library tree", webProbeFindText("[role=treeitem]", "巡检清单"))
	if out := probe.eval(`return JSON.stringify({title:document.title, body:document.body.innerText, links:[...document.querySelectorAll('a,button')].map(item=>item.textContent.trim()+"|"+item.getAttribute('aria-label')).slice(0,30)})`); !strings.Contains(fmt.Sprint(out), "巡检清单") {
		t.Fatalf("Library links unavailable: %v", out)
	}
	library := fmt.Sprint(probe.eval(`return location.href`))
	probe.eval(`clickText('button', '巡检清单'); return true;`)
	probe.wait("document Saved", fmt.Sprintf(`new URL(location.href).searchParams.has('nodeID') && crumb() === '巡检清单' && document.querySelector('header [aria-live]')?.textContent === %q`, labels.Saved))
	assertPageHeader("巡检清单")
	document := fmt.Sprint(probe.eval(`return location.href`))
	t.Log("document", probe.eval(`return JSON.stringify(buttons())`))
	if out := os.Getenv("WEB_WINDOW_PROBE_OUT"); out != "" {
		envLocale := os.Getenv("MYGO_LOCALE")
		if envLocale == "" {
			t.Fatal("set MYGO_LOCALE (en or zh-Hans) for disposable screenshots without persisting app locale changes")
		}
		if envLocale != locale {
			t.Fatalf("MYGO_LOCALE=%q resolved to %q; run once per language (en and zh-Hans)", envLocale, locale)
		}
		filename := "en-US"
		if locale == "zh-Hans" {
			filename = "zh-CN"
		}
		for _, theme := range []string{"light", "dark"} {
			probe.eval(fmt.Sprintf(`localStorage.setItem('morning-theme',%q); document.documentElement.classList.toggle('dark',%t); return true;`, theme, theme == "dark"))
			png, err := window.CapturePage()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, filename+"-"+theme+".png"), png, 0600); err != nil {
				t.Fatal(err)
			}
		}
		probe.eval(`localStorage.setItem('morning-theme','light'); document.documentElement.classList.remove('dark'); return true;`)
	}
	probe.eval(`clickText('button', '设备巡检'); return true;`)
	probe.wait("table", `new URL(location.href).searchParams.has('nodeID') && crumb() === '设备巡检' && `+rowAction)
	assertPageHeader("设备巡检")
	table := fmt.Sprint(probe.eval(`return location.href`))
	probe.eval(rowAction + `.click(); return true;`)
	probe.wait("row menu", `document.querySelector('[role=menuitem]')`)
	probe.eval(`document.querySelector('[role=menuitem]').click(); return true;`)
	fullPageAction := fullPage + fmt.Sprintf(` ?? [...document.querySelectorAll('button')].find(button => button.getAttribute('aria-label')?.includes(%q))`, labels.FullPage)
	probe.wait("full page button", fullPageAction)
	probe.eval(`(` + fullPageAction + `).click(); return true;`)
	probe.wait("row page", `new URLSearchParams(location.search).has('row') && crumb() === '北楼换气机'`)
	assertPageHeader("北楼换气机")
	row := fmt.Sprint(probe.eval(`return location.href`))
	t.Log("last", probe.eval(`return JSON.stringify({buttons:buttons(), state:history.state})`), menu(), probe.eval(`return typeof navigation`))
	if item := goItem(0); item == nil || !item.IsEnabled() {
		t.Fatal("Go → Back is not enabled at the row page")
	}
	if result := probe.eval(`return window.mygo.call("WebBridge.HistoryState", true, false).then(() => "ok", error => String(error))`); result != "ok" {
		t.Fatalf("history bridge rejected trusted main-frame state: %v", result)
	}
	clickGo := func(t *testing.T, index int) {
		t.Helper()
		if item := goItem(index); item == nil || !item.IsEnabled() {
			t.Fatalf("Go action %d unavailable: %s", index, menu())
		} else {
			item.Click(item, window)
		}
	}
	waitURL := func(probe webPluginProbe, label, url string) {
		probe.t.Helper()
		probe.wait(label, fmt.Sprintf(`location.href === %q`, url))
	}
	assertControls := func(probe webPluginProbe, back, forward bool) {
		probe.t.Helper()
		for index, enabled := range []bool{back, forward} {
			for deadline := time.Now().Add(5 * time.Second); ; {
				if item := goItem(index); item != nil && item.IsEnabled() == enabled {
					break
				}
				if time.Now().After(deadline) {
					probe.t.Errorf("Go history item %d enabled=%t: %s", index, enabled, menu())
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
	clickGo(t, 0)
	waitURL(probe, "Go → Back returns to table", table)
	assertControls(probe, true, true)
	clickGo(t, 0)
	waitURL(probe, "Go → Back returns to document", document)
	assertControls(probe, true, true)
	clickGo(t, 0)
	waitURL(probe, "Go → Back returns to Library", library)
	assertControls(probe, false, true)
	clickGo(t, 1)
	waitURL(probe, "Go → Forward returns to document", document)
	clickGo(t, 1)
	waitURL(probe, "Go → Forward returns to table", table)
	clickGo(t, 1)
	waitURL(probe, "Go → Forward restores row page", row)
	assertControls(probe, true, false)
	t.Run("reload preserves reachable history", func(t *testing.T) {
		probe := webPluginProbe{t, window}
		clickGo(t, 0)
		waitURL(probe, "Back returns to table before reload", table)
		clickGo(t, 0)
		waitURL(probe, "Back returns to document before reload", document)
		assertControls(probe, true, true)
		window.Page().Reload()
		probe.wait("reloaded document", fmt.Sprintf(`location.href === %q && !window.buttons && document.querySelector('header[role=region]')`, document))
		t.Log("reloaded history", probe.eval(`return JSON.stringify({length:history.length,state:history.state,back:navigation?.canGoBack,forward:navigation?.canGoForward,entries:navigation?.entries().map(entry => entry.url)})`))
		assertControls(probe, true, true)
		clickGo(t, 1)
		waitURL(probe, "Go → Forward reaches table after reload", table)
		assertControls(probe, true, true)
	})
	t.Run("new page replaces the forward branch", func(t *testing.T) {
		probe := webPluginProbe{t, window}
		probe.eval(`window.clickText = (selector, text) => [...document.querySelectorAll(selector)].find(element => element.textContent.trim() === text).click(); return true;`)
		waitURL(probe, "branch starts at table", table)
		probe.wait("branch table row action", rowAction)
		probe.eval(rowAction + `.click(); return true;`)
		probe.wait("row actions menu", `document.querySelector('[role=menuitem]')`)
		probe.eval(`document.querySelector('[role=menuitem]').click(); return true;`)
		probe.wait("full-page row action", fullPage)
		probe.eval(fullPage + `.click(); return true;`)
		probe.wait("Forward reaches existing row", `new URLSearchParams(location.search).has('row')`)
		row = fmt.Sprint(probe.eval(`return location.href`))
		clickGo(t, 0)
		waitURL(probe, "first Back returns to table", table)
		clickGo(t, 0)
		waitURL(probe, "second Back reaches document", document)
		assertControls(probe, true, true)
		probe.eval(`clickText('button', '设备巡检'); return true;`)
		waitURL(probe, "open a new table entry from the middle of history", table)
		assertControls(probe, true, false)
		clickGo(t, 0)
		waitURL(probe, "Back reaches document without a duplicate entry", document)
		clickGo(t, 0)
		waitURL(probe, "Back reaches Library without a duplicate entry", library)
		assertControls(probe, false, true)
		clickGo(t, 1)
		waitURL(probe, "Forward reaches document on new branch", document)
		clickGo(t, 1)
		waitURL(probe, "Forward reaches new table entry on branch", table)
		assertControls(probe, true, false)
	})
	keepEditing := webProbeFindText("[role=alertdialog] button", labels.KeepEditing)
	discard := webProbeFindText("[role=alertdialog] button", labels.Discard)
	t.Run("table drafts survive Go history blockers", func(t *testing.T) {
		probe := webPluginProbe{t, window}
		waitURL(probe, "table available for draft", table)
		probe.wait("Go-menu draft table", `document.querySelector('[role=gridcell][aria-label^="设备 · "]')`)
		probe.eval(`document.querySelector('[role=gridcell][aria-label^="设备 · "]').dispatchEvent(new MouseEvent('dblclick',{bubbles:true})); return true;`)
		probe.wait("Go-menu device editor", `document.querySelector('textarea[aria-label="设备"],input[aria-label="设备"]')`)
		probe.eval(`const editor=document.querySelector('textarea[aria-label="设备"],input[aria-label="设备"]'); Object.getOwnPropertyDescriptor(Object.getPrototypeOf(editor),'value').set.call(editor,'history draft from Go menu'); editor.dispatchEvent(new Event('input',{bubbles:true})); return true;`)
		clickGo(t, 0)
		probe.wait("Go-menu draft guard", `document.querySelector('[role=alertdialog]')`)
		probe.eval(keepEditing + `.click(); return true;`)
		probe.wait("Go-menu keep editing retains draft", `!document.querySelector('[role=alertdialog]') && document.querySelector('textarea[aria-label="设备"],input[aria-label="设备"]')?.value === 'history draft from Go menu'`)
		clickGo(t, 0)
		probe.wait("Go-menu discard guard", `document.querySelector('[role=alertdialog]')`)
		probe.eval(discard + `.click(); return true;`)
		waitURL(probe, "Go-menu discard leaves the table", document)
	})
	t.Run("document drafts survive Go history controls", func(t *testing.T) {
		probe := webPluginProbe{t, window}
		messages := locales.In(locale)
		for _, control := range []struct {
			name string
			back func()
		}{
			{"Go → Back", func() { invokeWebHistoryMenu(t, messages.WebWindowGo(), messages.WebWindowBack(), "[", false) }},
		} {
			waitURL(probe, "document available for "+control.name, document)
			probe.wait("document visual editor", `document.querySelector('[contenteditable=true][aria-label]')`)
			probe.eval(`const editor=document.querySelector('[contenteditable=true][aria-label]'); editor.focus(); const selection=getSelection(); selection.selectAllChildren(editor); selection.collapseToEnd(); return document.execCommand('insertText',false,' app-window unsaved document draft');`)
			probe.wait("draft text entered", `document.querySelector('[contenteditable=true][aria-label]')?.textContent.includes('app-window unsaved document draft')`)
			saving := fmt.Sprintf(`document.querySelector('[aria-live]')?.textContent.trim() === %q`, labels.Saving)
			probe.wait("document editor reports the unsaved change", saving)
			control.back()
			activeDialog := ` [...document.querySelectorAll('[role=dialog]')].find(dialog=>dialog.getClientRects().length && getComputedStyle(dialog).visibility!=='hidden')`
			probe.wait(control.name+" asks before leaving document", fmt.Sprintf(`(%s)?.innerText.includes(%q)`, activeDialog, labels.KeepEditing))
			probe.eval(fmt.Sprintf(`const dialog=%s; const button=[...dialog.querySelectorAll('button')].find(button=>button.textContent.trim()===%q); if (!button) throw new Error('visible dialog has no Keep editing button: '+dialog.innerText); button.click(); return true;`, activeDialog, labels.KeepEditing))
			probe.wait(control.name+" keep editing preserves document draft", fmt.Sprintf(`location.href === %q && !(`+activeDialog+`) && document.querySelector('[contenteditable=true][aria-label]')?.textContent.includes('app-window unsaved document draft')`, document))
			probe.eval(`const editor=document.querySelector('[contenteditable=true][aria-label]'); editor.textContent += ' discard-test draft'; editor.dispatchEvent(new InputEvent('input',{bubbles:true,inputType:'insertText',data:' discard-test draft'})); return true;`)
			probe.wait("document editor reports the discard draft", saving)
			control.back()
			probe.wait(control.name+" asks before discarding document", fmt.Sprintf(`(%s)?.innerText.includes(%q)`, activeDialog, labels.Discard))
			probe.eval(fmt.Sprintf(`const dialog=%s; const button=[...dialog.querySelectorAll('button')].find(button=>button.textContent.trim()===%q); if (!button) throw new Error('visible dialog has no Discard button: '+dialog.innerText); button.click(); return true;`, activeDialog, labels.Discard))
			waitURL(probe, control.name+" discard leaves document", library)
			clickGo(t, 1)
		}
	})
}
