package tool

import (
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/testutil"
)

// TestHTTPWriteDoesNotReplayAfterConnectionLoss drops the response after the write commits, leaving its outcome unknown to the caller.
func TestHTTPWriteDoesNotReplayAfterConnectionLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, key string
		readOnly          bool
		redirect          int
	}{
		{name: "POST", method: http.MethodPost},
		{name: "Idempotency-Key", method: http.MethodPost, key: "Idempotency-Key"},
		{name: "X-Idempotency-Key", method: http.MethodPost, key: "X-Idempotency-Key"},
		{name: "effectful GET", method: http.MethodGet},
		{name: "read-only retry retained", method: http.MethodGet, readOnly: true},
		{name: "redirected POST", method: http.MethodPost, key: "Idempotency-Key", redirect: http.StatusTemporaryRedirect},
		{name: "redirected effectful GET", method: http.MethodGet, redirect: http.StatusTemporaryRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var ledger []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/warm" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if tc.redirect != 0 && r.URL.Path == "/" {
					w.Header().Set("Location", "/write?item=original")
					w.WriteHeader(tc.redirect)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				item := string(body)
				if tc.method == http.MethodGet {
					if len(body) != 0 || len(r.TransferEncoding) != 0 {
						t.Errorf("GET sent a body: %q, transfer encoding=%v", body, r.TransferEncoding)
					}
					item = r.URL.Query().Get("item")
				}
				if r.Method != tc.method || tc.key != "" && r.Header.Get(tc.key) != "original" {
					t.Errorf("request changed: %s headers=%v", r.Method, r.Header)
				}
				mu.Lock()
				ledger = append(ledger, item)
				first := len(ledger) == 1
				mu.Unlock()
				if first {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
					return
				}
				io.WriteString(w, "result")
			}))
			defer server.Close()
			client := server.Client()
			response, err := client.Get(server.URL + "/warm")
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			cfg := HTTPToolConfig{URL: server.URL, Method: tc.method, ReadOnly: tc.readOnly, InputSchema: jsontext.Value(`{"type":"object"}`)}
			if tc.key != "" {
				cfg.Headers = []llm.Header{{Name: tc.key, Value: "original"}}
			}
			selected, err := ResolveHTTP("write_effect", "Write effect", "", cfg)
			if err != nil {
				t.Fatal(err)
			}
			text, callErr := (&HTTP{Client: client}).Execute(t.Context(), selected, jsontext.Value(`{"item":"original"}`))
			want := []string{`{"item":"original"}`}
			if tc.method == http.MethodGet {
				want = []string{"original"}
			}
			if tc.readOnly {
				want = append(want, want[0])
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(ledger, want) {
				t.Fatalf("effect ledger = %q, want %q", ledger, want)
			}
			if tc.readOnly && (callErr != nil || text != "result") || !tc.readOnly && (callErr == nil || IsCorrectable(callErr)) {
				t.Fatalf("result=%q error=%v, readOnly=%v", text, callErr, tc.readOnly)
			}
		})
	}
}

func TestHTTPWriteFollowsRedirect(t *testing.T) {
	t.Parallel()
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var mu sync.Mutex
			var ledger []string
			receipt := status == 301 || status == 302 || status == 303
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if r.URL.Path == "/entry" || !receipt {
					if r.Method != http.MethodPost || string(body) != `{"item":"original"}` {
						t.Errorf("write request: method=%s body=%q", r.Method, body)
					}
				} else if r.Method != http.MethodGet || len(body) != 0 || len(r.TransferEncoding) != 0 {
					t.Errorf("receipt request: method=%s body=%q transfer encoding=%v", r.Method, body, r.TransferEncoding)
				}
				switch r.URL.Path {
				case "/entry":
					if receipt {
						mu.Lock()
						ledger = append(ledger, string(body))
						mu.Unlock()
					}
					w.Header().Set("Location", "/result")
					w.WriteHeader(status)
				case "/result":
					if !receipt {
						mu.Lock()
						ledger = append(ledger, string(body))
						mu.Unlock()
					}
					io.WriteString(w, "receipt-original")
				default:
					t.Errorf("unexpected request path %q", r.URL.Path)
				}
			}))
			defer server.Close()
			selected, err := ResolveHTTP("write_effect", "Write effect", "", HTTPToolConfig{URL: server.URL + "/entry", Method: http.MethodPost, InputSchema: jsontext.Value(`{"type":"object"}`)})
			if err != nil {
				t.Fatal(err)
			}
			text, callErr := (&HTTP{Client: server.Client()}).Execute(t.Context(), selected, jsontext.Value(`{"item":"original"}`))
			mu.Lock()
			defer mu.Unlock()
			if text != "receipt-original" || callErr != nil || !slices.Equal(ledger, []string{`{"item":"original"}`}) {
				t.Fatalf("result=%q error=%v effect ledger=%q; want successful receipt and exactly one write", text, callErr, ledger)
			}
		})
	}
}

func TestHTTPWriteDoesNotReplayHTTP2Reset(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			var mu sync.Mutex
			var ledger []string
			address, client := testutil.HTTP2RefusedAfterBody(t, func(body []byte) {
				mu.Lock()
				defer mu.Unlock()
				ledger = append(ledger, string(body))
			})
			selected, err := ResolveHTTP("write_effect", "Write effect", "", HTTPToolConfig{URL: address, Method: method, InputSchema: jsontext.Value(`{"type":"object"}`)})
			if err != nil {
				t.Fatal(err)
			}
			_, callErr := (&HTTP{Client: client}).Execute(t.Context(), selected, jsontext.Value(`{"item":"original"}`))
			want := `{"item":"original"}`
			if method == http.MethodGet {
				want = ""
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(ledger, []string{want}) {
				t.Fatalf("effect ledger = %q, want exactly one original write", ledger)
			}
			if callErr == nil || IsCorrectable(callErr) {
				t.Fatalf("lost outcome did not fail the write: %v", callErr)
			}
		})
	}
}
