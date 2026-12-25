package http

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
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
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type entityRefAccountsStub struct{ AccountService }
type entityRefKeysStub struct{ APIKeyService }
type entityRefJWTStub struct{ JWTService }

func TestIdentityReferencesHTTPPaginationAndAuth(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		ch, err := store.EnsureChannel(ctx, "test", "identity-refs-http")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "org/alice", Name: "Alice"}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "org/alice")
		ws := workspace.New(store, nil)
		docRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{
			Path:        "/data/memo.md",
			Content:     "See [Alice](" + aliceURI + ").\n",
			IfNoneMatch: "*",
		})
		if err != nil || docRes.Status != "committed" {
			t.Fatalf("write memo.md: %+v %v", docRes, err)
		}
		if r, err := ws.CreateTable(adminCtx, jsontext.Value(`{"path":"/data/People.data","name":"People","fields":[{"name":"FullName","kind":"text","primary":true},{"name":"Accounts","kind":"identity","config":{"multiple":true}}]}`), ""); err != nil || r.Status != "committed" {
			t.Fatalf("create table: %+v %v", r, err)
		}
		insRes, err := ws.Insert(adminCtx, jsontext.Value(`"/data/People.data"`), jsontext.Value(fmt.Sprintf(`{"rows":[{"FullName":"Alice Zhang","Accounts":[%q]}]}`, aliceURI)), "")
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("insert row: %+v %v", insRes, err)
		}

		principals := map[string]*auth.Principal{
			"admin-token": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"scoped-key":  {Subject: "key_limited", Kind: auth.APIKey, APIKeyID: "key_limited", Admin: false, AllChannels: true},
			"link-peer":   {Subject: "link_peer", Kind: auth.InstanceLink, Admin: false, AllChannels: true},
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "identity-refs-fixture"}, "", auth.Verifiers{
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
			auth:      authentication,
			accounts:  entityRefAccountsStub{},
			keys:      entityRefKeysStub{},
			jwt:       entityRefJWTStub{},
			entities:  entityservice.New(store),
			workspace: ws,
		}
		s.engine = gin.New()
		s.initAPIRouter()

		get := func(token, path string, want int) []byte {
			t.Helper()
			req := httptest.NewRequest("GET", path, nil)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			rec := httptest.NewRecorder()
			s.engine.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("GET %s (token=%q): status=%d body=%s, want %d", path, token, rec.Code, rec.Body.String(), want)
			}
			return rec.Body.Bytes()
		}

		qURI := url.QueryEscape(aliceURI)
		get("", "/api/v1/identities/references?uri="+qURI, 401)
		get("scoped-key", "/api/v1/identities/references?uri="+qURI, 403)
		get("link-peer", "/api/v1/identities/references?uri="+qURI, 403)

		get("admin-token", "/api/v1/identities/references?uri=not-valid", 400)
		missingURI := uri.FormatIdentityURI(string(base.NewChannelID()), model.IdentityKindContact, "missing")
		var emptyPage struct {
			Data IdentityReferencesResp `json:"data"`
		}
		if err := json.Unmarshal(get("admin-token", "/api/v1/identities/references?uri="+url.QueryEscape(missingURI), 200), &emptyPage); err != nil || len(emptyPage.Data.Items) != 0 {
			t.Fatalf("empty references page = %+v err=%v", emptyPage.Data, err)
		}

		var page1, page2 struct {
			Data IdentityReferencesResp `json:"data"`
		}
		raw1 := get("admin-token", "/api/v1/identities/references?uri="+qURI+"&limit=1", 200)
		if err := json.Unmarshal(raw1, &page1); err != nil {
			t.Fatal(err)
		}
		if len(page1.Data.Items) != 1 || !page1.Data.Pagination.HasMoreAfter || page1.Data.Pagination.AfterCursor == nil || page1.Data.Pagination.HasMoreBefore {
			t.Fatalf("page1 = %+v", page1.Data)
		}
		raw2 := get("admin-token", "/api/v1/identities/references?uri="+qURI+"&limit=1&after="+url.QueryEscape(*page1.Data.Pagination.AfterCursor), 200)
		if err := json.Unmarshal(raw2, &page2); err != nil {
			t.Fatal(err)
		}
		if len(page2.Data.Items) != 1 || page2.Data.Pagination.HasMoreAfter || !page2.Data.Pagination.HasMoreBefore || page2.Data.Pagination.BeforeCursor == nil {
			t.Fatalf("page2 = %+v", page2.Data)
		}
		var pageBack struct {
			Data IdentityReferencesResp `json:"data"`
		}
		rawBack := get("admin-token", "/api/v1/identities/references?uri="+qURI+"&limit=1&before="+url.QueryEscape(*page2.Data.Pagination.BeforeCursor), 200)
		if err := json.Unmarshal(rawBack, &pageBack); err != nil {
			t.Fatal(err)
		}
		if len(pageBack.Data.Items) != 1 || !reflect.DeepEqual(pageBack.Data.Items[0], page1.Data.Items[0]) {
			t.Fatalf("before cursor page = %+v, want %+v", pageBack.Data.Items, page1.Data.Items)
		}

		all := append(page1.Data.Items, page2.Data.Items...)
		var sawDoc, sawRow bool
		for _, item := range all {
			switch item.Kind {
			case "document":
				sawDoc = true
				if item.Path != "/data/memo.md" || item.Title != "memo" || item.FieldID != "" || item.RowID != "" || item.Reference != uri.FormatFileURI(docRes.Items[0].NodeID) {
					t.Fatalf("unexpected document reference: %+v", item)
				}
			case "row":
				sawRow = true
				if item.Path != "/data/People.data" || item.Title != "People" || item.FieldName != "Accounts" || item.RowID != string(insRes.Items[0].RowID) || item.RowTitle != "Alice Zhang" {
					t.Fatalf("unexpected row reference: %+v", item)
				}
			default:
				t.Fatalf("unexpected kind: %+v", item)
			}
		}
		if !sawDoc || !sawRow {
			t.Fatalf("expected both document and row references, got %+v", all)
		}
	})
}

func TestIdentityReferencesPreviewFieldsAndRedaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		chAllowed, err := store.EnsureChannel(ctx, "discord", "preview-allowed")
		if err != nil {
			t.Fatal(err)
		}
		chSecret, err := store.EnsureChannel(ctx, "discord", "preview-secret")
		if err != nil {
			t.Fatal(err)
		}
		grpURI := uri.FormatIdentityURI(string(chAllowed.ID), model.IdentityKindGroup, "crm_grp@group")
		secretURI := uri.FormatIdentityURI(string(chSecret.ID), model.IdentityKindContact, "secret_ceo")
		allowedMsgURI := uri.FormatMessageURI(string(chAllowed.ID), "crm_grp@group", "m10")
		allowedSessURI := uri.FormatSessionURI(string(chAllowed.ID), "crm_grp@group")

		ws := workspace.New(store, nil)
		ws.SetRedactionKey([]byte("preview-fields-test-redaction-key"))

		createRes, err := ws.CreateTable(adminCtx, jsontext.Value(`{
			"path": "/data/CRM.data",
			"name": "CRM",
			"fields": [
				{"name": "客户群", "kind": "identity"},
				{"name": "会话", "kind": "session"},
				{"name": "来源消息", "kind": "message"},
				{"name": "阶段", "kind": "select", "config": {"options": [{"name": "方案中", "color": "blue"}, {"name": "赢单", "color": "green"}]}},
				{"name": "标签", "kind": "multiSelect", "config": {"options": [{"name": "重点", "color": "orange"}, {"name": "Mattermost", "color": "purple"}]}},
				{"name": "金额", "kind": "number", "config": {"format": "integer"}},
				{"name": "已签NDA", "kind": "checkbox"},
				{"name": "跟进日期", "kind": "date", "config": {"withTime": false}},
				{"name": "备注", "kind": "text"},
				{"name": "官网", "kind": "url"}
			]
		}`), "")
		if err != nil || createRes.Status != "committed" {
			t.Fatalf("create table: %+v %v", createRes, err)
		}
		tblRead, err := ws.ReadTable(adminCtx, jsontext.Value(`"/data/CRM.data"`))
		if err != nil {
			t.Fatal(err)
		}
		fieldIDByName := map[string]base.WorkspaceFieldID{}
		for _, f := range tblRead.Fields {
			fieldIDByName[f.Name] = f.ID
		}

		viewPatch, _ := json.Marshal(map[string]any{
			"ifViewETag": tblRead.DefaultView.ViewETag,
			"fieldOrder": []base.WorkspaceFieldID{
				fieldIDByName["客户群"],
				fieldIDByName["备注"],
				fieldIDByName["阶段"],
				fieldIDByName["标签"],
				fieldIDByName["金额"],
				fieldIDByName["已签NDA"],
				fieldIDByName["跟进日期"],
				fieldIDByName["官网"],
				fieldIDByName["会话"],
				fieldIDByName["来源消息"],
			},
			"hidden": []base.WorkspaceFieldID{
				fieldIDByName["来源消息"],
				fieldIDByName["金额"],
			},
		})
		if vRes, err := ws.UpdateView(adminCtx, jsontext.Value(`"/data/CRM.data"`), tblRead.DefaultView.View.ID, jsontext.Value(viewPatch), ""); err != nil || vRes.Status != "committed" {
			t.Fatalf("UpdateView: %+v %v", vRes, err)
		}

		insRow, _ := json.Marshal(map[string]any{
			"rows": []map[string]any{{
				"客户群":   grpURI,
				"会话":    allowedSessURI,
				"来源消息":  allowedMsgURI,
				"阶段":    "方案中",
				"标签":    []string{"重点", "Mattermost"},
				"金额":    50000,
				"已签NDA": true,
				"跟进日期":  "2026-12-15",
				"备注":    "Contact " + secretURI + " next week",
				"官网":    "https://example.com/crm",
			}},
		})
		if r, err := ws.Insert(adminCtx, jsontext.Value(`"/data/CRM.data"`), jsontext.Value(insRow), ""); err != nil || r.Status != "committed" {
			t.Fatalf("Insert: %+v %v", r, err)
		}

		principals := map[string]*auth.Principal{
			"admin-token": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"scoped-reader": {
				Subject:            "key_reader",
				Kind:               auth.APIKey,
				APIKeyID:           "key_reader",
				WorkspaceRead:      true,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chAllowed.ID), ReadOnly: true}},
			},
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "preview-fields-fixture"}, "", auth.Verifiers{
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
			auth:      authentication,
			accounts:  entityRefAccountsStub{},
			keys:      entityRefKeysStub{},
			jwt:       entityRefJWTStub{},
			entities:  entityservice.New(store),
			workspace: ws,
		}
		s.engine = gin.New()
		s.initAPIRouter()

		fetch := func(token string) IdentityReferencesResp {
			t.Helper()
			req := httptest.NewRequest("GET", "/api/v1/identities/references?uri="+url.QueryEscape(grpURI), nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			s.engine.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var wrap struct {
				Data IdentityReferencesResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &wrap); err != nil {
				t.Fatal(err)
			}
			return wrap.Data
		}

		adminResp := fetch("admin-token")
		if len(adminResp.Items) != 1 {
			t.Fatalf("expected 1 reference item, got %+v", adminResp.Items)
		}
		pfs := adminResp.Items[0].PreviewFields
		if len(pfs) != 5 {
			t.Fatalf("expected 5 previewFields (capped), got %d: %+v", len(pfs), pfs)
		}
		wantOrder := []string{"备注", "阶段", "标签", "已签NDA", "跟进日期"}
		for i, wantName := range wantOrder {
			if pfs[i].Name != wantName {
				t.Fatalf("previewFields[%d].Name = %q, want %q (all=%+v)", i, pfs[i].Name, wantName, pfs)
			}
		}
		if pfs[1].Kind != "select" || pfs[1].Value != "方案中" || pfs[1].OptionColor != "blue" {
			t.Fatalf("select preview field = %+v", pfs[1])
		}
		if pfs[2].Kind != "multiSelect" || pfs[2].OptionColor != "orange" {
			t.Fatalf("multiSelect preview field = %+v", pfs[2])
		}
		if adminResp.Items[0].SourceMessageURI != allowedMsgURI {
			t.Fatalf("admin should retain sourceMessageURI, got %q", adminResp.Items[0].SourceMessageURI)
		}

		readerResp := fetch("scoped-reader")
		if len(readerResp.Items) != 1 || len(readerResp.Items[0].PreviewFields) != 5 {
			t.Fatalf("scoped reader response = %+v", readerResp.Items)
		}
		noteVal, _ := readerResp.Items[0].PreviewFields[0].Value.(string)
		if strings.Contains(noteVal, string(chSecret.ID)) || !strings.Contains(noteVal, "morning://redacted/") {
			t.Fatalf("expected secret channel URI redacted in previewField text, got %q", noteVal)
		}
		if readerResp.Items[0].SourceMessageURI != allowedMsgURI {
			t.Fatalf("expected authorized sourceMessageURI retained for scoped reader, got %q", readerResp.Items[0].SourceMessageURI)
		}

		t.Run("rowTitle_redacts_unauthorized_channel_uri", func(t *testing.T) {
			dealGrpURI := uri.FormatIdentityURI(string(chAllowed.ID), model.IdentityKindGroup, "deal_grp@group")
			dealSessURI := uri.FormatSessionURI(string(chAllowed.ID), "deal_grp@group")
			dealMsgURI := uri.FormatMessageURI(string(chAllowed.ID), "deal_grp@group", "m_deal_1")

			if r, err := ws.CreateTable(adminCtx, jsontext.Value(`{
				"path": "/data/Deals.data",
				"name": "Deals",
				"fields": [
					{"name": "标题", "kind": "text", "primary": true},
					{"name": "客户群", "kind": "identity"},
					{"name": "会话", "kind": "session"},
					{"name": "来源消息", "kind": "message"}
				]
			}`), ""); err != nil || r.Status != "committed" {
				t.Fatalf("create Deals table: %+v %v", r, err)
			}
			rawTitle := "Deal with " + secretURI
			insDeal, _ := json.Marshal(map[string]any{
				"rows": []map[string]any{{
					"标题":   rawTitle,
					"客户群":  dealGrpURI,
					"会话":   dealSessURI,
					"来源消息": dealMsgURI,
				}},
			})
			if r, err := ws.Insert(adminCtx, jsontext.Value(`"/data/Deals.data"`), jsontext.Value(insDeal), ""); err != nil || r.Status != "committed" {
				t.Fatalf("insert Deals row: %+v %v", r, err)
			}

			fetchFor := func(token string) IdentityReferencesResp {
				t.Helper()
				req := httptest.NewRequest("GET", "/api/v1/identities/references?uri="+url.QueryEscape(dealGrpURI), nil)
				req.Header.Set("Authorization", "Bearer "+token)
				rec := httptest.NewRecorder()
				s.engine.ServeHTTP(rec, req)
				if rec.Code != 200 {
					t.Fatalf("token=%s status=%d body=%s", token, rec.Code, rec.Body.String())
				}
				var wrap struct {
					Data IdentityReferencesResp `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &wrap); err != nil {
					t.Fatal(err)
				}
				return wrap.Data
			}

			adminDeals := fetchFor("admin-token")
			if len(adminDeals.Items) != 1 || adminDeals.Items[0].RowTitle != rawTitle {
				t.Fatalf("admin Deals rowTitle = %+v, want %q", adminDeals.Items, rawTitle)
			}

			readerDeals := fetchFor("scoped-reader")
			if len(readerDeals.Items) != 1 {
				t.Fatalf("scoped reader Deals items = %+v", readerDeals.Items)
			}
			item := readerDeals.Items[0]
			if item.SourceMessageURI != dealMsgURI {
				t.Fatalf("expected authorized row to keep sourceMessageURI %q, got %q", dealMsgURI, item.SourceMessageURI)
			}
			if !strings.Contains(item.RowTitle, "morning://redacted/") ||
				strings.Contains(item.RowTitle, string(chSecret.ID)) ||
				strings.Contains(item.RowTitle, secretURI) ||
				strings.Contains(item.RowTitle, "secret_ceo") {
				t.Fatalf("expected unauthorized channel URI redacted in rowTitle, got %q", item.RowTitle)
			}
		})
	})
}

func TestIdentityReferencesUnauthorizedSourceChannelSuppressesPlainText(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		chA, err := store.EnsureChannel(ctx, "discord", "m1-channel-a")
		if err != nil {
			t.Fatal(err)
		}
		chB, err := store.EnsureChannel(ctx, "discord", "m1-channel-b")
		if err != nil {
			t.Fatal(err)
		}
		grpURI := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindGroup, "allowed_grp@group")
		allowedSessURI := uri.FormatSessionURI(string(chA.ID), "allowed_grp@group")
		secretMsgURI := uri.FormatMessageURI(string(chB.ID), "secret_room", "m_secret_1")
		secretSessURI := uri.FormatSessionURI(string(chB.ID), "secret_room_2")

		ws := workspace.New(store, nil)
		ws.SetRedactionKey([]byte("m1-plain-text-redaction-key"))

		createRes, err := ws.CreateTable(adminCtx, jsontext.Value(`{
			"path": "/data/CrossChannelCRM.data",
			"name": "CrossChannelCRM",
			"fields": [
				{"name": "标题", "kind": "text", "primary": true},
				{"name": "客户群", "kind": "identity"},
				{"name": "会话", "kind": "session"},
				{"name": "来源消息", "kind": "message"},
				{"name": "摘要", "kind": "text"},
				{"name": "官网", "kind": "url"},
				{"name": "阶段", "kind": "select", "config": {"options": [{"name": "机密谈判", "color": "red"}, {"name": "公开", "color": "green"}]}}
			]
		}`), "")
		if err != nil || createRes.Status != "committed" {
			t.Fatalf("create table: %+v %v", createRes, err)
		}

		insRows, _ := json.Marshal(map[string]any{
			"rows": []map[string]any{
				{
					"标题":   "Board Acquisition TopSecretAlpha",
					"客户群":  grpURI,
					"会话":   allowedSessURI,
					"来源消息": secretMsgURI,
					"摘要":   "Private deal floor price TopSecretBeta without any URI",
					"官网":   "https://secret-internal.example/gamma",
					"阶段":   "机密谈判",
				},
				{
					"标题":  "Private Session TopSecretDelta",
					"客户群": grpURI,
					"会话":  secretSessURI,
					"摘要":  "Confidential roadmap TopSecretEpsilon without any URI",
					"官网":  "https://secret-roadmap.example/zeta",
					"阶段":  "机密谈判",
				},
			},
		})
		if r, err := ws.Insert(adminCtx, jsontext.Value(`"/data/CrossChannelCRM.data"`), jsontext.Value(insRows), ""); err != nil || r.Status != "committed" {
			t.Fatalf("Insert: %+v %v", r, err)
		}

		principals := map[string]*auth.Principal{
			"admin-token": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"scoped-a-only": {
				Subject:            "key_a_only",
				Kind:               auth.APIKey,
				APIKeyID:           "key_a_only",
				WorkspaceRead:      true,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chA.ID), ReadOnly: true}},
			},
			"scoped-both": {
				Subject:       "key_both",
				Kind:          auth.APIKey,
				APIKeyID:      "key_both",
				WorkspaceRead: true,
				ChannelPermissions: []base.ChannelPermission{
					{ChannelID: string(chA.ID), ReadOnly: true},
					{ChannelID: string(chB.ID), ReadOnly: true},
				},
			},
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "m1-fixture"}, "", auth.Verifiers{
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
			auth:      authentication,
			accounts:  entityRefAccountsStub{},
			keys:      entityRefKeysStub{},
			jwt:       entityRefJWTStub{},
			entities:  entityservice.New(store),
			workspace: ws,
		}
		s.engine = gin.New()
		s.initAPIRouter()

		fetch := func(token string) (string, IdentityReferencesResp) {
			t.Helper()
			req := httptest.NewRequest("GET", "/api/v1/identities/references?uri="+url.QueryEscape(grpURI), nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			s.engine.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatalf("token=%s status=%d body=%s", token, rec.Code, rec.Body.String())
			}
			var wrap struct {
				Data IdentityReferencesResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &wrap); err != nil {
				t.Fatal(err)
			}
			return rec.Body.String(), wrap.Data
		}

		restrictedBody, restrictedResp := fetch("scoped-a-only")
		if len(restrictedResp.Items) != 2 {
			t.Fatalf("scoped-a-only expected 2 reference items, got %+v", restrictedResp.Items)
		}
		for _, secret := range []string{
			"TopSecretAlpha",
			"TopSecretBeta",
			"secret-internal.example",
			"TopSecretDelta",
			"TopSecretEpsilon",
			"secret-roadmap.example",
			"机密谈判",
			string(chB.ID),
		} {
			if strings.Contains(restrictedBody, secret) {
				t.Fatalf("scoped-a-only response leaked unauthorized Channel B plain text %q: %s", secret, restrictedBody)
			}
		}
		for i, item := range restrictedResp.Items {
			if len(item.PreviewFields) != 0 {
				t.Fatalf("scoped-a-only item[%d] expected empty previewFields, got %+v", i, item.PreviewFields)
			}
			if item.SourceMessageURI != "" {
				t.Fatalf("scoped-a-only item[%d] expected empty sourceMessageURI, got %q", i, item.SourceMessageURI)
			}
		}

		for _, token := range []string{"admin-token", "scoped-both"} {
			body, resp := fetch(token)
			if len(resp.Items) != 2 {
				t.Fatalf("%s expected 2 reference items, got %+v", token, resp.Items)
			}
			for i, item := range resp.Items {
				if len(item.PreviewFields) != 4 {
					t.Fatalf("%s item[%d] expected 4 previewFields, got %+v", token, i, item.PreviewFields)
				}
			}
			for _, expected := range []string{"TopSecretBeta", "TopSecretEpsilon", "https://secret-internal.example/gamma", "机密谈判", secretMsgURI} {
				if !strings.Contains(body, expected) {
					t.Fatalf("%s expected authorized content %q in response: %s", token, expected, body)
				}
			}
		}
	})
}
