package workspace

import (
	"encoding/json/jsontext"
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
		delRes, err := f.s.Delete(f.ctx, jsontext.Value(`"`+string(tempTblID)+`"`), jsontext.Value(`{"filter":{"field":"Name","op":"eq","value":"RowDrop"},"maxRows":5}`), uuid.NewV7().String())
		if err != nil || delRes.Status != "committed" {
			t.Fatalf("deleteWhere RowDrop: %+v, %v", delRes, err)
		}
		afterDelBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range afterDelBL.Items {
			if item.SourceRowID == tempIns.Items[1].RowID {
				t.Fatalf("ghost backlink remained after deleteWhere: %+v", item)
			}
		}

		convReq := f.edits(tempTblID, record{"op": "convert", "field": "Note", "to": record{"kind": "number"}})
		convImpact := f.fieldPreview(tempTblID, convReq)
		f.fieldCommit(tempTblID, confirmation(convReq, convImpact, true), "")
		afterConvBL, err := f.s.Backlinks(f.ctx, model.WorkspaceBacklinksInput{TargetKind: "node", TargetID: string(targetDocID)})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range afterConvBL.Items {
			if item.SourceNodeID == tempTblID {
				t.Fatalf("ghost backlink remained after text->number conversion: %+v", item)
			}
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
