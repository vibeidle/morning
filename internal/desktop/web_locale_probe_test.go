package desktop

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

func TestWebLocaleWindowProbe(t *testing.T) {
	if os.Getenv("MORNING_WEB_LOCALE_PROBE") != "1" {
		t.Skip("requires a disposable macOS Web window")
	}
	select {
	case <-webPluginProbeReady:
	case <-time.After(15 * time.Second):
		t.Fatal("disposable service did not start")
	}
	probe := webPluginProbe{t: t, window: openWebPluginProbeMenuWindow(t)}
	t.Cleanup(probe.window.Close)
	probe.wait("console loaded", `document.querySelector('main')`)
	locale := mygo.App.Locale()
	if expected := os.Getenv("MYGO_LOCALE"); (expected == "en" || expected == "zh-Hans") && locale != expected {
		t.Fatalf("launched app locale = %q, want %q", locale, expected)
	}
	if expected := os.Getenv("MORNING_WEB_LOCALE_EXPECT_CHOSEN"); expected != "" && mygo.App.ChosenLocale() != expected {
		t.Fatalf("saved app locale did not survive relaunch: want %q, got %q", expected, mygo.App.ChosenLocale())
	}
	t.Logf("locale=%q chosen=%q page=%s", locale, mygo.App.ChosenLocale(), probe.eval(`return JSON.stringify({mygo:mygo.locale, languages:navigator.languages, lang:document.documentElement.lang, buttons:[...document.querySelectorAll('button')].map(button=>button.innerText||button.getAttribute('aria-label'))})`))
	label := "Settings"
	wantTag := "en"
	if locale == "zh-Hans" {
		label = "设置"
		wantTag = "zh-CN"
	}
	if !webLocaleHasButton(probe, label) {
		t.Errorf("Web settings label does not match the app locale: want %q", label)
	}
	probe.eval(`([...document.querySelectorAll('button')].find(button=>button.getAttribute('aria-label')===` + strconv.Quote(label) + `))?.click(); return true`)
	probe.wait("Settings language control", `Boolean([...document.querySelectorAll('select, button')].find(control=>["Language","语言","Change interface language","更改界面语言"].includes(control.getAttribute("aria-label")||control.title)))`)
	if gotTag := probe.eval(`return document.documentElement.lang`); gotTag != wantTag {
		t.Errorf("document language does not match the app locale: want %q, got %v", wantTag, gotTag)
	}
	directory := os.Getenv("MORNING_WEB_LOCALE_SHOTS")
	if directory != "" {
		if err := os.MkdirAll(directory, 0755); err != nil {
			t.Fatal(err)
		}
	}
	routes := []struct {
		name, path, english, chinese string
	}{
		{name: "home", path: "/assistant", english: "Talk to morning", chinese: "跟 morning 聊聊"},
		{name: "channels", path: "/channels", english: "No Channels yet", chinese: "暂无接入账号"},
		{name: "chat", path: "/chat", english: "No chat accounts connected", chinese: "还没有连接聊天账号"},
	}
	for _, route := range routes {
		wantText := route.english
		if locale == "zh-Hans" {
			wantText = route.chinese
		}
		probe.eval(`if(location.pathname!==` + strconv.Quote(route.path) + `) location.assign(` + strconv.Quote(route.path) + `)`)
		probe.wait(route.name+" ("+locale+")", `location.pathname===`+strconv.Quote(route.path)+` && document.querySelector('main')?.innerText.includes(`+strconv.Quote(wantText)+`)`)
		if directory != "" {
			probe.eval(`document.documentElement.classList.remove("dark")`)
			data, err := probe.window.CapturePage()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "app-"+route.name+"-light-"+locale+".png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if directory != "" {
		probe.eval(`document.documentElement.classList.add("dark")`)
		data, err := probe.window.CapturePage()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "app-chat-dark-"+locale+".png"), data, 0600); err != nil {
			t.Fatal(err)
		}
		for _, screen := range []struct {
			path  string
			label string
			name  string
		}{
			{path: "/admin/system", label: map[bool]string{true: "通用", false: "General"}[locale == "zh-Hans"], name: "system"},
			{path: "/ai/models", label: map[bool]string{true: "模型", false: "Models"}[locale == "zh-Hans"], name: "models"},
		} {
			probe.eval(`history.pushState({}, "", ` + strconv.Quote(screen.path) + `); window.dispatchEvent(new PopStateEvent("popstate")); return true`)
			probe.wait("owned screen title matched app locale", `document.querySelector('main h1')?.textContent===`+strconv.Quote(screen.label))
			probe.eval(`localStorage.setItem("morning-theme", "light"); document.documentElement.style.colorScheme="light"; document.documentElement.classList.remove("dark"); return true`)
			data, err := probe.window.CapturePage()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "app-light-"+locale+"-"+screen.name+".png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, theme := range []string{"light", "dark"} {
			_, err := probe.window.Page().EvalContext(t.Context(), `localStorage.setItem("morning-theme", `+strconv.Quote(theme)+`); document.documentElement.style.colorScheme=`+strconv.Quote(theme)+`; document.documentElement.classList.toggle("dark", `+strconv.FormatBool(theme == "dark")+`)`)
			if err != nil {
				t.Fatal(err)
			}
			data, err := probe.window.CapturePage()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "app-"+theme+"-"+locale+".png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func webLocaleHasButton(probe webPluginProbe, label string) bool {
	return probe.eval(`return [...document.querySelectorAll('button')].some(button=>button.getAttribute('aria-label')===`+strconv.Quote(label)+` || button.innerText.trim().startsWith(`+strconv.Quote(label)+`))`) == true
}

func TestSupportedWebLocale(t *testing.T) {
	for _, tag := range []string{"", "en", "zh-Hans"} {
		if !supportedWebLocale(tag) {
			t.Errorf("supported locale %q was rejected", tag)
		}
	}
	for _, tag := range []string{"fr", "zh", "ZH-hans", "en-US"} {
		if supportedWebLocale(tag) {
			t.Errorf("unsupported locale %q was accepted", tag)
		}
	}
}
