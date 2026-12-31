package workspace_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func table(t *testing.T, s *workspace.Service, p string) model.TableRead {
	t.Helper()
	spec := map[string]any{"path": p, "name": "Customers", "fields": jsontext.Value(`[{"name":"customer","kind":"text"},{"name":"companySize","kind":"number"},{"name":"skills","kind":"multiSelect","config":{"options":[{"name":"Go"},{"name":"SQL"}]}},{"name":"need","kind":"text"}]`)}
	r, e := s.CreateTable(admin(t), requestJSON(t, spec), rid())
	if e != nil || r.Status != "committed" {
		t.Fatalf("define: %+v %v", r, e)
	}
	d, e := s.ReadTable(admin(t), requestJSON(t, p))
	if e != nil {
		t.Fatal(e)
	}
	return d
}
func write(t *testing.T, s *workspace.Service, p, tag string, rows ...jsontext.Value) model.WorkspaceWriteResult {
	t.Helper()
	r, e := s.Insert(admin(t), requestJSON(t, p), requestJSON(t, map[string]any{"ifDefinitionETag": tag, "rows": rows}), rid())
	if e != nil || r.Status != "committed" {
		t.Fatalf("write: %+v %v", r, e)
	}
	return r
}

func requestJSON(t *testing.T, v any) jsontext.Value {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func exactItem(t *testing.T, s *workspace.Service, target, locator any, fields ...string) model.ExactItem {
	t.Helper()
	input := map[string]any{"rows": []any{locator}}
	if fields != nil {
		input["fields"] = fields
	}
	out, err := s.Exact(admin(t), requestJSON(t, target), requestJSON(t, input))
	if err != nil || len(out.Items) != 1 {
		t.Fatalf("exact lookup: %+v %v", out, err)
	}
	return out.Items[0]
}
func TestWorkspaceTableValuesGuardsAndIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		p := "/data/customers.data"
		d := table(t, s, p)
		r := write(t, s, p, d.DefinitionETag, jsontext.Value(`{"customer":"a","companySize":200,"skills":["Go"],"need":"old"}`))
		target := r.Items[0]
		updated, e := s.Update(admin(t), requestJSON(t, p), requestJSON(t, map[string]any{"updates": []map[string]any{{"row": target.RowID, "expect": map[string]any{"companySize": 200}, "set": jsontext.Value(`{"need":"changed","companySize":0,"skills":["Go","SQL"]}`)}}}), rid())
		if e != nil || updated.Status != "committed" {
			t.Fatalf("update: %+v %v", updated, e)
		}
		row := exactItem(t, workspace.New(store, nil), p, target.RowID)
		if row.Row == nil || row.Row.RowID != target.RowID {
			t.Fatal(row)
		}
		stale, e := s.Delete(admin(t), requestJSON(t, p), requestJSON(t, map[string]any{"rows": []map[string]any{{"row": target.RowID, "etag": r.Items[0].ETag}}}), rid())
		if e != nil || stale.Status != "failed" || stale.Error.Code != "etag_conflict" {
			t.Fatalf("stale guard: %+v %v", stale, e)
		}
		fresh, e := s.Read(admin(t), model.WorkspaceTarget{Path: p})
		if e != nil {
			t.Fatal(e)
		}
		binding := model.WorkspaceBinding{NodeID: fresh.Node.ID, AdmissionPath: p}
		moved, e := s.Move(admin(t), model.WorkspaceMove{RequestID: rid(), Path: p, IfMatch: fresh.ETag, Destination: "/data/moved.data"})
		if e != nil || moved.Status != "committed" {
			t.Fatalf("move: %+v %v", moved, e)
		}
		table(t, s, p)
		bound := exactItem(t, s, binding, target.RowID)
		if bound.Row == nil || bound.Row.RowID != row.Row.RowID || bound.Row.ETag != updated.Items[0].ETag {
			t.Fatalf("binding redirected: %+v", bound)
		}
		bad, e := s.Insert(admin(t), requestJSON(t, binding), jsontext.Value(`{"ifDefinitionETag":"stale","rows":[{"customer":"b"}]}`), rid())
		if e != nil || bad.Status != "failed" || bad.Error.Code != "schema_changed" {
			t.Fatalf("schema guard: %+v %v", bad, e)
		}
	})
}

func TestWorkspaceManagedLinksFollowIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		b := save(t, s, "/data/b.md", "target\n")
		original := "[inline](b.md) ![image](/data/b.md) [reference][b]\n\n[b]: /data/b.md\n\n`[code](/data/b.md)`\n```md\n[block](/data/b.md)\n```\n"
		a := save(t, s, "/data/a.md", original)
		r, e := s.Move(admin(t), model.WorkspaceMove{RequestID: rid(), Path: b.Path, IfMatch: b.ETag, Destination: "/data/moved.md"})
		if e != nil || r.Status != "committed" {
			t.Fatalf("move: %+v %v", r, e)
		}
		save(t, s, "/data/b.md", "unrelated\n")
		stale, e := s.WriteFile(admin(t), model.WorkspaceFileWrite{RequestID: rid(), Path: a.Path, IfMatch: a.ETag, Content: original})
		if e != nil || stale.Status != "failed" || stale.Error.Code != "etag_conflict" {
			t.Fatalf("stale displayed guard accepted: %+v %v", stale, e)
		}
		fresh, e := s.Read(admin(t), model.WorkspaceTarget{Path: a.Path})
		if e != nil {
			t.Fatal(e)
		}
		want := "[inline](/data/moved.md) ![image](/data/moved.md) [reference][b]\n\n[b]: /data/moved.md\n\n`[code](/data/b.md)`\n```md\n[block](/data/b.md)\n```\n"
		if fresh.Node.Content != want || fresh.ETag == a.ETag {
			t.Fatalf("links lost identity or code changed: %q", fresh.Node.Content)
		}
		listed, e := s.List(admin(t), model.WorkspaceTarget{Path: "/data"}, "", 100)
		if e != nil {
			t.Fatal(e)
		}
		for _, item := range listed {
			if item.Node.ID == a.Node.ID && item.ETag != "" {
				t.Fatalf("document in List must omit etag, got %q", item.ETag)
			}
		}

		for _, link := range fresh.Links {
			if link.Reference != "morning://files/"+string(b.Node.ID) {
				t.Fatalf("link retargeted: %+v", link)
			}
		}
	})
}

func TestWorkspaceRelationsRestrictAndUnlinkAtomically(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		const targetPath, sourcePath = "/data/targets.data", "/data/refs.data"
		target, e := s.CreateTable(admin(t), jsontext.Value(`{"path":"/data/targets.data","fields":[{"name":"name","kind":"text"}]}`), rid())
		if e != nil || target.Status != "committed" {
			t.Fatalf("define targets: %+v %v", target, e)
		}
		r, e := s.CreateTable(admin(t), jsontext.Value(`{"path":"/data/refs.data","fields":[{"name":"name","kind":"text"},{"name":"related","kind":"relation","config":{"table":"/data/targets.data"}}]}`), rid())
		if e != nil || r.Status != "committed" {
			t.Fatalf("define refs: %+v %v", r, e)
		}
		a := write(t, s, targetPath, target.Items[0].DefinitionETag, jsontext.Value(`{"name":"A"}`))
		uri := "morning://tables/" + string(a.Items[0].NodeID) + "/rows/" + string(a.Items[0].RowID)
		b := write(t, s, sourcePath, r.Items[0].DefinitionETag, jsontext.Value(fmt.Sprintf(`{"name":"B","related":%q}`, uri)))
		ta, tb := a.Items[0], b.Items[0]
		deletion := []map[string]any{{"row": ta.RowID, "etag": a.Items[0].ETag}}
		denied, e := s.Delete(admin(t), requestJSON(t, targetPath), requestJSON(t, map[string]any{"rows": deletion}), rid())
		if e != nil || denied.Status != "failed" || denied.Error == nil || denied.Error.Code != "reference_in_use" {
			t.Fatalf("incoming relation did not restrict deletion: %+v %v", denied, e)
		}
		batch, e := s.ApplyBatch(admin(t), requestJSON(t, map[string]any{"items": []map[string]any{{"kind": "table_update", "table": sourcePath, "updates": []map[string]any{{"row": tb.RowID, "unset": []string{"related"}}}}, {"kind": "table_delete", "table": targetPath, "rows": deletion}}}), rid())
		if e != nil || batch.Status != "committed" {
			t.Fatalf("unlink/delete: %+v %v", batch, e)
		}
		if item := exactItem(t, s, targetPath, ta.RowID); item.Error == nil || item.Error.Code != "not_found" {
			t.Fatal("unlinked target was not deleted")
		}
		remaining := exactItem(t, s, sourcePath, tb.RowID, "related")
		if remaining.Row == nil || len(remaining.Row.Values) != 0 {
			t.Fatal("unlink did not commit with deletion")
		}
	})
}

func TestWorkspaceForwardLinksBindAtCommit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		text := "*** Begin Patch\n*** Request ID: " + rid() + "\n*** Atomic: patch\n*** Add File: /data/forward.md\n+[target](later.md)\n*** Add File: /data/later.md\n+target\n*** End Patch\n"
		result, e := s.ApplyPatch(admin(t), text)
		if e != nil || result.Status != "committed" {
			t.Fatalf("forward link: %+v %v", result, e)
		}
		b, e := s.Read(admin(t), model.WorkspaceTarget{Path: "/data/later.md"})
		if e != nil {
			t.Fatal(e)
		}
		moved, e := s.Move(admin(t), model.WorkspaceMove{RequestID: rid(), Path: b.Path, IfMatch: b.ETag, Destination: "/data/final.md"})
		if e != nil || moved.Status != "committed" {
			t.Fatalf("move: %+v %v", moved, e)
		}
		a, e := s.Read(admin(t), model.WorkspaceTarget{Path: "/data/forward.md"})
		if e != nil || a.Node.Content != "[target](/data/final.md)\n" {
			t.Fatalf("forward link remained path-based: %+v %v", a, e)
		}
	})
}

func TestWorkspaceReceiptProjectionBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		p := "/data/budget.data"
		d := table(t, s, p)
		note := strings.Repeat("x", 70<<10)
		values, e := json.Marshal(map[string]any{"customer": "large", "need": note})
		if e != nil {
			t.Fatal(e)
		}
		request := rid()
		in := requestJSON(t, map[string]any{"rows": []jsontext.Value{values}, "returning": map[string]any{"fields": []string{"need"}}, "ifDefinitionETag": d.DefinitionETag})
		r, e := s.Insert(admin(t), requestJSON(t, p), in, request)
		if e != nil || r.Status != "committed" || len(r.Items) != 1 {
			t.Fatalf("synchronous insert failed: %+v %v", r, e)
		}
		var projected map[base.WorkspaceFieldID]string
		if e := json.Unmarshal(r.Items[0].Values, &projected); e != nil || projected[d.Fields[3].ID] != note {
			t.Fatalf("synchronous projection lost: %v", e)
		}
		replay, e := s.Insert(admin(t), requestJSON(t, p), in, request)
		if e != nil || replay.Status != "committed" || len(replay.Items) != 1 || replay.Items[0].ETag != r.Items[0].ETag {
			t.Fatalf("replay mismatch: %+v %v", replay, e)
		}
		raw, e := json.Marshal(replay)
		if e != nil || len(raw) >= model.MaxWorkspaceReceiptSummaryBytes {
			t.Fatalf("persisted receipt exceeds 4 KiB summary budget: %d %v", len(raw), e)
		}
	})
}

func TestWorkspaceLongNamesAndRelationPaths(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		target := save(t, s, "/data/"+strings.Repeat("长", 1500)+".md", "target\n")
		field := strings.Repeat("字段", 700)
		r, e := s.CreateTable(admin(t), requestJSON(t, map[string]any{"path": "/data/longrefs.data", "fields": []map[string]any{{"name": field, "kind": "file"}}}), rid())
		if e != nil || r.Status != "committed" {
			t.Fatalf("long field define: %+v %v", r, e)
		}
		values, e := json.Marshal(map[string]string{field: "morning://files/" + string(target.Node.ID)})
		if e != nil {
			t.Fatal(e)
		}
		r = write(t, s, "/data/longrefs.data", r.Items[0].DefinitionETag, values)
		exactOut, err := workspace.New(store, nil).Exact(admin(t), requestJSON(t, "/data/longrefs.data"), requestJSON(t, map[string]any{"rows": []any{r.Items[0].RowID}, "fields": []string{field}}))
		if err != nil || len(exactOut.Items) != 1 || exactOut.Items[0].Row == nil || exactOut.Refs == nil || exactOut.Refs.Files[target.Node.ID].Path != target.Path || exactOut.Refs.Files[target.Node.ID].Kind != "document" {
			t.Fatalf("long file ref lost: %+v %v", exactOut, err)
		}
	})
}

func TestWorkspaceMixedCaseRowHref(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service := workspace.New(store, nil)
		const targetPath = "/data/target.data"
		definition := table(t, service, targetPath)
		target := write(t, service, targetPath, definition.DefinitionETag, jsontext.Value(`{"customer":"A"}`)).Items[0]
		suffix := fmt.Sprintf("://tables/%s/rows/%s", target.NodeID, target.RowID)
		read := save(t, service, "/data/link.md", "[source](MoRnInG"+suffix+")")
		if read.Node.Content != fmt.Sprintf("[source](%s#%s)", targetPath, target.RowID) || len(read.Links) != 1 || read.Links[0].Input != "morning"+suffix || read.Links[0].Reference != "morning"+suffix {
			t.Fatalf("read row link: content=%q links=%+v", read.Node.Content, read.Links)
		}
	})
}

func TestWorkspaceUnresolvedRowHref(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		table(t, s, "/data/missing-row.data")
		raw := "[missing](/data/missing-row.data#" + string(base.NewWorkspaceRowID()) + ")\n"
		doc := save(t, s, "/data/unresolved.md", raw)
		if doc.Node.Content != raw || len(doc.Links) != 1 || doc.Links[0].State != "unresolved" {
			t.Fatalf("unresolved row path rejected or rewritten: %+v", doc)
		}
	})
}

func TestWorkspaceAtomicReceiptFailure(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		p := "/data/atomic-receipt.data"
		d := table(t, s, p)
		fail := true
		if e := h.Write().Callback().Create().Before("gorm:create").Register("workspace_atomic_receipt_failure", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "workspace_receipts" {
				tx.AddError(fmt.Errorf("synthetic atomic receipt failure"))
			}
		}); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if e := h.Write().Callback().Create().Remove("workspace_atomic_receipt_failure"); e != nil {
				t.Error(e)
			}
		})
		request := rid()
		in := requestJSON(t, map[string]any{"rows": []jsontext.Value{jsontext.Value(`{"customer":"once"}`)}, "ifDefinitionETag": d.DefinitionETag})
		r, e := s.Insert(admin(t), requestJSON(t, p), in, request)
		if e == nil || r.Status != "outcome_unknown" {
			t.Fatalf("storage uncertainty hidden: %+v %v", r, e)
		}
		if page, err := workspace.New(store, nil).Rows(admin(t), requestJSON(t, p), jsontext.Value(`{"filter":{"field":"customer","op":"eq","value":"once"}}`)); err != nil || len(page.Items) != 0 {
			t.Fatalf("content committed without receipt: %+v %v", page, err)
		}
		fail = false
		r, e = s.Insert(admin(t), requestJSON(t, p), in, request)
		if e != nil || r.Status != "committed" {
			t.Fatalf("same-ID retry: %+v %v", r, e)
		}
		replay, e := s.Insert(admin(t), requestJSON(t, p), in, request)
		if e != nil || replay.Items[0].RowID != r.Items[0].RowID {
			t.Fatalf("receipt replay duplicated row: %+v %v", replay, e)
		}
	})
}

func TestWorkspaceOutputBatchAtomicReplay(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		doc := save(t, s, "/data/fictional-report.md", "Before\n")
		def := table(t, s, "/data/fictional-briefs.data")
		const target = "/data/fictional-briefs.data"
		batch := func(valid bool) map[string]any {
			tag := def.DefinitionETag
			if !valid {
				tag = "stale"
			}
			return map[string]any{"requestID": rid(), "items": []any{map[string]any{"kind": "patch", "patch": fmt.Sprintf("*** Begin Patch\n*** Update File: %s\n*** If Match: %s\n@@\n-Before\n+After\n*** End Patch\n", doc.Path, doc.ETag)}, map[string]any{"kind": "table_insert", "table": target, "ifDefinitionETag": tag, "rows": []any{map[string]any{"customer": "fictional", "companySize": 3}}}}}
		}
		failed, err := s.ApplyBatch(admin(t), requestJSON(t, batch(false)), "")
		if err != nil || failed.Status != "failed" {
			t.Fatalf("invalid output accepted: %+v %v", failed, err)
		}
		current, err := s.Read(admin(t), model.WorkspaceTarget{Path: doc.Path})
		if err != nil || current.Node.Content != "Before\n" {
			t.Fatalf("partial output committed: %+v %v", current, err)
		}
		valid := batch(true)
		success, err := s.ApplyBatch(admin(t), requestJSON(t, valid), "")
		if err != nil || success.Status != "committed" {
			t.Fatalf("output-only batch: %+v %v", success, err)
		}
		current, err = s.Read(admin(t), model.WorkspaceTarget{Path: doc.Path})
		if err != nil || current.Node.Content != "After\n" {
			t.Fatalf("document missing: %+v %v", current, err)
		}
		row := exactItem(t, s, target, success.Items[1].RowID, "companySize")
		if row.Row == nil || len(row.Row.Values) != 1 || !strings.Contains(string(requestJSON(t, row.Row.Values)), `:3}`) {
			t.Fatalf("row missing: %+v %v", row, err)
		}
		replay, err := s.ApplyBatch(admin(t), requestJSON(t, valid), "")
		if err != nil || replay.Status != "committed" || replay.Items[1].RowID != success.Items[1].RowID {
			t.Fatalf("receipt did not replay atomically: %+v %v", replay, err)
		}
	})
}
