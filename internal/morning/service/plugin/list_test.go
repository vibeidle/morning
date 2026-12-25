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

func TestListPackagesAuthorityAndLifecycle(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
		install(t, f, b)
		other := searchBundle()
		other.Manifest.Name, other.Manifest.Description = "local-hidden", "Hidden package description"
		install(t, f, other)
		ctx := morningtool.WithCallGuard(f.ctx, func(_ context.Context, name string, _ bool) error {
			if strings.HasPrefix(name, "local-hidden.") || (strings.HasPrefix(name, "recap.") || strings.HasPrefix(name, "extract.")) {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		if _, err := f.catalog.Resolve(ctx, "local-todo.add"); err != nil {
			t.Fatalf("allowed execution control: %v", err)
		}
		if _, err := f.catalog.Resolve(ctx, "local-hidden.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("denied execution control: %v", err)
		}
		assertList := func(want []model.PluginSummary) {
			t.Helper()
			got, err := f.service.List(ctx)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("public package list: %+v, %v; want %+v", got, err, want)
			}
		}
		want := []model.PluginSummary{{Name: "local-todo", Title: "local-todo", Description: "Todo methods", Version: "1.0.0", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, RiskLevel: model.PluginRiskStandard, Capabilities: []string{"tools"}, Enabled: true, Documents: []string{"README.md", "guide.md"}, Tools: []model.PluginToolSummary{{Name: "local-todo.add", Description: b.Manifest.Tools["add"].Description, InputSchema: jsontext.Value(`{"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"}`), AgentVisible: true}}}}
		assertList(want)
		if err := f.service.SetEnabled(f.ctx, "local-todo", false); err != nil {
			t.Fatal(err)
		}
		assertList([]model.PluginSummary{})
		if err := f.service.SetEnabled(f.ctx, "local-todo", true); err != nil {
			t.Fatal(err)
		}
		assertList(want)
		b.Manifest.Version, b.Manifest.Description = "2.0.0", "Replacement methods"
		b.Manifest.Docs = []string{"new.md"}
		b.Files["new.md"] = []byte("Replacement documentation")
		install(t, f, b)
		want[0].Version, want[0].Description, want[0].Documents = "2.0.0", "Replacement methods", []string{"new.md", "README.md"}
		assertList(want)
		if err := f.service.Uninstall(f.ctx, "local-todo"); err != nil {
			t.Fatal(err)
		}
		assertList([]model.PluginSummary{})
		b.Manifest.Docs = nil
		delete(b.Files, "README.md")
		install(t, f, b)
		want[0].Documents = []string{}
		assertList(want)
		if err := f.service.SetEnabled(f.ctx, "local-hidden", false); err != nil {
			t.Fatal(err)
		}
		got, err := f.service.List(ctx)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("disabled package exposed to administrator: %+v %v", got, err)
		}
	})
}

func TestListDevErrorRequiresExecutionAuthority(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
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
			if strings.HasPrefix(name, "local-todo.") || (strings.HasPrefix(name, "recap.") || strings.HasPrefix(name, "extract.")) {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		if _, err := f.catalog.Resolve(denied, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("execution control: %v", err)
		}
		if got, err := f.service.List(f.ctx); err != nil || len(got) != 1 || got[0].Name != "local-todo" {
			t.Fatalf("allowed control: %+v %v", got, err)
		}
		disabled := searchBundle()
		disabled.Manifest.Name = "local-disabled"
		install(t, f, disabled)
		if err := f.service.SetEnabled(f.ctx, disabled.Manifest.Name, false); err != nil {
			t.Fatal(err)
		}
		assertManagement := func(enabled bool) {
			t.Helper()
			items, err := f.service.ManagementList(f.ctx)
			if err != nil || len(items) != 2 {
				t.Fatalf("management catalog lost installed packages: items=%+v err=%v", items, err)
			}
			for name, wantEnabled := range map[string]bool{"local-todo": true, "local-disabled": enabled} {
				index := slices.IndexFunc(items, func(item model.PluginSummary) bool { return item.Name == name })
				if index < 0 || items[index].Enabled != wantEnabled {
					t.Fatalf("management package %s enabled=%t: %+v", name, wantEnabled, items)
				}
				item := items[index]
				if item.Description != b.Manifest.Description || item.Version != b.Manifest.Version || !slices.Equal(item.Documents, b.Manifest.Docs) || len(item.Tools) != len(b.Manifest.Tools) {
					t.Fatalf("management metadata lost for %s: %+v", name, item)
				}
			}
		}
		assertManagement(false)
		if err := os.Remove(filepath.Join(dir, "guide.md")); err != nil {
			t.Fatal(err)
		}
		assertManagement(false)
		if got, err := f.service.List(denied); err != nil || len(got) != 0 {
			t.Fatalf("denied dev error escaped into catalog: %+v %v", got, err)
		}
		_, listErr := f.service.List(f.ctx)
		_, docsErr := f.service.Documents(f.ctx, "local-todo")
		if listErr == nil || docsErr == nil || listErr.Error() != docsErr.Error() || !strings.Contains(listErr.Error(), "guide.md") {
			t.Fatalf("allowed validation must match docs: list=%v docs=%v", listErr, docsErr)
		}
		if err := f.service.SetEnabled(f.ctx, disabled.Manifest.Name, true); err != nil {
			t.Fatal(err)
		}
		assertManagement(true)
		if _, err := f.catalog.Resolve(f.ctx, "local-disabled.add"); err != nil {
			t.Fatalf("healthy package could not be re-enabled: %v", err)
		}

	})
}

func TestListFunctionsCompleteAndAuthorized(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
		for i := range 25 {
			b.Manifest.Tools[fmt.Sprintf("run%02d", i)] = b.Manifest.Tools["add"]
		}
		install(t, f, b)
		disabled := searchBundle()
		disabled.Manifest.Name = "local-disabled"
		install(t, f, disabled)
		if err := f.service.SetEnabled(f.ctx, disabled.Manifest.Name, false); err != nil {
			t.Fatal(err)
		}
		ctx := morningtool.WithCallGuard(f.ctx, func(_ context.Context, name string, _ bool) error {
			if name == "local-todo.run01" {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		rows, err := f.service.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Name != "local-todo" || len(rows[0].Tools) != 25 {
			t.Fatalf("complete authorized list: %+v", rows)
		}
		found := false
		for _, fn := range rows[0].Tools {
			if fn.Name == "local-todo.run01" {
				t.Fatal("unauthorized function exposed")
			}
			if fn.Name == "local-todo.run24" {
				found = true
			}
			if string(fn.InputSchema) != `{"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"}` || fn.Description != b.Manifest.Tools["add"].Description {
				t.Fatalf("function metadata lost: %+v", fn)
			}
		}
		if !found {
			t.Fatal("last function truncated")
		}
	})
}

func TestListFunctionsRequireObjectInput(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := searchBundle()
		for name, schema := range map[string]string{
			"string":       `{"type":"string"}`,
			"number":       `{"type":"number"}`,
			"integer":      `{"type":"integer"}`,
			"array":        `{"type":"array"}`,
			"boolean":      `{"type":"boolean"}`,
			"null":         `{"type":"null"}`,
			"scalar_union": `{"type":["string","number"]}`,
			"object_union": `{"type":["object","string"]}`,
			"untyped":      `{"required":["text"],"properties":{"text":{"type":"string"}}}`,
			"any":          `true`,
			"never":        `false`,
		} {
			fn := b.Manifest.Tools["add"]
			fn.InputSchema = jsontext.Value(schema)
			b.Manifest.Tools[name] = fn
		}
		install(t, f, b)
		for _, name := range []string{"add", "any", "object_union", "untyped"} {
			if _, err := f.service.Accept(f.ctx, "local-todo."+name, jsontext.Value(`{"text":"positive"}`)); err != nil {
				t.Fatalf("object input rejected for %s: %v", name, err)
			}
		}
		for _, input := range []jsontext.Value{jsontext.Value(`{}`), jsontext.Value(`"valid string"`)} {
			if _, err := f.service.Accept(f.ctx, "local-todo.string", input); err == nil {
				t.Fatalf("string declaration unexpectedly accepted %s", input)
			}
		}
		rows, err := f.service.List(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Name != "local-todo" {
			t.Fatalf("packages: %+v", rows)
		}
		names := []string{}
		for _, fn := range rows[0].Tools {
			names = append(names, fn.Name)
		}
		want := []string{"local-todo.add", "local-todo.any", "local-todo.object_union", "local-todo.untyped"}
		if !reflect.DeepEqual(names, want) {
			t.Fatalf("object-input function list = %v, want %v", names, want)
		}
	})
}
