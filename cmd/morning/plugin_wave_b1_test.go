package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/platform"
)

// TestWaveB1CLIDevCallUIHandlersAndShotReadOnlyScope verifies A3:
//   - morning plugin dev call --ui <pkg> accepts camelCase (getStatus) and hyphenated (get-status) export names
//     and routes to the plugin view call endpoint with X-Morning-View header;
//   - shot read-only proxy delegates ui.server handler read-only enforcement to backend via X-Morning-View-Scope: write=0
//     without a local hardcoded readonly allowlist.
func TestWaveB1CLIDevCallUIHandlersAndShotReadOnlyScope(t *testing.T) {
	var seenPaths []string
	var seenOps []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		var body struct {
			Name string         `json:"name"`
			Args jsontext.Value `json:"args"`
		}
		_ = json.UnmarshalRead(r.Body, &body)
		seenOps = append(seenOps, body.Name)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"handler\":\"` + body.Name + `\",\"ok\":true}"}}`))
	}))
	defer srv.Close()

	client, err := platform.New(srv.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	for _, handlerName := range []string{"getStatus", "get-status"} {
		out, err := invokePluginDevFunction(t.Context(), client, "ui-demo", handlerName, jsontext.Value(`{"x":1}`), true)
		if err != nil {
			t.Fatalf("invokePluginDevFunction(--ui, %q): %v", handlerName, err)
		}
		if !strings.Contains(out, handlerName) {
			t.Fatalf("output for %q = %q", handlerName, out)
		}
	}
	if len(seenPaths) != 2 || seenPaths[0] != "/api/v1/views/plugin/ui-demo/call" || seenPaths[1] != "/api/v1/views/plugin/ui-demo/call" {
		t.Fatalf("unexpected UI call paths: %v", seenPaths)
	}
	if seenOps[0] != "getStatus" || seenOps[1] != "get-status" {
		t.Fatalf("unexpected operations: %v", seenOps)
	}

	if reason := checkShotReadOnlyPolicy(http.MethodPost, "/api/v1/views/plugin/ui-demo/call", []byte(`{"name":"getStatus","args":{}}`), "ui-demo"); reason != "" {
		t.Fatalf("shot policy must delegate ui.server handler read-only check to backend, got denial: %q", reason)
	}
	if reason := checkShotReadOnlyPolicy(http.MethodPost, "/api/v1/views/plugin/ui-demo/call", []byte(`{"name":"custom-hyphen-op","args":{}}`), "ui-demo"); reason != "" {
		t.Fatalf("shot policy must allow hyphenated handler to reach backend write=0 gate, got denial: %q", reason)
	}
	// Verify shot loopback proxy attaches X-Morning-View-Scope: write=0.
	var gotScopeHeader, gotViewHeader string
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotScopeHeader = r.Header.Get("X-Morning-View-Scope")
		gotViewHeader = r.Header.Get("X-Morning-View")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{}"}}`))
	}))
	defer upstreamSrv.Close()
	upClient, err := platform.New(upstreamSrv.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	defer upClient.Close()

	loop, err := startShotLoopbackServer(shotTargetView{
		PluginName: "ui-demo",
		Upstream:   upClient,
	}, "light")
	if err != nil {
		t.Fatal(err)
	}
	defer loop.Close()

	resp, err := http.Post(loop.APIBaseURL()+"/api/v1/views/plugin/ui-demo/call", "application/json", bytes.NewBufferString(`{"name":"getStatus","args":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("shot proxy status = %d, want 200", resp.StatusCode)
	}
	if gotScopeHeader != "write=0" || gotViewHeader != "plugin:ui-demo" {
		t.Fatalf("shot proxy headers: X-Morning-View-Scope=%q X-Morning-View=%q", gotScopeHeader, gotViewHeader)
	}
}
