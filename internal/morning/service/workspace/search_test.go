package workspace_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	tablemodel "github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func search(t *testing.T, s *workspace.Service, q string) model.ContentSearchResult {
	t.Helper()
	result, err := s.Search(admin(t), model.ContentSearch{Query: q})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func searchKeys(result model.ContentSearchResult) []string {
	keys := []string{}
	for _, item := range result.Items {
		keys = append(keys, item.Kind+":"+item.Path+":"+string(item.RowID))
	}
	slices.Sort(keys)
	return keys
}
func createSearchTable(t *testing.T, store *db.Store, path string, raw jsontext.Value) model.WorkspaceDefinition {
	t.Helper()
	var d model.WorkspaceDefinition
	err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
		snap, err := tablemodel.Create(path, raw, tx)
		if err != nil {
			return err
		}
		node, err := tx.CreateNode(path, "table", "")
		if err != nil {
			return err
		}
		data, err := sqltype.EncodeJSON(snap.Definition())
		if err != nil {
			return err
		}
		d = model.WorkspaceDefinition{NodeID: node.ID, Definition: data, Revision: 1}
		_, err = workspace.InitializeTable(tx, d, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func fulltextTable(t *testing.T, store *db.Store, path string) model.WorkspaceDefinition {
	return createSearchTable(t, store, path, jsontext.Value(`{"name":"Fictional 南京 API table","fields":[{"name":"skills","kind":"text"},{"name":"need","kind":"text","description":"schemaOnly description"},{"name":"hidden","kind":"text"},{"name":"evidence","kind":"text"}],"fullText":["skills","need"]}`))
}
func searchRows(t *testing.T, s *workspace.Service, path string, rows ...map[string]any) model.WorkspaceWriteResult {
	t.Helper()
	r, err := s.Insert(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{"rows": rows}), rid())
	if err != nil || r.Status != "committed" {
		t.Fatal(r, err)
	}
	return r
}

func TestWorkspaceSearchCorpusAndAuthority(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		doc := save(t, s, "/data/南京.md", "API guide 南京市长江大桥 C++")
		save(t, s, "/data/csharp.md", "C# guide")
		save(t, s, "/data/syntax.md", `a" OR b*`)
		save(t, s, "/data/not-syntax.md", "a b")
		path := "/data/Fictional 南京 API"
		fulltextTable(t, store, path)
		r := searchRows(t, s, path, map[string]any{"skills": "API API", "need": "南京", "evidence": "excludedEvidence", "hidden": "excludedHidden"}, map[string]any{"skills": "API", "need": "separate"}, map[string]any{"skills": "separate", "need": "南京"})
		if err := store.SaveSettings(t.Context(), map[string]string{"jwtPrivateKey": "secretCredential", "unknownSetting": "unknownCredential"}, false); err != nil {
			t.Fatal(err)
		}
		got := search(t, s, "南京 API")
		want := []string{"document:/data/南京.md:", "row:" + path + ":" + string(r.Items[0].RowID), "table:" + path + ":"}
		slices.Sort(want)
		if !reflect.DeepEqual(searchKeys(got), want) {
			t.Fatalf("backend %s object set: got %v want %v", h.Backend(), searchKeys(got), want)
		}
		for _, item := range got.Items {
			fields := []string{}
			for _, hit := range item.Hits {
				fields = append(fields, hit.Field)
				if hit.Snippet == "" {
					t.Fatal("missing snippet")
				}
			}
			if item.Kind == "row" && (!slices.Contains(fields, "skills") || !slices.Contains(fields, "need")) {
				t.Fatalf("missing field locations: %+v", item)
			}
			if item.Kind == "document" && (!slices.Contains(fields, "name") || !slices.Contains(fields, "body")) {
				t.Fatalf("missing document locations: %+v", item)
			}
		}
		for _, q := range []string{"excludedEvidence", "excludedHidden", "excludedDefault", "secretCredential", "unknownCredential"} {
			if got := search(t, s, q); len(got.Items) != 0 {
				t.Fatalf("excluded data leaked for %q: %+v", q, got)
			}
		}
		schemaHit := search(t, s, "schemaOnly")
		if len(schemaHit.Items) != 1 || schemaHit.Items[0].Kind != "table" || schemaHit.Items[0].RowID != "" {
			t.Fatalf("schema description became a fabricated row: %+v", schemaHit)
		}
		if got := search(t, s, "C++"); len(got.Items) != 1 || got.Items[0].Path != doc.Path {
			t.Fatalf("C++ drift: %+v", got)
		}
		if got := search(t, s, "C#"); len(got.Items) != 1 || got.Items[0].Path != "/data/csharp.md" {
			t.Fatalf("C# drift: %+v", got)
		}
		if got := search(t, s, `a" OR b*`); len(got.Items) != 1 || got.Items[0].Path != "/data/syntax.md" {
			t.Fatalf("query syntax escaped literal semantics: %+v", got)
		}
		if _, err := s.Search(admin(t), model.ContentSearch{Query: "!!!。***"}); err == nil {
			t.Fatal("punctuation-only accepted")
		}
		denied := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: "denied", Kind: auth.APIKey})
		leaked, err := s.Search(denied, model.ContentSearch{Query: "南京 API"})
		if err == nil || len(leaked.Items) > 0 || leaked.Pagination.HasMoreAfter {
			t.Fatalf("authority leaked data: %+v %v", leaked, err)
		}
		leaf := map[string]any{"op": "text.search", "field": "need", "value": "南京 API"}
		q := map[string]any{"filter": leaf}
		query, err := s.Rows(admin(t), requestJSON(t, path), requestJSON(t, q))
		if err != nil || len(query.Items) != 0 {
			t.Fatalf("scoped leaf widened: %+v %v", query, err)
		}
		leaf["value"] = "南京"
		query, err = s.Rows(admin(t), requestJSON(t, path), requestJSON(t, q))
		if err != nil || len(query.Items) != 2 {
			t.Fatalf("selected leaf: %+v %v", query, err)
		}
		scoped, err := s.Search(admin(t), model.ContentSearch{Query: "南京 API", Table: &model.WorkspaceTarget{Path: path}, Filter: jsontext.Value(`{"op":"eq","field":"hidden","value":"excludedHidden"}`), Limit: 1})
		if err != nil || len(scoped.Items) != 1 || scoped.Items[0].RowID != r.Items[0].RowID || scoped.Pagination.HasMoreAfter {
			t.Fatalf("typed restriction after paging: %+v %v", scoped, err)
		}
		scoped, err = s.Search(admin(t), model.ContentSearch{Query: "南京 API", Path: doc.Path, Limit: 1})
		if err != nil || len(scoped.Items) != 1 || scoped.Items[0].Path != doc.Path || scoped.Pagination.HasMoreAfter {
			t.Fatalf("path restriction after paging: %+v %v", scoped, err)
		}
		if err := store.SetSetting(t.Context(), "anySetting", "unindexedSettingValue", "secret description must remain private"); err != nil {
			t.Fatal(err)
		}
		if len(search(t, s, "unindexedSettingValue").Items) != 0 || len(search(t, s, "secret description").Items) != 0 {
			t.Fatal("settings must not be indexed in workspace search")
		}
		if _, err := s.Search(admin(t), model.ContentSearch{Query: "南京", Kinds: []string{"setting"}}); err == nil {
			t.Fatal("removed setting search kind was accepted")
		}
		canceled, cancel := context.WithCancel(admin(t))
		cancel()
		canceledResult, canceledErr := s.Search(canceled, model.ContentSearch{Query: "南京"})
		failure, ok := canceledErr.(*model.WorkspaceError)
		if !ok || failure.Code != "canceled" || len(canceledResult.Items) > 0 {
			t.Fatalf("cancellation claimed complete: %+v %v", canceledResult, canceledErr)
		}
		leaf["field"] = "hidden"
		if _, err := s.Rows(admin(t), requestJSON(t, path), requestJSON(t, q)); err == nil {
			t.Fatal("unselected text.search accepted")
		}
	})
}

func TestWorkspaceSearchFragmentsPagingAndRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		text := "南京 " + strings.Repeat("fictional material ", 2000) + " API"
		doc := save(t, s, "/data/fragments.md", text)
		save(t, s, "/data/second.md", "南京 API")
		got := search(t, s, "南京 API")
		if len(got.Items) != 2 {
			t.Fatalf("cross-fragment AND or object dedup failed: %+v", got)
		}
		first, err := s.Search(admin(t), model.ContentSearch{Query: "南京 API", Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(first.Items) != 1 || !first.Pagination.HasMoreAfter || first.Pagination.HasMoreBefore {
			t.Fatalf("first page: %+v", first)
		}
		last, err := s.Search(admin(t), model.ContentSearch{Query: "南京 API", After: first.Pagination.AfterCursor, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(last.Items) != 1 || last.Items[0].Reference == first.Items[0].Reference || last.Pagination.HasMoreAfter || !last.Pagination.HasMoreBefore {
			t.Fatalf("last page: %+v", last)
		}
		back, err := s.Search(admin(t), model.ContentSearch{Query: "南京 API", Before: last.Pagination.BeforeCursor, Limit: 1})
		if err != nil || !reflect.DeepEqual(back.Items, first.Items) {
			t.Fatalf("backward: %+v %v", back, err)
		}
		end, err := s.Search(admin(t), model.ContentSearch{Query: "南京 API", Before: "END", Limit: 1})
		if err != nil || !reflect.DeepEqual(end.Items, last.Items) {
			t.Fatalf("END: %+v %v", end, err)
		}
		fail := true
		if err := h.Write().Callback().Create().Before("gorm:create").Register("search_receipt_failure", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "workspace_receipts" {
				tx.AddError(fmt.Errorf("synthetic post-content failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Write().Callback().Create().Remove("search_receipt_failure"); err != nil {
				t.Error(err)
			}
		})
		result, err := s.WriteFile(admin(t), model.WorkspaceFileWrite{RequestID: rid(), Path: doc.Path, IfMatch: doc.ETag, Content: "replacementToken"})
		if err == nil || result.Status == "committed" {
			t.Fatalf("injected failure committed: %+v %v", result, err)
		}
		fresh := workspace.New(store, nil)
		current, err := fresh.Read(admin(t), model.WorkspaceTarget{Path: doc.Path})
		if err != nil || current.Node.Content != text {
			t.Fatalf("content escaped transaction: %+v %v", current, err)
		}
		if len(search(t, fresh, "南京 API").Items) != 2 || len(search(t, fresh, "replacementToken").Items) != 0 {
			t.Fatal("index escaped transaction")
		}
		fail = false
		result, err = s.WriteFile(admin(t), model.WorkspaceFileWrite{RequestID: rid(), Path: doc.Path, IfMatch: doc.ETag, Content: "replacementToken"})
		if err != nil || result.Status != "committed" {
			t.Fatalf("edit: %+v %v", result, err)
		}
		if len(search(t, s, "南京 API").Items) != 1 {
			t.Fatal("ghost fragments survived edit")
		}
		if _, err := s.Search(admin(t), model.ContentSearch{Query: "南京 API", After: first.Pagination.AfterCursor}); err == nil {
			t.Fatal("stale relevance cursor accepted")
		}
		r, e := s.ApplyPatch(admin(t), fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Delete File: %s\n*** If Match: %s\n*** End Patch\n", rid(), doc.Path, result.Items[0].ETag))
		if e != nil || r.Status != "committed" {
			t.Fatalf("delete: %+v %v", r, e)
		}
		if len(search(t, s, "replacementToken").Items) != 0 {
			t.Fatal("ghost fragments survived delete")
		}
	})
}

func TestWorkspaceSearchDefinitionTransactions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		path := "/data/selected.data"
		d := fulltextTable(t, store, path)
		row := searchRows(t, s, path, map[string]any{"skills": "arrayToken", "need": "leafToken"})
		fail := true
		if err := h.Write().Callback().Create().Before("gorm:create").Register("search_definition_failure", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "workspace_receipts" {
				tx.AddError(fmt.Errorf("synthetic definition receipt failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Write().Callback().Create().Remove("search_definition_failure"); err != nil {
				t.Error(err)
			}
		})
		edit := func(req map[string]any) (*model.WorkspaceWriteResult, error) {
			t.Helper()
			target := requestJSON(t, path)
			preview := maps.Clone(req)
			preview["preview"] = true
			impact, _, err := s.EditFields(admin(t), target, requestJSON(t, preview), "")
			if err != nil || impact == nil {
				t.Fatalf("impact: %+v %v", impact, err)
			}
			delete(req, "preview")
			req["force"] = impact.RequiresClear
			if impact.RequiresClear {
				req["ifTableMatch"] = impact.TableETag
			}
			_, receipt, err := s.EditFields(admin(t), target, requestJSON(t, req), rid())
			return receipt, err
		}
		remove := func() map[string]any {
			return map[string]any{"ifDefinitionETag": d.ETag(), "ops": []map[string]any{{"op": "remove", "field": "need"}}}
		}
		r, e := edit(remove())
		if e == nil || r.Status == "committed" {
			t.Fatalf("failed definition committed: %+v %v", r, e)
		}
		if len(search(t, workspace.New(store, nil), "leafToken").Items) != 1 {
			t.Fatal("failed definition removed live hits")
		}
		current := exactItem(t, s, path, row.Items[0].RowID, "need")
		if current.Row == nil || len(current.Row.Values) != 1 {
			t.Fatal("failed definition removed values")
		}
		fail = false
		r, e = edit(remove())
		if e != nil || r.Status != "committed" {
			t.Fatalf("remove: %+v %v", r, e)
		}
		if len(search(t, s, "leafToken").Items) != 0 || len(search(t, s, "arrayToken").Items) != 1 {
			t.Fatal("removed-field ghosts or unrelated field lost")
		}
		next, e := s.ReadTable(admin(t), requestJSON(t, path))
		if e != nil {
			t.Fatal(e)
		}
		r, e = edit(map[string]any{"ifDefinitionETag": next.DefinitionETag, "ifTableMatch": next.TableETag, "ops": []map[string]any{{"op": "dropTable"}}})
		if e != nil || r.Status != "committed" {
			t.Fatalf("drop: %+v %v", r, e)
		}
		if len(search(t, s, "arrayToken").Items) != 0 {
			t.Fatal("dropped-table ghost rows")
		}
	})
}

func TestWorkspaceSearchRebuildAndIndexes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		save(t, s, "/data/rebuild1.md", "南京 API")
		save(t, s, "/data/rebuild2.md", "南京 API")
		page, e := s.Search(admin(t), model.ContentSearch{Query: "南京", Limit: 1})
		if e != nil {
			t.Fatal(e)
		}
		if e := h.Write().Model(&model.SearchGeneration{}).Where("id = 1").Update("analyzer", "previous-analyzer").Error; e != nil {
			t.Fatal(e)
		}
		if _, e := s.Search(admin(t), model.ContentSearch{Query: "南京"}); e == nil {
			t.Fatal("incompatible analyzer claimed ready")
		}
		if e := store.Migrate(t.Context()); e != nil {
			t.Fatal(e)
		}
		if got := search(t, s, "南京 API"); len(got.Items) != 2 {
			t.Fatalf("rebuild lost objects: %+v", got)
		}
		if _, e := s.Search(admin(t), model.ContentSearch{Query: "南京", After: page.Pagination.AfterCursor}); e == nil {
			t.Fatal("rebuild accepted old cursor")
		}
		if e := store.Migrate(t.Context()); e != nil {
			t.Fatal(e)
		}
		if got := search(t, s, "南京 API"); len(got.Items) != 2 {
			t.Fatal("idempotent initialization changed hits")
		}
		predicate, args := db.NewWorkspaceSQL(h.Backend()).SearchMatch("o.key", []string{"南京"}, "")
		if h.Backend() == database.SQLite {
			var plan []struct{ Detail string }
			if e := h.Read().Raw("EXPLAIN QUERY PLAN SELECT o.key FROM search_objects o WHERE "+predicate, args...).Scan(&plan).Error; e != nil {
				t.Fatal(e)
			}
			indexed := false
			for _, line := range plan {
				t.Logf("SQLite search plan: %s", line.Detail)
				indexed = indexed || strings.Contains(line.Detail, "VIRTUAL TABLE INDEX")
			}
			if !indexed {
				t.Fatal("search did not use the native FTS index")
			}
		} else {
			e := h.Read().Transaction(func(tx *gorm.DB) error {
				if e := tx.Exec("SET LOCAL enable_seqscan = off").Error; e != nil {
					return e
				}
				rows, e := tx.Raw("EXPLAIN SELECT o.key FROM search_objects o WHERE "+predicate, args...).Rows()
				if e != nil {
					return e
				}
				defer rows.Close()
				indexed := false
				for rows.Next() {
					var line string
					if e := rows.Scan(&line); e != nil {
						return e
					}
					t.Logf("PostgreSQL search plan: %s", line)
					indexed = indexed || strings.Contains(line, "idx_search_vector")
				}
				if !indexed {
					t.Error("GIN index is not eligible for the real predicate")
				}
				return rows.Err()
			})
			if e != nil {
				t.Fatal(e)
			}
		}
	})
}

func TestReviewFilteredSearchCursorInvalidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		path := "/data/filter-cursor.data"
		fulltextTable(t, store, path)
		receipts := []model.WorkspaceWriteResult{}
		for _, flag := range []string{"off", "on", "on"} {
			receipts = append(receipts, searchRows(t, s, path, map[string]any{"skills": "cursorword", "hidden": flag}))
		}
		input := model.ContentSearch{Query: "cursorword", Table: &model.WorkspaceTarget{Path: path}, Filter: jsontext.Value(`{"op":"eq","field":"hidden","value":"on"}`), Limit: 1}
		first, err := s.Search(admin(t), input)
		if err != nil || len(first.Items) != 1 || !first.Pagination.HasMoreAfter {
			t.Fatalf("first page: %+v %v", first, err)
		}
		var fragmentsBefore []model.SearchFragment
		if err := h.Read().Order("id").Find(&fragmentsBefore).Error; err != nil {
			t.Fatal(err)
		}
		updated, err := s.Update(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{"updates": []map[string]any{{"row": receipts[0].Items[0].RowID, "set": map[string]string{"hidden": "on"}, "expect": map[string]string{"hidden": "off"}}}}), rid())
		if err != nil || updated.Status != "committed" {
			t.Fatal(updated, err)
		}
		var fragmentsAfter []model.SearchFragment
		if err := h.Read().Order("id").Find(&fragmentsAfter).Error; err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(fragmentsBefore, fragmentsAfter) {
			t.Fatal("filter-only update rewrote unchanged text fragments")
		}
		freshInput := input
		freshInput.Limit = 100
		fresh, err := s.Search(admin(t), freshInput)
		if err != nil || len(fresh.Items) != 3 {
			t.Fatalf("membership did not change: %+v %v", fresh, err)
		}
		input.After = first.Pagination.AfterCursor
		continued, err := s.Search(admin(t), input)
		failure, ok := err.(*model.WorkspaceError)
		if !ok || failure.Code != "invalid_field" || !strings.Contains(failure.Message, "Search cursor is stale") {
			t.Fatalf("stale filtered cursor accepted after membership 2->3: first=%s freshFirst=%s continuation=%+v", first.Items[0].RowID, fresh.Items[0].RowID, continued)
		}
	})
}

func TestWorkspaceSearchRowMutationCursors(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{"insert", "delete", "deleteWhere"} {
		t.Run(mutation, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				s := workspace.New(store, nil)
				path := "/data/mutation-cursor.data"
				fulltextTable(t, store, path)
				rows := []model.WorkspaceWriteItem{}
				for range 3 {
					r := searchRows(t, s, path, map[string]any{"skills": "cursorword", "hidden": "on"})
					rows = append(rows, r.Items[0])
				}
				filter := jsontext.Value(`{"op":"eq","field":"hidden","value":"on"}`)
				input := model.ContentSearch{Query: "cursorword", Table: &model.WorkspaceTarget{Path: path}, Filter: filter, Limit: 1}
				first, err := s.Search(admin(t), input)
				if err != nil || len(first.Items) != 1 || !first.Pagination.HasMoreAfter {
					t.Fatalf("first page: %+v %v", first, err)
				}
				want := []string{}
				for _, row := range rows {
					want = append(want, "row:"+path+":"+string(row.RowID))
				}
				switch mutation {
				case "insert":
					r := searchRows(t, s, path, map[string]any{"skills": "cursorword", "hidden": "on"})
					want = append(want, "row:"+path+":"+string(r.Items[0].RowID))
				case "delete":
					r, err := s.Delete(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{"rows": []map[string]any{{"row": rows[0].RowID, "etag": rows[0].ETag}}}), rid())
					if err != nil || r.Status != "committed" {
						t.Fatal(r, err)
					}
					want = want[1:]
				case "deleteWhere":
					r, err := s.Delete(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{"filter": filter, "maxRows": 3, "expectedCount": 3}), rid())
					if err != nil || r.Status != "committed" {
						t.Fatal(r, err)
					}
					want = []string{}
				}
				freshInput := input
				freshInput.Limit = 100
				fresh, err := s.Search(admin(t), freshInput)
				slices.Sort(want)
				if err != nil || !reflect.DeepEqual(searchKeys(fresh), want) {
					t.Fatalf("fresh membership: got %+v want %v, error %v", fresh, want, err)
				}
				input.After = first.Pagination.AfterCursor
				_, err = s.Search(admin(t), input)
				failure, ok := err.(*model.WorkspaceError)
				if !ok || failure.Code != "invalid_field" || !strings.Contains(failure.Message, "Search cursor is stale") {
					t.Fatalf("expected explicit stale cursor error after %s, got %v", mutation, err)
				}
			})
		})
	}
}

func TestWorkspaceSearchIntersectionRankingAndEmptyPages(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		path := "/data/intersections.data"
		fulltextTable(t, store, path)
		rows := searchRows(t, s, path, map[string]any{"skills": "rareword commonword tailword"}, map[string]any{"skills": "rareword", "need": "commonword tailword"}, map[string]any{"skills": "rareword commonword tailword", "need": "commonword"}, map[string]any{"skills": "rareword commonword"})
		input := model.ContentSearch{Query: "rareword commonword tailword", Table: &model.WorkspaceTarget{Path: path}, Limit: 1}
		var pages []model.ContentSearchResult
		for i := range 3 {
			got, err := s.Search(admin(t), input)
			if err != nil || len(got.Items) != 1 || got.Pagination.HasMoreBefore != (i > 0) || got.Pagination.HasMoreAfter != (i < 2) {
				t.Fatalf("page %d: %+v %v", i, got, err)
			}
			pages = append(pages, got)
			input.After = got.Pagination.AfterCursor
		}
		ids := []string{}
		for _, page := range pages {
			ids = append(ids, string(page.Items[0].RowID))
		}
		want := []string{string(rows.Items[0].RowID), string(rows.Items[1].RowID), string(rows.Items[2].RowID)}
		if slices.Index(ids, want[2]) >= slices.Index(ids, want[0]) {
			t.Fatalf("extra matching fragment lost rank: %v", ids)
		}
		if !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("intersection/dedup: got %v want %v", ids, want)
		}
		input.After, input.Before = "", "END"
		for i := 2; i >= 0; i-- {
			got, err := s.Search(admin(t), input)
			if err != nil || !reflect.DeepEqual(got.Items, pages[i].Items) || got.Pagination.HasMoreBefore != (i > 0) || got.Pagination.HasMoreAfter != (i < 2) {
				t.Fatalf("reverse page %d: %+v %v", i, got, err)
			}
			input.Before = got.Pagination.BeforeCursor
		}
		input.Before = pages[0].Pagination.AfterCursor
		empty, err := s.Search(admin(t), input)
		if err != nil || len(empty.Items) != 0 || empty.Pagination.HasMoreBefore || !empty.Pagination.HasMoreAfter {
			t.Fatalf("before first: %+v %v", empty, err)
		}
		input.Before, input.After = "", pages[2].Pagination.BeforeCursor
		empty, err = s.Search(admin(t), input)
		if err != nil || len(empty.Items) != 0 || !empty.Pagination.HasMoreBefore || empty.Pagination.HasMoreAfter {
			t.Fatalf("after last: %+v %v", empty, err)
		}
		for _, q := range []string{"rareword commonword tailword", "tailword commonword rareword"} {
			got, err := s.Rows(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{"filter": map[string]string{"field": "skills", "op": "text.search", "value": q}}))
			if err != nil || len(got.Items) != 2 {
				t.Fatalf("field-scoped intersection %q: %+v %v", q, got, err)
			}
		}
	})
}

func TestWorkspaceSearchPreviewBudgetPagination(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		path := "/data/preview-budget.data"
		var fields []map[string]string
		var selected []string
		values := map[string]any{}
		for i := range 24 {
			key := fmt.Sprintf("field%d", i)
			fields = append(fields, map[string]string{"name": key, "kind": "text"})
			selected = append(selected, key)
			values[key] = "needle " + strings.Repeat("界", 240)
		}
		createSearchTable(t, store, path, requestJSON(t, map[string]any{"name": "Preview budget", "fields": fields, "fullText": selected}))
		const count = 16
		for range count {
			searchRows(t, s, path, values)
		}
		for _, backward := range []bool{false, true} {
			input := model.ContentSearch{Query: "needle", Table: &model.WorkspaceTarget{Path: path}, Limit: count}
			if backward {
				input.Before = "END"
			}
			seen := map[string]bool{}
			for page := 0; ; page++ {
				got, err := s.Search(admin(t), input)
				if err != nil || len(got.Items) == 0 || page == 0 && len(got.Items) >= count {
					t.Fatalf("budget page backward=%t: %+v %v", backward, got, err)
				}
				for _, item := range got.Items {
					id := string(item.RowID)
					if seen[id] {
						t.Fatalf("repeated preview %s", id)
					}
					seen[id] = true
				}
				if backward {
					if got.Pagination.HasMoreAfter != (page > 0) {
						t.Fatalf("wrong reverse opposite boundary: %+v", got.Pagination)
					}
					if !got.Pagination.HasMoreBefore {
						break
					}
					input.Before = got.Pagination.BeforeCursor
				} else {
					if got.Pagination.HasMoreBefore != (page > 0) {
						t.Fatalf("wrong forward opposite boundary: %+v", got.Pagination)
					}
					if !got.Pagination.HasMoreAfter {
						break
					}
					input.After = got.Pagination.AfterCursor
				}
			}
			if len(seen) != count {
				t.Fatalf("budget page lost objects: got %d want %d", len(seen), count)
			}
		}
	})
}

// Store consumers can search and index without assembling the full application.
func TestWorkspaceSearchWithoutExplicitInitialize(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		if got := search(t, s, "南京 API"); len(got.Items) != 0 {
			t.Fatalf("empty store: %+v", got)
		}
		saved := save(t, s, "/data/lazy.md", "南京 API")
		got := search(t, s, "南京 API")
		if len(got.Items) != 1 || got.Items[0].Path != saved.Path || len(got.Items[0].Hits) == 0 {
			t.Fatalf("standalone indexing and search: %+v", got)
		}
	})
}

func TestDefinitionEditSkipsUnrelatedRowSearchRefresh(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		path := "/data/search-refresh.data"
		createSearchTable(t, store, path, jsontext.Value(`{"name":"Projects","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Status","kind":"select","config":{"options":[{"name":"Open"},{"name":"Closed"}]}},{"name":"Notes","kind":"text"},{"name":"Score","kind":"number"}],"fullText":["Status","Notes"]}`))
		inserted := searchRows(t, s, path,
			map[string]any{"Title": "Alpha", "Status": "Open", "Notes": "searchablealpha", "Score": 10},
			map[string]any{"Title": "Beta", "Status": "Open", "Notes": "searchablebeta", "Score": 20},
			map[string]any{"Title": "Gamma", "Status": "Closed", "Notes": "searchablegamma", "Score": 30},
		)
		rowKeys := map[string]bool{}
		for _, item := range inserted.Items {
			rowKeys[string(item.RowID)] = true
		}

		var watching bool
		var rowScanCount, rowSearchQueryCount, rowSearchWriteCount int
		queryHook := "test:b2_row_search_query_count"
		createHook := "test:b2_row_search_create_count"
		if err := h.Write().Callback().Query().After("gorm:query").Register(queryHook, func(tx *gorm.DB) {
			if !watching {
				return
			}
			sqlText := tx.Statement.SQL.String()
			if strings.Contains(sqlText, "workspace_rows") && !strings.Contains(strings.ToLower(sqlText), "count(") {
				rowScanCount++
			}
			if strings.Contains(sqlText, "search_objects") {
				for _, arg := range tx.Statement.Vars {
					if key, ok := arg.(string); ok && rowKeys[key] {
						rowSearchQueryCount++
					}
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Callback().Create().After("gorm:create").Register(createHook, func(tx *gorm.DB) {
			if !watching || tx.Statement.Table != "search_objects" {
				return
			}
			if obj, ok := tx.Statement.Dest.(*model.SearchObject); ok && rowKeys[obj.Key] {
				rowSearchWriteCount++
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Write().Callback().Query().Remove(queryHook)
			_ = h.Write().Callback().Create().Remove(createHook)
		})

		readDef := func() model.TableRead {
			t.Helper()
			def, err := s.ReadTable(admin(t), requestJSON(t, path))
			if err != nil {
				t.Fatal(err)
			}
			return def
		}
		commitEdit := func(ops ...map[string]any) {
			t.Helper()
			def := readDef()
			req := map[string]any{"ifDefinitionETag": def.DefinitionETag, "ops": ops}
			preview := maps.Clone(req)
			preview["preview"] = true
			impact, _, err := s.EditFields(admin(t), requestJSON(t, path), requestJSON(t, preview), "")
			if err != nil || impact == nil {
				t.Fatalf("preview: %+v %v", impact, err)
			}
			if impact.RequiresClear {
				req["force"] = true
				req["ifTableMatch"] = impact.TableETag
			}
			_, receipt, err := s.EditFields(admin(t), requestJSON(t, path), requestJSON(t, req), rid())
			if err != nil || receipt == nil || receipt.Status != "committed" {
				t.Fatalf("commit: %+v %v", receipt, err)
			}
		}

		watching = true
		commitEdit(map[string]any{"op": "add", "field": map[string]any{"name": "Priority", "kind": "number"}})
		commitEdit(map[string]any{"op": "configure", "field": "Notes", "name": "Details", "description": "detailsMeta"})
		watching = false
		if rowScanCount != 0 || rowSearchQueryCount != 0 || rowSearchWriteCount != 0 {
			t.Fatalf("metadata-only definition edits scanned/touched row search objects: rowScans=%d rowSearchQueries=%d rowSearchWrites=%d", rowScanCount, rowSearchQueryCount, rowSearchWriteCount)
		}

		watching = true
		commitEdit(map[string]any{"op": "configure", "field": "Score", "name": "Points", "description": "rankingMetric", "config": map[string]any{"format": "integer"}})
		watching = false
		if rowSearchQueryCount != 0 || rowSearchWriteCount != 0 {
			t.Fatalf("non-fullText config edit touched row search objects: rowSearchQueries=%d rowSearchWrites=%d", rowSearchQueryCount, rowSearchWriteCount)
		}
		for _, metaTerm := range []string{"rankingMetric", "detailsMeta"} {
			got := search(t, s, metaTerm)
			if len(got.Items) != 1 || got.Items[0].Kind != "table" {
				t.Fatalf("table description search %q failed: %+v", metaTerm, got)
			}
		}
		alphaHit := search(t, s, "searchablealpha")
		if len(alphaHit.Items) != 1 || alphaHit.Items[0].Kind != "row" || alphaHit.Items[0].Title != "Alpha" || alphaHit.Items[0].Hits[0].Field != "Details" {
			t.Fatalf("row search drifted after unrelated edits: %+v", alphaHit)
		}

		def := readDef()
		var openOptID string
		for _, field := range def.Fields {
			if field.Name == "Status" {
				openOptID = string(field.Config.Options[0].ID)
			}
		}
		commitEdit(map[string]any{"op": "configure", "field": "Status", "optionOps": []map[string]any{{"op": "patch", "id": openOptID, "name": "Active"}}})
		if len(search(t, s, "Open").Items) != 0 || len(search(t, s, "Active").Items) != 2 {
			t.Fatalf("renamed fullText option did not refresh row search: open=%+v active=%+v", search(t, s, "Open"), search(t, s, "Active"))
		}

		commitEdit(map[string]any{"op": "tableSettings", "primary": "Points"})
		primaryHit := search(t, s, "searchablealpha")
		if len(primaryHit.Items) != 1 || primaryHit.Items[0].Title != "10" {
			t.Fatalf("changed primary field did not refresh row search title: %+v", primaryHit)
		}

		commitEdit(map[string]any{"op": "tableSettings", "fullText": []string{"Title", "Details"}})
		if len(search(t, s, "Active").Items) != 0 || len(search(t, s, "Alpha").Items) != 1 {
			t.Fatalf("changed fullText membership did not refresh row search: active=%+v alpha=%+v", search(t, s, "Active"), search(t, s, "Alpha"))
		}

		commitEdit(map[string]any{"op": "remove", "field": "Details"})
		if len(search(t, s, "searchablealpha").Items) != 0 || len(search(t, s, "Alpha").Items) != 1 {
			t.Fatalf("removed fullText field did not refresh row search: details=%+v title=%+v", search(t, s, "searchablealpha"), search(t, s, "Alpha"))
		}
	})
}

func TestDefinitionEditAuditPrimaryAndRoundtripSearchRefresh(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)

		for _, primaryKind := range []string{"updatedBy", "updatedAt"} {
			t.Run("audit_primary_"+primaryKind, func(t *testing.T) {
				path := "/data/audit-primary-" + primaryKind + ".data"
				createSearchTable(t, store, path, requestJSON(t, map[string]any{
					"name": "AuditPrimary",
					"fields": []map[string]any{
						{"name": "Audit", "kind": primaryKind, "primary": true},
						{"name": "Body", "kind": "text"},
						{"name": "Amount", "kind": "text"},
					},
					"fullText": []string{"Body"},
				}))
				needle := "needle" + primaryKind
				inserted := searchRows(t, s, path, map[string]any{"Body": needle, "Amount": "12"})
				rowID := inserted.Items[0].RowID

				beforeSearch := search(t, s, needle)
				if len(beforeSearch.Items) != 1 || beforeSearch.Items[0].RowID != rowID {
					t.Fatalf("expected initial row search hit: %+v", beforeSearch)
				}
				beforeTitle := beforeSearch.Items[0].Title

				var watching bool
				var rowScanCount, rowSearchQueryCount int
				hook := "test:m1_audit_meta_" + primaryKind
				if err := h.Write().Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
					if !watching {
						return
					}
					sqlText := tx.Statement.SQL.String()
					if strings.Contains(sqlText, "workspace_rows") && !strings.Contains(strings.ToLower(sqlText), "count(") {
						rowScanCount++
					}
					if strings.Contains(sqlText, "search_objects") {
						for _, arg := range tx.Statement.Vars {
							if key, ok := arg.(string); ok && key == string(rowID) {
								rowSearchQueryCount++
							}
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = h.Write().Callback().Query().Remove(hook) })

				def, err := s.ReadTable(admin(t), requestJSON(t, path))
				if err != nil {
					t.Fatal(err)
				}
				watching = true
				_, metaReceipt, err := s.EditFields(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{
					"ifDefinitionETag": def.DefinitionETag,
					"ops":              []map[string]any{{"op": "add", "field": map[string]any{"name": "Extra", "kind": "text"}}},
				}), rid())
				watching = false
				if err != nil || metaReceipt == nil || metaReceipt.Status != "committed" {
					t.Fatalf("metadata edit failed: %+v %v", metaReceipt, err)
				}
				if rowScanCount != 0 || rowSearchQueryCount != 0 {
					t.Fatalf("metadata edit with %s primary scanned/touched row search: scans=%d queries=%d", primaryKind, rowScanCount, rowSearchQueryCount)
				}

				editorCtx := admin(t)
				if primaryKind == "updatedBy" {
					editorCtx = auth.WithPrincipal(t.Context(), auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "review-editor", Admin: true}))
				} else {
					time.Sleep(5 * time.Millisecond)
				}
				def, err = s.ReadTable(editorCtx, requestJSON(t, path))
				if err != nil {
					t.Fatal(err)
				}
				_, convertReceipt, err := s.EditFields(editorCtx, requestJSON(t, path), requestJSON(t, map[string]any{
					"ifDefinitionETag": def.DefinitionETag,
					"ops":              []map[string]any{{"op": "convert", "field": "Amount", "to": map[string]any{"kind": "number"}}},
				}), rid())
				if err != nil || convertReceipt == nil || convertReceipt.Status != "committed" {
					t.Fatalf("lossless convert failed: %+v %v", convertReceipt, err)
				}

				current := exactItem(t, s, path, rowID, "Audit")
				if current.Row == nil {
					t.Fatalf("missing row after convert: %+v", current)
				}
				var auditFieldID string
				for _, field := range def.Fields {
					if field.Name == "Audit" {
						auditFieldID = string(field.ID)
					}
				}
				var wantTitle string
				for fid, rawVal := range current.Row.Values {
					if string(fid) == auditFieldID {
						if err := json.Unmarshal(rawVal, &wantTitle); err != nil {
							t.Fatal(err)
						}
					}
				}
				if wantTitle == "" || wantTitle == beforeTitle {
					t.Fatalf("expected %s primary to advance: before=%q after=%q", primaryKind, beforeTitle, wantTitle)
				}
				afterSearch := search(t, s, needle)
				if len(afterSearch.Items) != 1 || afterSearch.Items[0].Title != wantTitle {
					t.Fatalf("%s primary search title stale: search=%q row=%q before=%q", primaryKind, afterSearch.Items[0].Title, wantTitle, beforeTitle)
				}
			})
		}

		t.Run("roundtrip_different_etag_clears_search_hits", func(t *testing.T) {
			path := "/data/roundtrip-diff-etag.data"
			createSearchTable(t, store, path, jsontext.Value(`{"name":"Roundtrip","fields":[{"name":"Body","kind":"text"},{"name":"Side","kind":"text"}],"fullText":["Body"]}`))
			inserted := searchRows(t, s, path, map[string]any{"Body": "roundtriptrue", "Side": "keep"})
			rowID := inserted.Items[0].RowID
			if got := search(t, s, "roundtriptrue"); len(got.Items) != 1 || got.Items[0].RowID != rowID {
				t.Fatalf("expected hit before roundtrip edit: %+v", got)
			}
			beforeDef, err := s.ReadTable(admin(t), requestJSON(t, path))
			if err != nil {
				t.Fatal(err)
			}
			ops := []map[string]any{
				{"op": "convert", "field": "Body", "to": map[string]any{"kind": "number"}},
				{"op": "convert", "field": "Body", "to": map[string]any{"kind": "text"}},
				{"op": "rename", "field": "Side", "name": "SideRenamed"},
			}
			impact, _, err := s.EditFields(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{
				"ifDefinitionETag": beforeDef.DefinitionETag,
				"preview":          true,
				"ops":              ops,
			}), "")
			if err != nil || impact == nil || !impact.RequiresClear {
				t.Fatalf("expected lossy roundtrip preview: %+v %v", impact, err)
			}
			_, receipt, err := s.EditFields(admin(t), requestJSON(t, path), requestJSON(t, map[string]any{
				"ifDefinitionETag": beforeDef.DefinitionETag,
				"ifTableMatch":     impact.TableETag,
				"force":            true,
				"ops":              ops,
			}), rid())
			if err != nil || receipt == nil || receipt.Status != "committed" {
				t.Fatalf("roundtrip commit failed: %+v %v", receipt, err)
			}
			afterDef, err := s.ReadTable(admin(t), requestJSON(t, path))
			if err != nil {
				t.Fatal(err)
			}
			if afterDef.DefinitionETag == beforeDef.DefinitionETag {
				t.Fatalf("expected definition ETag to change when renaming Side alongside roundtrip")
			}
			item := exactItem(t, s, path, rowID, "Body")
			if item.Row == nil || len(item.Row.Values) != 0 {
				t.Fatalf("expected Body cell cleared after roundtrip: %+v", item.Row)
			}
			if got := search(t, s, "roundtriptrue"); len(got.Items) != 0 {
				t.Fatalf("stale search hit survived roundtrip clear with changed ETag: %+v", got)
			}
		})
	})
}

type stubSearchCatalog struct {
	docs func(context.Context) ([]model.SearchObject, error)
}

func (s stubSearchCatalog) SearchDocuments(ctx context.Context) ([]model.SearchObject, error) {
	if s.docs == nil {
		return nil, nil
	}
	return s.docs(ctx)
}

func (stubSearchCatalog) PluginSearchKeys(context.Context) ([]string, error) {
	return nil, nil
}

func TestWorkspaceSearchCatalogReadPathNoWriteTransaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		mkCatalogObj := func(name, desc string) model.SearchObject {
			fields, err := sqltype.EncodeJSON(map[string]string{"name": name, "description": desc})
			if err != nil {
				t.Fatal(err)
			}
			return model.SearchObject{Key: "catalog:" + name, Kind: "catalog", Title: name, Reference: name, Fields: fields}
		}

		allDocs := []model.SearchObject{
			mkCatalogObj("doc.search", "Full-text content search across workspace"),
			mkCatalogObj("alpha.find", "Secondary content search helper"),
		}
		subsetDocs := allDocs[:1]
		useSubset := false
		s := workspace.New(store, stubSearchCatalog{
			docs: func(context.Context) ([]model.SearchObject, error) {
				if useSubset {
					return subsetDocs, nil
				}
				return allDocs, nil
			},
		})
		save(t, s, "/data/guide.md", "content search guide")

		var revBefore model.SearchGeneration
		if err := h.Read().First(&revBefore, "id = 1").Error; err != nil {
			t.Fatal(err)
		}

		writes := 0
		const hook = "deny_search_writes"
		for _, reg := range []struct {
			name string
			fn   func() error
		}{
			{"create", func() error {
				return h.Write().Callback().Create().Before("gorm:create").Register(hook, func(*gorm.DB) { writes++ })
			}},
			{"update", func() error {
				return h.Write().Callback().Update().Before("gorm:update").Register(hook, func(*gorm.DB) { writes++ })
			}},
			{"delete", func() error {
				return h.Write().Callback().Delete().Before("gorm:delete").Register(hook, func(*gorm.DB) { writes++ })
			}},
		} {
			if err := reg.fn(); err != nil {
				t.Fatal(reg.name, err)
			}
		}
		t.Cleanup(func() {
			_ = h.Write().Callback().Create().Remove(hook)
			_ = h.Write().Callback().Update().Remove(hook)
			_ = h.Write().Callback().Delete().Remove(hook)
		})

		catOnly, err := s.Search(admin(t), model.ContentSearch{Query: "content search", Kinds: []string{"catalog"}})
		if err != nil {
			t.Fatalf("catalog search: %v", err)
		}
		if len(catOnly.Items) != 2 {
			t.Fatalf("expected 2 catalog hits, got %+v", catOnly.Items)
		}
		for _, item := range catOnly.Items {
			if item.Kind != "catalog" || len(item.Hits) == 0 {
				t.Fatalf("unexpected catalog item: %+v", item)
			}
		}

		page1, err := s.Search(admin(t), model.ContentSearch{Query: "content search", Limit: 1})
		if err != nil || len(page1.Items) != 1 || !page1.Pagination.HasMoreAfter || page1.Pagination.HasMoreBefore {
			t.Fatalf("mixed page 1: %+v %v", page1, err)
		}
		seen := []string{page1.Items[0].Reference}
		cursor := page1.Pagination.AfterCursor
		var lastBefore string
		for cursor != "" {
			next, err := s.Search(admin(t), model.ContentSearch{Query: "content search", After: cursor, Limit: 1})
			if err != nil || len(next.Items) != 1 {
				t.Fatalf("mixed next page: %+v %v", next, err)
			}
			seen = append(seen, next.Items[0].Reference)
			cursor = next.Pagination.AfterCursor
			lastBefore = next.Pagination.BeforeCursor
		}
		if len(seen) != 3 {
			t.Fatalf("expected 3 total mixed hits across pages, got %v", seen)
		}
		back, err := s.Search(admin(t), model.ContentSearch{Query: "content search", Before: lastBefore, Limit: 2})
		if err != nil || len(back.Items) != 2 || back.Items[0].Reference != seen[0] || back.Items[1].Reference != seen[1] {
			t.Fatalf("mixed backward page: %+v want %v err=%v", back, seen[:2], err)
		}

		useSubset = true
		subRes, err := s.Search(admin(t), model.ContentSearch{Query: "content search", Kinds: []string{"catalog"}})
		if err != nil || len(subRes.Items) != 1 || subRes.Items[0].Reference != "doc.search" {
			t.Fatalf("subset catalog search: %+v %v", subRes, err)
		}
		useSubset = false
		fullAgain, err := s.Search(admin(t), model.ContentSearch{Query: "content search", Kinds: []string{"catalog"}})
		if err != nil || len(fullAgain.Items) != 2 {
			t.Fatalf("full catalog search after subset: %+v %v", fullAgain, err)
		}

		var revAfter model.SearchGeneration
		if err := h.Read().First(&revAfter, "id = 1").Error; err != nil {
			t.Fatal(err)
		}
		if revAfter.Revision != revBefore.Revision {
			t.Fatalf("search incremented search_generations.revision: before=%d after=%d", revBefore.Revision, revAfter.Revision)
		}
		if writes != 0 {
			t.Fatalf("read-path search executed %d DB writes", writes)
		}
	})
}
