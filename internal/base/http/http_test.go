package http

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/xlog"
)

func testLogs(t *testing.T) *xlog.Loggers {
	t.Helper()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logs.Close(); err != nil {
			t.Error(err)
		}
	})
	return logs
}

func TestMiddlewareRequestIDPrivacyAndFlush(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logs, err := xlog.Open(xlog.LogConfig{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })

	var ctxReqID string
	engine := gin.New()
	engine.Use(Middleware(logs))
	engine.GET("/health", func(c *gin.Context) {
		ctxReqID = xlog.ReqID(c.Request.Context())
		zerolog.Ctx(c.Request.Context()).Info().Msg("handler called")
		Success(c, map[string]string{"status": "ok"})
	})
	engine.GET("/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		if _, err := io.WriteString(c.Writer, "data: chunk\n\n"); err != nil {
			t.Errorf("write stream chunk: %v", err)
			return
		}
		if err := http.NewResponseController(c.Writer).Flush(); err != nil {
			t.Errorf("flush stream response: %v", err)
		}
	})

	r := httptest.NewRequest("GET", "/health?token=query-secret", nil)
	r.Header.Set("Authorization", "Bearer header-secret")
	r.Header.Set(xlog.HeaderReqID, "forged")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, r)

	res := w.Result()
	reqID := res.Header.Get(xlog.HeaderReqID)
	if !strings.HasPrefix(reqID, "req_") || reqID == "forged" || reqID != ctxReqID {
		t.Fatalf("unexpected reqID: header=%q ctx=%q", reqID, ctxReqID)
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("X-St") != "" || res.Header.Get("Server-Timing") != "" {
		t.Fatalf("unexpected response status=%d headers=%v", res.StatusCode, res.Header)
	}

	streamReq := httptest.NewRequest("GET", "/stream", nil)
	streamReq.Header.Set(xlog.HeaderReqID, "forged")
	streamRec := httptest.NewRecorder()
	engine.ServeHTTP(streamRec, streamReq)
	streamRes := streamRec.Result()
	streamReqID := streamRes.Header.Get(xlog.HeaderReqID)
	if !strings.HasPrefix(streamReqID, "req_") || streamReqID == "forged" {
		t.Fatalf("unexpected stream reqID: %q", streamReqID)
	}
	if !streamRec.Flushed || streamRec.Body.String() != "data: chunk\n\n" {
		t.Fatalf("stream flush failed: flushed=%t body=%q", streamRec.Flushed, streamRec.Body.String())
	}

	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"service.log", "api.log"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "secret") || !strings.Contains(string(data), reqID) {
			t.Fatalf("unsafe or uncorrelated log: %s", data)
		}
	}
}

func TestPanicResponseBoundary(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"before", "after", "flush", "abort"} {
		t.Run(mode, func(t *testing.T) {
			handler := testHandler(testLogs(t), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "after":
					io.WriteString(w, "partial")
				case "flush":
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Fatal(err)
					}
				case "abort":
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Encoding", "gzip")
				panic("panic-secret")
			}))
			w := httptest.NewRecorder()
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				handler.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			}()
			if mode == "before" {
				if recovered != nil || w.Code != 500 || w.Header().Get("Content-Encoding") != "" || !strings.Contains(w.Body.String(), `"code":"common.internal"`) || strings.Contains(w.Body.String(), "panic-secret") {
					t.Fatalf("panic response=%d %s, panic=%v", w.Code, w.Body, recovered)
				}
			} else if recovered != http.ErrAbortHandler || strings.Contains(w.Body.String(), `"code":"common.internal"`) {
				t.Fatalf("committed/aborted response changed: %s, panic=%v", w.Body, recovered)
			}
		})
	}
}

func TestInformationalResponse(t *testing.T) {
	t.Parallel()
	handler := testHandler(testLogs(t), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusNoContent)
	}))
	server := httptest.NewServer(handler)
	defer server.Close()
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status after 103: %d", resp.StatusCode)
	}
}

func testHandler(logs *xlog.Loggers, next http.Handler) *gin.Engine {
	engine := gin.New()
	engine.Use(Middleware(logs))
	engine.GET("/*path", gin.WrapH(next))
	return engine
}

// localTimeChildEnv marks the test subprocess that runs assertions under TZ.
const localTimeChildEnv = "MORNING_HTTP_TZ_CHILD"

// TestWriteEmitsLocalTimes verifies that response times use the local time zone.
// Set time.Local in an isolated subprocess because Windows does not use TZ:
// background goroutines still alive in the same process (such as the log rotation mill calling time.Now) read time.Local,
// which would race with the test writing the global variable.
func TestWriteEmitsLocalTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	if _, err := time.LoadLocation("Asia/Shanghai"); err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	if os.Getenv(localTimeChildEnv) == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWriteEmitsLocalTimes$", "-test.v")
		cmd.Env = append(os.Environ(), "TZ=Asia/Shanghai", localTimeChildEnv+"=1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("local time subprocess: %v\n%s", err, output)
		}
		if !strings.Contains(string(output), "--- PASS: TestWriteEmitsLocalTimes") {
			t.Fatalf("local time subprocess did not run the assertion: %s", output)
		}
		return
	}
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	time.Local = location
	if got := time.Local.String(); got != "Asia/Shanghai" {
		t.Fatalf("subprocess TZ not applied: %q", got)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	at := time.Date(2026, 10, 20, 15, 58, 15, 0, time.UTC)
	JSON(c, 200, struct {
		At    time.Time `json:"at"`
		Empty time.Time `json:"empty,omitzero"`
		Items []string  `json:"items"`
	}{At: at, Items: []string{}})
	if got, want := strings.TrimSpace(w.Body.String()), `{"code":"ok","data":{"at":"2026-10-20T23:58:15+08:00","items":[]}}`; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestMiddlewareAccessLogClientGone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logs, err := xlog.Open(xlog.LogConfig{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })

	engine := gin.New()
	engine.Use(Middleware(logs))
	engine.GET("/ok", func(c *gin.Context) {
		Success(c, map[string]string{"ok": "1"})
	})
	engine.GET("/canceled", func(c *gin.Context) {
		c.Status(http.StatusServiceUnavailable)
	})
	engine.GET("/timeout", func(c *gin.Context) {
		c.Status(http.StatusGatewayTimeout)
	})

	wOK := httptest.NewRecorder()
	engine.ServeHTTP(wOK, httptest.NewRequest(http.MethodGet, "/ok", nil))

	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	wCancel := httptest.NewRecorder()
	engine.ServeHTTP(wCancel, httptest.NewRequest(http.MethodGet, "/canceled", nil).WithContext(cancelCtx))

	timeoutCtx, timeoutCancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer timeoutCancel()
	wTimeout := httptest.NewRecorder()
	engine.ServeHTTP(wTimeout, httptest.NewRequest(http.MethodGet, "/timeout", nil).WithContext(timeoutCtx))

	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "api.log"))
	if err != nil {
		t.Fatal(err)
	}
	entriesByPath := map[string]map[string]any{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("unmarshal api.log line %q: %v", line, err)
		}
		if path, _ := entry["path"].(string); path != "" {
			entriesByPath[path] = entry
		}
	}

	okEntry, exists := entriesByPath["/ok"]
	if !exists {
		t.Fatalf("missing /ok access log in %s", data)
	}
	if _, hasClientGone := okEntry["clientGone"]; hasClientGone {
		t.Fatalf("normal request must not log clientGone: %v", okEntry)
	}

	cancelEntry, exists := entriesByPath["/canceled"]
	if !exists {
		t.Fatalf("missing /canceled access log in %s", data)
	}
	if gone, _ := cancelEntry["clientGone"].(bool); !gone {
		t.Fatalf("canceled request must log clientGone=true: %v", cancelEntry)
	}
	for _, field := range []string{"method", "path", "status", "bytes", "aborted", "latency"} {
		if _, ok := cancelEntry[field]; !ok {
			t.Fatalf("canceled access log missing existing field %q: %v", field, cancelEntry)
		}
	}

	timeoutEntry, exists := entriesByPath["/timeout"]
	if !exists {
		t.Fatalf("missing /timeout access log in %s", data)
	}
	if _, hasClientGone := timeoutEntry["clientGone"]; hasClientGone {
		t.Fatalf("deadline-exceeded request must not log clientGone: %v", timeoutEntry)
	}
}
