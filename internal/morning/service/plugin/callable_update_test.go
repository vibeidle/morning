package plugin

import (
	"context"
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"uuid"

	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestReviewer828PartialSchema(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		function := bundle.Manifest.Tools["add"]
		function.PartialStatus = true
		function.OutputSchema = jsontext.Value(`{"type":"object","required":["status"],"allOf":[{"properties":{"status":{"enum":["ok","failed"]}}}]}`)
		bundle.Manifest.Tools["add"] = function
		bundle.Files[function.Script] = []byte(`export default () => ({status:"partial"})`)
		for _, op := range []string{"validate", "install"} {
			_, err := fixture.catalog.Call(fixture.ctx, "plugin.install", "", raw(t, map[string]any{"op": op, "bundle": bundle}))
			if err == nil {
				t.Errorf("%s accepted declaration whose schema excludes partial", op)
			}
		}
		output, err := fixture.catalog.Call(fixture.ctx, "local-todo.add", "", jsontext.Value(`{"text":"-"}`))
		if err == nil {
			t.Fatalf("rejected package was callable: %s", output)
		}
		for _, sample := range []struct {
			schema string
			valid  bool
		}{
			{`{"allOf":[{"type":["object","string"]},{"$ref":"#/$defs/partial"}],"$defs":{"partial":{"enum":[{"status":"partial","text":"more"},{"text":"done"}]}}}`, false},
			{`{"anyOf":[{"type":"object"},{"const":"done"}]}`, false},
			{`{"type":"object","properties":{"text":{"type":"string"}}}`, false},
			{`{"$defs":{"status":{"anyOf":[{"const":"done"},{"type":"number"}]}},"type":"object","properties":{"status":{"$ref":"#/$defs/status"}}}`, false},
		} {
			function.OutputSchema = jsontext.Value(sample.schema)
			bundle.Manifest.Tools["add"] = function
			_, err := fixture.catalog.Call(fixture.ctx, "plugin.install", "", raw(t, map[string]any{"op": "validate", "bundle": bundle}))
			if (err == nil) != sample.valid {
				t.Fatalf("partial output %s: valid=%v, error=%v", sample.schema, sample.valid, err)
			}
		}
		function.OutputSchema = jsontext.Value(`{"type":"object","properties":{"status":{"allOf":[{"$ref":"#/$defs/status"}]}},"$defs":{"status":{"enum":["partial"]}},"allOf":[{"required":["text"],"properties":{"text":{"type":"string"}}}]}`)
		bundle.Manifest.Tools["add"] = function
		bundle.Files[function.Script] = []byte(`export default input => input.text==="done"?{text:"done"}:{text:"remaining",status:"partial"}`)
		install(t, fixture, bundle)
		for _, text := range []string{"partial", "done"} {
			output, err := fixture.catalog.Call(fixture.ctx, "local-todo.add", "", raw(t, map[string]string{"text": text}))
			if err != nil || strings.Contains(output, `"status"`) != (text == "partial") {
				t.Fatal(output, err)
			}
		}
	})
}

func TestReviewer828DeletedDevPoolGainsTemplate(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		admin := fixtureAdmin(t)
		bundle := todoBundle()
		directory := t.TempDir()
		sourceFixtureDirectory(t, directory, bundle)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatal(err)
		}
		const poolPath = "/Plugins/local-todo"
		pool, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: poolPath})
		if err != nil {
			t.Fatal(err)
		}
		removed, err := fixture.workspace.ApplyPatch(admin, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Delete Directory: "+poolPath+"\n*** If Match: "+pool.ETag+"\n*** End Patch")
		if err != nil || removed.Status != "committed" {
			t.Fatal(removed, err)
		}
		bundle.Manifest.Version = "2.0.0"
		bundle.Manifest.Templates = []string{"new.data"}
		bundle.Files["new.data"] = []byte(`{"name":"New","fields":[{"name":"note","kind":"text"}]}`)
		sourceFixtureDirectory(t, directory, bundle)
		_, resolveErr := fixture.service.Resolve(fixture.ctx, "local-todo.add")
		replacement, readErr := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: poolPath})
		artifact, tableErr := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: poolPath + "/new.data"})
		if !errors.Is(resolveErr, ErrTargetMissing) || readErr == nil || tableErr == nil {
			t.Fatalf("read-side dev reload: oldPool=%s resolve=%v newPool=%s newTable=%s", pool.Node.ID, resolveErr, replacement.Node.ID, artifact.Node.ID)
		}
		created, err := fixture.workspace.ApplyPatch(admin, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Add Directory: "+poolPath+"\n*** End Patch")
		if err != nil || created.Status != "committed" {
			t.Fatal(created, err)
		}
		if _, err := fixture.service.Resolve(fixture.ctx, "local-todo.add"); !errors.Is(err, ErrTargetMissing) {
			t.Fatalf("dev reload accepted the namesake pool: %v", err)
		}
		if _, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: poolPath + "/new.data"}); err == nil {
			t.Fatal("dev reload wrote a template into the namesake pool")
		}
		var runs int64
		if err := handle.Read().Model(&model.RunAssignment{}).Count(&runs).Error; err != nil || runs != 0 {
			t.Fatal(runs, err)
		}
		bundle.Manifest.Name = "local-moved"
		bundle.Manifest.Templates = nil
		directory = t.TempDir()
		sourceFixtureDirectory(t, directory, bundle)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatal(err)
		}
		from := model.PluginPoolPath(bundle.Manifest.Name)
		retained, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: from})
		if err != nil {
			t.Fatal(err)
		}
		const moved = "/data/relocated"
		move, err := fixture.workspace.Move(admin, model.WorkspaceMove{Path: from, Destination: moved, IfMatch: retained.ETag, RequestID: uuid.NewV7().String()})
		if err != nil || move.Status != "committed" {
			t.Fatal(move, err)
		}
		bundle.Manifest.Templates = []string{"new.data"}
		sourceFixtureDirectory(t, directory, bundle)
		if _, err := fixture.service.Resolve(fixture.ctx, "local-moved.add"); err != nil {
			t.Fatal(err)
		}
		current, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: moved + "/new.data"})
		if err != nil || current.Node.ParentID != retained.Node.ID {
			t.Fatalf("template did not follow its bound pool: %v, %v", current.Node, err)
		}
		if _, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: from}); err == nil {
			t.Fatal("reload recreated the moved pool at its old path")
		}
	})
}

func TestReviewer828ComposedDestination(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		function := bundle.Manifest.Tools["add"]
		function.Parameters = map[string]string{"destination": "outputDir"}
		function.InputSchema = jsontext.Value(`{"type":"object"}`)
		bundle.Manifest.Tools["add"] = function
		directory := t.TempDir()
		sourceFixtureDirectory(t, directory, bundle)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatal(err)
		}
		function.InputSchema = jsontext.Value(`{"type":"object","properties":{"destination":{"allOf":[{"type":"string"}]}}}`)
		bundle.Manifest.Tools["add"] = function
		sourceFixtureDirectory(t, directory, bundle)
		if _, err := fixture.service.Resolve(fixture.ctx, "local-todo.add"); err == nil {
			t.Error("dev published string-only destination")
		}
		for _, op := range []string{"validate", "install"} {
			_, err := fixture.catalog.Call(fixture.ctx, "plugin.install", "", raw(t, map[string]any{"op": op, "bundle": bundle}))
			if err == nil {
				t.Errorf("%s accepted string-only destination", op)
			}
		}
		if inv, err := discoverPackages(fstest.MapFS{"local-todo/plugin.json": {Data: raw(t, bundle.Manifest)}, "local-todo/add.js": {Data: bundle.Files[function.Script]}}); err != nil || len(inv.packages) != 0 || len(inv.failures) != 1 {
			t.Errorf("embedded loader accepted string-only destination: %+v %v", inv, err)
		}
		for _, sample := range []struct {
			schema string
			valid  bool
		}{
			{`{"$defs":{"args":{"properties":{"destination":{"anyOf":[{"type":"boolean"},{"$ref":"#/$defs/node"}]}}},"node":{"type":"object","required":["ref"]}},"allOf":[{"$ref":"#/$defs/args"},{"type":"object","required":["title"]}]}`, false},
			{`{"properties":{"destination":{"allOf":[{"$ref":"#/$defs/node"}]}},"$defs":{"node":{"anyOf":[{"type":"boolean"},{"type":"object","required":["ref"]}]}},"allOf":[{"type":"object","required":["title"]}]}`, false},
			{`{"type":"object","allOf":[{"required":["title"]}]}`, true},
			{`{"type":"object","properties":{"destination":{"required":["path"],"properties":{"path":{"enum":["/data/chosen"]}}}}}`, false},
			{`{"type":"object","properties":{"destination":{"const":{"path":"/data/chosen"}}}}`, false},
			{`{"type":"object","properties":{"destination":{"const":{"path":"not-absolute"}}}}`, false},
			{`{"type":"object","anyOf":[{"properties":{"destination":{"type":"string"}}},{"properties":{"destination":{"type":"boolean"}}}]}`, false},
		} {
			function.InputSchema = jsontext.Value(sample.schema)
			bundle.Manifest.Tools["add"] = function
			_, err := fixture.catalog.Call(fixture.ctx, "plugin.install", "", raw(t, map[string]any{"op": "validate", "bundle": bundle}))
			if (err == nil) != sample.valid {
				t.Fatalf("declaration %s: valid=%v, error=%v", sample.schema, sample.valid, err)
			}
		}
	})
}

func TestReviewer828InvalidDevMemberLocation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		read := bundle.Manifest.Tools["add"]
		read.ReadOnly = true
		bundle.Manifest.Tools["add"] = read
		directory := t.TempDir()
		sourceFixtureDirectory(t, directory, bundle)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.Resolve(fixture.ctx, "local-todo.add"); err != nil {
			t.Fatal(err)
		}
		readOnly := morningtool.WithCallGuard(fixture.ctx, func(_ context.Context, _ string, isReadOnly bool) error {
			if !isReadOnly {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		if _, err := fixture.catalog.Resolve(readOnly, "local-todo.add"); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"capabilities", "unrecognised"} {
			data := strings.Replace(string(raw(t, bundle.Manifest)), "{", "{\""+key+"\":true,", 1)
			if err := os.WriteFile(filepath.Join(directory, "plugin.json"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.service.Resolve(fixture.ctx, "local-todo.add"); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("admin lost %s location: %v", key, err)
			}
			denied := morningtool.WithCallGuard(fixture.ctx, func(context.Context, string, bool) error { return errors.ErrPermissionDenied })
			if _, err := fixture.service.Resolve(denied, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) || strings.Contains(err.Error(), key) {
				t.Fatalf("restricted caller learned dev detail: %v", err)
			}
			if _, err := fixture.catalog.Resolve(readOnly, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) || strings.Contains(err.Error(), key) {
				t.Fatalf("invalid live declaration supplied nested read authority: %v", err)
			}
			reader := morningtool.WithAccess(fixture.ctx, morningtool.Access{Subject: "fixture-reader-key"})
			if _, err := fixture.service.Resolve(reader, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) || strings.Contains(err.Error(), key) {
				t.Fatalf("non-admin learned dev detail: %v", err)
			}
		}
	})
}
