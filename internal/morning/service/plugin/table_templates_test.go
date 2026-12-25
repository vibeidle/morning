package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"strings"
	"testing"
	"uuid"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMessageFunctionIdempotency(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"same_message", "retry", "user_row"} {
		t.Run(scenario, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
				testMessageFunction(t, handle, scenario)
			})
		})
	}
}

func testMessageFunction(t *testing.T, handle *database.Handle, scenario string) {
	const table = "/Plugins/local-todo/items.data"
	const alreadyAdded = `{"ignored":true,"reason":"already added"}`
	ref := model.MessageRef{ChannelID: base.NewChannelID(), SessionID: "room", MessageID: "one"}
	sourcePrefix := "morning://channels/" + string(ref.ChannelID) + "/sessions/room/messages/"
	source := sourcePrefix + "one"
	get := agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "message.read", Name: "Read one message", Description: "Read the admitted message", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(_ context.Context, _ agenttool.ResolvedTool, args jsontext.Value) (string, error) {
		var got model.MessageRef
		if err := json.Unmarshal(args, &got); err != nil || got != ref {
			t.Fatalf("wrong message read: %s", args)
		}
		return `{"content":"/todo add One real task"}`, nil
	}}
	f := setup(t, handle, get)
	bundle, err := ReadDirectory("../../testdata/local-todo")
	if err != nil {
		t.Fatal(err)
	}
	install(t, f, bundle)
	accept := func() model.PluginSnapshot {
		snapshot, err := f.service.AcceptAction(f.ctx, "local-todo.on_message", jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	run := func(snapshot model.PluginSnapshot, invocation *model.InvocationInput) jsontext.Value {
		result, err := f.service.Run(f.ctx, snapshot, invocation)
		if err != nil {
			t.Fatalf("public handler: %s, %v", result.Output, err)
		}
		if err := result.Output.Canonicalize(); err != nil {
			t.Fatalf("invalid public handler output: %s, %v", result.Output, err)
		}
		return result.Output
	}
	invocation := &model.InvocationInput{MessageRef: &ref}
	if scenario == "user_row" {
		userRows := []map[string]string{
			{"Task": "User's existing task", "Status": "done", "Source message": source},
			{"Task": "Unrelated user task", "Status": "open", "Source message": sourcePrefix + "other"},
		}
		seed, err := f.workspace.Insert(fixtureAdmin(t), raw(t, table), raw(t, map[string]any{"rows": userRows}), "")
		if err != nil || seed.Status != "committed" {
			t.Fatalf("insert user rows: %+v, %v", seed, err)
		}
		before := rows(t, f, table).Items
		output := run(accept(), invocation)
		after := rows(t, f, table).Items
		if string(output) != alreadyAdded || !reflect.DeepEqual(after, before) {
			t.Fatalf("existing user rows: before %+v, after %+v, output %s; want unchanged rows and already added", before, after, output)
		}
		return
	}
	if scenario == "same_message" {
		if output := run(accept(), nil); string(output) != `{"ignored":true,"reason":"No source message"}` {
			t.Fatalf("no source message: %s", output)
		}
	}
	snapshot := accept()
	first := run(snapshot, invocation)
	var receipt model.WorkspaceWriteResult
	if err := json.Unmarshal(first, &receipt); err != nil || receipt.Status != "committed" {
		t.Fatalf("first execution: %s, %v", first, err)
	}
	if scenario == "retry" {
		output := run(snapshot, invocation)
		var replay model.WorkspaceWriteResult
		if err := json.Unmarshal(output, &replay); err != nil || !reflect.DeepEqual(replay, receipt) || replay.RequestID != snapshot.RequestID {
			t.Fatalf("retried execution: got %s (%v); want original receipt %s for %s", output, err, first, snapshot.RequestID)
		}
		if count := len(rows(t, f, table).Items); count != 1 {
			t.Fatalf("retried execution: got %d rows, want one", count)
		}
		return
	}
	second := run(accept(), invocation)
	page := rows(t, f, table)
	if len(page.Items) != 1 || string(second) != alreadyAdded {
		t.Fatalf("duplicate delivery: got %d rows and output %s; want one row and already added", len(page.Items), second)
	}
	row := page.Items[0]
	var inserted base.WorkspaceRowID
	for _, item := range receipt.Items {
		if item.RowID != "" {
			inserted = item.RowID
		}
	}
	values := namedCells(t, fixtureTable(t, f, table), row)
	want := map[string]any{"Task": "One real task", "Status": "open", "Source message": source}
	if row.RowID != inserted || !reflect.DeepEqual(values, want) {
		t.Fatalf("stored public todo: got %s %v, want inserted row %s %v", row.RowID, values, inserted, want)
	}
}

func TestTableTemplateSiblings(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		bundle := todoBundle()
		bundle.Manifest.Templates = []string{"tasks.data", "people.data"}
		bundle.Files["tasks.data"] = []byte(`{"name":"Tasks","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Done","kind":"checkbox"},{"name":"People","kind":"rel\u0061tion","config":{"table":{"template":"people.data"},"multiple":true}}],"initialView":{"name":"List","fieldOrder":["Done","Title","People"]}}`)
		bundle.Files["people.data"] = []byte(`{"name":"People","fields":[{"name":"Name","kind":"text","primary":true},{"name":"Priority","kind":"select","config":{"options":[{"name":"High"}]}},{"name":"Tasks","kind":"relation","config":{"table":{"template":"tasks.data"}}}]}`)
		ctx := auth.WithPrincipal(f.ctx, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		const poolPath = "/Plugins/local-todo"
		const userTable = "/tasks.data"
		created, err := f.workspace.CreateTable(ctx, jsontext.Value(`{"path":"/tasks.data","fields":[{"name":"Notes","kind":"text"}]}`), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("create neighboring user table: %+v %v", created, err)
		}
		user, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: userTable})
		if err != nil {
			t.Fatal(err)
		}
		result, err := f.workspace.Insert(ctx, raw(t, userTable), jsontext.Value(`{"rows":[{"Notes":"User-owned value"}]}`), "")
		if err != nil || result.Status != "committed" {
			t.Fatalf("insert neighboring user row: %+v %v", result, err)
		}
		userRows := rows(t, f, userTable)
		source := t.TempDir()
		sourceFixtureDirectory(t, source, bundle)
		if _, err := f.service.InstallSource(f.ctx, source); err != nil {
			t.Fatal(err)
		}
		if duplicate, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: "/data/local-todo"}); err == nil {
			t.Fatalf("install created an old-style pool %s (%s)", duplicate.Path, duplicate.Node.ID)
		}
		pool, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: poolPath})
		if err != nil {
			t.Fatalf("missing package folder at %s: %v", poolPath, err)
		}
		read := func(name string) model.TableRead {
			v, err := f.workspace.ReadTable(ctx, raw(t, poolPath+"/"+name+".data"))
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		tasks, people := read("tasks"), read("people")
		if tasks.Fields[2].Config.Table != people.ID || people.Fields[2].Config.Table != tasks.ID || tasks.Fields[2].ID.Validate() != nil || people.Fields[1].Config.Options[0].ID.Validate() != nil || tasks.DefaultView.View.Name != "List" || tasks.DefaultView.View.FieldOrder[0] != tasks.Fields[1].ID {
			t.Fatalf("unbound template: %+v %+v", tasks, people)
		}
		result, err = f.workspace.Insert(ctx, raw(t, tasks.ID), jsontext.Value(`{"rows":[{"Title":"Edited","Done":true}]}`), "")
		if err != nil || result.Status != "committed" {
			t.Fatal(result, err)
		}
		before := rows(t, f, "/Plugins/local-todo/tasks.data")
		tasks = read("tasks")
		assertUnchanged := func(stage string) {
			t.Helper()
			current, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: poolPath})
			if err != nil || current.Node.ID != pool.Node.ID {
				t.Fatalf("%s changed the pool: got %s, want %s (%v)", stage, current.Node.ID, pool.Node.ID, err)
			}
			if duplicate, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: "/data/local-todo"}); err == nil {
				t.Fatalf("%s created an old-style pool %s (%s)", stage, duplicate.Path, duplicate.Node.ID)
			}
			if !reflect.DeepEqual(tasks, read("tasks")) || !reflect.DeepEqual(people, read("people")) || !reflect.DeepEqual(before, rows(t, f, "/Plugins/local-todo/tasks.data")) {
				t.Fatalf("%s replaced template data, identities or default view", stage)
			}
			neighbor, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: userTable})
			if err != nil || neighbor.Node.ID != user.Node.ID || !reflect.DeepEqual(userRows, rows(t, f, userTable)) {
				t.Fatalf("%s changed the neighboring table: got %s, want %s (%v)", stage, neighbor.Node.ID, user.Node.ID, err)
			}
		}
		bundle.Manifest.Version = "2.0.0"
		sourceFixtureDirectory(t, source, bundle)
		updates, err := f.service.CheckUpdates(f.ctx)
		if err != nil || updates[bundle.Manifest.Name].State != "available" {
			t.Fatalf("expected tracked update: %+v %v", updates, err)
		}
		if err := f.service.ApplyUpdates(f.ctx, []string{bundle.Manifest.Name}); err != nil {
			t.Fatal(err)
		}
		assertUnchanged("update")
		if err := f.service.Uninstall(f.ctx, bundle.Manifest.Name); err != nil {
			t.Fatal(err)
		}
		install(t, f, bundle)
		assertUnchanged("reinstall")
		restarted := New(f.store, f.catalog, f.runtime, f.workspace, f.service.directory)
		restarted.SetAutoApprove(true)
		t.Cleanup(restarted.Close)
		for range 2 {
			if err := restarted.Initialize(ctx); err != nil {
				t.Fatal("normal package initialization:", err)
			}
		}
		assertUnchanged("initialization")
		bundle.Files["tasks.data"] = []byte(`{"name":"Bad update","fields":[{"name":"Name","kind":"text"}],"initialView":{"name":"Bad","hidden":["Absent"]}}`)
		if _, err := f.service.Install(f.ctx, bundle, ""); err == nil {
			t.Fatal("invalid view accepted because its template already exists")
		}
	})
}

func TestPluginInstallDoesNotReplacePackageNamesake(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		ctx := fixtureAdmin(t)
		var directory model.WorkspaceNode
		if err := f.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
			var err error
			if err := ensurePoolParent(tx); err != nil {
				return err
			}
			directory, err = tx.CreateNode("/Plugins/local-todo", "directory", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		bundle := todoBundle()
		bundle.Manifest.Templates = []string{"items.data"}
		bundle.Files["items.data"] = []byte(`{"name":"Items","fields":[{"name":"Notes","kind":"text"}]}`)
		if _, err := f.service.Install(f.ctx, bundle, ""); err == nil {
			t.Fatal("installation replaced a user-owned package folder")
		}
		current, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: "/Plugins/local-todo"})
		if err != nil || current.Node.ID != directory.ID {
			t.Fatalf("namesake changed after rejected install: %+v %v", current, err)
		}
		if children, err := f.workspace.List(ctx, model.WorkspaceTarget{Path: current.Path}, "", 100); err != nil || len(children) != 0 {
			t.Fatalf("rejected install modified namesake children: %+v %v", children, err)
		}
	})
}

func TestPluginInstallRejectsUnboundTemplateNamesake(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		bundle := todoBundle()
		bundle.Manifest.Templates = nil
		install(t, f, bundle)
		ctx := fixtureAdmin(t)
		const target = "/Plugins/local-todo/items.data"
		created, err := f.workspace.CreateTable(ctx, jsontext.Value(`{"path":"/Plugins/local-todo/items.data","fields":[{"name":"User","kind":"text"}]}`), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("create user-owned table: %+v %v", created, err)
		}
		inserted, err := f.workspace.Insert(ctx, raw(t, target), jsontext.Value(`{"rows":[{"User":"keep me"}]}`), "")
		if err != nil || inserted.Status != "committed" {
			t.Fatalf("insert user row: %+v %v", inserted, err)
		}
		user, err := f.workspace.ReadTable(ctx, raw(t, target))
		if err != nil {
			t.Fatal(err)
		}
		beforeRows := rows(t, f, target)
		bundle.Manifest.Templates = []string{"items.data"}
		bundle.Files["items.data"] = []byte(`{"name":"Items","fields":[{"name":"Plugin","kind":"text"}]}`)
		if _, err := f.service.Install(f.ctx, bundle, ""); !errors.Is(err, errors.ErrConflict) || !strings.Contains(err.Error(), target) {
			t.Fatalf("install accepted unbound template namesake: %v", err)
		}
		after, err := f.workspace.ReadTable(ctx, raw(t, target))
		if err != nil || !reflect.DeepEqual(after, user) || !reflect.DeepEqual(rows(t, f, target), beforeRows) {
			t.Fatalf("rejected install changed user table: before=%+v after=%+v rows=%+v err=%v", user, after, rows(t, f, target), err)
		}
	})
}

func TestPluginUpdateRejectsUnboundTemplateNamesake(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		bundle := todoBundle()
		bundle.Manifest.Templates = []string{"items.data"}
		bundle.Files["items.data"] = []byte(`{"name":"Items","fields":[{"name":"Plugin","kind":"text"}]}`)
		source := t.TempDir()
		sourceFixtureDirectory(t, source, bundle)
		if _, err := f.service.InstallSource(f.ctx, source); err != nil {
			t.Fatal(err)
		}
		ctx := fixtureAdmin(t)
		const target = "/Plugins/local-todo/ledger.data"
		created, err := f.workspace.CreateTable(ctx, jsontext.Value(`{"path":"/Plugins/local-todo/ledger.data","fields":[{"name":"User","kind":"text"}]}`), uuid.NewV7().String())
		if err != nil || created.Status != "committed" {
			t.Fatalf("create user-owned table: %+v %v", created, err)
		}
		inserted, err := f.workspace.Insert(ctx, raw(t, target), jsontext.Value(`{"rows":[{"User":"keep me"}]}`), "")
		if err != nil || inserted.Status != "committed" {
			t.Fatalf("insert user row: %+v %v", inserted, err)
		}
		user, err := f.workspace.ReadTable(ctx, raw(t, target))
		if err != nil {
			t.Fatal(err)
		}
		beforeRows := rows(t, f, target)
		bundle.Manifest.Version = "2.0.0"
		bundle.Manifest.Templates = append(bundle.Manifest.Templates, "ledger.data")
		bundle.Files["ledger.data"] = []byte(`{"name":"Ledger","fields":[{"name":"Plugin","kind":"text"}]}`)
		sourceFixtureDirectory(t, source, bundle)
		updates, err := f.service.CheckUpdates(f.ctx)
		if err != nil || updates[bundle.Manifest.Name].State != "error" || !strings.Contains(updates[bundle.Manifest.Name].Message, target) {
			t.Fatalf("update did not report namesake conflict at %s: %+v %v", target, updates, err)
		}
		after, err := f.workspace.ReadTable(ctx, raw(t, target))
		if err != nil || !reflect.DeepEqual(after, user) || !reflect.DeepEqual(rows(t, f, target), beforeRows) {
			t.Fatalf("rejected update changed user table: before=%+v after=%+v rows=%+v err=%v", user, after, rows(t, f, target), err)
		}
	})
}
