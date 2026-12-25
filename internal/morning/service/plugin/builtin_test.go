package plugin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestInstalledFunctionDispatchSurfaces(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		fixture := setup(t, handle)
		bundle := todoBundle()
		private := bundle.Manifest.Tools["add"]
		private.AgentVisible = new(false)
		bundle.Manifest.Tools["hidden"] = private
		install(t, fixture, bundle)
		for _, name := range []string{"local-todo.add", "local-todo.hidden"} {
			input := raw(t, map[string]any{"name": name, "args": map[string]string{"text": "observable result"}})
			wrapper, err := fixture.registry.Resolve("call", "call", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			target, args, err := fixture.catalog.ResolveCall(fixture.ctx, wrapper, input)
			if name == "local-todo.hidden" {
				if !errors.Is(err, errors.ErrNotFound) {
					t.Fatalf("action-only function resolved through call: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if output, err := fixture.catalog.Execute(fixture.ctx, target, args); err != nil || output != `{"text":"observable result"}` {
					t.Fatalf("call: %s %v", output, err)
				}
				denied := morningtool.WithCallGuard(fixture.ctx, func(context.Context, string, bool) error { return errors.ErrPermissionDenied })
				if _, err := fixture.catalog.Execute(denied, target, args); !errors.Is(err, errors.ErrPermissionDenied) {
					t.Fatalf("resolved call skipped current authority: %v", err)
				}
			}
			output, err := fixture.catalog.Call(fixture.ctx, "execute", "", raw(t, map[string]any{"code": `export default input => morning.call(input.name,input.args)`, "input": input}))
			if name == "local-todo.hidden" && !errors.Is(err, errors.ErrNotFound) || name == "local-todo.add" && (err != nil || !strings.Contains(output, `"text":"observable result"`)) {
				t.Fatalf("script dispatch of %s: %s %v", name, output, err)
			}
			if _, err := fixture.catalog.Call(fixture.ctx, "execute", "", raw(t, map[string]any{"code": `export default input => morning.call("call",input)`, "input": input})); !errors.Is(err, errors.ErrPermissionDenied) || !strings.Contains(err.Error(), "concrete capability") {
				t.Fatalf("script wrapper of %s: %v", name, err)
			}
		}
		hits, err := fixture.catalog.Search(fixture.ctx, model.ToolQuery{Q: "local-todo.add"})
		if err != nil || !slices.ContainsFunc(hits.Items, func(item model.CatalogTool) bool { return item.Name == "local-todo.add" && !item.Builtin }) {
			t.Fatalf("ordinary function discovery: %+v %v", hits, err)
		}
		if _, err := fixture.catalog.Resolve(fixture.ctx, "local-todo.add"); err != nil {
			t.Fatal(err)
		}
	})
}

func builtinTestFS(t *testing.T, version, docText, tag string, extraTemplate bool) fstest.MapFS {
	t.Helper()
	b := tableBundle()
	b.Manifest.Name = "builtin-notes"
	b.Manifest.Version = version
	b.Manifest.Description = "Built-in notes " + version
	b.Manifest.UI = &model.PluginUI{
		Pages:  []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Built-in Notes"}},
		Server: &model.PluginUIServer{Entry: "server.js", Handlers: map[string]model.PluginUIServerHandler{"add": {ReadOnly: false}}},
	}
	b.Files["server.js"] = []byte(`export function add(input) { return { text: input.text }; }`)
	b.Files["README.md"] = []byte(docText)
	b.Files["index.html"] = []byte("<h1>builtin " + version + "</h1>")
	b.Files["add.js"] = []byte(`export default input => {const r = morning.call("table.upsert",{table:"/Plugins/builtin-notes/items.data",requestID:input.requestID,rows:[{text:input.text}]}); return {version:"` + tag + `",receipt:r}}`)
	if extraTemplate {
		b.Manifest.Templates = append(b.Manifest.Templates, "extra.data")
		b.Files["extra.data"] = []byte(`{"name":"Extra","fields":[{"name":"title","kind":"text","primary":true}]}`)
	}
	files := fstest.MapFS{
		"builtin-notes/plugin.json": {Data: raw(t, b.Manifest)},
	}
	for name, data := range b.Files {
		files["builtin-notes/"+name] = &fstest.MapFile{Data: data}
	}
	return files
}

func TestBuiltinLifecycleRestartUpgradeAndProtection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		v1FS := builtinTestFS(t, "1.0.0", "alpha builtin searchable guide", "v1", false)
		f.service.SetBuiltinFS(v1FS)
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}

		row, err := f.service.packageRow(f.ctx, "builtin-notes")
		if err != nil || !row.Builtin || !row.Enabled || row.Epoch != "builtin" {
			t.Fatalf("initial builtin row: %+v %v", row, err)
		}
		listed, err := f.service.List(f.ctx)
		if err != nil || !slices.ContainsFunc(listed, func(item model.PluginSummary) bool {
			return item.Name == "builtin-notes" && item.Builtin && item.Enabled
		}) {
			t.Fatalf("initial action catalog: %+v %v", listed, err)
		}
		decls, err := f.service.CatalogDeclarations(f.ctx, false)
		if err != nil || !slices.ContainsFunc(decls, func(item model.CatalogTool) bool { return item.Name == "builtin-notes.add" && item.Builtin }) {
			t.Fatalf("initial catalog declarations: %+v %v", decls, err)
		}
		sctx := searchContext(f)
		if got := pluginSearch(t, f, sctx, "alpha builtin searchable", 20); len(got.Items) == 0 {
			t.Fatalf("initial builtin search missing: %+v", got)
		}
		out, err := f.catalog.Call(f.ctx, "builtin-notes.add", "", raw(t, map[string]string{"text": "keep-row", "requestID": uuid.NewV7().String()}))
		if err != nil || !strings.Contains(out, `"version":"v1"`) {
			t.Fatalf("initial builtin call: %s %v", out, err)
		}
		snap, err := f.service.Accept(f.ctx, "builtin-notes.add", raw(t, map[string]string{"text": "stale-call", "requestID": uuid.NewV7().String()}))
		if err != nil {
			t.Fatal(err)
		}
		digest := viewDigest(t, f, "builtin-notes")
		queuedInput, err := sqltype.EncodeJSON(model.MessageInput{
			ID:        "msg-queued",
			ChannelID: "ch_test",
			SessionID: "sess-1",
			Installed: &model.PluginInvocation{Snapshot: snap, Subject: auth.LocalAdmin},
		})
		if err != nil {
			t.Fatal(err)
		}
		queued := model.EventExecution{
			Sequence:     1,
			AutomationID: base.NewTaskID(),
			ChannelID:    "ch_test",
			SessionID:    "sess-1",
			MessageID:    "msg-queued",
			Coalesce:     "none",
			Status:       "queued",
			Input:        queuedInput,
			UpdatedAt:    sqltype.NormalizeTime(time.Now()),
		}
		if err := handle.Write().Create(&queued).Error; err != nil {
			t.Fatal(err)
		}

		if err := f.service.SetEnabled(f.ctx, "builtin-notes", false); err != nil {
			t.Fatalf("disable builtin: %v", err)
		}
		disabledRow, err := f.service.packageRow(f.ctx, "builtin-notes")
		if err != nil || !disabledRow.Builtin || disabledRow.Enabled || disabledRow.Epoch == "builtin" || disabledRow.Epoch == "" {
			t.Fatalf("disabled builtin row: %+v %v", disabledRow, err)
		}
		if _, err := f.service.ViewDocument(f.ctx, "builtin-notes", "main", digest, ""); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("disabled builtin served its view: %v", err)
		}
		if listed, err := f.service.List(f.ctx); err != nil || slices.ContainsFunc(listed, func(item model.PluginSummary) bool { return item.Name == "builtin-notes" }) {
			t.Fatalf("disabled builtin in List: %+v %v", listed, err)
		}
		if decls, err := f.service.CatalogDeclarations(f.ctx, false); err != nil || slices.ContainsFunc(decls, func(item model.CatalogTool) bool { return item.Source == "builtin-notes" }) {
			t.Fatalf("disabled builtin in CatalogDeclarations: %+v %v", decls, err)
		}
		if got := pluginSearch(t, f, sctx, "alpha builtin searchable", 20); len(got.Items) != 0 {
			t.Fatalf("disabled builtin still searchable: %+v", got)
		}
		managed, err := f.service.ManagementList(f.ctx)
		if err != nil || !slices.ContainsFunc(managed, func(item model.PluginSummary) bool {
			return item.Name == "builtin-notes" && item.Builtin && !item.Enabled && item.Version == "1.0.0"
		}) {
			t.Fatalf("disabled builtin in ManagementList: %+v %v", managed, err)
		}
		var updatedExec model.EventExecution
		if err := handle.Read().Where("sequence = ? AND automation_id = ?", queued.Sequence, queued.AutomationID).First(&updatedExec).Error; err != nil {
			t.Fatal(err)
		}
		if updatedExec.Status != "canceled" || updatedExec.Reason != "plugin_disabled" {
			t.Fatalf("queued work not canceled on builtin disable: %+v", updatedExec)
		}
		if tableRows := rows(t, f, "/Plugins/builtin-notes/items.data"); len(tableRows.Items) != 1 {
			t.Fatalf("business table rows lost after disable: %+v", tableRows)
		}

		restarted := New(f.store, f.catalog, f.runtime, f.workspace, t.TempDir())
		t.Cleanup(restarted.Close)
		restarted.SetBuiltinFS(v1FS)
		if err := restarted.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}
		afterRestart, err := restarted.packageRow(f.ctx, "builtin-notes")
		if err != nil || !afterRestart.Builtin || afterRestart.Enabled || afterRestart.Epoch != disabledRow.Epoch {
			t.Fatalf("builtin state not preserved across restart: %+v %v", afterRestart, err)
		}
		if got := pluginSearch(t, f, sctx, "alpha builtin searchable", 20); len(got.Items) != 0 {
			t.Fatalf("restarted disabled builtin re-indexed: %+v", got)
		}

		if err := handle.Write().Model(&model.PluginPackage{}).Where("name = ?", "builtin-notes").Updates(map[string]any{
			"dev_directory":   "/tmp/hijack-attempt",
			"source_spec":     "github:evil/hijack",
			"source_revision": "deadbeef",
		}).Error; err != nil {
			t.Fatal(err)
		}

		v2FS := builtinTestFS(t, "2.0.0", "beta v2 upgraded builtin guide", "v2", true)
		upgraded := New(f.store, f.catalog, f.runtime, f.workspace, t.TempDir())
		t.Cleanup(upgraded.Close)
		upgraded.SetBuiltinFS(v2FS)
		f.catalog.SetInstalledFunctions(upgraded)
		if err := upgraded.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}
		upgradedRow, err := upgraded.packageRow(f.ctx, "builtin-notes")
		if err != nil || !upgradedRow.Builtin || upgradedRow.Enabled || upgradedRow.Epoch != disabledRow.Epoch || upgradedRow.DevDirectory != "" || upgradedRow.Source.Spec != "" {
			t.Fatalf("upgraded disabled builtin row: %+v %v", upgradedRow, err)
		}
		upgradedManaged, err := upgraded.ManagementList(f.ctx)
		if err != nil || !slices.ContainsFunc(upgradedManaged, func(item model.PluginSummary) bool {
			return item.Name == "builtin-notes" && item.Builtin && !item.Enabled && item.Version == "2.0.0" && item.Source == nil
		}) {
			t.Fatalf("upgraded disabled builtin ManagementList: %+v %v", upgradedManaged, err)
		}
		docs, err := upgraded.Documents(f.ctx, "builtin-notes")
		if err != nil || !slices.ContainsFunc(docs, func(d model.PluginDocument) bool {
			return d.Path == "README.md" && strings.Contains(d.Content, "beta v2 upgraded")
		}) {
			t.Fatalf("upgraded builtin docs did not use embedded FS: %+v %v", docs, err)
		}

		if err := upgraded.SetEnabled(f.ctx, "builtin-notes", true); err != nil {
			t.Fatalf("re-enable upgraded builtin: %v", err)
		}
		reenabledRow, err := upgraded.packageRow(f.ctx, "builtin-notes")
		if err != nil || !reenabledRow.Builtin || !reenabledRow.Enabled || reenabledRow.Epoch == "builtin" || reenabledRow.Epoch == disabledRow.Epoch {
			t.Fatalf("re-enabled builtin row epoch: %+v (disabled=%s) %v", reenabledRow, disabledRow.Epoch, err)
		}
		if got := pluginSearch(t, f, sctx, "beta v2 upgraded", 20); len(got.Items) == 0 {
			t.Fatalf("re-enabled upgraded builtin not searchable: %+v", got)
		}
		outV2, err := f.catalog.Call(f.ctx, "builtin-notes.add", "", raw(t, map[string]string{"text": "second-row", "requestID": uuid.NewV7().String()}))
		if err != nil || !strings.Contains(outV2, `"version":"v2"`) {
			t.Fatalf("re-enabled upgraded builtin did not execute v2 code: %s %v", outV2, err)
		}
		if tableRows := rows(t, f, "/Plugins/builtin-notes/items.data"); len(tableRows.Items) != 2 {
			t.Fatalf("existing table rows not preserved on re-enable: %+v", tableRows)
		}
		if extraRows := rows(t, f, "/Plugins/builtin-notes/extra.data"); len(extraRows.Items) != 0 {
			t.Fatalf("v2 template table check: %+v", extraRows)
		}
		if _, err := upgraded.Run(f.ctx, snap, nil); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("stale pre-disable snapshot succeeded after re-enable: %v", err)
		}
		cfg, err := sqltype.EncodeJSON(model.RunConfig{Plugin: &snap, Subject: auth.LocalAdmin})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.AdmitAssignment(f.ctx, model.RunAssignment{ID: base.NewRunID(), Lane: "fixture", Subject: auth.LocalAdmin, Config: cfg}, upgraded.BindDestinations); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("stale pre-disable snapshot passed BindDestinations: %v", err)
		}

		if err := upgraded.Uninstall(f.ctx, "builtin-notes"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("Uninstall builtin expected ErrPermissionDenied, got: %v", err)
		}
		sameNameBundle := todoBundle()
		sameNameBundle.Manifest.Name = "builtin-notes"
		if _, err := upgraded.Install(f.ctx, sameNameBundle, ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("Install overriding builtin expected ErrPermissionDenied, got: %v", err)
		}
		devDir := t.TempDir()
		sourceFixtureDirectory(t, devDir, sameNameBundle)
		if _, err := upgraded.Install(f.ctx, model.PluginBundle{}, devDir); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("dev mount overriding builtin expected ErrPermissionDenied, got: %v", err)
		}
		if _, err := upgraded.InstallSource(f.ctx, devDir); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("InstallSource overriding builtin expected ErrPermissionDenied, got: %v", err)
		}
		if err := upgraded.ApplyUpdates(f.ctx, []string{"builtin-notes"}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ApplyUpdates on builtin expected ErrPermissionDenied, got: %v", err)
		}
	})
}

func TestBuiltinDiscoveryFaultIsolation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		healthy := todoBundle()
		healthy.Manifest.Name = "builtin-healthy"
		healthy.Manifest.Docs = []string{"README.md"}
		healthy.Files["README.md"] = []byte("healthy isolated builtin guide")
		brokenScript := todoBundle()
		brokenScript.Manifest.Name = "builtin-badscript"
		brokenScript.Files["add.js"] = []byte(`import x from "lodash"; export default () => x`)

		mixedFS := fstest.MapFS{
			"builtin-badjson/plugin.json":   {Data: []byte(`{not valid json`)},
			"builtin-badscript/plugin.json": {Data: raw(t, brokenScript.Manifest)},
			"builtin-badscript/add.js":      {Data: brokenScript.Files["add.js"]},
			"builtin-healthy/plugin.json":   {Data: raw(t, healthy.Manifest)},
			"builtin-healthy/add.js":        {Data: healthy.Files["add.js"]},
			"builtin-healthy/README.md":     {Data: healthy.Files["README.md"]},
		}
		var logs bytes.Buffer
		logger := zerolog.New(&logs)
		logCtx := logger.WithContext(f.ctx)
		f.service.SetBuiltinFS(mixedFS)
		if err := f.service.Initialize(logCtx); err != nil {
			t.Fatalf("Initialize blocked by corrupt builtin: %v", err)
		}
		logText := logs.String()
		for _, broken := range []string{"builtin-badjson", "builtin-badscript"} {
			if !strings.Contains(logText, broken) {
				t.Fatalf("expected structured warning log for %s, got: %s", broken, logText)
			}
		}
		out, err := f.catalog.Call(f.ctx, "builtin-healthy.add", "", jsontext.Value(`{"text":"works"}`))
		if err != nil || out != `{"text":"works"}` {
			t.Fatalf("healthy builtin failed after isolating corrupt siblings: %s %v", out, err)
		}
		install(t, f, todoBundle())
		thirdOut, err := f.catalog.Call(f.ctx, "local-todo.add", "", jsontext.Value(`{"text":"third-party"}`))
		if err != nil || thirdOut != `{"text":"third-party"}` {
			t.Fatalf("third-party plugin failed alongside corrupt builtin: %s %v", thirdOut, err)
		}

		dottedBuiltin := todoBundle()
		dottedBuiltin.Manifest.Name = "dup.pkg"
		dottedBuiltin.Manifest.Tools = map[string]model.PluginTool{"run": dottedBuiltin.Manifest.Tools["add"]}
		validBuiltin := todoBundle()
		validBuiltin.Manifest.Name = "dup"
		validBuiltin.Manifest.Tools = map[string]model.PluginTool{"pkg.run": validBuiltin.Manifest.Tools["add"]}
		dottedFS := fstest.MapFS{
			"dup.pkg/plugin.json": {Data: raw(t, dottedBuiltin.Manifest)},
			"dup.pkg/add.js":      {Data: dottedBuiltin.Files["add.js"]},
			"dup/plugin.json":     {Data: raw(t, validBuiltin.Manifest)},
			"dup/add.js":          {Data: validBuiltin.Files["add.js"]},
		}
		dottedSvc := New(f.store, f.catalog, f.runtime, f.workspace, t.TempDir())
		t.Cleanup(dottedSvc.Close)
		dottedSvc.SetBuiltinFS(dottedFS)
		if err := dottedSvc.Initialize(f.ctx); err != nil {
			t.Fatalf("dotted builtin should be isolated while healthy sibling initializes: %v", err)
		}
		if pkg, fn, err := dottedSvc.functionOwner(f.ctx, functionEntry{name: "dup.pkg.run", surface: catalogSurface}); err != nil || pkg != "dup" || fn != "pkg.run" {
			t.Fatalf("first-dot split functionOwner(dup.pkg.run) = (%q, %q, %v), want (dup, pkg.run, nil)", pkg, fn, err)
		}

		mismatchFS := fstest.MapFS{
			"wrong-dir/plugin.json": {Data: raw(t, healthy.Manifest)},
			"wrong-dir/add.js":      {Data: healthy.Files["add.js"]},
			"wrong-dir/README.md":   {Data: healthy.Files["README.md"]},
		}
		mismatchSvc := New(f.store, f.catalog, f.runtime, f.workspace, t.TempDir())
		t.Cleanup(mismatchSvc.Close)
		mismatchSvc.SetBuiltinFS(mismatchFS)
		if err := mismatchSvc.Initialize(f.ctx); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("embedded directory/name mismatch should deterministically fail with ErrConflict, got: %v", err)
		}
	})
}

func TestBuiltinCorruptReservedNameProtection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		healthy := todoBundle()
		healthy.Manifest.Name = "builtin-healthy"
		corruptNoRowFS := fstest.MapFS{
			"builtin-badjson/plugin.json": {Data: []byte(`{corrupt`)},
			"builtin-healthy/plugin.json": {Data: raw(t, healthy.Manifest)},
			"builtin-healthy/add.js":      {Data: healthy.Files["add.js"]},
		}
		f.service.SetBuiltinFS(corruptNoRowFS)
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatalf("Initialize failed on corrupt builtin: %v", err)
		}
		assertProtected := func(svc *Service, name string) {
			t.Helper()
			if err := svc.Uninstall(f.ctx, name); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("Uninstall(%s) expected ErrPermissionDenied, got %v", name, err)
			}
			ext := todoBundle()
			ext.Manifest.Name = name
			if _, err := svc.Install(f.ctx, ext, ""); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("Install(%s) expected ErrPermissionDenied, got %v", name, err)
			}
			dir := t.TempDir()
			sourceFixtureDirectory(t, dir, ext)
			if _, err := svc.Install(f.ctx, model.PluginBundle{}, dir); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("MountDev(%s) expected ErrPermissionDenied, got %v", name, err)
			}
			if _, err := svc.InstallSource(f.ctx, dir); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("InstallSource(%s) expected ErrPermissionDenied, got %v", name, err)
			}
			if err := svc.ApplyUpdates(f.ctx, []string{name}); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("ApplyUpdates(%s) expected ErrPermissionDenied, got %v", name, err)
			}
			if _, err := svc.packageRow(f.ctx, name); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("packageRow(%s) expected ErrNotFound, got %v", name, err)
			}
			if listed, err := svc.List(f.ctx); err != nil || slices.ContainsFunc(listed, func(item model.PluginSummary) bool { return item.Name == name }) {
				t.Fatalf("corrupt builtin %s appeared in List: %+v %v", name, listed, err)
			}
			if managed, err := svc.ManagementList(f.ctx); err != nil || slices.ContainsFunc(managed, func(item model.PluginSummary) bool { return item.Name == name }) {
				t.Fatalf("corrupt builtin %s appeared in ManagementList: %+v %v", name, managed, err)
			}
		}
		assertProtected(f.service, "builtin-badjson")

		v1FS := builtinTestFS(t, "1.0.0", "legacy builtin searchable doc", "v1", false)
		v1FS["builtin-healthy/plugin.json"] = &fstest.MapFile{Data: raw(t, healthy.Manifest)}
		v1FS["builtin-healthy/add.js"] = &fstest.MapFile{Data: healthy.Files["add.js"]}
		f.service.SetBuiltinFS(v1FS)
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, "builtin-notes", false); err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, "builtin-notes", true); err != nil {
			t.Fatal(err)
		}
		snap, err := f.service.Accept(f.ctx, "builtin-notes.add", raw(t, map[string]string{"text": "old", "requestID": uuid.NewV7().String()}))
		if err != nil {
			t.Fatal(err)
		}

		corruptWithRowFS := fstest.MapFS{
			"builtin-notes/plugin.json":   {Data: []byte(`{corrupt v2`)},
			"builtin-healthy/plugin.json": {Data: raw(t, healthy.Manifest)},
			"builtin-healthy/add.js":      {Data: healthy.Files["add.js"]},
		}
		restarted := New(f.store, f.catalog, f.runtime, f.workspace, t.TempDir())
		t.Cleanup(restarted.Close)
		restarted.SetBuiltinFS(corruptWithRowFS)
		f.catalog.SetInstalledFunctions(restarted)
		if err := restarted.Initialize(f.ctx); err != nil {
			t.Fatalf("Initialize failed on corrupt v2 with legacy row: %v", err)
		}
		assertProtected(restarted, "builtin-notes")
		if _, err := f.catalog.Call(f.ctx, "builtin-notes.add", "", raw(t, map[string]string{"text": "should-fail", "requestID": uuid.NewV7().String()})); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("corrupt builtin fell back to legacy DB row on Call: %v", err)
		}
		if got := pluginSearch(t, f, searchContext(f), "legacy builtin searchable", 20); len(got.Items) != 0 {
			t.Fatalf("corrupt builtin retained stale search hits: %+v", got)
		}
		cfg, err := sqltype.EncodeJSON(model.RunConfig{Plugin: &snap, Subject: auth.LocalAdmin})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.AdmitAssignment(f.ctx, model.RunAssignment{ID: base.NewRunID(), Lane: "fixture", Subject: auth.LocalAdmin, Config: cfg}, restarted.BindDestinations); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("corrupt builtin fell back to legacy DB row in BindDestinations: %v", err)
		}
		if out, err := f.catalog.Call(f.ctx, "builtin-healthy.add", "", jsontext.Value(`{"text":"still-ok"}`)); err != nil || out != `{"text":"still-ok"}` {
			t.Fatalf("healthy sibling broken: %s %v", out, err)
		}
	})
}

func TestBuiltinDisabledUpgradePreservesStateAndRefreshesManifest(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		makeBuiltin := func(version, fnName string) fstest.MapFS {
			b := todoBundle()
			b.Manifest.Name = "notes-editor"
			b.Manifest.Version = version
			fn := b.Manifest.Tools["add"]
			b.Manifest.Tools = map[string]model.PluginTool{fnName: fn}
			return fstest.MapFS{
				"notes-editor/plugin.json": {Data: raw(t, b.Manifest)},
				"notes-editor/add.js":      {Data: b.Files["add.js"]},
			}
		}
		f.service.SetBuiltinFS(makeBuiltin("1.0.0", "add"))
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, "notes-editor", false); err != nil {
			t.Fatal(err)
		}

		upgraded := New(f.store, f.catalog, f.runtime, f.workspace, t.TempDir())
		t.Cleanup(upgraded.Close)
		upgraded.SetBuiltinFS(makeBuiltin("2.0.0", "write"))
		f.catalog.SetInstalledFunctions(upgraded)
		if err := upgraded.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}
		row, err := upgraded.packageRow(f.ctx, "notes-editor")
		if err != nil || row.Enabled {
			t.Fatalf("upgraded disabled builtin should stay disabled: %+v %v", row, err)
		}
		manifest, err := row.Manifest.Decode[model.PluginManifest]()
		if err != nil || manifest.Version != "2.0.0" || manifest.Tools["write"].Script == "" {
			t.Fatalf("upgraded disabled builtin manifest = %+v %v", manifest, err)
		}
	})
}

func TestBuiltinBrokenTemplateIsolatedOnInitialize(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		broken := tableBundle()
		broken.Manifest.Name = "a-broken"
		broken.Files["items.data"] = []byte(`{"name":"Items","fields":"not-an-array"}`)
		healthy := tableBundle()
		healthy.Manifest.Name = "z-healthy"
		healthy.Files["add.js"] = []byte(`export default input => morning.call("table.upsert",{table:"/Plugins/z-healthy/items.data",requestID:input.requestID,rows:[{text:input.text}]})`)

		mixedFS := fstest.MapFS{
			"a-broken/plugin.json":  {Data: raw(t, broken.Manifest)},
			"a-broken/add.js":       {Data: broken.Files["add.js"]},
			"a-broken/items.data":   {Data: broken.Files["items.data"]},
			"a-broken/README.md":    {Data: broken.Files["README.md"]},
			"z-healthy/plugin.json": {Data: raw(t, healthy.Manifest)},
			"z-healthy/add.js":      {Data: healthy.Files["add.js"]},
			"z-healthy/items.data":  {Data: healthy.Files["items.data"]},
			"z-healthy/README.md":   {Data: healthy.Files["README.md"]},
		}
		var logs bytes.Buffer
		logCtx := zerolog.New(&logs).WithContext(f.ctx)
		f.service.SetBuiltinFS(mixedFS)
		if err := f.service.Initialize(logCtx); err != nil {
			t.Fatalf("Initialize aborted by broken builtin template: %v", err)
		}
		if !strings.Contains(logs.String(), "a-broken") {
			t.Fatalf("expected warning log for broken template builtin, got: %s", logs.String())
		}
		if listed, err := f.service.List(f.ctx); err != nil || slices.ContainsFunc(listed, func(item model.PluginSummary) bool { return item.Name == "a-broken" }) || !slices.ContainsFunc(listed, func(item model.PluginSummary) bool { return item.Name == "z-healthy" }) {
			t.Fatalf("List after template isolation: %+v %v", listed, err)
		}
		if managed, err := f.service.ManagementList(f.ctx); err != nil || slices.ContainsFunc(managed, func(item model.PluginSummary) bool { return item.Name == "a-broken" }) {
			t.Fatalf("broken template builtin appeared in ManagementList: %+v %v", managed, err)
		}
		if _, err := f.workspace.Read(searchContext(f), model.WorkspaceTarget{Path: "/Plugins/a-broken"}); err == nil {
			t.Fatal("broken template builtin left half-published workspace directory /Plugins/a-broken")
		}
		if err := f.service.Uninstall(f.ctx, "a-broken"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("quarantined template builtin lost Uninstall protection: %v", err)
		}
		ext := todoBundle()
		ext.Manifest.Name = "a-broken"
		if _, err := f.service.Install(f.ctx, ext, ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("quarantined template builtin lost Install protection: %v", err)
		}
		out, err := f.catalog.Call(f.ctx, "z-healthy.add", "", raw(t, map[string]string{"text": "ok-row", "requestID": uuid.NewV7().String()}))
		if err != nil || !strings.Contains(out, `"status":"committed"`) {
			t.Fatalf("healthy builtin failed after sibling template isolation: %s %v", out, err)
		}
		if tableRows := rows(t, f, "/Plugins/z-healthy/items.data"); len(tableRows.Items) != 1 {
			t.Fatalf("healthy builtin table rows: %+v", tableRows)
		}

		canceledCtx, cancel := context.WithCancel(f.ctx)
		cancel()
		canceledSvc := New(f.store, f.catalog, f.runtime, f.workspace, t.TempDir())
		t.Cleanup(canceledSvc.Close)
		canceledSvc.SetBuiltinFS(mixedFS)
		if err := canceledSvc.Initialize(canceledCtx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled context should not be swallowed by Initialize, got: %v", err)
		}
	})
}

func TestBuiltinWithoutTemplatesSkipsRootPoolAndExecutes(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		noTpl := todoBundle()
		noTpl.Manifest.Name = "builtin-notpl"
		noTpl.Manifest.Templates = nil
		noTpl.Manifest.Docs = []string{"README.md"}
		noTpl.Files["README.md"] = []byte("template-less builtin searchable doc")
		addFn := noTpl.Manifest.Tools["add"]
		noTpl.Manifest.Tools["add"] = addFn
		noTpl.Manifest.Tools["export"] = model.PluginTool{
			Description:  "Function requiring host outputDir in chat",
			Script:       "add.js",
			ReadOnly:     false,
			Parameters:   map[string]string{"out": "outputDir"},
			InputSchema:  jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}}}`),
			OutputSchema: jsontext.Value(`{"type":"object"}`),
		}

		withTpl := tableBundle()
		withTpl.Manifest.Name = "builtin-withtpl"
		withTpl.Files["add.js"] = []byte(`export default input => morning.call("table.upsert",{table:"/Plugins/builtin-withtpl/items.data",requestID:input.requestID,rows:[{text:input.text}]})`)

		fsMap := fstest.MapFS{
			"builtin-notpl/plugin.json":   {Data: raw(t, noTpl.Manifest)},
			"builtin-notpl/add.js":        {Data: noTpl.Files["add.js"]},
			"builtin-notpl/README.md":     {Data: noTpl.Files["README.md"]},
			"builtin-withtpl/plugin.json": {Data: raw(t, withTpl.Manifest)},
			"builtin-withtpl/add.js":      {Data: withTpl.Files["add.js"]},
			"builtin-withtpl/items.data":  {Data: withTpl.Files["items.data"]},
			"builtin-withtpl/README.md":   {Data: withTpl.Files["README.md"]},
		}
		f.service.SetBuiltinFS(fsMap)
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}

		admin := searchContext(f)
		if _, err := f.workspace.Read(admin, model.WorkspaceTarget{Path: "/Plugins/builtin-notpl"}); err == nil {
			t.Fatal("template-less builtin polluted root with /builtin-notpl directory")
		}
		row, err := f.service.packageRow(f.ctx, "builtin-notpl")
		if err != nil || !row.Builtin || !row.Enabled || row.PoolNodeID != "" {
			t.Fatalf("template-less builtin row = %+v %v, want empty PoolNodeID", row, err)
		}
		if got := pluginSearch(t, f, admin, "template-less builtin searchable", 20); len(got.Items) == 0 {
			t.Fatalf("template-less builtin doc not indexed: %+v", got)
		}

		out, err := f.catalog.Call(f.ctx, "builtin-notpl.add", "", jsontext.Value(`{"text":"hello"}`))
		if err != nil || out != `{"text":"hello"}` {
			t.Fatalf("catalog call without pool failed: %s %v", out, err)
		}
		bound, err := f.service.BindAction(f.ctx, "builtin-notpl.add", jsontext.Value(`{"text":"scheduled"}`))
		if err != nil {
			t.Fatalf("BindAction without pool failed: %v", err)
		}
		accepted, err := f.service.AcceptAction(f.ctx, "builtin-notpl.add", jsontext.Value(`{"text":"scheduled"}`), bound.ActionBindings())
		if err != nil {
			t.Fatalf("AcceptAction without pool failed: %v", err)
		}
		if err := f.service.Check(f.ctx, accepted); err != nil {
			t.Fatalf("Check without pool failed: %v", err)
		}
		cfg, err := sqltype.EncodeJSON(model.RunConfig{Plugin: &accepted, Subject: auth.LocalAdmin})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.AdmitAssignment(f.ctx, model.RunAssignment{ID: base.NewRunID(), Lane: "notpl-lane", Subject: auth.LocalAdmin, Config: cfg}, f.service.BindDestinations); err != nil {
			t.Fatalf("BindDestinations without pool failed: %v", err)
		}
		runRes, err := f.service.Run(f.ctx, accepted, nil)
		if err != nil || string(runRes.Output) != `{"text":"scheduled"}` {
			t.Fatalf("Run without pool failed: %s %v", runRes.Output, err)
		}

		chatCtx := morningtool.WithAccess(f.ctx, morningtool.Access{Subject: auth.LocalAdmin, ChatSessionID: "chat-session-1"})
		if _, err := f.service.Accept(chatCtx, "builtin-notpl.export", jsontext.Value(`{"text":"need-dir"}`)); !errors.Is(err, ErrTargetMissing) {
			t.Fatalf("chat outputDir without pool should fail with ErrTargetMissing, got: %v", err)
		}

		if err := f.service.SetEnabled(f.ctx, "builtin-notpl", false); err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, "builtin-notpl", true); err != nil {
			t.Fatal(err)
		}
		if _, err := f.workspace.Read(admin, model.WorkspaceTarget{Path: "/Plugins/builtin-notpl"}); err == nil {
			t.Fatal("re-enabling template-less builtin polluted root with /builtin-notpl directory")
		}
		outAfter, err := f.catalog.Call(f.ctx, "builtin-notpl.add", "", jsontext.Value(`{"text":"after-reenable"}`))
		if err != nil || outAfter != `{"text":"after-reenable"}` {
			t.Fatalf("catalog call after re-enable failed: %s %v", outAfter, err)
		}

		poolNode, err := f.workspace.Read(admin, model.WorkspaceTarget{Path: "/Plugins/builtin-withtpl"})
		if err != nil {
			t.Fatalf("builtin with templates missing pool directory: %v", err)
		}
		tableNode, err := f.workspace.Read(admin, model.WorkspaceTarget{Path: "/Plugins/builtin-withtpl/items.data"})
		if err != nil {
			t.Fatalf("builtin with templates missing template table: %v", err)
		}
		if _, _, err := f.workspace.EditField(admin, raw(t, "/Plugins/builtin-withtpl/items.data"), "dropTable", map[string]jsontext.Value{}, map[string]jsontext.Value{
			"ifDefinitionETag": raw(t, tableNode.Definition.DefinitionETag),
			"ifTableMatch":     raw(t, tableNode.ETag),
			"force":            jsontext.Value("true"),
		}, uuid.NewV7().String()); err != nil {
			t.Fatalf("drop template table: %v", err)
		}
		poolNode, err = f.workspace.Read(admin, model.WorkspaceTarget{Path: "/Plugins/builtin-withtpl"})
		if err != nil {
			t.Fatal(err)
		}
		if res, err := f.workspace.ApplyPatch(admin, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Delete Directory: /Plugins/builtin-withtpl\n*** If Match: "+poolNode.ETag+"\n*** End Patch"); err != nil || res.Status != "committed" {
			t.Fatalf("delete pool dir: %+v %v", res, err)
		}
		if _, err := f.service.Accept(f.ctx, "builtin-withtpl.add", raw(t, map[string]string{"text": "x", "requestID": uuid.NewV7().String()})); !errors.Is(err, ErrTargetMissing) {
			t.Fatalf("builtin with templates after pool deletion expected ErrTargetMissing, got: %v", err)
		}
	})
}
