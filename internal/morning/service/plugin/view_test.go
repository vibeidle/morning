package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func viewBundle() model.PluginBundle {
	b := tableBundle()
	b.Files["server.js"] = []byte(`export function add(input) { return morning.call("table.upsert", { table: "/Plugins/local-todo/items.data", requestID: input.requestID || morning.requestID(), rows: [{ text: input.text }] }); }`)
	b.Manifest.UI = &model.PluginUI{
		Server: &model.PluginUIServer{Entry: "server.js", Handlers: map[string]model.PluginUIServerHandler{"add": {ReadOnly: false}}},
		Pages:  []model.PluginUIPage{{ID: "main", Entry: "index.html", Assets: []string{"view.js"}, Title: "Todo"}},
	}
	b.Files["index.html"] = []byte(`<script src="view.js"></script>`)
	b.Files["view.js"] = []byte(`document.body.append("todo")`)
	return b
}

// viewDigest reads the digest a client receives from the management listing.
func viewDigest(t *testing.T, f fixture, name string) string {
	t.Helper()
	list, err := f.service.ManagementList(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range list {
		if item.Name == name && item.UI != nil {
			return item.UI.Digest
		}
	}
	t.Fatalf("no view digest for %s", name)
	return ""
}

func TestViewReferenceFreezesDecodedSegments(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		if err := fixture.service.Initialize(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		bundle := viewBundle()
		install(t, fixture, bundle)
		pool, err := fixture.workspace.Read(fixtureAdmin(t), model.WorkspaceTarget{Path: model.PluginPoolPath(bundle.Manifest.Name)})
		if err != nil {
			t.Fatal(err)
		}
		prefix := "morning://plugins/" + bundle.Manifest.Name + "/pages/main/" + string(pool.Node.ID) + "/"
		bundle.Manifest.UI.Pages[0].Reference = jsontext.Value(`{"type":"array","items":{"type":"string","minLength":1},"minItems":2,"maxItems":3}`)
		install(t, fixture, bundle)
		digest := viewDigest(t, fixture, bundle.Manifest.Name)
		for _, test := range []struct {
			suffix   string
			segments []string
		}{{"sales/group-recap", []string{"sales", "group-recap"}}, {"sales/group-recap/brief-1", []string{"sales", "group-recap", "brief-1"}}, {"sales%2Fwest/group-recap", []string{"sales/west", "group-recap"}}, {"sales%252Fwest/group-recap", []string{"sales%2Fwest", "group-recap"}}} {
			selection, err := parseViewReference(bundle.Manifest.Name, "main", prefix+test.suffix, bundle.Manifest.UI)
			if err != nil || !slices.Equal(selection.Segments, test.segments) {
				t.Fatalf("decoded view segments: %+v %v, want %v", selection, err, test.segments)
			}
			if _, err := fixture.service.ViewDocument(fixture.ctx, bundle.Manifest.Name, "main", digest, prefix+test.suffix); err != nil {
				t.Fatal(test, err)
			}
			args, err := json.Marshal(map[string]string{"text": "view call", "requestID": uuid.NewV7().String()})
			if err != nil {
				t.Fatal(err)
			}
			output, err := fixture.service.CallView(fixture.ctx, bundle.Manifest.Name, "add", prefix+test.suffix, args)
			if err != nil || !strings.Contains(output, "committed") {
				t.Fatalf("view call: %s %v", output, err)
			}
		}
		for _, suffix := range []string{"/group-recap", "sales/", "sales/group-recap/", "sales/group-recap?", "sales/group-recap#", "sales"} {
			if _, err := fixture.service.ViewDocument(fixture.ctx, bundle.Manifest.Name, "main", digest, prefix+suffix); err == nil {
				t.Fatal("invalid reference accepted", suffix)
			}
			if _, err := fixture.service.CallView(fixture.ctx, bundle.Manifest.Name, "add", prefix+suffix, jsontext.Value(`{"text":"x"}`)); err == nil {
				t.Fatal("invalid call reference accepted", suffix)
			}
		}
		if _, err := fixture.service.ViewDocument(fixture.ctx, bundle.Manifest.Name, "main", digest, strings.Replace(prefix, string(pool.Node.ID), "invalid-node", 1)+"sales/group-recap"); err == nil {
			t.Fatal("invalid pool accepted")
		}
		uri := "morning://plugins/" + bundle.Manifest.Name + "/pages/main/" + string(pool.Node.ID) + "/hello%2Fworld"
		bundle.Manifest.UI.Pages[0].Reference = nil
		install(t, fixture, bundle)
		if _, err := fixture.service.ViewDocument(fixture.ctx, bundle.Manifest.Name, "main", viewDigest(t, fixture, bundle.Manifest.Name), uri); err == nil {
			t.Fatal("undeclared parameter accepted")
		}
		bundle.Manifest.UI.Pages[0].Reference = jsontext.Value(`{"type":"array","items":{"const":"hello/world"},"minItems":1,"maxItems":1}`)
		install(t, fixture, bundle)
		if _, err := fixture.service.ViewDocument(fixture.ctx, bundle.Manifest.Name, "main", viewDigest(t, fixture, bundle.Manifest.Name), uri); err != nil {
			t.Fatal("third package reference", err)
		}
		other := viewBundle()
		other.Manifest.Name = "local-other"
		install(t, fixture, other)
		foreign, err := fixture.workspace.Read(fixtureAdmin(t), model.WorkspaceTarget{Path: model.PluginPoolPath(other.Manifest.Name)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.ViewDocument(fixture.ctx, bundle.Manifest.Name, "main", viewDigest(t, fixture, bundle.Manifest.Name), strings.Replace(uri, string(pool.Node.ID), string(foreign.Node.ID), 1)); err == nil {
			t.Fatal("foreign pool accepted")
		}
	})
}

func TestViewOnlyPackageBuildsDeclaredAssets(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		bundle := viewBundle()
		bundle.Manifest.Tools = nil
		bundle.Manifest.UI.Pages[0].Assets = nil
		var entry strings.Builder
		for index := range 300 {
			name := fmt.Sprintf("asset-%d.svg", index)
			bundle.Manifest.UI.Pages[0].Assets = append(bundle.Manifest.UI.Pages[0].Assets, name)
			bundle.Files[name] = []byte(`<svg><desc>` + strings.Repeat("x", 3600) + `</desc></svg>`)
			fmt.Fprintf(&entry, `<img src="%s">`, name)
		}
		bundle.Files["index.html"] = []byte(entry.String())
		install(t, f, bundle)
		digest := viewDigest(t, f, bundle.Manifest.Name)
		for range 2 {
			document, err := f.service.ViewDocument(f.ctx, bundle.Manifest.Name, "main", digest, "")
			if err != nil {
				t.Fatal(err)
			}
			nonce := pluginview.ResolveNonce("")
			var pageBuf strings.Builder
			if _, err := document.WriteResponse(&pageBuf, nonce, ""); err != nil {
				t.Fatal(err)
			}
			page, policy := pageBuf.String(), pluginview.Policy(nonce)
			if strings.Contains(page, "Content-Security-Policy") {
				t.Fatalf("bundled plugin view must not emit meta CSP: %s", page)
			}
			if strings.Count(page, "data:image/svg+xml;base64,") != 300 {
				t.Fatalf("Web assets missing")
			}
			for _, required := range []string{
				"sandbox allow-scripts",
				"default-src * data: blob:",
				"'wasm-unsafe-eval'",
				"style-src * 'unsafe-inline' data: blob:",
				"connect-src * data: blob:",
				"worker-src blob:",
				"object-src 'none'",
				"form-action 'none'",
				"frame-src 'none'",
				"base-uri 'none'",
				"frame-ancestors 'self'",
			} {
				if !strings.Contains(policy, required) {
					t.Fatalf("unified plugin view policy lacks %q: %s", required, policy)
				}
			}
			for directive := range strings.SplitSeq(policy, ";") {
				if trimmed := strings.TrimSpace(directive); strings.HasPrefix(trimmed, "script-src ") && strings.Contains(trimmed, "blob:") {
					t.Fatalf("script-src must not include blob:: %s", trimmed)
				}
			}
		}
	})
}

func TestDevViewSurvivesFunctionRemoval(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		dir := t.TempDir()
		bundle := viewBundle()
		sourceFixtureDirectory(t, dir, bundle)
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		before := viewDigest(t, f, bundle.Manifest.Name)
		bundle.Manifest.Tools = nil
		bundle.Manifest.UI.Server = nil
		delete(bundle.Files, "server.js")
		bundle.Files["view.js"] = []byte(`document.body.append("fresh")`)
		sourceFixtureDirectory(t, dir, bundle)
		if _, err := f.service.ViewDocument(f.ctx, bundle.Manifest.Name, "main", before, ""); !errors.Is(err, errViewChanged) {
			t.Fatalf("edited dev view kept its old digest: %v", err)
		}
		after := viewDigest(t, f, bundle.Manifest.Name)
		document, err := f.service.ViewDocument(f.ctx, bundle.Manifest.Name, "main", after, "")
		if err != nil {
			t.Fatalf("live dev view: %v", err)
		}
		var page strings.Builder
		if _, err := document.WriteResponse(&page, "", ""); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(page.String(), "fresh") {
			t.Fatalf("live dev view missing updated script: %s", page.String())
		}
		if _, err := f.service.CallView(f.ctx, bundle.Manifest.Name, "add", "", jsontext.Value(`{"text":"test"}`)); err == nil {
			t.Fatal("removed function executed")
		}
	})
}

func TestViewCallsOnlyDeclaredFunctions(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := viewBundle()
		install(t, f, b)
		other := tableBundle()
		other.Manifest.Name = "local-other"
		install(t, f, other)
		if _, err := f.service.CallView(f.ctx, "local-todo", "add", "", raw(t, map[string]any{"text": "allowed", "requestID": uuid.NewV7().String()})); err != nil {
			t.Fatal(err)
		}
		if got := rows(t, f, "/Plugins/local-todo/items.data"); len(got.Items) != 1 {
			t.Fatalf("allowed mutation did not persist: %+v", got)
		}
		for _, operation := range []string{"table.query", "table.upsert", "plugin.list", "local-other.add", "recap.analyze"} {
			if _, err := f.service.CallView(f.ctx, "local-todo", operation, "", jsontext.Value(`{}`)); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Errorf("forbidden operation %s: %v", operation, err)
			}
		}
		if _, err := f.service.CallView(f.ctx, "local-other", "table.query", "", jsontext.Value(`{"table":"/local-other/items.data"}`)); err == nil {
			t.Fatalf("package without a view accepted a view call")
		}
		if got := rows(t, f, "/Plugins/local-todo/items.data"); len(got.Items) != 1 {
			t.Fatalf("forbidden operation mutated rows: %+v", got)
		}
	})
}

func TestViewSnapshotChangeDisableAndUninstall(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := viewBundle()
		install(t, f, b)
		first := viewDigest(t, f, b.Manifest.Name)
		b.Files["view.js"] = []byte("changed")
		install(t, f, b)
		if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", first, ""); !errors.Is(err, errViewChanged) || errors.Describe(err).Kind != errors.Conflict {
			t.Fatalf("updated view must be reloaded: %v", err)
		}
		second := viewDigest(t, f, b.Manifest.Name)
		if second == first {
			t.Fatal("changed view kept its digest")
		}
		if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", second, ""); err != nil {
			t.Fatal(err)
		}
		b.Manifest.Description += " unrelated"
		install(t, f, b)
		if digest := viewDigest(t, f, b.Manifest.Name); digest != second {
			t.Fatalf("unchanged view files changed the digest: %s != %s", digest, second)
		}
		if err := f.service.SetEnabled(f.ctx, b.Manifest.Name, false); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", second, ""); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("disabled package served its view: %v", err)
		}
		if _, err := f.service.CallView(f.ctx, b.Manifest.Name, "add", "", jsontext.Value(`{"text":"x"}`)); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("disabled package ran a view call: %v", err)
		}
		if err := f.service.SetEnabled(f.ctx, b.Manifest.Name, true); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", second, ""); err != nil {
			t.Fatal(err)
		}
		if err := f.service.Uninstall(f.ctx, b.Manifest.Name); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", second, ""); err == nil {
			t.Fatal("uninstalled view remained servable")
		}
		if got := rows(t, f, "/Plugins/local-todo/items.data"); len(got.Items) != 0 {
			t.Fatalf("business table no longer readable: %+v", got)
		}
	})
}

func TestViewRejectsSymlinkAndRevokedCaller(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	bundle := viewBundle()
	manifest, err := json.Marshal(bundle.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "plugin.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	for name, data := range bundle.Files {
		if name != "view.js" {
			if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	outside := filepath.Join(t.TempDir(), "private.html")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory, "view.js")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDirectory(directory); err == nil {
		t.Fatal("symlink escaped snapshot install")
	}
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		install(t, f, viewBundle())
		digest := viewDigest(t, f, "local-todo")
		if _, err := f.service.ViewDocument(f.ctx, "local-todo", "main", digest, ""); err != nil {
			t.Fatal(err)
		}
		f.accounts.revoked.Store(true)
		if _, err := f.service.ViewDocument(f.ctx, "local-todo", "main", digest, ""); err == nil {
			t.Fatal("revoked caller read the view on the next request")
		}
		if _, err := f.service.CallView(f.ctx, "local-todo", "table.query", "", jsontext.Value(`{"table":"/Plugins/local-todo/items.data"}`)); err == nil {
			t.Fatal("revoked caller invoked the view on the next request")
		}
	})
}

type recordingPublisher struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *recordingPublisher) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, ev)
	return event.Accepted, nil
}

func (p *recordingPublisher) take() []event.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.Clone(p.events)
	p.events = nil
	return out
}

func TestPluginControlEmitsPluginChanged(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		pub := &recordingPublisher{}
		f.service.SetPublisher(pub)

		expectChanged := func(step string, wantName string, wantEnabled bool, wantDigest bool) {
			t.Helper()
			got := pub.take()
			if len(got) != 1 {
				t.Fatalf("%s: got %d events, want 1", step, len(got))
			}
			if got[0].Type != event.PluginChanged || got[0].ChannelID != "" {
				t.Fatalf("%s: unexpected event envelope: %+v", step, got[0])
			}
			var payload model.PluginChanged
			if err := json.Unmarshal(got[0].Data, &payload); err != nil {
				t.Fatalf("%s: decode payload: %v", step, err)
			}
			if payload.Name != wantName || payload.Enabled != wantEnabled || (payload.Digest != "") != wantDigest {
				t.Fatalf("%s: payload = %+v, want name=%q enabled=%t hasDigest=%t", step, payload, wantName, wantEnabled, wantDigest)
			}
		}

		install(t, f, viewBundle())
		expectChanged("install", "local-todo", true, true)

		if _, err := f.catalog.Call(f.ctx, "plugin.control", "", raw(t, map[string]string{"op": "disable", "name": "local-todo"})); err != nil {
			t.Fatal(err)
		}
		expectChanged("disable", "local-todo", false, true)

		if _, err := f.catalog.Call(f.ctx, "plugin.control", "", raw(t, map[string]string{"op": "disable", "name": "local-todo"})); err != nil {
			t.Fatal(err)
		}
		if redundant := pub.take(); len(redundant) != 0 {
			t.Fatalf("redundant disable emitted %d events", len(redundant))
		}

		if _, err := f.catalog.Call(f.ctx, "plugin.control", "", raw(t, map[string]string{"op": "enable", "name": "local-todo"})); err != nil {
			t.Fatal(err)
		}
		expectChanged("enable", "local-todo", true, true)

		if _, err := f.catalog.Call(f.ctx, "plugin.control", "", raw(t, map[string]string{"op": "uninstall", "name": "local-todo"})); err != nil {
			t.Fatal(err)
		}
		expectChanged("uninstall", "local-todo", false, false)
	})
}

func TestPluginUninstallEmitsChangedEvenWhenCleanupFails(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		pub := &recordingPublisher{}
		f.service.SetPublisher(pub)

		install(t, f, viewBundle())
		_ = pub.take()

		pkgDir := filepath.Join(f.service.directory, "local-todo")
		if err := os.Chmod(pkgDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(pkgDir, 0o755) })

		if err := f.service.Uninstall(f.ctx, "local-todo"); err == nil {
			t.Fatal("expected uninstall directory cleanup to fail under mode 0500")
		}

		got := pub.take()
		if len(got) != 1 {
			t.Fatalf("uninstall after cleanup error emitted %d events, want 1", len(got))
		}
		if got[0].Type != event.PluginChanged {
			t.Fatalf("event type = %q, want %q", got[0].Type, event.PluginChanged)
		}
		var payload model.PluginChanged
		if err := json.Unmarshal(got[0].Data, &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if payload.Name != "local-todo" || payload.Enabled || payload.Digest != "" {
			t.Fatalf("payload = %+v, want {Name:local-todo Enabled:false Digest:}", payload)
		}
	})
}

func TestViewInjectsLayerOrderAndMorningKit(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := viewBundle()
		install(t, f, b)
		digest := viewDigest(t, f, b.Manifest.Name)
		doc, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", digest, "")
		if err != nil {
			t.Fatal(err)
		}
		const wantLayerOrder = "@layer morning-base, theme, base, morning-kit, components, utilities;"
		var renderedBuf strings.Builder
		if _, err := doc.WriteResponse(&renderedBuf, "", ""); err != nil {
			t.Fatal(err)
		}
		rendered := renderedBuf.String()
		if !strings.Contains(rendered, wantLayerOrder) {
			t.Fatalf("plugin view missing layer order rule %q", wantLayerOrder)
		}
		if !strings.Contains(rendered, pluginview.ViewKitCSSPath()) || !strings.Contains(rendered, pluginview.ViewKitRuntimePath()) {
			t.Fatalf("plugin view missing immutable view-kit asset references")
		}
		var inlineBuf strings.Builder
		if _, err := doc.WriteResponseWithOptions(&inlineBuf, pluginview.RenderOptions{InlineKit: true}); err != nil {
			t.Fatal(err)
		}
		inlineRendered := inlineBuf.String()
		if !strings.Contains(inlineRendered, "@layer morning-kit {") || !strings.Contains(inlineRendered, ":where(.mk-btn)") {
			t.Fatalf("inlineKit plugin view missing morning-kit .mk-* styles")
		}
	})
}

func TestViewSingleflightAutoDiscoveryAndCacheEviction(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "local-multi", Description: "Test fixture",
				Version: "1.0.0",
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{
						{ID: "home", Entry: "ui/home.html", Title: "Home"},
					},
					Panels: []model.PluginUIPanel{
						{ID: "aside", Slot: "channel.aside", Entry: "ui/aside.html", Title: "Aside"},
					},
				},
			},
			Files: map[string][]byte{
				"ui/home.html":  []byte(`<head></head><body><script type="module" src="home.ts"></script></body>`),
				"ui/home.ts":    []byte(`import "./theme.css"; import { msg } from "./shared"; console.log(msg);`),
				"ui/aside.html": []byte(`<head></head><body><script type="module" src="aside.ts"></script></body>`),
				"ui/aside.ts":   []byte(`import { msg } from "./shared"; console.log("aside:" + msg);`),
				"ui/shared.ts":  []byte(`export const msg: string = "auto-discovered-ts";`),
				"ui/theme.css":  []byte(`.card { color: rgb(5, 6, 7); }`),
			},
		}
		install(t, f, b)
		digest := viewDigest(t, f, "local-multi")

		var builds atomic.Int32
		gate := make(chan struct{})
		f.service.viewBundleFn = func(ctx context.Context, snap pluginview.Snapshot) (*pluginview.PreparedDocument, error) {
			builds.Add(1)
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return pluginview.BundleWeb(ctx, snap)
		}

		const concurrency = 6
		results := make([]*pluginview.PreparedDocument, concurrency)
		errs := make([]error, concurrency)
		var wg sync.WaitGroup
		for i := range concurrency {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = f.service.ViewDocument(f.ctx, "local-multi", "home", digest, "")
			}(i)
		}
		time.Sleep(30 * time.Millisecond)
		close(gate)
		wg.Wait()

		if builds.Load() != 1 {
			t.Fatalf("concurrent ViewDocument builds = %d, want 1 via singleflight", builds.Load())
		}
		for i := range concurrency {
			if errs[i] != nil {
				t.Fatalf("caller %d failed: %v", i, errs[i])
			}
			var bodyBuf strings.Builder
			if _, err := results[i].WriteResponse(&bodyBuf, "", ""); err != nil {
				t.Fatalf("caller %d write failed: %v", i, err)
			}
			if !strings.Contains(bodyBuf.String(), "rgb(5, 6, 7)") {
				t.Fatalf("caller %d missing auto-discovered imported CSS", i)
			}
		}

		f.service.viewBundleFn = func(ctx context.Context, snap pluginview.Snapshot) (*pluginview.PreparedDocument, error) {
			builds.Add(1)
			return pluginview.BundleWeb(ctx, snap)
		}
		f.service.documents = pluginview.NewCache(1, 64<<20)
		if _, err := f.service.ViewDocument(f.ctx, "local-multi", "home", digest, ""); err != nil {
			t.Fatal(err)
		}
		afterHome := builds.Load()
		if _, err := f.service.ViewDocument(f.ctx, "local-multi", "aside", digest, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ViewDocument(f.ctx, "local-multi", "home", digest, ""); err != nil {
			t.Fatal(err)
		}
		if builds.Load() != afterHome+2 {
			t.Fatalf("expected LRU eviction of home after aside filled 1-entry cache; builds=%d want=%d", builds.Load(), afterHome+2)
		}
	})
}
