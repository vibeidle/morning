package workspace_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func listIdentityRefs(t *testing.T, s *workspace.Service, identityURI string) []model.IdentityReference {
	t.Helper()
	refs, err := s.IdentityReferences(admin(t), identityURI, model.Page{Limit: 100})
	if err != nil {
		t.Fatalf("IdentityReferences(%s): %v", identityURI, err)
	}
	return refs
}

func countRawIdentityRefs(t *testing.T, handle *database.Handle, identityURI string) int64 {
	t.Helper()
	var n int64
	if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).Where("identity_uri = ?", identityURI).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func readIdentityRefCount(t *testing.T, handle *database.Handle, identityURI string) int64 {
	t.Helper()
	var row model.Identity
	if err := handle.Read().Where("identity_uri = ?", identityURI).First(&row).Error; err != nil {
		return 0
	}
	return row.RefCount
}

func TestACW1a3IdentityRefsAllSixMaintenancePathsAndRefCount(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "test", "w1a-refs-6paths")
		if err != nil {
			t.Fatal(err)
		}
		alice := seedIdentity(t, store, ch.ID, "alice", "Alice")
		nameless := seedIdentity(t, store, ch.ID, "nameless", "")
		if err := handle.Write().Delete(&model.Contact{}, "channel_id = ? AND id = ?", ch.ID, "nameless").Error; err != nil {
			t.Fatal(err)
		}
		aliceURI := alice.IdentityURI
		namelessURI := nameless.IdentityURI

		assertRefCount := func(label, idURI string, want int64) {
			t.Helper()
			if raw := countRawIdentityRefs(t, handle, idURI); raw != want {
				t.Fatalf("%s: raw refs(%s) = %d, want %d", label, idURI, raw, want)
			}
			if rc := readIdentityRefCount(t, handle, idURI); rc != want {
				t.Fatalf("%s: identities.ref_count(%s) = %d, want %d", label, idURI, rc, want)
			}
		}

		const t1Path = "/data/Contacts.data"
		res, err := s.CreateTable(ctx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "identity"},
				{"name": "Members", "kind": "identity", "config": {"multiple": true}}
			]
		}`, t1Path)), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("create t1: %+v %v", res, err)
		}
		ins, err := s.Insert(ctx, requestJSON(t, t1Path), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{"Name": "Deal A", "Owner": aliceURI, "Members": []string{aliceURI, namelessURI}},
				{"Name": "Deal B", "Owner": aliceURI},
				{"Name": "Deal C", "Owner": namelessURI},
			},
		}), "")
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert t1 rows: %+v %v", ins, err)
		}
		rowA, rowB, rowC := ins.Items[0].RowID, ins.Items[1].RowID, ins.Items[2].RowID
		if refs := listIdentityRefs(t, s, aliceURI); len(refs) != 2 {
			t.Fatalf("after insert alice grouped refs = %d (%+v), want 2", len(refs), refs)
		} else if len(refs[0].FieldNames) != 2 || len(refs[1].FieldNames) != 1 {
			t.Fatalf("after insert alice grouped fieldNames = %+v", refs)
		}
		assertRefCount("after insert", aliceURI, 3)
		assertRefCount("after insert nameless", namelessURI, 2)

		upd, err := s.Update(ctx, requestJSON(t, t1Path), requestJSON(t, map[string]any{
			"updates": []map[string]any{{"row": string(rowA), "set": map[string]any{"Members": []string{namelessURI}}}},
		}), "")
		if err != nil || upd.Status != "committed" {
			t.Fatalf("update rowA: %+v %v", upd, err)
		}
		assertRefCount("after update", aliceURI, 2)

		del1, err := s.Delete(ctx, requestJSON(t, t1Path), requestJSON(t, map[string]any{
			"rows": []map[string]any{{"row": string(rowB), "etag": ins.Items[1].ETag}},
		}), "")
		if err != nil || del1.Status != "committed" {
			t.Fatalf("exact delete rowB: %+v %v", del1, err)
		}
		assertRefCount("after exact delete", aliceURI, 1)

		delWhere, err := s.Delete(ctx, requestJSON(t, t1Path), requestJSON(t, map[string]any{
			"filter":  map[string]any{"field": "Name", "op": "eq", "value": "Deal A"},
			"maxRows": 10,
		}), "")
		if err != nil || delWhere.Status != "committed" {
			t.Fatalf("deleteWhere rowA: %+v %v", delWhere, err)
		}
		assertRefCount("after deleteWhere", aliceURI, 0)

		if refs := listIdentityRefs(t, s, namelessURI); len(refs) != 1 || refs[0].RowID != rowC {
			t.Fatalf("before convert nameless refs = %+v, want 1 ref on rowC", refs)
		}
		tbl1, err := s.ReadTable(ctx, requestJSON(t, t1Path))
		if err != nil {
			t.Fatal(err)
		}
		_, convReceipt, err := s.EditFields(ctx, requestJSON(t, t1Path), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl1.DefinitionETag,
			"ifTableMatch":     tbl1.TableETag,
			"force":            true,
			"ops":              []map[string]any{{"op": "convert", "field": "Owner", "to": map[string]any{"kind": "text"}}},
		}), "")
		if err != nil || convReceipt == nil || convReceipt.Status != "committed" {
			t.Fatalf("convert identity -> text: %+v %v", convReceipt, err)
		}
		assertRefCount("after identity->text convert", namelessURI, 0)

		ins2, err := s.Insert(ctx, requestJSON(t, t1Path), requestJSON(t, map[string]any{
			"rows": []map[string]any{{"Name": "Deal D", "Members": []string{aliceURI}}},
		}), "")
		if err != nil || ins2.Status != "committed" {
			t.Fatalf("insert Deal D: %+v %v", ins2, err)
		}
		assertRefCount("before removeField", aliceURI, 1)

		tbl1, err = s.ReadTable(ctx, requestJSON(t, t1Path))
		if err != nil {
			t.Fatal(err)
		}
		_, remReceipt, err := s.EditFields(ctx, requestJSON(t, t1Path), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl1.DefinitionETag,
			"ifTableMatch":     tbl1.TableETag,
			"force":            true,
			"ops":              []map[string]any{{"op": "remove", "field": "Members"}},
		}), "")
		if err != nil || remReceipt == nil || remReceipt.Status != "committed" {
			t.Fatalf("removeField Members: %+v %v", remReceipt, err)
		}
		assertRefCount("after removeField", aliceURI, 0)

		const t2Path = "/data/DropMe.data"
		if r, err := s.CreateTable(ctx, jsontext.Value(fmt.Sprintf(`{"path":%q,"fields":[{"name":"Title","kind":"text","primary":true},{"name":"Who","kind":"identity"}]}`, t2Path)), ""); err != nil || r.Status != "committed" {
			t.Fatalf("create t2: %+v %v", r, err)
		}
		if r, err := s.Insert(ctx, requestJSON(t, t2Path), requestJSON(t, map[string]any{"rows": []map[string]any{{"Title": "R", "Who": aliceURI}}}), ""); err != nil || r.Status != "committed" {
			t.Fatalf("insert t2: %+v %v", r, err)
		}
		assertRefCount("before dropTable", aliceURI, 1)

		tbl2, err := s.ReadTable(ctx, requestJSON(t, t2Path))
		if err != nil {
			t.Fatal(err)
		}
		_, dropReceipt, err := s.EditFields(ctx, requestJSON(t, t2Path), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl2.DefinitionETag,
			"ifTableMatch":     tbl2.TableETag,
			"force":            true,
			"ops":              []map[string]any{{"op": "dropTable"}},
		}), "")
		if err != nil || dropReceipt == nil || dropReceipt.Status != "committed" {
			t.Fatalf("dropTable: %+v %v", dropReceipt, err)
		}
		assertRefCount("after dropTable", aliceURI, 0)

		doc := save(t, s, "/data/notes.md", "Met [Alice]("+aliceURI+") today.\n")
		refs := listIdentityRefs(t, s, aliceURI)
		if len(refs) != 1 || refs[0].Kind != "document" || refs[0].NodeID != doc.Node.ID || refs[0].Path != "/data/notes.md" || refs[0].Title != "notes" || refs[0].Reference != uri.FormatFileURI(doc.Node.ID) {
			t.Fatalf("doc ref = %+v", refs)
		}
		assertRefCount("after doc save", aliceURI, 1)

		editRes, err := s.EditDocument(ctx, model.WorkspaceDocumentEdit{
			Path:    "/data/notes.md",
			IfMatch: doc.ETag,
			Edits:   []model.WorkspaceTextEdit{{OldText: "[Alice](" + aliceURI + ")", NewText: "nobody"}},
		})
		if err != nil || editRes.Status != "committed" {
			t.Fatalf("edit doc remove link: %+v %v", editRes, err)
		}
		assertRefCount("after doc edit remove link", aliceURI, 0)

		doc2, err := s.Read(ctx, model.WorkspaceTarget{Path: "/data/notes.md"})
		if err != nil {
			t.Fatal(err)
		}
		editRes2, err := s.EditDocument(ctx, model.WorkspaceDocumentEdit{
			Path:    "/data/notes.md",
			IfMatch: doc2.ETag,
			Edits:   []model.WorkspaceTextEdit{{OldText: "nobody", NewText: "[Alice](" + aliceURI + ")"}},
		})
		if err != nil || editRes2.Status != "committed" {
			t.Fatalf("edit doc re-add link: %+v %v", editRes2, err)
		}
		assertRefCount("before DeleteNode", aliceURI, 1)

		delPatch := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Delete File: /data/notes.md\n*** If Match: %s\n*** End Patch\n", rid(), editRes2.Items[0].ETag)
		if pr, err := s.ApplyPatch(ctx, delPatch); err != nil || pr.Status != "committed" {
			t.Fatalf("delete doc: %+v %v", pr, err)
		}
		assertRefCount("after DeleteNode", aliceURI, 0)

		mkdirPatch := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Atomic: patch\n*** Add Directory: /data/tree\n*** Add Directory: /data/tree/sub\n*** End Patch\n", rid())
		if pr, err := s.ApplyPatch(ctx, mkdirPatch); err != nil || pr.Status != "committed" {
			t.Fatalf("mkdir tree: %+v %v", pr, err)
		}
		save(t, s, "/data/tree/sub/doc.md", "See [Alice]("+aliceURI+")\n")
		if r, err := s.CreateTable(ctx, jsontext.Value(`{"path":"/data/tree/sub/t.data","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Who","kind":"identity"}]}`), ""); err != nil || r.Status != "committed" {
			t.Fatalf("create subtree table: %+v %v", r, err)
		}
		if r, err := s.Insert(ctx, requestJSON(t, "/data/tree/sub/t.data"), requestJSON(t, map[string]any{"rows": []map[string]any{{"Title": "S1", "Who": aliceURI}}}), ""); err != nil || r.Status != "committed" {
			t.Fatalf("insert subtree row: %+v %v", r, err)
		}
		assertRefCount("before DeleteSubtree", aliceURI, 2)

		treeNode, err := s.Read(ctx, model.WorkspaceTarget{Path: "/data/tree"})
		if err != nil {
			t.Fatal(err)
		}
		preview, _, err := s.DeleteSubtree(ctx, model.WorkspaceSubtreeDelete{
			NodeID:       treeNode.Node.ID,
			ExpectedPath: "/data/tree",
			Preview:      true,
		}, "")
		if err != nil || preview == nil {
			t.Fatalf("preview DeleteSubtree: %+v %v", preview, err)
		}
		_, subRes, err := s.DeleteSubtree(ctx, model.WorkspaceSubtreeDelete{
			NodeID:       treeNode.Node.ID,
			ExpectedPath: "/data/tree",
			IfMatch:      preview.ETag,
		}, "")
		if err != nil || subRes.Status != "committed" {
			t.Fatalf("execute DeleteSubtree: %+v %v", subRes, err)
		}
		assertRefCount("after DeleteSubtree", aliceURI, 0)
	})
}

func TestACW1a4MarkdownPipelineLinksStableETagAndAuthWithoutIdentityRow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "test", "w1a-md-links")
		if err != nil {
			t.Fatal(err)
		}
		otherCh, err := store.EnsureChannel(t.Context(), "test", "w1a-md-other")
		if err != nil {
			t.Fatal(err)
		}
		alice := seedIdentity(t, store, ch.ID, "alice", "Alice")
		unknownChURI := uri.FormatIdentityURI(string(base.NewChannelID()), model.IdentityKindContact, "missing")
		unobservedURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "unobserved_user")
		otherChURI := uri.FormatIdentityURI(string(otherCh.ID), model.IdentityKindContact, "secret_user")

		var cnt int64
		if err := handle.Read().Model(&model.Identity{}).Where("identity_uri = ?", unobservedURI).Count(&cnt).Error; err != nil || cnt != 0 {
			t.Fatalf("expected 0 identities rows for unobservedURI, got %d (err=%v)", cnt, err)
		}

		msgVariant := fmt.Sprintf("morning://channels/%s/sessions/room%%2F1/messages/msg:1@dc", ch.ID)
		canonicalMsg := uri.FormatMessageURI(string(ch.ID), "room/1", "msg:1@dc")
		sessVariant := fmt.Sprintf("morning://channels/%s/sessions/room:1@dc", ch.ID)
		canonicalSess := uri.FormatSessionURI(string(ch.ID), "room:1@dc")

		content := fmt.Sprintf(
			"Notes:\n- [Alice](%s)\n- [Missing](%s)\n- [Unobserved](%s)\n- [Msg](%s)\n- [Sess](%s)\n",
			alice.IdentityURI, unknownChURI, unobservedURI, msgVariant, sessVariant,
		)
		view1 := save(t, s, "/data/digest.md", content)

		for _, want := range []string{alice.IdentityURI, unknownChURI, unobservedURI, canonicalMsg, canonicalSess} {
			if !strings.Contains(view1.Node.Content, "]("+want+")") {
				t.Fatalf("displayed content missing canonical %q:\n%s", want, view1.Node.Content)
			}
		}
		if len(view1.Links) != 5 {
			t.Fatalf("links count = %d (%+v), want 5", len(view1.Links), view1.Links)
		}
		states := map[string]string{}
		for _, l := range view1.Links {
			states[l.Reference] = l.State
		}
		if states[alice.IdentityURI] != "resolved" || states[unknownChURI] != "broken" || states[unobservedURI] != "resolved" || states[canonicalMsg] != "resolved" || states[canonicalSess] != "resolved" {
			t.Fatalf("link states = %+v", states)
		}

		readerCtx := auth.WithPrincipal(t.Context(), auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_md_reader",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch.ID), ReadOnly: true}},
		}))
		refs, err := s.IdentityReferences(readerCtx, unobservedURI, model.Page{Limit: 10})
		if err != nil || len(refs) != 1 || refs[0].Path != "/data/digest.md" {
			t.Fatalf("reader IdentityReferences(unobservedURI) = %+v, err=%v", refs, err)
		}
		if _, err := s.IdentityReferences(readerCtx, otherChURI, model.Page{Limit: 10}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("reader IdentityReferences(otherChURI) err = %v, want ErrNotFound", err)
		}

		view2, err := s.Read(ctx, model.WorkspaceTarget{Path: "/data/digest.md"})
		if err != nil {
			t.Fatal(err)
		}
		if view2.ETag != view1.ETag {
			t.Fatalf("ETag drifted: %s != %s", view2.ETag, view1.ETag)
		}

		editRes, err := s.EditDocument(ctx, model.WorkspaceDocumentEdit{
			Path:    "/data/digest.md",
			IfMatch: view1.ETag,
			Edits:   []model.WorkspaceTextEdit{{OldText: "Notes:", NewText: "Daily Notes:"}},
		})
		if err != nil || editRes.Status != "committed" {
			t.Fatalf("doc.edit failed: %+v %v", editRes, err)
		}
	})
}

func TestIdentityRefsConvertIntoAndOutOfIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "test", "w1a-conv-identity")
		if err != nil {
			t.Fatal(err)
		}
		alice := seedIdentity(t, store, ch.ID, "org/u_alice", "Alice")
		nameless := seedIdentity(t, store, ch.ID, "u_noname", "")
		if err := handle.Write().Delete(&model.Contact{}, "channel_id = ? AND id = ?", ch.ID, "u_noname").Error; err != nil {
			t.Fatal(err)
		}
		aliceURI := alice.IdentityURI
		aliceVariant := strings.ReplaceAll(aliceURI, "%2F", "%2f")
		namelessURI := nameless.IdentityURI

		const tablePath = "/data/ConvertOwners.data"
		created, err := s.CreateTable(ctx, jsontext.Value(fmt.Sprintf(`{"path":%q,"fields":[{"name":"Title","kind":"text","primary":true},{"name":"Owner","kind":"text"},{"name":"Link","kind":"url"},{"name":"Owners","kind":"text"}]}`, tablePath)), "")
		if err != nil || created.Status != "committed" {
			t.Fatalf("create table: %+v %v", created, err)
		}
		tableID := created.Items[0].NodeID

		ins, err := s.Insert(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{"Title": "Canonical", "Owner": aliceURI, "Link": aliceURI, "Owners": aliceURI},
				{"Title": "Variant", "Owner": aliceVariant, "Link": aliceVariant},
				{"Title": "Nameless", "Owner": namelessURI},
			},
		}), "")
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert rows: %+v %v", ins, err)
		}
		canonRowID := ins.Items[0].RowID
		canonRowETag := ins.Items[0].ETag
		variantRowID := ins.Items[1].RowID
		namelessRowID := ins.Items[2].RowID

		tbl, err := s.ReadTable(ctx, requestJSON(t, tablePath))
		if err != nil {
			t.Fatal(err)
		}
		var ownerFieldID, linkFieldID, ownersFieldID base.WorkspaceFieldID
		for _, field := range tbl.Fields {
			switch field.Name {
			case "Owner":
				ownerFieldID = field.ID
			case "Link":
				linkFieldID = field.ID
			case "Owners":
				ownersFieldID = field.ID
			}
		}

		preview, _, err := s.EditFields(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"preview":          true,
			"ops":              []map[string]any{{"op": "convert", "field": "Owner", "to": map[string]any{"kind": "identity"}}},
		}), "")
		if err != nil || preview == nil {
			t.Fatalf("preview text->identity: %+v %v", preview, err)
		}
		if preview.RequiresClear || preview.Counts.ClearCount != 0 || preview.Counts.Convertible != 3 || preview.Counts.AffectedRows != 3 {
			t.Fatalf("unexpected text->identity preview impact: %+v", preview)
		}

		_, convReceipt, err := s.EditFields(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"ops":              []map[string]any{{"op": "convert", "field": "Owner", "to": map[string]any{"kind": "identity"}}},
		}), "")
		if err != nil || convReceipt == nil || convReceipt.Status != "committed" {
			t.Fatalf("convert text->identity without force: %+v %v", convReceipt, err)
		}
		if n := countRawIdentityRefs(t, handle, aliceURI); n != 2 {
			t.Fatalf("after text->identity alice raw refs = %d, want 2", n)
		}
		if rc := readIdentityRefCount(t, handle, aliceURI); rc != 2 {
			t.Fatalf("after text->identity alice ref_count = %d, want 2", rc)
		}
		aliceRefs := listIdentityRefs(t, s, aliceURI)
		if len(aliceRefs) != 2 {
			t.Fatalf("after text->identity alice refs = %+v, want 2", aliceRefs)
		}
		seenRows := map[base.WorkspaceRowID]bool{}
		for _, ref := range aliceRefs {
			if ref.Kind != "row" || ref.NodeID != tableID || ref.FieldID != ownerFieldID {
				t.Fatalf("unexpected alice ref: %+v", ref)
			}
			seenRows[ref.RowID] = true
		}
		if !seenRows[canonRowID] || !seenRows[variantRowID] {
			t.Fatalf("expected both canonRowID and variantRowID in alice refs, got %+v", aliceRefs)
		}
		namelessRefs := listIdentityRefs(t, s, namelessURI)
		if len(namelessRefs) != 1 || namelessRefs[0].RowID != namelessRowID || namelessRefs[0].FieldID != ownerFieldID {
			t.Fatalf("after text->identity nameless refs = %+v", namelessRefs)
		}
		queried, err := s.Rows(ctx, requestJSON(t, tablePath), jsontext.Value(`{"limit":10}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range queried.Items {
			if row.RowID == canonRowID {
				if row.ETag != canonRowETag {
					t.Fatalf("canonical row ETag changed on value-preserving text->identity: got %q want %q", row.ETag, canonRowETag)
				}
				if string(row.Values[string(ownerFieldID)]) != fmt.Sprintf("%q", aliceURI) {
					t.Fatalf("canonical cell value = %s, want %q", row.Values[string(ownerFieldID)], aliceURI)
				}
			}
			if row.RowID == variantRowID && string(row.Values[string(ownerFieldID)]) != fmt.Sprintf("%q", aliceURI) {
				t.Fatalf("variant cell value = %s, want %q", row.Values[string(ownerFieldID)], aliceURI)
			}
		}

		tbl, err = s.ReadTable(ctx, requestJSON(t, tablePath))
		if err != nil {
			t.Fatal(err)
		}
		_, urlReceipt, err := s.EditFields(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"ops": []map[string]any{
				{"op": "convert", "field": "Link", "to": map[string]any{"kind": "identity"}},
				{"op": "convert", "field": "Owners", "to": map[string]any{"kind": "identity", "config": map[string]any{"multiple": true}}},
			},
		}), "")
		if err != nil || urlReceipt == nil || urlReceipt.Status != "committed" {
			t.Fatalf("convert url->identity & text->identity(multiple): %+v %v", urlReceipt, err)
		}
		aliceRefs = listIdentityRefs(t, s, aliceURI)
		if len(aliceRefs) != 2 {
			t.Fatalf("after url->identity & text->identity(multiple) alice grouped refs = %+v (len %d), want 2", aliceRefs, len(aliceRefs))
		}
		fieldHits := map[string]int{}
		for _, ref := range aliceRefs {
			for _, name := range ref.FieldNames {
				fieldHits[name]++
			}
		}
		if fieldHits["Owner"] != 2 || fieldHits["Link"] != 2 || fieldHits["Owners"] != 1 {
			t.Fatalf("unexpected grouped field hits: %+v (refs=%+v)", fieldHits, aliceRefs)
		}
		_, _, _ = ownerFieldID, linkFieldID, ownersFieldID

		tbl, err = s.ReadTable(ctx, requestJSON(t, tablePath))
		if err != nil {
			t.Fatal(err)
		}
		_, backReceipt, err := s.EditFields(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"ops": []map[string]any{
				{"op": "convert", "field": "Owner", "to": map[string]any{"kind": "text"}},
				{"op": "convert", "field": "Link", "to": map[string]any{"kind": "text"}},
				{"op": "convert", "field": "Owners", "to": map[string]any{"kind": "text"}},
			},
		}), "")
		if err != nil || backReceipt == nil || backReceipt.Status != "committed" {
			t.Fatalf("convert identity->text: %+v %v", backReceipt, err)
		}
		if n := countRawIdentityRefs(t, handle, aliceURI); n != 0 || readIdentityRefCount(t, handle, aliceURI) != 0 {
			t.Fatalf("after identity->text alice refs=%d ref_count=%d, want 0", n, readIdentityRefCount(t, handle, aliceURI))
		}
		if n := countRawIdentityRefs(t, handle, namelessURI); n != 0 || readIdentityRefCount(t, handle, namelessURI) != 0 {
			t.Fatalf("after identity->text nameless refs=%d ref_count=%d, want 0", n, readIdentityRefCount(t, handle, namelessURI))
		}

		const mixedPath = "/data/ConvertMixed.data"
		if r, err := s.CreateTable(ctx, jsontext.Value(fmt.Sprintf(`{"path":%q,"fields":[{"name":"Title","kind":"text","primary":true},{"name":"Owner","kind":"text"}]}`, mixedPath)), ""); err != nil || r.Status != "committed" {
			t.Fatalf("create mixed table: %+v %v", r, err)
		}
		mixedIns, err := s.Insert(ctx, requestJSON(t, mixedPath), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{"Title": "Valid", "Owner": aliceURI},
				{"Title": "Invalid", "Owner": "not-an-identity"},
			},
		}), "")
		if err != nil || mixedIns.Status != "committed" {
			t.Fatalf("insert mixed rows: %+v %v", mixedIns, err)
		}
		mixedTbl, err := s.ReadTable(ctx, requestJSON(t, mixedPath))
		if err != nil {
			t.Fatal(err)
		}
		_, refused, err := s.EditFields(ctx, requestJSON(t, mixedPath), requestJSON(t, map[string]any{
			"ifDefinitionETag": mixedTbl.DefinitionETag,
			"ops":              []map[string]any{{"op": "convert", "field": "Owner", "to": map[string]any{"kind": "identity"}}},
		}), "")
		if err != nil || refused == nil || refused.Error == nil || refused.Error.Code != "force_required" || refused.Error.Impact == nil || refused.Error.Impact.Counts.ClearCount != 1 {
			t.Fatalf("expected force_required on invalid mixed row: %+v %v", refused, err)
		}
		_, forced, err := s.EditFields(ctx, requestJSON(t, mixedPath), requestJSON(t, map[string]any{
			"ifDefinitionETag": mixedTbl.DefinitionETag,
			"ifTableMatch":     refused.Error.Impact.TableETag,
			"force":            true,
			"ops":              []map[string]any{{"op": "convert", "field": "Owner", "to": map[string]any{"kind": "identity"}}},
		}), "")
		if err != nil || forced == nil || forced.Status != "committed" {
			t.Fatalf("forced mixed convert: %+v %v", forced, err)
		}
		mixedRefs := listIdentityRefs(t, s, aliceURI)
		if len(mixedRefs) != 1 || mixedRefs[0].RowID != mixedIns.Items[0].RowID {
			t.Fatalf("after forced mixed convert alice refs = %+v, want valid row only", mixedRefs)
		}
	})
}

func TestFrozenIdentityKindCanonicalizesTableAndMarkdownRefs(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "frozen-kind-refs")
		if err != nil {
			t.Fatal(err)
		}
		frozen := seedIdentity(t, store, ch.ID, "shared_src", "Frozen Contact")
		frozenContactURI := frozen.IdentityURI
		conflictingGroupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "shared_src")

		const tablePath = "/data/FrozenRefs.data"
		res, err := s.CreateTable(ctx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "identity"},
				{"name": "Members", "kind": "identity", "config": {"multiple": true}}
			]
		}`, tablePath)), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("create table: %+v %v", res, err)
		}
		tbl, err := s.ReadTable(ctx, requestJSON(t, tablePath))
		if err != nil {
			t.Fatal(err)
		}
		var ownerFID base.WorkspaceFieldID
		for _, f := range tbl.Fields {
			if f.Name == "Owner" {
				ownerFID = f.ID
			}
		}

		ins, err := s.Insert(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{
					"Title":   "Row 1",
					"Owner":   conflictingGroupURI,
					"Members": []string{conflictingGroupURI, frozenContactURI},
				},
			},
		}), "")
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert conflicting kind row: %+v %v", ins, err)
		}
		rowID := ins.Items[0].RowID
		rowETag := ins.Items[0].ETag

		exact, err := s.Exact(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"rows": []string{string(rowID)}}))
		if err != nil || len(exact.Items) != 1 || exact.Items[0].Row == nil {
			t.Fatalf("exact row: %+v %v", exact, err)
		}
		var storedOwner string
		if err := json.Unmarshal(exact.Items[0].Row.Values[string(ownerFID)], &storedOwner); err != nil || storedOwner != frozenContactURI {
			t.Fatalf("stored Owner = %s (%v), want frozen %q", exact.Items[0].Row.Values[string(ownerFID)], err, frozenContactURI)
		}
		if n := countRawIdentityRefs(t, handle, conflictingGroupURI); n != 0 {
			t.Fatalf("conflicting group URI leaked %d rows into workspace_identity_refs", n)
		}
		if rc := readIdentityRefCount(t, handle, frozenContactURI); rc != 2 {
			t.Fatalf("after table insert frozen ref_count = %d, want 2", rc)
		}

		docView := save(t, s, "/data/frozen-link.md", "Linked [Frozen]("+conflictingGroupURI+").\n")
		if !strings.Contains(docView.Node.Content, "]("+frozenContactURI+")") || strings.Contains(docView.Node.Content, conflictingGroupURI) {
			t.Fatalf("markdown content did not canonicalize to frozen URI: %s", docView.Node.Content)
		}
		if len(docView.Links) != 1 || docView.Links[0].Reference != frozenContactURI {
			t.Fatalf("markdown link reference = %+v, want %q", docView.Links, frozenContactURI)
		}
		if n := countRawIdentityRefs(t, handle, conflictingGroupURI); n != 0 {
			t.Fatalf("after markdown save conflicting group URI has %d refs, want 0", n)
		}
		if rc := readIdentityRefCount(t, handle, frozenContactURI); rc != 3 {
			t.Fatalf("after markdown save frozen ref_count = %d, want 3", rc)
		}

		dirRows, err := store.SearchDirectory(t.Context(), model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			MatchNote:        true,
		}, model.Page{Limit: 20})
		if err != nil || len(dirRows) != 1 || dirRows[0].IdentityURI != frozenContactURI || dirRows[0].RefCount != 3 || dirRows[0].Tier != 0 {
			t.Fatalf("directory row mismatch: %+v err=%v", dirRows, err)
		}

		if refs := listIdentityRefs(t, s, frozenContactURI); len(refs) != 2 {
			t.Fatalf("IdentityReferences(frozenContactURI) = %d (%+v), want 2", len(refs), refs)
		}
		if refs := listIdentityRefs(t, s, conflictingGroupURI); len(refs) != 2 {
			t.Fatalf("IdentityReferences(conflictingGroupURI) = %d (%+v), want 2", len(refs), refs)
		}

		if delRes, err := s.Delete(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"rows": []map[string]any{{"row": string(rowID), "etag": rowETag}},
		}), ""); err != nil || delRes.Status != "committed" {
			t.Fatalf("delete row: %+v %v", delRes, err)
		}
		delPatch := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Delete File: /data/frozen-link.md\n*** If Match: %s\n*** End Patch\n", rid(), docView.ETag)
		if pr, err := s.ApplyPatch(ctx, delPatch); err != nil || pr.Status != "committed" {
			t.Fatalf("delete doc: %+v %v", pr, err)
		}
		if rc := readIdentityRefCount(t, handle, frozenContactURI); rc != 0 {
			t.Fatalf("after cleanup frozen ref_count = %d, want 0", rc)
		}
	})
}

func TestWrongKindMarkdownLinkOnLiveGroupMemberProducesSingleDirectoryRow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "wrong-kind-member")
		if err != nil {
			t.Fatal(err)
		}
		agentCh, err := store.EnsureChannel(t.Context(), "claude-code", "agent-no-note")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(t.Context(), model.Group{
			ChannelID:   ch.ID,
			ID:          "room1",
			DisplayName: "Room One",
			SortName:    "room1",
		}, []model.GroupMember{
			{ChannelID: ch.ID, GroupID: "room1", ContactID: "stranger", DisplayName: "Stranger One", SortName: "stranger one"},
		}); err != nil {
			t.Fatal(err)
		}

		wrongGroupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "stranger")
		wantContactURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "stranger")

		docView := save(t, s, "/data/wrong-kind.md", "Met [S]("+wrongGroupURI+").\n")
		if !strings.Contains(docView.Node.Content, "]("+wantContactURI+")") || strings.Contains(docView.Node.Content, wrongGroupURI) {
			t.Fatalf("markdown link did not resolve live group member to contact URI: %s", docView.Node.Content)
		}
		if n := countRawIdentityRefs(t, handle, wrongGroupURI); n != 0 {
			t.Fatalf("wrong group URI leaked %d refs into workspace_identity_refs", n)
		}
		if rc := readIdentityRefCount(t, handle, wantContactURI); rc != 1 {
			t.Fatalf("contact ref_count = %d, want 1", rc)
		}

		dirRows, err := store.SearchDirectory(t.Context(), model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			IncludeMembers:   true,
			MatchNote:        true,
		}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		var strangerRows []model.DirectoryEntry
		for _, r := range dirRows {
			if r.SourceID == "stranger" {
				strangerRows = append(strangerRows, r)
			}
		}
		if len(strangerRows) != 1 || strangerRows[0].Kind != model.IdentityKindContact || strangerRows[0].IdentityURI != wantContactURI || strangerRows[0].Orphaned || strangerRows[0].RefCount != 1 {
			t.Fatalf("stranger directory rows = %+v, want 1 non-orphaned contact row with uri=%q refCount=1", strangerRows, wantContactURI)
		}

		agentURI := uri.FormatIdentityURI(string(agentCh.ID), model.IdentityKindContact, "subagent")
		if _, err := store.UpsertIdentityNote(t.Context(), agentURI, "should reject", model.IdentityNoteSourceHuman); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("UpsertIdentityNote on local coding agent channel err = %v, want ErrNotFound", err)
		}
	})
}
