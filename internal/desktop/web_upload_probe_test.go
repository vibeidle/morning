package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/protocol"
	"github.com/google/uuid"
	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

type webUploadProbeBridge struct {
	*WebBridge
	mu   sync.Mutex
	next string
}

func (bridge *webUploadProbeBridge) ChooseFiles(ctx context.Context) (WebUploadSelection, error) {
	window, _, err := webUploadCaller(ctx)
	if err != nil {
		return WebUploadSelection{}, err
	}
	bridge.mu.Lock()
	path := bridge.next
	bridge.next = ""
	bridge.mu.Unlock()
	return bridge.issueWebSelection(ctx, window.ID(), []string{path})
}

type webUploadProbeRecord struct {
	name     string
	size     int64
	hash     string
	status   int
	canceled bool
}

type webUploadProbeReader struct {
	io.ReadCloser
	ctx  context.Context
	hash io.Writer
	size int64
	slow bool
	held bool
}

func (reader *webUploadProbeReader) Read(buffer []byte) (int, error) {
	if reader.slow && !reader.held && reader.size >= 9<<20 {
		reader.held = true
		timer := time.NewTimer(650 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-reader.ctx.Done():
			return 0, reader.ctx.Err()
		}
	}
	count, err := reader.ReadCloser.Read(buffer)
	reader.size += int64(count)
	_, _ = reader.hash.Write(buffer[:count])
	return count, err
}

func TestWebUploadWindowProbe(t *testing.T) {
	if os.Getenv("MORNING_WEB_UPLOAD_PROBE") != "1" {
		t.Skip("requires disposable macOS Web-window probe")
	}
	defer mygo.App.OnWindowAllClosed(func() {})()
	home := os.Getenv("MORNING_HOME")
	startLocale := mygo.App.Locale()
	out := os.Getenv("WEB_WINDOW_PROBE_OUT")
	if out == "" {
		t.Fatal("WEB_WINDOW_PROBE_OUT is required")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var config conf.Config
	settings := viper.New()
	config.SetDefaults(settings)
	if err := settings.Unmarshal(&config); err != nil {
		t.Fatal(err)
	}
	config.Home, config.AdminKey, config.Log.Level, config.Log.Dir = home, "985-ephemeral-upload-fixture", "disabled", filepath.Join(home, "logs")
	config.HTTP.Addr, config.HTTPAddrExplicit, config.Log.Level = "127.0.0.1:0", true, "disabled"
	ready, done := make(chan *morning.Service, 1), make(chan error, 1)
	go func() { done <- morning.RunReady(ctx, config, func(service *morning.Service) { ready <- service }) }()
	var service *morning.Service
	select {
	case service = <-ready:
	case err := <-done:
		t.Fatalf("start disposable service: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("disposable service did not start")
	}
	defer func() { stop(); <-done }()
	origin, err := service.BrowserAddress(ctx)
	if err != nil {
		t.Fatal(err)
	}
	origin = strings.TrimSuffix(origin, "/")
	client := socketClient(home)
	defer client.CloseIdleConnections()
	get := func(path string) []byte {
		t.Helper()
		response, err := client.Get("http://socket" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("GET %s: status=%d error=%v", path, response.StatusCode, err)
		}
		return body
	}
	if !bytes.Contains(get("/docs/openapi.json"), []byte("/api/v1/fileaction/upload")) {
		t.Fatal("instance OpenAPI missing file upload")
	}
	modelRequests := make(chan []byte, 8)
	model := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if request.URL.Path != "/responses" || err != nil {
			http.Error(writer, "unexpected fixture model request", http.StatusBadRequest)
			return
		}
		modelRequests <- body
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(writer, "data: "+`{"type":"response.completed","response":{"id":"w4-model-reply","status":"completed","output":[{"id":"w4-message","type":"message","role":"assistant","content":[{"type":"output_text","text":"Synthetic W4 model reply."}]}]}}`+"\n\n")
	}))
	defer model.Close()
	jsonCall := func(method, path string, body, result any) {
		t.Helper()
		if err := socketJSON(ctx, client, method, path, body, result); err != nil {
			t.Fatal(err)
		}
	}
	jsonCall("PUT", "/api/v1/morning", map[string]string{"name": "W4 disposable fixture"}, nil)
	jsonCall("POST", "/api/v1/modelproviders", map[string]any{"id": "probe985", "preset": "custom-responses", "baseURL": model.URL, "models": []any{map[string]any{"modelID": "test", "kind": "llm", "contextWindow": 65536, "streaming": true, "toolCalling": true, "inputModalities": []string{"text", "image"}}}}, nil)
	jsonCall("PUT", "/api/v1/chat/config", map[string]any{"modelID": "probe985/test", "maxSteps": 3, "timeoutSeconds": 20}, nil)
	createDoc := func(name string) string {
		t.Helper()
		requestID, err := uuid.NewV7()
		if err != nil {
			t.Fatal(err)
		}
		patch := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add File: /%s.md\n+Synthetic W4 document\n*** End Patch\n", requestID, name)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://socket/api/v1/library/files/apply-patch", strings.NewReader(patch))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "text/plain")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != 200 || !bytes.Contains(body, []byte(`"committed":true`)) {
			t.Fatalf("create document: %s, %v", body, err)
		}
		return "/library?path=%2F" + name + ".md"
	}
	const uploadPath = "/api/v1/fileaction/upload"
	observations := make(chan webUploadProbeRecord, 64)
	transport := client.Transport
	bridgeClient := &http.Client{Transport: uploadRoundTrip(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != uploadPath {
			return transport.RoundTrip(request)
		}
		name := request.Header.Get("X-File-Name")
		hash := sha256.New()
		reader := &webUploadProbeReader{ReadCloser: request.Body, ctx: request.Context(), hash: hash, slow: strings.HasSuffix(name, ".bin")}
		request.Body = reader
		response, err := transport.RoundTrip(request)
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		observations <- webUploadProbeRecord{name: name, size: reader.size, hash: fmt.Sprintf("%x", hash.Sum(nil)), status: status, canceled: request.Context().Err() != nil}
		return response, err
	})}
	bridge := &webUploadProbeBridge{WebBridge: &WebBridge{client: bridgeClient}}
	mygo.BindAs("WebBridge", bridge)
	proxy := webScheme(&httputil.ReverseProxy{Transport: transport, Rewrite: func(request *httputil.ProxyRequest) {
		request.SetURL(&url.URL{Scheme: "http", Host: "socket"})
	}})
	if err := protocol.Handle("mygo", proxy); err != nil {
		t.Fatal(err)
	}
	eval := func(window *mygo.Window, script string) any {
		t.Helper()
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		value, err := window.Page().EvalContext(deadline, script)
		if err != nil {
			t.Fatalf("evaluate %s: %v", script, err)
		}
		return value
	}
	wait := func(window *mygo.Window, label, expression string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			value, _ := window.Page().EvalContext(ctx, "return Boolean("+expression+")")
			if value == true {
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		value, _ := window.Page().Eval("return document.body.innerText")
		t.Fatalf("%s: %v", label, value)
	}
	open := func(path, locale, theme string) *mygo.Window {
		t.Helper()
		mygo.App.SetLocale(locale)
		preload := webBridgePreload + fmt.Sprintf(`try { localStorage.setItem('morning-theme', %q) } catch {}`, theme)
		window := mygo.NewWindow(mygo.WindowOptions{Hidden: true, Width: 1440, Height: 932, URL: webPreviewOrigin + path, Page: mygo.PageOptions{PreloadScript: preload}})
		window.Page().OnDidNavigate(func(string) { bridge.forgetWebFiles(window.ID()) })
		window.OnClose(func(*mygo.CloseEvent) { bridge.forgetWebFiles(window.ID()) })
		tag := "en"
		if locale == "zh-Hans" {
			tag = "zh-CN"
		}
		wait(window, "Web page in "+locale, fmt.Sprintf(`document.documentElement.lang === %q && document.querySelector('main')`, tag))
		return window
	}
	shot := func(window *mygo.Window, name string) {
		t.Helper()
		data, err := window.CapturePage()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, name+".png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	observe := func(name string) webUploadProbeRecord {
		t.Helper()
		select {
		case record := <-observations:
			if record.name != name {
				t.Fatalf("upload name=%q, want %q", record.name, name)
			}
			return record
		case <-time.After(15 * time.Second):
			t.Fatalf("did not observe upload %q", name)
			return webUploadProbeRecord{}
		}
	}
	choose := func(window *mygo.Window, path, script string) {
		t.Helper()
		bridge.mu.Lock()
		bridge.next = path
		bridge.mu.Unlock()
		if value := eval(window, script); value != true {
			t.Fatalf("upload button not found: %v", value)
		}
	}
	clickButton := func(selector string) string {
		return `const button = ` + selector + `; button?.click(); return !!button;`
	}
	const progressSelector = `document.querySelector('[role="status"] progress')`
	const watchProgress = `window.w4Frames=[];window.w4Max=0;window.w4Ticks=0;window.w4Last=performance.now();const channel=window.w4Channel=new MessageChannel();channel.port1.onmessage=()=>{const now=performance.now();window.w4Max=Math.max(window.w4Max,now-window.w4Last);window.w4Ticks++;window.w4Last=now;channel.port2.postMessage(0);};channel.port2.postMessage(0);window.w4Observer=new MutationObserver(()=>{const progress=document.querySelector('[role="status"] progress');if(progress)window.w4Frames.push(progress.value);});window.w4Observer.observe(document.body,{subtree:true,attributes:true,childList:true});return true;`
	const readProgress = `window.w4Channel.port1.close();window.w4Channel.port2.close();window.w4Observer.disconnect();return JSON.stringify({maximum:window.w4Max,samples:window.w4Ticks,progress:[...new Set(window.w4Frames)]});`
	large := make([]byte, 1<<20)
	if _, err := rand.Read(large); err != nil {
		t.Fatal(err)
	}
	makeLarge := func(name string, size int64) (string, string) {
		t.Helper()
		path := filepath.Join(home, name)
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.New()
		writer := io.MultiWriter(file, hash)
		chunk := bytes.Clone(large)
		copy(chunk, name)
		for remaining := size; remaining > 0; remaining -= int64(len(chunk)) {
			if _, err := writer.Write(chunk[:min(int64(len(chunk)), remaining)]); err != nil {
				t.Fatal(err)
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		return path, fmt.Sprintf("%x", hash.Sum(nil))
	}
	var screenshot bytes.Buffer
	if err := png.Encode(&screenshot, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	imageBytes := make([]byte, 2<<20)
	copy(imageBytes, screenshot.Bytes())
	imageHash := fmt.Sprintf("%x", sha256.Sum256(imageBytes))
	paste := func(window *mygo.Window, name string, size int) {
		const script = `const target=document.querySelector('.ProseMirror');const bytes=new Uint8Array(%d);bytes.set(Uint8Array.from(atob(%q),char=>char.charCodeAt(0)));const transfer=new DataTransfer();transfer.items.add(new File([bytes],%q,{type:'image/png'}));const event=new ClipboardEvent('paste',{bubbles:true,cancelable:true});Object.defineProperty(event,'clipboardData',{value:transfer});target.dispatchEvent(event);return true;`
		eval(window, fmt.Sprintf(script, size, base64.StdEncoding.EncodeToString(screenshot.Bytes()), name))
	}
	fill := func(window *mygo.Window, text, label string) {
		eval(window, fmt.Sprintf(`const input=document.querySelector('textarea');Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,'value').set.call(input,%q);input.dispatchEvent(new Event('input',{bubbles:true}));return true;`, text))
		send := webProbeByLabel("button", label)
		wait(window, "send enabled", send+`?.disabled === false`)
		eval(window, clickButton(send))
	}
	fileRef := func(window *mygo.Window, name string) string {
		wait(window, "file listed: "+name, fmt.Sprintf(`[...document.querySelectorAll('a')].some(a=>a.textContent.trim()===%q)`, name))
		return fmt.Sprint(eval(window, fmt.Sprintf(`return [...document.querySelectorAll('a')].find(a=>a.textContent.trim()===%q).getAttribute('href')`, name)))
	}
	for _, setting := range []struct{ locale, suffix, theme string }{{"en", "en", "light"}, {"en", "en", "dark"}, {"zh-Hans", "zh", "light"}, {"zh-Hans", "zh", "dark"}} {
		labels := loadWebProbeLabels(t, setting.locale)
		chooseFiles := webProbeFindText("button", labels.ChooseFiles)
		filesButton := clickButton(chooseFiles)
		attachButton := clickButton(webProbeByLabel("button", labels.AttachFile))
		suffix := setting.theme + "-" + setting.suffix
		first := suffix == "light-en"
		name, size := "progress-"+suffix+".bin", int64(12<<20)
		if first {
			name, size = "synthetic-200MiB.bin", 200<<20
		}
		path, hash := makeLarge(name, size)
		files := open("/uploads", setting.locale, setting.theme)
		wait(files, "Files ready", `document.querySelector('#file-upload') && `+chooseFiles)
		eval(files, watchProgress)
		choose(files, path, filesButton)
		wait(files, "Files progress", progressSelector+`?.value > 0`)
		shot(files, "files-progress-"+suffix)
		record := observe(name)
		if record.size != size || record.hash != hash || record.status != 200 {
			t.Fatalf("upload %s: %+v, want %d bytes and SHA-256 %s", name, record, size, hash)
		}
		ref := fileRef(files, name)
		var measured struct {
			Maximum  float64 `json:"maximum"`
			Samples  int     `json:"samples"`
			Progress []int64 `json:"progress"`
		}
		if err := json.Unmarshal([]byte(fmt.Sprint(eval(files, readProgress))), &measured); err != nil || measured.Samples == 0 || len(measured.Progress) == 0 || measured.Progress[0] <= 0 || first && measured.Maximum > 100 {
			t.Fatalf("upload responsiveness: %+v, %v", measured, err)
		}
		if first {
			stored := get(ref)
			if got := fmt.Sprintf("%x", sha256.Sum256(stored)); int64(len(stored)) != size || got != hash {
				t.Fatalf("stored download: bytes=%d SHA-256=%s", len(stored), got)
			}
		}
		t.Logf("%s: bytes=%d SHA-256=%s progress=%v max message task gap=%.2fms (%d samples)", name, record.size, hash, measured.Progress, measured.Maximum, measured.Samples)
		if first {
			cancelPath, _ := makeLarge("canceled-200MiB.bin", size)
			choose(files, cancelPath, filesButton)
			cancelButton := webProbeFindText("[role=status] button", labels.CancelUpload)
			wait(files, "cancel button", progressSelector+`?.value > 0 && `+cancelButton)
			eval(files, clickButton(cancelButton))
			canceled := observe("canceled-200MiB.bin")
			wait(files, "cancel returns to idle", `!`+progressSelector)
			if !canceled.canceled || canceled.size <= 0 || canceled.size >= size || bytes.Contains(get("/api/v1/files?limit=100"), []byte(canceled.name)) {
				t.Fatalf("canceled upload: %+v", canceled)
			}
			t.Logf("cancel: request canceled after %d of %d bytes; no file listed", canceled.size, size)
			dropName := "native-dropped.txt"
			dropPath := filepath.Join(home, dropName)
			if err := os.WriteFile(dropPath, []byte("synthetic native drop"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := bridge.webFileDrop(ctx, files, &mygo.FileDropEvent{Paths: []string{dropPath}}); err != nil {
				t.Fatal(err)
			}
			if record := observe(dropName); record.status != 200 || record.size != 21 {
				t.Fatalf("Files native drop: %+v", record)
			}
			fileRef(files, dropName)
		}
		if err := bridge.webFileDrop(ctx, files, &mygo.FileDropEvent{Paths: []string{home}}); err != nil {
			t.Fatal(err)
		}
		wait(files, "folder refusal", fmt.Sprintf(`document.querySelector('[role="alert"]')?.innerText.includes(%q)`, labels.DropFolderRefused))
		shot(files, "folder-refused-"+suffix)
		files.Close()
		doc := open(createDoc("w4-"+suffix), setting.locale, setting.theme)
		wait(doc, "editable document", `document.querySelector('.ProseMirror[contenteditable="true"]')`)
		if first {
			paste(doc, "pasted-2MiB.png", len(imageBytes))
			pasted := observe("pasted-2MiB.png")
			wait(doc, "pasted image inserted", `document.querySelector('.ProseMirror img[alt="pasted-2MiB.png"][src^="/files/"]')`)
			imageRef := fmt.Sprint(eval(doc, `return document.querySelector('.ProseMirror img[alt="pasted-2MiB.png"]').getAttribute('src');`))
			stored := get(imageRef)
			if _, err := png.Decode(bytes.NewReader(stored)); err != nil || len(stored) != len(imageBytes) || fmt.Sprintf("%x", sha256.Sum256(stored)) != imageHash || pasted.hash != imageHash || pasted.status != 200 {
				t.Fatalf("stored PNG: href=%q bytes=%d bridge=%+v decode=%v", imageRef, len(stored), pasted, err)
			}
			eval(doc, `const image=document.querySelector('.ProseMirror img[alt="pasted-2MiB.png"]');const src=image.getAttribute('src');image.removeAttribute('src');image.loading='eager';image.setAttribute('src',src);return true;`)
			wait(doc, "pasted image decoded", `document.querySelector('.ProseMirror img[alt="pasted-2MiB.png"]')?.naturalWidth===64`)
			t.Logf("pasted PNG: bytes=%d SHA-256=%s decoded 64×64", len(stored), imageHash)
		}
		paste(doc, "refused-25MiB.png", 25<<20)
		wait(doc, "oversized paste refusal", fmt.Sprintf(`document.body.innerText.includes(%q)`, labels.PasteTooLarge))
		shot(doc, "paste-too-large-"+suffix)
		doc.Close()
		assistant := open("/assistant", setting.locale, setting.theme)
		wait(assistant, "Assistant ready", `document.querySelector('[data-assistant-composer] textarea:not([disabled])')`)
		pdfName := "synthetic-" + suffix + ".pdf"
		pdfPath := filepath.Join(home, pdfName)
		if err := os.WriteFile(pdfPath, fmt.Appendf(nil, "%%PDF-1.4\nSynthetic W4 document %s\n%%%%EOF\n", suffix), 0600); err != nil {
			t.Fatal(err)
		}
		choose(assistant, pdfPath, attachButton)
		if result := observe(pdfName); result.status != 200 || result.size == 0 {
			t.Fatalf("Assistant upload: %+v", result)
		}
		wait(assistant, "Assistant attachment chip", fmt.Sprintf(`document.querySelector('[data-assistant-composer]').innerText.includes(%q)`, pdfName))
		shot(assistant, "assistant-attachment-"+suffix)
		if first {
			question := "Summarize the synthetic W4 attachment."
			fill(assistant, question, labels.SendAssistant)
			wait(assistant, "Assistant attachment and fake model reply in transcript", fmt.Sprintf(`document.querySelector('[data-assistant-transcript]').innerText.includes(%q) && document.querySelector('[data-assistant-transcript]').innerText.includes('Synthetic W4 model reply.')`, pdfName))
			select {
			case request := <-modelRequests:
				if !bytes.Contains(request, []byte(question)) {
					t.Fatalf("fake model did not receive the question: %s", request)
				}
			default:
				t.Fatal("fake model was not called")
			}
			t.Logf("Assistant: one %s upload, question received by loopback fake model, attachment and reply both rendered", pdfName)
		}
		assistant.Close()
		select {
		case unexpected := <-observations:
			t.Fatalf("unexpected upload: %+v", unexpected)
		default:
		}
	}
	labels := loadWebProbeLabels(t, startLocale)
	probeWebChatAttachment(t, ctx, origin, config.AdminKey, home, open, wait, choose, startLocale, clickButton(webProbeByLabel("button", labels.AttachFile)), func(window *mygo.Window, text string) { fill(window, text, labels.SendChat) }, observe, jsonCall)
	if script := os.Getenv("WEB_UPLOAD_CHROME_SCRIPT"); script != "" {
		path := filepath.Join(home, "browser-paste.png")
		if err := os.WriteFile(path, imageBytes, 0600); err != nil {
			t.Fatal(err)
		}
		browserDoc := createDoc("w4-browser")
		command := exec.CommandContext(ctx, "node", script)
		command.Env = append(os.Environ(), "WEB_UPLOAD_ORIGIN="+origin, "WEB_UPLOAD_KEY="+config.AdminKey, "WEB_UPLOAD_BROWSER_DOC="+browserDoc)
		output, err := command.CombinedOutput()
		t.Logf("headless Chrome:\n%s", output)
		if err != nil {
			t.Fatalf("Chrome fixture: %v", err)
		}
	}
}

func probeWebChatAttachment(t *testing.T, ctx context.Context, origin, key, home string, open func(string, string, string) *mygo.Window, wait func(*mygo.Window, string, string), choose func(*mygo.Window, string, string), locale, attachButton string, fill func(*mygo.Window, string), observe func(string) webUploadProbeRecord, jsonCall func(string, string, any, any)) {
	t.Helper()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	fixture := testsource.DefaultFixture()
	fixture.Groups[0].ID = "w4-room"
	source := testsource.NewWithFixture(fixture)
	sdk, err := channel.New(channel.Config{MorningURL: origin, Key: key, StateDir: filepath.Join(home, "source"), Info: channelmodel.Info{ChannelType: testsource.ChannelType, AccountID: "w4", SelfID: testsource.SelfID, DisplayName: "W4 fixture Channel"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Register(sdk); err != nil {
		t.Fatal(err)
	}
	source.SetReporter(sdk.ReportEvents)
	done := make(chan error, 1)
	go func() { done <- sdk.Run(ctx) }()
	defer func() { stop(); <-done }()
	deadline := time.Now().Add(12 * time.Second)
	for sdk.State().Phase != channel.PhaseOnline && time.Now().Before(deadline) {
		time.Sleep(30 * time.Millisecond)
	}
	if sdk.State().Phase != channel.PhaseOnline {
		t.Fatalf("fixture Channel did not connect: %+v", sdk.State())
	}
	var channels struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	jsonCall("GET", "/api/v1/channels", nil, &channels)
	if len(channels.Items) != 1 {
		t.Fatalf("fixture Channels=%+v", channels)
	}
	window := open("/chat/"+channels.Items[0].ID+"/"+fixture.Groups[0].ID, locale, "light")
	defer window.Close()
	wait(window, "Chat ready", `document.querySelector('[data-chat-composer] textarea:not([disabled])')`)
	path := filepath.Join(home, "chat-attachment.txt")
	if err := os.WriteFile(path, []byte("chat synthetic upload"), 0600); err != nil {
		t.Fatal(err)
	}
	choose(window, path, attachButton)
	if record := observe("chat-attachment.txt"); record.status != 200 || record.size != 21 {
		t.Fatalf("Chat upload: %+v", record)
	}
	wait(window, "Chat attachment chip", `document.querySelector('[data-chat-composer]').innerText.includes('chat-attachment.txt')`)
	fill(window, "Synthetic W4 Chat message")
	wait(window, "Chat transcript attachment", `[...document.querySelectorAll('a')].some(link=>link.textContent.startsWith('chat-attachment.txt') && !link.closest('[data-chat-composer]'))`)
	t.Log("Chat: fixture SDK source echoed the sent attachment in the transcript")
}
