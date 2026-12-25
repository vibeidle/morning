package tool

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestHTTPFailureRequiresReadOnlyExecutionForCorrection(t *testing.T) {
	t.Parallel()
	for _, readOnly := range []bool{false, true} {
		for _, status := range []int{http.StatusOK, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("readOnly=%v/status=%d", readOnly, status), func(t *testing.T) {
				var effects []string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !readOnly {
						effects = append(effects, "write")
					}
					w.WriteHeader(status)
					fmt.Fprint(w, "fixture reply")
				}))
				defer server.Close()
				selected, err := ResolveHTTP("fixture", "Fixture", "", HTTPToolConfig{URL: server.URL, Method: "POST", ReadOnly: readOnly, InputSchema: jsontext.Value(`{"type":"object"}`)})
				if err != nil {
					t.Fatal(err)
				}
				text, err := (&HTTP{Client: server.Client()}).Execute(t.Context(), selected, jsontext.Value(`{}`))
				wantCorrectable := readOnly && status != http.StatusOK && status != http.StatusUnauthorized && status != http.StatusForbidden
				if IsCorrectable(err) != wantCorrectable || (err == nil) != (status == http.StatusOK) {
					t.Fatalf("text=%q error=%v correctable=%v", text, err, IsCorrectable(err))
				}
				if !readOnly && len(effects) != 1 {
					t.Fatalf("write effect missing: %v", effects)
				}
			})
		}
	}
}

func TestHTTPResultAtSizeLimit(t *testing.T) {
	body := strings.Repeat("x", 16<<20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	selected, err := ResolveHTTP("fixture", "Fixture", "", HTTPToolConfig{URL: server.URL, Method: "GET", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)})
	if err != nil {
		t.Fatal(err)
	}
	text, err := (&HTTP{Client: server.Client()}).Execute(t.Context(), selected, jsontext.Value(`{}`))
	if err != nil || text != body {
		t.Fatalf("16 MiB result was not preserved: length=%d err=%v", len(text), err)
	}
}

type deadlineTransport struct{}

func (deadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(deadlineReader{ctx: req.Context()})}, nil
}

type deadlineReader struct{ ctx context.Context }

func (r deadlineReader) Read([]byte) (int, error) {
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func TestHTTPBodyDeadlineIsFatal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		selected, err := ResolveHTTP("fixture", "Fixture", "", HTTPToolConfig{URL: "http://fixture.invalid", Method: "GET", ReadOnly: true, TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)})
		if err != nil {
			t.Fatal(err)
		}
		text, err := (&HTTP{Client: &http.Client{Transport: deadlineTransport{}}}).Execute(t.Context(), selected, jsontext.Value(`{}`))
		if text != "" || !errors.Is(err, context.DeadlineExceeded) || IsCorrectable(err) {
			t.Fatalf("body deadline did not remain fatal: text=%q err=%v", text, err)
		}
	})
}

func TestHTTPInvalidEncodingHook(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		body        string
		wantInvalid bool
	}{
		{name: "unquoted_invalid_utf8", body: "\xff\xfetoken=synth-r4", wantInvalid: true},
		{name: "quoted_invalid_utf8_bom", body: "\"\xff\xfetoken=synth-r4\"", wantInvalid: true},
		{name: "quoted_invalid_utf8_latin1", body: "\"caf\xe9 token=synth-r6\"", wantInvalid: true},
		{name: "json_value_invalid_utf8", body: "{\"message\":\"caf\xe9 token=synth-r6\"}", wantInvalid: true},
		{name: "json_key_invalid_utf8", body: "{\"to\xe9ken\":\"synth-r6\"}", wantInvalid: true},
		{name: "utf16le_raw_nul", body: "t\x00o\x00k\x00e\x00n\x00=\x00s\x00", wantInvalid: true},
		{name: "nul_delimited_octet_stream", body: "status=ok\x00token=synth-r4\x00", wantInvalid: true},
		{name: "valid_json_literal_fffd", body: "{\"id\":42,\"note\":\"A\ufffdB\"}", wantInvalid: false},
		{name: "valid_json_escaped_fffd", body: `{"id":42,"note":"A\ufffdB"}`, wantInvalid: false},
		{name: "valid_json_literal_del", body: "{\"id\":42,\"note\":\"A\x7fB\"}", wantInvalid: false},
		{name: "valid_json_escaped_del", body: `{"id":42,"note":"A\u007fB"}`, wantInvalid: false},
		{name: "valid_json_cjk_and_escaped_nul", body: `{"msg":"你好 a\u0000b"}`, wantInvalid: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			selected, err := ResolveHTTP("fixture", "Fixture", "", HTTPToolConfig{
				URL:         server.URL,
				Method:      "POST",
				ReadOnly:    false,
				InputSchema: jsontext.Value(`{"type":"object"}`),
			})
			if err != nil {
				t.Fatal(err)
			}

			var triggered bool
			ctx := WithInvalidEncodingHook(t.Context(), func() {
				triggered = true
			})
			got, err := (&HTTP{Client: server.Client()}).Execute(ctx, selected, jsontext.Value(`{}`))
			if err != nil {
				t.Fatalf("Execute(%s) err = %v", tc.name, err)
			}
			if triggered != tc.wantInvalid {
				t.Fatalf("invalidEncodingHook(%s) = %v, want %v (got=%q)", tc.name, triggered, tc.wantInvalid, got)
			}
			if !tc.wantInvalid && got != tc.body {
				t.Fatalf("Execute(%s) = %q, want %q", tc.name, got, tc.body)
			}
		})
	}
}
