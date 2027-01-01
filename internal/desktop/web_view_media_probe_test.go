package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/protocol"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/pluginview"
)

// tinyProbeMP4Base64 is a 1-second 16x16 H.264 Baseline MP4 (+faststart) for WKWebView media-src probing.
const tinyProbeMP4Base64 = "AAAAIGZ0eXBpc29tAAACAGlzb21pc28yYXZjMW1wNDEAAAM2bW9vdgAAAGxtdmhkAAAAAAAAAAAAAAAAAAAD6AAAA+gAAQAAAQAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAgAAAmF0cmFrAAAAXHRraGQAAAADAAAAAAAAAAAAAAABAAAAAAAAA+gAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAABAAAAAQAAAAAAAkZWR0cwAAABxlbHN0AAAAAAAAAAEAAAPoAAAAAAABAAAAAAHZbWRpYQAAACBtZGhkAAAAAAAAAAAAAAAAAAAoAAAAKABVxAAAAAAALWhkbHIAAAAAAAAAAHZpZGUAAAAAAAAAAAAAAABWaWRlb0hhbmRsZXIAAAABhG1pbmYAAAAUdm1oZAAAAAEAAAAAAAAAAAAAACRkaW5mAAAAHGRyZWYAAAAAAAAAAQAAAAx1cmwgAAAAAQAAAURzdGJsAAAAuHN0c2QAAAAAAAAAAQAAAKhhdmMxAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAAAABAAEABIAAAASAAAAAAAAAABFUxhdmM2Mi4xMS4xMDAgbGlieDI2NAAAAAAAAAAAAAAAGP//AAAALmF2Y0MBQsAe/+EAFmdCwB7ZHsBEAAADAAQAAAMAKDxYuSABAAVoy4PLIAAAABBwYXNwAAAAAQAAAAEAAAAUYnRydAAAAAAAABWQAAAAAAAAABhzdHRzAAAAAAAAAAEAAAAFAAAIAAAAABRzdHNzAAAAAAAAAAEAAAABAAAAHHN0c2MAAAAAAAAAAQAAAAEAAAAFAAAAAQAAAChzdHN6AAAAAAAAAAAAAAAFAAACjAAAAAoAAAAKAAAACQAAAAkAAAAUc3RjbwAAAAAAAAABAAADZgAAAGF1ZHRhAAAAWW1ldGEAAAAAAAAAIWhkbHIAAAAAAAAAAG1kaXJhcHBsAAAAAAAAAAAAAAAALGlsc3QAAAAkqXRvbwAAABxkYXRhAAAAAQAAAABMYXZmNjIuMy4xMDAAAAAIZnJlZQAAArptZGF0AAACcAYF//9s3EXpvebZSLeWLNgg2SPu73gyNjQgLSBjb3JlIDE2NSByMzIyMiBiMzU2MDVhIC0gSC4yNjQvTVBFRy00IEFWQyBjb2RlYyAtIENvcHlsZWZ0IDIwMDMtMjAyNSAtIGh0dHA6Ly93d3cudmlkZW9sYW4ub3JnL3gyNjQuaHRtbCAtIG9wdGlvbnM6IGNhYmFjPTAgcmVmPTMgZGVibG9jaz0xOjA6MCBhbmFseXNlPTB4MToweDExMSBtZT1oZXggc3VibWU9NyBwc3k9MSBwc3lfcmQ9MS4wMDowLjAwIG1peGVkX3JlZj0xIG1lX3JhbmdlPTE2IGNocm9tYV9tZT0xIHRyZWxsaXM9MSA4eDhkY3Q9MCBjcW09MCBkZWFkem9uZT0yMSwxMSBmYXN0X3Bza2lwPTEgY2hyb21hX3FwX29mZnNldD0tMiB0aHJlYWRzPTEgbG9va2FoZWFkX3RocmVhZHM9MSBzbGljZWRfdGhyZWFkcz0wIG5yPTAgZGVjaW1hdGU9MSBpbnRlcmxhY2VkPTAgYmx1cmF5X2NvbXBhdD0wIGNvbnN0cmFpbmVkX2ludHJhPTAgYmZyYW1lcz0wIHdlaWdodHA9MCBrZXlpbnQ9MjUwIGtleWludF9taW49NSBzY2VuZWN1dD00MCBpbnRyYV9yZWZyZXNoPTAgcmNfbG9va2FoZWFkPTQwIHJjPWNyZiBtYnRyZWU9MSBjcmY9MjMuMCBxY29tcD0wLjYwIHFwbWluPTAgcXBtYXg9NjkgcXBzdGVwPTQgaXBfcmF0aW89MS40MCBhcT0xOjEuMDAAgAAAABRliIQEfEYoAAxIxwABbWjgACHzgAAAAAZBmjgI+oAAAAAGQZpUAj6gAAAABUGaYBD1AAAABUGagD/U"

func TestWebViewMygoDirectMediaProbe(t *testing.T) {
	if os.Getenv("MORNING_WEB_VIEW_MEDIA_PROBE") != "1" || runtime.GOOS != "darwin" {
		t.Skip("requires a disposable macOS Web window (MORNING_WEB_VIEW_MEDIA_PROBE=1)")
	}
	home := os.Getenv("MORNING_HOME")
	runDir := filepath.Join(home, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}

	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.SetNRGBA(x, y, color.NRGBA{R: 47, G: 107, B: 214, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()
	mp4Bytes, err := base64.StdEncoding.DecodeString(tinyProbeMP4Base64)
	if err != nil {
		t.Fatal(err)
	}

	const fileID = "file_0000000000e008000000000000"
	const videoFileID = "file_0000000000e008000000000001"
	const viewSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	viewHTML := []byte(`<!doctype html><html><head><title>Media probe</title></head><body>
<img id="static-img" src="/files/` + fileID + `.png">
<video id="static-vid" muted preload="auto" src="/files/` + videoFileID + `.mp4"></video>
<script type="module">
const firstFrameBg = getComputedStyle(document.body).backgroundColor;
const violations = [];
document.addEventListener("securitypolicyviolation", e => {
  violations.push({ effectiveDirective: e.effectiveDirective, blockedURI: e.blockedURI });
});
function waitImg(el) {
  return new Promise(resolve => {
    const done = () => resolve({ complete: el.complete, width: el.naturalWidth, height: el.naturalHeight, src: el.src });
    if (el.complete && el.naturalWidth > 0) return done();
    el.addEventListener("load", done, { once: true });
    el.addEventListener("error", done, { once: true });
    setTimeout(done, 4000);
  });
}
function waitVideo(el) {
  return new Promise(resolve => {
    let settled = false;
    const finish = (seeked) => {
      if (settled) return;
      settled = true;
      resolve({ readyState: el.readyState, width: el.videoWidth, height: el.videoHeight, duration: el.duration, currentTime: el.currentTime, seeked, src: el.src, error: el.error ? el.error.code : 0 });
    };
    const onLoaded = () => {
      el.addEventListener("seeked", () => finish(true), { once: true });
      try { el.currentTime = 0.25; } catch (_) { finish(false); }
    };
    if (el.readyState >= 1) {
      onLoaded();
    } else {
      el.addEventListener("loadedmetadata", onLoaded, { once: true });
      el.addEventListener("error", () => finish(false), { once: true });
    }
    setTimeout(() => finish(false), 4000);
  });
}
const dynUrl = window.morning.files.url("media://` + fileID + `.png");
const dynImg = document.createElement("img");
dynImg.src = dynUrl;
document.body.appendChild(dynImg);
const [staticRes, dynRes, videoRes] = await Promise.all([
  waitImg(document.getElementById("static-img")),
  waitImg(dynImg),
  waitVideo(document.getElementById("static-vid")),
]);
const allowedViolations = violations.slice();

const blockedHealthImg = document.createElement("img");
blockedHealthImg.src = "/api/v1/health";
document.body.appendChild(blockedHealthImg);
const blockedAssetImg = document.createElement("img");
blockedAssetImg.src = "/assets/probe.png";
document.body.appendChild(blockedAssetImg);
const blockedAssetVid = document.createElement("video");
blockedAssetVid.src = "/assets/probe.mp4";
document.body.appendChild(blockedAssetVid);
const [blockedHealthRes, blockedAssetImgRes] = await Promise.all([
  waitImg(blockedHealthImg),
  waitImg(blockedAssetImg),
]);
const deadline = Date.now() + 2000;
while (violations.length < 3 && Date.now() < deadline) {
  await new Promise(r => setTimeout(r, 25));
}
parent.postMessage({ type: "media-probe-result", firstFrameBg, dynUrl, staticRes, dynRes, videoRes, allowedViolations, blockedHealthRes, blockedAssetImgRes, allViolations: violations }, "*");
</script>
</body></html>`)

	prepared, err := pluginview.PrepareDocument(viewHTML, pluginview.PrepareOptions{})
	if err != nil {
		t.Fatal(err)
	}

	var fileHits, videoHits, blockedBackendHits atomic.Int32
	listener, err := net.Listen("unix", filepath.Join(runDir, "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html><body>
<iframe id="view" sandbox="allow-scripts" src="/api/v1/views/channel/ch_probe/`+viewSHA+`?scheme=dark"></iframe>
<script>
window.addEventListener("message", e => {
  if (e.data && e.data.type === "media-probe-result") {
    window.__probeResult = JSON.stringify(e.data);
  }
});
</script></body></html>`)
		case r.URL.Path == pluginview.ViewKitRuntimePath():
			asset, _ := pluginview.ViewKitAssetByPath(pluginview.ViewKitHash(), "runtime.js")
			w.Header().Set("Content-Type", asset.ContentType)
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(asset.Raw)
		case r.URL.Path == pluginview.ViewKitCSSPath():
			asset, _ := pluginview.ViewKitAssetByPath(pluginview.ViewKitHash(), "kit.css")
			w.Header().Set("Content-Type", asset.ContentType)
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(asset.Raw)
		case r.URL.Path == "/api/v1/views/channel/ch_probe/"+viewSHA:
			nonce := prepared.Nonce()
			w.Header().Set("Cache-Control", "private, no-cache")
			w.Header().Set("Content-Security-Policy", pluginview.Policy(nonce))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = prepared.WriteResponse(w, nonce, r.URL.Query().Get("scheme"))
		case strings.HasPrefix(r.URL.Path, "/files/"+fileID):
			fileHits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Security-Policy", "sandbox")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
			_, _ = w.Write(pngBytes)
		case strings.HasPrefix(r.URL.Path, "/files/"+videoFileID):
			videoHits.Add(1)
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Security-Policy", "sandbox")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeContent(w, r, "probe.mp4", time.Unix(0, 0), bytes.NewReader(mp4Bytes))
		case r.URL.Path == "/api/v1/health", r.URL.Path == "/assets/probe.png", r.URL.Path == "/assets/probe.mp4":
			blockedBackendHits.Add(1)
			if strings.HasSuffix(r.URL.Path, ".mp4") {
				w.Header().Set("Content-Type", "video/mp4")
				http.ServeContent(w, r, "probe.mp4", time.Unix(0, 0), bytes.NewReader(mp4Bytes))
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })

	if err := protocol.Handle("mygo", webSchemeProxy(socketClient(home))); err != nil {
		t.Fatal(err)
	}
	winCh := make(chan *mygo.Window, 1)
	errCh := make(chan error, 1)
	mygo.App.WhenReady(func() {
		mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
		win, err := newWebPreviewWindow(mygo.WindowOptions{
			Title:  "Morning Media Probe",
			Width:  400,
			Height: 300,
			Hidden: true,
			URL:    webFallbackBaseURL,
		}, zerolog.Nop(), nil, nil)
		if err != nil {
			errCh <- err
			return
		}
		winCh <- win
	})

	var win *mygo.Window
	select {
	case err := <-errCh:
		t.Fatal(err)
	case win = <-winCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out opening probe window")
	}
	t.Cleanup(func() {
		done := make(chan struct{})
		mygo.App.WhenReady(func() {
			win.Destroy()
			close(done)
		})
		<-done
	})

	deadline := time.Now().Add(10 * time.Second)
	var rawResult string
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		v, err := win.Page().EvalContext(ctx, `return window.__probeResult || ""`)
		cancel()
		if err == nil {
			if s, ok := v.(string); ok && s != "" {
				rawResult = s
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rawResult == "" {
		t.Fatal("timed out waiting for iframe media probe result")
	}

	type imgProbeResult struct {
		Complete bool   `json:"complete"`
		Width    int    `json:"width"`
		Height   int    `json:"height"`
		Src      string `json:"src"`
	}
	type cspViolation struct {
		EffectiveDirective string `json:"effectiveDirective"`
		BlockedURI         string `json:"blockedURI"`
	}
	var result struct {
		FirstFrameBg string         `json:"firstFrameBg"`
		DynUrl       string         `json:"dynUrl"`
		StaticRes    imgProbeResult `json:"staticRes"`
		DynRes       imgProbeResult `json:"dynRes"`
		VideoRes     struct {
			ReadyState  int     `json:"readyState"`
			Width       int     `json:"width"`
			Height      int     `json:"height"`
			Duration    float64 `json:"duration"`
			CurrentTime float64 `json:"currentTime"`
			Seeked      bool    `json:"seeked"`
			Src         string  `json:"src"`
			Error       int     `json:"error"`
		} `json:"videoRes"`
		AllowedViolations  []cspViolation `json:"allowedViolations"`
		BlockedHealthRes   imgProbeResult `json:"blockedHealthRes"`
		BlockedAssetImgRes imgProbeResult `json:"blockedAssetImgRes"`
		AllViolations      []cspViolation `json:"allViolations"`
	}
	if err := json.Unmarshal([]byte(rawResult), &result); err != nil {
		t.Fatalf("decode probe result %s: %v", rawResult, err)
	}
	t.Logf("mygo media probe result: %s (fileHits=%d videoHits=%d blockedBackendHits=%d)", rawResult, fileHits.Load(), videoHits.Load(), blockedBackendHits.Load())
	if len(result.AllowedViolations) != 0 {
		t.Fatalf("expected 0 CSP violations for /files/* media, got %+v", result.AllowedViolations)
	}
	if result.StaticRes.Width != 64 || result.StaticRes.Height != 48 {
		t.Fatalf("static <img src=\"/files/...\"> failed to load: %+v", result.StaticRes)
	}
	if result.DynRes.Width != 64 || result.DynRes.Height != 48 {
		t.Fatalf("morning.files.url() <img> failed to load: %+v", result.DynRes)
	}
	if result.VideoRes.Error != 0 || result.VideoRes.ReadyState < 1 || result.VideoRes.Width != 16 || result.VideoRes.Height != 16 || !result.VideoRes.Seeked {
		t.Fatalf("<video src=\"/files/...\"> failed to load/seek: %+v", result.VideoRes)
	}
	if result.FirstFrameBg != "rgb(25, 25, 27)" {
		t.Fatalf("first-frame dark background = %q, want rgb(25, 25, 27)", result.FirstFrameBg)
	}
	if fileHits.Load() < 1 || videoHits.Load() < 1 {
		t.Fatalf("backend /files hits: img=%d video=%d, want >= 1 each", fileHits.Load(), videoHits.Load())
	}
	if result.BlockedHealthRes.Width != 0 || result.BlockedAssetImgRes.Width != 0 {
		t.Fatalf("non-/files/ images unexpectedly loaded: health=%+v asset=%+v", result.BlockedHealthRes, result.BlockedAssetImgRes)
	}
	if blockedBackendHits.Load() != 0 {
		t.Fatalf("backend received %d hits for blocked non-/files/ paths, want 0", blockedBackendHits.Load())
	}
	wantBlocked := []cspViolation{
		{EffectiveDirective: "img-src", BlockedURI: "mygo://localhost/api/v1/health"},
		{EffectiveDirective: "img-src", BlockedURI: "mygo://localhost/assets/probe.png"},
		{EffectiveDirective: "media-src", BlockedURI: "mygo://localhost/assets/probe.mp4"},
	}
	for _, want := range wantBlocked {
		found := slices.Contains(result.AllViolations, want)
		if !found {
			t.Fatalf("missing expected CSP violation %+v in %+v", want, result.AllViolations)
		}
	}
}
