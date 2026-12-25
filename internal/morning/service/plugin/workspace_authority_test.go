package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPluginBoundTableAndFile(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		ctx := auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		bundle := tableBundle()
		function := bundle.Manifest.Tools["add"]
		function.Parameters = map[string]string{"table": "table", "background": "file"}
		function.InputSchema = jsontext.Value(`{"type":"object","required":["table","background","action"]}`)
		function.OutputSchema = jsontext.Value(`{"type":"object"}`)
		bundle.Manifest.Tools["add"] = function
		bundle.Files["add.js"] = []byte(`export default input => {
    const requestID=morning.requestID();
    if(input.action==='move'){
      const file=morning.call('doc.read',input.background);
      return morning.call('doc.manage',{op:'move',...input.background,destination:'/Plugins/local-todo/copy.md',ifMatch:file.etag,requestID});
    }
    if(input.action==='background'){
      const target=input.background;
      const file=morning.call('doc.read',target);
      return morning.call('doc.write',{...target,requestID,ifMatch:file.etag,content:'Delivery'});
    }
    const item=table=>({kind:'insert',table,rows:[{text:input.action}]});
    const items=[item(input.table.ref)];
    if(input.action==='batch') items.push(item('/data/sales/sibling.data'));
    return morning.call('table.batch',{requestID,items});
  }`)
		install(t, f, bundle)
		makeTable := func(path string) {
			t.Helper()
			var definition map[string]jsontext.Value
			if err := json.Unmarshal(bundle.Files["items.data"], &definition); err != nil {
				t.Fatal(err)
			}
			definition["path"] = raw(t, path)
			r, err := f.workspace.CreateTable(ctx, raw(t, definition), "")
			if err != nil || r.Status != "committed" {
				t.Fatalf("define: %+v %v", r, err)
			}
		}
		created, err := f.workspace.ApplyPatch(ctx, "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Atomic: patch\n*** Add Directory: /data/sales\n*** Add File: /data/sales/background.md\n+Source\n*** End Patch")
		if err != nil || created.Status != "committed" {
			t.Fatalf("seed: %+v %v", created, err)
		}
		const original = "/data/sales/leads.data"
		makeTable(original)
		makeTable("/data/sales/sibling.data")
		accepted := map[string]model.PluginSnapshot{}
		for _, action := range []string{"fill", "batch", "background", "move", "deleted"} {
			input := map[string]any{"action": action, "table": model.WorkspaceTarget{Path: original}, "background": model.WorkspaceTarget{Path: "/data/sales/background.md"}}
			snapshot, err := f.service.AcceptAction(f.ctx, "local-todo.add", raw(t, input))
			if err != nil {
				t.Fatal(err)
			}
			accepted[action] = snapshot
		}
		node, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: original})
		if err != nil {
			t.Fatal(err)
		}
		const current = "/data/sales/moved.data"
		moved, err := f.workspace.Move(ctx, model.WorkspaceMove{Path: original, Destination: current, RequestID: uuid.NewV7().String(), IfMatch: node.ETag})
		if err != nil || moved.Status != "committed" {
			t.Fatalf("move: %+v %v", moved, err)
		}
		makeTable(original)
		for _, action := range []string{"fill", "batch", "background", "move"} {
			result, err := f.service.Run(f.ctx, accepted[action], nil)
			if err != nil {
				t.Fatal(err)
			}
			var receipt model.WorkspaceWriteResult
			if err := json.Unmarshal(result.Output, &receipt); err != nil {
				t.Fatal(err)
			}
			switch action {
			case "fill":
				if receipt.Status != "committed" || receipt.Items[0].NodeID != node.Node.ID {
					t.Fatalf("fill: %+v", receipt)
				}
			case "batch":
				if receipt.Status != "committed" || len(receipt.Items) != 2 || receipt.Items[0].NodeID != node.Node.ID || receipt.Items[1].NodeID == node.Node.ID || receipt.Items[1].Status != "applied" {
					t.Fatalf("sibling batch: %+v", receipt)
				}
			case "background", "move":
				if receipt.Status != "committed" || len(receipt.Items) != 1 || receipt.Items[0].Status != "applied" || receipt.Items[0].NodeID != accepted[action].Bindings["background"].NodeID {
					t.Fatalf("%s: %+v", action, receipt)
				}
			}
		}
		copied, err := f.workspace.Read(ctx, model.WorkspaceTarget{Path: "/Plugins/local-todo/copy.md"})
		if err != nil || copied.Node.ID != accepted["move"].Bindings["background"].NodeID || copied.Node.Content != "Delivery" {
			t.Fatalf("moved bound file: %+v, %v", copied, err)
		}
		for path, count := range map[string]int{original: 0, current: 2, "/data/sales/sibling.data": 1} {
			if got := len(rows(t, f, path).Items); got != count {
				t.Errorf("rows at %s: got %d want %d", path, got, count)
			}
		}
		dropped, err := editFixtureFields(ctx, f.workspace, fixtureTable(t, f, current), jsontext.Value(`[{"op":"dropTable"}]`))
		if err != nil || dropped.Status != "committed" {
			t.Fatal(dropped, err)
		}
		makeTable(current)
		if _, err := f.service.Run(f.ctx, accepted["deleted"], nil); !errors.Is(err, ErrTargetMissing) {
			t.Fatalf("deleted table was replaced in a frozen Run: %v", err)
		}
		if len(rows(t, f, current).Items) != 0 || len(rows(t, f, original).Items) != 0 {
			t.Fatal("a replacement received the frozen Run's row")
		}
	})
}
