package http

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/view"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
	"github.com/vibeidle/morning/pkg/xlog"
)

// viewChannels returns the stored declaration and serves per-Channel files through OpenFile.
type viewChannels struct {
	ChannelService
	mu        sync.Mutex
	id        base.ChannelID
	stored    *model.ChannelUIManifest
	current   *model.ChannelUIManifest
	files     map[string][]byte
	reads     atomic.Int32
	refreshes atomic.Int32
	calls     []model.ToolInvocation
}

func (c *viewChannels) setFile(fileID base.FileID, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files[string(fileID)] = data
}

func (c *viewChannels) OpenFile(_ context.Context, id base.ChannelID, ref mediaref.Reference) (*http.Response, error) {
	if id != c.id {
		return nil, errors.ErrNotFound
	}
	c.reads.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.files[ref.FileID]
	if !ok {
		return nil, errors.ErrNotFound
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)), Header: http.Header{"Content-Type": {"text/html"}}}, nil
}

func (c *viewChannels) UIManifest(ctx context.Context, id base.ChannelID, refresh bool) (*model.ChannelUIManifest, error) {
	if p := auth.FromContext(ctx); p == nil || !p.CanReadChannel(string(id)) {
		return nil, errors.ErrPermissionDenied
	}
	if id != c.id {
		return nil, errors.ErrNotFound
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if refresh {
		c.refreshes.Add(1)
		c.stored = c.current
	}
	return c.stored, nil
}

func (c *viewChannels) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if base.ChannelID(id) != c.id {
		return model.Channel{}, errors.ErrNotFound
	}
	return model.Channel{ID: c.id}, nil
}

func (c *viewChannels) Tools(context.Context, base.ChannelID) ([]model.ChannelTool, bool, string, error) {
	return []model.ChannelTool{{ChannelID: c.id, Name: "board.read", ReadOnly: true}, {ChannelID: c.id, Name: "board.write"}}, true, "", nil
}

func (c *viewChannels) ToolCallTimeout(base.ChannelID, string) time.Duration { return time.Second }

func (c *viewChannels) CallTool(_ context.Context, request model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, request)
	return jsontext.Value(`{"ok":true}`), nil
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type viewFixture struct {
	accounts *catalogAccounts
	router   *gin.Engine
	channels *viewChannels
}

func newViewFixture(t *testing.T, store *db.Store) *viewFixture {
	t.Helper()
	f := &viewFixture{accounts: &catalogAccounts{}, channels: &viewChannels{id: base.NewChannelID(), files: map[string][]byte{}}}
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "views-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) {
		return f.accounts.Get(ctx, "fixture-key")
	}})
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{views: view.New(store, f.channels, ""), channels: f.channels, callTimeout: time.Minute}
	f.router = gin.New()
	svc.initViewRouter(f.router.Group("/api/v1", authentication.Middleware()))
	return f
}

func (f *viewFixture) as(principal *auth.Principal) {
	if principal == nil {
		f.accounts.principal.Store(nil)
		return
	}
	principal.Subject = "fixture-key"
	f.accounts.principal.Store(principal)
}

func (f *viewFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer synthetic")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	out := httptest.NewRecorder()
	f.router.ServeHTTP(out, req)
	return out
}

func reader(id base.ChannelID, readOnly bool) *auth.Principal {
	return &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture-key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(id), ReadOnly: readOnly}}}
}

type stubPluginViews struct {
	document *pluginview.PreparedDocument
}

func (s stubPluginViews) ViewDocument(context.Context, string, string, string, string) (*pluginview.PreparedDocument, error) {
	return s.document, nil
}

func (s stubPluginViews) CallView(context.Context, string, string, string, jsontext.Value) (string, error) {
	return "{}", nil
}

func (s stubPluginViews) CheckActive(context.Context, string) error {
	return nil
}

func (s stubPluginViews) ResolveViewPackage(_ context.Context, name string) (model.PluginViewPackage, error) {
	return model.PluginViewPackage{
		Row:      model.PluginPackage{Name: name, Enabled: true},
		Manifest: model.PluginManifest{Name: name, Version: "1.0.0", Description: "Stub view plugin"},
	}, nil
}

func (s stubPluginViews) ViewConfig(_ context.Context, name string) (model.PluginViewConfig, error) {
	return model.PluginViewConfig{Name: name, Config: jsontext.Value(`{}`)}, nil
}

func (s stubPluginViews) ListViewCatalog(context.Context) ([]model.PluginViewCatalogItem, error) {
	return []model.PluginViewCatalogItem{}, nil
}

func (s stubPluginViews) ListViewCatalogWithOrder(context.Context) (model.PluginViewCatalogResult, error) {
	return model.PluginViewCatalogResult{Items: []model.PluginViewCatalogItem{}}, nil
}

func (s stubPluginViews) GetBoard(_ context.Context, name, pageID string) (model.PluginBoardResult, error) {
	return model.PluginBoardResult{Name: name, PageID: pageID, Board: jsontext.Value(`{"version":1,"widgets":[]}`), ResolvedBoard: jsontext.Value(`{"version":1,"widgets":[]}`)}, nil
}

func assertUnifiedViewCSP(t *testing.T, policy, body string) {
	t.Helper()
	_, after, ok := strings.Cut(policy, "script-src 'nonce-")
	if !ok {
		t.Fatalf("policy lacks script-src nonce: %s", policy)
	}
	nonce, _, ok := strings.Cut(after, "'")
	if !ok || nonce == "" {
		t.Fatalf("malformed script-src nonce in policy: %s", policy)
	}
	want := strings.Join([]string{
		"sandbox allow-scripts",
		"default-src * data: blob:",
		"script-src 'nonce-" + nonce + "' 'wasm-unsafe-eval'",
		"style-src * 'unsafe-inline' data: blob:",
		"img-src * data: blob:",
		"media-src * data: blob:",
		"font-src * data: blob:",
		"connect-src * data: blob:",
		"worker-src blob:",
		"object-src 'none'",
		"form-action 'none'",
		"frame-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'self'",
	}, "; ")
	if policy != want {
		t.Fatalf("unified view CSP mismatch:\ngot:  %s\nwant: %s", policy, want)
	}
	if strings.Contains(policy, "allow-same-origin") || strings.Contains(policy, "style-src 'nonce-") {
		t.Errorf("policy violates sandbox or inline-style contract: %s", policy)
	}
	for directive := range strings.SplitSeq(policy, ";") {
		trimmed := strings.TrimSpace(directive)
		if strings.HasPrefix(trimmed, "script-src ") && strings.Contains(trimmed, "blob:") {
			t.Errorf("script-src must not contain blob:: %s", trimmed)
		}
	}
	if strings.Contains(body, "Content-Security-Policy") {
		t.Errorf("view document must not contain meta Content-Security-Policy: %s", body)
	}
}

func TestPluginViewDocumentUsesUnifiedCSP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		snap := pluginview.Snapshot{
			Entry: "index.html",
			Files: map[string][]byte{
				"index.html": []byte(`<!doctype html><head><link rel="stylesheet" href="https://cdn.example.com/a.css"></head><body><p>Plugin view</p><script>window.plugin = 1</script></body>`),
			},
		}
		bundled, err := pluginview.BundleWeb(t.Context(), snap)
		if err != nil {
			t.Fatal(err)
		}
		f := newViewFixture(t, store)
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "views-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, _ string) (*auth.Principal, error) {
			return f.accounts.Get(ctx, "fixture-key")
		}})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{views: view.New(store, f.channels, ""), pluginViews: stubPluginViews{document: bundled}, catalog: &morningtool.Catalog{}, channels: f.channels, callTimeout: time.Minute}
		f.router = gin.New()
		svc.initViewRouter(f.router.Group("/api/v1", authentication.Middleware()))
		f.as(&auth.Principal{Kind: auth.LocalAdmin, Admin: true})

		out := f.do(t, "GET", "/api/v1/views/plugin/local-board/main/"+snap.Digest(), "")
		if out.Code != 200 || !strings.Contains(out.Body.String(), "Plugin view") || !strings.Contains(out.Body.String(), `href="https://cdn.example.com/a.css"`) {
			t.Fatalf("plugin document: %d %s", out.Code, out.Body)
		}
		assertUnifiedViewCSP(t, out.Header().Get("Content-Security-Policy"), out.Body.String())
		if out.Header().Get("Cache-Control") != "private, no-cache" || out.Header().Get("X-Content-Type-Options") != "nosniff" || out.Header().Get("Referrer-Policy") != "no-referrer" || out.Header().Get("Vary") != "Accept-Encoding" || out.Header().Get("ETag") == "" {
			t.Fatalf("plugin document headers: %v", out.Header())
		}
		if !strings.Contains(out.Body.String(), `@layer morning-base { :where(html) { color-scheme: light; } }`) {
			t.Fatalf("plugin document missing default light scheme: %s", out.Body)
		}
		darkOut := f.do(t, "GET", "/api/v1/views/plugin/local-board/main/"+snap.Digest()+"?scheme=dark", "")
		if darkOut.Code != 200 || !strings.Contains(darkOut.Body.String(), `@layer morning-base { :where(html) { color-scheme: dark; } }`) {
			t.Fatalf("plugin dark document: %d %s", darkOut.Code, darkOut.Body)
		}
		if darkOut.Header().Get("Content-Security-Policy") != out.Header().Get("Content-Security-Policy") {
			t.Fatal("plugin document did not keep stable per-document CSP nonce across requests")
		}
		if darkOut.Header().Get("ETag") == out.Header().Get("ETag") {
			t.Fatal("plugin light and dark schemes reused the same ETag")
		}
		if bad := f.do(t, "GET", "/api/v1/views/plugin/local-board/main/"+snap.Digest()+"?scheme=sepia", ""); bad.Code != 400 {
			t.Fatalf("invalid plugin scheme = %d, want 400", bad.Code)
		}
	})
}

func TestChannelViewDocumentIsVerifiedByDigest(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newViewFixture(t, store)
		document := []byte(`<!doctype html><title>Board</title><script>window.board = 1</script><p>Board view</p>`)
		sha := digestOf(document)
		docID := base.NewFileID()
		docRef := "media://" + string(docID)
		f.channels.setFile(docID, document)
		declared := &model.ChannelUIManifest{UI: &model.ChannelCustomUI{Document: docRef, SHA256: sha, Bridge: 1}}
		f.channels.stored, f.channels.current = declared, declared
		path := "/api/v1/views/channel/" + string(f.channels.id) + "/"
		f.as(reader(base.NewChannelID(), true))
		if out := f.do(t, "GET", path+sha, ""); out.Code != 403 {
			t.Fatalf("Channel outside the grant: %d %s", out.Code, out.Body)
		}
		f.as(reader(f.channels.id, true))
		out := f.do(t, "GET", path+sha, "")
		policy := out.Header().Get("Content-Security-Policy")
		if out.Code != 200 || !strings.Contains(out.Body.String(), "Board view") || !strings.Contains(out.Body.String(), pluginview.ViewKitRuntimePath()) {
			t.Fatalf("document: %d %s", out.Code, out.Body)
		}
		assertUnifiedViewCSP(t, policy, out.Body.String())
		if out.Header().Get("Cache-Control") != "private, no-cache" || out.Header().Get("X-Content-Type-Options") != "nosniff" || out.Header().Get("Referrer-Policy") != "no-referrer" || out.Header().Get("Vary") != "Accept-Encoding" || out.Header().Get("ETag") == "" {
			t.Fatalf("document headers: %v", out.Header())
		}
		if !strings.Contains(out.Body.String(), `@layer morning-base { :where(html) { color-scheme: light; } }`) {
			t.Fatalf("channel document missing default light scheme: %s", out.Body)
		}
		darkOut := f.do(t, "GET", path+sha+"?scheme=dark", "")
		if darkOut.Code != 200 || !strings.Contains(darkOut.Body.String(), `@layer morning-base { :where(html) { color-scheme: dark; } }`) {
			t.Fatalf("channel dark document: %d %s", darkOut.Code, darkOut.Body)
		}
		if darkOut.Header().Get("Content-Security-Policy") != policy {
			t.Fatal("channel document did not keep stable per-document CSP nonce across requests")
		}
		if darkOut.Header().Get("ETag") == out.Header().Get("ETag") {
			t.Fatal("channel light and dark schemes reused the same ETag")
		}
		inlineOut := f.do(t, "GET", path+sha+"?inlineKit=1", "")
		if inlineOut.Code != 200 || !strings.Contains(inlineOut.Body.String(), "files: Object.freeze") || !strings.Contains(inlineOut.Body.String(), `data-morning-kit="1"`) {
			t.Fatalf("channel inlineKit fallback document: %d %s", inlineOut.Code, inlineOut.Body)
		}
		if bad := f.do(t, "GET", path+sha+"?scheme=invalid", ""); bad.Code != 400 {
			t.Fatalf("invalid channel scheme = %d, want 400", bad.Code)
		}
		if out := f.do(t, "GET", path+strings.ToUpper(sha), ""); out.Code != 400 {
			t.Fatalf("uppercase digest: %d", out.Code)
		}
		refreshes := f.channels.refreshes.Load()
		if out := f.do(t, "GET", path+strings.Repeat("0", 64), ""); out.Code != 409 || !strings.Contains(out.Body.String(), "view changed") {
			t.Fatalf("stale digest: %d %s", out.Code, out.Body)
		}
		if f.channels.refreshes.Load() == refreshes {
			t.Fatal("a digest other than the stored one did not ask the Channel again")
		}

		tampered := []byte(`<p>Tampered</p><script>steal()</script>`)
		doc2ID := base.NewFileID()
		f.channels.setFile(doc2ID, tampered)
		swapped := &model.ChannelUIManifest{UI: &model.ChannelCustomUI{Document: "media://" + string(doc2ID), SHA256: digestOf([]byte("declared but not served")), Bridge: 1}}
		f.channels.stored, f.channels.current = swapped, swapped
		for range 2 {
			out := f.do(t, "GET", path+swapped.UI.SHA256, "")
			if out.Code != 502 || !strings.Contains(out.Body.String(), "SHA-256") || strings.Contains(out.Body.String(), "Tampered") {
				t.Fatalf("tampered document: %d %s", out.Code, out.Body)
			}
		}
		reads := f.channels.reads.Load()
		f.do(t, "GET", path+swapped.UI.SHA256, "")
		if f.channels.reads.Load() == reads {
			t.Fatal("mismatched bytes were cached")
		}

		f.channels.stored, f.channels.current = declared, declared
		reads = f.channels.reads.Load()
		if out := f.do(t, "GET", path+sha, ""); out.Code != 200 || f.channels.reads.Load() != reads {
			t.Fatalf("verified document was not served from the digest cache: %d reads %d -> %d", out.Code, reads, f.channels.reads.Load())
		}
		f.as(nil)
		if out := f.do(t, "GET", path+sha, ""); out.Code != 401 {
			t.Fatalf("revoked credential read a cached document: %d", out.Code)
		}
		f.as(reader(base.NewChannelID(), true))
		if out := f.do(t, "GET", path+sha, ""); out.Code != 403 {
			t.Fatalf("narrowed credential read a cached document: %d", out.Code)
		}
		f.as(&auth.Principal{Kind: auth.LocalAdmin})
		f.channels.stored, f.channels.current = &model.ChannelUIManifest{BuiltinView: model.BuiltinViewConversation}, &model.ChannelUIManifest{BuiltinView: model.BuiltinViewConversation}
		if out := f.do(t, "GET", path+sha, ""); out.Code != 404 {
			t.Fatalf("view after the declaration was withdrawn: %d %s", out.Code, out.Body)
		}
	})
}

func TestChannelViewFileVerifiesDeclaredAssets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newViewFixture(t, store)
		asset := []byte("\x00asm wasm bytes")
		assetID, docID, photoID := base.NewFileID(), base.NewFileID(), base.NewFileID()
		assetRef := "media://" + string(assetID)
		docRef := "media://" + string(docID)
		photoRef := "media://" + string(photoID)
		f.channels.setFile(assetID, asset)
		f.channels.setFile(docID, []byte("<p>doc</p>"))
		f.channels.setFile(photoID, []byte("<script>alert(1)</script>"))
		declared := &model.ChannelUIManifest{UI: &model.ChannelCustomUI{Document: docRef, SHA256: digestOf([]byte("<p>doc</p>")), Bridge: 1, Assets: map[string]model.ChannelUIAsset{"model.wasm": {Ref: assetRef, SHA256: digestOf(asset)}}}}
		f.channels.stored, f.channels.current = declared, declared
		f.as(reader(f.channels.id, true))
		path := "/api/v1/views/channel/" + string(f.channels.id) + "/file?ref="
		out := f.do(t, "GET", path+assetRef+"&sha256="+digestOf(asset), "")
		if out.Code != 200 || !bytes.Equal(out.Body.Bytes(), asset) || out.Header().Get("Content-Disposition") != "attachment" || out.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
			t.Fatalf("declared asset: %d %v %q", out.Code, out.Header(), out.Body)
		}
		for _, query := range []string{assetRef, assetRef + "/renamed.wasm", assetRef + "&sha256=" + strings.Repeat("0", 64), docRef, "https://example.com/a", "media://not-a-uuid", assetRef + "&sha256=xyz"} {
			if out := f.do(t, "GET", path+query, ""); out.Code != 400 {
				t.Errorf("%s: %d %s", query, out.Code, out.Body)
			}
		}
		if out := f.do(t, "GET", path+photoRef+"&sha256="+strings.Repeat("0", 64), ""); out.Code != 502 || strings.Contains(out.Body.String(), "alert") {
			t.Fatalf("supplied digest mismatch: %d %s", out.Code, out.Body)
		}
		if out := f.do(t, "GET", path+photoRef, ""); out.Code != 200 || out.Header().Get("X-Content-Type-Options") != "nosniff" || out.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
			t.Fatalf("undeclared media: %d %v", out.Code, out.Header())
		}
		f.as(reader(base.NewChannelID(), true))
		if out := f.do(t, "GET", path+photoRef, ""); out.Code != 403 {
			t.Fatalf("file outside the grant: %d", out.Code)
		}
	})
}

func TestChannelViewCallUsesCurrentGrants(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newViewFixture(t, store)
		path := "/api/v1/views/channel/" + string(f.channels.id) + "/call"
		f.as(reader(f.channels.id, true))
		if out := f.do(t, "POST", path, `{"name":"board.read","args":{"page":1}}`); out.Code != 200 || !strings.Contains(out.Body.String(), `"ok":true`) {
			t.Fatalf("read-only tool: %d %s", out.Code, out.Body)
		}
		if out := f.do(t, "POST", path, `{"name":"board.write","args":{}}`); out.Code != 403 {
			t.Fatalf("read-only grant ran a write tool: %d %s", out.Code, out.Body)
		}
		f.as(&auth.Principal{Kind: auth.LocalAdmin})
		for _, name := range []string{"message.send", "session.list", "sync.pull", "channel.info", "file.resolve"} {
			if out := f.do(t, "POST", path, `{"name":"`+name+`","args":{}}`); out.Code != 403 {
				t.Errorf("standard tool %s: %d %s", name, out.Code, out.Body)
			}
		}
		f.as(nil)
		if out := f.do(t, "POST", path, `{"name":"board.read","args":{}}`); out.Code != 401 {
			t.Fatalf("revoked credential called a tool: %d", out.Code)
		}
		if len(f.channels.calls) != 1 || f.channels.calls[0].ChannelID != f.channels.id || f.channels.calls[0].Name != "board.read" || f.channels.calls[0].CallerID != "fixture-key" {
			t.Fatalf("tool invocations: %+v", f.channels.calls)
		}
	})
}

func TestViewStateCompareAndSetOverHTTP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newViewFixture(t, store)
		put := func(scope, key, value string, expected int64) *httptest.ResponseRecorder {
			t.Helper()
			body, err := json.Marshal(ViewStatePutReq{Scope: scope, Key: key, Value: value, ExpectedRevision: &expected})
			if err != nil {
				t.Fatal(err)
			}
			return f.do(t, "PUT", "/api/v1/views/kv", string(body))
		}
		f.as(&auth.Principal{Kind: auth.LocalAdmin})
		if out := put("admin", "layout", "v1", 0); out.Code != 200 || !strings.Contains(out.Body.String(), `"revision":1`) {
			t.Fatalf("create: %d %s", out.Code, out.Body)
		}
		out := put("admin", "layout", "v1 again", 0)
		var conflict struct {
			Data ViewStateResp `json:"data"`
		}
		if err := json.Unmarshal(out.Body.Bytes(), &conflict); out.Code != 409 || err != nil || conflict.Data.Revision != 1 || conflict.Data.Value != "v1" {
			t.Fatalf("second create: %d %s %v", out.Code, out.Body, err)
		}
		if out := put("admin", "layout", "v2", 1); out.Code != 200 || !strings.Contains(out.Body.String(), `"revision":2`) {
			t.Fatalf("replace: %d %s", out.Code, out.Body)
		}
		if out := put("admin", "layout", "stale", 1); out.Code != 409 || !strings.Contains(out.Body.String(), `"value":"v2"`) {
			t.Fatalf("stale replace: %d %s", out.Code, out.Body)
		}
		if out := put("admin", "big", strings.Repeat("x", 65537), 0); out.Code != 400 {
			t.Fatalf("oversized value: %d", out.Code)
		}
		if out := put("admin", "max", strings.Repeat("\x01", 65536), 0); out.Code != 200 {
			t.Fatalf("largest value with escaped characters: %d %s", out.Code, out.Body)
		}
		for _, scope := range []string{"", "user:x", "plugin:Bad Name", "channel:not-an-id"} {
			if out := put(scope, "k", "v", 0); out.Code != 400 {
				t.Errorf("scope %q: %d %s", scope, out.Code, out.Body)
			}
		}
		if out := f.do(t, "GET", "/api/v1/views/kv?scope=admin&key=layout", ""); out.Code != 200 || !strings.Contains(out.Body.String(), `"value":"v2"`) {
			t.Fatalf("read: %d %s", out.Code, out.Body)
		}
		if out := f.do(t, "GET", "/api/v1/views/kv?scope=admin", ""); out.Code != 200 || !strings.Contains(out.Body.String(), `"key":"layout"`) || !strings.Contains(out.Body.String(), `"truncated":false`) {
			t.Fatalf("list: %d %s", out.Code, out.Body)
		}
		if out := f.do(t, "DELETE", "/api/v1/views/kv?scope=admin&key=layout&expectedRevision=1", ""); out.Code != 409 {
			t.Fatalf("stale delete: %d %s", out.Code, out.Body)
		}
		if out := f.do(t, "DELETE", "/api/v1/views/kv?scope=admin&key=layout&expectedRevision=2", ""); out.Code != 200 {
			t.Fatalf("delete: %d %s", out.Code, out.Body)
		}
		if out := f.do(t, "GET", "/api/v1/views/kv?scope=admin&key=layout", ""); out.Code != 404 {
			t.Fatalf("deleted key: %d", out.Code)
		}

		channelScope := "channel:" + string(f.channels.id)
		f.as(reader(f.channels.id, true))
		for _, scope := range []string{"admin", "plugin:local-board"} {
			if out := put(scope, "k", "v", 0); out.Code != 403 {
				t.Errorf("non-administrator wrote %s: %d", scope, out.Code)
			}
			if out := f.do(t, "GET", "/api/v1/views/kv?scope="+scope, ""); out.Code != 403 {
				t.Errorf("non-administrator listed %s: %d", scope, out.Code)
			}
		}
		if out := put(channelScope, "k", "v", 0); out.Code != 403 {
			t.Fatalf("read-only grant wrote Channel state: %d", out.Code)
		}
		f.as(reader(f.channels.id, false))
		if out := put(channelScope, "k", "v", 0); out.Code != 200 {
			t.Fatalf("read-write grant: %d %s", out.Code, out.Body)
		}
		f.as(reader(f.channels.id, true))
		if out := f.do(t, "GET", "/api/v1/views/kv?scope="+channelScope+"&key=k", ""); out.Code != 200 {
			t.Fatalf("read-only grant read Channel state: %d", out.Code)
		}
		f.as(reader(base.NewChannelID(), false))
		if out := f.do(t, "GET", "/api/v1/views/kv?scope="+channelScope+"&key=k", ""); out.Code != 403 {
			t.Fatalf("other Channel grant read state: %d", out.Code)
		}
		f.as(nil)
		if out := f.do(t, "GET", "/api/v1/views/kv?scope="+channelScope+"&key=k", ""); out.Code != 401 {
			t.Fatalf("revoked credential read state: %d", out.Code)
		}
	})
}

type stubChannelFileViewService struct {
	ViewService
	open func(context.Context, base.ChannelID, string, string) (model.ChannelViewFile, error)
}

func (s stubChannelFileViewService) ChannelFile(ctx context.Context, id base.ChannelID, ref, sha string) (model.ChannelViewFile, error) {
	return s.open(ctx, id, ref, sha)
}

type slowChunkReader struct {
	chunks [][]byte
	delay  time.Duration
	index  int
}

func (r *slowChunkReader) Read(p []byte) (int, error) {
	if r.index >= len(r.chunks) {
		return 0, io.EOF
	}
	time.Sleep(r.delay)
	n := copy(p, r.chunks[r.index])
	r.index++
	return n, nil
}

func (r *slowChunkReader) Close() error { return nil }

type failingStreamReader struct {
	payload []byte
	offset  int
	err     error
}

func (r *failingStreamReader) Read(p []byte) (int, error) {
	if r.offset < len(r.payload) {
		n := copy(p, r.payload[r.offset:])
		r.offset += n
		return n, nil
	}
	return 0, r.err
}

func (r *failingStreamReader) Close() error { return nil }

func TestChannelViewFileStreamsSlowUpstreamBeyondWriteTimeout(t *testing.T) {
	t.Parallel()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()

	channelID := base.NewChannelID()
	fileRef := "media://" + string(base.NewFileID())
	chunk := bytes.Repeat([]byte("s"), 4096)
	want := bytes.Repeat(chunk, 4)

	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "views-slow"}, "", auth.Verifiers{
		Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	engine := newEngine(logs, nil)
	svc := &Service{
		views: stubChannelFileViewService{
			open: func(_ context.Context, gotID base.ChannelID, gotRef, _ string) (model.ChannelViewFile, error) {
				if gotID != channelID || gotRef != fileRef {
					return model.ChannelViewFile{}, errors.ErrNotFound
				}
				return model.ChannelViewFile{
					Body:        &slowChunkReader{chunks: [][]byte{chunk, chunk, chunk, chunk}, delay: 150 * time.Millisecond},
					ContentType: "application/octet-stream",
					Size:        int64(len(want)),
				}, nil
			},
		},
		callTimeout: time.Minute,
	}
	svc.initViewRouter(engine.Group("/api/v1", authentication.Middleware()))

	server := httptest.NewUnstartedServer(engine)
	server.Config.WriteTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/views/channel/"+string(channelID)+"/file?ref="+fileRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer fixture")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("slow channel file request failed: %v", err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read slow channel file body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, want) {
		t.Fatalf("status=%d bytes=%d, want 200 and %d bytes", resp.StatusCode, len(got), len(want))
	}
}

func TestChannelViewFileAbortsUnknownLengthStreamOnReadError(t *testing.T) {
	t.Parallel()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()

	channelID := base.NewChannelID()
	fileRef := "media://" + string(base.NewFileID())
	prefix := bytes.Repeat([]byte("x"), 8192)

	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "views-abort"}, "", auth.Verifiers{
		Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	engine := newEngine(logs, nil)
	svc := &Service{
		views: stubChannelFileViewService{
			open: func(_ context.Context, gotID base.ChannelID, gotRef, _ string) (model.ChannelViewFile, error) {
				if gotID != channelID || gotRef != fileRef {
					return model.ChannelViewFile{}, errors.ErrNotFound
				}
				return model.ChannelViewFile{
					Body:        &failingStreamReader{payload: prefix, err: stderrors.New("upstream channel read failed")},
					ContentType: "application/octet-stream",
					Size:        -1,
				}, nil
			},
		},
		callTimeout: time.Minute,
	}
	svc.initViewRouter(engine.Group("/api/v1", authentication.Middleware()))

	server := httptest.NewServer(engine)
	defer server.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/views/channel/"+string(channelID)+"/file?ref="+fileRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer fixture")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("initial response headers failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.ContentLength != -1 {
		t.Fatalf("ContentLength = %d, want -1", resp.ContentLength)
	}
	got, readErr := io.ReadAll(resp.Body)
	if readErr == nil {
		t.Fatalf("expected transport error after interrupted unknown-length stream, got clean EOF with %d bytes", len(got))
	}
}

func TestViewStatePatchAndPaginatedListHTTP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		svc, _, _, _, _, _ := newViewPolicyTestEnv(t, store, h)
		channelID := base.NewChannelID()
		scope := "channel:" + string(channelID)

		body := `{"scope":"` + scope + `","ops":[{"op":"set","key":"wm:1","value":"a","expectedRevision":0},{"op":"set","key":"wm:2","value":"b","expectedRevision":0},{"op":"set","key":"wm:3","value":"c","expectedRevision":0},{"op":"set","key":"other:1","value":"d","expectedRevision":0}]}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/views/kv", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Morning-View", "channel:"+string(channelID))
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH /api/v1/views/kv status = %d body = %s", rec.Code, rec.Body.String())
		}
		var patchEnv struct {
			Code string             `json:"code"`
			Data ViewStatePatchResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &patchEnv); err != nil {
			t.Fatal(err)
		}
		if len(patchEnv.Data.Items) != 4 || !patchEnv.Data.Items[0].OK || patchEnv.Data.Items[0].Version != 1 {
			t.Fatalf("patch response = %+v", patchEnv.Data)
		}

		conflictBody := `{"scope":"` + scope + `","ops":[{"op":"set","key":"wm:1","value":"a2","expectedRevision":1},{"op":"set","key":"wm:2","value":"bad","expectedRevision":5}]}`
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPatch, "/api/v1/views/kv", strings.NewReader(conflictBody))
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Morning-View", "channel:"+string(channelID))
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("partial PATCH status = %d body = %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &patchEnv); err != nil {
			t.Fatal(err)
		}
		if !patchEnv.Data.Items[0].OK || patchEnv.Data.Items[0].Version != 2 || patchEnv.Data.Items[1].OK || !patchEnv.Data.Items[1].Conflict {
			t.Fatalf("partial patch response = %+v", patchEnv.Data)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/views/kv?scope="+scope+"&prefix=wm:&limit=2", nil)
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("X-Morning-View", "channel:"+string(channelID))
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET paginated kv status = %d body = %s", rec.Code, rec.Body.String())
		}
		var listEnv struct {
			Code string            `json:"code"`
			Data ViewStateListResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listEnv); err != nil {
			t.Fatal(err)
		}
		if len(listEnv.Data.Items) != 2 || listEnv.Data.NextCursor != "wm:2" || !listEnv.Data.Truncated {
			t.Fatalf("list page1 = %+v", listEnv.Data)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/views/kv?scope="+scope+"&prefix=wm:&limit=2&cursor="+listEnv.Data.NextCursor, nil)
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("X-Morning-View", "channel:"+string(channelID))
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET paginated kv page2 status = %d body = %s", rec.Code, rec.Body.String())
		}
		var listEnv2 struct {
			Code string            `json:"code"`
			Data ViewStateListResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listEnv2); err != nil {
			t.Fatal(err)
		}
		if len(listEnv2.Data.Items) != 1 || listEnv2.Data.Items[0].Key != "wm:3" || listEnv2.Data.NextCursor != "" || listEnv2.Data.Truncated {
			t.Fatalf("list page2 = %+v", listEnv2.Data)
		}
	})
}
