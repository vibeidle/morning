package entity

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestM2ViewScopeIsolatesCrossChannelAndControlPlaneContent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		admin := &auth.Principal{Subject: "admin", Kind: auth.APIKey, APIKeyID: "admin", Admin: true}

		chA, err := store.EnsureChannel(ctx, "mock", "m2-svc-a")
		if err != nil {
			t.Fatal(err)
		}
		chB, err := store.EnsureChannel(ctx, "mock", "m2-svc-b")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chA.ID, ID: "alice-a", Name: "Alice A", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chB.ID, ID: "alice-b", Name: "Alice SecretB", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chB.ID, ID: "bob-b", Name: "Bob SecretB", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		uriA := "morning://channels/" + string(chA.ID) + "/contacts/alice-a"
		uriB := "morning://channels/" + string(chB.ID) + "/contacts/alice-b"
		bobB := "morning://channels/" + string(chB.ID) + "/contacts/bob-b"
		if _, _, err := store.LinkPersonAccounts(ctx, []string{uriA, uriB}, "Alice CrossChannel"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateEntityRelation(ctx, model.EntityRelationCreateInput{
			SourceURI: uriA,
			TargetURI: bobB,
			Category:  model.RelationCategoryColleague,
			Note:      "secret-cross-channel-rel",
		}); err != nil {
			t.Fatal(err)
		}

		now := time.Now().UTC().Truncate(time.Second)
		if err := store.CreateChatSession(ctx, model.ChatSession{
			ID:              "chat-secret-1",
			Name:            "Private Admin Chat",
			LastMessageTime: now,
			Content:         "Top secret summary",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.AppendChatMessage(ctx, model.ChatMessage{
			SessionID: "chat-secret-1",
			ID:        "cm-secret-1",
			SenderID:  "user",
			Time:      now,
			Content:   "Discuss " + uriA,
			Status:    model.MessageStatusSucceeded,
		}); err != nil {
			t.Fatal(err)
		}

		runID := base.NewRunID()
		runCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:     "Secret Run",
			Sessions: []model.SessionRef{{ChannelID: chA.ID, SessionID: "sess-" + string(chA.ID)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:         runID,
			Lane:       "lane-m2",
			OriginKind: model.RunOriginAPI,
			Config:     runCfg,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SettleAssignment(ctx, runID, "succeeded", "", now, "", true); err != nil {
			t.Fatal(err)
		}

		sendersJSON, err := sqltype.EncodeJSON(model.SenderSelection{Allow: []string{uriA}})
		if err != nil {
			t.Fatal(err)
		}
		emptyArr, err := sqltype.EncodeJSON([]any{})
		if err != nil {
			t.Fatal(err)
		}
		emptyObj, err := sqltype.EncodeJSON(map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		auto := &model.Automation{
			ID:             base.NewTaskID(),
			Name:           "Secret Admin Automation",
			Enabled:        true,
			Trigger:        "message",
			Senders:        sendersJSON,
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			Action:         emptyObj,
		}
		if err := store.CreateAutomation(ctx, auto); err != nil {
			t.Fatal(err)
		}

		allowedTableID := base.WorkspaceNodeID("nd_01960000000070008000000000000011")
		secretTableID := base.WorkspaceNodeID("nd_01960000000070008000000000000022")
		docNodeID := base.WorkspaceNodeID("nd_01960000000070008000000000000033")

		reader := &fakeIdentityChannelReader{
			online: map[base.ChannelID]bool{chA.ID: true, chB.ID: true},
			sessionIDsFn: func(_ context.Context, req model.IdentitySessionIDsRequest) (model.IdentitySessionIDsResult, error) {
				return model.IdentitySessionIDsResult{SessionIDs: []string{"sess-" + string(req.ChannelID)}}, nil
			},
			sessionsFn: func(_ context.Context, req model.IdentitySessionsRequest) (model.IdentityChannelSessionsResult, error) {
				return model.IdentityChannelSessionsResult{
					Items: []model.IdentitySessionItem{{
						ChannelID: req.ChannelID,
						SessionID: "sess-" + string(req.ChannelID),
						Name:      "Session " + string(req.ChannelID),
					}},
				}, nil
			},
			messagesFn: func(_ context.Context, req model.IdentityMessagesRequest) (model.IdentityChannelMessagesResult, error) {
				return model.IdentityChannelMessagesResult{
					Items: []model.IdentityMessageItem{{
						ChannelID: req.ChannelID,
						SessionID: "sess-" + string(req.ChannelID),
						MessageID: "msg-" + string(req.ChannelID),
						Content:   "Message on " + string(req.ChannelID),
						Time:      now,
					}},
				}, nil
			},
		}

		svc := New(store)
		svc.SetChannelReader(reader)
		svc.SetRunLivenessReader(fakeRunLivenessReader{
			runs: map[base.RunID]workflowmodel.Run{
				runID: {ID: runID, Title: "Secret Run", Summary: "Secret Run Summary", Status: "succeeded", StartedAt: now},
			},
		})
		svc.SetWorkspaceContentReader(fakeWorkspaceContentReader{
			fn: func(_ context.Context, _ *auth.Principal, _ []string, _ map[string][]string, _ string) ([]model.IdentityContentItem, error) {
				return []model.IdentityContentItem{
					{Kind: model.IdentityContentKindDocument, ResourceKey: string(docNodeID), NodeID: docNodeID, Title: "Secret Doc", UpdatedAt: now, ViaAccountURIs: []string{uriA}},
					{Kind: model.IdentityContentKindTableRow, ResourceKey: string(secretTableID) + "/r1", NodeID: secretTableID, Title: "Secret Row", UpdatedAt: now, ViaAccountURIs: []string{uriA}},
					{Kind: model.IdentityContentKindTableRow, ResourceKey: string(allowedTableID) + "/r2", NodeID: allowedTableID, Title: "Allowed Row", UpdatedAt: now, ViaAccountURIs: []string{uriA}},
				}, nil
			},
		})

		unscopedContent, err := svc.ListIdentityContent(ctx, admin, model.IdentityContentQuery{URI: uriA, Scope: "all", Limit: 50})
		if err != nil {
			t.Fatalf("unscoped ListIdentityContent: %v", err)
		}
		if unscopedContent.Counts.Chat == 0 || unscopedContent.Counts.Run == 0 || unscopedContent.Counts.Automation == 0 {
			t.Fatalf("expected unscoped admin to see chat/run/automation baseline, got counts=%+v", unscopedContent.Counts)
		}

		chAViewCtx := model.WithViewScope(ctx, &model.ViewScope{
			Kind:      model.ViewScopeKindChannel,
			ID:        string(chA.ID),
			Principal: admin,
		})

		detail, err := svc.GetRichDetail(chAViewCtx, admin, uriA, "all")
		if err != nil {
			t.Fatalf("GetRichDetail: %v", err)
		}
		if len(detail.Accounts) != 1 || detail.Accounts[0].ChannelID != chA.ID {
			t.Fatalf("GetRichDetail accounts leaked channel B: %+v", detail.Accounts)
		}
		if detail.Person != nil {
			t.Fatalf("GetRichDetail person must be nil in channel:A view, got %+v", detail.Person)
		}
		if detail.Stats.RelationCount != 0 {
			t.Fatalf("GetRichDetail relationCount = %d, want 0 (cross-channel relation filtered)", detail.Stats.RelationCount)
		}

		msgs, err := svc.ListIdentityMessages(chAViewCtx, admin, uriA, "all", "all", "", 20)
		if err != nil {
			t.Fatalf("ListIdentityMessages: %v", err)
		}
		if len(msgs.Items) != 1 || msgs.Items[0].ChannelID != chA.ID {
			t.Fatalf("ListIdentityMessages leaked channel B: %+v", msgs.Items)
		}

		sessions, err := svc.ListIdentitySessions(chAViewCtx, admin, uriA, "all", 20)
		if err != nil {
			t.Fatalf("ListIdentitySessions: %v", err)
		}
		if len(sessions.Items) != 1 || sessions.Items[0].ChannelID != chA.ID {
			t.Fatalf("ListIdentitySessions leaked channel B: %+v", sessions.Items)
		}

		rels, err := svc.ListRelations(chAViewCtx, admin, uriA, "all")
		if err != nil {
			t.Fatalf("ListRelations: %v", err)
		}
		if len(rels.Items) != 0 {
			t.Fatalf("ListRelations leaked channel B peer: %+v", rels.Items)
		}

		contentChA, err := svc.ListIdentityContent(chAViewCtx, admin, model.IdentityContentQuery{URI: uriA, Scope: "all", Limit: 50})
		if err != nil {
			t.Fatalf("ListIdentityContent(channel:A): %v", err)
		}
		if len(contentChA.Items) != 0 {
			t.Fatalf("channel:A view must see 0 chat/run/automation/doc/unbound-table items, got %+v", contentChA.Items)
		}

		pluginViewCtx := model.WithViewScope(ctx, &model.ViewScope{
			Kind:             model.ViewScopeKindPlugin,
			ID:               "local-crm",
			Principal:        admin,
			Permissions:      model.PluginPermissionSet{model.PluginPermPeopleRead: true, model.PluginPermChannelsRead: true},
			TemplateTableIDs: map[base.WorkspaceNodeID]bool{allowedTableID: true},
		})
		contentPlugin, err := svc.ListIdentityContent(pluginViewCtx, admin, model.IdentityContentQuery{URI: uriA, Scope: "all", Limit: 50})
		if err != nil {
			t.Fatalf("ListIdentityContent(plugin): %v", err)
		}
		if len(contentPlugin.Items) != 1 || contentPlugin.Items[0].NodeID != allowedTableID || !strings.Contains(contentPlugin.Items[0].Title, "Allowed Row") {
			t.Fatalf("plugin view must see ONLY bound table row, got %+v", contentPlugin.Items)
		}
	})
}
