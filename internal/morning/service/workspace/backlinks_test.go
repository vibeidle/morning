package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave3BacklinksCoreScenariosAndIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		targetDocRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Targets/Spec",
			Content:     "# Target Spec\nSelf ref morning://files/placeholder\n",
			IfNoneMatch: "*",
		})
		if err != nil || targetDocRes.Status != "committed" {
			t.Fatalf("create target doc: %+v, %v", targetDocRes, err)
		}
		targetDocID := targetDocRes.Items[0].NodeID

		targetDocView, err := f.s.Read(f.ctx, model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: targetDocID}})
		if err != nil {
			t.Fatal(err)
		}
		selfEdit, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID: uuid.NewV7().String(),
			Ref:       &model.WorkspaceBinding{NodeID: targetDocID, AdmissionPath: "/Targets/Spec"},
			Content:   "# Target Spec\nSelf link [me](morning://files/" + string(targetDocID) + ")\n",
			IfMatch:   targetDocView.ETag,
		})
		if err != nil || selfEdit.Status != "committed" {
			t.Fatalf("update target doc with self link: %+v, %v", selfEdit, err)
		}

		targetTblRes, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path":"/Targets/Projects",
			"description":"Projects master table",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Notes","kind":"text"}
			]
		}`), uuid.NewV7().String())
		if err != nil || targetTblRes.Status != "committed" {
			t.Fatalf("create target table: %+v, %v", targetTblRes, err)
		}
		targetTblID := targetTblRes.Items[0].NodeID

		targetRowIns, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(targetTblID)+`"`), jsontext.Value(`{"rows":[{"Name":"Apollo","Notes":"Core initiative"}]}`), uuid.NewV7().String())
		if err != nil || targetRowIns.Status != "committed" {
			t.Fatalf("insert target row: %+v, %v", targetRowIns, err)
		}
		targetRowID := targetRowIns.Items[0].RowID

		targetFileID := base.NewFileID()
		now := time.Now().UTC()
		if err := store.CreateFile(t.Context(), &model.File{
			ID:               targetFileID,
			Role:             model.FileRoleManaged,
			OriginKind:       model.FileOriginLocal,
			Name:             "diagram.png",
			Ext:              ".png",
			Size:             128,
			MimeType:         "image/png",
			Status:           model.FileStatusSuccess,
			PrimaryStorageID: "disk",
			CreatedAt:        now,
			UpdatedAt:        now,
		}); err != nil {
			t.Fatal(err)
		}

		srcTblRes, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path":"/Sources/WorkItems",
			"description":"Links [TargetSpec](morning://files/`+string(targetDocID)+`) in table description",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Project","kind":"relation","config":{"table":"`+string(targetTblID)+`"}},
				{"name":"DocRef","kind":"file"},
				{"name":"Files","kind":"attachment"},
				{"name":"Body","kind":"text"},
				{"name":"Origin","kind":"session"}
			]
		}`), uuid.NewV7().String())
		if err != nil || srcTblRes.Status != "committed" {
			t.Fatalf("create source table: %+v, %v", srcTblRes, err)
		}
		srcTblID := srcTblRes.Items[0].NodeID

		srcRowIns, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(srcTblID)+`"`), jsontext.Value(`{
			"rows":[
				{
					"Title":"Public Task",
					"Project":"`+string(targetRowID)+`",
					"DocRef":"`+string(targetDocID)+`",
					"Files":["`+string(targetFileID)+`"],
					"Body":"See [Apollo](morning://tables/`+string(targetTblID)+`/rows/`+string(targetRowID)+`) and ![pic](media://`+string(targetFileID)+`)",
					"Origin":"morning://channels/ch_allowed/sessions/s1"
				},
				{
					"Title":"Secret Channel Task",
					"Project":"`+string(targetRowID)+`",
					"DocRef":"`+string(targetDocID)+`",
					"Files":["`+string(targetFileID)+`"],
					"Body":"Confidential link morning://files/`+string(targetDocID)+`",
					"Origin":"morning://channels/ch_secret/sessions/s9"
				}
			]
		}`), uuid.NewV7().String())
		if err != nil || srcRowIns.Status != "committed" {
			t.Fatalf("insert source rows: %+v, %v", srcRowIns, err)
		}
		publicRowID := srcRowIns.Items[0].RowID
		secretRowID := srcRowIns.Items[1].RowID

		docTableLinkRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID: uuid.NewV7().String(),
			Path:      "/Sources/Overview",
			Content: "# Overview\n\n" +
				"Discusses [Projects](morning://files/" + string(targetTblID) + ") and " +
				"[Spec](morning://files/" + string(targetDocID) + ") and ![img](media://" + string(targetFileID) + ").\n\n" +
				"Also mentions morning://channels/ch_secret/sessions/s77 right next to [Spec](morning://files/" + string(targetDocID) + ").\n",
			IfNoneMatch: "*",
		})
		if err != nil || docTableLinkRes.Status != "committed" {
			t.Fatalf("create overview doc: %+v, %v", docTableLinkRes, err)
		}
		overviewDocID := docTableLinkRes.Items[0].NodeID

		docRowLinkRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Sources/RowMention",
			Content:     "Tracking [Apollo Row](morning://tables/" + string(targetTblID) + "/rows/" + string(targetRowID) + ") directly.\n",
			IfNoneMatch: "*",
		})
		if err != nil || docRowLinkRes.Status != "committed" {
			t.Fatalf("create row mention doc: %+v, %v", docRowLinkRes, err)
		}
		rowMentionDocID := docRowLinkRes.Items[0].NodeID

		codeOnlyRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID: uuid.NewV7().String(),
			Path:      "/Sources/CodeOnly",
			Content: "# Code examples\n\n```markdown\n[Fake](morning://files/" + string(targetDocID) + ")\n" +
				"morning://tables/" + string(targetTblID) + "/rows/" + string(targetRowID) + "\n" +
				"media://" + string(targetFileID) + "\n```\n\nInline `morning://files/" + string(targetDocID) + "` and `media://" + string(targetFileID) + "`.\n",
			IfNoneMatch: "*",
		})
		if err != nil || codeOnlyRes.Status != "committed" {
			t.Fatalf("create code-only doc: %+v, %v", codeOnlyRes, err)
		}
		codeOnlyDocID := codeOnlyRes.Items[0].NodeID

		if err := h.Write().Create(&model.ChatMessage{
			ID:        "msg_chat_ref_1",
			SessionID: "s1",
			Type:      "text",
			Content:   "Chat mentions morning://files/" + string(targetDocID) + " and media://" + string(targetFileID),
			Time:      now,
		}).Error; err != nil {
			t.Fatal(err)
		}

		docBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatalf("backlinks targetDoc: %v", err)
		}
		docSources := map[string]model.WorkspaceBacklinkItem{}
		for _, item := range docBL.Items {
			key := backlinkSourceKey(item.SourceKind, item.SourceNodeID, item.SourceRowID)
			docSources[key] = item
		}
		if _, hasSelf := docSources[backlinkSourceKey("document", targetDocID, "")]; hasSelf {
			t.Fatalf("self-reference must be excluded")
		}
		if _, hasCode := docSources[backlinkSourceKey("document", codeOnlyDocID, "")]; hasCode {
			t.Fatalf("fenced/inline code-only document must not be reported as backlink")
		}
		if _, ok := docSources[backlinkSourceKey("document", overviewDocID, "")]; !ok {
			t.Fatalf("expected Overview document backlink, got %+v", docBL.Items)
		}
		if _, ok := docSources[backlinkSourceKey("table", srcTblID, "")]; !ok {
			t.Fatalf("expected WorkItems table description backlink, got %+v", docBL.Items)
		}
		if pubItem, ok := docSources[backlinkSourceKey("row", srcTblID, publicRowID)]; !ok || pubItem.ReferenceKind != "relation" {
			t.Fatalf("expected Public Task row file-ref backlink with referenceKind=relation, got %+v", pubItem)
		}
		if _, ok := docSources[backlinkSourceKey("row", srcTblID, secretRowID)]; !ok {
			t.Fatalf("expected admin to see Secret Channel Task backlink")
		}
		if docBL.Total != 4 {
			t.Fatalf("expected exactly 4 admin backlinks for targetDoc (no chat, no code-only, no self), got %d: %+v", docBL.Total, docBL.Items)
		}

		tblNodeBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetTblID)})
		if err != nil {
			t.Fatalf("backlinks targetTable node: %v", err)
		}
		if tblNodeBL.Total != 1 || tblNodeBL.Items[0].SourceNodeID != overviewDocID {
			t.Fatalf("targetKind=node on table must match ONLY table-level link (not row links or schema relation edges), got %+v", tblNodeBL.Items)
		}

		rowBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "row", TargetID: string(targetTblID), TargetRowID: targetRowID})
		if err != nil {
			t.Fatalf("backlinks targetRow: %v", err)
		}
		rowKeys := make([]string, 0, len(rowBL.Items))
		for _, item := range rowBL.Items {
			rowKeys = append(rowKeys, backlinkSourceKey(item.SourceKind, item.SourceNodeID, item.SourceRowID))
		}
		if slices.Contains(rowKeys, backlinkSourceKey("document", overviewDocID, "")) {
			t.Fatalf("targetKind=row must NOT include table-level link from Overview")
		}
		if !slices.Contains(rowKeys, backlinkSourceKey("document", rowMentionDocID, "")) ||
			!slices.Contains(rowKeys, backlinkSourceKey("row", srcTblID, publicRowID)) ||
			!slices.Contains(rowKeys, backlinkSourceKey("row", srcTblID, secretRowID)) {
			t.Fatalf("unexpected targetRow backlinks: %+v", rowBL.Items)
		}

		fileBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "file", TargetID: string(targetFileID)})
		if err != nil {
			t.Fatalf("backlinks targetFile: %v", err)
		}
		if fileBL.Total != 3 {
			t.Fatalf("expected 3 backlinks for managed file (Overview + 2 attachment rows, no code-only/chat), got %+v", fileBL.Items)
		}
		for _, item := range fileBL.Items {
			if item.SourceKind == "row" && item.ReferenceKind != "attachment" {
				t.Fatalf("expected attachment referenceKind for attachment row, got %+v", item)
			}
		}

		page1, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID), Limit: 2})
		if err != nil || len(page1.Items) != 2 || !page1.HasMore || page1.NextAfter == "" {
			t.Fatalf("expected page1 of 2 with hasMore=true, got %+v, err=%v", page1, err)
		}
		page2, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID), Limit: 2, After: page1.NextAfter})
		if err != nil || len(page2.Items) != 2 || page2.HasMore {
			t.Fatalf("expected page2 of 2 with hasMore=false, got %+v, err=%v", page2, err)
		}

		readerCtx := auth.WithPrincipal(t.Context(), &auth.Principal{
			Subject:            "reader-key",
			Kind:               auth.APIKey,
			APIKeyID:           "reader-key",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: "ch_allowed", ReadOnly: true}},
		})
		readerDocBL, err := f.s.Backlinks(readerCtx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatalf("reader backlinks: %v", err)
		}
		for _, item := range readerDocBL.Items {
			if item.SourceRowID == secretRowID || strings.Contains(item.SourceRowTitle, "Secret Channel") {
				t.Fatalf("unauthorized channel source row leaked to non-admin: %+v", item)
			}
			if strings.Contains(item.Excerpt, "ch_secret") {
				t.Fatalf("unredacted channel URI leaked in excerpt: %q", item.Excerpt)
			}
			if utf8.RuneCountInString(item.Excerpt) > maxBacklinkExcerpt {
				t.Fatalf("excerpt exceeded %d runes: %d", maxBacklinkExcerpt, utf8.RuneCountInString(item.Excerpt))
			}
		}
		overviewOnlyRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Sources/RedactionCheck",
			Content:     "Prefix context morning://channels/ch_secret/sessions/s88 links [Spec](morning://files/" + string(targetDocID) + ") suffix.\n",
			IfNoneMatch: "*",
		})
		if err != nil || overviewOnlyRes.Status != "committed" {
			t.Fatalf("create redaction check doc: %+v, %v", overviewOnlyRes, err)
		}
		redactionCheckID := overviewOnlyRes.Items[0].NodeID
		readerAfterRedact, err := f.s.Backlinks(readerCtx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		foundRedacted := false
		for _, item := range readerAfterRedact.Items {
			if item.SourceNodeID == redactionCheckID {
				foundRedacted = true
				if strings.Contains(item.Excerpt, "ch_secret") || !strings.Contains(item.Excerpt, "morning://redacted/") {
					t.Fatalf("expected redacted URI in non-admin excerpt, got %q", item.Excerpt)
				}
			}
		}
		if !foundRedacted {
			t.Fatalf("expected RedactionCheck backlink in non-admin response")
		}

		currentTargetDoc, err := f.s.Read(f.ctx, model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: targetDocID}})
		if err != nil {
			t.Fatal(err)
		}
		mvRes, err := f.s.Move(f.ctx, model.WorkspaceMove{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Targets/Spec",
			Destination: "/Targets/MovedSpec",
			IfMatch:     currentTargetDoc.ETag,
		})
		if err != nil || mvRes.Status != "committed" {
			t.Fatalf("move target doc: %+v, %v", mvRes, err)
		}
		afterMoveBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil || afterMoveBL.Total < 4 {
			t.Fatalf("backlinks must survive target move via stable ID, got %+v, err=%v", afterMoveBL, err)
		}

		linkOnlyTblRes, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path":"/Sources/TempLinks",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Note","kind":"text"}
			]
		}`), uuid.NewV7().String())
		if err != nil || linkOnlyTblRes.Status != "committed" {
			t.Fatalf("create TempLinks table: %+v, %v", linkOnlyTblRes, err)
		}
		tempTblID := linkOnlyTblRes.Items[0].NodeID
		tempIns, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(tempTblID)+`"`), jsontext.Value(`{
			"rows":[
				{"Name":"RowKeep","Note":"Link morning://files/`+string(targetDocID)+`"},
				{"Name":"RowDrop","Note":"Link morning://files/`+string(targetDocID)+`"}
			]
		}`), uuid.NewV7().String())
		if err != nil || tempIns.Status != "committed" {
			t.Fatalf("insert TempLinks rows: %+v, %v", tempIns, err)
		}
		rowKeepID := tempIns.Items[0].RowID
		rowDropID := tempIns.Items[1].RowID
		countTempRows := func(items []model.WorkspaceBacklinkItem) []base.WorkspaceRowID {
			out := []base.WorkspaceRowID{}
			for _, item := range items {
				if item.SourceNodeID == tempTblID {
					out = append(out, item.SourceRowID)
				}
			}
			return out
		}
		beforeDelBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		beforeTemp := countTempRows(beforeDelBL.Items)
		if len(beforeTemp) != 2 || !slices.Contains(beforeTemp, rowKeepID) || !slices.Contains(beforeTemp, rowDropID) {
			t.Fatalf("M2 pre-delete: expected both bare-URI rows (2 -> 1 -> 0), got %v", beforeTemp)
		}

		delRes, err := f.s.Delete(f.ctx, jsontext.Value(`"`+string(tempTblID)+`"`), jsontext.Value(`{"filter":{"field":"Name","op":"eq","value":"RowDrop"},"maxRows":5}`), uuid.NewV7().String())
		if err != nil || delRes.Status != "committed" {
			t.Fatalf("deleteWhere RowDrop: %+v, %v", delRes, err)
		}
		afterDelBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		afterDelTemp := countTempRows(afterDelBL.Items)
		if len(afterDelTemp) != 1 || afterDelTemp[0] != rowKeepID {
			t.Fatalf("M2 post-delete: expected exactly [RowKeep], got %v", afterDelTemp)
		}

		convReq := f.edits(tempTblID, record{"op": "convert", "field": "Note", "to": record{"kind": "number"}})
		convImpact := f.fieldPreview(tempTblID, convReq)
		f.fieldCommit(tempTblID, confirmation(convReq, convImpact, true), "")
		afterConvBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		if afterConvTemp := countTempRows(afterConvBL.Items); len(afterConvTemp) != 0 {
			t.Fatalf("M2 post-convert: ghost backlink remained after text->number conversion: %v", afterConvTemp)
		}

		subDocRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/TrashFolder/ChildNote",
			Content:     "References [Spec](morning://files/" + string(targetDocID) + ")\n",
			IfNoneMatch: "*",
		})
		if err != nil || subDocRes.Status != "committed" {
			t.Fatalf("create subtree doc: %+v, %v", subDocRes, err)
		}
		subDocID := subDocRes.Items[0].NodeID
		beforeSubBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		hasSubBefore := false
		for _, item := range beforeSubBL.Items {
			if item.SourceNodeID == subDocID {
				hasSubBefore = true
			}
		}
		if !hasSubBefore {
			t.Fatalf("expected ChildNote backlink before DeleteSubtree")
		}
		trashFolder, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/TrashFolder"})
		if err != nil {
			t.Fatal(err)
		}
		previewSub, _, err := f.s.DeleteSubtree(f.ctx, model.WorkspaceSubtreeDelete{
			NodeID:       trashFolder.Node.ID,
			ExpectedPath: "/TrashFolder",
			Preview:      true,
		}, "")
		if err != nil || previewSub == nil {
			t.Fatalf("preview DeleteSubtree: %+v, %v", previewSub, err)
		}
		_, delSubRes, err := f.s.DeleteSubtree(f.ctx, model.WorkspaceSubtreeDelete{
			NodeID:       previewSub.NodeID,
			ExpectedPath: previewSub.Path,
			IfMatch:      previewSub.ETag,
		}, uuid.NewV7().String())
		if err != nil || delSubRes.Status != "committed" {
			t.Fatalf("DeleteSubtree: %+v, %v", delSubRes, err)
		}
		afterSubBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range afterSubBL.Items {
			if item.SourceNodeID == subDocID {
				t.Fatalf("ghost backlink remained after recursive DeleteSubtree: %+v", item)
			}
		}
	})
}

func TestWave3BacklinksReworkM1ToM5AndExcerptPolish(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		hubRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/Hub",
			Content:     "# Hub\n",
			IfNoneMatch: "*",
		})
		if err != nil || hubRes.Status != "committed" {
			t.Fatalf("write Hub: %+v, %v", hubRes, err)
		}
		hubID := hubRes.Items[0].NodeID

		targetTblRes, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path":"/Rework/TargetTbl",
			"fields":[
				{"name":"Name","kind":"text","primary":true}
			]
		}`), uuid.NewV7().String())
		if err != nil || targetTblRes.Status != "committed" {
			t.Fatalf("create TargetTbl: %+v, %v", targetTblRes, err)
		}
		targetTblID := targetTblRes.Items[0].NodeID
		targetRowIns, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(targetTblID)+`"`), jsontext.Value(`{"rows":[{"Name":"Goal"}]}`), uuid.NewV7().String())
		if err != nil || targetRowIns.Status != "committed" {
			t.Fatalf("insert TargetTbl row: %+v, %v", targetRowIns, err)
		}
		targetRowID := targetRowIns.Items[0].RowID

		targetFileID := base.NewFileID()
		now := time.Now().UTC()
		if err := store.CreateFile(t.Context(), &model.File{
			ID:               targetFileID,
			Role:             model.FileRoleManaged,
			OriginKind:       model.FileOriginLocal,
			Name:             "diagram.png",
			Ext:              ".png",
			Size:             512,
			MimeType:         "image/png",
			Status:           model.FileStatusSuccess,
			PrimaryStorageID: "disk",
			CreatedAt:        now,
			UpdatedAt:        now,
		}); err != nil {
			t.Fatalf("create managed file: %v", err)
		}

		bareNodeDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/BareNode",
			Content:     "Plain bare node link morning://files/" + string(hubID) + " right here.\n",
			IfNoneMatch: "*",
		})
		if err != nil || bareNodeDoc.Status != "committed" {
			t.Fatalf("write BareNode: %+v, %v", bareNodeDoc, err)
		}
		bareRowDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/BareRow",
			Content:     "Plain bare row link morning://tables/" + string(targetTblID) + "/rows/" + string(targetRowID) + ".\n",
			IfNoneMatch: "*",
		})
		if err != nil || bareRowDoc.Status != "committed" {
			t.Fatalf("write BareRow: %+v, %v", bareRowDoc, err)
		}
		bareFileDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/BareFile",
			Content:     "Plain bare media link media://" + string(targetFileID) + " inline.\n",
			IfNoneMatch: "*",
		})
		if err != nil || bareFileDoc.Status != "committed" {
			t.Fatalf("write BareFile: %+v, %v", bareFileDoc, err)
		}
		indentedCodeDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/IndentedCodeOnly",
			Content:     "Code only:\n\n    morning://files/" + string(hubID) + "\n    morning://tables/" + string(targetTblID) + "/rows/" + string(targetRowID) + "\n    media://" + string(targetFileID) + "\n",
			IfNoneMatch: "*",
		})
		if err != nil || indentedCodeDoc.Status != "committed" {
			t.Fatalf("write IndentedCodeOnly: %+v, %v", indentedCodeDoc, err)
		}

		extHostDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/ExternalHostFile",
			Content:     "External [Link](https://example.invalid/files/" + string(targetFileID) + ") and bare https://example.invalid/files/" + string(targetFileID) + " and //example.invalid/files/" + string(targetFileID) + " and example.invalid/files/" + string(targetFileID) + ".\n",
			IfNoneMatch: "*",
		})
		if err != nil || extHostDoc.Status != "committed" {
			t.Fatalf("write ExternalHostFile: %+v, %v", extHostDoc, err)
		}
		localPathDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/LocalPathFile",
			Content:     "Hosted [Local](/files/" + string(targetFileID) + ") image.\n",
			IfNoneMatch: "*",
		})
		if err != nil || localPathDoc.Status != "committed" {
			t.Fatalf("write LocalPathFile: %+v, %v", localPathDoc, err)
		}

		readableDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/ReadableExcerpt",
			Content:     "See [Architecture Spec](morning://files/" + string(hubID) + ") before rollout.\n\n```go\nsecretFencedSnippet()\n```\n",
			IfNoneMatch: "*",
		})
		if err != nil || readableDoc.Status != "committed" {
			t.Fatalf("write ReadableExcerpt: %+v, %v", readableDoc, err)
		}
		readableDocID := readableDoc.Items[0].NodeID

		nodeBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(hubID)})
		if err != nil {
			t.Fatal(err)
		}
		if nodeBL.Total != 2 {
			t.Fatalf("M2/code: expected 2 node backlinks (BareNode + ReadableExcerpt, excluding IndentedCodeOnly), got %+v", nodeBL.Items)
		}
		for _, item := range nodeBL.Items {
			if item.SourceNodeID == readableDocID {
				if !strings.Contains(item.Excerpt, "Architecture Spec") || strings.Contains(item.Excerpt, "morning://files/") || strings.Contains(item.Excerpt, "secretFencedSnippet") {
					t.Fatalf("excerpt readability polish failed: %q", item.Excerpt)
				}
			}
		}

		rowBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "row", TargetID: string(targetTblID), TargetRowID: targetRowID})
		if err != nil {
			t.Fatal(err)
		}
		if rowBL.Total != 1 || rowBL.Items[0].SourceNodeID != bareRowDoc.Items[0].NodeID {
			t.Fatalf("M2 bare row: expected [BareRow], got %+v", rowBL.Items)
		}

		fileBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "file", TargetID: string(targetFileID)})
		if err != nil {
			t.Fatal(err)
		}
		fileSources := make([]base.WorkspaceNodeID, 0, len(fileBL.Items))
		for _, item := range fileBL.Items {
			fileSources = append(fileSources, item.SourceNodeID)
		}
		if fileBL.Total != 2 || !slices.Contains(fileSources, bareFileDoc.Items[0].NodeID) || !slices.Contains(fileSources, localPathDoc.Items[0].NodeID) {
			t.Fatalf("M2/M5 file backlinks: expected [BareFile, LocalPathFile] only (no ExternalHostFile/IndentedCodeOnly), got %+v", fileBL.Items)
		}

		ftTblRes, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path":"/Rework/FullTextBoundary",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Body","kind":"text"}
			],
			"fullText":["Title"]
		}`), uuid.NewV7().String())
		if err != nil || ftTblRes.Status != "committed" {
			t.Fatalf("create FullTextBoundary table: %+v, %v", ftTblRes, err)
		}
		ftTblID := ftTblRes.Items[0].NodeID
		ftIns, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(ftTblID)+`"`), jsontext.Value(`{
			"rows":[
				{
					"Title":"Points to [Row](morning://tables/`+string(targetTblID)+`/rows/`+string(targetRowID)+`)",
					"Body":"Points to [Table](morning://files/`+string(targetTblID)+`)"
				}
			]
		}`), uuid.NewV7().String())
		if err != nil || ftIns.Status != "committed" {
			t.Fatalf("insert FullTextBoundary row: %+v, %v", ftIns, err)
		}
		ftRowID := ftIns.Items[0].RowID

		rowQueryM3, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "row", TargetID: string(targetTblID), TargetRowID: targetRowID})
		if err != nil {
			t.Fatal(err)
		}
		hasM3Row := false
		for _, item := range rowQueryM3.Items {
			if item.SourceRowID == ftRowID {
				hasM3Row = true
			}
		}
		if !hasM3Row {
			t.Fatalf("M3: expected Title row link to appear in row backlinks, got %+v", rowQueryM3.Items)
		}
		tableQueryM3Before, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetTblID)})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range tableQueryM3Before.Items {
			if item.SourceRowID == ftRowID {
				t.Fatalf("M3: non-fullText Body column leaked into table backlinks: %+v", item)
			}
		}
		ftView, err := f.s.Read(f.ctx, model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: ftTblID}})
		if err != nil || ftView.Definition == nil {
			t.Fatalf("read FullTextBoundary table: %+v, %v", ftView, err)
		}
		f.editDefinition(ftTblID, func(d *model.TableDefinition) {
			d.FullText = []base.WorkspaceFieldID{ftView.Definition.Fields[0].ID, ftView.Definition.Fields[1].ID}
		})
		tableQueryM3After, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetTblID)})
		if err != nil {
			t.Fatal(err)
		}
		foundBodyAfter := false
		for _, item := range tableQueryM3After.Items {
			if item.SourceRowID == ftRowID && item.SourceFieldName == "Body" {
				foundBodyAfter = true
			}
		}
		if !foundBodyAfter {
			t.Fatalf("M3: expected Body column backlink after enabling Body in fullText, got %+v", tableQueryM3After.Items)
		}

		vsDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/ViewScopeRedact",
			Content:     "Context morning://channels/ch_allowed/sessions/s10 references [Hub](morning://files/" + string(hubID) + ").\n",
			IfNoneMatch: "*",
		})
		if err != nil || vsDoc.Status != "committed" {
			t.Fatalf("write ViewScopeRedact: %+v, %v", vsDoc, err)
		}
		vsDocID := vsDoc.Items[0].NodeID
		vsPrincipal := &auth.Principal{
			Subject:            "plugin-user",
			Kind:               auth.APIKey,
			APIKeyID:           "plugin-user",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: "ch_allowed", ReadOnly: true}},
		}
		restrictedVSCtx := model.WithViewScope(auth.WithPrincipal(t.Context(), vsPrincipal), &model.ViewScope{
			Kind:        model.ViewScopeKindPlugin,
			Principal:   vsPrincipal,
			Permissions: model.NewPluginPermissionSet([]string{model.PluginPermLibraryRead}),
		})
		vsBL, err := f.s.Backlinks(restrictedVSCtx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(hubID)})
		if err != nil {
			t.Fatal(err)
		}
		foundVSDoc := false
		for _, item := range vsBL.Items {
			if item.SourceNodeID == vsDocID {
				foundVSDoc = true
				if strings.Contains(item.Excerpt, "ch_allowed") || !strings.Contains(item.Excerpt, "morning://redacted/") {
					t.Fatalf("M1 ViewScope: expected ch_allowed URI to be redacted under channel-less ViewScope, got %q", item.Excerpt)
				}
			}
		}
		if !foundVSDoc {
			t.Fatalf("M1 ViewScope: expected ViewScopeRedact doc in results")
		}

		m4DocRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/BatchTarget",
			Content:     "# Batch Target\n",
			IfNoneMatch: "*",
		})
		if err != nil || m4DocRes.Status != "committed" {
			t.Fatalf("write BatchTarget: %+v, %v", m4DocRes, err)
		}
		m4TargetID := m4DocRes.Items[0].NodeID
		m4TblRes, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path":"/Rework/BatchRows",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Body","kind":"text"}
			]
		}`), uuid.NewV7().String())
		if err != nil || m4TblRes.Status != "committed" {
			t.Fatalf("create BatchRows: %+v, %v", m4TblRes, err)
		}
		m4TblID := m4TblRes.Items[0].NodeID
		var distractorRows []map[string]any
		for i := range 25 {
			distractorRows = append(distractorRows, map[string]any{
				"Name": fmt.Sprintf("Noise %02d", i),
				"Body": "sample " + string(m4TargetID),
			})
		}
		distractorRows = append(distractorRows, map[string]any{
			"Name": "Last Link",
			"Body": "Real [Target](morning://files/" + string(m4TargetID) + ")",
		})
		rawBatchPayload, err := json.Marshal(map[string]any{"rows": distractorRows})
		if err != nil {
			t.Fatal(err)
		}
		m4Ins, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(m4TblID)+`"`), jsontext.Value(rawBatchPayload), uuid.NewV7().String())
		if err != nil || m4Ins.Status != "committed" {
			t.Fatalf("insert BatchRows: %+v, %v", m4Ins, err)
		}
		lastLinkRowID := m4Ins.Items[len(m4Ins.Items)-1].RowID
		f.s.backlinkBatchSize = 8
		m4BL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(m4TargetID)})
		f.s.backlinkBatchSize = 0
		if err != nil {
			t.Fatal(err)
		}
		if m4BL.Total != 1 || len(m4BL.Items) != 1 || m4BL.Items[0].SourceRowID != lastLinkRowID {
			t.Fatalf("M4: expected trailing Last Link across multi-batch candidate scan with total=1, got %+v", m4BL)
		}

		sameTSDocRes, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/Rework/SameTSTarget",
			Content:     "# Same TS\n",
			IfNoneMatch: "*",
		})
		if err != nil || sameTSDocRes.Status != "committed" {
			t.Fatalf("write SameTSTarget: %+v, %v", sameTSDocRes, err)
		}
		sameTSTargetID := sameTSDocRes.Items[0].NodeID
		sameTSTblRes, err := f.s.CreateTable(f.ctx, jsontext.Value(`{
			"path":"/Rework/SameTSRows",
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Body","kind":"text"}
			]
		}`), uuid.NewV7().String())
		if err != nil || sameTSTblRes.Status != "committed" {
			t.Fatalf("create SameTSRows: %+v, %v", sameTSTblRes, err)
		}
		sameTSTblID := sameTSTblRes.Items[0].NodeID
		var tsRows []map[string]any
		for i := range 9 {
			tsRows = append(tsRows, map[string]any{
				"Name": fmt.Sprintf("Row %02d", i),
				"Body": "Link [Target](morning://files/" + string(sameTSTargetID) + ")",
			})
		}
		rawTSPayload, err := json.Marshal(map[string]any{"rows": tsRows})
		if err != nil {
			t.Fatal(err)
		}
		tsIns, err := f.s.Insert(f.ctx, jsontext.Value(`"`+string(sameTSTblID)+`"`), jsontext.Value(rawTSPayload), uuid.NewV7().String())
		if err != nil || tsIns.Status != "committed" {
			t.Fatalf("insert SameTSRows: %+v, %v", tsIns, err)
		}
		wantRowIDs := make([]base.WorkspaceRowID, 0, len(tsIns.Items))
		for _, item := range tsIns.Items {
			wantRowIDs = append(wantRowIDs, item.RowID)
		}
		slices.Sort(wantRowIDs)
		fixedTime := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
		if err := h.Write().Model(&model.WorkspaceRow{}).Where("table_id = ?", sameTSTblID).Update("updated_at", fixedTime).Error; err != nil {
			t.Fatalf("pin identical updated_at: %v", err)
		}
		gotRowIDs := []base.WorkspaceRowID{}
		after := ""
		for pageNum := range 10 {
			pg, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{
				TargetKind: "node",
				TargetID:   string(sameTSTargetID),
				Limit:      2,
				After:      after,
			})
			if err != nil {
				t.Fatalf("same-timestamp page %d: %v", pageNum, err)
			}
			if pg.Total != 9 {
				t.Fatalf("same-timestamp page %d total=%d want 9", pageNum, pg.Total)
			}
			for _, item := range pg.Items {
				gotRowIDs = append(gotRowIDs, item.SourceRowID)
			}
			if !pg.HasMore {
				break
			}
			after = pg.NextAfter
		}
		slices.Sort(gotRowIDs)
		if !slices.Equal(gotRowIDs, wantRowIDs) {
			t.Fatalf("same-timestamp paginated row IDs = %v, want %v", gotRowIDs, wantRowIDs)
		}
	})
}
