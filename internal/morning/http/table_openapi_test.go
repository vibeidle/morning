package http

import (
	"encoding/json/jsontext"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/docs"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
)

func TestTableOpenAPIFieldInputs(t *testing.T) {
	t.Parallel()
	raw, err := docs.OpenAPI("fixture", "test")
	if err != nil {
		t.Fatal(err)
	}
	components := portDecode[map[string]jsontext.Value](t, raw)["components"]
	check := func(t *testing.T, name string, input tableWire, valid bool) {
		t.Helper()
		schema, err := agenttool.CompileSchema(portJSON(t, tableWire{"$ref": "#/components/schemas/http." + name, "components": components}))
		if err != nil {
			t.Fatal(err)
		}
		if err := agenttool.ValidateJSON(schema, portJSON(t, input)); (err == nil) != valid {
			t.Errorf("%s: want valid=%t for %s; validation: %v", name, valid, portJSON(t, input), err)
		}
	}
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		create := tableWire{"path": "/data/bad.data", "fields": []tableWire{{"name": "Amount", "kind": "number", "config": tableWire{"roundDigits": 2}}}}
		rejected := portDecode[model.WorkspaceWriteResult](t, fixture.resource(t, "POST", "/tables", create))
		if rejected.Error == nil || rejected.Error.Code != "invalid_config" {
			t.Fatal(rejected)
		}
		check(t, "TableCreateReq", create, false)
		path, table := fixture.create(t, tableWire{"path": "/data/options.data", "fields": []tableWire{{"name": "Stage", "kind": "select"}}})
		patch := func(op tableWire) tableWire {
			return tableWire{"ifDefinitionETag": table.DefinitionETag, "optionOps": []tableWire{op}}
		}
		add := patch(tableWire{"op": "add", "name": "New", "before": nil})
		fixture.http(t, "PATCH", "/workspace"+path+"/fields/Stage", add, "", "synthetic", 400)
		check(t, "TablePatchFieldReq", add, false)
		add = patch(tableWire{"op": "add", "name": "New"})
		check(t, "TablePatchFieldReq", add, true)
		added := committed(t, fixture.resource(t, "PATCH", path+"/fields/Stage", add)).Items[0]
		table.DefinitionETag = added.DefinitionETag
		move := patch(tableWire{"op": "move", "id": added.OptionIDs[0], "before": nil})
		check(t, "TablePatchFieldReq", move, true)
		committed(t, fixture.resource(t, "PATCH", path+"/fields/Stage", move))
		insert := tableWire{"rows": []tableWire{{"Stage": "New"}}}
		check(t, "TableInsertReq", insert, true)
		committed(t, fixture.resource(t, "POST", path+"/rows", insert))
	})
}

func TestTableOpenAPIResponses(t *testing.T) {
	t.Parallel()
	raw, err := docs.OpenAPI("fixture", "test")
	if err != nil {
		t.Fatal(err)
	}
	type response struct {
		Content map[string]struct {
			Schema map[string]jsontext.Value `json:"schema"`
		} `json:"content"`
	}
	var doc = portDecode[struct {
		Components jsontext.Value `json:"components"`
		Paths      map[string]map[string]struct {
			Responses map[string]response `json:"responses"`
		} `json:"paths"`
	}](t, raw)
	validate := func(t *testing.T, route, verb string, wire jsontext.Value) {
		t.Helper()
		properties := doc.Paths["/api/v1/workspace"+route][verb].Responses["200"].Content["application/json"].Schema
		schema := make(map[string]jsontext.Value, len(properties)+1)
		maps.Copy(schema, properties)
		schema["components"] = doc.Components
		compiled, err := agenttool.CompileSchema(portJSON(t, schema))
		if err != nil {
			t.Fatal(err)
		}
		if err := agenttool.ValidateJSON(compiled, wire); err != nil {
			t.Fatalf("%s %s: %v; %.350s", verb, route, err, wire)
		}
	}
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		path, create := f.create(t, tableWire{"path": "/data/generated.data"})
		view := "/workspace" + path
		validate(t, "/tables/{id}", "get", f.envelope(t, "GET", view, nil, "", "synthetic", 200))
		for _, input := range []tableWire{{"fields": []string{}, "view": create.DefaultViewID}, {"rows": []any{base.NewWorkspaceRowID()}}, {"aggregate": []tableWire{{"op": "count", "name": "n"}}}} {
			validate(t, "/tables/{id}/rows/query", "post", f.envelope(t, "POST", view+"/rows/query", input, "", "synthetic", 200))
		}
		validate(t, "/tables/{id}/rows/window", "post", f.envelope(t, "POST", view+"/rows/window", tableWire{"view": create.DefaultViewID, "offset": 0, "limit": 10}, "", "synthetic", 200))
		validate(t, "/tables/{id}/rows", "post", f.envelope(t, "POST", view+"/rows", tableWire{"rows": []tableWire{{"Name": "A"}}}, "", "synthetic", 200))
		validate(t, "/tables/{id}/fields/{fid}/convert", "post", f.envelope(t, "POST", view+"/fields/Name/convert", tableWire{"ifDefinitionETag": create.DefinitionETag, "to": tableWire{"kind": "number"}}, "", "synthetic", 200))
	})
}

func TestTableOpenAPIFieldKindEnumParity(t *testing.T) {
	t.Parallel()
	raw, err := docs.OpenAPI("fixture", "test")
	if err != nil {
		t.Fatal(err)
	}
	doc := portDecode[struct {
		Components struct {
			Schemas map[string]jsontext.Value `json:"schemas"`
		} `json:"components"`
	}](t, raw)
	want := table.Kinds()
	for _, schemaName := range []string{"http.TableFieldInput", "http.TableConvertTo"} {
		schema := portDecode[struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		}](t, doc.Components.Schemas[schemaName])
		got := slices.Clone(schema.Properties["kind"].Enum)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s.kind enum = %v, want %v", schemaName, got, want)
		}
	}
}

func TestHTTPDTONoAnonymousStructEmbedding(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts := spec.(*ast.TypeSpec)
				if !ts.Name.IsExported() {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, field := range st.Fields.List {
					if len(field.Names) == 0 {
						t.Errorf("%s:%d: exported DTO %s has anonymous embedded field", entry.Name(), fset.Position(field.Pos()).Line, ts.Name.Name)
					}
				}
			}
		}
	}
}
