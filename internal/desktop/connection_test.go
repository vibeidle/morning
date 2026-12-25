package desktop

import (
	"context"
	stderrors "errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/spf13/viper"

	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
)

func nativeTestService(t *testing.T) (context.Context, string, *http.Client) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: real service opens databases")
	}
	home, err := os.MkdirTemp("", "m400-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	cfg := conf.Config{Home: home}
	v := viper.New()
	cfg.SetDefaults(v)
	if err := v.Unmarshal(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.HTTPAddrExplicit = true
	cfg.Log.Level = "disabled"
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- morning.RunReady(ctx, cfg, func(*morning.Service) { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("service: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	client := socketClient(home)
	t.Cleanup(client.CloseIdleConnections)
	return ctx, home, client
}

func TestSocketIdentity(t *testing.T) {
	ctx, _, client := nativeTestService(t)
	var got struct {
		Kind string `json:"kind"`
	}
	if err := socketJSON(ctx, client, "GET", "/api/v1/me", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "local_admin" {
		t.Fatalf("socket identity = %q, want credential-free local_admin", got.Kind)
	}
}

func TestSocketAPICheck(t *testing.T) {
	ctx, _, client := nativeTestService(t)
	path := "/api/v1/local-agents/claude"
	if err := socketJSON(ctx, client, "PUT", path, map[string]any{"enabled": false}, nil); err != nil {
		t.Fatal(err)
	}
	err := socketJSON(ctx, client, "PUT", path, map[string]any{"enabled": false, "unexpected": true}, nil)
	if e, ok := stderrors.AsType[*socketError](err); !ok || e.status != 400 {
		t.Fatalf("API must reject unsupported input with HTTP 400; got %v", err)
	}
}

func TestConnectionReasonLanguage(t *testing.T) {
	t.Parallel()
	client := socketClient(t.TempDir())
	defer client.CloseIdleConnections()
	_, socketErr := readLocalAgents(t.Context(), client)
	uiSocketErr, ok := stderrors.AsType[uiError](socketErr)
	if !ok {
		t.Fatalf("missing socket error = %v, want uiError", socketErr)
	}
	for _, tc := range []struct {
		name   string
		err    uiError
		en, zh string
	}{
		{"control socket", uiSocketErr, "Cannot reach the service control socket.", "无法连接服务控制套接字。"},
		{"connection lost", uiError(locales.Messages.ConnectionLost), "Connection to the local service was lost.", "与本地服务的连接已断开。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err(locales.In("en")); got != tc.en {
				t.Errorf("en = %q, want %q", got, tc.en)
			}
			if got := tc.err(locales.In("zh-Hans")); got != tc.zh {
				t.Errorf("zh-Hans = %q, want %q", got, tc.zh)
			}
		})
	}
}

func TestReadLocalAgentsEnvelopeValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		body      string
		wantErr   bool
		wantCount int
	}{
		{
			name:      "valid-ok",
			body:      `{"code":"ok","data":{"items":[{"agent":"codex","title":"Codex","enabled":true,"online":true}]}}`,
			wantErr:   false,
			wantCount: 1,
		},
		{
			name:    "missing-code-rejected",
			body:    `{"data":{"items":[{"agent":"codex","title":"Codex"}]}}`,
			wantErr: true,
		},
		{
			name:    "numeric-zero-rejected",
			body:    `{"code":0,"data":{"items":[{"agent":"codex","title":"Codex"}]}}`,
			wantErr: true,
		},
		{
			name:    "error-code-rejected",
			body:    `{"code":"common.internal","message":"Service error"}`,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(tc.body)),
				}, nil
			})}
			items, err := readLocalAgents(t.Context(), client)
			if (err != nil) != tc.wantErr {
				t.Fatalf("readLocalAgents(%s): err=%v wantErr=%v items=%+v", tc.body, err, tc.wantErr, items)
			}
			if !tc.wantErr && len(items) != tc.wantCount {
				t.Fatalf("items=%+v wantCount=%d", items, tc.wantCount)
			}
		})
	}
}
