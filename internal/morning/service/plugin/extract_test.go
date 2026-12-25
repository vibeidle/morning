package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestScriptCanInspectPersistedWorkspaceConflict(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		install(t, f, tableBundle())
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		const path = "/Plugins/local-todo/items.data"
		d, err := f.workspace.ReadTable(ctx, raw(t, path))
		if err != nil {
			t.Fatal(err)
		}
		inserted, err := f.workspace.Insert(ctx, raw(t, path), jsontext.Value(`{"rows":[{"text":"before manual edit"}]}`), "")
		if err != nil || inserted.Status != "committed" {
			t.Fatalf("insert: %+v %v", inserted, err)
		}
		row := inserted.Items[0]
		manual, err := f.workspace.Update(ctx, raw(t, path), raw(t, map[string]any{"updates": []any{map[string]any{"row": row.RowID, "set": map[string]string{"text": "manual value"}}}}), "")
		if err != nil || manual.Status != "committed" {
			t.Fatalf("manual: %+v %v", manual, err)
		}
		in := map[string]any{"table": path, "updates": []any{map[string]any{"row": row.RowID, "expect": map[string]string{"text": "before manual edit"}, "set": map[string]string{"text": "stale model value"}}}}
		result, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default input => { const receipt=morning.call("table.upsert",input); const current=morning.call("table.query",{table:input.table,rows:[input.updates[0].row]}); return {receipt,current}; }`, Input: raw(t, in)})
		if err != nil || !result.WriteAttempted {
			t.Fatalf("script could not inspect conflict: %+v %v", result, err)
		}
		var out struct {
			Receipt model.WorkspaceWriteResult `json:"receipt"`
			Current model.ExactResult          `json:"current"`
		}
		if err := json.Unmarshal(result.Output, &out); err != nil {
			t.Fatal(err)
		}
		if out.Receipt.Status != "failed" || out.Receipt.Error == nil || out.Receipt.Error.Code != "cell_conflict" {
			t.Fatalf("lost conflict: %s", result.Output)
		}
		if len(out.Current.Items) != 1 || out.Current.Items[0].Row == nil || string(out.Current.Items[0].Row.Values[d.Fields[0].Name]) != `"manual value"` {
			t.Fatalf("manual value lost: %s", result.Output)
		}
	})
}
