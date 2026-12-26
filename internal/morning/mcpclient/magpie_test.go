package mcpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverMagpieSuccessAndHeaders(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua := r.Header.Get("User-Agent")
		if !strings.HasPrefix(ua, "morning/") || strings.Contains(ua, "Mozilla") {
			t.Errorf("unexpected User-Agent: %q", ua)
		}
		if r.Header.Get("Origin") != "" {
			t.Errorf("unexpected Origin header: %q", r.Header.Get("Origin"))
		}
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "sec-fetch-") {
				t.Errorf("unexpected Sec-Fetch header: %q", k)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1":
			_, _ = w.Write([]byte(`{"name":"magpie","version":"0.9.1","mcp_hub":true}`))
		case "/v1/magpie/mcp":
			_, _ = w.Write([]byte(`{
				"servers": [
					{"slug":"feishu","name":"Feishu","path":"/mcp/feishu","description":"Feishu docs"}
				],
				"signedIn": [
					{"slug":"github","title":"GitHub OAuth","path":"/mcp/github"}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse srv URL: %v", err)
	}
	gwFile := filepath.Join(t.TempDir(), "gateway.json")
	if err := os.WriteFile(gwFile, []byte(`{"addr":"0.0.0.0:`+u.Port()+`"}`), 0o600); err != nil {
		t.Fatalf("write gateway.json: %v", err)
	}

	res := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{
		Version:             "0.5.0",
		GatewayFileOverride: gwFile,
		ExistingURLs: map[string]string{
			"http://127.0.0.1:" + u.Port() + "/mcp/feishu":     "mcp_existing_feishu",
			"http://127.0.0.1:" + u.Port() + "/mcp/magpie/hub": "mcp_existing_hub",
		},
	})

	if !res.Found || res.RequiresKey || res.Error != "" {
		t.Fatalf("unexpected discover result: %+v", res)
	}
	if res.Version != "0.9.1" || !res.MCPHub {
		t.Fatalf("unexpected version/hub flags: %+v", res)
	}
	if len(res.Servers) != 1 || res.Servers[0].URL != "http://127.0.0.1:"+u.Port()+"/mcp/feishu" || res.Servers[0].ExistingServerID != "mcp_existing_feishu" {
		t.Fatalf("unexpected servers: %+v", res.Servers)
	}
	if len(res.SignedIn) != 1 || res.SignedIn[0].URL != "http://127.0.0.1:"+u.Port()+"/mcp/github" || res.SignedIn[0].Kind != "signed_in" {
		t.Fatalf("unexpected signedIn: %+v", res.SignedIn)
	}
	if res.Hub == nil {
		t.Fatal("expected Hub endpoint when mcp_hub=true")
	}
	wantHubURL := "http://127.0.0.1:" + u.Port() + "/mcp/magpie/hub"
	if res.Hub.Kind != "hub" || res.Hub.Slug != "magpie-hub" || res.Hub.Name != "Magpie MCP Hub" || res.Hub.URL != wantHubURL || res.Hub.SuggestedMode != "on_demand" || res.Hub.ExistingServerID != "mcp_existing_hub" {
		t.Fatalf("unexpected Hub endpoint: %+v", res.Hub)
	}
	if strings.Contains(res.Hub.URL, "?tools=") {
		t.Fatalf("Hub URL must not append ?tools=on-demand: %s", res.Hub.URL)
	}
}

func TestDiscoverMagpieAuthRequiredAndWithKey(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1":
			_, _ = w.Write([]byte(`{"name":"magpie","version":"1.0.0","mcp_hub":false}`))
		case "/v1/magpie/mcp":
			if r.Header.Get("Authorization") != "Bearer secret-local-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"servers":[{"slug":"obsidian","name":"Obsidian","path":"/mcp/obsidian"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	unauth := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{BaseURL: srv.URL})
	if !unauth.Found || !unauth.RequiresKey || unauth.Version != "1.0.0" || unauth.Hub != nil {
		t.Fatalf("expected Found=true RequiresKey=true, got %+v", unauth)
	}

	auth := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{
		BaseURL: srv.URL,
		APIKey:  "secret-local-key",
	})
	if !auth.Found || auth.RequiresKey || auth.Error != "" || len(auth.Servers) != 1 {
		t.Fatalf("expected authenticated discovery success, got %+v", auth)
	}
}

func TestDiscoverMagpieOfflineNonMagpieRedirectAndSSRF(t *testing.T) {
	t.Parallel()

	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"other-service","version":"2.0.0"}`))
	}))
	defer otherSrv.Close()

	nonMagpie := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{BaseURL: otherSrv.URL})
	if nonMagpie.Found {
		t.Fatalf("expected Found=false for non-magpie, got %+v", nonMagpie)
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherSrv.URL+"/v1", http.StatusFound)
	}))
	defer redirSrv.Close()

	redirRes := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{BaseURL: redirSrv.URL})
	if redirRes.Found {
		t.Fatalf("expected Found=false on redirect, got %+v", redirRes)
	}

	offlineSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	offlineURL := offlineSrv.URL
	offlineSrv.Close()

	offline := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{BaseURL: offlineURL})
	if offline.Found || offline.Error == "" {
		t.Fatalf("expected Found=false with error for offline gateway, got %+v", offline)
	}

	ssrf := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{BaseURL: "http://169.254.169.254"})
	if ssrf.Found || ssrf.Error == "" {
		t.Fatalf("expected SSRF block for metadata IP, got %+v", ssrf)
	}

	if got := normalizeGatewayAddr("[::]:3425"); got != "http://127.0.0.1:3425" {
		t.Fatalf("normalizeGatewayAddr([::]:3425) = %q, want http://127.0.0.1:3425", got)
	}
}

func TestDiscoverMagpieSignedInPrefersPathOverExternalURL(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1":
			_, _ = w.Write([]byte(`{"name":"magpie","version":"1.1.0","mcp_hub":false}`))
		case "/v1/magpie/mcp":
			_, _ = w.Write([]byte(`{
				"signedIn": [
					{"slug":"notion","name":"Notion","url":"https://mcp.notion.com","path":"/mcp/notion"},
					{"slug":"direct","name":"DirectOnly","url":"https://mcp.direct.example/mcp"}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	wantNotionURL := srv.URL + "/mcp/notion"
	res := DiscoverMagpie(context.Background(), MagpieDiscoverOptions{
		BaseURL: srv.URL,
		ExistingURLs: map[string]string{
			wantNotionURL: "mcp_notion_existing",
		},
	})
	if !res.Found || res.Error != "" {
		t.Fatalf("unexpected discover result: %+v", res)
	}
	if len(res.SignedIn) != 2 {
		t.Fatalf("expected 2 signedIn endpoints, got %d: %+v", len(res.SignedIn), res.SignedIn)
	}
	if res.SignedIn[0].URL != wantNotionURL || res.SignedIn[0].ExistingServerID != "mcp_notion_existing" {
		t.Fatalf("signedIn with both url and path must prefer baseURL+path: got %+v, want URL %q", res.SignedIn[0], wantNotionURL)
	}
	if res.SignedIn[1].URL != "https://mcp.direct.example/mcp" {
		t.Fatalf("signedIn with empty path must fall back to url: got %+v", res.SignedIn[1])
	}
}
