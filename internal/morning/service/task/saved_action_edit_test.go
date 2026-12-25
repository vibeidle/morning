package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestReviewer828EditPathOnlyArgument(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		service, packages, ctx := installedFixture(t, handle, store, windowSource{}, pauseEntry(func(context.Context) (string, error) { return `{}`, nil }))
		bundle := installedBundle(`export default input => input`, "none")
		function := bundle.Manifest.Tools["add"]
		function.Parameters = map[string]string{"table": "table"}
		function.InputSchema = jsontext.Value(`{"type":"object","required":["table"],"properties":{"note":{"type":"string"}}}`)
		bundle.Manifest.Tools["add"] = function
		if _, err := packages.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		row, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Table"), Action: &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{"table":{"path":"/Plugins/local-todo/items.data"},"note":"before"}`)}})
		if err != nil {
			t.Fatal(err)
		}
		public, err := row.Action.Decode[model.AutomationAction]()
		if err != nil {
			t.Fatal(err)
		}
		var input map[string]jsontext.Value
		if err := json.Unmarshal(public.Input, &input); err != nil {
			t.Fatal(err)
		}
		input["note"] = jsontext.Value(`"after"`)
		public.Input, err = json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		updated, err := service.Update(ctx, auth.LocalAdmin, row.ID, model.AutomationChanges{Action: &public})
		if err != nil {
			t.Fatalf("unchanged accepted table prevents editing note: %v", err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, updated.ID)
		if err != nil {
			t.Fatal(err)
		}
		assigned, err := store.Assignment(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := assigned.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Table model.WorkspaceTarget `json:"table"`
			Note  string                `json:"note"`
		}
		if err := json.Unmarshal(cfg.Plugin.Arguments, &got); err != nil || got.Note != "after" || got.Table.Ref == nil || cfg.Plugin.Bindings["table"].NodeID != got.Table.Ref.NodeID {
			t.Fatal(got, err)
		}
		admin := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		library := workspace.New(store, nil)
		created, err := library.CreateTable(admin, jsontext.Value(`{"path":"/data/other.data","fields":[{"name":"note","kind":"text"}]}`), "")
		if err != nil || created.Status != "committed" {
			t.Fatal(created, err)
		}
		table := jsontext.Value(`"/data/other.data"`)
		selected, err := library.ReadTable(admin, table)
		if err != nil {
			t.Fatal(err)
		}
		public.Input = jsontext.Value(`{"table":{"path":"/data/other.data"},"note":"after"}`)
		reselected, err := service.Update(ctx, auth.LocalAdmin, row.ID, model.AutomationChanges{Action: &public})
		if err != nil {
			t.Fatal(err)
		}
		bound, err := actionValue(reselected)
		var changed struct {
			Table model.WorkspaceTarget `json:"table"`
		}
		if err != nil || json.Unmarshal(bound.Input, &changed) != nil || changed.Table.Ref == nil || changed.Table.Ref.NodeID != selected.ID || selected.ID == got.Table.Ref.NodeID {
			t.Fatalf("explicit table edit kept the previous selection: %s, %v", bound.Input, err)
		}
		input["note"] = jsontext.Value(`"new note"`)
		public.Input, err = json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Update(ctx, auth.LocalAdmin, row.ID, model.AutomationChanges{Action: &public}); err != nil {
			t.Fatalf("editing an ordinary argument with a bound table failed: %v", err)
		}
	})
}
