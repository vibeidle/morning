package plugin

import (
	"context"
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func pluginSearch(t *testing.T, f fixture, ctx context.Context, query string, limit int) model.ContentSearchResult {
	t.Helper()
	result, err := f.workspace.Search(ctx, model.ContentSearch{Query: query, Kinds: []string{"plugin"}, Limit: limit})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func searchContext(f fixture) context.Context {
	return auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
}

func searchBundle() model.PluginBundle {
	b := todoBundle()
	b.Manifest.Docs = []string{"README.md", "guide.md"}
	b.Files["README.md"] = []byte("南京 API oldword")
	b.Files["guide.md"] = []byte("南京 API guideword")
	b.Files["private.txt"] = []byte("privateassetword")
	b.Manifest.Config = jsontext.Value(`{"token":"credentialword"}`)
	b.Files["add.js"] = []byte(`export default input => ({text:input.text,private:"scriptsecretword"})`)
	fn := b.Manifest.Tools["add"]
	fn.Description = "南京 API method"
	b.Manifest.Tools["add"] = fn
	return b
}

func TestPluginDocumentSearchAuthorityAndLifecycle(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
		install(t, f, b)
		if err := h.Write().Model(&model.SearchObject{}).Where("kind = ?", "plugin").Update("reference", "/plugins/legacy/guide.md").Error; err != nil {
			t.Fatal(err)
		}
		ctx := searchContext(f)
		found := pluginSearch(t, f, ctx, "南京 API", 100)
		paths := []string{}
		for _, item := range found.Items {
			paths = append(paths, item.Reference)
			if item.Kind != "plugin" || item.Path != "" || len(item.Hits) == 0 || !strings.Contains(item.Hits[0].Snippet, "南京 API") {
				t.Fatalf("kind/location/snippet: %+v", item)
			}
		}
		slices.Sort(paths)
		if !slices.Equal(paths, []string{"morning://plugins/local-todo/docs/README.md", "morning://plugins/local-todo/docs/guide.md"}) {
			t.Fatalf("match set: %v", paths)
		}
		t.Logf("plugin match set: %v", paths)
		output, err := f.catalog.Call(f.ctx, "doc.search", "", jsontext.Value(`{"q":"南京 API","kinds":["plugin"]}`))
		if err != nil || !strings.Contains(output, "morning://plugins/local-todo/docs/README.md") {
			t.Fatalf("catalog search entry: %s %v", output, err)
		}
		discovery, err := f.catalog.Search(f.ctx, model.ToolQuery{Q: "南京 API"})
		if err != nil || len(discovery.Items) != 1 || discovery.Items[0].Name != "local-todo.add" {
			t.Fatalf("installed lexical discovery: %+v %v", discovery, err)
		}
		for _, secret := range []string{"privateassetword", "credentialword", "scriptsecretword"} {
			if got := pluginSearch(t, f, ctx, secret, 100); len(got.Items) != 0 || got.Pagination.HasMoreAfter || got.Pagination.HasMoreBefore {
				t.Fatalf("private projection leaked: %+v", got)
			}
		}
		denied := morningtool.WithCallGuard(ctx, func(_ context.Context, name string, _ bool) error {
			if strings.HasPrefix(name, "local-") {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		if _, err := f.catalog.Resolve(denied, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("denied execution control: %v", err)
		}
		if _, err := f.service.Documents(denied, "local-todo"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("denied docs control: %v", err)
		}
		empty := pluginSearch(t, f, denied, "南京 API", 1)
		if len(empty.Items) != 0 || !reflect.DeepEqual(empty.Pagination, model.ContentSearchResult{}.Pagination) {
			t.Fatalf("denied title/snippet/count/page leak: %+v", empty)
		}
		if got, err := f.catalog.Search(denied, model.ToolQuery{Q: "南京 API"}); err != nil || len(got.Items) != 0 {
			t.Fatalf("denied catalog leak: %+v %v", got, err)
		}
		page := pluginSearch(t, f, ctx, "南京 API", 1)
		if !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" {
			t.Fatalf("cursor setup: %+v", page)
		}
		if _, err := f.workspace.Search(denied, model.ContentSearch{Query: "南京 API", Kinds: []string{"plugin"}, After: page.Pagination.AfterCursor}); err == nil {
			t.Fatal("authority changed but cursor survived")
		}
		stale := func(cursor string) {
			t.Helper()
			if _, err := f.workspace.Search(ctx, model.ContentSearch{Query: "南京 API", Kinds: []string{"plugin"}, After: cursor}); err == nil {
				t.Fatal("corpus changed but cursor survived")
			}
		}
		if err := f.service.SetEnabled(f.ctx, "local-todo", false); err != nil {
			t.Fatal(err)
		}
		if got := pluginSearch(t, f, ctx, "南京 API", 100); len(got.Items) != 0 {
			t.Fatalf("disabled hits: %+v", got)
		}
		if docs, err := f.service.Documents(f.ctx, "local-todo"); err != nil || len(docs) != 3 {
			t.Fatalf("disabled admin documents: %+v %v", docs, err)
		}
		if list, err := f.service.List(f.ctx); err != nil || slices.ContainsFunc(list, func(p model.PluginSummary) bool { return p.Name == "local-todo" }) {
			t.Fatalf("disabled default catalog: %+v %v", list, err)
		}
		if found, err := f.catalog.Search(f.ctx, model.ToolQuery{Q: "南京 API"}); err != nil || len(found.Items) != 0 {
			t.Fatalf("disabled function catalog: %+v %v", found, err)
		}
		stale(page.Pagination.AfterCursor)
		if err := f.service.SetEnabled(f.ctx, "local-todo", true); err != nil {
			t.Fatal(err)
		}
		page = pluginSearch(t, f, ctx, "南京 API", 1)
		b.Files["README.md"] = []byte("南京 API replacementword")
		install(t, f, b)
		stale(page.Pagination.AfterCursor)
		if got := pluginSearch(t, f, ctx, "oldword", 100); len(got.Items) != 0 {
			t.Fatalf("update retained old text: %+v", got)
		}
		page = pluginSearch(t, f, ctx, "南京 API", 1)
		if err := f.service.Uninstall(f.ctx, "local-todo"); err != nil {
			t.Fatal(err)
		}
		stale(page.Pagination.AfterCursor)
		if got := pluginSearch(t, f, ctx, "南京 API", 100); len(got.Items) != 0 {
			t.Fatalf("uninstall ghost hit: %+v", got)
		}
		b.Files["README.md"] = []byte("南京 API reinstalledword")
		delete(b.Files, "guide.md")
		b.Manifest.Docs = []string{"README.md"}
		install(t, f, b)
		for _, q := range []string{"oldword", "replacementword", "guideword"} {
			if got := pluginSearch(t, f, ctx, q, 100); len(got.Items) != 0 {
				t.Fatalf("reinstall ghost %s: %+v", q, got)
			}
		}
		if got := pluginSearch(t, f, ctx, "reinstalledword", 100); len(got.Items) != 1 {
			t.Fatalf("reinstalled document: %+v", got)
		}
	})
}

func TestPluginDocumentSearchDevReload(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
		dir := t.TempDir()
		write := func(name string, data []byte) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		write("plugin.json", raw(t, b.Manifest))
		for name, data := range b.Files {
			write(name, data)
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		ctx := searchContext(f)
		page := pluginSearch(t, f, ctx, "南京 API", 1)
		if page.Pagination.AfterCursor == "" {
			t.Fatalf("dev cursor setup: %+v", page)
		}
		if _, err := f.workspace.Search(ctx, model.ContentSearch{Query: "南京 API", Kinds: []string{"plugin"}, After: page.Pagination.AfterCursor}); err != nil {
			t.Fatalf("unchanged dev cursor: %v", err)
		}
		write("README.md", []byte("南京 API devreplacementword"))
		if got := pluginSearch(t, f, ctx, "devreplacementword", 100); len(got.Items) != 1 {
			t.Fatalf("dev reload missing new document: %+v", got)
		}
		if got := pluginSearch(t, f, ctx, "oldword", 100); len(got.Items) != 0 {
			t.Fatalf("dev reload retained old document: %+v", got)
		}
		if _, err := f.workspace.Search(ctx, model.ContentSearch{Query: "南京 API", Kinds: []string{"plugin"}, After: page.Pagination.AfterCursor}); err == nil {
			t.Fatal("dev reload accepted stale cursor")
		}
		if err := f.service.Uninstall(f.ctx, "local-todo"); err != nil {
			t.Fatal(err)
		}
		if got := pluginSearch(t, f, ctx, "devreplacementword", 100); len(got.Items) != 0 {
			t.Fatalf("uninstalled dev ghost: %+v", got)
		}
	})
}

func TestPluginDocumentSearchTransactionRollback(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
		install(t, f, b)
		ctx := searchContext(f)
		page := pluginSearch(t, f, ctx, "南京 API", 1)
		var fail atomic.Bool
		fail.Store(true)
		if err := h.Write().Callback().Create().After("gorm:create").Register("test:plugin-fragment-failure", func(tx *gorm.DB) {
			if fail.Load() && tx.Statement.Table == "search_fragments" {
				_ = tx.AddError(errors.ErrInternal.New("Injected after fragment publication"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		replacement := searchBundle()
		replacement.Files["README.md"] = []byte("南京 API rollbackword")
		if _, err := f.service.Install(f.ctx, replacement, ""); err == nil {
			t.Fatal("failed index publication accepted")
		}
		fail.Store(false)
		if got := pluginSearch(t, f, ctx, "oldword", 100); len(got.Items) != 1 {
			t.Fatalf("failed update lost original hit: %+v", got)
		}
		if got := pluginSearch(t, f, ctx, "rollbackword", 100); len(got.Items) != 0 {
			t.Fatalf("failed update leaked new text: %+v", got)
		}
		docs, err := f.service.Documents(f.ctx, "local-todo")
		if err != nil || !strings.Contains(docs[1].Content, "oldword") {
			t.Fatalf("source/index rollback mismatch: %+v %v", docs, err)
		}
		if _, err := f.workspace.Search(ctx, model.ContentSearch{Query: "南京 API", Kinds: []string{"plugin"}, After: page.Pagination.AfterCursor}); err != nil {
			t.Fatalf("rolled-back corpus invalidated cursor: %v", err)
		}
		var failDelete atomic.Bool
		failDelete.Store(true)
		if err := h.Write().Callback().Delete().After("gorm:delete").Register("test:plugin-delete-failure", func(tx *gorm.DB) {
			if failDelete.Load() && tx.Statement.Table == "search_objects" {
				_ = tx.AddError(errors.ErrInternal.New("Injected after projection removal"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		for _, op := range []func() error{func() error { return f.service.SetEnabled(f.ctx, "local-todo", false) }, func() error { return f.service.Uninstall(f.ctx, "local-todo") }} {
			if err := op(); err == nil {
				t.Fatal("failed projection removal accepted")
			}
			if got := pluginSearch(t, f, ctx, "oldword", 100); len(got.Items) != 1 {
				t.Fatalf("rolled-back lifecycle lost hit: %+v", got)
			}
			if _, err := f.catalog.Resolve(f.ctx, "local-todo.add"); err != nil {
				t.Fatalf("rolled-back lifecycle lost source: %v", err)
			}
		}
		failDelete.Store(false)
	})
}

func TestPluginDocumentSearchConcurrentReplacement(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
		install(t, f, b)
		ctx := searchContext(f)
		reached, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		f.workspace = workspace.New(f.store, searchBarrierCatalog{Catalog: f.catalog, reached: reached, release: release})
		type result struct {
			out model.ContentSearchResult
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := f.workspace.Search(ctx, model.ContentSearch{Query: "南京 API", Kinds: []string{"plugin"}})
			done <- result{out, err}
		}()
		select {
		case <-reached:
		case <-time.After(3 * time.Second):
			t.Fatal("search did not reach snapshot barrier")
		}
		b.Files["README.md"] = []byte("南京 API private replacementword")
		install(t, f, b)
		unblock()
		got := <-done
		if got.err != nil {
			t.Fatal(got.err)
		}
		for _, item := range got.out.Items {
			if strings.Contains(string(raw(t, item)), "replacementword") {
				t.Fatalf("old authorization projected new bundle: %+v", got.out)
			}
		}
		f.workspace = workspace.New(f.store, f.catalog)
		if current := pluginSearch(t, f, ctx, "replacementword", 100); len(current.Items) != 1 {
			t.Fatalf("fresh authority missed replacement: %+v", current)
		}
	})
}

// The barrier sits after real authorization and before opening the search transaction.
type searchBarrierCatalog struct {
	*morningtool.Catalog
	reached chan struct{}
	release chan struct{}
}

func (c searchBarrierCatalog) PluginSearchKeys(ctx context.Context) ([]string, error) {
	keys, err := c.Catalog.PluginSearchKeys(ctx)
	close(c.reached)
	<-c.release
	return keys, err
}
