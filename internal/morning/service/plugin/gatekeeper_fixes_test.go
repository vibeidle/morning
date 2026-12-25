package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// TestGatekeeperM1SamePackageReentryPreservesCrossPluginIntersection verifies M1 path (a):
// A (without library.read) -> B.outer -> B.inner -> doc.read must stay denied with A's missing permission,
// while direct B.outer -> B.inner continues to succeed.
func TestGatekeeperM1SamePackageReentryPreservesCrossPluginIntersection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		if _, err := f.workspace.WriteFile(fixtureAdmin(t), model.WorkspaceFileWrite{
			Path:        "/notes/m1-secret.md",
			Content:     "TOP_SECRET_M1_CONTENT",
			IfNoneMatch: "*",
		}); err != nil {
			t.Fatal(err)
		}

		pkgB := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-pkg-b",
				Version:     "1.0.0",
				Description: "Provider with library.read and same-package nested tools",
				Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite},
				Tools: map[string]model.PluginTool{
					"outer": {
						Description: "Calls same-package inner tool",
						Script:      "outer.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"inner": {
						Description: "Reads secret doc",
						Script:      "inner.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"outer_write": {
						Description: "Calls same-package inner_write",
						Script:      "outer_write.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"inner_write": {
						Description: "Writes a doc",
						Script:      "inner_write.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"outer.js": []byte(`export default () => morning.call("m1-pkg-b.inner", {})`),
				"inner.js": []byte(`export default () => {
					try {
						const doc = morning.call("doc.read", { path: "/notes/m1-secret.md" });
						return { ok: true, content: doc.content || JSON.stringify(doc) };
					} catch (e) {
						return { ok: false, error: String(e) };
					}
				}`),
				"outer_write.js": []byte(`export default () => morning.call("m1-pkg-b.inner_write", {})`),
				"inner_write.js": []byte(`export default () => {
					try {
						morning.call("doc.write", { path: "/notes/m1-ro-bypass.md", requestID: morning.context.requestID, content: "BAD" });
						return { ok: true };
					} catch (e) {
						return { ok: false, error: String(e) };
					}
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, pkgB, ""); err != nil {
			t.Fatalf("Install m1-pkg-b: %v", err)
		}

		directOut, err := f.catalog.Call(f.ctx, "m1-pkg-b.outer", "", jsontext.Value(`{}`))
		if err != nil || !strings.Contains(directOut, `"ok":true`) || !strings.Contains(directOut, "TOP_SECRET_M1_CONTENT") {
			t.Fatalf("direct m1-pkg-b.outer -> m1-pkg-b.inner = %q, err=%v", directOut, err)
		}

		pkgA := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-pkg-a",
				Version:     "1.0.0",
				Description: "Caller without library.read",
				Tools: map[string]model.PluginTool{
					"call_b": {
						Description: "Calls B.outer",
						Script:      "call_b.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"call_b.js": []byte(`export default () => morning.call("m1-pkg-b.outer", {})`),
			},
		}
		if _, err := f.service.Install(f.ctx, pkgA, ""); err != nil {
			t.Fatalf("Install m1-pkg-a: %v", err)
		}

		outA, err := f.catalog.Call(f.ctx, "m1-pkg-a.call_b", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("m1-pkg-a.call_b unexpected fatal error: %v", err)
		}
		var res struct {
			OK      bool   `json:"ok"`
			Content string `json:"content"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal([]byte(outA), &res); err != nil {
			t.Fatalf("unmarshal m1-pkg-a.call_b output %q: %v", outA, err)
		}
		if res.OK || strings.Contains(outA, "TOP_SECRET_M1_CONTENT") {
			t.Fatalf("same-package re-entry bypassed A∩B intersection: %s", outA)
		}
		if !strings.Contains(res.Error, "m1-pkg-a") || !strings.Contains(res.Error, model.PluginPermLibraryRead) {
			t.Fatalf("error must identify calling plugin m1-pkg-a missing library.read, got: %q", res.Error)
		}

		pkgAReadOnly := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-pkg-a-ro",
				Version:     "1.0.0",
				Description: "Read-only caller with library.write",
				Permissions: []string{model.PluginPermLibraryWrite},
				Tools: map[string]model.PluginTool{
					"probe": {
						Description: "Read-only tool invoking writable B.outer_write",
						Script:      "probe.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"probe.js": []byte(`export default () => {
					try {
						return morning.call("m1-pkg-b.outer_write", {});
					} catch (e) {
						return { ok: false, error: String(e) };
					}
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, pkgAReadOnly, ""); err != nil {
			t.Fatalf("Install m1-pkg-a-ro: %v", err)
		}
		outRO, err := f.catalog.Call(f.ctx, "m1-pkg-a-ro.probe", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("m1-pkg-a-ro.probe unexpected fatal error: %v", err)
		}
		var roRes struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(outRO), &roRes); err != nil {
			t.Fatalf("unmarshal m1-pkg-a-ro.probe output %q: %v", outRO, err)
		}
		if roRes.OK {
			t.Fatalf("read-only outer tool bypassed writability intersection via same-package re-entry: %s", outRO)
		}
	})
}

// TestGatekeeperC1CrossHostRedirectSecondHopStripsCredentials verifies C1:
// origin.test -> sub.origin.test/one -> sub.origin.test/two must strip Authorization,
// Proxy-Authorization, and Cookie on BOTH hop 1 and hop 2 in http.fetch and sourceResolver.
func TestGatekeeperC1CrossHostRedirectSecondHopStripsCredentials(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		type seenHeaders struct {
			auth      string
			proxyAuth string
			cookie    string
		}
		var (
			mu   sync.Mutex
			seen = map[string]seenHeaders{}
		)
		record := func(key string, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			seen[key] = seenHeaders{
				auth:      r.Header.Get("Authorization"),
				proxyAuth: r.Header.Get("Proxy-Authorization"),
				cookie:    r.Header.Get("Cookie"),
			}
		}

		subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/one":
				record("hop1", r)
				http.Redirect(w, r, "http://sub.origin.test/two", http.StatusFound)
			case "/two":
				record("hop2", r)
				_, _ = io.WriteString(w, "FINAL_BODY")
			default:
				http.NotFound(w, r)
			}
		}))
		defer subSrv.Close()

		originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			record("origin", r)
			http.Redirect(w, r, "http://sub.origin.test/one", http.StatusFound)
		}))
		defer originSrv.Close()

		originAddr := originSrv.Listener.Addr().String()
		subAddr := subSrv.Listener.Addr().String()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		origDial := tr.DialContext
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			switch host {
			case "origin.test":
				return origDial(ctx, network, originAddr)
			case "sub.origin.test":
				return origDial(ctx, network, subAddr)
			default:
				return origDial(ctx, network, addr)
			}
		}
		f.service.httpFetchTransport = tr

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "c1-redirect-probe",
				Version:     "1.0.0",
				Description: "Probes two-hop subdomain redirect credential stripping",
				Permissions: []string{model.PluginPermNet},
				Tools: map[string]model.PluginTool{
					"run": {
						Description: "Fetch with credentials",
						Script:      "run.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"run.js": []byte(`export default () => morning.http.fetch("http://origin.test/start", {
					headers: {
						"Authorization": "Bearer TOP_SECRET",
						"Proxy-Authorization": "Basic c2VjcmV0",
						"Cookie": "sid=SECRET_COOKIE"
					}
				})`),
			},
		}
		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("install c1-redirect-probe: %v", err)
		}

		out, err := f.catalog.Call(f.ctx, "c1-redirect-probe.run", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("c1-redirect-probe.run: %v", err)
		}
		if !strings.Contains(out, "FINAL_BODY") {
			t.Fatalf("expected FINAL_BODY, got: %s", out)
		}

		mu.Lock()
		gotOrigin := seen["origin"]
		gotHop1 := seen["hop1"]
		gotHop2 := seen["hop2"]
		mu.Unlock()

		if gotOrigin.auth != "Bearer TOP_SECRET" || gotOrigin.cookie != "sid=SECRET_COOKIE" {
			t.Fatalf("origin did not receive initial credentials: %+v", gotOrigin)
		}
		if gotHop1.auth != "" || gotHop1.proxyAuth != "" || gotHop1.cookie != "" {
			t.Fatalf("hop 1 leaked credentials to subdomain: %+v", gotHop1)
		}
		if gotHop2.auth != "" || gotHop2.proxyAuth != "" || gotHop2.cookie != "" {
			t.Fatalf("hop 2 re-attached credentials to subdomain: %+v", gotHop2)
		}

		var portSeen = map[string]seenHeaders{}
		portSrv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/one":
				portSeen["hop1"] = seenHeaders{auth: r.Header.Get("Authorization"), cookie: r.Header.Get("Cookie")}
				http.Redirect(w, r, "/two", http.StatusFound)
			case "/two":
				portSeen["hop2"] = seenHeaders{auth: r.Header.Get("Authorization"), cookie: r.Header.Get("Cookie")}
				_, _ = io.WriteString(w, "PORT_FINAL")
			}
		}))
		defer portSrv2.Close()

		portSrv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, portSrv2.URL+"/one", http.StatusFound)
		}))
		defer portSrv1.Close()

		portBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "c1-port-probe",
				Version:     "1.0.0",
				Description: "Probes cross-port two-hop redirect",
				Permissions: []string{model.PluginPermNet},
				Tools: map[string]model.PluginTool{
					"run": {
						Description: "Fetch cross-port",
						Script:      "run.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"run.js": []byte(`export default input => morning.http.fetch(input.url, {
					headers: { "Authorization": "Bearer PORT_SECRET", "Cookie": "sid=PORT_COOKIE" }
				})`),
			},
		}
		if _, err := f.service.Install(f.ctx, portBundle, ""); err != nil {
			t.Fatalf("install c1-port-probe: %v", err)
		}
		portOut, err := f.catalog.Call(f.ctx, "c1-port-probe.run", "", raw(t, map[string]any{"url": portSrv1.URL + "/start"}))
		if err != nil || !strings.Contains(portOut, "PORT_FINAL") {
			t.Fatalf("c1-port-probe.run = %q, err=%v", portOut, err)
		}
		if portSeen["hop1"].auth != "" || portSeen["hop1"].cookie != "" {
			t.Fatalf("cross-port hop 1 leaked credentials: %+v", portSeen["hop1"])
		}
		if portSeen["hop2"].auth != "" || portSeen["hop2"].cookie != "" {
			t.Fatalf("cross-port hop 2 re-attached credentials: %+v", portSeen["hop2"])
		}
	})
}

// TestGatekeeperC1SourceResolverRedirectSecondHop verifies stripCrossHostRedirectCredentials
// and source.go CheckRedirect strip Authorization, Proxy-Authorization, and Cookie on second-hop redirects
// when target differs from via[0].URL even if it matches via[len(via)-1].URL.
func TestGatekeeperC1SourceResolverRedirectSecondHop(t *testing.T) {
	t.Parallel()

	reqOrigin, _ := http.NewRequest(http.MethodGet, "http://origin.test/start", nil)
	reqHop1, _ := http.NewRequest(http.MethodGet, "http://sub.origin.test/one", nil)
	reqHop2, _ := http.NewRequest(http.MethodGet, "http://sub.origin.test/two", nil)
	reqHop2.Header.Set("Authorization", "Bearer SECRET")
	reqHop2.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	reqHop2.Header.Set("Cookie", "sid=SECRET")

	stripCrossHostRedirectCredentials(reqHop2, []*http.Request{reqOrigin, reqHop1})
	if reqHop2.Header.Get("Authorization") != "" || reqHop2.Header.Get("Proxy-Authorization") != "" || reqHop2.Header.Get("Cookie") != "" {
		t.Fatalf("stripCrossHostRedirectCredentials did not strip hop 2 credentials: %+v", reqHop2.Header)
	}

	reqSame, _ := http.NewRequest(http.MethodGet, "http://origin.test/next", nil)
	reqSame.Header.Set("Authorization", "Bearer KEEP")
	stripCrossHostRedirectCredentials(reqSame, []*http.Request{reqOrigin})
	if reqSame.Header.Get("Authorization") != "Bearer KEEP" {
		t.Fatalf("same-origin redirect must keep Authorization, got %q", reqSame.Header.Get("Authorization"))
	}

	reqPort0, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/start", nil)
	reqPort1, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8081/one", nil)
	reqPort2, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8081/two", nil)
	reqPort2.Header.Set("Authorization", "Bearer PORT_SECRET")
	reqPort2.Header.Set("Cookie", "sid=PORT")
	stripCrossHostRedirectCredentials(reqPort2, []*http.Request{reqPort0, reqPort1})
	if reqPort2.Header.Get("Authorization") != "" || reqPort2.Header.Get("Cookie") != "" {
		t.Fatalf("cross-port hop 2 leaked credentials: %+v", reqPort2.Header)
	}
}

// TestGatekeeperC6NpmVersionsSortedSemVerDescending verifies C6:
// npm version listing sorts versions in SemVer 2.0.0 descending order (e.g. 0.10.0 before 0.9.0).
func TestGatekeeperC6NpmVersionsSortedSemVerDescending(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "c6-npm-demo",
				Version:     "0.10.0",
				Description: "SemVer sort test plugin",
				Tools: map[string]model.PluginTool{
					"ping": {
						Description: "Ping tool",
						Script:      "ping.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"ping.js": []byte(`export default () => ({ ok: true })`),
			},
		}
		tarData := buildTestTarGz(t, "package", bundle, 0)
		tarSRI := ComputeSRI256(tarData)

		var npmSrv *httptest.Server
		npmSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/c6-npm-demo":
				tarURL := npmSrv.URL + "/tarball.tgz"
				verEntry := map[string]any{
					"dist": map[string]any{
						"tarball":   tarURL,
						"integrity": tarSRI,
					},
				}
				versions := map[string]any{}
				for _, v := range []string{
					"0.2.0",
					"0.9.0",
					"0.10.0",
					"1.0.0-1",
					"1.0.0-alpha",
					"1.0.0-alpha.1",
					"1.0.0-beta.2",
					"1.0.0-beta.10",
					"1.0.0-rc.1",
					"1.0.0",
					"2.0.0",
				} {
					versions[v] = verEntry
				}
				payload := map[string]any{
					"dist-tags": map[string]string{"latest": "0.10.0"},
					"versions":  versions,
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.MarshalWrite(w, payload)
			case "/tarball.tgz":
				_, _ = w.Write(tarData)
			default:
				http.NotFound(w, r)
			}
		}))
		defer npmSrv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{npmRegistry: npmSrv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "npm:c6-npm-demo"); err != nil {
			t.Fatalf("InstallFromSource npm:c6-npm-demo: %v", err)
		}

		res, err := f.service.ListPluginVersions(f.ctx, "c6-npm-demo")
		if err != nil {
			t.Fatalf("ListPluginVersions: %v", err)
		}
		got := make([]string, 0, len(res.Versions))
		for _, v := range res.Versions {
			got = append(got, v.Version)
		}
		want := []string{
			"2.0.0",
			"1.0.0",
			"1.0.0-rc.1",
			"1.0.0-beta.10",
			"1.0.0-beta.2",
			"1.0.0-alpha.1",
			"1.0.0-alpha",
			"1.0.0-1",
			"0.10.0",
			"0.9.0",
			"0.2.0",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("npm versions order = %v, want %v", got, want)
		}

		u1, _ := url.Parse("http://127.0.0.1:8080/a")
		u2, _ := url.Parse("http://127.0.0.1:8081/a")
		if sameOriginHost(u1, u2) {
			t.Fatalf("expected different ports not to be sameOriginHost")
		}
	})
}

// TestGatekeeperC7SharedHTTPFetchTransport verifies C7:
// Service lazily initializes and reuses a shared http.Transport honoring ProxyFromEnvironment,
// while still allowing tests to inject a custom httpFetchTransport.
func TestGatekeeperC7SharedHTTPFetchTransport(t *testing.T) {
	t.Parallel()
	s := &Service{}
	tr1 := s.fetchTransport()
	tr2 := s.fetchTransport()
	if tr1 == nil {
		t.Fatal("fetchTransport returned nil")
	}
	if tr1 != tr2 {
		t.Fatalf("fetchTransport created distinct transports: %p vs %p", tr1, tr2)
	}
	httpTr, ok := tr1.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", tr1)
	}
	if httpTr.Proxy == nil {
		t.Fatal("shared transport must preserve ProxyFromEnvironment")
	}

	custom := newPluginHTTPTransport()
	custom.Proxy = nil
	s.httpFetchTransport = custom
	if got := s.fetchTransport(); got != custom {
		t.Fatalf("injected httpFetchTransport was not honored: got %p, want %p", got, custom)
	}
}

// TestGatekeeperC4ManifestSyntaxLineCol verifies C4:
// JSON syntax errors in plugin.json report 1-based line:col alongside the underlying parser error.
func TestGatekeeperC4ManifestSyntaxLineCol(t *testing.T) {
	t.Parallel()
	broken := []byte("{\n  \"name\": \"broken\",\n  \"description\": \"bad\",\n  \"skills\": [,\n}\n")
	var manifest model.PluginManifest
	err := decodeManifest(broken, &manifest)
	if err == nil {
		t.Fatal("expected syntax error for broken plugin.json")
	}
	if !strings.Contains(err.Error(), "plugin.json:4:") {
		t.Fatalf("expected plugin.json:4:<col> in error, got %q", err.Error())
	}
}
