package tool

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestWorkspaceRelativePathReturnsCorrectableError(t *testing.T) {
	t.Parallel()
	catalog, accounts, _, ctx := newCatalogFixture(t)
	if err := catalog.registry.Register(WorkspaceEntries(accounts, &relativePathRejectStub{})...); err != nil {
		t.Fatal(err)
	}
	_, err := catalog.Call(ctx, "doc.write", "", jsontext.Value(`{"path":"notes.md","content":"hello"}`))
	if err == nil || !agenttool.IsCorrectable(err) {
		t.Fatalf("relative path doc.write = %v, want Correctable error", err)
	}
}

type relativePathRejectStub struct{ Workspace }

func (*relativePathRejectStub) WriteFile(_ context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error) {
	if _, err := model.WorkspacePath(in.Path); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	return model.WorkspaceWriteResult{Status: "committed"}, nil
}

func TestWorkspaceToolDeclarations(t *testing.T) {
	catalog, accounts, _, ctx := newCatalogFixture(t)
	if err := catalog.registry.Register(WorkspaceEntries(accounts, nil)...); err != nil {
		t.Fatal(err)
	}
	const filter = `{"op":"and","args":[{"op":"eq","field":"status","value":"open"},{"op":"exists","field":"title"}]}`
	const requestID = `"requestID":"01900000-0000-7000-8000-000000000001"`
	for name, inputs := range map[string][2]string{
		"doc.read":        {`{"path":"/data/log.md","startLine":1}`, `{"path":"/data/log.md","startLine":0}`},
		"doc.list":        {`{"path":"/data","limit":10}`, `{"dir":"/data"}`},
		"doc.write":       {`{` + requestID + `,"path":"/data/log.md","content":"done"}`, `{"path":"/data/log.md","text":"done"}`},
		"doc.edit":        {`{"path":"/data/log.md","edits":[{"oldText":"open","newText":"done"}]}`, `{"path":"/data/log.md","edits":[]}`},
		"doc.manage":      {`{"op":"move","path":"/a.md","destination":"/b.md"}`, `{"op":"copy","path":"/a.md"}`},
		"doc.search":      {`{"q":"task","table":{"path":"/data/tasks.data"},"filter":` + filter + `}`, `{"table":{"path":"/data/tasks.data"}}`},
		"table.schema":    {`{"table":"/data/tasks.data"}`, `{}`},
		"table.query":     {`{"table":"/data/tasks.data","filter":` + filter + `,"limit":20}`, `{"filter":` + filter + `}`},
		"table.aggregate": {`{"table":"/data/tasks.data","aggregate":[{"op":"count"}],"groupBy":["status"]}`, `{"table":"/data/tasks.data","aggregate":[]}`},
		"table.upsert":    {`{` + requestID + `,"table":"/data/tasks.data","rows":[{"title":"a"}]}`, `{"rows":[{"title":"a"}]}`},
		"table.delete":    {`{` + requestID + `,"table":"/data/tasks.data","filter":` + filter + `,"maxRows":1}`, `{"table":"/data/tasks.data","maxRows":0}`},
		"table.batch":     {`{` + requestID + `,"items":[{"kind":"patch","patch":"*** Begin Patch\n*** End Patch\n"},{"kind":"delete","table":"/data/tasks.data","filter":` + filter + `,"maxRows":1}]}`, `{"items":[{"kind":"table_delete"}]}`},
		"table.create":    {`{"table":"/data/tasks","fields":[{"name":"title","kind":"text"}],"initialView":{"hidden":["message"]}}`, `{"op":"rename","table":"/data/tasks"}`},
		"table.column":    {`{"op":"alter","table":"/data/tasks.data","field":"title","set":{"name":"Name"}}`, `{"op":"rename","table":"/data/tasks.data","field":"title"}`},
		"table.view":      {`{"op":"create","table":"/data/tasks.data","view":"open","config":{"filter":` + filter + `}}`, `{"op":"create","view":"open"}`},
	} {
		t.Run(name, func(t *testing.T) {
			found, err := catalog.Search(ctx, model.ToolQuery{Names: []string{name}})
			if err != nil || len(found.Items) != 1 || found.Items[0].Name != name {
				t.Fatalf("exact lookup %s: %+v, %v", name, found, err)
			}
			item := found.Items[0]
			compact := append(jsontext.Value(nil), item.InputSchema...)
			if err := compact.Compact(); err != nil {
				t.Fatalf("%s declaration: invalid schema JSON: %v", name, err)
			}
			if item.InputKind != "json" || strings.Contains(string(compact), "$defs") {
				t.Fatalf("%s declaration: kind %s, %d bytes: %s", name, item.InputKind, len(compact), compact)
			}
			schema, err := agenttool.CompileSchema(item.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if err := agenttool.ValidateJSON(schema, jsontext.Value(inputs[0])); err != nil {
				t.Fatalf("valid input rejected: %v", err)
			}
			if err := agenttool.ValidateJSON(schema, jsontext.Value(inputs[1])); err == nil {
				t.Fatalf("accepted malformed input: %s", inputs[1])
			}
		})
	}
}

type refsAvatarWorkspaceStub struct {
	Workspace
	refs *model.WorkspaceRefs
}

func (s refsAvatarWorkspaceStub) Read(context.Context, model.WorkspaceTarget) (model.WorkspaceNodeView, error) {
	return model.WorkspaceNodeView{
		Node: model.WorkspaceNode{ID: "node_doc_1", Kind: "document", Content: "Hi"},
		Path: "/notes/doc.md",
		ETag: "etag1",
		Refs: s.refs,
	}, nil
}

func (s refsAvatarWorkspaceStub) Rows(context.Context, jsontext.Value, jsontext.Value) (model.RowsPage, error) {
	return model.RowsPage{
		Kind:    "rows",
		TableID: "node_tbl_1",
		Refs:    s.refs,
	}, nil
}

func (s refsAvatarWorkspaceStub) Exact(context.Context, jsontext.Value, jsontext.Value) (model.ExactResult, error) {
	return model.ExactResult{
		Kind:    "exact",
		TableID: "node_tbl_1",
		Refs:    s.refs,
	}, nil
}

func TestWorkspaceToolsStripRefAvatars(t *testing.T) {
	t.Parallel()
	aliceURI := "morning://channels/ch_1/contacts/alice"
	refs := &model.WorkspaceRefs{
		Identities: map[string]model.IdentityRefSummary{
			aliceURI: {
				Kind:        "contact",
				Name:        "Alice",
				ChannelID:   base.ChannelID("ch_1"),
				ChannelName: "Discord",
				SourceID:    "alice",
				AvatarURL:   "https://cdn.example.com/alice.png",
			},
		},
	}
	stub := refsAvatarWorkspaceStub{refs: refs}
	catalog, accounts, _, ctx := newCatalogFixture(t)
	if err := catalog.registry.Register(WorkspaceEntries(accounts, stub)...); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		tool string
		args string
	}{
		{"doc.read", `{"path":"/notes/doc.md"}`},
		{"table.query", `{"table":"/data/tasks.data"}`},
		{"table.query", `{"table":"/data/tasks.data","rows":["row_1"]}`},
	} {
		out, err := catalog.Call(ctx, tc.tool, "", jsontext.Value(tc.args))
		if err != nil {
			t.Fatalf("%s(%s): %v", tc.tool, tc.args, err)
		}
		if strings.Contains(out, "avatarURL") || strings.Contains(out, "cdn.example.com") {
			t.Fatalf("%s(%s) must omit avatarURL for Agent token hygiene, got: %s", tc.tool, tc.args, out)
		}
		if !strings.Contains(out, `"Alice"`) {
			t.Fatalf("%s(%s) lost identity metadata: %s", tc.tool, tc.args, out)
		}
	}
	if refs.Identities[aliceURI].AvatarURL != "https://cdn.example.com/alice.png" {
		t.Fatalf("StripRefAvatars mutated source refs: %+v", refs.Identities[aliceURI])
	}

	if _, err := catalog.Call(ctx, "table.query", "", jsontext.Value(`{"table":"/data/tasks.data","limit":500,"compact":true}`)); err != nil {
		t.Fatalf("table.query with compact:true failed schema validation: %v", err)
	}
}

type dashboardWorkspaceStub struct {
	Workspace
	lastPatch  string
	lastSearch model.ContentSearch
}

func (s *dashboardWorkspaceStub) Search(_ context.Context, q model.ContentSearch) (model.ContentSearchResult, error) {
	s.lastSearch = q
	return model.ContentSearchResult{Items: []model.ContentSearchItem{}}, nil
}

func (s *dashboardWorkspaceStub) Read(context.Context, model.WorkspaceTarget) (model.WorkspaceNodeView, error) {
	return model.WorkspaceNodeView{
		Node: model.WorkspaceNode{ID: "node_dash_1", Kind: "dashboard", Content: `{"version":1,"widgets":[]}`},
		Path: "/reports/Exec",
		ETag: "node_dash_1-1",
	}, nil
}

func (s *dashboardWorkspaceStub) ApplyPatch(_ context.Context, raw string) (model.WorkspaceWriteResult, error) {
	s.lastPatch = raw
	return model.WorkspaceWriteResult{Status: "committed", Persisted: true}, nil
}

func TestWorkspaceDashboardToolReadAndDelete(t *testing.T) {
	t.Parallel()
	stub := &dashboardWorkspaceStub{}
	catalog, accounts, _, ctx := newCatalogFixture(t)
	if err := catalog.registry.Register(WorkspaceEntries(accounts, stub)...); err != nil {
		t.Fatal(err)
	}
	readOut, err := catalog.Call(ctx, "doc.read", "", jsontext.Value(`{"path":"/reports/Exec"}`))
	if err != nil {
		t.Fatalf("doc.read dashboard failed: %v", err)
	}
	if !strings.Contains(readOut, `"kind":"dashboard"`) || !strings.Contains(readOut, `\"version\":1`) {
		t.Fatalf("doc.read must return dashboard content, got: %s", readOut)
	}
	if _, err := catalog.Call(ctx, "doc.manage", "", jsontext.Value(`{"op":"delete","path":"/reports/Exec","ifMatch":"node_dash_1-1"}`)); err != nil {
		t.Fatalf("doc.manage delete dashboard failed: %v", err)
	}
	if !strings.Contains(stub.lastPatch, "*** Delete File: /reports/Exec") {
		t.Fatalf("expected Delete File patch for dashboard, got: %s", stub.lastPatch)
	}
	if _, err := catalog.Call(ctx, "doc.search", "", jsontext.Value(`{"q":"Exec","kinds":["dashboard"]}`)); err != nil {
		t.Fatalf("doc.search with kinds=['dashboard'] failed: %v", err)
	}
	if len(stub.lastSearch.Kinds) != 1 || stub.lastSearch.Kinds[0] != "dashboard" {
		t.Fatalf("expected doc.search to forward kinds=['dashboard'], got %+v", stub.lastSearch.Kinds)
	}
	if _, err := catalog.Call(ctx, "doc.search", "", jsontext.Value(`{"q":"Exec","kinds":["setting"]}`)); err == nil {
		t.Fatal("expected doc.search to reject removed kinds=['setting']")
	}
}

type docListStub struct {
	Workspace
	lastQuery model.WorkspaceNodeQuery
}

func (s *docListStub) FindNodesQuery(_ context.Context, q model.WorkspaceNodeQuery) ([]model.WorkspaceNodeMatch, error) {
	s.lastQuery = q
	size := int64(42)
	return []model.WorkspaceNodeMatch{{
		NodeID:    base.WorkspaceNodeID("node_doc_99"),
		ParentID:  base.WorkspaceNodeID("node_root"),
		Path:      "/notes/Spec",
		Kind:      "document",
		Name:      "Spec",
		SizeBytes: &size,
	}}, nil
}

func (s *docListStub) List(_ context.Context, _ model.WorkspaceTarget, _ string, _ int) ([]model.WorkspaceNodeView, error) {
	size := int64(15)
	cnt := int64(3)
	return []model.WorkspaceNodeView{
		{Node: model.WorkspaceNode{ID: "node_d1", Kind: "document"}, Path: "/notes/A", SizeBytes: &size},
		{Node: model.WorkspaceNode{ID: "node_f1", Kind: "directory"}, Path: "/notes/Sub", ETag: "node_f1-1", ItemCount: &cnt},
	}, nil
}

func TestWorkspaceDocListMetadataAndKindQuery(t *testing.T) {
	t.Parallel()
	stub := &docListStub{}
	catalog, accounts, _, ctx := newCatalogFixture(t)
	if err := catalog.registry.Register(WorkspaceEntries(accounts, stub)...); err != nil {
		t.Fatal(err)
	}
	found, err := catalog.Search(ctx, model.ToolQuery{Names: []string{"doc.list"}})
	if err != nil || len(found.Items) != 1 || !strings.Contains(found.Items[0].Description, "doc.read") {
		t.Fatalf("doc.list description must mention doc.read for etag: %+v %v", found, err)
	}
	out, err := catalog.Call(ctx, "doc.list", "", jsontext.Value(`{"query":"Spec","kind":"document"}`))
	if err != nil {
		t.Fatalf("doc.list query+kind: %v", err)
	}
	if stub.lastQuery.Kind != "document" || stub.lastQuery.NameContains != "Spec" {
		t.Fatalf("forwarded query = %+v", stub.lastQuery)
	}
	if !strings.Contains(out, `"id":"node_doc_99"`) || !strings.Contains(out, `"sizeBytes":42`) {
		t.Fatalf("doc.list query output missing id/sizeBytes: %s", out)
	}
	dirOut, err := catalog.Call(ctx, "doc.list", "", jsontext.Value(`{"path":"/notes"}`))
	if err != nil {
		t.Fatalf("doc.list dir: %v", err)
	}
	if !strings.Contains(dirOut, `"sizeBytes":15`) || !strings.Contains(dirOut, `"itemCount":3`) || !strings.Contains(dirOut, `"etag":"node_f1-1"`) {
		t.Fatalf("doc.list dir output missing metadata: %s", dirOut)
	}
}
