package plugin

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPromptOmitsUnpublishedPackageFiles(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		bundle := todoBundle()
		entry := bundle.Manifest.Tools["add"]
		entry.ChatEntry = "Add a todo"
		bundle.Manifest.Tools["add"] = entry
		install(t, f, bundle)
		bundle.Manifest.Name = "local-healthy"
		install(t, f, bundle)
		bundle.Manifest.Name = "local-todo"
		check := func(available bool) {
			t.Helper()
			capabilities, err := f.catalog.CapabilityMap(f.ctx)
			has := func(name string) bool {
				return slices.ContainsFunc(capabilities.Plugins, func(row model.CapabilityPlugin) bool { return row.Name == name })
			}
			if err != nil || !has("local-healthy.add") || has("local-todo.add") != available {
				t.Fatalf("healthy entry=%t, local entry=%t (want %t): %v", has("local-healthy.add"), has("local-todo.add"), available, err)
			}
		}
		check(true)
		script := filepath.Join(f.service.directory, bundle.Manifest.Name, entry.Script)
		if err := os.WriteFile(script, []byte(`export default () => ({changed:true})`), 0600); err != nil {
			t.Fatal(err)
		}
		check(false)
	})
}

// promptEntries reads the plugin entries a Chat session would freeze into its capability map.
func promptEntries(catalog *morningtool.Catalog, ctx context.Context) ([]model.CapabilityPlugin, error) {
	capabilities, err := catalog.CapabilityMap(ctx)
	return capabilities.Plugins, err
}

func TestPromptEntriesPropagateCatalogFailures(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		bundle := todoBundle()
		entry := bundle.Manifest.Tools["add"]
		entry.ChatEntry = "Add an item"
		bundle.Manifest.Tools["add"] = entry
		install(t, f, bundle)
		entries, err := promptEntries(f.catalog, f.ctx)
		if err != nil || len(entries) == 0 {
			t.Fatal("missing authorized prompt entries", entries, err)
		}
		canceled, cancel := context.WithCancel(f.ctx)
		cancel()
		guardFailure := errors.ErrUnavailable.New("Guard storage unavailable")
		for _, item := range []struct {
			ctx context.Context
			err error
		}{
			{t.Context(), errors.ErrUnauthenticated},
			{morningtool.WithAccess(t.Context(), morningtool.Access{Subject: "fixture-reader-key"}), errors.ErrPermissionDenied},
			{canceled, context.Canceled},
			{morningtool.WithCallGuard(f.ctx, func(context.Context, string, bool) error { return guardFailure }), guardFailure},
		} {
			if rows, err := promptEntries(f.catalog, item.ctx); len(rows) != 0 || !errors.Is(err, item.err) {
				t.Errorf("prompt entries = %+v, %v; want %v", rows, err, item.err)
			}
		}
		if err := handle.Write().Migrator().DropTable(&model.PluginPackage{}); err != nil {
			t.Fatal(err)
		}
		if rows, err := promptEntries(f.catalog, f.ctx); err == nil || len(rows) != 0 {
			t.Fatalf("catalog storage failure returned a partial prompt: %+v, %v", rows, err)
		}
	})
}

func TestDevValidationErrorVisibility(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		install(t, f, searchBundle())
		allowed := searchContext(f)
		denied := morningtool.WithCallGuard(allowed, func(_ context.Context, name string, _ bool) error {
			if strings.HasPrefix(name, "local-restricted.") {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		entries := []struct {
			name   string
			direct bool
			call   func(context.Context) (any, error)
		}{
			{"plugin.list/docs", true, func(ctx context.Context) (any, error) {
				return f.catalog.Call(ctx, "plugin.list", "", jsontext.Value(`{"kind":"docs","name":"local-restricted"}`))
			}},
			{"Resolve", true, func(ctx context.Context) (any, error) {
				return f.service.Resolve(ctx, "local-restricted.add")
			}},
			{"catalog.Resolve", true, func(ctx context.Context) (any, error) {
				return f.catalog.Resolve(ctx, "local-restricted.add")
			}},
			{"Accept", true, func(ctx context.Context) (any, error) {
				return f.service.Accept(ctx, "local-restricted.add", jsontext.Value(`{"text":"hello"}`))
			}},
			{"AssetContext", true, func(ctx context.Context) (any, error) {
				_, err := f.service.AssetContext(ctx, "local-restricted")
				return nil, err
			}},
			{"ViewDocument", true, func(ctx context.Context) (any, error) {
				return f.service.ViewDocument(ctx, "local-restricted", "main", strings.Repeat("0", 64), "")
			}},
			{"SearchDocuments", false, func(ctx context.Context) (any, error) { return f.service.SearchDocuments(ctx) }},
			{"PluginSearchKeys", false, func(ctx context.Context) (any, error) { return f.catalog.PluginSearchKeys(ctx) }},
			{"catalog.Search", false, func(ctx context.Context) (any, error) { return f.catalog.Search(ctx, model.ToolQuery{Q: "南京 API"}) }},
			{"List", false, func(ctx context.Context) (any, error) { return f.service.List(ctx) }},
			{"doc.search/plugin", false, func(ctx context.Context) (any, error) {
				return f.catalog.Call(ctx, "doc.search", "", jsontext.Value(`{"q":"南京 API","kinds":["plugin"]}`))
			}},
			{"doc.search/default", false, func(ctx context.Context) (any, error) {
				return f.catalog.Call(ctx, "doc.search", "", jsontext.Value(`{"q":"南京 API"}`))
			}},
			{"Workspace/plugin", false, func(ctx context.Context) (any, error) {
				return f.workspace.Search(ctx, model.ContentSearch{Query: "南京 API", Kinds: []string{"plugin"}})
			}},
			{"Workspace/default", false, func(ctx context.Context) (any, error) {
				return f.workspace.Search(ctx, model.ContentSearch{Query: "南京 API"})
			}},
		}
		baseline := map[string]any{}
		for _, entry := range entries {
			if !entry.direct {
				out, err := entry.call(denied)
				if err != nil {
					t.Fatal(err)
				}
				baseline[entry.name] = out
				if !strings.Contains(fmt.Sprint(baseline[entry.name]), "local-todo") {
					t.Fatalf("%s has no allowed package control: %+v", entry.name, baseline[entry.name])
				}
			}
		}
		b := searchBundle()
		b.Manifest.Name = "local-restricted"
		read := b.Manifest.Tools["add"]
		read.ReadOnly = true
		b.Manifest.Tools["read"] = read
		b.Manifest.Docs = []string{"restricted-guide.md"}
		b.Files["restricted-guide.md"] = []byte("南京 API restricted documentation")
		addFn := b.Manifest.Tools["add"]
		b.Manifest.Tools["add"] = addFn
		b.Manifest.UI = &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Restricted"}}}
		b.Files["index.html"] = []byte("<p>Restricted view</p>")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw(t, b.Manifest), 0600); err != nil {
			t.Fatal(err)
		}
		for name, data := range b.Files {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.Resolve(denied, "local-restricted.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("denied execution control: %v", err)
		}
		if _, err := f.catalog.Resolve(allowed, "local-restricted.add"); err != nil {
			t.Fatalf("allowed execution control: %v", err)
		}
		readOnly := morningtool.WithCallGuard(allowed, func(_ context.Context, name string, readOnly bool) error {
			if strings.HasPrefix(name, "local-restricted.") && !readOnly {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		if _, err := f.catalog.Resolve(readOnly, "local-restricted.read"); err != nil {
			t.Fatalf("read-only execution control: %v", err)
		}
		if _, err := f.catalog.Resolve(readOnly, "local-restricted.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("write execution control: %v", err)
		}
		if err := os.Remove(filepath.Join(dir, "restricted-guide.md")); err != nil {
			t.Fatal(err)
		}
		wantError := errors.ErrInvalidArgument.New("Missing package file: restricted-guide.md").Error()
		for _, entry := range entries {
			t.Run(entry.name, func(t *testing.T) {
				out, err := entry.call(denied)
				if entry.direct {
					if !errors.Is(err, errors.ErrPermissionDenied) {
						t.Errorf("denied caller got validation instead of permission error: %v", err)
					}
				} else if err != nil || !reflect.DeepEqual(out, baseline[entry.name]) {
					t.Errorf("restricted package changed allowed results: %+v, %v; want %+v", out, err, baseline[entry.name])
				}
				text := fmt.Sprint(out)
				if err != nil {
					text += err.Error()
				}
				for _, secret := range []string{"local-restricted", "restricted-guide.md", "Missing package file", dir} {
					if strings.Contains(text, secret) {
						t.Errorf("restricted detail %q leaked: %s", secret, text)
					}
				}
				if _, err := entry.call(allowed); err == nil || err.Error() != wantError {
					t.Errorf("authorized caller lost original validation: %v; want %s", err, wantError)
				}
				want := wantError
				if entry.name == "Resolve" || entry.name == "catalog.Resolve" || entry.name == "Accept" {
					want = errors.ErrPermissionDenied.Error()
				}
				if _, err := entry.call(readOnly); err == nil || err.Error() != want {
					t.Errorf("wrong diagnostic for this entry: %v; want %s", err, want)
				}
			})
		}
		if out, err := f.catalog.Call(denied, "plugin.list", "", jsontext.Value(`{"kind":"docs","name":"local-todo"}`)); err != nil || !strings.Contains(out, "南京 API guideword") {
			t.Fatalf("allowed package docs lost: %s %v", out, err)
		}
		b.Manifest.Description += " doc.read"
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw(t, b.Manifest), 0600); err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			t.Run("changedPermissions/"+entry.name, func(t *testing.T) {
				if _, err := entry.call(allowed); err == nil || err.Error() != wantError {
					t.Errorf("display declaration masked validation: %v", err)
				}
			})
		}
	})
}

func TestDevValidationAfterBundleRead(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := viewBundle()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw(t, b.Manifest), 0600); err != nil {
			t.Fatal(err)
		}
		for name, data := range b.Files {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		denied := morningtool.WithCallGuard(f.ctx, func(_ context.Context, name string, _ bool) error {
			if strings.HasPrefix(name, "local-") || (strings.HasPrefix(name, "recap.") || strings.HasPrefix(name, "extract.")) {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		if _, err := f.catalog.Resolve(denied, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("denied control: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "items.data"), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadDirectory(dir); err != nil {
			t.Fatalf("fixture must reach validation after bundle read: %v", err)
		}
		for name, call := range map[string]func(context.Context) error{
			"plugin.list/docs": func(ctx context.Context) error {
				_, err := f.catalog.Call(ctx, "plugin.list", "", jsontext.Value(`{"kind":"docs","name":"local-todo"}`))
				return err
			},
			"Resolve": func(ctx context.Context) error { _, err := f.service.Resolve(ctx, "local-todo.add"); return err },
			"Accept": func(ctx context.Context) error {
				_, err := f.service.Accept(ctx, "local-todo.add", jsontext.Value(`{"text":"hello"}`))
				return err
			},
			"ViewDocument": func(ctx context.Context) error {
				_, err := f.service.ViewDocument(ctx, "local-todo", "main", strings.Repeat("0", 64), "")
				return err
			},
			"AssetContext": func(ctx context.Context) error { _, err := f.service.AssetContext(ctx, "local-todo"); return err },
		} {
			t.Run(name, func(t *testing.T) {
				if err := call(denied); !errors.Is(err, errors.ErrPermissionDenied) || err.Error() != errors.ErrPermissionDenied.Error() {
					t.Errorf("denied secondary validation leaked: %v", err)
				}
				if err := call(f.ctx); err == nil || !strings.Contains(err.Error(), "Invalid template: items.data") {
					t.Errorf("authorized secondary validation lost: %v", err)
				}
			})
		}
		for name, call := range map[string]func(context.Context) (int, error){
			"List": func(ctx context.Context) (int, error) { out, err := f.service.List(ctx); return len(out), err },
			"SearchDocuments": func(ctx context.Context) (int, error) {
				out, err := f.service.SearchDocuments(ctx)
				return len(out), err
			},
			"catalog.Search": func(ctx context.Context) (int, error) {
				out, err := f.catalog.Search(ctx, model.ToolQuery{Q: "todo"})
				return len(out.Items), err
			},
		} {
			t.Run(name, func(t *testing.T) {
				if count, err := call(denied); err != nil || count != 0 {
					t.Errorf("denied secondary validation in search: count=%d error=%v", count, err)
				}
				if _, err := call(f.ctx); err == nil || !strings.Contains(err.Error(), "Invalid template: items.data") {
					t.Errorf("authorized secondary validation lost: %v", err)
				}
			})
		}
	})
}
