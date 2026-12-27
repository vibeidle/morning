package mcpclient

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestValidateEndpointURL(t *testing.T) {
	t.Parallel()

	valid := []string{
		"http://127.0.0.1:3425/mcp",
		"https://mcp.example.com/v1/mcp?tenant=acme",
		"http://localhost:8080/mcp",
		"http://[::1]:8080/mcp",
	}
	for _, raw := range valid {
		u, err := ValidateEndpointURL(raw)
		if err != nil {
			t.Errorf("ValidateEndpointURL(%q) unexpected error: %v", raw, err)
		}
		if u == nil {
			t.Errorf("ValidateEndpointURL(%q) returned nil URL", raw)
		}
	}

	invalid := []string{
		"",
		"   ",
		"ftp://example.com/mcp",
		"stdio://local-cmd",
		"file:///tmp/mcp",
		"http:///no-host",
		"https://",
		"http://user:pass@localhost:8080/mcp",
		"https://token@example.com/mcp",
		"://bad-url",
	}
	for _, raw := range invalid {
		if _, err := ValidateEndpointURL(raw); err == nil {
			t.Errorf("ValidateEndpointURL(%q) expected error, got nil", raw)
		} else if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("ValidateEndpointURL(%q) expected ErrInvalidArgument, got %v", raw, err)
		}
	}
}

func TestIsBlockedMetadataIP(t *testing.T) {
	t.Parallel()

	blocked := []string{
		"169.254.169.254",
		"169.254.0.1",
		"::ffff:169.254.169.254",
		"fe80::1",
		"fe80::1%en0",
		"ff02::1",
		"224.0.0.1",
		"100.100.100.200",
		"::ffff:100.100.100.200",
		"0.0.0.0",
		"::",
	}
	for _, raw := range blocked {
		ip := netip.MustParseAddr(raw)
		if !isBlockedMetadataIP(ip) {
			t.Errorf("isBlockedMetadataIP(%s) = false, want true", raw)
		}
	}

	allowed := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.5",
		"172.16.1.10",
		"192.168.1.50",
		"fc00::1",
		"8.8.8.8",
		"100.100.100.201",
	}
	for _, raw := range allowed {
		ip := netip.MustParseAddr(raw)
		if isBlockedMetadataIP(ip) {
			t.Errorf("isBlockedMetadataIP(%s) = true, want false", raw)
		}
	}
}

func TestSecretRedactorSanitizesURLAndEscapedSecrets(t *testing.T) {
	t.Parallel()

	redactor := NewSecretRedactor(
		"https://mcp.example.com/v1/mcp?api_key=secret123&mode=fast",
		map[string]string{
			"Authorization": "Bearer tok_abc/xyz+1",
			"X-Api-Key":     "key with spaces",
		},
		"extra_secret_999",
	)

	rawErr := fmt.Errorf("sending tools/call: %w", &url.Error{
		Op:  "Post",
		URL: "https://mcp.example.com/v1/mcp?api_key=secret123&mode=fast",
		Err: stderrors.New("upstream rejected Bearer tok_abc/xyz+1 and " + url.QueryEscape("key with spaces") + " and " + url.PathEscape("tok_abc/xyz+1") + " and extra_secret_999"),
	})

	sanitized := redactor.SanitizeError(rawErr)
	for _, forbidden := range []string{
		"secret123",
		"tok_abc/xyz+1",
		"key with spaces",
		url.QueryEscape("key with spaces"),
		url.PathEscape("tok_abc/xyz+1"),
		"extra_secret_999",
		"https://mcp.example.com",
	} {
		if strings.Contains(sanitized, forbidden) {
			t.Errorf("SanitizeError leaked %q in %q", forbidden, sanitized)
		}
	}
	if !strings.Contains(sanitized, "[REDACTED]") {
		t.Errorf("SanitizeError expected [REDACTED] marker in %q", sanitized)
	}
}

func TestSSRFBlockedBeforeProxyAndLoopbackBypassesProxy(t *testing.T) {
	var proxyHits atomic.Int64
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("via-proxy"))
	}))
	defer proxySrv.Close()

	var localHits atomic.Int64
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localHits.Add(1)
		if gotUA := r.Header.Get("User-Agent"); gotUA != "morning/test" {
			t.Errorf("unexpected User-Agent: %q", gotUA)
		}
		if gotOrigin := r.Header.Get("Origin"); gotOrigin != "" {
			t.Errorf("unexpected Origin header: %q", gotOrigin)
		}
		if gotSec := r.Header.Get("Sec-Fetch-Mode"); gotSec != "" {
			t.Errorf("unexpected Sec-Fetch-Mode header: %q", gotSec)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("direct-local"))
	}))
	defer localSrv.Close()

	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("http_proxy", proxySrv.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	client := newMCPHTTPClient("test", map[string]string{
		"Origin":         "https://evil.example",
		"Sec-Fetch-Mode": "cors",
		"X-Custom-Auth":  "ok-val",
	}, MaxHTTPResponseBytes)

	for _, blockedURL := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://100.100.100.200/latest/meta-data",
	} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, blockedURL, nil)
		if err != nil {
			t.Fatalf("NewRequest(%s): %v", blockedURL, err)
		}
		resp, err := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Fatalf("expected SSRF block for %s, got nil error", blockedURL)
		}
		if !errors.Is(err, errors.ErrPermissionDenied) {
			t.Errorf("expected ErrPermissionDenied for %s, got %v", blockedURL, err)
		}
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("expected 0 proxy hits for blocked metadata IPs, got %d", proxyHits.Load())
	}

	localURL, err := url.Parse(localSrv.URL)
	if err != nil {
		t.Fatalf("parse localSrv URL: %v", err)
	}
	localhostURL := "http://localhost:" + localURL.Port() + "/mcp"

	for _, target := range []string{localSrv.URL + "/mcp", localhostURL} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatalf("NewRequest(%s): %v", target, err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request to %s failed: %v", target, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "direct-local" {
			t.Errorf("request to %s got body %q, want direct-local", target, string(body))
		}
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("expected 0 proxy hits for loopback requests, got %d", proxyHits.Load())
	}
	if localHits.Load() != 2 {
		t.Fatalf("expected 2 direct local hits, got %d", localHits.Load())
	}
}

func TestLimitedReadCloserExactBoundary(t *testing.T) {
	t.Parallel()

	exact := &limitedReadCloser{
		rc:    io.NopCloser(strings.NewReader("12345")),
		limit: 5,
	}
	got, err := io.ReadAll(exact)
	if err != nil {
		t.Fatalf("exact limit read failed: %v", err)
	}
	if string(got) != "12345" {
		t.Fatalf("got %q, want 12345", string(got))
	}

	over := &limitedReadCloser{
		rc:    io.NopCloser(strings.NewReader("123456")),
		limit: 5,
	}
	_, err = io.ReadAll(over)
	if !errors.Is(err, errors.ErrContentTooLarge) {
		t.Fatalf("expected ErrContentTooLarge, got %v", err)
	}
}

func TestCallObserverResponseTooLargeContentLengthAndStreamed(t *testing.T) {
	t.Parallel()

	const limit int64 = 64
	oversized := strings.Repeat("X", int(limit)+32)
	withinLimit := strings.Repeat("Y", int(limit))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/content-length":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(oversized)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(oversized))
		case "/streamed":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte(oversized[:32]))
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = w.Write([]byte(oversized[32:]))
		case "/ok":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(withinLimit))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newMCPHTTPClient("test", nil, limit)

	t.Run("content_length_exceeds_limit", func(t *testing.T) {
		obs := &callObserver{}
		req, err := http.NewRequestWithContext(withCallObserver(context.Background(), obs), http.MethodPost, srv.URL+"/content-length", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		resp, err := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, errors.ErrContentTooLarge) {
			t.Fatalf("expected ErrContentTooLarge, got %v", err)
		}
		if !obs.responseTooLarge.Load() {
			t.Fatal("expected obs.responseTooLarge to be true when Content-Length exceeds limit")
		}
	})

	t.Run("streamed_body_exceeds_limit", func(t *testing.T) {
		obs := &callObserver{}
		req, err := http.NewRequestWithContext(withCallObserver(context.Background(), obs), http.MethodPost, srv.URL+"/streamed", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do failed before body read: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.ContentLength != -1 {
			t.Fatalf("expected chunked streamed response with ContentLength=-1, got %d", resp.ContentLength)
		}
		_, err = io.ReadAll(resp.Body)
		if !errors.Is(err, errors.ErrContentTooLarge) {
			t.Fatalf("expected ErrContentTooLarge reading streamed body, got %v", err)
		}
		if !obs.responseTooLarge.Load() {
			t.Fatal("expected obs.responseTooLarge to be true when streamed body exceeds limit")
		}
	})

	t.Run("within_limit_stays_false", func(t *testing.T) {
		obs := &callObserver{}
		req, err := http.NewRequestWithContext(withCallObserver(context.Background(), obs), http.MethodPost, srv.URL+"/ok", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("io.ReadAll failed: %v", err)
		}
		if string(body) != withinLimit {
			t.Fatalf("unexpected body length: got %d want %d", len(body), len(withinLimit))
		}
		if obs.responseTooLarge.Load() {
			t.Fatal("expected obs.responseTooLarge to remain false for response within limit")
		}
	})
}
