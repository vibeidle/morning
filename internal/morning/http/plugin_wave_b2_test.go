package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	eventsservice "github.com/vibeidle/morning/internal/morning/service/events"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	viewservice "github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWaveB2HTTPVersionsSwitchRuntimeExportTarGzAndKVOverwrite(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		accounts := &catalogAccounts{}
		adminPrincipal := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		accounts.principal.Store(adminPrincipal)

		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := aiservice.New(store, nil, registry, nil)
		catalog := management.NewCatalog(accounts, aiSvc, registry, nil)
		ws := workspace.New(store, catalog)
		scriptEngine := scriptservice.New(catalog, nil, nil, nil, scriptdb.New(h))
		t.Cleanup(scriptEngine.Close)

		hub, err := eventsservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		hub.SetAdmission(store, nil)

		views := viewservice.New(store, nil, t.TempDir())
		views.SetPublisher(hub)

		plugins := pluginservice.New(store, catalog, scriptEngine, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		plugins.SetBuiltinFS(fstest.MapFS{})
		plugins.SetPublisher(hub)
		plugins.SetKV(views)
		views.SetPluginVisibility(plugins.EffectiveVisibility)
		scriptEngine.SetExecResolver(plugins)
		catalog.SetInstalledFunctions(plugins)

		nonAdmin := &auth.Principal{Subject: "viewer-key", Kind: auth.APIKey, APIKeyID: "viewer-key", WorkspaceRead: true}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "waveb2-fixture"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
				switch token {
				case "admin-tok":
					return adminPrincipal, nil
				case "viewer-tok":
					return nonAdmin, nil
				default:
					return nil, errors.ErrUnauthenticated
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		svc := &Service{
			auth:        authentication,
			catalog:     catalog,
			plugins:     plugins,
			pluginViews: plugins,
			views:       views,
		}
		gin.SetMode(gin.TestMode)
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware(), svc.enforceViewPolicy, toolCaller)
		api.GET("/plugins/catalog", svc.handleListPluginCatalog)
		api.GET("/plugins/:name/runtime", svc.handleGetPluginRuntime)
		api.GET("/plugins/:name/versions", svc.handleListPluginVersions)
		api.POST("/plugins/:name/switch-version", svc.handleSwitchPluginVersion)
		api.POST("/plugins/:name/export", svc.handleExportPlugin)
		api.PUT("/views/kv", svc.handlePutViewState)
		api.GET("/views/kv", svc.handleGetViewState)

		do := func(token, method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			if token == "viewer-tok" {
				accounts.principal.Store(nonAdmin)
			} else {
				accounts.principal.Store(adminPrincipal)
			}
			var r io.Reader
			if body != "" {
				r = strings.NewReader(body)
			}
			req := httptest.NewRequest(method, path, r)
			req.Header.Set("Authorization", "Bearer "+token)
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}

		v1Bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "obs-pkg",
				Version:     "1.0.0",
				Description: "Observability and distribution test plugin",
				Permissions: []string{model.PluginPermNet, model.PluginPermEventsWrite},
				Tools: map[string]model.PluginTool{
					"exercise": {
						Description: "Exercise fetch, kv, and events",
						Script:      "ex.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"ex.js": []byte(`export default input => {
					const r = morning.http.fetch(input.echoURL, { headers: { Authorization: "Bearer TOP_SECRET_HDR" } });
					morning.kv.set("k1", "first");
					morning.kv.set("k1", "second");
					const ev = morning.events.emit("done", { status: r.status });
					return { status: r.status, seq: ev.sequence };
				}`),
			},
		}
		v2Bundle := v1Bundle
		v2Bundle.Manifest.Version = "2.0.0"

		v1Tgz, err := pluginservice.BuildPluginTarGz(v1Bundle)
		if err != nil {
			t.Fatal(err)
		}
		v2Tgz, err := pluginservice.BuildPluginTarGz(v2Bundle)
		if err != nil {
			t.Fatal(err)
		}

		var remoteSrv *httptest.Server
		remoteSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/echo":
				w.Header().Set("Set-Cookie", "sid=HIDE_ME_COOKIE")
				_, _ = io.WriteString(w, "HIDE_ME_RESPONSE_BODY")
			case "/manifest.json":
				doc := pluginservice.ReleaseManifestV1{
					SchemaVersion: 1,
					Name:          "obs-pkg",
					Channels:      map[string]string{"latest": "1.0.0", "beta": "2.0.0"},
					Versions: []pluginservice.ReleaseManifestVersion{
						{Version: "2.0.0", Changelog: "v2", Archive: pluginservice.ReleaseManifestArchive{URL: remoteSrv.URL + "/v2.tar.gz", Integrity: pluginservice.ComputeSRI256(v2Tgz)}},
						{Version: "1.0.0", Changelog: "v1", Archive: pluginservice.ReleaseManifestArchive{URL: remoteSrv.URL + "/v1.tar.gz", Integrity: pluginservice.ComputeSRI256(v1Tgz)}},
					},
				}
				rawDoc, _ := json.Marshal(doc)
				_, _ = w.Write(rawDoc)
			case "/v1.tar.gz":
				_, _ = w.Write(v1Tgz)
			case "/v2.tar.gz":
				_, _ = w.Write(v2Tgz)
			case "/catalog.json":
				_, _ = io.WriteString(w, `{"version":1,"plugins":[{"name":"obs-pkg","spec":"`+remoteSrv.URL+`/manifest.json","description":"HTTP(S) catalog entry"}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer remoteSrv.Close()

		mgrCtx := auth.WithPrincipal(management.WithAccess(t.Context(), management.Access{Subject: auth.LocalAdmin, Management: true}), adminPrincipal)
		if _, err := plugins.InstallSource(mgrCtx, remoteSrv.URL+"/manifest.json"); err != nil {
			t.Fatalf("InstallSource HTTP manifest: %v", err)
		}

		snap, err := plugins.Accept(mgrCtx, "obs-pkg.exercise", jsontext.Value(`{"echoURL":"`+remoteSrv.URL+`/echo"}`))
		if err != nil {
			t.Fatalf("Accept exercise: %v", err)
		}
		if _, err := plugins.Run(mgrCtx, snap, nil); err != nil {
			t.Fatalf("Run exercise: %v", err)
		}

		if w := do("viewer-tok", http.MethodGet, "/api/v1/plugins/obs-pkg/runtime", ""); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin runtime status = %d, want 403", w.Code)
		}
		rtResp := do("admin-tok", http.MethodGet, "/api/v1/plugins/obs-pkg/runtime?limit=20", "")
		if rtResp.Code != http.StatusOK {
			t.Fatalf("admin runtime = %d %s", rtResp.Code, rtResp.Body)
		}
		rtBody := rtResp.Body.String()
		for _, forbidden := range []string{"TOP_SECRET_HDR", "HIDE_ME_COOKIE", "HIDE_ME_RESPONSE_BODY"} {
			if strings.Contains(rtBody, forbidden) {
				t.Fatalf("runtime endpoint leaked %q: %s", forbidden, rtBody)
			}
		}
		var rtWrap struct {
			Data PluginRuntimeResp `json:"data"`
		}
		if err := json.Unmarshal(rtResp.Body.Bytes(), &rtWrap); err != nil {
			t.Fatalf("decode runtime resp: %v", err)
		}
		if len(rtWrap.Data.Events) != 1 || rtWrap.Data.Events[0].Type != "plugin.obs-pkg.done" {
			t.Fatalf("unexpected runtime events: %+v", rtWrap.Data.Events)
		}
		if len(rtWrap.Data.HTTP) != 1 || rtWrap.Data.HTTP[0].Status != 200 || rtWrap.Data.HTTP[0].ResponseSHA256 == "" {
			t.Fatalf("unexpected runtime HTTP records: %+v", rtWrap.Data.HTTP)
		}
		if len(rtWrap.Data.KV) != 1 || rtWrap.Data.KV[0].Key != "k1" || rtWrap.Data.KV[0].ValuePreview != "second" || rtWrap.Data.KV[0].Revision != 2 {
			t.Fatalf("unexpected runtime KV entries: %+v", rtWrap.Data.KV)
		}

		if w := do("viewer-tok", http.MethodGet, "/api/v1/plugins/obs-pkg/versions", ""); w.Code != http.StatusForbidden {
			t.Fatalf("non-admin versions status = %d, want 403", w.Code)
		}
		vResp := do("admin-tok", http.MethodGet, "/api/v1/plugins/obs-pkg/versions", "")
		if vResp.Code != http.StatusOK || !strings.Contains(vResp.Body.String(), `"2.0.0"`) || !strings.Contains(vResp.Body.String(), `"beta":"2.0.0"`) {
			t.Fatalf("versions resp = %d %s", vResp.Code, vResp.Body)
		}
		swDry := do("admin-tok", http.MethodPost, "/api/v1/plugins/obs-pkg/switch-version", `{"target":"2.0.0","dryRun":true}`)
		if swDry.Code != http.StatusOK || !strings.Contains(swDry.Body.String(), `"dryRun":true`) || !strings.Contains(swDry.Body.String(), `"switched":false`) {
			t.Fatalf("switch dryRun = %d %s", swDry.Code, swDry.Body)
		}
		swApply := do("admin-tok", http.MethodPost, "/api/v1/plugins/obs-pkg/switch-version", `{"target":"2.0.0"}`)
		if swApply.Code != http.StatusOK || !strings.Contains(swApply.Body.String(), `"switched":true`) || !strings.Contains(swApply.Body.String(), `#2.0.0`) {
			t.Fatalf("switch apply = %d %s", swApply.Code, swApply.Body)
		}

		expResp := do("admin-tok", http.MethodPost, "/api/v1/plugins/obs-pkg/export", `{"format":"tar.gz"}`)
		if expResp.Code != http.StatusOK {
			t.Fatalf("export tar.gz = %d %s", expResp.Code, expResp.Body)
		}
		var expWrap struct {
			Data PluginExportResp `json:"data"`
		}
		if err := json.Unmarshal(expResp.Body.Bytes(), &expWrap); err != nil {
			t.Fatalf("decode export resp: %v", err)
		}
		if expWrap.Data.Format != "tar.gz" || !strings.HasSuffix(expWrap.Data.Filename, ".tar.gz") || expWrap.Data.ArchiveBase64 == "" {
			t.Fatalf("unexpected export tar.gz resp: %+v", expWrap.Data)
		}
		tgzDecoded, err := base64.StdEncoding.DecodeString(expWrap.Data.ArchiveBase64)
		if err != nil || !bytes.HasPrefix(tgzDecoded, []byte{0x1f, 0x8b}) {
			t.Fatalf("exported tar.gz archive invalid gzip header: err=%v", err)
		}

		plugins.SetCatalogSource(remoteSrv.URL + "/catalog.json")
		catResp := do("admin-tok", http.MethodGet, "/api/v1/plugins/catalog", "")
		if catResp.Code != http.StatusOK || !strings.Contains(catResp.Body.String(), remoteSrv.URL+"/manifest.json") {
			t.Fatalf("catalog HTTP(S) resp = %d %s", catResp.Code, catResp.Body)
		}

		p1 := do("admin-tok", http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:obs-pkg:shared","key":"k1","value":"from-page-1"}`)
		p2 := do("admin-tok", http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:obs-pkg:shared","key":"k1","value":"from-page-2"}`)
		if p1.Code != http.StatusOK || p2.Code != http.StatusOK || !strings.Contains(p2.Body.String(), `"revision":4`) {
			t.Fatalf("consecutive PUT /views/kv on plugin:obs-pkg:shared without expectedRevision failed: p1=%d %s p2=%d %s", p1.Code, p1.Body, p2.Code, p2.Body)
		}
		pConflict := do("admin-tok", http.MethodPut, "/api/v1/views/kv", `{"scope":"plugin:obs-pkg:shared","key":"k1","value":"create-only","expectedRevision":0}`)
		if pConflict.Code != http.StatusConflict {
			t.Fatalf("explicit expectedRevision=0 on existing key = %d %s, want 409", pConflict.Code, pConflict.Body)
		}
		getShared := do("admin-tok", http.MethodGet, "/api/v1/views/kv?scope=plugin:obs-pkg:shared&key=k1", "")
		if getShared.Code != http.StatusOK || !strings.Contains(getShared.Body.String(), `"value":"from-page-2"`) {
			t.Fatalf("admin GET shared KV = %d %s", getShared.Code, getShared.Body)
		}
		rtAfterPage := do("admin-tok", http.MethodGet, "/api/v1/plugins/obs-pkg/runtime?limit=20", "")
		if rtAfterPage.Code != http.StatusOK || !strings.Contains(rtAfterPage.Body.String(), `"valuePreview":"from-page-2"`) {
			t.Fatalf("runtime endpoint did not observe admin page write to plugin:obs-pkg:shared: %d %s", rtAfterPage.Code, rtAfterPage.Body)
		}
	})
}
