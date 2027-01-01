package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/morning/service/library"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type personTestAutomationStub struct {
	row model.Automation
}

func (a *personTestAutomationStub) Create(context.Context, string, model.AutomationChanges) (model.Automation, error) {
	return a.row, nil
}
func (a *personTestAutomationStub) Upsert(context.Context, string, model.AutomationChanges) (model.Automation, error) {
	return a.row, nil
}
func (a *personTestAutomationStub) Get(_ context.Context, _ string, id base.TaskID) (model.Automation, error) {
	if id != a.row.ID {
		return model.Automation{}, errors.ErrNotFound
	}
	return a.row, nil
}
func (a *personTestAutomationStub) List(context.Context, string, model.Page) ([]model.Automation, error) {
	return []model.Automation{a.row}, nil
}
func (a *personTestAutomationStub) DetachBot(context.Context, string, base.BotID) (model.PluginBotDetachResult, error) {
	return model.PluginBotDetachResult{}, errors.ErrNotFound
}
func (a *personTestAutomationStub) DetachAutomation(context.Context, string, base.TaskID) (model.PluginAutomationDetachResult, error) {
	return model.PluginAutomationDetachResult{}, errors.ErrNotFound
}
func (a *personTestAutomationStub) Update(_ context.Context, _ string, id base.TaskID, changes model.AutomationChanges) (model.Automation, error) {
	if id != a.row.ID {
		return model.Automation{}, errors.ErrNotFound
	}
	if changes.Senders != nil {
		enc, err := sqltype.EncodeJSON(*changes.Senders)
		if err != nil {
			return model.Automation{}, err
		}
		a.row.Senders = enc
	}
	return a.row, nil
}
func (a *personTestAutomationStub) Delete(context.Context, string, base.TaskID) error { return nil }
func (a *personTestAutomationStub) Sessions(context.Context, string, base.TaskID) ([]model.AutomationSessionState, error) {
	return nil, nil
}
func (a *personTestAutomationStub) SessionStates(context.Context, base.ChannelID, string) ([]model.AutomationSessionState, error) {
	return nil, nil
}
func (a *personTestAutomationStub) Start(context.Context, string, base.TaskID) (workflowmodel.Run, error) {
	return workflowmodel.Run{}, nil
}
func (a *personTestAutomationStub) Trial(context.Context, string, base.TaskID, model.TrialInput) (model.TrialResult, error) {
	return model.TrialResult{}, nil
}
func (a *personTestAutomationStub) PreviewHistory(context.Context, string, model.AutomationHistoryPreviewInput) (model.AutomationHistoryPreviewResult, error) {
	return model.AutomationHistoryPreviewResult{}, nil
}
func (a *personTestAutomationStub) ResetCircuit(context.Context, string, base.TaskID) (model.Automation, error) {
	return a.row, nil
}
func (a *personTestAutomationStub) ContinueRun(context.Context, string, model.RunOrigin, base.RunID, model.ContinueRunInput) (workflowmodel.Run, error) {
	return workflowmodel.Run{}, nil
}

func TestPersonsLinkUnlinkSuggestionsReferencesAndAutomationAdvisories(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})

		ch1, err := store.EnsureChannel(ctx, "discord", "dc-person-1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(ctx, "telegram", "tg-person-2")
		if err != nil {
			t.Fatal(err)
		}
		ch3, err := store.EnsureChannel(ctx, "slack", "sl-person-3")
		if err != nil {
			t.Fatal(err)
		}
		chAgent, err := store.EnsureChannel(ctx, "claude-code", "agent-acct")
		if err != nil {
			t.Fatal(err)
		}

		for _, c := range []model.Contact{
			{ChannelID: ch1.ID, ID: "alice_dc", Name: "Alice W", Remark: "Alice", Phones: sqltype.StringList{"+15550001111"}},
			{ChannelID: ch2.ID, ID: "alice_tg", Name: "Alice T", Remark: "Alice", Phones: sqltype.StringList{"+15550001111"}},
			{ChannelID: ch3.ID, ID: "alice_sl", Name: "Alice Slack", Emails: sqltype.StringList{"alice@example.com"}},
			{ChannelID: ch1.ID, ID: "bob_dc", Name: "Bob One", Emails: sqltype.StringList{"BOB@Example.com"}},
			{ChannelID: ch2.ID, ID: "bob_tg", Name: "Bob Two", Emails: sqltype.StringList{"bob@example.com"}},
			{ChannelID: ch1.ID, ID: "carol_dc", Name: "C1", Remark: "Client-Carol"},
			{ChannelID: ch2.ID, ID: "carol_tg", Name: "C2", Remark: "Client-Carol"},
			{ChannelID: ch1.ID, ID: "dave_dc", Name: "Dave Lin"},
			{ChannelID: ch2.ID, ID: "dave_tg", Name: "Dave Lin"},
		} {
			if err := store.SaveContact(ctx, c); err != nil {
				t.Fatal(err)
			}
		}

		alice1 := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "alice_dc")
		alice2 := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "alice_tg")
		alice3 := uri.FormatIdentityURI(string(ch3.ID), model.IdentityKindContact, "alice_sl")
		bob1 := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "bob_dc")
		bob2 := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "bob_tg")

		ws := library.New(store, nil)
		if r, err := ws.WriteFile(adminCtx, model.LibraryFileWrite{
			Path:        "/data/ch1-doc.md",
			Content:     "Met [Alice DC](" + alice1 + ").\n",
			IfNoneMatch: "*",
		}); err != nil || r.Status != "committed" {
			t.Fatalf("write ch1-doc: %+v %v", r, err)
		}
		if r, err := ws.WriteFile(adminCtx, model.LibraryFileWrite{
			Path:        "/data/ch2-doc.md",
			Content:     "Followed up with [Alice TG](" + alice2 + ").\n",
			IfNoneMatch: "*",
		}); err != nil || r.Status != "committed" {
			t.Fatalf("write ch2-doc: %+v %v", r, err)
		}

		autoID := base.NewTaskID()
		sendersJSON, _ := sqltype.EncodeJSON(model.SenderSelection{Allow: []string{alice1}, Deny: []string{}})
		rulesJSON, _ := sqltype.EncodeJSON([]model.SessionRules{})
		filtersJSON, _ := sqltype.EncodeJSON([]model.MessageFilter{})
		actionJSON, _ := sqltype.EncodeJSON(model.AutomationAction{Kind: "tool", Tool: "demo.run", Input: jsontext.Value(`{}`)})
		autoStub := &personTestAutomationStub{
			row: model.Automation{
				ID:             autoID,
				Subject:        auth.LocalAdmin,
				Name:           "Alice VIP Trigger",
				Trigger:        "message",
				SessionRules:   rulesJSON,
				MessageFilters: filtersJSON,
				Action:         actionJSON,
				Senders:        sendersJSON,
				Enabled:        true,
			},
		}

		principals := map[string]*auth.Principal{
			"admin-token": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"ch1-reader": {
				Subject:            "key_ch1",
				Kind:               auth.APIKey,
				APIKeyID:           "key_ch1",
				LibraryRead:        true,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "person-test"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
				if p, ok := principals[token]; ok {
					return p, nil
				}
				return nil, errors.ErrUnauthenticated
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		s := &Service{
			auth:        authentication,
			accounts:    entityRefAccountsStub{},
			keys:        entityRefKeysStub{},
			jwt:         entityRefJWTStub{},
			entities:    entityservice.New(store),
			library:     ws,
			automations: autoStub,
		}
		s.engine = gin.New()
		s.initAPIRouter()

		doReq := func(token, method, path string, body any, want int) []byte {
			t.Helper()
			var buf bytes.Buffer
			if body != nil {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				buf.Write(raw)
			}
			req := httptest.NewRequest(method, path, &buf)
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			rec := httptest.NewRecorder()
			s.engine.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("%s %s (token=%q): status=%d body=%s, want %d", method, path, token, rec.Code, rec.Body.String(), want)
			}
			return rec.Body.Bytes()
		}

		var sugResp struct {
			Data PersonMergeSuggestionsResp `json:"data"`
		}
		if err := json.Unmarshal(doReq("admin-token", "GET", "/api/v1/persons/suggestions", nil, 200), &sugResp); err != nil {
			t.Fatal(err)
		}
		if len(sugResp.Data.Items) != 4 {
			t.Fatalf("suggestions count = %d (%+v), want 4 (phone, email, remark, name)", len(sugResp.Data.Items), sugResp.Data.Items)
		}
		byReason := map[string]PersonMergeSuggestionResp{}
		for _, it := range sugResp.Data.Items {
			byReason[it.Reason] = it
		}
		if byReason["phone"].Confidence != "high" || byReason["email"].Confidence != "high" {
			t.Fatalf("expected phone & email high confidence, got %+v", byReason)
		}
		if byReason["remark"].Confidence != "medium" || byReason["name"].Confidence != "medium" {
			t.Fatalf("expected remark & name medium confidence, got %+v", byReason)
		}

		doReq("admin-token", "POST", "/api/v1/persons/link", PersonLinkReq{IdentityURIs: []string{alice1}}, 400)
		groupURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindGroup, "grp1")
		doReq("admin-token", "POST", "/api/v1/persons/link", PersonLinkReq{IdentityURIs: []string{alice1, groupURI}}, 400)
		agentURI := uri.FormatIdentityURI(string(chAgent.ID), model.IdentityKindContact, "u1")
		doReq("admin-token", "POST", "/api/v1/persons/link", PersonLinkReq{IdentityURIs: []string{alice1, agentURI}}, 400)

		var linkedResp struct {
			Data PersonResp `json:"data"`
		}
		if err := json.Unmarshal(doReq("admin-token", "POST", "/api/v1/persons/link", PersonLinkReq{
			IdentityURIs: []string{alice1, alice2},
			DisplayName:  "Alice Zhang",
		}, 200), &linkedResp); err != nil {
			t.Fatal(err)
		}
		if linkedResp.Data.DisplayName != "Alice Zhang" || len(linkedResp.Data.Accounts) != 2 {
			t.Fatalf("linked person = %+v", linkedResp.Data)
		}

		sugResp.Data = PersonMergeSuggestionsResp{}
		if err := json.Unmarshal(doReq("admin-token", "GET", "/api/v1/persons/suggestions", nil, 200), &sugResp); err != nil {
			t.Fatal(err)
		}
		if len(sugResp.Data.Items) != 3 {
			t.Fatalf("suggestions after linking Alice = %d (%+v), want 3", len(sugResp.Data.Items), sugResp.Data.Items)
		}

		if err := json.Unmarshal(doReq("admin-token", "POST", "/api/v1/persons/link", PersonLinkReq{
			IdentityURIs: []string{alice1, alice3},
		}, 200), &linkedResp); err != nil {
			t.Fatal(err)
		}
		if len(linkedResp.Data.Accounts) != 3 {
			t.Fatalf("expected 3 linked accounts after adding alice3, got %d", len(linkedResp.Data.Accounts))
		}

		doReq("admin-token", "POST", "/api/v1/persons/link", PersonLinkReq{IdentityURIs: []string{bob1, bob2}}, 200)
		doReq("admin-token", "POST", "/api/v1/persons/link", PersonLinkReq{IdentityURIs: []string{alice1, bob1}}, 400)

		var detailResp struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(doReq("admin-token", "GET", "/api/v1/identities/detail?uri="+url.QueryEscape(alice1), nil, 200), &detailResp); err != nil {
			t.Fatal(err)
		}
		if detailResp.Data.Person == nil || len(detailResp.Data.Person.Accounts) != 3 {
			t.Fatalf("identity detail person = %+v, want 3 accounts", detailResp.Data.Person)
		}

		var refsResp struct {
			Data IdentityReferencesResp `json:"data"`
		}
		if err := json.Unmarshal(doReq("admin-token", "GET", "/api/v1/identities/references?uri="+url.QueryEscape(alice1)+"&includePerson=true", nil, 200), &refsResp); err != nil {
			t.Fatal(err)
		}
		if len(refsResp.Data.Items) != 2 {
			t.Fatalf("admin includePerson refs = %d (%+v), want 2", len(refsResp.Data.Items), refsResp.Data.Items)
		}

		refsResp.Data = IdentityReferencesResp{}
		if err := json.Unmarshal(doReq("ch1-reader", "GET", "/api/v1/identities/references?uri="+url.QueryEscape(alice1)+"&includePerson=true", nil, 200), &refsResp); err != nil {
			t.Fatal(err)
		}
		if len(refsResp.Data.Items) != 1 || refsResp.Data.Items[0].Path != "/data/ch1-doc.md" {
			t.Fatalf("ch1-reader includePerson refs = %+v, want only /data/ch1-doc.md", refsResp.Data.Items)
		}
		doReq("ch1-reader", "GET", "/api/v1/identities/references?uri="+url.QueryEscape(alice2)+"&includePerson=true", nil, 404)

		var autoResp struct {
			Data AutomationResp `json:"data"`
		}
		if err := json.Unmarshal(doReq("admin-token", "GET", fmt.Sprintf("/api/v1/automations/%s", autoID), nil, 200), &autoResp); err != nil {
			t.Fatal(err)
		}
		if len(autoResp.Data.Senders.Allow) != 1 || autoResp.Data.Senders.Allow[0] != alice1 {
			t.Fatalf("frozen Senders.Allow mutated unexpectedly: %+v", autoResp.Data.Senders.Allow)
		}
		if len(autoResp.Data.PersonAccountAdvisories) != 1 || len(autoResp.Data.PersonAccountAdvisories[0].MissingAccounts) != 2 {
			t.Fatalf("expected 1 advisory with 2 missing accounts, got %+v", autoResp.Data.PersonAccountAdvisories)
		}

		autoResp.Data = AutomationResp{}
		if err := json.Unmarshal(doReq("admin-token", "PUT", fmt.Sprintf("/api/v1/automations/%s", autoID), map[string]any{
			"senders": map[string]any{"allow": []string{alice1, alice2, alice3}, "deny": []string{}},
		}, 200), &autoResp); err != nil {
			t.Fatal(err)
		}
		if len(autoResp.Data.PersonAccountAdvisories) != 0 {
			t.Fatalf("expected 0 advisories after explicit opt-in, got %+v", autoResp.Data.PersonAccountAdvisories)
		}

		doReq("admin-token", "POST", "/api/v1/persons/unlink", PersonUnlinkReq{IdentityURI: alice3}, 200)
		detailResp.Data = IdentityDetailResp{}
		if err := json.Unmarshal(doReq("admin-token", "GET", "/api/v1/identities/detail?uri="+url.QueryEscape(alice1), nil, 200), &detailResp); err != nil {
			t.Fatal(err)
		}
		if detailResp.Data.Person == nil || len(detailResp.Data.Person.Accounts) != 2 {
			t.Fatalf("after unlinking 1 of 3, person = %+v, want 2 accounts", detailResp.Data.Person)
		}

		doReq("admin-token", "POST", "/api/v1/persons/unlink", PersonUnlinkReq{IdentityURI: alice2}, 200)
		detailResp.Data = IdentityDetailResp{}
		if err := json.Unmarshal(doReq("admin-token", "GET", "/api/v1/identities/detail?uri="+url.QueryEscape(alice1), nil, 200), &detailResp); err != nil {
			t.Fatal(err)
		}
		if detailResp.Data.Person != nil {
			t.Fatalf("singleton person must be deleted when <2 accounts remain, got %+v", detailResp.Data.Person)
		}
	})
}
