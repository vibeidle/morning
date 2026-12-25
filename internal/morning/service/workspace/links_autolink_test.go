package workspace

import (
	"strings"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestEmptyLabelLinksNormalizeToAutolinksAndPreloadRefs(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		ch, err := store.EnsureChannel(t.Context(), "discord", "autolink-test")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(t.Context(), model.Contact{
			ChannelID: ch.ID,
			ID:        "u_alice",
			Name:      "Alice Live",
		}); err != nil {
			t.Fatal(err)
		}
		aliceURI := "morning://channels/" + string(ch.ID) + "/contacts/u_alice"

		targetDoc, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/collections/notes/target.md",
			IfNoneMatch: "*",
			Content:     "# Target\n",
		})
		if err != nil {
			t.Fatal(err)
		}
		targetFileID := mustStatus(t, targetDoc, "").NodeID
		targetFileURI := "morning://files/" + string(targetFileID)

		tableID, _ := f.table("/collections/notes/items.data", `{"fields":[{"name":"Title","kind":"text","primary":true}]}`)
		rowRes := mustStatus(t, f.batch("", insert(tableID, record{"Title": "Row Alpha"})), "")
		rowID := rowRes.RowID
		rowURI := "morning://tables/" + string(tableID) + "/rows/" + string(rowID)

		rawContent := strings.Join([]string{
			"参与者：[]( " + aliceURI + " )的发言",
			"纯空标签：[](" + aliceURI + ")的总结",
			"文档：[ ](/collections/notes/target.md) 和 [](" + targetFileURI + ")",
			"表行：[](/collections/notes/items.data#" + string(rowID) + ")",
			"保留自定义：[自定义标题](/collections/notes/target.md)",
		}, "\n")

		written, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/collections/notes/report.md",
			IfNoneMatch: "*",
			Content:     rawContent,
		})
		if err != nil {
			t.Fatal(err)
		}
		writeItem := mustStatus(t, written, "")

		view, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/collections/notes/report.md"})
		if err != nil {
			t.Fatal(err)
		}
		if view.ETag != writeItem.ETag {
			t.Fatalf("write ETag %q != read ETag %q", writeItem.ETag, view.ETag)
		}

		if !strings.Contains(view.Node.Content, "<"+aliceURI+">的总结") {
			t.Fatalf("expected empty identity link rewritten to autolink, got:\n%s", view.Node.Content)
		}
		if !strings.Contains(view.Node.Content, "<"+targetFileURI+">") {
			t.Fatalf("expected empty file link rewritten to autolink, got:\n%s", view.Node.Content)
		}
		if !strings.Contains(view.Node.Content, "<"+rowURI+">") {
			t.Fatalf("expected empty row link rewritten to autolink, got:\n%s", view.Node.Content)
		}
		if !strings.Contains(view.Node.Content, "[自定义标题](/collections/notes/target.md)") {
			t.Fatalf("expected custom-label link preserved, got:\n%s", view.Node.Content)
		}

		if view.Refs == nil {
			t.Fatal("expected view.Refs to be populated")
		}
		if got, ok := view.Refs.Identities[aliceURI]; !ok || got.Name != "Alice Live" {
			t.Fatalf("expected identity ref preloaded for autolink, got %+v", view.Refs.Identities)
		}
		if got, ok := view.Refs.Files[targetFileID]; !ok || got.Path != "/collections/notes/target.md" {
			t.Fatalf("expected file ref preloaded for autolink, got %+v", view.Refs.Files)
		}
		if got, ok := view.Refs.Rows[rowID]; !ok || got.Title != "Row Alpha" {
			t.Fatalf("expected row ref preloaded for autolink, got %+v", view.Refs.Rows)
		}

		idRefs, err := f.s.IdentityReferences(f.ctx, aliceURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(idRefs) != 1 || idRefs[0].Path != "/collections/notes/report.md" {
			t.Fatalf("expected reverse identity ref for report.md, got %+v", idRefs)
		}

		directContent := "Direct <" + aliceURI + ">的报告 <" + targetFileURI + "> <" + rowURI + ">"
		directWrite, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/collections/notes/direct.md",
			IfNoneMatch: "*",
			Content:     directContent,
		})
		if err != nil {
			t.Fatal(err)
		}
		mustStatus(t, directWrite, "")
		directView, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/collections/notes/direct.md"})
		if err != nil {
			t.Fatal(err)
		}
		if directView.Refs == nil ||
			directView.Refs.Identities[aliceURI].Name != "Alice Live" ||
			directView.Refs.Files[targetFileID].Path != "/collections/notes/target.md" ||
			directView.Refs.Rows[rowID].Title != "Row Alpha" {
			t.Fatalf("expected direct autolinks to preload all refs, got %+v", directView.Refs)
		}
		idRefs2, err := f.s.IdentityReferences(f.ctx, aliceURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(idRefs2) != 2 {
			t.Fatalf("expected 2 reverse identity refs, got %+v", idRefs2)
		}
	})
}
