package chat

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChatPluginDirectoryBindings(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := newTurnFixture(t, store, handle, nil)
		library, catalog, runtime := f.library, f.catalog, f.engine
		packages := plugin.New(store, catalog, runtime, library, t.TempDir())
		packages.SetAutoApprove(true)
		t.Cleanup(packages.Close)
		catalog.SetInstalledFunctions(packages)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: f.subject, Management: true})
		function := model.PluginTool{Script: "place.js", ReadOnly: true, Parameters: map[string]string{"destination": "outputDir", "archive": "outputDir", "source": "file"}, InputSchema: jsontext.Value(`{"type":"object","required":["subject","destination"],"dependentRequired":{"subject":["destination"],"source":["subject"]},"properties":{"subject":{"type":"string"}}}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}
		conflict := function
		conflict.Parameters = map[string]string{"destination": "outputDir"}
		conflict.InputSchema = jsontext.Value(`{"type":"object","additionalProperties":false,"properties":{"subject":{"type":"string"},"archive":{"type":"object"},"destination":{"type":"string"}}}`)
		pointer := function
		pointer.InputSchema = jsontext.Value(`{"type":"object","properties":{"subject":{"type":"string"},"preview":{"$ref":"#/properties/destination"}},"dependentRequired":{"subject":["destination"]}}`)
		anchor := function
		anchor.InputSchema = jsontext.Value(`{"type":"object","properties":{"subject":{"$ref":"#subject"}},"unevaluatedProperties":false,"dependentRequired":{"subject":["destination"]},"$defs":{"value":{"$anchor":"subject","type":"string"}}}`)
		draft4 := function
		draft4.InputSchema = jsontext.Value(`{"$schema":"http://json-schema.org/draft-04/schema#","type":"object","properties":{"subject":{"type":"string"},"preview":{"$ref":"#/properties/destination","title":"Preview","description":"Preview target"}},"dependencies":{"subject":["destination"]},"anyOf":[{"required":["subject"]},{"required":["note"]}]}`)
		visible := function
		visible.InputSchema = jsontext.Value(`{"type":"object","additionalProperties":false,"properties":{"subject":{"$ref":"#/$defs/x"},"note":{"type":"string"}},"$defs":{"x":{"type":"string"},"unused":{"type":"number"}},"anyOf":[{"required":["subject"]},{"required":["note"]}]}`)
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "local-place", Version: "1.0.0", Description: "Local place", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, Tools: map[string]model.PluginTool{"write": function, "conflict": conflict, "pointer": pointer, "anchor": anchor, "draft4": draft4, "visible": visible}}, Files: map[string][]byte{"place.js": []byte(`export default input => input.subject === 'write' ? morning.call('doc.write',{path:'/local-place/attempt.md',content:'change',requestID:morning.requestID()}) : input`)}}
		independent := visible
		independent.Parameters = map[string]string{"destination": "outputDir", "x": "outputDir", "source": "file"}
		bundle.Manifest.Tools["independent"] = independent
		for _, operation := range []string{"validate", "install"} {
			var err error
			if operation == "validate" {
				err = packages.ValidatePackage(ctx, bundle)
			} else {
				_, err = packages.Install(ctx, bundle, "")
			}
			if err == nil || !strings.Contains(err.Error(), "destination") {
				t.Fatalf("%s accepted incompatible destination: %v", operation, err)
			}
		}
		delete(bundle.Manifest.Tools, "conflict")
		if _, err := library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/Plugins/local-place"}); !workspaceMissing(err) {
			t.Fatalf("invalid manifest created pool: %v", err)
		}
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		a := &access{s: f.service, cfg: model.RunConfig{Subject: f.subject, Sessions: []model.SessionRef{f.ref}}}
		manager := ctx
		ctx = a.toolContext(ctx)
		const name = "local-place.write"
		state := func() [2]int {
			t.Helper()
			var count [2]int
			if err := dbtest.ReadConnection(t, handle).QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM workspace_nodes),(SELECT COUNT(*) FROM run_assignments)`).Scan(&count[0], &count[1]); err != nil {
				t.Fatal(err)
			}
			return count
		}
		before := state()
		selected, err := catalog.Resolve(ctx, name)
		display := string(selected.ModelParameters())
		if err != nil || strings.Contains(display, "destination") || strings.Contains(display, "archive") || !strings.Contains(display, `"required":["subject"]`) || !strings.Contains(display, `"source":["subject"]`) {
			t.Fatalf("Chat schema: %s %v", display, err)
		}
		for _, field := range []string{"archive", "destination"} {
			_, err := catalog.Call(ctx, name, "", rawWorkspaceInput(t, map[string]any{"subject": "test", field: nil}))
			if !tool.IsCorrectable(err) || !strings.Contains(err.Error(), field) {
				t.Fatalf("explicit %s on an open schema: %v", field, err)
			}
		}
		for _, test := range []struct{ function, args, field string }{
			{"anchor", `{"subject":42}`, "subject"},
			{"independent", `{"subject":42}`, "subject"},
			{"visible", `{"subject":"test","unknown":true}`, "unknown"},
		} {
			_, err := catalog.Call(ctx, "local-place."+test.function, "", jsontext.Value(test.args))
			if !tool.IsCorrectable(err) || !strings.Contains(err.Error(), test.field) {
				t.Fatalf("invalid %s: %v", test.args, err)
			}
		}
		if after := state(); after != before {
			t.Fatalf("invalid calls wrote nodes/Runs: %v -> %v", before, after)
		}
		prior, err := packages.Accept(ctx, name, jsontext.Value(`{"subject":"test"}`))
		if err != nil {
			t.Fatal(err)
		}
		removePool := func() {
			t.Helper()
			if err := store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
				node, err := tx.Node(model.WorkspaceTarget{Path: "/Plugins/local-place"})
				if err != nil {
					return err
				}
				return tx.DeleteNode(node)
			}); err != nil {
				t.Fatal(err)
			}
		}
		removePool()
		missingPool := func() {
			t.Helper()
			before := state()
			if _, err := catalog.Call(ctx, name, "", jsontext.Value(`{"subject":"test"}`)); !errors.Is(err, plugin.ErrTargetMissing) {
				t.Fatalf("missing original pool: %v", err)
			}
			if after := state(); after != before {
				t.Fatalf("read call created a directory or Run: %v -> %v", before, after)
			}
		}
		missingPool()
		chatWorkspacePatch(t, library, "*** Add Directory: /Plugins/local-place")
		missingPool()
		if _, err := packages.Install(manager, bundle, ""); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("reinstall selected a namesake: %v", err)
		}
		removePool()
		if _, err := packages.Install(manager, bundle, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := packages.Run(ctx, prior, nil); !errors.Is(err, plugin.ErrTargetMissing) {
			t.Fatalf("old acceptance retargeted by repair: %v", err)
		}
		output, err := catalog.Call(ctx, name, "", jsontext.Value(`{"subject":"test"}`))
		var bound struct {
			Destination model.WorkspaceTarget `json:"destination"`
			Archive     model.WorkspaceTarget `json:"archive"`
			Subject     string                `json:"subject"`
		}
		if err != nil || json.Unmarshal([]byte(output), &bound) != nil || bound.Destination.Ref == nil || bound.Destination.Ref.NodeID == prior.Pool.NodeID || bound.Destination.Ref.AdmissionPath != "/Plugins/local-place" || bound.Archive.Ref == nil || bound.Archive.Ref.NodeID != bound.Destination.Ref.NodeID || bound.Subject != "test" {
			t.Fatalf("plugin received %s, error %v", output, err)
		}
		rows, err := packages.List(ctx)
		if err != nil {
			t.Errorf("Chat package list: %v", err)
		}
		listed := []string{}
		for _, row := range rows {
			for _, function := range row.Tools {
				listed = append(listed, function.Name)
			}
		}
		for _, name := range []string{"local-place.draft4", "local-place.write", "local-place.independent"} {
			if !slices.Contains(listed, name) {
				t.Errorf("Chat package list omitted %s: %v", name, listed)
			}
		}
		t.Run("local-place.independent", func(t *testing.T) {
			const name = "local-place.independent"
			args := jsontext.Value(`{"subject":"test"}`)
			out, err := catalog.Call(ctx, name, "", args)
			var received struct {
				X       model.WorkspaceTarget `json:"x"`
				Subject string                `json:"subject"`
			}
			if err != nil || json.Unmarshal([]byte(out), &received) != nil || received.Subject != "test" || received.X.Ref == nil || received.X.Ref.NodeID != bound.Destination.Ref.NodeID {
				t.Fatalf("expected subject and baseline pool: %s, %v", out, err)
			}
			declaration, err := catalog.Resolve(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			display := declaration.ModelParameters()
			schema, err := tool.CompileSchema(display)
			if err != nil || tool.ValidateJSON(schema, args) != nil {
				t.Fatalf("invalid declaration for legal call: %s, %v", display, err)
			}
			subject := schema.Properties["subject"]
			if schema.Properties["x"] != nil || subject == nil || subject.Ref == nil || !strings.HasSuffix(subject.Ref.Location, "#/$defs/x") {
				t.Errorf("expected hidden property x and visible subject reference to $defs.x: %s", display)
			}
			if tool.ValidateJSON(schema, jsontext.Value(`{"subject":42}`)) == nil {
				t.Errorf("numeric subject accepted: %s", display)
			}
		})
		for _, name := range []string{"local-place.write", "local-place.pointer", "local-place.anchor", "local-place.draft4", "local-place.visible"} {
			t.Run(name, func(t *testing.T) {
				const valid = `{"subject":"test"}`
				out, err := catalog.Call(ctx, name, "", jsontext.Value(valid))
				if err != nil || out != output {
					t.Fatalf("expected the same admitted pools: %s, %v", out, err)
				}
				declaration, err := catalog.Resolve(ctx, name)
				if err != nil {
					t.Fatal(err)
				}
				schema, err := tool.CompileSchema(declaration.ModelParameters())
				if err != nil || tool.ValidateJSON(schema, jsontext.Value(valid)) != nil {
					t.Fatalf("invalid declaration for legal call: %s, %v", declaration.ModelParameters(), err)
				}
				bad := jsontext.Value(`{"subject":42}`)
				if name != "local-place.anchor" && tool.ValidateJSON(schema, bad) == nil {
					t.Fatal("declaration lost the visible subject constraint")
				}
				if _, err := catalog.Call(ctx, name, "", bad); !tool.IsCorrectable(err) {
					t.Fatalf("invalid subject: %v", err)
				}
				display := string(declaration.ModelParameters())
				if name == "local-place.anchor" && (schema.Properties["subject"] == nil || tool.ValidateJSON(schema, bad) != nil || strings.Contains(display, "#subject") || strings.Contains(display, "unevaluatedProperties")) {
					t.Fatalf("visible anchor was not projected without its hidden dependency: %s", display)
				}
				if name == "local-place.pointer" || name == "local-place.draft4" {
					if strings.Contains(display, "destination") || !strings.Contains(display, `"preview"`) || tool.ValidateJSON(schema, jsontext.Value(`{"subject":"test","preview":42}`)) != nil || tool.ValidateJSON(schema, jsontext.Value(`{"subject":"test","source":42}`)) == nil {
						t.Fatalf("expected an independent preview and host-typed source: %s", display)
					}
				}
				if name == "local-place.draft4" && (!strings.Contains(display, "draft-04") || !strings.Contains(display, `"title":"Preview"`) || !strings.Contains(display, `"description":"Preview target"`) || strings.Contains(display, "maxProperties")) {
					t.Fatalf("Draft 4 declaration: %s", display)
				}
				if name == "local-place.visible" && (strings.Contains(display, "unused") || !strings.Contains(display, `"$ref":"#/$defs/x"`) || tool.ValidateJSON(schema, jsontext.Value(`{}`)) == nil || tool.ValidateJSON(schema, jsontext.Value(`{"subject":"test","unknown":true}`)) == nil) {
					t.Fatalf("visible constraints or definitions: %s", display)
				}
			})
		}
		if _, err := catalog.Call(ctx, name, "", jsontext.Value(`{"subject":"write"}`)); err == nil {
			t.Fatal("read-only script received write capability")
		}
		if _, err := library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/Plugins/local-place/attempt.md"}); !workspaceMissing(err) {
			t.Fatalf("read-only script wrote document: %v", err)
		}
	})
}
