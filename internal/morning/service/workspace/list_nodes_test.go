package workspace_test

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWorkspaceListContractOmitDocETagAndBatchCounts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			if _, err := tx.CreateNode("/sub", "directory", ""); err != nil {
				return err
			}
			if _, err := tx.CreateNode("/sub/one", "document", "a"); err != nil {
				return err
			}
			if _, err := tx.CreateNode("/sub/two", "document", "b"); err != nil {
				return err
			}
			if _, err := tx.CreateNode("/empty", "directory", ""); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		docContent := "你好 world\n"
		doc := save(t, s, "/note", docContent)
		tblRes, err := s.CreateTable(admin(t), jsontext.Value(`{"path":"/items","fields":[{"name":"name","kind":"text"}]}`), rid())
		if err != nil || tblRes.Status != "committed" {
			t.Fatalf("create table: %+v %v", tblRes, err)
		}
		tblDefETag := tblRes.Items[0].DefinitionETag
		write(t, s, "/items", tblDefETag, jsontext.Value(`{"name":"row1"}`))
		write(t, s, "/items", tblDefETag, jsontext.Value(`{"name":"row2"}`))
		tblRead, err := s.Read(admin(t), model.WorkspaceTarget{Path: "/items"})
		if err != nil {
			t.Fatal(err)
		}
		subRead, err := s.Read(admin(t), model.WorkspaceTarget{Path: "/sub"})
		if err != nil {
			t.Fatal(err)
		}

		listed, err := s.List(admin(t), model.WorkspaceTarget{Path: "/"}, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		byPath := make(map[string]model.WorkspaceNodeView, len(listed))
		for _, item := range listed {
			byPath[item.Path] = item
		}

		gotDoc, ok := byPath["/note"]
		if !ok {
			t.Fatalf("missing /note in list: %+v", listed)
		}
		if gotDoc.ETag != "" {
			t.Fatalf("document in List must omit etag, got %q", gotDoc.ETag)
		}
		if gotDoc.Node.Content != "" {
			t.Fatalf("document in List must not load content, got %q", gotDoc.Node.Content)
		}
		if gotDoc.Node.ID != doc.Node.ID || gotDoc.Node.UpdatedAt.IsZero() || gotDoc.Node.CreatedAt.IsZero() {
			t.Fatalf("document metadata missing: %+v", gotDoc)
		}
		if gotDoc.SizeBytes == nil || *gotDoc.SizeBytes != int64(len(docContent)) {
			t.Fatalf("document sizeBytes = %v, want %d", gotDoc.SizeBytes, len(docContent))
		}
		if gotDoc.ItemCount != nil {
			t.Fatalf("document itemCount = %v, want nil", gotDoc.ItemCount)
		}

		gotDir, ok := byPath["/sub"]
		if !ok {
			t.Fatalf("missing /sub in list: %+v", listed)
		}
		if gotDir.ETag != subRead.ETag {
			t.Fatalf("directory ETag = %q, want %q", gotDir.ETag, subRead.ETag)
		}
		if gotDir.ItemCount == nil || *gotDir.ItemCount != 2 {
			t.Fatalf("directory /sub itemCount = %v, want 2", gotDir.ItemCount)
		}
		if gotEmpty := byPath["/empty"]; gotEmpty.ItemCount == nil || *gotEmpty.ItemCount != 0 {
			t.Fatalf("empty directory itemCount = %v, want 0", gotEmpty.ItemCount)
		}

		gotTbl, ok := byPath["/items"]
		if !ok {
			t.Fatalf("missing /items in list: %+v", listed)
		}
		if gotTbl.ETag != tblRead.ETag {
			t.Fatalf("table ETag = %q, want %q", gotTbl.ETag, tblRead.ETag)
		}
		if gotTbl.ItemCount == nil || *gotTbl.ItemCount != 2 {
			t.Fatalf("table /items itemCount = %v, want 2", gotTbl.ItemCount)
		}
	})
}

func TestWorkspaceFindNodesQuerySortAfterAndCounts(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		var dirID, aID, bID string
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			dir, err := tx.CreateNode("/folder", "directory", "")
			if err != nil {
				return err
			}
			a, err := tx.CreateNode("/folder/Beta", "document", "hello")
			if err != nil {
				return err
			}
			b, err := tx.CreateNode("/folder/Alpha", "document", "你好世界")
			if err != nil {
				return err
			}
			dirID, aID, bID = string(dir.ID), string(a.ID), string(b.ID)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, pair := range []struct {
			id string
			ts time.Time
		}{
			{dirID, baseTime},
			{aID, baseTime.Add(2 * time.Hour)},
			{bID, baseTime.Add(1 * time.Hour)},
		} {
			if err := h.Write().Table("workspace_nodes").Where("id = ?", pair.id).Update("updated_at", pair.ts).Error; err != nil {
				t.Fatal(err)
			}
		}

		allDesc, err := s.FindNodesQuery(admin(t), model.WorkspaceNodeQuery{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(allDesc) != 3 {
			t.Fatalf("got %d nodes, want 3: %+v", len(allDesc), allDesc)
		}
		if allDesc[0].Name != "Beta" || allDesc[1].Name != "Alpha" || allDesc[2].Name != "folder" {
			t.Fatalf("updated_desc order = [%s, %s, %s], want [Beta, Alpha, folder]", allDesc[0].Name, allDesc[1].Name, allDesc[2].Name)
		}
		if allDesc[0].Path != "/folder/Beta" || allDesc[0].NodeID == "" || allDesc[0].ParentID == "" {
			t.Fatalf("missing path/id metadata: %+v", allDesc[0])
		}
		if allDesc[1].SizeBytes == nil || *allDesc[1].SizeBytes != int64(len("你好世界")) {
			t.Fatalf("Alpha sizeBytes = %v, want %d", allDesc[1].SizeBytes, len("你好世界"))
		}
		if allDesc[2].ItemCount == nil || *allDesc[2].ItemCount != 2 {
			t.Fatalf("folder itemCount = %v, want 2", allDesc[2].ItemCount)
		}

		page1, err := s.FindNodesQuery(admin(t), model.WorkspaceNodeQuery{Sort: "name_asc", Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(page1) != 2 || page1[0].Name != "Alpha" || page1[1].Name != "Beta" {
			t.Fatalf("name_asc page1 = %+v", page1)
		}
		page2, err := s.FindNodesQuery(admin(t), model.WorkspaceNodeQuery{Sort: "name_asc", After: page1[1].NodeID, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(page2) != 1 || page2[0].Name != "folder" {
			t.Fatalf("name_asc page2 = %+v", page2)
		}
	})
}

func TestWorkspaceFindNodesQueryDeepPathPagination(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		const depth = 65
		parts := make([]string, 0, depth)
		var deepID, rootID string
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			cur := ""
			for i := 1; i <= depth; i++ {
				seg := fmt.Sprintf("d%02d", i)
				parts = append(parts, seg)
				cur += "/" + seg
				if _, err := tx.CreateNode(cur, "directory", ""); err != nil {
					return err
				}
			}
			deep, err := tx.CreateNode(cur+"/Alpha.md", "document", "deep content")
			if err != nil {
				return err
			}
			rootDoc, err := tx.CreateNode("/Beta.md", "document", "root content")
			if err != nil {
				return err
			}
			deepID, rootID = string(deep.ID), string(rootDoc.ID)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		if err := h.Write().Table("workspace_nodes").Where("id = ?", deepID).Update("updated_at", baseTime.Add(2*time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Table("workspace_nodes").Where("id = ?", rootID).Update("updated_at", baseTime.Add(1*time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
		wantDeepPath := "/" + strings.Join(parts, "/") + "/Alpha.md"

		for _, sortMode := range []string{"name_asc", "updated_desc"} {
			page1, err := s.FindNodesQuery(admin(t), model.WorkspaceNodeQuery{Kind: "document", Sort: sortMode, Limit: 1})
			if err != nil {
				t.Fatalf("%s page1: %v", sortMode, err)
			}
			if len(page1) != 1 || page1[0].Name != "Alpha" || page1[0].Path != wantDeepPath {
				t.Fatalf("%s page1 = %+v, want Alpha at %s", sortMode, page1, wantDeepPath)
			}
			page2, err := s.FindNodesQuery(admin(t), model.WorkspaceNodeQuery{Kind: "document", Sort: sortMode, After: page1[0].NodeID, Limit: 1})
			if err != nil {
				t.Fatalf("%s page2: %v", sortMode, err)
			}
			if len(page2) != 1 || page2[0].Name != "Beta" || page2[0].Path != "/Beta.md" {
				t.Fatalf("%s page2 = %+v, want Beta at /Beta.md", sortMode, page2)
			}
			page3, err := s.FindNodesQuery(admin(t), model.WorkspaceNodeQuery{Kind: "document", Sort: sortMode, After: page2[0].NodeID, Limit: 1})
			if err != nil {
				t.Fatalf("%s page3: %v", sortMode, err)
			}
			if len(page3) != 0 {
				t.Fatalf("%s page3 = %+v, want empty", sortMode, page3)
			}
		}
	})
}
