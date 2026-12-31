package plugin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestDefaultCatalogURLsValue(t *testing.T) {
	t.Parallel()
	got := DefaultCatalogURLs()
	want := []string{
		"https://mornin.cc/plugins/catalog.json",
		"https://raw.githubusercontent.com/vibeidle/morning-plugins/dist/catalog.json",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("DefaultCatalogURLs() = %v, want %v", got, want)
	}
}

func TestParsePluginCatalogRichMetadataAndTolerantDegradation(t *testing.T) {
	t.Parallel()
	tooLongTitle := strings.Repeat("a", 2049)
	tooLongAuthor := strings.Repeat("b", 257)
	raw := []byte(fmt.Sprintf(`{
		"version": 1,
		"generated": "2026-12-31T00:00:00Z",
		"plugins": [
			{
				"name": "telegram",
				"repo": "vibeidle/morning-plugin-telegram",
				"spec": "github:vibeidle/morning-plugin-telegram",
				"title": "  Telegram  ",
				"titles": {
					"zh-Hans": "Telegram 个人号",
					"en": "Telegram",
					"   ": "blank-key-drop",
					"bad-nul": "bad\u0000value",
					"bad-type": 123
				},
				"description": "Connect personal Telegram accounts.",
				"descriptions": {
					"zh-Hans": "接入 Telegram 个人号与群聊消息。",
					"empty-val": ""
				},
				"icon": {
					"path": "M12 2L2 7l10 5 10-5-10-5z",
					"mode": "fill"
				},
				"author": "  vibeidle  ",
				"official": true,
				"version": "0.1.0",
				"category": "  CHANNELS  ",
				"keywords": ["telegram", "messaging"]
			},
			{
				"name": "bad-icon-plugin",
				"spec": "github:example/bad-icon-plugin",
				"title": %q,
				"titles": "not-a-map",
				"description": "Kept despite malformed optional fields",
				"descriptions": {"zh-Hans": "保留条目"},
				"icon": {"path": "<script>alert(1)</script>"},
				"author": %q,
				"official": false,
				"category": "Integration"
			},
			{
				"name": "lucide-icon-plugin",
				"spec": "github:example/lucide-icon-plugin",
				"icon": "message-square",
				"category": "Workflow"
			},
			{
				"name": "invalid-icon-type",
				"spec": "github:example/invalid-icon-type",
				"icon": 999
			}
		]
	}`, tooLongTitle, tooLongAuthor))

	cat, err := ParsePluginCatalog(raw)
	if err != nil {
		t.Fatalf("ParsePluginCatalog: %v", err)
	}
	if len(cat.Plugins) != 4 {
		t.Fatalf("expected 4 catalog plugins, got %d (%+v)", len(cat.Plugins), cat.Plugins)
	}

	tg := cat.Plugins[0]
	if tg.Title != "Telegram" {
		t.Fatalf("tg.Title = %q, want Telegram", tg.Title)
	}
	if tg.Titles["zh-Hans"] != "Telegram 个人号" || tg.Titles["en"] != "Telegram" || len(tg.Titles) != 2 {
		t.Fatalf("unexpected tg.Titles: %+v", tg.Titles)
	}
	if tg.Descriptions["zh-Hans"] != "接入 Telegram 个人号与群聊消息。" || len(tg.Descriptions) != 1 {
		t.Fatalf("unexpected tg.Descriptions: %+v", tg.Descriptions)
	}
	if tg.Icon == nil || tg.Icon.Path != "M12 2L2 7l10 5 10-5-10-5z" || tg.Icon.ViewBox != "0 0 24 24" || tg.Icon.Mode != "fill" {
		t.Fatalf("unexpected tg.Icon: %+v", tg.Icon)
	}
	if tg.Author != "vibeidle" || !tg.Official {
		t.Fatalf("unexpected tg author/official: author=%q official=%v", tg.Author, tg.Official)
	}
	if tg.Category != "channels" {
		t.Fatalf("tg.Category = %q, want channels", tg.Category)
	}

	bad := cat.Plugins[1]
	if bad.Name != "bad-icon-plugin" || bad.Icon != nil || bad.Title != "" || bad.Author != "" || bad.Titles != nil || bad.Descriptions["zh-Hans"] != "保留条目" || bad.Category != "integration" {
		t.Fatalf("malformed optional fields should degrade cleanly: %+v", bad)
	}

	lucide := cat.Plugins[2]
	if lucide.Icon == nil || lucide.Icon.Name != "message-square" || lucide.Category != "workflow" {
		t.Fatalf("unexpected lucide entry: %+v", lucide)
	}

	invalidIconType := cat.Plugins[3]
	if invalidIconType.Icon != nil {
		t.Fatalf("expected non-string/object icon to degrade to nil, got %+v", invalidIconType.Icon)
	}
}

func TestCommunityCatalogFailoverAndCustomNoFallback(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		var primaryMode atomic.Int32
		var primaryHits atomic.Int32
		var fallbackHits atomic.Int32

		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			switch primaryMode.Load() {
			case 0:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 1:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{not-json`))
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"version":1,"plugins":[{"name":"from-primary","spec":"github:vibeidle/from-primary"}]}`))
			}
		}))
		defer primary.Close()

		fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fallbackHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":1,"plugins":[{"name":"from-fallback","spec":"github:vibeidle/from-fallback","category":"channels","official":true}]}`))
		}))
		defer fallback.Close()

		f.service.SetDefaultCatalogURLs([]string{primary.URL, fallback.URL})

		cat, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil {
			t.Fatalf("primary 503 failover failed: %v", err)
		}
		if len(cat.Plugins) != 1 || cat.Plugins[0].Name != "from-fallback" || !cat.Plugins[0].Official {
			t.Fatalf("expected fallback catalog on primary 503, got %+v", cat)
		}
		if primaryHits.Load() != 1 || fallbackHits.Load() != 1 {
			t.Fatalf("expected primary=1 fallback=1, got primary=%d fallback=%d", primaryHits.Load(), fallbackHits.Load())
		}

		primaryMode.Store(1)
		f.service.SetDefaultCatalogURLs([]string{primary.URL, fallback.URL})
		catInvalid, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil || len(catInvalid.Plugins) != 1 || catInvalid.Plugins[0].Name != "from-fallback" {
			t.Fatalf("expected fallback catalog on invalid JSON from primary, got %+v err=%v", catInvalid, err)
		}

		f.service.SetCatalogSource("off")
		pBefore := primaryHits.Load()
		fbBefore := fallbackHits.Load()
		catOff, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil || !catOff.Disabled || len(catOff.Plugins) != 0 {
			t.Fatalf("expected disabled catalog, got %+v err=%v", catOff, err)
		}
		if primaryHits.Load() != pBefore || fallbackHits.Load() != fbBefore {
			t.Fatalf("off mode must issue 0 HTTP requests")
		}

		brokenCustom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer brokenCustom.Close()

		f.service.SetCatalogSource(brokenCustom.URL)
		if _, err := f.service.ListCommunityCatalog(f.ctx); err == nil {
			t.Fatalf("expected error when custom MORNING_PLUGIN_CATALOG fails without falling back to defaults")
		}
		if fallbackHits.Load() != fbBefore {
			t.Fatalf("custom catalog error must not fall back to default URLs (fallback hits increased from %d to %d)", fbBefore, fallbackHits.Load())
		}
	})
}

func TestCommunityCatalogDefaultEmptyBodyFailover(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		var primaryBody atomic.Value
		var fallbackBody atomic.Value
		var primaryHits atomic.Int32
		var fallbackHits atomic.Int32

		primaryBody.Store("")
		fallbackBody.Store(`{"version":1,"plugins":[{"name":"telegram","spec":"github:vibeidle/morning-plugin-telegram","category":"channels","official":true}]}`)

		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(primaryBody.Load().(string)))
		}))
		defer primary.Close()

		fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fallbackHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fallbackBody.Load().(string)))
		}))
		defer fallback.Close()

		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "zero-byte", body: ""},
			{name: "whitespace-only", body: "   "},
		} {
			primaryHits.Store(0)
			fallbackHits.Store(0)
			primaryBody.Store(tc.body)
			fallbackBody.Store(`{"version":1,"plugins":[{"name":"telegram","spec":"github:vibeidle/morning-plugin-telegram","category":"channels","official":true}]}`)
			f.service.SetDefaultCatalogURLs([]string{primary.URL, fallback.URL})

			cat1, err := f.service.ListCommunityCatalog(f.ctx)
			if err != nil {
				t.Fatalf("%s first fetch failed: %v", tc.name, err)
			}
			if len(cat1.Plugins) != 1 || cat1.Plugins[0].Name != "telegram" {
				t.Fatalf("%s expected fallback telegram plugin, got %+v", tc.name, cat1)
			}
			cat2, err := f.service.ListCommunityCatalog(f.ctx)
			if err != nil {
				t.Fatalf("%s cached second fetch failed: %v", tc.name, err)
			}
			if len(cat2.Plugins) != 1 || cat2.Plugins[0].Name != "telegram" {
				t.Fatalf("%s expected cached fallback telegram plugin, got %+v", tc.name, cat2)
			}
			if primaryHits.Load() != 1 || fallbackHits.Load() != 1 {
				t.Fatalf("%s expected primary=1 fallback=1 across cached reads, got primary=%d fallback=%d", tc.name, primaryHits.Load(), fallbackHits.Load())
			}
		}

		primaryHits.Store(0)
		fallbackHits.Store(0)
		primaryBody.Store("")
		fallbackBody.Store("   \n\t ")
		f.service.SetDefaultCatalogURLs([]string{primary.URL, fallback.URL})
		if _, err := f.service.ListCommunityCatalog(f.ctx); err == nil {
			t.Fatalf("expected error when both primary and fallback return empty/whitespace bodies")
		}
		if primaryHits.Load() != 1 || fallbackHits.Load() != 1 {
			t.Fatalf("expected both primary and fallback attempted once, got primary=%d fallback=%d", primaryHits.Load(), fallbackHits.Load())
		}

		primaryHits.Store(0)
		fallbackHits.Store(0)
		primaryBody.Store(`{"version":1,"plugins":[]}`)
		fallbackBody.Store(`{"version":1,"plugins":[{"name":"telegram","spec":"github:vibeidle/morning-plugin-telegram"}]}`)
		f.service.SetDefaultCatalogURLs([]string{primary.URL, fallback.URL})
		catEmptyValid, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil {
			t.Fatalf("explicit valid empty v1 catalog failed: %v", err)
		}
		if len(catEmptyValid.Plugins) != 0 || primaryHits.Load() != 1 || fallbackHits.Load() != 0 {
			t.Fatalf("explicit valid empty v1 catalog should succeed directly without fallback, got plugins=%+v primary=%d fallback=%d", catEmptyValid.Plugins, primaryHits.Load(), fallbackHits.Load())
		}
	})
}

func TestCommunityCatalogMemoryTTLETag304InvalidationAndSingleflight(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)

		currentTime := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		f.service.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return currentTime
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			currentTime = currentTime.Add(d)
			clockMu.Unlock()
		}

		var hits atomic.Int32
		var seenIfNoneMatch atomic.Value
		var gateMu sync.Mutex
		var blockFirst chan struct{}
		var enteredFirst chan struct{}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			gateMu.Lock()
			bf := blockFirst
			ef := enteredFirst
			gateMu.Unlock()
			if n == 1 && bf != nil && ef != nil {
				close(ef)
				<-bf
			}
			inm := r.Header.Get("If-None-Match")
			seenIfNoneMatch.Store(inm)
			if inm == `"v1"` {
				w.Header().Set("ETag", `"v1"`)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":1,"plugins":[{"name":"telegram","spec":"github:vibeidle/morning-plugin-telegram","title":"Telegram","official":true}]}`))
		}))
		defer srv.Close()

		gateMu.Lock()
		blockFirst = make(chan struct{})
		enteredFirst = make(chan struct{})
		gateMu.Unlock()

		f.service.SetCatalogSource(srv.URL)

		const callers = 4
		var wg sync.WaitGroup
		errs := make(chan error, callers)
		names := make(chan string, callers)
		for range callers {
			wg.Go(func() {
				cat, err := f.service.ListCommunityCatalog(f.ctx)
				if err != nil {
					errs <- err
					return
				}
				if len(cat.Plugins) == 1 {
					names <- cat.Plugins[0].Name
				}
			})
		}
		<-enteredFirst
		close(blockFirst)
		wg.Wait()
		close(errs)
		close(names)
		for err := range errs {
			t.Fatalf("concurrent ListCommunityCatalog failed: %v", err)
		}
		if len(names) != callers {
			t.Fatalf("expected %d results, got %d", callers, len(names))
		}
		if hits.Load() != 1 {
			t.Fatalf("concurrent calls should deduplicate via singleflight to 1 request, got %d", hits.Load())
		}

		advance(4 * time.Minute)
		catCached, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil || len(catCached.Plugins) != 1 || catCached.Plugins[0].Name != "telegram" {
			t.Fatalf("cached hit failed: %+v err=%v", catCached, err)
		}
		if hits.Load() != 1 {
			t.Fatalf("call within TTL must hit cache with 0 extra HTTP requests, got %d", hits.Load())
		}

		advance(2 * time.Minute)
		cat304, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil || len(cat304.Plugins) != 1 || cat304.Plugins[0].Name != "telegram" {
			t.Fatalf("304 revalidation failed: %+v err=%v", cat304, err)
		}
		if hits.Load() != 2 {
			t.Fatalf("expected 2 total HTTP requests after TTL expiry, got %d", hits.Load())
		}
		if got, _ := seenIfNoneMatch.Load().(string); got != `"v1"` {
			t.Fatalf("expected If-None-Match=\"v1\", got %q", got)
		}

		advance(3 * time.Minute)
		if _, err := f.service.ListCommunityCatalog(f.ctx); err != nil {
			t.Fatalf("post-304 cached hit failed: %v", err)
		}
		if hits.Load() != 2 {
			t.Fatalf("304 should refresh TTL so next call within TTL makes 0 requests, got %d", hits.Load())
		}

		f.service.SetCatalogSource(srv.URL)
		if _, err := f.service.ListCommunityCatalog(f.ctx); err != nil {
			t.Fatalf("post-invalidation fetch failed: %v", err)
		}
		if hits.Load() != 3 {
			t.Fatalf("SetCatalogSource must invalidate cache and trigger fresh fetch, got %d hits", hits.Load())
		}
		if got, _ := seenIfNoneMatch.Load().(string); got != "" {
			t.Fatalf("SetCatalogSource must clear prior ETag, got If-None-Match=%q", got)
		}

		const lastModValue = "Thu, 31 Dec 2026 00:00:00 GMT"
		var lmHits atomic.Int32
		var seenIMS atomic.Value
		lmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lmHits.Add(1)
			ims := r.Header.Get("If-Modified-Since")
			seenIMS.Store(ims)
			if ims == lastModValue {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Last-Modified", lastModValue)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":1,"plugins":[{"name":"lm-pkg","spec":"github:vibeidle/lm-pkg"}]}`))
		}))
		defer lmSrv.Close()

		f.service.SetCatalogSource(lmSrv.URL)
		catLM1, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil || len(catLM1.Plugins) != 1 || catLM1.Plugins[0].Name != "lm-pkg" {
			t.Fatalf("initial Last-Modified fetch failed: %+v err=%v", catLM1, err)
		}
		advance(6 * time.Minute)
		catLM2, err := f.service.ListCommunityCatalog(f.ctx)
		if err != nil || len(catLM2.Plugins) != 1 || catLM2.Plugins[0].Name != "lm-pkg" {
			t.Fatalf("If-Modified-Since 304 fetch failed: %+v err=%v", catLM2, err)
		}
		if lmHits.Load() != 2 {
			t.Fatalf("expected 2 requests for Last-Modified server, got %d", lmHits.Load())
		}
		if got, _ := seenIMS.Load().(string); got != lastModValue {
			t.Fatalf("expected If-Modified-Since=%q, got %q", lastModValue, got)
		}
	})
}

func TestInspectAndPreviewSourcePopulateIcon(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifest := `{
		"name": "icon-preview-pkg",
		"version": "1.0.0",
		"title": "Icon Preview",
		"description": "Tests icon propagation in single-plugin preview.",
		"icon": {"path": "M4 12h16M12 4v16", "mode": "fill"},
		"skills": [{"id": "help", "name": "Help", "file": "SKILL.md"}]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# Help\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	preview, err := InspectLocalPackage(t.Context(), dir)
	if err != nil {
		t.Fatalf("InspectLocalPackage: %v", err)
	}
	if preview.Icon == nil || preview.Icon.Path != "M4 12h16M12 4v16" || preview.Icon.ViewBox != "0 0 24 24" || preview.Icon.Mode != "fill" {
		t.Fatalf("InspectLocalPackage missing normalized icon: %+v", preview.Icon)
	}
}
