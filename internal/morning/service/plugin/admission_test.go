package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestEmbeddedDeclarationDiscovery(t *testing.T) {
	t.Parallel()
	pack := func(pkg, key string) fstest.MapFS {
		b := todoBundle()
		fn := b.Manifest.Tools["add"]
		fn.AgentVisible = new(false)
		b.Manifest.Name = pkg
		b.Manifest.Tools = map[string]model.PluginTool{key: fn}
		return fstest.MapFS{pkg + "/plugin.json": {Data: raw(t, b.Manifest)}, pkg + "/add.js": {Data: b.Files["add.js"]}}
	}
	files := pack("third-party", "read.rows")
	files["plain/source.js"] = &fstest.MapFile{Data: []byte("plain")}
	inv, err := discoverPackages(files)
	if err != nil || len(inv.failures) != 0 || len(inv.packages) != 1 || !inv.packages["third-party"].row.Builtin || inv.packages["third-party"].row.Epoch != "builtin" {
		t.Fatal(inv, err)
	}
	fn := inv.packages["third-party"].bundle.Manifest.Tools["read.rows"]
	if fn.IsAgentVisible() {
		t.Fatalf("explicit agentVisible=false must not expose to agent")
	}
	maps.Copy(files, pack("third.party", "read.rows"))
	inv, err = discoverPackages(files)
	if err != nil || len(inv.failures) != 1 || inv.failures[0].name != "third.party" || len(inv.packages) != 1 {
		t.Fatalf("dotted embedded package should be rejected without breaking valid sibling: %+v %v", inv, err)
	}
	files = pack("third", "read")
	files["other/plugin.json"] = files["third/plugin.json"]
	files["other/add.js"] = files["third/add.js"]
	if _, err := discoverPackages(files); !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("embedded directory mismatch: %v", err)
	}
}

func TestSavedActionPathOnlyInput(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		b := tableBundle()
		fn := b.Manifest.Tools["add"]
		fn.Parameters = map[string]string{"table": "table"}
		fn.InputSchema = jsontext.Value(`{"type":"object","required":["table"],"additionalProperties":false}`)
		b.Manifest.Tools["add"] = fn
		b.Files[fn.Script] = []byte(`export default input => input`)
		install(t, f, b)
		const path = "/Plugins/local-todo/items.data"
		const full = "local-todo.add"
		saved, err := f.service.BindAction(f.ctx, full, raw(t, map[string]any{"table": model.WorkspaceTarget{Path: path}}))
		if err != nil {
			t.Fatal(err)
		}
		node, err := f.workspace.Read(fixtureAdmin(t), model.WorkspaceTarget{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		moved, err := f.workspace.Move(fixtureAdmin(t), model.WorkspaceMove{Path: path, Destination: "/Plugins/local-todo/renamed.data", IfMatch: node.ETag, RequestID: uuid.NewV7().String()})
		if err != nil || moved.Status != "committed" {
			t.Fatal(moved, err)
		}
		snap, err := f.service.AcceptAction(f.ctx, full, saved.Arguments, saved.ActionBindings())
		if err != nil {
			t.Fatal(err)
		}
		config, err := sqltype.EncodeJSON(model.RunConfig{Plugin: &snap, Subject: auth.LocalAdmin})
		if err != nil {
			t.Fatal(err)
		}
		owner, err := f.store.AdmitAssignment(f.ctx, model.RunAssignment{ID: base.NewRunID(), Lane: "fixture", Subject: auth.LocalAdmin, Config: config}, f.service.BindDestinations)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := owner.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		result, err := f.service.Run(f.ctx, *cfg.Plugin, nil)
		var output struct {
			Table model.WorkspaceTarget `json:"table"`
		}
		if err != nil || json.Unmarshal(result.Output, &output) != nil || output.Table.Ref == nil || output.Table.Ref.NodeID != node.Node.ID || output.Table.Path != "" {
			t.Fatalf("bound argument: %s %v", result.Output, err)
		}
	})
}

func TestReadOnlyReceiptDeclaration(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		bundle := todoBundle()
		bundle.Manifest.Name = "third-party"
		fn := bundle.Manifest.Tools["add"]
		delete(bundle.Manifest.Tools, "add")
		fn.ReadOnly = true
		fn.RecoverWriteReceipt = true
		fn.InputSchema = jsontext.Value(`{"type":"object","required":["area"],"properties":{"area":{"type":"string"}}}`)
		const local = "report.read"
		const full = "third-party.report.read"
		bundle.Manifest.Tools[local] = fn
		bundle.Files[fn.Script] = []byte(`export default () => morning.call("doc.write", {path:"/data/unauthorized.md",requestID:morning.context.requestID,content:"unwanted"})`)
		request := func(operation string) error {
			_, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, map[string]any{"op": operation, "bundle": bundle}))
			return err
		}
		write := func(ctx context.Context) error {
			_, err := f.catalog.Call(ctx, full, "", jsontext.Value(`{"area":"NoReservation"}`))
			return err
		}
		assertAccepted := func() {
			t.Helper()
			snap, err := f.service.Accept(f.ctx, full, jsontext.Value(`{"area":"NoReservation"}`))
			if err != nil || !snap.Tool.ReadOnly || !snap.Tool.RecoverWriteReceipt {
				t.Fatal(snap, err)
			}
			if err := write(f.ctx); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("read-only actual write: %v", err)
			}
			if _, err := f.workspace.Read(fixtureAdmin(t), model.WorkspaceTarget{Path: "/data/unauthorized.md"}); !errors.Is(missingTarget(err), ErrTargetMissing) {
				t.Fatalf("read-only function created a document: %v", err)
			}
		}
		for _, op := range []string{"validate", "install"} {
			if err := request(op); err != nil {
				t.Fatal(op, err)
			}
		}
		assertAccepted()
		dir := t.TempDir()
		save := func() {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw(t, bundle.Manifest), 0600); err != nil {
				t.Fatal(err)
			}
		}
		save()
		if err := os.WriteFile(filepath.Join(dir, fn.Script), bundle.Files[fn.Script], 0600); err != nil {
			t.Fatal(err)
		}
		if err := f.service.Uninstall(f.ctx, bundle.Manifest.Name); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, bundle, dir); err != nil {
			t.Fatal(err)
		}
		bundle.Manifest.Version = "2.0.0"
		save()
		assertAccepted()
		fn.Parameters = map[string]string{"destination": "outputDir"}
		fn.InputSchema = jsontext.Value(`{"type":"object","properties":{"area":{"type":"string"},"destination":{"type":"string"}}}`)
		bundle.Manifest.Tools[local] = fn
		save()
		for _, op := range []string{"validate", "install"} {
			if err := request(op); err == nil || !strings.Contains(err.Error(), "destination") {
				t.Fatalf("%s incompatible parameter: %v", op, err)
			}
		}
		if _, err := f.service.Resolve(f.ctx, full); err == nil {
			t.Fatal("dev lookup accepted incompatible destination")
		}
		inv, err := discoverPackages(fstest.MapFS{"third-party/plugin.json": {Data: raw(t, bundle.Manifest)}, "third-party/add.js": {Data: bundle.Files[fn.Script]}})
		if err != nil || len(inv.packages) != 0 || len(inv.failures) != 1 || !strings.Contains(inv.failures[0].err.Error(), "destination") {
			t.Fatalf("embedded validation: %+v %v", inv, err)
		}
	})
}

func TestDeclaredToolsVisibilityAndServerHandlers(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		b := todoBundle()
		b.Manifest.Name = "third-dotted"
		fn := b.Manifest.Tools["add"]
		b.Manifest.Tools = map[string]model.PluginTool{}
		b.Manifest.UI = &model.PluginUI{
			Pages:  []model.PluginUIPage{{ID: "main", Entry: "board.html", Title: "Board"}},
			Server: &model.PluginUIServer{Entry: "server.js", Handlers: map[string]model.PluginUIServerHandler{"hidden_read": {ReadOnly: true}}},
		}
		b.Files["board.html"] = []byte(`<html></html>`)
		b.Files["server.js"] = []byte(`export function hidden_read(input) { return { text: input.text }; }`)
		visibleFn := fn
		b.Manifest.Tools["start.work"] = visibleFn
		hiddenFn := fn
		hiddenFn.AgentVisible = new(false)
		b.Manifest.Tools["worker"] = hiddenFn
		install(t, f, b)
		args := jsontext.Value(`{"text":"Hello"}`)
		actions, err := f.service.List(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		management, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		names := func(list []model.PluginSummary, name string) bool {
			for _, item := range list {
				if slices.ContainsFunc(item.Tools, func(fn model.PluginToolSummary) bool { return fn.Name == name }) {
					return true
				}
			}
			return false
		}
		for name := range b.Manifest.Tools {
			full := b.Manifest.Name + "." + name
			if !names(actions, full) || !names(management, full) {
				t.Fatalf("listing missing tool: %s", full)
			}
			if _, err := f.service.accept(f.ctx, full, args, actionSurface); err != nil {
				t.Fatalf("%s on action: %v", full, err)
			}
		}
		if _, err := f.service.accept(f.ctx, "third-dotted.worker", args, catalogSurface); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("agentVisible=false must not resolve on catalog: %v", err)
		}
		if _, err := f.service.CallView(f.ctx, b.Manifest.Name, "hidden_read", "", args); err != nil {
			t.Fatalf("CallView(hidden_read): %v", err)
		}
		if _, err := f.service.CallView(f.ctx, b.Manifest.Name, "worker", "", args); err == nil {
			t.Fatalf("CallView(worker) should fail since worker is a tool, not ui.server handler")
		}
		full := "third-dotted.start.work"
		snapshot, err := f.service.Accept(f.ctx, full, args)
		if err != nil {
			t.Fatal(err)
		}
		changed := b.Manifest.Tools["start.work"]
		changed.AgentVisible = new(false)
		b.Manifest.Tools["start.work"] = changed
		install(t, f, b)
		if _, err := f.service.Run(f.ctx, snapshot, nil); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("stale catalog snapshot after agentVisible=false executed: %v", err)
		}
	})
}

func TestInvalidCallableDeclarations(t *testing.T) {
	t.Parallel()
	for _, sample := range []struct{ name, member string }{{"duplicate", `"surfaces":["due","due"]`}, {"surface", `"surfaces":["unknown"]`}, {"chatEntry", `"surfaces":["action"],"chatEntry":"Chat only"`}, {"analysis", `"analysis":{}`}, {"partialIncompatible", `"partialStatus":true`}} {
		t.Run(sample.name, func(t *testing.T) {
			b := todoBundle()
			fn := b.Manifest.Tools["add"]
			fn.OutputSchema = jsontext.Value(`{"type":"object","additionalProperties":{"type":"integer"}}`)
			fn.Parameters = map[string]string{"table": "table"}
			fn.InputSchema = jsontext.Value(`{"type":"object","properties":{"text":{"type":"string"},"columns":{"type":"object"}}}`)
			b.Manifest.Tools["add"] = fn
			source := strings.Replace(string(raw(t, b.Manifest)), `"script":`, sample.member+`,"script":`, 1)
			err := decodeManifest([]byte(source), &b.Manifest)
			if err == nil {
				err = Validate(b)
			}
			if err == nil {
				t.Fatal("accepted", source)
			}
		})
	}
}

func TestManagementCallableContract(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := tableBundle()
		bundle.Manifest.Name = "custom-sales"
		fn := bundle.Manifest.Tools["add"]
		fn.Parameters = map[string]string{"records": "table"}
		fn.InputSchema = jsontext.Value(`{"type":"object","properties":{"region":{"type":"string"},"columns":{"type":"object"}}}`)
		bundle.Manifest.Tools = map[string]model.PluginTool{"log.sale": fn}
		bundle.Files[fn.Script] = []byte(`export default input => input`)
		call := func(operation string, candidate model.PluginBundle, member string) error {
			t.Helper()
			args := raw(t, map[string]any{"op": operation, "bundle": candidate})
			if member != "" {
				args = jsontext.Value(strings.Replace(string(args), `"manifest":{`, `"manifest":{"`+member+`":true,`, 1))
			}
			_, err := fixture.catalog.Call(fixture.ctx, "plugin.install", "", args)
			return err
		}
		for _, op := range []string{"validate", "install"} {
			for _, member := range []string{"capabilities", "arbitraryMember", "builtin", "analysis"} {
				if err := call(op, bundle, member); err == nil || !strings.Contains(err.Error(), member) || strings.Contains(err.Error(), "display-only permissions") {
					t.Fatalf("%s accepted or misdiagnosed %s: %v", op, member, err)
				}
			}
			if err := call(op, bundle, ""); err != nil {
				t.Fatal(op, err)
			}
		}
		output, err := fixture.catalog.Call(fixture.ctx, "custom-sales.log.sale", "", jsontext.Value(`{"records":{"path":"/Plugins/custom-sales/items.data"},"region":"sales.v2","columns":{"text":"selected"}}`))
		var result struct {
			Records model.WorkspaceTarget `json:"records"`
			Columns map[string]string     `json:"columns"`
		}
		definition := fixtureTable(t, fixture, "/Plugins/custom-sales/items.data")
		if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.Records.Ref == nil || result.Records.Ref.NodeID != definition.ID || result.Columns["text"] != "selected" {
			t.Fatal(output, err)
		}
		dotted := todoBundle()
		dotted.Manifest.Name = "custom.sales"
		dotted.Manifest.Tools = map[string]model.PluginTool{"log.sale": dotted.Manifest.Tools["add"]}
		for _, op := range []string{"validate", "install"} {
			if err := call(op, dotted, ""); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s dotted package name: %v", op, err)
			}
		}
		if _, err := fixture.store.PluginPackage(fixture.ctx, "custom.sales"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("dotted package published: %v", err)
		}
	})
}

func TestSourceUpdateDoesNotRepairPool(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		bundle := todoBundle()
		install(t, f, bundle)
		old, err := f.store.PluginPackage(f.ctx, bundle.Manifest.Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
			node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: old.PoolNodeID}})
			if err != nil {
				return err
			}
			return tx.DeleteNode(node)
		}); err != nil {
			t.Fatal(err)
		}
		bundle.Manifest.Version = "2.0.0"
		if _, err := f.service.install(f.ctx, bundle, "", old.Source, &old); !errors.Is(err, ErrTargetMissing) {
			t.Fatalf("ordinary source update repaired a missing pool: %v", err)
		}
		next := old
		next.Digest = bundleDigest(bundle)
		next.Manifest, err = sqltype.EncodeJSON(bundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		stage, err := f.service.stage(next, bundle, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.publishFiles(stage, next.Name); err != nil {
			t.Fatal(err)
		}
		if err := f.service.recoverPackages(f.ctx); err != nil {
			t.Fatal(err)
		}
		retained, err := f.store.PluginPackage(f.ctx, old.Name)
		if err != nil || retained.Digest != old.Digest || retained.PoolNodeID != old.PoolNodeID {
			t.Fatal(retained, err)
		}
		if _, err := f.workspace.Read(fixtureAdmin(t), model.WorkspaceTarget{Path: model.PluginPoolPath(old.Name)}); !errors.Is(missingTarget(err), ErrTargetMissing) {
			t.Fatalf("recovery created a pool for an update: %v", err)
		}
	})
}
