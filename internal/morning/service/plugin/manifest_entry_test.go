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

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestHostMemberCompositionLocations(t *testing.T) {
	t.Parallel()
	for _, example := range []struct{ schema, at string }{
		{`{"type":"object","if":{"required":["destination"]},"then":{"required":["mode"]}}`, "inputSchema/if"},
		{`{"type":"object","if":{"required":["mode"]},"else":{"not":{"required":["destination"]}}}`, "inputSchema/else"},
		{`{"type":"object","$defs":{"restrict":{"properties":{"destination":{"type":"object"}}}},"allOf":[{"$ref":"#/$defs/restrict"}]}`, "inputSchema/allOf/0"},
		{`{"type":"object","anyOf":[{"required":["mode"]},{"not":{"properties":{"destination":false}}}]}`, "inputSchema/anyOf/1"},
		{`{"type":"object","oneOf":[{"$ref":"#/$defs/restrict"},{"required":["mode"]}],"$defs":{"restrict":{"patternProperties":{"^dest":false}}}}`, "inputSchema/oneOf/0"},
		{`{"type":"object","allOf":[{"properties":{"mode":{"properties":{"destination":{"type":"string"}}}}}],"anyOf":[{"required":["mode"]},{"required":["title"]}]}`, ""},
		{`{"type":"object","properties":{"destination":{"allOf":[{"$ref":"#/$defs/target"}]}},"$defs":{"target":{"type":"string"}}}`, "inputSchema/properties/destination"},
		{`{"type":"object","properties":{"destination":{"type":"object"}},"unevaluatedProperties":false}`, "inputSchema/properties/destination"},
	} {
		bundle := todoBundle()
		function := bundle.Manifest.Tools["add"]
		function.Parameters = map[string]string{"destination": "outputDir"}
		function.InputSchema = jsontext.Value(example.schema)
		bundle.Manifest.Tools["add"] = function
		err := Validate(bundle)
		if example.at == "" {
			if err != nil {
				t.Errorf("sibling-only schema rejected: %v", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), example.at) || !strings.Contains(err.Error(), "destination") {
			t.Errorf("%s: expected %s for destination, got %v", example.schema, example.at, err)
		}
	}
}

func TestRound2ConditionalManifest(t *testing.T) {
	t.Parallel()
	for _, example := range []struct{ name, member, schema, location string }{
		{"exportMode", "destination", `{"type":"object","required":["mode"],"properties":{"mode":{"enum":["export","view"]},"destination":{"type":"object"}},"if":{"required":["mode"],"properties":{"mode":{"const":"export"}}},"then":{"required":["destination"]},"else":{"not":{"required":["destination"]}}}`, "inputSchema/then"},
		{"partialWithDetail", "status", `{"type":"object","properties":{"detail":{"type":"string"},"status":{"enum":["partial","ok"]}},"if":{"required":["detail"]},"then":{"properties":{"status":{"const":"partial"}}},"else":{"not":{"required":["status"]}}}`, "outputSchema/then"},
		{"neverPartial", "status", `{"type":"object","required":["version"],"properties":{"version":{"const":"v1"}},"if":{"required":["version"],"properties":{"version":{"const":"v1"}}},"then":{"properties":{"status":{"enum":["ok","failed"]}}}}`, "outputSchema/then"},
	} {
		t.Run(example.name, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
				fixture := setup(t, handle)
				bundle := todoBundle()
				dir := t.TempDir()
				sourceFixtureDirectory(t, dir, bundle)
				if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, dir); err != nil {
					t.Fatal(err)
				}
				function := bundle.Manifest.Tools["add"]
				if example.member == "destination" {
					function.Parameters = map[string]string{"destination": "outputDir"}
					function.InputSchema = jsontext.Value(example.schema)
				} else {
					function.PartialStatus = true
					function.OutputSchema = jsontext.Value(example.schema)
				}
				bundle.Manifest.Tools["add"] = function
				check := func(operation string, err error) {
					t.Helper()
					if err == nil || !strings.Contains(err.Error(), "tools/add") || !strings.Contains(err.Error(), example.location) || !strings.Contains(err.Error(), example.member) {
						t.Errorf("%s: expected %s identifying %s, got %v", operation, example.location, example.member, err)
					}
				}
				sourceFixtureDirectory(t, dir, bundle)
				_, err := fixture.service.Resolve(fixture.ctx, "local-todo.add")
				check("dev reload", err)
				inv, err := discoverPackages(fstest.MapFS{"local-todo/plugin.json": {Data: raw(t, bundle.Manifest)}, "local-todo/add.js": {Data: bundle.Files[function.Script]}})
				if err != nil || len(inv.packages) != 0 || len(inv.failures) != 1 {
					t.Fatalf("embedded load: expected single package failure, got %+v %v", inv, err)
				}
				check("embedded load", inv.failures[0].err)
				for _, op := range []string{"validate", "install"} {
					_, err = fixture.catalog.Call(fixture.ctx, "plugin.install", "", raw(t, map[string]any{"op": op, "bundle": bundle}))
					check(op, err)
				}
				if example.name == "exportMode" {
					function.InputSchema = jsontext.Value(`{"type":"object","properties":{"mode":{"type":"string"},"title":{"type":"string"}},"if":{"required":["mode"]},"then":{"required":["title"]}}`)
					bundle.Manifest.Tools["add"] = function
					bundle.Files[function.Script] = []byte(`export default input => ({directory:input.destination.ref.admissionPath})`)
					if err := fixture.service.Uninstall(fixture.ctx, bundle.Manifest.Name); err != nil {
						t.Fatal(err)
					}
					install(t, fixture, bundle)
					ctx := morningtool.WithAccess(fixture.ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "export-fixture"})
					out, err := fixture.catalog.Call(ctx, "local-todo.add", "", jsontext.Value(`{"mode":"export","title":"Export"}`))
					if err != nil || out != `{"directory":"/Plugins/local-todo"}` {
						t.Fatalf("host injection lost: %s, %v", out, err)
					}
					if _, err := fixture.catalog.Call(ctx, "local-todo.add", "", jsontext.Value(`{"mode":"export"}`)); err == nil {
						t.Error("real call ignored unrelated root requirement for title")
					}
				}
			})
		})
	}
}

func TestRound2ActionOnlyDevLocation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		function := bundle.Manifest.Tools["add"]
		function.AgentVisible = new(false)
		bundle.Manifest.Tools["add"] = function
		dir := t.TempDir()
		sourceFixtureDirectory(t, dir, bundle)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		args := jsontext.Value(`{"text":"approved"}`)
		if _, err := fixture.service.BindAction(fixture.ctx, "local-todo.add", args); err != nil {
			t.Fatalf("valid action: %v", err)
		}
		restricted := morningtool.WithCallGuard(fixture.ctx, func(_ context.Context, name string, _ bool) error {
			if name == "local-todo.add" {
				return errors.ErrPermissionDenied
			}
			return nil
		})
		reader := morningtool.WithAccess(fixture.ctx, morningtool.Access{Subject: "fixture-reader-key"})
		for _, key := range []string{"unrecognised", "capabilities"} {
			body := strings.Replace(string(raw(t, bundle.Manifest)), "{", `{"`+key+`":true,`, 1)
			if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := fixture.service.BindAction(fixture.ctx, "local-todo.add", args)
			if err == nil || !strings.Contains(err.Error(), "/"+key) {
				t.Errorf("authorized Automation action lost %s: %v", key, err)
			}
			for _, denied := range []context.Context{restricted, reader} {
				if _, err := fixture.service.BindAction(denied, "local-todo.add", args); !errors.Is(err, errors.ErrPermissionDenied) {
					t.Errorf("restricted action revealed %s: %v", key, err)
				}
			}
			if _, err := fixture.service.Resolve(fixture.ctx, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Errorf("action-only package disclosed %s through catalog: %v", key, err)
			}
		}
		other := function
		other.AgentVisible = new(true)
		bundle.Manifest.Tools["other"] = other
		sourceFixtureDirectory(t, dir, bundle)
		if _, err := fixture.service.Resolve(fixture.ctx, "local-todo.other"); err != nil {
			t.Fatal(err)
		}
		body := strings.Replace(string(raw(t, bundle.Manifest)), "{", `{"unrecognised":true,`, 1)
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.BindAction(restricted, "local-todo.add", args); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Errorf("catalog sibling conferred action authority: %v", err)
		}
		if _, err := fixture.service.Resolve(fixture.ctx, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Errorf("catalog sibling exposed the wrong surface: %v", err)
		}
		if _, err := fixture.service.Resolve(restricted, "local-todo.other"); err == nil || !strings.Contains(err.Error(), "/unrecognised") {
			t.Errorf("admitted catalog entry lost its diagnostic: %v", err)
		}
	})
}

func TestRound2ActionOnlyMissingPool(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		function := bundle.Manifest.Tools["add"]
		function.AgentVisible = new(false)
		function.ReadOnly = true
		bundle.Manifest.Tools["add"] = function
		dir := t.TempDir()
		sourceFixtureDirectory(t, dir, bundle)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		args := jsontext.Value(`{"text":"read"}`)
		if _, err := fixture.service.BindAction(fixture.ctx, "local-todo.add", args); err != nil {
			t.Fatalf("valid action: %v", err)
		}
		admin := fixtureAdmin(t)
		pool, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: "/Plugins/local-todo"})
		if err != nil {
			t.Fatal(err)
		}
		removed, err := fixture.workspace.ApplyPatch(admin, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Delete Directory: /Plugins/local-todo\n*** If Match: "+pool.ETag+"\n*** End Patch")
		if err != nil || removed.Status != "committed" {
			t.Fatal(removed, err)
		}
		bundle.Manifest.Version = "2.0.0"
		bundle.Manifest.Templates = []string{"new.data"}
		bundle.Files["new.data"] = []byte(`{"name":"New","fields":[{"name":"note","kind":"text"}]}`)
		sourceFixtureDirectory(t, dir, bundle)
		_, admissionErr := fixture.service.BindAction(fixture.ctx, "local-todo.add", args)
		for _, denied := range []context.Context{morningtool.WithAccess(fixture.ctx, morningtool.Access{Subject: "fixture-reader-key"}), morningtool.WithCallGuard(fixture.ctx, func(context.Context, string, bool) error { return errors.ErrPermissionDenied })} {
			if _, err := fixture.service.BindAction(denied, "local-todo.add", args); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Errorf("denied caller learned the pool state: %v", err)
			}
		}
		var pools, tables, runs int
		if err := dbtest.ReadConnection(t, handle).QueryRowContext(fixture.ctx, `SELECT (SELECT COUNT(*) FROM workspace_nodes WHERE name='local-todo'),(SELECT COUNT(*) FROM workspace_nodes WHERE name='new.data'),(SELECT COUNT(*) FROM run_assignments)`).Scan(&pools, &tables, &runs); err != nil {
			t.Fatal(err)
		}
		t.Logf("binding: %v; committed pools/templates/assignments=%d/%d/%d", admissionErr, pools, tables, runs)
		if !errors.Is(admissionErr, ErrTargetMissing) || pools != 0 || tables != 0 || runs != 0 {
			t.Fatalf("expected target_missing and zero changes; got %v, %d/%d/%d", admissionErr, pools, tables, runs)
		}
	})
}
