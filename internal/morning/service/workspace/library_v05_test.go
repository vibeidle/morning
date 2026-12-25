package workspace_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestLibrarySuffixlessMigrationAndFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if _, err := w.CreateNode("/Notes", "directory", ""); err != nil {
				return err
			}
			if _, err := w.CreateNode("/Notes/Roadmap.md", "document", "# Roadmap\n"); err != nil {
				return err
			}
			if _, err := w.CreateNode("/CRM", "directory", ""); err != nil {
				return err
			}
			if _, err := w.CreateNode("/Conflict", "document", "already suffixless\n"); err != nil {
				return err
			}
			if _, err := w.CreateNode("/Conflict.md", "document", "legacy suffixed conflict\n"); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateTable(ctx, jsontext.Value(`{"path":"/CRM/Customers.data","fields":[{"name":"Name","kind":"text","primary":true}]}`), ""); err != nil {
			t.Fatalf("create legacy table: %v", err)
		}

		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("Migrate (1st): %v", err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("Migrate (2nd idempotent): %v", err)
		}

		docView, err := svc.Read(ctx, model.WorkspaceTarget{Path: "/Notes/Roadmap"})
		if err != nil || docView.Path != "/Notes/Roadmap" || docView.Node.Name != "Roadmap" {
			t.Fatalf("expected migrated /Notes/Roadmap, got view=%+v err=%v", docView, err)
		}
		tblRead, err := svc.ReadTable(ctx, jsontext.Value(`"/CRM/Customers"`))
		if err != nil || tblRead.Path != "/CRM/Customers" || tblRead.Name != "Customers" {
			t.Fatalf("expected migrated /CRM/Customers, got read=%+v err=%v", tblRead, err)
		}

		fallbackDoc, err := svc.Read(ctx, model.WorkspaceTarget{Path: "/Notes/Roadmap.md"})
		if err != nil || fallbackDoc.Node.ID != docView.Node.ID {
			t.Fatalf("expected .md fallback to resolve /Notes/Roadmap, got view=%+v err=%v", fallbackDoc, err)
		}
		fallbackTbl, err := svc.ReadTable(ctx, jsontext.Value(`"/CRM/Customers.data"`))
		if err != nil || fallbackTbl.ID != tblRead.ID {
			t.Fatalf("expected .data fallback to resolve /CRM/Customers, got read=%+v err=%v", fallbackTbl, err)
		}

		conflictKeep, err := svc.Read(ctx, model.WorkspaceTarget{Path: "/Conflict.md"})
		if err != nil || conflictKeep.Node.Content != "legacy suffixed conflict\n" {
			t.Fatalf("expected conflicting /Conflict.md preserved, got view=%+v err=%v", conflictKeep, err)
		}
		conflictBase, err := svc.Read(ctx, model.WorkspaceTarget{Path: "/Conflict"})
		if err != nil || conflictBase.Node.Content != "already suffixless\n" {
			t.Fatalf("expected existing /Conflict preserved, got view=%+v err=%v", conflictBase, err)
		}
	})
}

func TestLibraryAutoParentSuffixlessAndNodeNameSync(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		docRes, err := svc.WriteFile(ctx, model.WorkspaceFileWrite{
			Path:        "/collections/Discord/ProductGroup/ANALYZE",
			Content:     "# Entity\n",
			IfNoneMatch: "*",
		})
		if err != nil || len(docRes.Items) != 1 || docRes.Items[0].Status != "applied" {
			t.Fatalf("suffixless WriteFile with auto parent dirs failed: res=%+v err=%v", docRes, err)
		}

		tblRes, err := svc.CreateTable(ctx, jsontext.Value(`{
			"path": "/collections/Discord/ProductGroup/分析记录",
			"name": "ShouldBeIgnored",
			"fields": [
				{"name": "Summary", "kind": "text", "primary": true},
				{"name": "message", "kind": "message"}
			],
			"initialView": {
				"hidden": ["message"]
			}
		}`), "")
		if err != nil || len(tblRes.Items) != 1 || tblRes.Items[0].Status != "applied" {
			t.Fatalf("suffixless CreateTable failed: res=%+v err=%v", tblRes, err)
		}
		tblID := tblRes.Items[0].NodeID

		read, err := svc.ReadTable(ctx, jsontext.Value(`"`+string(tblID)+`"`))
		if err != nil {
			t.Fatalf("ReadTable: %v", err)
		}
		if read.Name != "分析记录" {
			t.Fatalf("table Name = %q, want node name %q", read.Name, "分析记录")
		}
		var msgFieldID base.WorkspaceFieldID
		for _, f := range read.Fields {
			if f.Name == "message" {
				msgFieldID = f.ID
			}
		}
		if msgFieldID == "" || len(read.DefaultView.View.Hidden) != 1 || read.DefaultView.View.Hidden[0] != msgFieldID {
			t.Fatalf("expected message column hidden in defaultView, got hidden=%v msgFieldID=%q", read.DefaultView.View.Hidden, msgFieldID)
		}

		nodeView, err := svc.Read(ctx, model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: tblID}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Move(ctx, model.WorkspaceMove{
			Path:        nodeView.Path,
			IfMatch:     nodeView.ETag,
			Destination: "/collections/Discord/ProductGroup/分析台账",
		}); err != nil {
			t.Fatalf("Move table: %v", err)
		}
		renamed, err := svc.ReadTable(ctx, jsontext.Value(`"`+string(tblID)+`"`))
		if err != nil {
			t.Fatalf("ReadTable after move: %v", err)
		}
		if renamed.Name != "分析台账" {
			t.Fatalf("table Name after move = %q, want %q", renamed.Name, "分析台账")
		}
	})
}

func TestTableMessageAndSessionCaptionsUseHumanReadableNames(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		svc := workspace.New(store, nil)
		if err := svc.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		ch, err := store.EnsureChannel(ctx, "discord", "dc-main")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{
			ChannelID: ch.ID,
			ID:        "1234567890123456789@group",
			Name:      "产品讨论群",
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID:   ch.ID,
			ID:          "uid_zhangsan",
			DisplayName: "张三",
		}); err != nil {
			t.Fatal(err)
		}

		tblRes, err := svc.CreateTable(ctx, jsontext.Value(`{
			"path": "/Feedback",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Source", "kind": "session"},
				{"name": "message", "kind": "message"},
				{"name": "Owner", "kind": "identity"}
			]
		}`), "")
		if err != nil {
			t.Fatalf("CreateTable: %v", err)
		}
		tblID := tblRes.Items[0].NodeID

		sessionURI := "morning://channels/" + string(ch.ID) + "/sessions/1234567890123456789@group"
		messageURI := sessionURI + "/messages/9876543210987654321"
		identityURI := "morning://channels/" + string(ch.ID) + "/contacts/uid_zhangsan"
		insertPayload, _ := json.Marshal(map[string]any{
			"rows": []map[string]any{{
				"Title":   "Need dark mode",
				"Source":  sessionURI,
				"message": messageURI,
				"Owner":   identityURI,
			}},
		})
		if _, err := svc.Insert(ctx, jsontext.Value(`"`+string(tblID)+`"`), insertPayload, ""); err != nil {
			t.Fatalf("Insert: %v", err)
		}

		page, err := svc.Rows(ctx, jsontext.Value(`"`+string(tblID)+`"`), jsontext.Value(`{}`))
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("Rows: err=%v items=%d", err, len(page.Items))
		}
		read, err := svc.ReadTable(ctx, jsontext.Value(`"`+string(tblID)+`"`))
		if err != nil {
			t.Fatal(err)
		}
		fieldByName := map[string]base.WorkspaceFieldID{}
		for _, f := range read.Fields {
			fieldByName[f.Name] = f.ID
		}

		if page.Refs == nil {
			t.Fatalf("expected populated refs on RowsPage")
		}
		canonicalSessionURI := uri.FormatSessionURI(string(ch.ID), "1234567890123456789@group")
		sessRef, ok := page.Refs.Sessions[canonicalSessionURI]
		if !ok || sessRef.Name != "产品讨论群" {
			t.Fatalf("session ref = %+v (ok=%v), want name %q (all=%+v)", sessRef, ok, "产品讨论群", page.Refs.Sessions)
		}
		identRef, ok := page.Refs.Identities[identityURI]
		if !ok || identRef.Name != "张三" {
			t.Fatalf("identity ref = %+v (ok=%v), want name %q", identRef, ok, "张三")
		}
		_ = fieldByName
	})
}
