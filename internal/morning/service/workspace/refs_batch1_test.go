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
)

func TestBatch1UnifiedContractKeysRefsAndNoDisplay(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)

		chA := model.Channel{
			ID:          base.NewChannelID(),
			Name:        "Discord Work",
			ChannelType: "discord",
			AccountID:   "dc_work",
		}
		if err := h.Write().Create(&chA).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{
			ChannelID: chA.ID,
			ID:        "u_alice",
			Name:      "Alice Zhang",
			AvatarURL: "https://example.invalid/alice.png",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Group{
			ChannelID: chA.ID,
			ID:        "room_eng",
			Name:      "Engineering Room",
		}).Error; err != nil {
			t.Fatal(err)
		}
		keyID := base.NewAPIKeyID()
		if err := h.Write().Create(&model.APIKey{
			ID:    keyID,
			Name:  "Sync Bot",
			Key:   "mk_test_" + string(keyID),
			Admin: true,
		}).Error; err != nil {
			t.Fatal(err)
		}

		nestedDoc := save(t, s, "/projects/2026/q4/Summary.md", "# Summary\n")
		aliceURI := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "u_alice")
		sessURI := uri.FormatSessionURI(string(chA.ID), "room_eng")
		msgURI := uri.FormatMessageURI(string(chA.ID), "room_eng", "msg_001")

		ownerTblRes, err := s.CreateTable(ctx, requestJSON(t, map[string]any{
			"path": "/projects/2026/Owners.data",
			"fields": []map[string]any{
				{"name": "DocRef", "kind": "file", "primary": true},
				{"name": "Person", "kind": "identity"},
			},
		}), rid())
		if err != nil || ownerTblRes.Status != "committed" {
			t.Fatalf("create owners table: %+v %v", ownerTblRes, err)
		}
		ownerTblID := ownerTblRes.Items[0].NodeID

		botCtx := auth.WithPrincipal(t.Context(), &auth.Principal{
			Kind:          auth.APIKey,
			Subject:       string(keyID),
			APIKeyID:      string(keyID),
			Admin:         true,
			AllChannels:   true,
			WorkspaceRead: true,
		})
		ownerInsert, err := s.Insert(botCtx, requestJSON(t, ownerTblID), requestJSON(t, map[string]any{
			"rows": []map[string]any{{
				"DocRef": "morning://files/" + string(nestedDoc.Node.ID),
				"Person": aliceURI,
			}},
		}), rid())
		if err != nil || ownerInsert.Status != "committed" {
			t.Fatalf("insert owner row: %+v %v", ownerInsert, err)
		}
		ownerRowID := ownerInsert.Items[0].RowID

		mainTblRes, err := s.CreateTable(ctx, requestJSON(t, map[string]any{
			"path": "/projects/2026/Ledger.data",
			"fields": []map[string]any{
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "identity"},
				{"name": "Evidence", "kind": "message"},
				{"name": "Room", "kind": "session"},
				{"name": "SpecDoc", "kind": "file"},
				{"name": "Link", "kind": "relation", "config": map[string]any{"table": string(ownerTblID)}},
				{"name": "Status", "kind": "select", "config": map[string]any{"options": []map[string]any{{"name": "Open", "color": "green"}}}},
				{"name": "Author", "kind": "createdBy"},
			},
		}), rid())
		if err != nil || mainTblRes.Status != "committed" {
			t.Fatalf("create ledger table: %+v %v", mainTblRes, err)
		}
		mainTblID := mainTblRes.Items[0].NodeID
		mainDef, err := s.ReadTable(ctx, requestJSON(t, mainTblID))
		if err != nil {
			t.Fatal(err)
		}
		fieldIDByName := map[string]base.WorkspaceFieldID{}
		for _, f := range mainDef.Fields {
			fieldIDByName[f.Name] = f.ID
		}

		ins, err := s.Insert(botCtx, requestJSON(t, mainTblID), requestJSON(t, map[string]any{
			"rows": []map[string]any{{
				"Title":    "Launch checklist",
				"Owner":    aliceURI,
				"Evidence": msgURI,
				"Room":     sessURI,
				"SpecDoc":  "morning://files/" + string(nestedDoc.Node.ID),
				"Link":     string(ownerRowID),
				"Status":   "Open",
			}},
		}), rid())
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert ledger row: %+v %v", ins, err)
		}

		idPage, err := s.Rows(ctx, requestJSON(t, mainTblID), jsontext.Value(`{"includeMeta":true}`))
		if err != nil || len(idPage.Items) != 1 {
			t.Fatalf("Rows(id): %+v %v", idPage, err)
		}
		idRaw, _ := json.Marshal(idPage)
		if strings.Contains(string(idRaw), `"display"`) {
			t.Fatalf("Rows(id) must not emit display: %s", idRaw)
		}
		if len(idPage.Fields) != 8 || idPage.Fields[0].ID != fieldIDByName["Title"] || idPage.Fields[0].Name != "Title" || idPage.Fields[0].Kind != "text" {
			t.Fatalf("unexpected field headers: %+v", idPage.Fields)
		}
		if string(idPage.Items[0].Values[string(fieldIDByName["Title"])]) != `"Launch checklist"` {
			t.Fatalf("expected ID-keyed values, got %+v", idPage.Items[0].Values)
		}
		if idPage.Refs == nil {
			t.Fatalf("expected populated refs")
		}
		if got := idPage.Refs.Identities[aliceURI]; got.Name != "Alice Zhang" || got.ChannelName != "Discord Work" || got.Kind != "contact" || got.SourceID != "u_alice" || got.AvatarURL != "https://example.invalid/alice.png" {
			t.Fatalf("unexpected identity ref: %+v", got)
		}
		if got := idPage.Refs.Sessions[sessURI]; got.Name != "Engineering Room" || got.ChannelName != "Discord Work" {
			t.Fatalf("unexpected session ref: %+v", got)
		}
		if got := idPage.Refs.Files[nestedDoc.Node.ID]; got.Path != "/projects/2026/q4/Summary.md" || got.Kind != "document" {
			t.Fatalf("unexpected file ref from recursive CTE: %+v", got)
		}
		if got := idPage.Refs.Rows[ownerRowID]; got.TableID != ownerTblID || got.Title != "/projects/2026/q4/Summary.md" {
			t.Fatalf("unexpected relation row ref (depth-1 file primary): %+v", got)
		}
		if got := idPage.Refs.Principals[string(keyID)]; got.Name != "Sync Bot" {
			t.Fatalf("unexpected principal ref: %+v", got)
		}
		if len(idPage.Refs.Options) != 1 {
			t.Fatalf("expected 1 hit option in refs.options, got %+v", idPage.Refs.Options)
		}

		namePage, err := s.Rows(ctx, requestJSON(t, mainTblID), jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(namePage.Items) != 1 {
			t.Fatalf("Rows(name): %+v %v", namePage, err)
		}
		if string(namePage.Items[0].Values["Title"]) != `"Launch checklist"` || string(namePage.Items[0].Values["Owner"]) != fmt.Sprintf("%q", aliceURI) {
			t.Fatalf("expected name-keyed values, got %+v", namePage.Items[0].Values)
		}
		if namePage.Refs == nil || namePage.Refs.Identities[aliceURI].Name != "Alice Zhang" {
			t.Fatalf("expected refs on name-keyed page: %+v", namePage.Refs)
		}

		noRefsPage, err := s.Rows(ctx, requestJSON(t, mainTblID), jsontext.Value(`{"fields":["Evidence"],"refs":false}`))
		if err != nil || len(noRefsPage.Items) != 1 || noRefsPage.Refs != nil {
			t.Fatalf("Rows(refs:false) must omit refs: %+v %v", noRefsPage, err)
		}
		noRefsRaw, _ := json.Marshal(noRefsPage)
		if strings.Contains(string(noRefsRaw), `"refs"`) {
			t.Fatalf("Rows(refs:false) JSON must omit refs: %s", noRefsRaw)
		}

		if _, err := s.Rows(ctx, requestJSON(t, mainTblID), jsontext.Value(`{"keys":"bogus"}`)); err == nil {
			t.Fatalf("expected invalid keys error")
		}
	})
}

func TestBatch1DocumentReadRefsListNoLinksAndEditRoundtrip(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)

		chA := model.Channel{ID: base.NewChannelID(), Name: "Slack", ChannelType: "slack", AccountID: "a"}
		chB := model.Channel{ID: base.NewChannelID(), Name: "Secret", ChannelType: "discord", AccountID: "b"}
		if err := h.Write().Create(&chA).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&chB).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{ChannelID: chA.ID, ID: "u1", Name: "Alice"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{ChannelID: chB.ID, ID: "u2", Name: "Bob Secret"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Group{ChannelID: chA.ID, ID: "g1", Name: "Product"}).Error; err != nil {
			t.Fatal(err)
		}

		aliceURI := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "u1")
		bobURI := uri.FormatIdentityURI(string(chB.ID), model.IdentityKindContact, "u2")
		msgA := uri.FormatMessageURI(string(chA.ID), "g1", "m1")

		target := save(t, s, "/reports/Target.md", "Target body\n")
		content := fmt.Sprintf("# Report\n\nOwner: [Alice](%s) and [Bob](%s)\n\nEvidence: %s\n\nSee [Target](/reports/Target.md).\n", aliceURI, bobURI, msgA)
		writeRes, err := s.WriteFile(ctx, model.WorkspaceFileWrite{
			RequestID:   rid(),
			Path:        "/reports/Weekly.md",
			IfNoneMatch: "*",
			Content:     content,
		})
		if err != nil || writeRes.Status != "committed" {
			t.Fatalf("WriteFile: %+v %v", writeRes, err)
		}

		readAdmin, err := s.Read(ctx, model.WorkspaceTarget{Path: "/reports/Weekly.md"})
		if err != nil {
			t.Fatal(err)
		}
		if readAdmin.ETag != writeRes.Items[0].ETag {
			t.Fatalf("ETag mismatch after WriteFile: read=%q write=%q", readAdmin.ETag, writeRes.Items[0].ETag)
		}
		if readAdmin.Refs == nil || readAdmin.Refs.Identities[aliceURI].Name != "Alice" || readAdmin.Refs.Identities[bobURI].Name != "Bob Secret" {
			t.Fatalf("admin doc Read refs identities = %+v", readAdmin.Refs)
		}
		sessA := uri.FormatSessionURI(string(chA.ID), "g1")
		if readAdmin.Refs.Sessions[sessA].Name != "Product" {
			t.Fatalf("admin doc Read bare message URI session ref = %+v", readAdmin.Refs.Sessions)
		}
		if readAdmin.Refs.Files[target.Node.ID].Path != "/reports/Target.md" || readAdmin.Refs.Files[target.Node.ID].Kind != "document" {
			t.Fatalf("admin doc Read file ref = %+v", readAdmin.Refs.Files)
		}

		chACtx := auth.WithPrincipal(t.Context(), auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_cha",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chA.ID), ReadOnly: true}},
		}))
		readScoped, err := s.Read(chACtx, model.WorkspaceTarget{Path: "/reports/Weekly.md"})
		if err != nil {
			t.Fatal(err)
		}
		scopedRaw, _ := json.Marshal(readScoped)
		if strings.Contains(string(scopedRaw), "Bob Secret") || strings.Contains(string(scopedRaw), string(chB.ID)) {
			t.Fatalf("scoped doc Read leaked chB: %s", scopedRaw)
		}
		if readScoped.Refs == nil || readScoped.Refs.Identities[aliceURI].Name != "Alice" {
			t.Fatalf("scoped doc Read missing chA ref: %+v", readScoped.Refs)
		}
		if _, leaked := readScoped.Refs.Identities[bobURI]; leaked {
			t.Fatalf("scoped doc Read leaked chB into refs: %+v", readScoped.Refs.Identities)
		}

		listed, err := s.List(ctx, model.WorkspaceTarget{Path: "/reports"}, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		foundWeekly := false
		for _, child := range listed {
			if child.Path == "/reports/Weekly.md" {
				foundWeekly = true
				if child.ETag != "" {
					t.Fatalf("List document ETag = %q, want empty (call Read before writing)", child.ETag)
				}
				if len(child.Links) != 0 || child.Refs != nil || child.Node.Content != "" {
					t.Fatalf("List child must omit content/links/refs: %+v", child)
				}
			}
		}
		if !foundWeekly {
			t.Fatalf("Weekly.md not found in List: %+v", listed)
		}

		editRes, err := s.EditDocument(ctx, model.WorkspaceDocumentEdit{
			RequestID: rid(),
			Path:      "/reports/Weekly.md",
			IfMatch:   readAdmin.ETag,
			Edits: []model.WorkspaceTextEdit{
				{OldText: "# Report", NewText: "# Weekly Report"},
			},
		})
		if err != nil || editRes.Status != "committed" {
			t.Fatalf("EditDocument: %+v %v", editRes, err)
		}
		afterEdit, err := s.Read(ctx, model.WorkspaceTarget{Path: "/reports/Weekly.md"})
		if err != nil {
			t.Fatal(err)
		}
		if afterEdit.ETag != editRes.Items[0].ETag {
			t.Fatalf("post-edit ETag mismatch: read=%q edit=%q", afterEdit.ETag, editRes.Items[0].ETag)
		}
		if !strings.Contains(afterEdit.Node.Content, "# Weekly Report") || !strings.Contains(afterEdit.Node.Content, "[Target](/reports/Target.md)") {
			t.Fatalf("post-edit content/link roundtrip mismatch: %q", afterEdit.Node.Content)
		}

		editRes2, err := s.EditDocument(ctx, model.WorkspaceDocumentEdit{
			RequestID: rid(),
			Path:      "/reports/Weekly.md",
			IfMatch:   editRes.Items[0].ETag,
			Edits: []model.WorkspaceTextEdit{
				{OldText: "# Weekly Report", NewText: "# Final Report"},
			},
		})
		if err != nil || editRes2.Status != "committed" {
			t.Fatalf("chained EditDocument with receipt ETag failed: %+v %v", editRes2, err)
		}
	})
}
