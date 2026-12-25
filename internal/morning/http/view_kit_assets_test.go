package http

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/pkg/database"
)

func gunzipResponse(t *testing.T, raw []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("gunzip read failed: %v", err)
	}
	return out
}

func httpWireResponseSize(resp *httptest.ResponseRecorder) int {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "HTTP/1.1 %d %s\r\n", resp.Code, http.StatusText(resp.Code))
	_ = resp.Header().Write(&buf)
	buf.WriteString("\r\n")
	buf.Write(resp.Body.Bytes())
	return buf.Len()
}

func TestViewKitAssetsEndpointHeadersGzipAnd404(t *testing.T) {
	t.Parallel()
	s := testService(t, "kit_session")
	hash := pluginview.ViewKitHash()

	for _, tc := range []struct {
		file        string
		wantType    string
		wantContain string
	}{
		{file: "runtime.js", wantType: "text/javascript; charset=utf-8", wantContain: "morning-plugin-connect"},
		{file: "kit.css", wantType: "text/css; charset=utf-8", wantContain: "@layer morning-kit"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			target := "/assets/view-kit/" + hash + "/" + tc.file

			plain := httptest.NewRecorder()
			s.Handler().ServeHTTP(plain, httptest.NewRequest(http.MethodGet, target, nil))
			if plain.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", target, plain.Code)
			}
			if got := plain.Header().Get("Content-Type"); got != tc.wantType {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantType)
			}
			if got := plain.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
				t.Fatalf("Cache-Control = %q", got)
			}
			if got := plain.Header().Get("Cross-Origin-Resource-Policy"); got != "cross-origin" {
				t.Fatalf("CORP = %q", got)
			}
			if got := plain.Header().Get("Access-Control-Allow-Origin"); got != "*" {
				t.Fatalf("ACAO = %q", got)
			}
			if got := plain.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q", got)
			}
			if got := plain.Header().Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("Vary = %q", got)
			}
			if plain.Header().Get("Content-Encoding") != "" {
				t.Fatalf("unexpected Content-Encoding without Accept-Encoding: %q", plain.Header().Get("Content-Encoding"))
			}
			if got := plain.Header().Get("Content-Length"); got != strconv.Itoa(plain.Body.Len()) {
				t.Fatalf("Content-Length = %q, body len = %d", got, plain.Body.Len())
			}
			if !strings.Contains(plain.Body.String(), tc.wantContain) {
				t.Fatalf("body missing %q", tc.wantContain)
			}

			gzReq := httptest.NewRequest(http.MethodGet, target, nil)
			gzReq.Header.Set("Accept-Encoding", "br, gzip, deflate")
			gzRec := httptest.NewRecorder()
			s.Handler().ServeHTTP(gzRec, gzReq)
			if gzRec.Code != http.StatusOK || gzRec.Header().Get("Content-Encoding") != "gzip" {
				t.Fatalf("gzip GET status=%d encoding=%q", gzRec.Code, gzRec.Header().Get("Content-Encoding"))
			}
			if got := gzRec.Header().Get("Content-Length"); got != strconv.Itoa(gzRec.Body.Len()) {
				t.Fatalf("gzip Content-Length = %q, body len = %d", got, gzRec.Body.Len())
			}
			if !bytes.Equal(gunzipResponse(t, gzRec.Body.Bytes()), plain.Body.Bytes()) {
				t.Fatalf("gzipped %s decompressed bytes did not match plain bytes", tc.file)
			}

			notModReq := httptest.NewRequest(http.MethodGet, target, nil)
			notModReq.Header.Set("Accept-Encoding", "gzip")
			notModReq.Header.Set("If-None-Match", gzRec.Header().Get("ETag"))
			notModRec := httptest.NewRecorder()
			s.Handler().ServeHTTP(notModRec, notModReq)
			if notModRec.Code != http.StatusNotModified || notModRec.Body.Len() != 0 {
				t.Fatalf("304 check status=%d body=%d", notModRec.Code, notModRec.Body.Len())
			}

			headReq := httptest.NewRequest(http.MethodHead, target, nil)
			headReq.Header.Set("Accept-Encoding", "gzip")
			headRec := httptest.NewRecorder()
			s.Handler().ServeHTTP(headRec, headReq)
			if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Content-Length") != strconv.Itoa(gzRec.Body.Len()) {
				t.Fatalf("HEAD status=%d body=%d cl=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Content-Length"))
			}

			noGzReq := httptest.NewRequest(http.MethodGet, target, nil)
			noGzReq.Header.Set("Accept-Encoding", "gzip;q=0, identity")
			noGzRec := httptest.NewRecorder()
			s.Handler().ServeHTTP(noGzRec, noGzReq)
			if noGzRec.Code != http.StatusOK || noGzRec.Header().Get("Content-Encoding") != "" || !bytes.Equal(noGzRec.Body.Bytes(), plain.Body.Bytes()) {
				t.Fatalf("gzip;q=0 should return uncompressed response: code=%d enc=%q", noGzRec.Code, noGzRec.Header().Get("Content-Encoding"))
			}
		})
	}

	for _, badPath := range []string{
		"/assets/view-kit/00000000/runtime.js",
		"/assets/view-kit/" + strings.ToUpper(hash) + "/runtime.js",
		"/assets/view-kit/" + hash + "/kit.js",
		"/assets/view-kit/" + hash + "/bridge.js",
		"/assets/view-kit/" + hash + "/other.css",
		"/assets/view-kit/" + hash + "/sub/runtime.js",
		"/assets/view-kit/",
	} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, badPath, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", badPath, rec.Code)
		}
	}
}

func TestViewDocumentGzipETag304InlineKitAnd945KiBWireBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newViewFixture(t, store)

		var htmlBuilder strings.Builder
		htmlBuilder.WriteString(`<!doctype html><html><head><meta charset="utf-8"><title>Synthetic 945 KiB View</title><style>.row{display:flex;gap:8px}</style></head><body><div id="app">`)
		for i := range 9000 {
			fmt.Fprintf(&htmlBuilder, `<div class="row" data-idx="%05d"><span>Synthetic conversation item %05d</span><span>payload-%05d</span></div>`, i, i, i%997)
		}
		htmlBuilder.WriteString(`</div><script type="module">window.__booted = document.querySelectorAll(".row").length;</script></body></html>`)
		rawDoc := []byte(htmlBuilder.String())
		if len(rawDoc) < 900*1024 {
			t.Fatalf("synthetic single-file HTML size = %d B, want >= 900 KiB", len(rawDoc))
		}
		sha := digestOf(rawDoc)
		docID := base.NewFileID()
		f.channels.setFile(docID, rawDoc)
		declared := &model.ChannelUIManifest{UI: &model.ChannelCustomUI{Document: "media://" + string(docID), SHA256: sha, Bridge: 1}}
		f.channels.stored, f.channels.current = declared, declared

		svc := &Service{views: view.New(store, f.channels, ""), channels: f.channels, callTimeout: time.Minute}
		fullRouter := gin.New()
		api := fullRouter.Group("/api/v1", func(c *gin.Context) {
			p, err := f.accounts.Get(c.Request.Context(), "fixture-key")
			if err != nil || p == nil {
				c.AbortWithStatus(http.StatusUnauthorized)
				return
			}
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
			c.Next()
		}, svc.requireServices)
		svc.initViewRouter(api)

		f.as(reader(f.channels.id, true))
		target := "/api/v1/views/channel/" + string(f.channels.id) + "/" + sha

		send := func(path string, headers map[string]string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer synthetic")
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			fullRouter.ServeHTTP(rec, req)
			return rec
		}

		plainRec := send(target, nil)
		if plainRec.Code != http.StatusOK {
			t.Fatalf("plain GET status = %d", plainRec.Code)
		}
		if got := plainRec.Header().Get("Cache-Control"); got != "private, no-cache" {
			t.Fatalf("Cache-Control through requireServices = %q, want private, no-cache", got)
		}
		if got := plainRec.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Fatalf("Vary = %q, want Accept-Encoding", got)
		}
		plainETag := plainRec.Header().Get("ETag")
		if !strings.HasPrefix(plainETag, `"`) || !strings.HasSuffix(plainETag, `"`) || strings.HasPrefix(plainETag, "W/") {
			t.Fatalf("expected strong ETag, got %q", plainETag)
		}

		gzRec := send(target, map[string]string{"Accept-Encoding": "gzip, deflate, br"})
		if gzRec.Code != http.StatusOK || gzRec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("gzip GET status=%d encoding=%q", gzRec.Code, gzRec.Header().Get("Content-Encoding"))
		}
		if got := gzRec.Header().Get("Content-Length"); got != strconv.Itoa(gzRec.Body.Len()) {
			t.Fatalf("gzip Content-Length=%q body=%d", got, gzRec.Body.Len())
		}
		gzETag := gzRec.Header().Get("ETag")
		if gzETag == "" || gzETag == plainETag {
			t.Fatalf("gzip ETag %q must be distinct from identity ETag %q", gzETag, plainETag)
		}
		if gzRec.Header().Get("Content-Security-Policy") != plainRec.Header().Get("Content-Security-Policy") {
			t.Fatalf("gzip and plain responses must share the same stable CSP nonce")
		}
		if !bytes.Equal(gunzipResponse(t, gzRec.Body.Bytes()), plainRec.Body.Bytes()) {
			t.Fatalf("gzipped 945 KiB document did not decompress identically to plain response")
		}

		revisitRec := send(target, map[string]string{
			"Accept-Encoding": "gzip",
			"If-None-Match":   gzETag,
		})
		if revisitRec.Code != http.StatusNotModified {
			t.Fatalf("revisit status = %d, want 304", revisitRec.Code)
		}
		if revisitRec.Body.Len() != 0 {
			t.Fatalf("304 body length = %d, want 0", revisitRec.Body.Len())
		}
		if csp := revisitRec.Header().Get("Content-Security-Policy"); csp != "" {
			t.Fatalf("304 response must not emit Content-Security-Policy with a new nonce, got %q", csp)
		}
		if revisitRec.Header().Get("ETag") != gzETag || revisitRec.Header().Get("Cache-Control") != "private, no-cache" || revisitRec.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("304 headers = %v", revisitRec.Header())
		}
		wire304 := httpWireResponseSize(revisitRec)
		if wire304 > 1024 {
			t.Fatalf("304 wire response size = %d B, exceeds 1 KiB budget", wire304)
		}
		t.Logf("945 KiB synthetic doc metrics: raw=%d B, plain_html=%d B, gzip_html=%d B, revisit_304_wire=%d B",
			len(rawDoc), plainRec.Body.Len(), gzRec.Body.Len(), wire304)

		darkWithLightETag := send(target+"?scheme=dark", map[string]string{
			"Accept-Encoding": "gzip",
			"If-None-Match":   gzETag,
		})
		if darkWithLightETag.Code != http.StatusOK {
			t.Fatalf("dark request with light ETag returned %d, want 200", darkWithLightETag.Code)
		}

		inlineRec := send(target+"?inlineKit=1", map[string]string{"Accept-Encoding": "gzip"})
		if inlineRec.Code != http.StatusOK || inlineRec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("inlineKit gzip status=%d enc=%q", inlineRec.Code, inlineRec.Header().Get("Content-Encoding"))
		}
		inlineHTML := string(gunzipResponse(t, inlineRec.Body.Bytes()))
		if !strings.Contains(inlineHTML, `data-morning-kit="1"`) || !strings.Contains(inlineHTML, "@layer morning-kit {") {
			t.Fatalf("inlineKit=1 response did not inline morning-kit runtime and styles")
		}
		if inlineRec.Header().Get("ETag") == gzETag {
			t.Fatalf("inlineKit=1 ETag must differ from externalKit ETag")
		}
		inline304 := send(target+"?inlineKit=1", map[string]string{
			"Accept-Encoding": "gzip",
			"If-None-Match":   inlineRec.Header().Get("ETag"),
		})
		if inline304.Code != http.StatusNotModified || inline304.Header().Get("Content-Security-Policy") != "" {
			t.Fatalf("inlineKit 304 status=%d csp=%q", inline304.Code, inline304.Header().Get("Content-Security-Policy"))
		}

		f.as(nil)
		revokedRec := send(target, map[string]string{
			"Accept-Encoding": "gzip",
			"If-None-Match":   gzETag,
		})
		if revokedRec.Code != http.StatusUnauthorized {
			t.Fatalf("revoked credential with matching If-None-Match returned %d, want 401", revokedRec.Code)
		}
		f.as(reader(base.NewChannelID(), true))
		narrowedRec := send(target, map[string]string{
			"Accept-Encoding": "gzip",
			"If-None-Match":   gzETag,
		})
		if narrowedRec.Code != http.StatusForbidden {
			t.Fatalf("narrowed credential with matching If-None-Match returned %d, want 403", narrowedRec.Code)
		}
	})
}
