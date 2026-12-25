package http

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func connectMCPClient(t *testing.T, serverURL, apiKey string) *sdkmcp.ClientSession {
	t.Helper()
	client, err := platform.New(serverURL, apiKey)
	if err != nil {
		t.Fatalf("platform.New: %v", err)
	}
	t.Cleanup(client.Close)
	server := morningmcp.NewServer(morningmcp.NewPlatformBackend(client))
	clientTransport, serverTransport := sdkmcp.NewInMemoryTransports()
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- server.Run(t.Context(), serverTransport)
	}()
	mcpClient := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "ac5-test", Version: "1.0.0"}, nil)
	session, err := mcpClient.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		<-serverDone
	})
	return session
}

func mcpToolText(res *sdkmcp.CallToolResult) string {
	for _, c := range res.Content {
		if text, ok := c.(*sdkmcp.TextContent); ok {
			return text.Text
		}
	}
	return ""
}

func TestAC5WorkspaceReadScopeHTTPAndMCP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		adminPrincipal := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, adminPrincipal)

		ch1, err := store.EnsureChannel(ctx, "discord", "ac5-ch1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(ctx, "discord", "ac5-ch2")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "alice", Name: "Alice Ch1", AvatarURL: "https://example.invalid/alice.png"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "bob", Name: "Bob Ch2", AvatarURL: "https://example.invalid/bob.png"}); err != nil {
			t.Fatal(err)
		}
		id1URI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "alice")
		id2URI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "bob")
		if _, err := store.UpsertIdentityNote(ctx, id2URI, "底价50万 仅管理员可见", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})

		accounts := &catalogAccounts{}
		accounts.principal.Store(adminPrincipal)
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		resources := aiservice.New(store, nil, registry, nil)
		catalog := management.NewCatalog(accounts, resources, registry, channels)
		ws := workspace.New(store, catalog)
		ws.SetRedactionKey([]byte("http-test-hmac-redaction-key-32b"))
		entries := management.WorkspaceEntries(accounts, ws)
		if err := registry.Register(append(entries, catalog.Entries()...)...); err != nil {
			t.Fatal(err)
		}

		docRes, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{
			RequestID:   uuid.NewV7().String(),
			Path:        "/data/ac5-doc.md",
			IfNoneMatch: "*",
			Content:     "ac5shared document linking [Alice](" + id1URI + ") and [Bob](" + id2URI + ").\n",
		})
		if err != nil || docRes.Status != "committed" {
			t.Fatalf("write ac5-doc.md: %+v %v", docRes, err)
		}
		receiptID := docRes.RequestID

		tblCreate, err := ws.CreateTable(adminCtx, jsontext.Value(`{
			"path": "/data/Accounts ac5shared",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "identity"},
				{"name": "Members", "kind": "identity", "config": {"multiple": true}}
			],
			"fullText": ["Title"]
		}`), "")
		if err != nil || tblCreate.Status != "committed" {
			t.Fatalf("create table: %+v %v", tblCreate, err)
		}
		tableID := tblCreate.Items[0].NodeID
		tblDef, err := ws.ReadTable(adminCtx, jsontext.Value(`"/data/Accounts ac5shared"`))
		if err != nil {
			t.Fatal(err)
		}
		var ownerFID, membersFID base.WorkspaceFieldID
		for _, f := range tblDef.Fields {
			switch f.Name {
			case "Owner":
				ownerFID = f.ID
			case "Members":
				membersFID = f.ID
			}
		}
		insRes, err := ws.Insert(adminCtx, jsontext.Value(`"/data/Accounts ac5shared"`), jsontext.Value(fmt.Sprintf(
			`{"rows":[{"Title":"Deal ac5shared","Owner":%q,"Members":[%q,%q]}]}`,
			id2URI, id1URI, id2URI,
		)), "")
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("insert row: %+v %v", insRes, err)
		}
		rowID := insRes.Items[0].RowID

		principals := map[string]*auth.Principal{
			"admin-key": adminPrincipal,
			"ws-ch1-key": auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
				ID:                 "key_ws_ch1",
				WorkspaceRead:      true,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			}),
			"no-ws-key": auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
				ID:          "key_no_ws",
				AllChannels: true,
			}),
			"link-peer": {
				Kind:          auth.InstanceLink,
				Subject:       "link_peer",
				Admin:         true,
				WorkspaceRead: true,
				AllChannels:   true,
			},
		}

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "ac5-fixture"}, "", auth.Verifiers{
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
		svc := &Service{
			engine:      gin.New(),
			auth:        authentication,
			accounts:    entityRefAccountsStub{},
			keys:        entityRefKeysStub{},
			jwt:         entityRefJWTStub{},
			channels:    channels,
			entities:    entityservice.New(store),
			workspace:   ws,
			catalog:     catalog,
			callTimeout: 5 * time.Second,
		}
		svc.initAPIRouter()
		srv := httptest.NewServer(svc.engine)
		t.Cleanup(srv.Close)

		do := func(token, method, path, body string, want int) []byte {
			t.Helper()
			var reader *strings.Reader
			if body != "" {
				reader = strings.NewReader(body)
			} else {
				reader = strings.NewReader("")
			}
			req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, reader)
			if err != nil {
				t.Fatal(err)
			}
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var buf strings.Builder
			tmp := make([]byte, 4096)
			for {
				n, rerr := resp.Body.Read(tmp)
				if n > 0 {
					buf.Write(tmp[:n])
				}
				if rerr != nil {
					break
				}
			}
			if resp.StatusCode != want {
				t.Fatalf("%s %s (token=%q): status=%d body=%s, want %d", method, path, token, resp.StatusCode, buf.String(), want)
			}
			return []byte(buf.String())
		}

		wsSearchRaw := do("ws-ch1-key", http.MethodPost, "/api/v1/workspace/search", `{"query":"ac5shared"}`, 200)
		if strings.Contains(string(wsSearchRaw), string(ch2.ID)) || strings.Contains(string(wsSearchRaw), id2URI) {
			t.Fatalf("ws-ch1-key HTTP search leaked ch2 identity URI: %s", wsSearchRaw)
		}
		if !strings.Contains(string(wsSearchRaw), "morning://redacted/") || !strings.Contains(string(wsSearchRaw), id1URI) {
			t.Fatalf("ws-ch1-key HTTP search missing redaction or ch1 URI: %s", wsSearchRaw)
		}
		var wsSearchResp struct {
			Data WorkspaceSearchResp `json:"data"`
		}
		if err := json.Unmarshal(wsSearchRaw, &wsSearchResp); err != nil {
			t.Fatal(err)
		}
		gotKinds := make([]string, 0, len(wsSearchResp.Data.Items))
		for _, item := range wsSearchResp.Data.Items {
			gotKinds = append(gotKinds, item.Kind)
		}
		slices.Sort(gotKinds)
		if !slices.Equal(gotKinds, []string{"document", "row", "table"}) {
			t.Fatalf("ws-ch1-key HTTP search kinds = %v, want [document row table]", gotKinds)
		}

		noteRaw := do("ws-ch1-key", http.MethodPost, "/api/v1/workspace/search", `{"query":"底价50万"}`, 200)
		var noteResp struct {
			Data WorkspaceSearchResp `json:"data"`
		}
		if err := json.Unmarshal(noteRaw, &noteResp); err != nil || len(noteResp.Data.Items) != 0 {
			t.Fatalf("ws-ch1-key note search leaked: %s %v", noteRaw, err)
		}

		for _, kind := range []string{"catalog", "plugin"} {
			do("ws-ch1-key", http.MethodPost, "/api/v1/workspace/search", fmt.Sprintf(`{"query":"ac5shared","kinds":[%q]}`, kind), 403)
		}
		do("ws-ch1-key", http.MethodPost, "/api/v1/workspace/search", `{"query":"ac5shared","kinds":["setting"]}`, 400)

		docReadRaw := do("ws-ch1-key", http.MethodGet, "/api/v1/workspace/files?path=/data/ac5-doc.md", "", 200)
		if strings.Contains(string(docReadRaw), string(ch2.ID)) || strings.Contains(string(docReadRaw), id2URI) {
			t.Fatalf("ws-ch1-key HTTP document read leaked ch2 URI: %s", docReadRaw)
		}
		if !strings.Contains(string(docReadRaw), "morning://redacted/") || !strings.Contains(string(docReadRaw), id1URI) {
			t.Fatalf("ws-ch1-key HTTP document read missing redaction/ch1 URI: %s", docReadRaw)
		}
		do("ws-ch1-key", http.MethodGet, "/api/v1/workspace/files/list?path=/data", "", 200)
		do("ws-ch1-key", http.MethodGet, "/api/v1/workspace/nodes?nameContains=ac5", "", 200)
		do("ws-ch1-key", http.MethodGet, "/api/v1/workspace/tables/"+string(tableID), "", 200)
		do("ws-ch1-key", http.MethodGet, "/api/v1/workspace/tables/"+string(tableID)+"/views", "", 200)
		do("ws-ch1-key", http.MethodGet, "/api/v1/workspace/tables/"+string(tableID)+"/views/"+string(tblDef.DefaultView.View.ID), "", 200)
		do("ws-ch1-key", http.MethodPost, "/api/v1/workspace/tables/"+string(tableID)+"/rows/query", `{"aggregate":[{"name":"total","op":"count"}]}`, 200)

		rowsRaw := do("ws-ch1-key", http.MethodPost, "/api/v1/workspace/tables/"+string(tableID)+"/rows/query", `{"limit":10}`, 200)
		if strings.Contains(string(rowsRaw), `"display"`) {
			t.Fatalf("rows query must not contain display field: %s", rowsRaw)
		}
		if strings.Contains(string(rowsRaw), "Bob Ch2") || strings.Contains(string(rowsRaw), string(ch2.ID)) || strings.Contains(string(rowsRaw), id2URI) {
			t.Fatalf("ws-ch1-key rows query leaked ch2 identity secret: %s", rowsRaw)
		}
		var rowsResp struct {
			Data struct {
				Items []struct {
					Values map[string]jsontext.Value `json:"values"`
				} `json:"items"`
				Refs *WorkspaceRefsResp `json:"refs"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rowsRaw, &rowsResp); err != nil || len(rowsResp.Data.Items) != 1 {
			t.Fatalf("ws-ch1-key rows query: %s %v", rowsRaw, err)
		}
		var redactedOwnerVal string
		if err := json.Unmarshal(rowsResp.Data.Items[0].Values[string(ownerFID)], &redactedOwnerVal); err != nil || !strings.HasPrefix(redactedOwnerVal, "morning://redacted/") {
			t.Fatalf("ws-ch1-key ch2 Owner value = %s, want morning://redacted/...", rowsResp.Data.Items[0].Values[string(ownerFID)])
		}
		var memberVals []string
		if err := json.Unmarshal(rowsResp.Data.Items[0].Values[string(membersFID)], &memberVals); err != nil || len(memberVals) != 2 || memberVals[0] != id1URI || memberVals[1] != redactedOwnerVal {
			t.Fatalf("ws-ch1-key Members values = %v, want [%s, %s]", memberVals, id1URI, redactedOwnerVal)
		}
		if rowsResp.Data.Refs == nil {
			t.Fatalf("ws-ch1-key rows query missing refs for ch1: %s", rowsRaw)
		}
		if _, leaked := rowsResp.Data.Refs.Identities[id2URI]; leaked {
			t.Fatalf("ws-ch1-key leaked ch2 identity in refs: %+v", rowsResp.Data.Refs.Identities)
		}
		if _, leaked := rowsResp.Data.Refs.Identities[redactedOwnerVal]; leaked {
			t.Fatalf("ws-ch1-key redacted URI must not appear in refs: %+v", rowsResp.Data.Refs.Identities)
		}
		aliceRef, ok := rowsResp.Data.Refs.Identities[id1URI]
		if !ok || aliceRef.Name != "Alice Ch1" || aliceRef.ChannelID != string(ch1.ID) || aliceRef.SourceID != "alice" || aliceRef.Kind != "contact" || aliceRef.AvatarURL != "https://example.invalid/alice.png" {
			t.Fatalf("ws-ch1-key ch1 identity ref = %+v (ok=%v)", aliceRef, ok)
		}
		if strings.Contains(string(rowsRaw), "bob.png") {
			t.Fatalf("ws-ch1-key refs leaked unauthorized avatarURL: %s", rowsRaw)
		}

		exactRaw := do("ws-ch1-key", http.MethodPost, "/api/v1/workspace/tables/"+string(tableID)+"/rows/query", fmt.Sprintf(`{"rows":[%q]}`, rowID), 200)
		if strings.Contains(string(exactRaw), "Bob Ch2") || strings.Contains(string(exactRaw), string(ch2.ID)) {
			t.Fatalf("ws-ch1-key exact query leaked ch2 identity details: %s", exactRaw)
		}

		qID1 := url.QueryEscape(id1URI)
		qID2 := url.QueryEscape(id2URI)
		qMissing := url.QueryEscape(uri.FormatIdentityURI(string(base.NewChannelID()), model.IdentityKindContact, "missing"))

		refsCh1Raw := do("ws-ch1-key", http.MethodGet, "/api/v1/identities/references?uri="+qID1, "", 200)
		var refsResp struct {
			Data IdentityReferencesResp `json:"data"`
		}
		if err := json.Unmarshal(refsCh1Raw, &refsResp); err != nil || len(refsResp.Data.Items) != 2 {
			t.Fatalf("ws-ch1-key ch1 references: %s %v", refsCh1Raw, err)
		}
		do("ws-ch1-key", http.MethodGet, "/api/v1/identities/references?uri="+qID2, "", 404)
		do("ws-ch1-key", http.MethodGet, "/api/v1/identities/references?uri="+qMissing, "", 404)
		detailCh1Raw := do("ws-ch1-key", http.MethodGet, "/api/v1/identities/detail?uri="+qID1, "", 200)
		if strings.Contains(string(detailCh1Raw), `"note"`) || strings.Contains(string(detailCh1Raw), `"firstSeen"`) {
			t.Fatalf("ws-ch1-key detail leaked admin fields: %s", detailCh1Raw)
		}
		do("ws-ch1-key", http.MethodGet, "/api/v1/identities/detail?uri="+qID2, "", 404)

		for _, writeCall := range []struct {
			method, path, body string
		}{
			{http.MethodPut, "/api/v1/workspace/files", `{"path":"/data/denied.md","ifNoneMatch":"*","content":"x"}`},
			{http.MethodPost, "/api/v1/workspace/files/apply-patch", `patch`},
			{http.MethodPost, "/api/v1/workspace/files/move", `{"path":"/data/ac5-doc.md","destination":"/data/x.md"}`},
			{http.MethodDelete, "/api/v1/workspace/files/subtree", ""},
			{http.MethodPost, "/api/v1/workspace/tables", `{"path":"/data/denied.data"}`},
			{http.MethodPatch, "/api/v1/workspace/tables/" + string(tableID), `{}`},
			{http.MethodDelete, "/api/v1/workspace/tables/" + string(tableID), ""},
			{http.MethodPost, "/api/v1/workspace/tables/" + string(tableID) + "/rows", `{"rows":[{"Title":"x"}]}`},
			{http.MethodPatch, "/api/v1/workspace/tables/" + string(tableID) + "/rows", `{}`},
			{http.MethodPost, "/api/v1/workspace/tables/" + string(tableID) + "/rows/delete", `{}`},
			{http.MethodPost, "/api/v1/workspace/batches", `{"items":[]}`},
			{http.MethodGet, "/api/v1/workspace/writes/" + receiptID, ""},
		} {
			do("ws-ch1-key", writeCall.method, writeCall.path, writeCall.body, 403)
		}

		for _, token := range []string{"no-ws-key", "link-peer"} {
			do(token, http.MethodPost, "/api/v1/workspace/search", `{"query":"ac5shared"}`, 403)
			do(token, http.MethodGet, "/api/v1/workspace/files?path=/data/ac5-doc.md", "", 403)
			do(token, http.MethodGet, "/api/v1/workspace/files/list?path=/data", "", 403)
			do(token, http.MethodGet, "/api/v1/workspace/nodes?nameContains=ac5", "", 403)
			do(token, http.MethodGet, "/api/v1/workspace/tables/"+string(tableID), "", 403)
			do(token, http.MethodGet, "/api/v1/workspace/tables/"+string(tableID)+"/views", "", 403)
			do(token, http.MethodGet, "/api/v1/workspace/tables/"+string(tableID)+"/views/"+string(tblDef.DefaultView.View.ID), "", 403)
			do(token, http.MethodPost, "/api/v1/workspace/tables/"+string(tableID)+"/rows/query", `{"limit":10}`, 403)
			do(token, http.MethodGet, "/api/v1/identities/references?uri="+qID1, "", 403)
		}

		adminSearchRaw := do("admin-key", http.MethodPost, "/api/v1/workspace/search", `{"query":"ac5shared"}`, 200)
		if strings.Contains(string(adminSearchRaw), `"kind":"setting"`) {
			t.Fatalf("admin search unexpectedly returned removed setting kind: %s", adminSearchRaw)
		}
		do("admin-key", http.MethodPost, "/api/v1/workspace/search", `{"query":"ac5shared","kinds":["setting"]}`, 400)
		do("admin-key", http.MethodPost, "/api/v1/workspace/search", `{"query":"content search","kinds":["catalog"]}`, 200)
		do("admin-key", http.MethodGet, "/api/v1/workspace/writes/"+receiptID, "", 200)
		do("admin-key", http.MethodGet, "/api/v1/identities/references?uri="+qID2, "", 200)
		adminRowsRaw := do("admin-key", http.MethodPost, "/api/v1/workspace/tables/"+string(tableID)+"/rows/query", `{"limit":10}`, 200)
		if !strings.Contains(string(adminRowsRaw), "Bob Ch2") {
			t.Fatalf("admin unredacted identity display regression: %s", adminRowsRaw)
		}

		wsMCPSession := connectMCPClient(t, srv.URL, "ws-ch1-key")
		mcpRes, err := wsMCPSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "search",
			Arguments: map[string]any{"query": "ac5shared"},
		})
		if err != nil || mcpRes.IsError {
			t.Fatalf("MCP ws-ch1-key search: err=%v res=%+v", err, mcpRes)
		}
		mcpText := mcpToolText(mcpRes)
		if strings.Contains(mcpText, string(ch2.ID)) || strings.Contains(mcpText, id2URI) {
			t.Fatalf("MCP ws-ch1-key search leaked ch2 URI: %s", mcpText)
		}
		var mcpOut morningmcp.SearchOutput
		if err := json.Unmarshal([]byte(mcpText), &mcpOut); err != nil {
			t.Fatalf("decode MCP search: %v", err)
		}
		mcpKinds := make([]string, 0, len(mcpOut.Items))
		for _, item := range mcpOut.Items {
			mcpKinds = append(mcpKinds, item.Kind)
		}
		slices.Sort(mcpKinds)
		if !slices.Equal(mcpKinds, []string{"document", "row", "table"}) {
			t.Fatalf("MCP ws-ch1-key search kinds = %v, want [document row table]", mcpKinds)
		}

		mcpNoteRes, err := wsMCPSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "search",
			Arguments: map[string]any{"query": "底价50万"},
		})
		if err != nil || mcpNoteRes.IsError {
			t.Fatalf("MCP ws-ch1-key note search: err=%v res=%+v", err, mcpNoteRes)
		}
		var mcpNoteOut morningmcp.SearchOutput
		if err := json.Unmarshal([]byte(mcpToolText(mcpNoteRes)), &mcpNoteOut); err != nil || len(mcpNoteOut.Items) != 0 {
			t.Fatalf("MCP note search leaked: %+v %v", mcpNoteOut, err)
		}

		mcpCatalogRes, err := wsMCPSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "search",
			Arguments: map[string]any{"query": "ac5shared", "kinds": []string{"catalog"}},
		})
		if err != nil || !mcpCatalogRes.IsError || !strings.Contains(mcpToolText(mcpCatalogRes), "morningcli.platform_forbidden") {
			t.Fatalf("MCP ws-ch1-key catalog search should fail with forbidden: err=%v res=%+v text=%q", err, mcpCatalogRes, mcpToolText(mcpCatalogRes))
		}

		mcpCh2MsgRes, err := wsMCPSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "message.list",
			Arguments: map[string]any{"channelID": string(ch2.ID), "sessionID": "s_1"},
		})
		if err != nil || !mcpCh2MsgRes.IsError || !strings.Contains(mcpToolText(mcpCh2MsgRes), "morningcli.platform_forbidden") {
			t.Fatalf("MCP ws-ch1-key ch2 message.list should fail with forbidden: err=%v res=%+v text=%q", err, mcpCh2MsgRes, mcpToolText(mcpCh2MsgRes))
		}

		mcpDirRes, err := wsMCPSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "directory.search",
			Arguments: map[string]any{},
		})
		if err != nil || mcpDirRes.IsError {
			t.Fatalf("MCP ws-ch1-key directory.search: err=%v res=%+v", err, mcpDirRes)
		}
		var dirOut morningmcp.DirectorySearchOutput
		if err := json.Unmarshal([]byte(mcpToolText(mcpDirRes)), &dirOut); err != nil {
			t.Fatalf("decode directory.search: %v", err)
		}
		if len(dirOut.Items) != 1 || dirOut.Items[0].ChannelID != string(ch1.ID) || dirOut.Items[0].NotePreview != "" {
			t.Fatalf("MCP ws-ch1-key directory.search unexpected items: %+v", dirOut.Items)
		}

		mcpTableRes, err := wsMCPSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "table.query",
			Arguments: map[string]any{"table": string(tableID), "limit": 10},
		})
		if err != nil || mcpTableRes.IsError {
			t.Fatalf("MCP ws-ch1-key table.query: err=%v res=%+v", err, mcpTableRes)
		}
		mcpTableText := mcpToolText(mcpTableRes)
		if !strings.Contains(mcpTableText, "Alice Ch1") {
			t.Fatalf("MCP ws-ch1-key table.query missing authorized identity ref: %s", mcpTableText)
		}
		if strings.Contains(mcpTableText, "avatarURL") || strings.Contains(mcpTableText, "alice.png") || strings.Contains(mcpTableText, "bob.png") {
			t.Fatalf("MCP ws-ch1-key table.query must omit avatarURL: %s", mcpTableText)
		}

		noWsMCPSession := connectMCPClient(t, srv.URL, "no-ws-key")
		noWsMCPRes, err := noWsMCPSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "search",
			Arguments: map[string]any{"query": "ac5shared"},
		})
		if err != nil || !noWsMCPRes.IsError || !strings.Contains(mcpToolText(noWsMCPRes), "morningcli.platform_forbidden") {
			t.Fatalf("MCP no-ws-key search should fail with forbidden: err=%v res=%+v text=%q", err, noWsMCPRes, mcpToolText(noWsMCPRes))
		}
	})
}
