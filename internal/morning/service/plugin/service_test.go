package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	viewservice "github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type testAccounts struct{ revoked atomic.Bool }

func (a *testAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if a.revoked.Load() {
		return nil, errors.ErrUnauthenticated
	}
	if subject == "fixture-workspace-viewer-key" {
		return &auth.Principal{Subject: subject, Kind: auth.APIKey, APIKeyID: subject, WorkspaceRead: true}, nil
	}
	if subject == "fixture-admin-key" || subject == "fixture-reader-key" {
		return &auth.Principal{Subject: subject, Kind: auth.APIKey, APIKeyID: subject, Admin: subject == "fixture-admin-key"}, nil
	}
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

type testResources struct{ registry *agenttool.Registry }

func (r testResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	return r.registry.Resolve(string(id), string(id), "", "", nil)
}
func (r testResources) Tools(_ context.Context, p model.Page) ([]model.ToolResource, error) {
	rows := []model.ToolResource{}
	for _, d := range r.registry.Definitions() {
		if d.ID > p.After {
			rows = append(rows, model.ToolResource{Tool: model.Tool{ID: base.ToolID(d.ID), Description: d.Description}, ManagementOnly: d.ManagementOnly, ReadOnly: d.ReadOnly, InputSchema: d.InputSchema, Kind: d.Kind})
		}
	}
	slices.SortFunc(rows, func(a, b model.ToolResource) int { return strings.Compare(string(a.Tool.ID), string(b.Tool.ID)) })
	return rows[:min(len(rows), p.Limit)], nil
}

type testChannels struct{ morningtool.ChannelTools }

func (testChannels) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	return nil, nil
}

type fixture struct {
	service   *Service
	catalog   *morningtool.Catalog
	workspace *workspace.Service
	accounts  *testAccounts
	ctx       context.Context
	store     *db.Store
	runtime   *scriptservice.Service
	registry  *agenttool.Registry
}

func setup(t *testing.T, h *database.Handle, entries ...agenttool.Entry) fixture {
	return setupWorkspace(t, h, nil, entries...)
}
func setupWorkspace(t *testing.T, h *database.Handle, wrap func(*workspace.Service) morningtool.Workspace, entries ...agenttool.Entry) fixture {
	t.Helper()
	store := db.New(h)
	dbtest.SeedWorkspaceDirectories(t, store)
	accounts := &testAccounts{}
	registry, err := agenttool.NewRegistry(entries)
	if err != nil {
		t.Fatal(err)
	}
	c := morningtool.NewCatalog(accounts, testResources{registry}, registry, testChannels{})
	w := workspace.New(store, c)
	var exposed morningtool.Workspace = w
	if wrap != nil {
		exposed = wrap(w)
	}
	if err := registry.Register(morningtool.WorkspaceEntries(accounts, exposed)...); err != nil {
		t.Fatal(err)
	}
	r := scriptservice.New(c, nil, nil, nil, scriptdb.New(h))
	r.SetTables(w)
	t.Cleanup(r.Close)
	service := New(store, c, r, w, t.TempDir())
	service.SetAutoApprove(true)
	service.SetBuiltinFS(fstest.MapFS{})
	views := viewservice.New(store, nil, "")
	views.SetPluginVisibility(service.EffectiveVisibility)
	service.SetKV(views)
	t.Cleanup(service.Close)
	r.SetExecResolver(service)
	r.SetRunStarter(service)
	c.SetInstalledFunctions(service)
	if err := registry.Register(append(append(c.Entries(), r.Entries()...), service.Entries()...)...); err != nil {
		t.Fatal(err)
	}
	receipts := &morningtool.Late[morningtool.ScriptReceipts]{}
	receipts.Set(r)
	if err := registry.Register(morningtool.SystemEntries(accounts, morningtool.SystemServices{Workspace: w, Scripts: receipts})...); err != nil {
		t.Fatal(err)
	}
	ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	return fixture{service, c, w, accounts, ctx, store, r, registry}
}
func raw(t *testing.T, value any) jsontext.Value {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func install(t *testing.T, f fixture, b model.PluginBundle) {
	t.Helper()
	if _, err := f.service.Install(f.ctx, b, ""); err != nil {
		t.Fatal(err)
	}
}
func tableBundle() model.PluginBundle {
	b := todoBundle()
	b.Manifest.Description += " table.schema table.upsert table.query"
	b.Manifest.Templates = []string{"items.data"}
	b.Manifest.Docs = []string{"README.md"}
	b.Files["README.md"] = []byte("南京 API: shared todo data")
	b.Files["items.data"] = []byte(`{"name":"Items","fields":[{"name":"text","kind":"text","primary":true}]}`)
	b.Files["add.js"] = []byte(`export default input => {const path="/Plugins/local-todo/items.data";return morning.call("table.upsert",{table:path,requestID:input.requestID,rows:[{text:input.text}]})}`)
	fn := b.Manifest.Tools["add"]
	fn.InputSchema = jsontext.Value(`{"type":"object","required":["text","requestID"],"properties":{"text":{"type":"string"},"requestID":{"type":"string"}}}`)
	b.Manifest.Tools["add"] = fn
	return b
}
func rows(t *testing.T, f fixture, path string) model.RowsPage {
	t.Helper()
	ctx := auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
	r, err := f.workspace.Rows(ctx, raw(t, path), jsontext.Value(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for r.Pagination.HasMoreAfter {
		page, err := f.workspace.Rows(ctx, raw(t, path), raw(t, map[string]any{"after": r.Pagination.AfterCursor}))
		if err != nil || len(page.Items) == 0 {
			t.Fatalf("next rows page: %+v %v", page, err)
		}
		r.Items = append(r.Items, page.Items...)
		r.Pagination = page.Pagination
	}
	return r
}

func TestWorkspaceWriteProjectionReadBudget(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		install(t, fixture, tableBundle())
		const path = "/Plugins/local-todo/items.data"
		admin := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		table, err := fixture.workspace.ReadTable(admin, raw(t, path))
		if err != nil {
			t.Fatal(err)
		}
		engine := runtime.New()
		t.Cleanup(engine.Close)
		limits := runtime.DefaultLimits()
		limits.ReadBytes = 128
		const code = `export default input => morning.call('table.upsert',{...input, requestID: morning.requestID()}).items[0].values[input.returning.fields[0]]`
		for _, text := range []string{"Editor", strings.Repeat("x", 128)} {
			input := map[string]any{"table": path, "rows": []map[string]string{{"text": text}}, "returning": map[string]any{"fields": []base.WorkspaceFieldID{table.Fields[0].ID}}}
			result, err := engine.Run(fixture.ctx, runtime.Request{Code: code, Input: raw(t, input)}, "fixture", fixture.runtime, scriptdb.New(handle), limits)
			if text == "Editor" {
				if err != nil || string(result.Output) != `"Editor"` {
					t.Fatalf("small projection with 128 read bytes: %s, %v", result.Output, err)
				}
			} else if !errors.Is(err, errors.ErrResourceExhausted) || !strings.Contains(err.Error(), "Script budget exhausted: read bytes") {
				t.Fatalf("oversized projection with 128 read bytes: %s, %v", result.Output, err)
			}
		}
	})
}

func TestRejectedWorkspacePatchReadBudget(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		requestID := uuid.NewV7().String()
		var patch strings.Builder
		patch.WriteString("*** Begin Patch\n")
		for index := range 100 {
			fmt.Fprintf(&patch, "*** Add File: /data/%sreport-%03d.md\n+note\n", strings.Repeat("yearly-report/", 47), index)
		}
		patch.WriteString("*** End Patch")
		input := raw(t, map[string]any{"requestID": requestID, "items": []any{map[string]string{"kind": "patch", "patch": patch.String()}}})
		output, err := fixture.catalog.Call(fixture.ctx, "table.batch", "", input)
		if !errors.Is(err, errors.ErrContentTooLarge) || !strings.Contains(err.Error(), "Workspace limit exceeded: receipt bytes (") || !strings.Contains(err.Error(), "limit 65536)") {
			t.Fatalf("%d-byte patch rejection: %v", patch.Len(), err)
		}
		var rejected model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(output), &rejected); err != nil || rejected.RequestID != requestID || rejected.Status != "failed" || len(rejected.Items) != 100 || len(output) <= 64<<10 {
			t.Fatalf("rejected patch returned %d bytes, status %q, %d items: %v", len(output), rejected.Status, len(rejected.Items), err)
		}
		if _, err := fixture.catalog.Call(fixture.ctx, "system.audit", "", raw(t, map[string]string{"kind": "receipt", "id": requestID})); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("receipt lookup after rejection: %v", err)
		}

		const path = "/data/page.md"
		const pageBytes = 2 << 20
		admin := auth.WithPrincipal(fixture.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		created, err := fixture.workspace.WriteFile(admin, model.WorkspaceFileWrite{Path: path, RequestID: uuid.NewV7().String(), IfNoneMatch: "*", Content: "x"})
		if err != nil || created.Status != "committed" {
			t.Fatalf("create page: %s, %v", created.Status, err)
		}
		target := raw(t, model.WorkspaceTarget{Path: path})
		initial, err := fixture.catalog.Call(fixture.ctx, "doc.read", "", target)
		if err != nil {
			t.Fatal(err)
		}
		contentLen := pageBytes - len(initial) + 1
		etag := created.Items[0].ETag
		var page string
		for range 10 {
			updated, err := fixture.workspace.WriteFile(admin, model.WorkspaceFileWrite{Path: path, RequestID: uuid.NewV7().String(), IfMatch: etag, Content: strings.Repeat("x", contentLen)})
			if err != nil || updated.Status != "committed" {
				t.Fatalf("populate page: %s, %v", updated.Status, err)
			}
			etag = updated.Items[0].ETag
			page, err = fixture.catalog.Call(fixture.ctx, "doc.read", "", target)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == pageBytes {
				break
			}
			contentLen -= len(page) - pageBytes
		}
		if len(page) != pageBytes {
			t.Fatalf("doc.read returned %d bytes, want %d", len(page), pageBytes)
		}

		engine := runtime.New()
		t.Cleanup(engine.Close)
		const code = `export default patch => { const target = {path:"/data/page.md"}; morning.call('doc.read',target); morning.call('doc.read',target); return morning.call('table.batch',patch); }`
		for _, remaining := range []int{0, len(output) - 1} {
			limits := runtime.DefaultLimits()
			limits.ReadBytes += remaining
			_, err := engine.Run(fixture.ctx, runtime.Request{Code: code, Input: input}, "fixture", fixture.runtime, scriptdb.New(handle), limits)
			if !errors.Is(err, errors.ErrResourceExhausted) || !strings.Contains(err.Error(), "Script budget exhausted: read bytes") {
				t.Errorf("%d-byte rejected result after two 2 MiB reads with %d B left: %v", len(output), remaining, err)
			}
		}
	})
}

func TestDevReloadRejectsDuplicateCatalogName(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		install(t, fixture, todoBundle())
		dev := todoBundle()
		dev.Manifest.Name = "local"
		directory := t.TempDir()
		sourceFixtureDirectory(t, directory, dev)
		if _, err := fixture.service.Install(fixture.ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatal(err)
		}
		dev.Manifest.Name = "local.dotted"
		if err := fixture.service.ValidatePackage(fixture.ctx, dev); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("dotted package name passed validation: %v", err)
		}
		dev.Manifest.Hooks = map[string]model.PluginHook{model.HookPrepare: {Script: "prepare.js"}}
		dev.Files["prepare.js"] = []byte(`export default () => ({appendInstructions:"rejected revision"})`)
		sourceFixtureDirectory(t, directory, dev)
		if _, err := fixture.service.Resolve(fixture.ctx, "local.add"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid dotted dev manifest: %v", err)
		}
		resolved, err := fixture.service.Resolve(fixture.ctx, "local-todo.add")
		prepared, hookErr := fixture.service.AgentHooks(false).Prepare(fixture.ctx, llm.Request{Instructions: "original"})
		if hookErr != nil || prepared.Instructions != "original" {
			t.Fatalf("rejected revision affected instructions: %q, %v", prepared.Instructions, hookErr)
		}
		var snapshot model.PluginSnapshot
		if err != nil || json.Unmarshal(resolved.Config, &snapshot) != nil || snapshot.Package != "local-todo" {
			t.Fatalf("original export: %+v, %v", snapshot, err)
		}
	})
}

func TestInstalledFunctionTableCatalogAndLifecycle(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := viewBundle()
		if h.Read().Migrator().HasColumn("plugin_packages", "grants") {
			t.Fatal("new plugin_packages schema contains retired grants")
		}
		install(t, f, b)
		found, err := f.catalog.Search(f.ctx, model.ToolQuery{Q: "todo"})
		if err != nil || len(found.Items) != 1 || found.Items[0].Name != "local-todo.add" || found.Items[0].Source != "local-todo" || found.Items[0].Builtin {
			t.Fatalf("discover: %+v %v", found, err)
		}
		dotted := todoBundle()
		dotted.Manifest.Name = "local.todo"
		if _, err := f.service.Install(f.ctx, dotted, ""); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("dotted package name local.todo: %v", err)
		}
		if _, err := f.service.Resolve(f.ctx, "local.todo.add"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("partially published rejected bundle: %v", err)
		}
		for _, d := range f.registry.Definitions() {
			if strings.HasPrefix(d.ID, "local-") {
				t.Fatal("installed function became a permanent native tool", d.ID)
			}
		}
		output, err := f.catalog.Call(f.ctx, "local-todo.add", "", raw(t, map[string]any{"text": "first", "requestID": uuid.NewV7().String()}))
		if err != nil {
			t.Fatal(err)
		}
		var receipt model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(output), &receipt); err != nil || receipt.Status != "committed" || len(receipt.Items) != 1 || receipt.Items[0].RowID == "" {
			t.Fatalf("receipt %s: %v", output, err)
		}
		if r := rows(t, f, "/Plugins/local-todo/items.data"); len(r.Items) != 1 || len(r.Fields) != 1 || string(r.Items[0].Values[string(r.Fields[0].ID)]) != `"first"` {
			t.Fatalf("stored rows: %+v", r)
		}
		page, err := f.workspace.Rows(fixtureAdmin(t), raw(t, "/Plugins/local-todo/items.data"), jsontext.Value(`{"includeMeta":true}`))
		if err != nil || len(page.Items) != 1 || page.Items[0].RowID != receipt.Items[0].RowID || page.Items[0].Meta == nil {
			t.Fatalf("plugin row audit missing: %+v %v", page, err)
		}
		meta := page.Items[0].Meta
		if meta.CreatedBy != auth.LocalAdmin || meta.UpdatedBy != auth.LocalAdmin || meta.CreatedAt.IsZero() || meta.UpdatedAt.IsZero() {
			t.Fatalf("plugin row audit: %+v", meta)
		}
		var members map[string]jsontext.Value
		if err := json.Unmarshal(raw(t, meta), &members); err != nil || len(members) != 4 {
			t.Fatalf("plugin row audit must contain only principal and timestamps: %v %v", members, err)
		}
		docs, err := f.service.Documents(f.ctx, "local-todo")
		if err != nil || len(docs) != 2 || !strings.Contains(docs[1].Content, "南京 API") {
			t.Fatalf("docs %+v %v", docs, err)
		}
		managed, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(managed, func(p model.PluginSummary) bool { return p.Name == "local-todo" })
		if index < 0 || managed[index].UI == nil || !slices.Equal(managed[index].Tables, []string{"/Plugins/local-todo/items.data"}) || !slices.Equal(managed[index].Documents, b.Manifest.Docs) || len(managed[index].Tools) != 1 {
			t.Fatalf("management metadata: %+v", managed)
		}
		beforeLifecycle := rows(t, f, "/Plugins/local-todo/items.data")
		if err := f.service.SetEnabled(f.ctx, "local-todo", false); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.Resolve(f.ctx, "local-todo.add"); err == nil {
			t.Fatal("disabled function resolved")
		}
		managed, err = f.service.ManagementList(f.ctx)
		if err != nil || !slices.ContainsFunc(managed, func(p model.PluginSummary) bool { return p.Name == "local-todo" && !p.Enabled }) {
			t.Fatalf("disabled row lost: %+v %v", managed, err)
		}
		if err := f.service.SetEnabled(f.ctx, "local-todo", true); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.Resolve(f.ctx, "local-todo.add"); err != nil {
			t.Fatalf("re-enabled function: %v", err)
		}
		if after := rows(t, f, "/Plugins/local-todo/items.data"); !reflect.DeepEqual(beforeLifecycle, after) {
			t.Fatal("enable/disable changed business rows")
		}
		other := todoBundle()
		other.Manifest.Name = "local-reader"
		other.Manifest.Description += " table.query"
		other.Files["add.js"] = []byte(`export default () => morning.call("table.query",{table:"/Plugins/local-todo/items.data"})`)
		fn := other.Manifest.Tools["add"]
		fn.InputSchema = jsontext.Value(`{"type":"object"}`)
		fn.ReadOnly = true
		other.Manifest.Tools["add"] = fn
		install(t, f, other)
		output, err = f.catalog.Call(f.ctx, "local-reader.add", "", jsontext.Value(`{}`))
		if err != nil || !strings.Contains(output, "first") {
			t.Fatalf("shared data: %s %v", output, err)
		}
		if _, err := f.service.Asset(f.ctx, "local-todo", "add.js"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("unbound asset access: %v", err)
		}

		workspaceCtx := auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		link, err := f.workspace.WriteFile(workspaceCtx, model.WorkspaceFileWrite{Path: "/data/reference.md", RequestID: uuid.NewV7().String(), IfNoneMatch: "*", Content: "[item](/Plugins/local-todo/items.data#" + string(receipt.Items[0].RowID) + ")"})
		if err != nil || link.Status != "committed" {
			t.Fatalf("formal reference: %+v %v", link, err)
		}
		if err := f.store.WorkspaceWrite(f.ctx, func(w *db.WorkspaceTx) error { _, err := w.CreateNode("/topic/topic", "directory", ""); return err }); err != nil {
			t.Fatal(err)
		}
		directory, err := f.workspace.Read(workspaceCtx, model.WorkspaceTarget{Path: "/Plugins/local-todo"})
		if err != nil {
			t.Fatal(err)
		}
		moved, err := f.workspace.Move(workspaceCtx, model.WorkspaceMove{Path: "/Plugins/local-todo", Destination: "/topic/topic/local-todo", IfMatch: directory.ETag, RequestID: uuid.NewV7().String()})
		if err != nil || moved.Status != "committed" {
			t.Fatalf("theme move: %+v %v", moved, err)
		}
		retainedRows := rows(t, f, "/topic/topic/local-todo/items.data")
		retainedTable, err := f.workspace.ReadTable(workspaceCtx, raw(t, "/topic/topic/local-todo/items.data"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Uninstall(f.ctx, "local-todo"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.Call(f.ctx, "local-todo.add", "", jsontext.Value(`{}`)); err == nil {
			t.Fatal("uninstalled function remained callable")
		}
		if _, err := f.service.Documents(f.ctx, "local-todo"); err == nil {
			t.Fatal("uninstalled docs remained accessible")
		}
		if r := rows(t, f, "/topic/topic/local-todo/items.data"); len(r.Items) != 1 {
			t.Fatalf("uninstall deleted business rows: %+v", r)
		}
		if after := rows(t, f, "/topic/topic/local-todo/items.data"); !reflect.DeepEqual(retainedRows, after) {
			t.Fatal("uninstall changed business rows")
		}
		afterTable, err := f.workspace.ReadTable(workspaceCtx, raw(t, "/topic/topic/local-todo/items.data"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(retainedTable, afterTable) {
			t.Fatalf("uninstall changed table: before=%s after=%s", raw(t, retainedTable), raw(t, afterTable))
		}
		referenced, err := f.workspace.Read(workspaceCtx, model.WorkspaceTarget{Path: "/data/reference.md"})
		if err != nil || !strings.Contains(referenced.Node.Content, "/topic/topic/local-todo/items.data#") {
			t.Fatalf("uninstall broke retained formal reference: %+v %v", referenced, err)
		}

	})
}

func TestPackageValidationIsAtomicAndPreservesEditedTable(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := tableBundle()
		b.Manifest.Templates = append(b.Manifest.Templates, "bad.data")
		b.Files["bad.data"] = []byte(`{"name":"Bad","fields":[{"name":"value","kind":"number"}],"fullText":["value"]}`)
		if _, err := f.service.Install(f.ctx, b, ""); err == nil {
			t.Fatalf("non-string fullText must fail: %v", err)
		}
		if _, err := f.service.Resolve(f.ctx, "local-todo.add"); err == nil {
			t.Fatal("partially installed function")
		}
		if err := f.store.WorkspaceRead(f.ctx, func(w *db.WorkspaceTx) error {
			_, err := w.Node(model.WorkspaceTarget{Path: "/Plugins/local-todo/items.data"})
			return err
		}); err == nil {
			t.Fatal("validation failure created an earlier template")
		}
		b.Files["bad.data"] = []byte(`{"name":"Searchable","fields":[{"name":"value","kind":"text"}],"fullText":["value"]}`)
		install(t, f, b)
		searchCtx := auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		target := model.WorkspaceTarget{Path: "/Plugins/local-todo/bad.data"}
		description, err := f.workspace.ReadTable(searchCtx, raw(t, target.Path))
		if err != nil || len(description.FullText) != 1 || description.FullText[0] != description.Fields[0].ID {
			t.Fatalf("template fullText binding: %+v %v", description, err)
		}
		written, err := f.workspace.Insert(searchCtx, raw(t, target.Path), jsontext.Value(`{"rows":[{"value":"南京 API"}]}`), "")
		if err != nil || written.Status != "committed" {
			t.Fatalf("template row: %+v %v", written, err)
		}
		hits, err := f.workspace.Search(searchCtx, model.ContentSearch{Query: "南京 API", Table: &target})
		if err != nil || len(hits.Items) != 1 || hits.Items[0].RowID != written.Items[0].RowID {
			t.Fatalf("template fullText search: %+v %v", hits, err)
		}
		b = tableBundle()
		install(t, f, b)
		ctx := auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		d, err := f.workspace.ReadTable(ctx, raw(t, "/Plugins/local-todo/items.data"))
		if err != nil {
			t.Fatal(err)
		}
		_, r, err := f.workspace.EditFields(ctx, raw(t, d.ID), raw(t, map[string]any{"ifDefinitionETag": d.DefinitionETag, "ops": []any{map[string]any{"op": "add", "field": map[string]string{"name": "note", "kind": "text"}}}}), "")
		if err != nil || r.Status != "committed" {
			t.Fatalf("edit: %+v %v", r, err)
		}
		b.Files["items.data"] = []byte(`{"name":"Changed template","fields":[{"name":"newField","kind":"number"}]}`)
		install(t, f, b)
		d, err = f.workspace.ReadTable(ctx, raw(t, "/Plugins/local-todo/items.data"))
		if err != nil || len(d.Fields) != 2 || d.Fields[1].Name != "note" || d.Fields[1].ID != r.Items[0].FieldID {
			t.Fatalf("template update reset user schema: %+v %v", d, err)
		}
	})
}

func TestReadOnlyAndCurrentAuthority(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := tableBundle()
		fn := b.Manifest.Tools["add"]
		fn.ReadOnly = true
		b.Manifest.Tools["add"] = fn
		install(t, f, b)
		input := raw(t, map[string]any{"text": "forbidden", "requestID": uuid.NewV7().String()})
		if _, err := f.catalog.Call(f.ctx, "local-todo.add", "", input); err == nil {
			t.Fatal("readOnly function wrote")
		}
		if r := rows(t, f, "/Plugins/local-todo/items.data"); len(r.Items) != 0 {
			t.Fatal("readOnly write escaped")
		}
		fn.ReadOnly = false
		b.Manifest.Tools["add"] = fn
		install(t, f, b)
		result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default input => morning.call("local-todo.add",input)`, Input: input})
		if err != nil || !result.WriteAttempted {
			t.Fatalf("inner write accounting: %+v %v", result, err)
		}
		selected, err := f.catalog.Resolve(f.ctx, "local-todo.add")
		if err != nil {
			t.Fatal(err)
		}
		f.accounts.revoked.Store(true)
		if _, err := f.catalog.Execute(f.ctx, selected, input); err == nil {
			t.Fatal("revoked principal retained a cached grant")
		}
		f.accounts.revoked.Store(false)
		b.Manifest.Description += " table.schema"
		install(t, f, b)
		if _, err := f.catalog.Execute(f.ctx, selected, raw(t, map[string]any{"text": "after update", "requestID": uuid.NewV7().String()})); err != nil {
			t.Fatalf("display permissions restricted execution: %v", err)
		}
		for _, name := range []string{"outbox.send", "plugin.install", "unknown_capability"} {
			b = todoBundle()
			b.Manifest.Description += " name"
			if _, err := f.service.Install(f.ctx, b, ""); err != nil {
				t.Fatalf("display permission %s rejected: %v", name, err)
			}
		}
		if _, err := f.catalog.Call(f.ctx, "reply", "", jsontext.Value(`{}`)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("reply outside installed action: %v", err)
		}
	})
}

func TestDevSnapshotAndDisableCancellation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		f := setup(t, h, agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "text.pause_read", Name: "Pause read", Description: "Controlled test source", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
			entered <- struct{}{}
			select {
			case <-release:
				return `{}`, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}})
		b := todoBundle()
		b.Manifest.Description += " pause_read"
		fn := b.Manifest.Tools["add"]
		fn.InputSchema = jsontext.Value(`{"type":"object"}`)
		b.Manifest.Tools["add"] = fn
		b.Files["add.js"] = []byte(`export default () => {morning.call('text.pause_read',{});return {version:1}}`)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw(t, b.Manifest), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "add.js"), b.Files["add.js"], 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, dir); err != nil {
			t.Fatal(err)
		}
		selected, err := f.catalog.Resolve(f.ctx, "local-todo.add")
		if err != nil {
			t.Fatal(err)
		}
		type callResult struct {
			output string
			err    error
		}
		done := make(chan callResult, 1)
		go func() {
			out, err := f.catalog.Execute(f.ctx, selected, jsontext.Value(`{}`))
			done <- callResult{out, err}
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("call did not reach source")
		}
		if err := os.WriteFile(filepath.Join(dir, "add.js"), []byte(`export default () => ({version:2})`), 0600); err != nil {
			t.Fatal(err)
		}
		close(release)
		result := <-done
		if result.err != nil || result.output != `{"version":1}` {
			t.Fatalf("running snapshot: %+v", result)
		}
		out, err := f.catalog.Call(f.ctx, "local-todo.add", "", jsontext.Value(`{}`))
		if err != nil || out != `{"version":2}` {
			t.Fatalf("next dev call: %s %v", out, err)
		}
		_, _ = f.workspace.WriteFile(auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}), model.WorkspaceFileWrite{Path: "/plugins/local-todo/add.js", RequestID: uuid.NewV7().String(), IfNoneMatch: "*", Content: `export default () => ({version:999})`})
		afterWriteOut, err := f.catalog.Call(f.ctx, "local-todo.add", "", jsontext.Value(`{}`))
		if err != nil || afterWriteOut != `{"version":2}` {
			t.Fatalf("generic library write affected installed plugin code: out=%s err=%v", afterWriteOut, err)
		}
		accepted, err := f.service.Accept(f.ctx, "local-todo.add", jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, "local-todo", false); err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, "local-todo", true); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Run(f.ctx, accepted, nil); err == nil {
			t.Fatal("re-enable resurrected old accepted work")
		}
	})
}

func TestAcceptedDevSnapshotDuringEdit(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := viewBundle()
		fn := b.Manifest.Tools["add"]
		fn.InputSchema = jsontext.Value(`{"type":"object"}`)
		b.Manifest.Tools["add"] = fn
		b.Files["add.js"] = []byte(`export default () => ({version:1})`)
		dir := t.TempDir()
		manifest := filepath.Join(dir, "plugin.json")
		if err := os.WriteFile(manifest, raw(t, b.Manifest), 0600); err != nil {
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
		digest := viewDigest(t, f, b.Manifest.Name)
		accepted, err := f.service.Accept(f.ctx, "local-todo.add", jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		control, err := f.service.Run(f.ctx, accepted, nil)
		if err != nil || string(control.Output) != `{"version":1}` {
			t.Fatalf("positive control output=%s err=%v", control.Output, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "add.js"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if result, err := f.service.Run(f.ctx, accepted, nil); err == nil || len(result.Output) != 0 {
			t.Fatalf("live invalid source ran: %s %v", result.Output, err)
		}
		if _, err := f.service.Asset(context.WithValue(f.ctx, packageKey{}, accepted), "local-todo", "add.js"); err == nil {
			t.Fatal("invalid live assets accepted")
		}
		if _, err := f.service.CallView(f.ctx, b.Manifest.Name, "add", "", jsontext.Value(`{}`)); err == nil {
			t.Fatal("view ran invalid live source")
		}
		if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", digest, ""); err == nil {
			t.Fatal("view read invalid live package")
		}
		if _, err := f.service.Accept(f.ctx, "local-todo.add", jsontext.Value(`{}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("new acceptance skipped full validation: %v", err)
		}
		for _, state := range []string{"malformed", "missing"} {
			t.Run(state, func(t *testing.T) {
				if state == "malformed" {
					if err := os.WriteFile(manifest, []byte(`{"name":`), 0600); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Remove(manifest); err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", digest, ""); err == nil {
					t.Fatal("unreadable live manifest retained view authority")
				}
				if result, err := f.service.Run(f.ctx, accepted, nil); err == nil || len(result.Output) != 0 {
					t.Fatalf("unreadable live manifest ran accepted code: %s %v", result.Output, err)
				}
			})
		}
	})
}

func TestInstalledParameterIdentityAndPrivateAssets(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		var original model.WorkspaceNode
		if err := f.store.WorkspaceWrite(f.ctx, func(w *db.WorkspaceTx) error {
			var err error
			original, err = w.CreateNode("/data/input.md", "document", "original")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		b := todoBundle()
		b.Manifest.Description += " doc.read"
		fn := b.Manifest.Tools["add"]
		fn.Parameters = map[string]string{"file": "file"}
		fn.InputSchema = jsontext.Value(`{"type":"object","required":["file"]}`)
		fn.ReadOnly = true
		b.Manifest.Tools["add"] = fn
		b.Files["add.js"] = []byte(`export default input => morning.call("doc.read",input.file)`)
		install(t, f, b)
		snapshot, err := f.service.Accept(f.ctx, "local-todo.add", jsontext.Value(`{"file":{"path":"/data/input.md"}}`))
		if err != nil {
			t.Fatal(err)
		}
		assetCtx, err := f.service.AssetContext(f.ctx, "local-todo")
		if err != nil {
			t.Fatal(err)
		}
		if asset, err := f.service.Asset(assetCtx, "local-todo", "add.js"); err != nil || !slices.Equal(asset, b.Files["add.js"]) {
			t.Fatalf("own asset: %q %v", asset, err)
		}
		if _, err := f.service.Asset(assetCtx, "local-other", "add.js"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("forged asset package: %v", err)
		}
		if err := f.store.WorkspaceWrite(f.ctx, func(w *db.WorkspaceTx) error {
			_, err := w.SaveNode(original, original.Content, "/data/moved.md")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		result, err := f.service.Run(f.ctx, snapshot, nil)
		if err != nil || !strings.Contains(string(result.Output), "original") || !strings.Contains(string(result.Output), "/data/moved.md") {
			t.Fatalf("binding did not follow move: %s %v", result.Output, err)
		}
		if err := f.store.WorkspaceWrite(f.ctx, func(w *db.WorkspaceTx) error {
			node, err := w.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: original.ID}})
			if err != nil {
				return err
			}
			if err = w.DeleteNode(node); err != nil {
				return err
			}
			_, err = w.CreateNode("/data/input.md", "document", "replacement")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Run(f.ctx, snapshot, nil); !errors.Is(err, ErrTargetMissing) {
			t.Fatalf("deleted binding adopted replacement: %v", err)
		}
		if err := f.service.Uninstall(f.ctx, "local-todo"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Asset(assetCtx, "local-todo", "add.js"); err == nil {
			t.Fatal("old asset session survived uninstall")
		}
	})
}

func TestScriptValidationCalls(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		const code = `export default () => {
			let valid = 0
			for (let value = 0; value < 300; value++) {
				const [result] = morning.call("schema.validate", {schema:{type:"integer"}, values:[value]})
				if (result.valid) valid++
			}
			return {appendInstructions:String(valid)}
		}`
		b := todoBundle()
		b.Files["add.js"] = []byte(code)
		b.Manifest.Hooks = map[string]model.PluginHook{model.HookPrepare: {Script: "add.js"}}
		fn := b.Manifest.Tools["add"]
		fn.ReadOnly = true
		fn.InputSchema = jsontext.Value(`{"type":"object"}`)
		b.Manifest.Tools["add"] = fn
		install(t, f, b)
		t.Run("hook", func(t *testing.T) {
			prepared, err := f.service.AgentHooks(false).Prepare(f.ctx, llm.Request{})
			if err != nil || strings.TrimSpace(prepared.Instructions) != "300" {
				t.Fatalf("prepare instructions %q: %v", prepared.Instructions, err)
			}
			var receipts int64
			if err := h.Read().Model(&scriptmodel.Record{}).Count(&receipts).Error; err != nil || receipts != 0 {
				t.Fatalf("read-only hook created %d script receipts: %v", receipts, err)
			}
		})
		for _, entry := range []string{"execute", "installed"} {
			t.Run(entry, func(t *testing.T) {
				var result runtime.Result
				var err error
				if entry == "execute" {
					var output string
					output, err = f.catalog.Call(f.ctx, "execute", "", raw(t, runtime.Request{Code: code}))
					if err == nil {
						err = json.Unmarshal([]byte(output), &result)
					}
				} else {
					snapshot, acceptErr := f.service.Accept(f.ctx, "local-todo.add", jsontext.Value(`{}`))
					if acceptErr != nil {
						t.Fatal(acceptErr)
					}
					result, err = f.service.Run(f.ctx, snapshot, nil)
				}
				if err != nil || string(result.Output) != `{"appendInstructions":"300"}` || result.WriteAttempted {
					t.Fatalf("validation result %+v: %v", result, err)
				}
				rows, err := scriptdb.New(h).Receipt(f.ctx, result.ReceiptID, "principal:"+auth.LocalAdmin)
				if err != nil || len(rows) != 301 {
					t.Fatalf("receipt rows %d: %v", len(rows), err)
				}
				for _, row := range rows {
					if row.ID != result.ReceiptID && (row.ParentID != result.ReceiptID || row.Name != "schema.validate" || row.Status != "succeeded" || row.WriteAttempted) {
						t.Fatalf("unexpected validation receipt %+v", row)
					}
				}
			})
		}
	})
}

func TestPackagePublicationFailureRollsBackTemplates(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := db.New(h).Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		f := setup(t, h)
		fail := true
		if err := h.Write().Callback().Create().After("gorm:create").Register("test:plugin-publication", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "plugin_packages" {
				_ = tx.AddError(errors.ErrInternal.New("Injected after publication write"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		b := tableBundle()
		if _, err := f.service.Install(f.ctx, b, ""); err == nil {
			t.Fatal("publication failure accepted")
		}
		reader, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := reader.Close(); err != nil {
				t.Error(err)
			}
		})
		observer := db.New(reader)
		if _, err := observer.PluginPackage(t.Context(), "local-todo"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("publication leaked after rollback: %v", err)
		}
		if err := observer.WorkspaceRead(t.Context(), func(w *db.WorkspaceTx) error {
			_, err := w.Node(model.WorkspaceTarget{Path: "/Plugins/local-todo/items.data"})
			return err
		}); err == nil {
			t.Fatal("template survived failed publication")
		}
		fail = false
		install(t, f, b)
		if err := observer.WorkspaceRead(t.Context(), func(w *db.WorkspaceTx) error {
			_, err := w.Node(model.WorkspaceTarget{Path: "/Plugins/local-todo/items.data"})
			return err
		}); err != nil {
			t.Fatalf("valid install did not recover: %v", err)
		}
	})
}

type reviewAccounts struct{}

func (reviewAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if subject == "reader" {
		return &auth.Principal{Subject: "reader", Kind: auth.APIKey}, nil
	}
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}
func TestReviewDocsUsesFunctionAuthority(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := todoBundle()
		b.Manifest.Docs = []string{"README.md"}
		b.Files["README.md"] = []byte("available help")
		install(t, f, b)
		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(reviewAccounts{}, f.workspace))
		if err != nil {
			t.Fatal(err)
		}
		c := morningtool.NewCatalog(reviewAccounts{}, testResources{registry}, registry, testChannels{})
		service := New(f.store, c, f.runtime, f.workspace, f.service.directory)
		service.SetAutoApprove(true)
		c.SetInstalledFunctions(service)
		if err := registry.Register(service.Entries()...); err != nil {
			t.Fatal(err)
		}
		reader := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: "reader"})
		if _, _, err := c.ResolveCall(reader, agenttool.ResolvedTool{ID: "call"}, jsontext.Value(`{"name":"local-todo.add","args":{"text":"denied"}}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("call did not deny the selected function: %v", err)
		}
		got, err := c.Call(reader, "local-todo.add", "", jsontext.Value(`{"text":"allowed"}`))
		if !errors.Is(err, errors.ErrPermissionDenied) || got != "" {
			t.Fatalf("function control: %s %v", got, err)
		}
		if docs, err := service.Documents(reader, "local-todo"); !errors.Is(err, errors.ErrPermissionDenied) || len(docs) != 0 {
			t.Fatalf("store docs control: %+v %v", docs, err)
		}
		got, err = c.Call(reader, "plugin.list", "", jsontext.Value(`{"kind":"docs","name":"local-todo"}`))
		if !errors.Is(err, errors.ErrPermissionDenied) || got != "" {
			t.Fatalf("same caller can execute but cannot get docs: %s %v", got, err)
		}
		found, err := c.Search(reader, model.ToolQuery{Q: "plugin.list"})
		if !errors.Is(err, errors.ErrPermissionDenied) || len(found.Items) != 0 {
			t.Fatalf("documentation discovery: %+v %v", found, err)
		}
		for _, item := range found.Items {
			if _, err := c.Resolve(reader, item.Name); err != nil {
				t.Fatalf("discovery exposed a function the reader cannot execute: %s: %v", item.Name, err)
			}
		}
		for _, name := range []string{"plugin.install", "plugin.control", "plugin.configure", "table.schema"} {
			if _, err := c.Resolve(reader, name); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("unrelated authority widened for %s: %v", name, err)
			}
		}
		install(t, f, tableBundle())
		if _, err := c.Resolve(reader, "local-todo.add"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("private function control: %v", err)
		}
		if got, err := c.Call(reader, "plugin.list", "", jsontext.Value(`{"kind":"docs","name":"local-todo"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("private documentation exposed: %s %v", got, err)
		}
	})
}

func TestReviewDocsConcurrentUpdateAuthority(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		old := tableBundle()
		old.Files["README.md"] = []byte("private old documentation")
		install(t, f, old)
		c := morningtool.NewCatalog(reviewAccounts{}, testResources{f.registry}, f.registry, testChannels{})
		service := New(f.store, c, f.runtime, f.workspace, f.service.directory)
		service.SetAutoApprove(true)
		c.SetInstalledFunctions(service)
		reader := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: "reader"})
		if _, err := service.Documents(reader, "local-todo"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("private control: %v", err)
		}
		reached, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		var count atomic.Int32
		if err := h.Read().Callback().Query().Before("gorm:query").Register("review:docs", func(tx *gorm.DB) {
			if tx.Statement.Table == "plugin_packages" && count.Add(1) == 2 {
				close(reached)
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		type answer struct {
			docs []model.PluginDocument
			err  error
		}
		done := make(chan answer, 1)
		go func() { d, e := service.Documents(f.ctx, "local-todo"); done <- answer{d, e} }()
		select {
		case <-reached:
		case <-time.After(3 * time.Second):
			t.Fatal("lookup did not reach barrier")
		}
		replacement := todoBundle()
		replacement.Manifest.Docs = []string{"README.md"}
		replacement.Files["README.md"] = []byte("public replacement documentation")
		install(t, f, replacement)
		unblock()
		result := <-done
		if result.err != nil {
			t.Fatal(result.err)
		}
		leaked := ""
		for _, d := range result.docs {
			if strings.Contains(d.Content, "private old") {
				leaked = d.Content
			}
		}
		if denied, err := service.Documents(reader, "local-todo"); !errors.Is(err, errors.ErrPermissionDenied) || len(denied) != 0 {
			t.Fatalf("non-admin read replacement: %v %v", denied, err)
		}
		current, err := service.Documents(f.ctx, "local-todo")
		if err != nil || len(current) != 2 || current[1].Content != "public replacement documentation" {
			t.Fatalf("public control: %+v %v", current, err)
		}
		if leaked != "" {
			t.Fatalf("unauthorized old docs exposed across update: %s", leaked)
		}
	})
}
