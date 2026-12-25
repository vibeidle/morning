package tool

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWaveCEntityAgentToolsPermissionsAndAISource(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ch1, err := store.EnsureChannel(ctx, "discord", "tool-wc-1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(ctx, "feishu", "tool-wc-2")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "a1", Name: "Alice", Phones: sqltype.StringList{"13800001111"}, IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "a2", Name: "Alice Work", Phones: sqltype.StringList{"13800001111"}, IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "b1", Name: "Bob", IsContact: true}); err != nil {
			t.Fatal(err)
		}

		a1URI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "a1")
		a2URI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "a2")
		b1URI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "b1")

		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}}
		svc := entityservice.New(store)
		if err := svc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		entries := EntityEntries(accounts, svc)

		allToolIDs := []string{
			"directory.search",
			"identity.get",
			"identity.content",
			"identity.messages",
			"identity.relations.list",
			"identity.relations.mutate",
			"identity.annotate",
			"person.suggestions",
			"person.mutate",
		}
		for _, id := range allToolIDs {
			_ = entryByID(t, entries, id)
		}

		accounts.user = auth.Principal{
			Subject:            "mo_link",
			Kind:               auth.InstanceLink,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		}
		linkCtx := WithAccess(ctx, Access{Subject: "mo_link", Management: true, global: true})
		for _, id := range allToolIDs {
			op := entryByID(t, entries, id)
			var payload jsontext.Value
			switch id {
			case "identity.get", "identity.content", "identity.messages", "identity.relations.list":
				payload = jsontext.Value(fmt.Sprintf(`{"uri":%q}`, a1URI))
			case "identity.relations.mutate":
				payload = jsontext.Value(fmt.Sprintf(`{"op":"add","sourceURI":%q,"targetURI":%q,"category":"colleague"}`, a1URI, b1URI))
			case "identity.annotate":
				payload = jsontext.Value(fmt.Sprintf(`{"uri":%q,"note":"x"}`, a1URI))
			case "person.mutate":
				payload = jsontext.Value(fmt.Sprintf(`{"op":"dismiss","uriA":%q,"uriB":%q}`, a1URI, a2URI))
			default:
				payload = jsontext.Value(`{}`)
			}
			if _, err := op.Execute(linkCtx, agenttool.ResolvedTool{}, payload); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("InstanceLink must be denied on %s, got %v", id, err)
			}
		}

		accounts.user = auth.Principal{
			Subject:            "key_nonadmin",
			Kind:               auth.APIKey,
			APIKeyID:           "key_nonadmin",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		}
		nonAdminCtx := WithAccess(ctx, Access{Subject: "key_nonadmin", Management: true})
		if _, err := entryByID(t, entries, "person.suggestions").Execute(nonAdminCtx, agenttool.ResolvedTool{}, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("person.suggestions must reject non-admin, got %v", err)
		}

		accounts.user = auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		adminCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, global: true})

		sugsRaw, err := entryByID(t, entries, "person.suggestions").Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("person.suggestions failed: %v", err)
		}
		var sugsOut struct {
			Items []model.PersonMergeSuggestion `json:"items"`
		}
		if err := json.Unmarshal([]byte(sugsRaw), &sugsOut); err != nil || len(sugsOut.Items) == 0 {
			t.Fatalf("expected merge suggestion for shared phone, got %s err=%v", sugsRaw, err)
		}

		relMutate := entryByID(t, entries, "identity.relations.mutate")
		addRaw, err := relMutate.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"op":"add","sourceURI":%q,"targetURI":%q,"category":"referrer","note":"AI discovered"}`, a1URI, b1URI)))
		if err != nil {
			t.Fatalf("identity.relations.mutate add failed: %v", err)
		}
		var createdRel model.EntityRelation
		if err := json.Unmarshal([]byte(addRaw), &createdRel); err != nil || createdRel.CreatedBy != model.IdentityNoteSourceAI {
			t.Fatalf("expected createdBy=ai, got %s err=%v", addRaw, err)
		}

		listRaw, err := entryByID(t, entries, "identity.relations.list").Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"uri":%q}`, a1URI)))
		if err != nil {
			t.Fatalf("identity.relations.list failed: %v", err)
		}
		var listOut struct {
			Total int `json:"total"`
		}
		if err := json.Unmarshal([]byte(listRaw), &listOut); err != nil || listOut.Total != 1 {
			t.Fatalf("identity.relations.list = %s err=%v, want total=1", listRaw, err)
		}

		if _, err := relMutate.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"op":"remove","relationID":%q}`, createdRel.ID))); err != nil {
			t.Fatalf("identity.relations.mutate remove failed: %v", err)
		}

		personMutate := entryByID(t, entries, "person.mutate")
		dismissRaw, err := personMutate.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"op":"dismiss","uriA":%q,"uriB":%q,"reason":"different"}`, a1URI, a2URI)))
		if err != nil {
			t.Fatalf("person.mutate dismiss failed: %v", err)
		}
		var excl model.PersonLinkExclusion
		if err := json.Unmarshal([]byte(dismissRaw), &excl); err != nil || excl.DismissedBy != model.IdentityNoteSourceAI {
			t.Fatalf("expected dismissedBy=ai, got %s err=%v", dismissRaw, err)
		}
		if _, err := personMutate.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"op":"undo_dismiss","uriA":%q,"uriB":%q}`, a1URI, a2URI))); err != nil {
			t.Fatalf("person.mutate undo_dismiss failed: %v", err)
		}
		linkRaw, err := personMutate.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"op":"link","identityURIs":[%q,%q],"displayName":"Alice Combined"}`, a1URI, a2URI)))
		if err != nil {
			t.Fatalf("person.mutate link failed: %v", err)
		}
		var pv model.PersonView
		if err := json.Unmarshal([]byte(linkRaw), &pv); err != nil || pv.ID == "" {
			t.Fatalf("person.mutate link output = %s err=%v", linkRaw, err)
		}
		if _, err := personMutate.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"op":"update","personID":%q,"displayName":"Alice Updated"}`, pv.ID))); err != nil {
			t.Fatalf("person.mutate update failed: %v", err)
		}
		if _, err := personMutate.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"op":"unlink","uri":%q}`, a2URI))); err != nil {
			t.Fatalf("person.mutate unlink failed: %v", err)
		}

		contentRaw, err := entryByID(t, entries, "identity.content").Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"uri":%q}`, a1URI)))
		if err != nil {
			t.Fatalf("identity.content failed: %v", err)
		}
		if len(contentRaw) == 0 {
			t.Fatal("empty identity.content output")
		}
		msgRaw, err := entryByID(t, entries, "identity.messages").Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(fmt.Sprintf(`{"uri":%q}`, a1URI)))
		if err != nil {
			t.Fatalf("identity.messages failed: %v", err)
		}
		if len(msgRaw) == 0 {
			t.Fatal("empty identity.messages output")
		}
	})
}
