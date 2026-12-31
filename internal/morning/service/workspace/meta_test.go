package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave2NodeMetaSummaryTagsAndRedaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		wRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Notes/Spec",
			Content:     "# Title\nBody text\n",
			IfNoneMatch: "*",
		})
		if err != nil || wRes.Status != "committed" {
			t.Fatalf("create doc: %+v, %v", wRes, err)
		}
		docBefore, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/Notes/Spec"})
		if err != nil {
			t.Fatal(err)
		}
		oldETag := docBefore.ETag
		oldUpdatedAt := docBefore.Node.UpdatedAt

		desc := "Line one\r\nLine two with morning://channels/ch_secret/sessions/s1"
		tags := []string{" Core ", "Alpha", "Core", "  ", "alpha"}
		metaView, err := f.s.UpdateNodeMeta(f.ctx, model.WorkspaceNodeMetaUpdate{
			Path:        "/Notes/Spec",
			Description: &desc,
			Tags:        &tags,
		})
		if err != nil {
			t.Fatalf("UpdateNodeMeta: %v", err)
		}
		if metaView.Node.Description != "Line one\nLine two with morning://channels/ch_secret/sessions/s1" {
			t.Fatalf("unexpected normalized description: %q", metaView.Node.Description)
		}
		gotTags := model.DecodeWorkspaceTags(metaView.Node.Tags)
		if !slices.Equal(gotTags, []string{"Core", "Alpha", "alpha"}) {
			t.Fatalf("unexpected normalized tags: %v", gotTags)
		}

		docAfterMeta, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/Notes/Spec"})
		if err != nil {
			t.Fatal(err)
		}
		if docAfterMeta.ETag != oldETag {
			t.Fatalf("meta update changed ETag: %q != %q", docAfterMeta.ETag, oldETag)
		}
		if !docAfterMeta.Node.UpdatedAt.Equal(oldUpdatedAt) {
			t.Fatalf("meta update changed updatedAt: %v != %v", docAfterMeta.Node.UpdatedAt, oldUpdatedAt)
		}
		if docAfterMeta.Node.Revision != docBefore.Node.Revision {
			t.Fatalf("meta update changed revision: %d != %d", docAfterMeta.Node.Revision, docBefore.Node.Revision)
		}

		editRes, err := f.s.EditDocument(f.ctx, model.WorkspaceDocumentEdit{
			RequestID: uuid.NewV7().String(),
			Ref:       &model.WorkspaceBinding{NodeID: docBefore.Node.ID, AdmissionPath: "/Notes/Spec"},
			Append:    "\nAppended line",
			IfMatch:   oldETag,
		})
		if err != nil || editRes.Status != "committed" {
			t.Fatalf("EditDocument append with old ETag: %+v, %v", editRes, err)
		}
		searchHit, err := f.s.Search(f.ctx, model.ContentSearch{Query: "Alpha", Kinds: []string{"document"}})
		if err != nil || len(searchHit.Items) != 1 || searchHit.Items[0].Reference != "morning://files/"+string(docBefore.Node.ID) {
			t.Fatalf("expected document search hit for tag after content edit, got %+v, err=%v", searchHit.Items, err)
		}

		readerCtx := auth.WithPrincipal(t.Context(), &auth.Principal{
			Subject:       "reader-key",
			Kind:          auth.APIKey,
			APIKeyID:      "reader-key",
			WorkspaceRead: true,
		})
		redactedDoc, err := f.s.Read(readerCtx, model.WorkspaceTarget{Path: "/Notes/Spec"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(redactedDoc.Node.Description, "ch_secret") || !strings.Contains(redactedDoc.Node.Description, "morning://redacted/") {
			t.Fatalf("expected redacted description on Read, got %q", redactedDoc.Node.Description)
		}
		redactedNodes, err := f.s.FindNodesQuery(readerCtx, model.WorkspaceNodeQuery{Tags: []string{"Core", "Alpha"}, Limit: 20})
		if err != nil || len(redactedNodes) != 1 {
			t.Fatalf("FindNodesQuery by tags: %+v, %v", redactedNodes, err)
		}
		if strings.Contains(redactedNodes[0].Description, "ch_secret") || !strings.Contains(redactedNodes[0].Description, "morning://redacted/") {
			t.Fatalf("expected redacted description on FindNodesQuery, got %q", redactedNodes[0].Description)
		}

		tooLong := strings.Repeat("a", 1001)
		if _, err := f.s.UpdateNodeMeta(f.ctx, model.WorkspaceNodeMetaUpdate{Path: "/Notes/Spec", Description: &tooLong}); err == nil {
			t.Fatal("expected error for >1000 rune description")
		}
		badTag := []string{"bad,tag"}
		if _, err := f.s.UpdateNodeMeta(f.ctx, model.WorkspaceNodeMetaUpdate{Path: "/Notes/Spec", Tags: &badTag}); err == nil {
			t.Fatal("expected error for comma in tag")
		}
		manyTags := make([]string, 17)
		for i := range manyTags {
			manyTags[i] = string(rune('a' + i))
		}
		if _, err := f.s.UpdateNodeMeta(f.ctx, model.WorkspaceNodeMetaUpdate{Path: "/Notes/Spec", Tags: &manyTags}); err == nil {
			t.Fatal("expected error for >16 tags")
		}

		summary, err := f.s.Summary(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Counts.All != 1 || summary.Counts.Document != 1 || summary.Counts.Table != 0 {
			t.Fatalf("unexpected summary counts: %+v", summary.Counts)
		}
		if len(summary.Tags) != 3 || summary.Tags[0].Name != "Alpha" || summary.Tags[1].Name != "Core" || summary.Tags[2].Name != "alpha" {
			t.Fatalf("unexpected summary tags: %+v", summary.Tags)
		}
	})
}

func TestWave2TableDescriptionDisplayUpdatedAtAndSchemaSample(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		createRaw := jsontext.Value(`{
			"path":"/CRM/Deals",
			"description":"Deals pipeline with morning://channels/ch_priv/sessions/s9",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Analysis","kind":"text","config":{"display":"long"}},
				{"name":"Amount","kind":"number"}
			]
		}`)
		res, err := f.s.CreateTable(f.ctx, createRaw, uuid.NewV7().String())
		if err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v, %v", res, err)
		}
		tid := res.Items[0].NodeID

		tr, err := f.s.ReadTable(f.ctx, jsontext.Value(`"`+string(tid)+`"`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(tr.Description, "Deals pipeline") {
			t.Fatalf("unexpected table description: %q", tr.Description)
		}
		if tr.Fields[1].Config.Display != "long" {
			t.Fatalf("expected Analysis display=long, got %q", tr.Fields[1].Config.Display)
		}
		var storedDef model.WorkspaceDefinition
		if err := h.Read().First(&storedDef, "node_id = ?", tid).Error; err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(storedDef.Definition.Bytes()), "Deals pipeline") {
			t.Fatalf("TableDefinition JSON must not duplicate table description: %s", string(storedDef.Definition.Bytes()))
		}

		readerCtx := auth.WithPrincipal(t.Context(), &auth.Principal{
			Subject:       "reader-key",
			Kind:          auth.APIKey,
			APIKeyID:      "reader-key",
			WorkspaceRead: true,
		})
		redactedTable, err := f.s.ReadTable(readerCtx, jsontext.Value(`"`+string(tid)+`"`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(redactedTable.Description, "ch_priv") || !strings.Contains(redactedTable.Description, "morning://redacted/") {
			t.Fatalf("expected redacted table description on ReadTable, got %q", redactedTable.Description)
		}

		origDefETag := tr.DefinitionETag
		origTableETag := tr.TableETag
		patchDesc := f.fieldCommit(tid, f.edits(tid, record{"op": "tableSettings", "description": "Updated pipeline summary"}), "")
		if patchDesc.Status != "committed" || patchDesc.Items[0].Status != "applied" {
			t.Fatalf("description-only tableSettings failed: %+v", patchDesc)
		}
		trAfterDesc, err := f.s.ReadTable(f.ctx, jsontext.Value(`"`+string(tid)+`"`))
		if err != nil {
			t.Fatal(err)
		}
		if trAfterDesc.Description != "Updated pipeline summary" {
			t.Fatalf("expected updated description, got %q", trAfterDesc.Description)
		}
		if trAfterDesc.DefinitionETag != origDefETag {
			t.Fatalf("description-only edit must not bump definitionETag: %q != %q", trAfterDesc.DefinitionETag, origDefETag)
		}
		if trAfterDesc.TableETag != origTableETag {
			t.Fatalf("description-only edit must not bump tableETag: %q != %q", trAfterDesc.TableETag, origTableETag)
		}

		f.fieldCommit(tid, f.edits(tid, record{"op": "configure", "field": "Analysis", "config": record{"display": "bogus"}}), "invalid_config")
		f.fieldCommit(tid, f.edits(tid, record{"op": "configure", "field": "Amount", "config": record{"display": "long"}}), "invalid_config")

		if !sameNonOptionConfig(model.TableFieldConfig{Display: "long"}, model.TableFieldConfig{Display: "short"}) {
			t.Fatal("sameNonOptionConfig must ignore Display")
		}
		f.fieldCommit(tid, f.edits(tid, record{"op": "configure", "field": "Analysis", "config": record{"display": "short"}}), "")

		past := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
		if err := h.Write().Model(&model.WorkspaceNode{}).Where("id = ?", tid).UpdateColumn("updated_at", past).Error; err != nil {
			t.Fatal(err)
		}
		var beforeNode model.WorkspaceNode
		if err := h.Read().First(&beforeNode, "id = ?", tid).Error; err != nil {
			t.Fatal(err)
		}
		longBody := strings.Repeat("Long analytical text. ", 60)
		insRes, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(tid)+`"`), jsontext.Value(`{"rows":[{"Name":"Deal A","Analysis":"`+longBody+`","Amount":100}]}`), uuid.NewV7().String())
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("Insert row: %+v, %v", insRes, err)
		}
		var afterNode model.WorkspaceNode
		if err := h.Read().First(&afterNode, "id = ?", tid).Error; err != nil {
			t.Fatal(err)
		}
		if !afterNode.UpdatedAt.After(past) {
			t.Fatalf("expected row insert to refresh table updated_at > %v, got %v", past, afterNode.UpdatedAt)
		}
		if afterNode.Revision != beforeNode.Revision {
			t.Fatalf("row insert must NOT increment table node revision: %d != %d", afterNode.Revision, beforeNode.Revision)
		}

		schemaPage, err := f.s.TableSchema(f.ctx, jsontext.Value(`"`+string(tid)+`"`), jsontext.Value(`{"includeSample":1}`))
		if err != nil {
			t.Fatalf("TableSchema includeSample: %v", err)
		}
		if schemaPage.Table.Description != "Updated pipeline summary" || schemaPage.Table.RowCount != 1 {
			t.Fatalf("unexpected schema table meta: %+v", schemaPage.Table)
		}
		if len(schemaPage.SampleRows) != 1 || !slices.Contains(schemaPage.SampleRows[0].TruncatedFields, "Analysis") {
			t.Fatalf("expected 1 sample row with 512B truncated Analysis, got %+v", schemaPage.SampleRows)
		}

		delPast := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
		if err := h.Write().Model(&model.WorkspaceNode{}).Where("id = ?", tid).UpdateColumn("updated_at", delPast).Error; err != nil {
			t.Fatal(err)
		}
		var beforeDelNode model.WorkspaceNode
		if err := h.Read().First(&beforeDelNode, "id = ?", tid).Error; err != nil {
			t.Fatal(err)
		}
		zeroDel, err := f.s.Delete(f.ctx, jsontext.Value(`"`+string(tid)+`"`), jsontext.Value(`{"filter":{"field":"Amount","op":"gte","value":9999},"maxRows":10}`), uuid.NewV7().String())
		if err != nil || zeroDel.Status != "committed" {
			t.Fatalf("DeleteWhere zero match: %+v, %v", zeroDel, err)
		}
		var afterZeroNode model.WorkspaceNode
		if err := h.Read().First(&afterZeroNode, "id = ?", tid).Error; err != nil {
			t.Fatal(err)
		}
		if !afterZeroNode.UpdatedAt.Equal(delPast) || afterZeroNode.Revision != beforeDelNode.Revision {
			t.Fatalf("zero-match deleteWhere must preserve updated_at and revision: got (%v,%d) want (%v,%d)", afterZeroNode.UpdatedAt, afterZeroNode.Revision, delPast, beforeDelNode.Revision)
		}
		moreIns, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(tid)+`"`), jsontext.Value(`{"rows":[{"Name":"Deal B","Amount":200},{"Name":"Deal C","Amount":300}]}`), uuid.NewV7().String())
		if err != nil || moreIns.Status != "committed" {
			t.Fatalf("Insert extra rows: %+v, %v", moreIns, err)
		}
		if err := h.Write().Model(&model.WorkspaceNode{}).Where("id = ?", tid).UpdateColumn("updated_at", delPast).Error; err != nil {
			t.Fatal(err)
		}
		hitDel, err := f.s.Delete(f.ctx, jsontext.Value(`"`+string(tid)+`"`), jsontext.Value(`{"filter":{"field":"Amount","op":"gte","value":200},"maxRows":10}`), uuid.NewV7().String())
		if err != nil || hitDel.Status != "committed" {
			t.Fatalf("DeleteWhere multi match: %+v, %v", hitDel, err)
		}
		if hitDel.Items[0].Count == nil || *hitDel.Items[0].Count != 2 {
			t.Fatalf("expected deleteWhere count=2, got %+v", hitDel.Items[0])
		}
		var afterHitNode model.WorkspaceNode
		if err := h.Read().First(&afterHitNode, "id = ?", tid).Error; err != nil {
			t.Fatal(err)
		}
		if !afterHitNode.UpdatedAt.After(delPast) {
			t.Fatalf("expected deleteWhere hit to advance updated_at > %v, got %v", delPast, afterHitNode.UpdatedAt)
		}
		if afterHitNode.Revision != beforeDelNode.Revision {
			t.Fatalf("deleteWhere must not increment table node revision: %d != %d", afterHitNode.Revision, beforeDelNode.Revision)
		}
	})
}

func TestWave2TableSchemaIncludeSampleRespectsMaxPageBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		fields := make([]map[string]any, 0, 41)
		fields = append(fields, map[string]any{"name": "Name", "kind": "text", "primary": true})
		desc := strings.Repeat("d", 130)
		for i := 1; i <= 40; i++ {
			fields = append(fields, map[string]any{
				"name":        fmt.Sprintf("Col%02d", i),
				"kind":        "text",
				"description": desc,
			})
		}
		createRaw, err := json.Marshal(map[string]any{
			"path":        "/Wide/BudgetTable",
			"description": "Wide table for 32 KiB schema sample budget verification",
			"fields":      fields,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := f.s.CreateTable(f.ctx, createRaw, uuid.NewV7().String())
		if err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v, %v", res, err)
		}
		tid := res.Items[0].NodeID

		cellVal := strings.Repeat("x", 700)
		rows := make([]map[string]any, 0, 3)
		for r := 1; r <= 3; r++ {
			row := map[string]any{"Name": fmt.Sprintf("Row %d", r)}
			for i := 1; i <= 40; i++ {
				row[fmt.Sprintf("Col%02d", i)] = cellVal
			}
			rows = append(rows, row)
		}
		insRaw, err := json.Marshal(map[string]any{"rows": rows})
		if err != nil {
			t.Fatal(err)
		}
		insRes, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(tid)+`"`), insRaw, uuid.NewV7().String())
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("Insert wide rows: %+v, %v", insRes, err)
		}

		const maxPage = 32 << 10
		page1, err := f.s.TableSchema(f.ctx, jsontext.Value(`"`+string(tid)+`"`), jsontext.Value(`{"includeSample":3}`))
		if err != nil {
			t.Fatalf("TableSchema page 1: %v", err)
		}
		encoded1, err := json.Marshal(page1)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded1) > maxPage {
			t.Fatalf("TableSchema page 1 encoded size = %d > maxPage %d", len(encoded1), maxPage)
		}
		if page1.Complete || page1.NextCursor == "" {
			t.Fatalf("expected paginated wide schema with NextCursor, got complete=%v cursor=%q", page1.Complete, page1.NextCursor)
		}
		if len(page1.SampleRows) == 0 {
			t.Fatalf("expected at least 1 sample row on page 1")
		}
		page1FieldNames := make(map[string]bool, len(page1.Fields))
		for _, fld := range page1.Fields {
			page1FieldNames[fld.Name] = true
		}
		hasTruncated := false
		for _, sample := range page1.SampleRows {
			for key := range sample.Values {
				if !page1FieldNames[key] {
					t.Fatalf("sample row leaked field %q not present on schema page 1", key)
				}
			}
			if len(sample.TruncatedFields) > 0 {
				hasTruncated = true
			}
		}
		if !hasTruncated {
			t.Fatalf("expected 512B cell truncation markers in page 1 sample rows")
		}

		collected := make(map[base.WorkspaceFieldID]bool)
		for _, fld := range page1.Fields {
			collected[fld.ID] = true
		}
		cursor := page1.NextCursor
		for cursor != "" {
			reqRaw, err := json.Marshal(map[string]any{"cursor": cursor, "includeSample": 3})
			if err != nil {
				t.Fatal(err)
			}
			nextPage, err := f.s.TableSchema(f.ctx, jsontext.Value(`"`+string(tid)+`"`), reqRaw)
			if err != nil {
				t.Fatalf("TableSchema continuation: %v", err)
			}
			if len(nextPage.SampleRows) != 0 {
				t.Fatalf("continuation page must omit sampleRows, got %d", len(nextPage.SampleRows))
			}
			for _, fld := range nextPage.Fields {
				collected[fld.ID] = true
			}
			cursor = nextPage.NextCursor
		}
		if len(collected) != 41 {
			t.Fatalf("expected all 41 fields across schema pages, got %d", len(collected))
		}
	})
}

func TestExtractMarkdownHeadings(t *testing.T) {
	t.Parallel()
	md := "# Heading One\n\n```md\n# Inside Fence\nNot Setext\n===\n```\n\nSetext H2\n---------\n\n### Deep Heading ###\n"
	lines, headings := model.ExtractMarkdownHeadings(md)
	if lines != 12 {
		t.Fatalf("totalLines = %d, want 12", lines)
	}
	want := []model.MarkdownHeading{
		{Level: 1, Text: "Heading One", Line: 1},
		{Level: 2, Text: "Setext H2", Line: 9},
		{Level: 3, Text: "Deep Heading", Line: 12},
	}
	if !slices.Equal(headings, want) {
		t.Fatalf("headings = %+v, want %+v", headings, want)
	}
}
