package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"uuid"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func rejectWorkspaceMember(t *testing.T, fixture fixture, member string) {
	t.Helper()
	rejectWorkspaceInput(t, fixture, `{"type":"object","required":["destination"],"properties":{"destination":`+member+`}}`, "inputSchema/properties/destination")
}

func rejectWorkspaceInput(t *testing.T, fixture fixture, schema, location string) {
	t.Helper()
	bundle := todoBundle()
	directory := t.TempDir()
	sourceFixtureDirectory(t, directory, bundle)
	if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, directory); err != nil {
		t.Fatal(err)
	}
	function := bundle.Manifest.Tools["add"]
	function.Parameters = map[string]string{"destination": "outputDir"}
	function.InputSchema = jsontext.Value(schema)
	bundle.Manifest.Tools["add"] = function
	check := func(entry string, err error) {
		t.Helper()
		if !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(err.Error(), "tools/add") || !strings.Contains(err.Error(), location+":") {
			t.Errorf("%s: expected invalid argument at tools/add %s, got %v", entry, location, err)
		}
	}
	sourceFixtureDirectory(t, directory, bundle)
	_, err := fixture.service.Resolve(fixture.ctx, "local-todo.add")
	check("dev reload", err)
	inv, err := discoverPackages(fstest.MapFS{"local-todo/plugin.json": {Data: raw(t, bundle.Manifest)}, "local-todo/add.js": {Data: bundle.Files[function.Script]}})
	if err != nil || len(inv.packages) != 0 || len(inv.failures) != 1 {
		t.Fatalf("embedded load: expected single package failure, got %+v %v", inv, err)
	}
	check("embedded load", inv.failures[0].err)
	for _, entry := range []string{"validate", "install"} {
		_, err := fixture.catalog.Call(fixture.ctx, "plugin.install", "", raw(t, map[string]any{"op": entry, "bundle": bundle}))
		check(entry, err)
	}
}

func TestWorkspaceParameterRoot(t *testing.T) {
	t.Parallel()
	const local = `{"$ref":"#/$defs/args","$defs":{"args":{"type":"object","required":["destination"],"additionalProperties":false,"properties":{%s"preview":{"$ref":"#/$defs/args/properties/destination"}}}}}`
	const dynamic = `{"$schema":"https://json-schema.org/draft/2020-12/schema","$dynamicRef":"#args","$defs":{"args":{"$dynamicAnchor":"args","type":"object","required":["destination"],"additionalProperties":false,"properties":{%s}}}}`
	const draft7 = `{"$schema":"http://json-schema.org/draft-07/schema#","$ref":"#/definitions/args","definitions":{"args":%s}}`
	exact := `"destination":` + workspaceTargetSchema
	for _, example := range []struct{ name, schema, location string }{
		{"referenceExact", fmt.Sprintf(local, exact+","), "inputSchema/$ref"},
		{"referenceOmitted", fmt.Sprintf(local, ""), "inputSchema/$ref"},
		{"referenceBadMember", `{"$ref":"#/$defs/args","$defs":{"args":{"type":"object","properties":{"destination":{"$ref":"#/$defs/noSuchTarget"}}}}}`, "inputSchema/$ref"},
		{"draft7Object", fmt.Sprintf(draft7, "{}"), "inputSchema/$ref"},
		{"draft7True", fmt.Sprintf(draft7, "true"), "inputSchema/$ref"},
		{"dynamicExact", fmt.Sprintf(dynamic, exact), "inputSchema/$dynamicRef"},
		{"dynamicOmitted", fmt.Sprintf(dynamic, ""), "inputSchema/$dynamicRef"},
		{"dynamicCustom", fmt.Sprintf(dynamic, `"destination":{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"const":"/local-todo"}}}`), "inputSchema/$dynamicRef"},
		{"recursive", `{"$schema":"https://json-schema.org/draft/2019-09/schema","$recursiveRef":"#"}`, "inputSchema/$recursiveRef"},
		{"true", `true`, "inputSchema"},
		{"false", `false`, "inputSchema"},
	} {
		t.Run(example.name, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
				rejectWorkspaceInput(t, setup(t, handle), example.schema, example.location)
			})
		})
	}
}

func TestR3MemberPinForExistingDirectory(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		function := bundle.Manifest.Tools["add"]
		function.ReadOnly = true
		function.Parameters = map[string]string{"destination": "outputDir"}
		function.InputSchema = jsontext.Value(`{"type":"object","required":["destination"]}`)
		bundle.Manifest.Tools["add"] = function
		bundle.Files[function.Script] = []byte(`export default input => input`)
		install(t, fixture, bundle)
		admin := fixtureAdmin(t)
		pool, err := fixture.workspace.Read(admin, model.WorkspaceTarget{Path: "/Plugins/local-todo"})
		if err != nil {
			t.Fatal(err)
		}
		const moved = "/data/approved-exports"
		if result, err := fixture.workspace.Move(admin, model.WorkspaceMove{Path: pool.Path, Destination: moved, IfMatch: pool.ETag, RequestID: uuid.NewV7().String()}); err != nil || result.Status != "committed" {
			t.Fatal(result, err)
		}
		chat := morningtool.WithAccess(fixture.ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "approved-exports"})
		out, err := fixture.catalog.Call(chat, "local-todo.add", "", jsontext.Value(`{}`))
		var observed struct {
			Destination model.WorkspaceTarget `json:"destination"`
		}
		if err != nil || json.Unmarshal([]byte(out), &observed) != nil || observed.Destination.Ref == nil || observed.Destination.Ref.NodeID != pool.Node.ID || observed.Destination.Ref.AdmissionPath != moved {
			t.Fatalf("Chat did not select the moved pool: %s, %v", out, err)
		}
		whole := fmt.Sprintf(`{"const":%s}`, raw(t, observed.Destination))
		fields := fmt.Sprintf(`{"allOf":[{"$ref":"#/$defs/pin"}],"$defs":{"pin":{"type":"object","required":["ref"],"additionalProperties":false,"properties":{"ref":{"type":"object","required":["nodeID","admissionPath"],"additionalProperties":false,"properties":{"nodeID":{"const":%q},"admissionPath":{"const":%q}}}}}},"$id":"urn:example:pin"}`, pool.Node.ID, moved)
		if err := fixture.service.Uninstall(fixture.ctx, "local-todo"); err != nil {
			t.Fatal(err)
		}
		for _, member := range []string{whole, fields} {
			schema, err := agenttool.CompileSchema(jsontext.Value(member))
			if err != nil || agenttool.ValidateJSON(schema, raw(t, observed.Destination)) != nil {
				t.Fatalf("fixture does not describe the actual target: %s, %v", member, err)
			}
			rejectWorkspaceMember(t, fixture, member)
		}
	})
}

func TestR3MemberOnlyRelativeTarget(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		for _, rule := range []string{`{"const":"reports"}`, `{"type":"string","pattern":"^reports$"}`} {
			rejectWorkspaceMember(t, fixture, `{"type":"object","required":["path"],"additionalProperties":false,"properties":{"path":`+rule+`}}`)
		}
	})
}

func TestHostWorkspaceParameterSchema(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := tableBundle()
		function := bundle.Manifest.Tools["add"]
		function.Parameters = map[string]string{"document": "file", "records": "table", "destination": "outputDir", "path": "outputDir"}
		function.InputSchema = jsontext.Value(`{"type":"object","required":["records","document","destination"],"additionalProperties":false,"properties":{"preview":{"$ref":"#/properties/destination"}}}`)
		bundle.Manifest.Tools["add"] = function
		bundle.Files[function.Script] = []byte(`export default input => input`)
		install(t, fixture, bundle)
		const id = "local-todo.add"
		ctx := fixture.ctx
		resolved, err := fixture.service.Resolve(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var displayed struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(resolved.ModelParameters(), &displayed); err != nil {
			t.Fatal(err)
		}
		for name := range function.Parameters {
			schema, err := agenttool.CompileSchema(raw(t, displayed.Properties[name]))
			if err != nil {
				t.Fatalf("catalog missing %s: %s, %v", name, resolved.ModelParameters(), err)
			}
			for _, shape := range []struct {
				value string
				valid bool
			}{
				{`{"path":"/data"}`, true}, {`{"ref":{"nodeID":"node_0000000000e008000000000000","admissionPath":"/data"}}`, true}, {`{}`, false}, {`"/data"`, false}, {`{"path":"/data","ref":{"nodeID":"id","admissionPath":"/data"}}`, false}, {`{"ref":{"nodeID":"id"}}`, false}, {`{"ref":{"nodeID":"id","admissionPath":"/data","rowID":"row"}}`, false},
			} {
				if (agenttool.ValidateJSON(schema, jsontext.Value(shape.value)) == nil) != shape.valid {
					t.Errorf("%s: %s valid=%t", name, shape.value, shape.valid)
				}
			}
		}
		if _, err := fixture.catalog.Call(ctx, "doc.write", "", raw(t, map[string]any{"requestID": uuid.NewV7().String(), "path": "/data/material.md", "content": "source"})); err != nil {
			t.Fatal(err)
		}
		chat := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "host-schema"})
		const file = `{"path":"/data/material.md"}`
		const table = `{"path":"/Plugins/local-todo/items.data"}`
		for _, declaration := range []string{"omitted", "exact"} {
			if declaration == "exact" {
				function.InputSchema = resolved.ModelParameters()
				bundle.Manifest.Tools["add"] = function
				install(t, fixture, bundle)
			}
			selected, err := fixture.catalog.Resolve(chat, id)
			var chatSchema struct {
				Properties map[string]any `json:"properties"`
			}
			if err != nil || json.Unmarshal(selected.ModelParameters(), &chatSchema) != nil || chatSchema.Properties["destination"] != nil || chatSchema.Properties["path"] != nil || !reflect.DeepEqual(chatSchema.Properties["document"], displayed.Properties["document"]) || !reflect.DeepEqual(chatSchema.Properties["records"], displayed.Properties["records"]) {
				t.Fatalf("%s Chat model parameters: %s, %v", declaration, selected.ModelParameters(), err)
			}
			found, err := fixture.catalog.Search(chat, model.ToolQuery{Q: id})
			index := slices.IndexFunc(found.Items, func(item model.CatalogTool) bool { return item.Name == id })
			if err != nil || index < 0 || string(found.Items[index].InputSchema) != string(selected.ModelParameters()) {
				t.Fatalf("%s: catalog search and direct Chat declaration differ: %v", declaration, err)
			}
			body, err := fixture.catalog.Call(chat, id, "", jsontext.Value(`{"document":`+file+`,"records":`+table+`}`))
			var result map[string]model.WorkspaceTarget
			if err != nil || json.Unmarshal([]byte(body), &result) != nil {
				t.Fatal(body, err)
			}
			for name, path := range map[string]string{"document": "/data/material.md", "records": "/Plugins/local-todo/items.data", "destination": "/Plugins/local-todo", "path": "/Plugins/local-todo"} {
				if ref := result[name].Ref; ref == nil || ref.AdmissionPath != path || ref.NodeID == "" {
					t.Fatalf("%s: %s did not reach script bound: %s", declaration, name, body)
				}
			}
			snapshot, err := fixture.service.AcceptAction(ctx, id, jsontext.Value(body))
			if err != nil || snapshot.Bindings["records"].NodeID != result["records"].Ref.NodeID {
				t.Fatalf("%s: explicit action admission: %v, %v", declaration, snapshot.Bindings, err)
			}
		}
	})
}

func TestWorkspaceParameterDeclarations(t *testing.T) {
	t.Parallel()
	for _, example := range []struct{ kind, schema, location string }{
		{"file", `{"properties":{"input/~":{"type":"object"}}}`, "inputSchema/properties/input~1~0"},
		{"table", `{"properties":{"input/~":{"$ref":"#/$defs/missing"}}}`, "inputSchema/properties/input~1~0"},
		{"outputDir", `{"properties":{"input/~":true}}`, "inputSchema/properties/input~1~0"},
		{"file", `{"properties":false}`, "inputSchema/properties"},
		{"file", `{"patternProperties":{"^input":{"properties":{"path":{"const":"/chosen"}}}}}`, "inputSchema/patternProperties/^input"},
		{"table", `{"$ref":"#args","$defs":{"args":{"$anchor":"args","type":"object","properties":{"input/~":{"type":"object"}}}}}`, "inputSchema/$ref"},
		{"outputDir", `{"$ref":"#/$defs/closed","$defs":{"closed":{"additionalProperties":false,"required":["input/~"]}}}`, "inputSchema/$ref"},
		{"file", `{"$schema":"http://json-schema.org/draft-04/schema#","$ref":"#/definitions/closed","definitions":{"closed":{"type":"object","additionalProperties":false}}}`, "inputSchema/$ref"},
	} {
		bundle := todoBundle()
		function := bundle.Manifest.Tools["add"]
		function.Parameters = map[string]string{"input/~": example.kind}
		function.InputSchema = jsontext.Value(example.schema)
		bundle.Manifest.Tools["add"] = function
		err := Validate(bundle)
		if err == nil || !strings.Contains(err.Error(), example.location) {
			t.Errorf("%s: expected location %q, got %v", example.schema, example.location, err)
		}
	}
}

func TestWorkspaceRootRuleOnlyAppliesToParameterizedInputs(t *testing.T) {
	t.Parallel()
	bundle := todoBundle()
	function := bundle.Manifest.Tools["add"]
	function.PartialStatus = true
	function.OutputSchema = jsontext.Value(`{"$ref":"#/$defs/result","$defs":{"result":{"type":"object","properties":{"status":{"const":"partial"}}}}}`)
	for _, input := range []string{`true`, `false`, `{"$ref":"#/$defs/args","$defs":{"args":{"type":"object"}}}`} {
		function.InputSchema = jsontext.Value(input)
		bundle.Manifest.Tools["add"] = function
		if err := Validate(bundle); err != nil {
			t.Errorf("input %s without workspace parameters or referenced partial output rejected: %v", input, err)
		}
	}
}

func TestExactWorkspaceParameterSchema(t *testing.T) {
	t.Parallel()
	standard, err := os.ReadFile("workspace-target.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var target map[string]any
	if err := json.Unmarshal(standard, &target); err != nil {
		t.Fatal(err)
	}
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		dir := t.TempDir()
		sourceFixtureDirectory(t, dir, bundle)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		function := bundle.Manifest.Tools["add"]
		function.Parameters = map[string]string{"destination": "outputDir"}
		function.InputSchema = raw(t, map[string]any{"type": "object", "required": []string{"destination"}, "properties": map[string]any{"destination": target}})
		bundle.Manifest.Tools["add"] = function
		bundle.Files[function.Script] = []byte(`export default input => input`)
		sourceFixtureDirectory(t, dir, bundle)
		selected, err := fixture.service.Resolve(fixture.ctx, "local-todo.add")
		if err != nil {
			t.Fatal("dev reload:", err)
		}
		var advertised struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(selected.ModelParameters(), &advertised); err != nil || !reflect.DeepEqual(advertised.Properties["destination"], target) {
			t.Fatal("catalog changed the exact member", err, advertised)
		}
		if inv, err := discoverPackages(fstest.MapFS{"local-todo/plugin.json": {Data: raw(t, bundle.Manifest)}, "local-todo/add.js": {Data: bundle.Files[function.Script]}}); err != nil || len(inv.failures) != 0 || len(inv.packages) != 1 {
			t.Fatal("embedded load:", inv, err)
		}
		if err := fixture.service.Uninstall(fixture.ctx, bundle.Manifest.Name); err != nil {
			t.Fatal(err)
		}
		for _, entry := range []string{"validate", "install"} {
			if _, err := fixture.catalog.Call(fixture.ctx, "plugin.install", "", raw(t, map[string]any{"op": entry, "bundle": bundle})); err != nil {
				t.Fatal(entry, err)
			}
		}
		out, err := fixture.catalog.Call(fixture.ctx, "local-todo.add", "", jsontext.Value(`{"destination":{"path":"/Plugins/local-todo"}}`))
		var received struct {
			Destination model.WorkspaceTarget `json:"destination"`
		}
		if err != nil || json.Unmarshal([]byte(out), &received) != nil || received.Destination.Ref == nil || received.Destination.Ref.AdmissionPath != "/Plugins/local-todo" {
			t.Fatal("exact declaration did not execute with a bound target:", out, err)
		}
	})
}
