package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type tablePortFixture struct {
	router   *gin.Engine
	domain   *workspace.Service
	accounts *catalogAccounts
	channels *channelservice.Service
	catalog  *management.Catalog
	registry *agenttool.Registry
}

func newTablePortFixture(t *testing.T, store *db.Store, h *database.Handle) tablePortFixture {
	t.Helper()
	accounts := &catalogAccounts{}
	accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
	channels, e := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := channels.Close(); e != nil {
			t.Error(e)
		}
	})
	registry, e := agenttool.NewRegistry(nil)
	if e != nil {
		t.Fatal(e)
	}
	resources := aiservice.New(store, nil, registry, nil)
	catalog := management.NewCatalog(accounts, resources, registry, channels)
	domain := workspace.New(store, catalog)
	scripts := scriptservice.New(catalog, resources, nil, nil, scriptdb.New(h))
	scripts.SetTables(domain)
	t.Cleanup(scripts.Close)
	entries := management.WorkspaceEntries(accounts, domain)
	receipts := &management.Late[management.ScriptReceipts]{}
	receipts.Set(scripts)
	entries = append(entries, management.SystemEntries(accounts, management.SystemServices{Workspace: domain, Scripts: receipts})...)
	if e := registry.Register(append(append(entries, catalog.Entries()...), scripts.Entries()...)...); e != nil {
		t.Fatal(e)
	}
	authentication, e := auth.New(baseconf.AuthConfig{CookieName: "workspace-fixture"}, "", auth.Verifiers{Bearer: func(ctx context.Context, token string) (*auth.Principal, error) {
		if token != "synthetic" {
			return nil, errors.ErrUnauthenticated
		}
		return accounts.Get(ctx, "fixture-key")
	}})
	if e != nil {
		t.Fatal(e)
	}
	svc := &Service{catalog: catalog}
	svc.SetWorkspace(domain)
	router := gin.New()
	router.UseRawPath = true
	router.UnescapePathValues = false
	api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
	svc.initWorkspaceRouter(api)
	api.POST("/call", svc.handleCallFunction)
	api.GET("/toolcatalog", svc.handleSearchTools)
	return tablePortFixture{router, domain, accounts, channels, catalog, registry}
}

func TestWorkspaceNodeNameSearch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		fixture := newTablePortFixture(t, store, h)
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			for _, name := range []string{"/Projects", "/Projects/Design handbook.md", "/A Design note.md", "/Projects/50%_done.md", "/Projects/50AxDone.md", "/Projects/École.md", "/Projects/ΟΣ.md", "/Projects/Other.md"} {
				kind := "document"
				if name == "/Projects" {
					kind = "directory"
				}
				if _, err := tx.CreateNode(name, kind, "zzzz"); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		search := func(t *testing.T, query string, status int) []WorkspaceNodeMatchResp {
			t.Helper()
			request := httptest.NewRequest("GET", "/api/v1/workspace/nodes?"+query, nil)
			request.Header.Set("Authorization", "Bearer synthetic")
			response := httptest.NewRecorder()
			fixture.router.ServeHTTP(response, request)
			if response.Code != status {
				t.Fatalf("%s: got status %d, want %d: %s", query, response.Code, status, response.Body.String())
			}
			if status != 200 {
				return nil
			}
			var result SuccessResp[[]WorkspaceNodeMatchResp]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			return result.Data
		}
		type summary struct{ Path, Name, Kind string }
		summarize := func(rows []WorkspaceNodeMatchResp) []summary {
			out := make([]summary, 0, len(rows))
			for _, r := range rows {
				if r.NodeID == "" || r.ParentID == "" || r.UpdatedAt.IsZero() {
					t.Fatalf("node match missing required metadata: %+v", r)
				}
				if r.Kind == "document" && (r.SizeBytes == nil || *r.SizeBytes != 4) {
					t.Fatalf("document match sizeBytes = %v, want 4: %+v", r.SizeBytes, r)
				}
				if r.Kind == "directory" && r.ItemCount == nil {
					t.Fatalf("directory match missing itemCount: %+v", r)
				}
				out = append(out, summary{Path: r.Path, Name: r.Name, Kind: r.Kind})
			}
			return out
		}
		match := func(path, name string) summary {
			return summary{Path: path, Name: name, Kind: "document"}
		}
		for _, example := range []struct {
			label, text, limit string
			want               []summary
		}{
			{"finds and ranks a name inside an unlisted folder", "des", "", []summary{match("/Projects/Design handbook.md", "Design handbook"), match("/A Design note.md", "A Design note")}},
			{"ignores case and applies the limit after ranking", "dEs", "1", []summary{match("/Projects/Design handbook.md", "Design handbook")}},
			{"ignores Unicode case on both databases", "éCO", "", []summary{match("/Projects/École.md", "École")}},
			{"folds final sigma as the same letter", "ος", "", []summary{match("/Projects/ΟΣ.md", "ΟΣ")}},
			{"treats percent as literal", "50%", "", []summary{match("/Projects/50%_done.md", "50%_done")}},
			{"treats underscore as literal", "_done", "", []summary{match("/Projects/50%_done.md", "50%_done")}},
			{"returns an empty array when only document content matches", "zzzz", "", []summary{}},
		} {
			t.Run(example.label, func(t *testing.T) {
				query := url.Values{"nameContains": {example.text}}
				if example.limit != "" {
					query.Set("limit", example.limit)
				}
				if got := summarize(search(t, query.Encode(), 200)); !reflect.DeepEqual(got, example.want) {
					t.Fatalf("got %v, want %v", got, example.want)
				}
			})
		}
		allNodes := search(t, "sort=name_asc&limit=3", 200)
		if len(allNodes) != 3 {
			t.Fatalf("empty query limit=3 got %d nodes", len(allNodes))
		}
		nextPage := search(t, "sort=name_asc&limit=3&after="+url.QueryEscape(allNodes[2].NodeID), 200)
		if len(nextPage) != 3 || nextPage[0].NodeID == allNodes[2].NodeID {
			t.Fatalf("cursor page invalid: %+v", nextPage)
		}
		search(t, "nameContains=des&limit=201", 400)
		search(t, "nameContains=des&limit=0", 400)
		search(t, "sort=bogus", 400)
		fixture.accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", AllChannels: true})
		search(t, "nameContains=des", 403)
	})
}

func TestWorkspaceHTTPAndCatalogReadOnly(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		router, domain, accounts, channels := f.router, f.domain, f.accounts, f.channels
		send := func(method, p, body, media string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, p, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			if media != "" {
				req.Header.Set("Content-Type", media)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}
		call := func(method, p, body, media string, status int) []byte {
			t.Helper()
			rec := send(method, p, body, media)
			if rec.Code != status {
				t.Fatalf("%s %s: %d %s", method, p, rec.Code, rec.Body.String())
			}
			return rec.Body.Bytes()
		}
		id := uuid.NewV7().String()
		patch := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add File: /data/http.md\n+hello\n*** End Patch\n", id)
		direct := call("POST", "/api/v1/workspace/files/apply-patch", patch, "text/plain", 200)
		var result struct {
			Data WorkspaceWriteResp `json:"data"`
		}
		if e := json.Unmarshal(direct, &result); e != nil {
			t.Fatal(e)
		}
		if result.Data.Status != "committed" {
			t.Fatalf("raw HTTP: %s", direct)
		}
		raw, e := json.Marshal(map[string]any{"name": "system.audit", "args": map[string]string{"kind": "receipt", "id": id}})
		if e != nil {
			t.Fatal(e)
		}
		response := call("POST", "/api/v1/call", string(raw), "application/json", 200)
		var returned struct {
			Data struct {
				Output string `json:"output"`
			} `json:"data"`
		}
		if e := json.Unmarshal(response, &returned); e != nil {
			t.Fatal(e)
		}
		var replay model.WorkspaceWriteResult
		if e := json.Unmarshal([]byte(returned.Data.Output), &replay); e != nil {
			t.Fatal(e)
		}
		if replay.Status != "committed" || replay.Items[0].ETag != result.Data.Items[0].ETag {
			t.Fatalf("transport facts diverged: %s", response)
		}
		count := func() []int64 {
			t.Helper()
			out := []int64{}
			for _, table := range []any{&model.WorkspaceNode{}, &model.WorkspaceDefinition{}, &model.WorkspaceRow{}, &model.WorkspaceReceipt{}} {
				var n int64
				if e := h.Read().Model(table).Count(&n).Error; e != nil {
					t.Fatal(e)
				}
				out = append(out, n)
			}
			return out
		}
		before := count()
		applyPatch := func(patch string) []byte {
			t.Helper()
			raw, err := json.Marshal(map[string]any{"requestID": uuid.NewV7().String(), "items": []any{map[string]string{"kind": "patch", "patch": patch}}})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
		protectedPatch := applyPatch("*** Begin Patch\n*** Delete Directory: /\n*** If Match: root\n*** End Patch")
		oversizedPatch := applyPatch("*** Begin Patch\n" + strings.Repeat("*** Add Directory: /topic/test\n", 101) + "*** End Patch")
		for _, tc := range []struct {
			name, args, message string
			status              int
		}{
			{"doc.read", `{"path":"/topic/nope"}`, "Target path is missing", 404},
			{"doc.list", `{"path":"/topic/nope"}`, "Target path is missing", 404},
			{"table.schema", `{"table":"/data/nope.data"}`, "Library target no longer exists", 404},
			{"doc.read", `{"path":"relative"}`, "Expected an absolute virtual path", 400},
			{"doc.write", fmt.Sprintf(`{"path":"/data/http.md","content":"changed","requestID":%q,"ifMatch":"old"}`, id), "Request ID already identifies different parameters", 409},
			{"table.batch", string(protectedPatch), "The Library itself cannot be changed", 403},
			{"table.batch", string(oversizedPatch), "Workspace limit exceeded: patch sections (101; limit 100)", 413},
		} {
			t.Run(tc.name, func(t *testing.T) {
				response := send("POST", "/api/v1/call", fmt.Sprintf(`{"name":%q,"args":%s}`, tc.name, tc.args), "application/json")
				var failure struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(response.Body.Bytes(), &failure) != nil || response.Code != tc.status || failure.Message != tc.message {
					t.Errorf("%s: HTTP %d %s", tc.name, response.Code, response.Body)
				}
			})
		}
		for _, p := range []string{"/api/v1/workspace/files?path=/data/http.md", "/api/v1/workspace/files/list?path=/data", "/api/v1/toolcatalog?q=workspace"} {
			call("GET", p, "", "", 200)
		}
		for _, p := range []string{"/api/v1/workspace/files?path=/system", "/api/v1/workspace/files/list?path=/system"} {
			body := call("GET", p, "", "", 404)
			var missing struct {
				Data    WorkspaceErrorResp `json:"data"`
				Message string             `json:"message"`
			}
			if err := json.Unmarshal(body, &missing); err != nil || missing.Data.Code != "not_found" {
				t.Fatalf("removed system path: %s %v", body, err)
			}
			if missing.Message != "Target path is missing" || missing.Data.Message != missing.Message {
				t.Fatalf("missing path must have a concept-neutral message: %s", body)
			}
		}
		call("POST", "/api/v1/call", `{"name":"doc.read","args":{"path":"/data/http.md"}}`, "application/json", 200)
		call("POST", "/api/v1/workspace/progress/read", `{"target":"/data","function":"demo","configDigest":"cfg","sources":["morning://channels/ch_demo/sessions/s_x"]}`, "application/json", 404)
		after := count()
		for i := range before {
			if before[i] != after[i] {
				t.Fatalf("read created storage: %v -> %v", before, after)
			}
		}
		server := httptest.NewServer(router)
		stale := fmt.Sprintf(`{"path":"/data/http.md","requestID":%q,"ifMatch":"stale","content":"changed"}`, uuid.NewV7().String())
		var directFailure struct {
			Data model.WorkspaceWriteResult `json:"data"`
		}
		body := call("PUT", "/api/v1/workspace/files", stale, "application/json", 200)
		if err := json.Unmarshal(body, &directFailure); err != nil || directFailure.Data.Status != "failed" || directFailure.Data.Error == nil || directFailure.Data.Error.Code != "etag_conflict" || directFailure.Data.Error.CurrentETag != result.Data.Items[0].ETag {
			t.Fatalf("stale guard receipt: %s %v", body, err)
		}
		body = call("POST", "/api/v1/call", `{"name":"doc.write","args":`+stale+`}`, "application/json", 200)
		if err := json.Unmarshal(body, &returned); err != nil || json.Unmarshal([]byte(returned.Data.Output), &replay) != nil || !reflect.DeepEqual(replay, directFailure.Data) {
			t.Fatalf("catalog stale guard receipt: %s %v", body, err)
		}
		t.Cleanup(server.Close)
		cli, err := platform.New(server.URL, "synthetic")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cli.Close)
		t.Run("cli_413", func(t *testing.T) {
			_, err := cli.CallFunction(t.Context(), "table.batch", oversizedPatch)
			status, _ := platform.StatusOf(err)
			diagnostic := errors.Describe(err)
			if status != 413 || diagnostic.Kind != errors.ContentTooLarge || !strings.Contains(diagnostic.Text(), "patch sections (101; limit 100)") {
				t.Fatalf("CLI status=%d diagnostic=%s", status, diagnostic.Text())
			}
		})
		cliOutput, err := cli.CallFunction(t.Context(), "system.audit", fmt.Appendf(nil, `{"kind":"receipt","id":%q}`, id))
		if err != nil {
			t.Fatal(err)
		}
		var cliReceipt model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(cliOutput), &cliReceipt); err != nil {
			t.Fatal(err)
		}
		if cliReceipt.Items[0].ETag != result.Data.Items[0].ETag || cliReceipt.Status != "committed" {
			t.Fatalf("CLI receipt diverged: %s", cliOutput)
		}
		largePatch := "*** Begin Patch\n*** Add File: /data/escaped.md\n" + strings.Repeat("+\"\"\"\"\n", 120000) + "*** End Patch\n"
		largeArgs := applyPatch(largePatch)
		if len(largePatch) >= 1<<20 || len(largeArgs) <= 1<<20 {
			t.Fatalf("bad escaped fixture: %d %d", len(largePatch), len(largeArgs))
		}
		largeOutput, err := cli.CallFunction(t.Context(), "table.batch", largeArgs)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(largeOutput), &cliReceipt); err != nil || cliReceipt.Status != "committed" {
			t.Fatalf("escaped CLI/catalog patch: %s %v", largeOutput, err)
		}
		call("POST", "/api/v1/call", `{"name":"doc.read","args":{"path":"`+strings.Repeat("x", 1<<20)+`"}}`, "application/json", 400)
		whole := strings.Repeat("\"", 4<<20)
		body, err = json.Marshal(map[string]any{"requestID": uuid.NewV7().String(), "path": "/data/full.md", "ifNoneMatch": "*", "content": whole})
		if err != nil {
			t.Fatal(err)
		}
		saved := call("PUT", "/api/v1/workspace/files", string(body), "application/json", 200)
		if err := json.Unmarshal(saved, &result); err != nil || result.Data.Status != "committed" {
			t.Fatalf("full document save: %s %v", saved, err)
		}
		full, err := domain.Read(auth.WithPrincipal(t.Context(), &auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true}), model.WorkspaceTarget{Path: "/data/full.md"})
		if err != nil || full.Node.Content != whole {
			t.Fatalf("full content truncated: %d %v", len(full.Node.Content), err)
		}

		searched := call("POST", "/api/v1/workspace/search", `{"query":"hello","kinds":["document"]}`, "application/json", 200)
		var searchResponse struct {
			Data WorkspaceSearchResp `json:"data"`
		}
		if err := json.Unmarshal(searched, &searchResponse); err != nil || len(searchResponse.Data.Items) != 1 || searchResponse.Data.Items[0].Path != "/data/http.md" {
			t.Fatalf("HTTP search: %s %v", searched, err)
		}
		discovered := call("POST", "/api/v1/workspace/search", `{"query":"content search","kinds":["catalog"]}`, "application/json", 200)
		if err := json.Unmarshal(discovered, &searchResponse); err != nil || len(searchResponse.Data.Items) == 0 {
			t.Fatalf("catalog projection: %s %v", discovered, err)
		}
		for _, item := range searchResponse.Data.Items {
			if item.Kind != "catalog" {
				t.Fatalf("category restriction: %+v", item)
			}
		}
		call("POST", "/api/v1/workspace/search", `{"query":"hello","unexpected":true}`, "application/json", 400)
		call("GET", "/api/v1/workspace/files?path=/data/missing.data", "", "", 404)

		rejected := call("POST", "/api/v1/workspace/tables", `{"path":"/data/rejected.data","fields":[{"name":"a","kind":"text"}],"fullText":["a/unsupported"]}`, "application/json", 200)
		if err := json.Unmarshal(rejected, &result); err != nil || result.Data.Status != "failed" || result.Data.Error == nil || result.Data.Error.Code != "unknown_field" {
			t.Fatalf("undeclared fullText accepted: %s %v", rejected, err)
		}
		call("GET", "/api/v1/workspace/files?path=/data/rejected.data", "", "", 404)
		defined := call("POST", "/api/v1/workspace/tables", `{"path":"/data/customers.data","name":"Customers","fields":[{"name":"customer","kind":"text"},{"name":"need","kind":"text"}],"fullText":["customer","need"],"indexes":[{"name":"customer","fields":["customer"]}],"initialView":{"name":"known","filter":{"op":"eq","field":"customer","value":"A"}}}`, "application/json", 200)
		if e := json.Unmarshal(defined, &result); e != nil || result.Data.Status != "committed" || len(result.Data.Items) != 1 {
			t.Fatalf("create: %s %v", defined, e)
		}
		tableID := result.Data.Items[0].NodeID
		tablePath := "/api/v1/workspace/tables/" + tableID
		var description struct {
			Data TableReadResp `json:"data"`
		}
		described := call("GET", tablePath, "", "", 200)
		if err := json.Unmarshal(described, &description); err != nil || len(description.Data.Fields) != 2 {
			t.Fatalf("definition: %s %v", described, err)
		}
		written := call("POST", tablePath+"/rows", `{"rows":[{"customer":"A","need":"retained"}]}`, "application/json", 200)
		if err := json.Unmarshal(written, &result); err != nil || result.Data.Status != "committed" {
			t.Fatalf("insert: %s %v", written, err)
		}
		params := fmt.Sprintf(`"view":%q,"fields":["customer"]`, description.Data.DefaultView.View.ID)
		queried := call("POST", tablePath+"/rows/query", "{"+params+"}", "application/json", 200)
		var query struct {
			Data model.RowsPage `json:"data"`
		}
		if err := json.Unmarshal(queried, &query); err != nil || len(query.Data.Items) != 1 || len(query.Data.Fields) != 1 || string(query.Data.Fields[0].ID) != description.Data.Fields[0].ID || len(query.Data.Items[0].Values) != 1 || string(query.Data.Items[0].Values[string(query.Data.Fields[0].ID)]) != `"A"` {
			t.Fatalf("view projection: %s %v", queried, err)
		}
		toolResult := call("POST", "/api/v1/call", fmt.Sprintf(`{"name":"table.query","args":{"table":%q,%s}}`, tableID, params), "application/json", 200)
		var via model.RowsPage
		if err := json.Unmarshal(toolResult, &returned); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(returned.Data.Output), &via); err != nil || len(via.Items) != 1 || len(via.Fields) != 1 || via.Fields[0] != query.Data.Fields[0] || string(via.Items[0].Values["customer"]) != `"A"` {
			t.Fatalf("tool projection: %s %v", toolResult, err)
		}
		var exact struct {
			Data model.ExactResult `json:"data"`
		}
		readExact := call("POST", tablePath+"/rows/query", fmt.Sprintf(`{"rows":[%q],"fields":["need"]}`, result.Data.Items[0].RowID), "application/json", 200)
		if err := json.Unmarshal(readExact, &exact); err != nil || len(exact.Data.Items) != 1 || exact.Data.Items[0].Row == nil || len(exact.Data.Fields) != 1 || string(exact.Data.Fields[0].ID) != description.Data.Fields[1].ID || len(exact.Data.Items[0].Row.Values) != 1 || string(exact.Data.Items[0].Row.Values[string(exact.Data.Fields[0].ID)]) != `"retained"` {
			t.Fatalf("exact projection: %s %v", readExact, err)
		}
		call("POST", "/api/v1/workspace/tables/"+string(base.NewWorkspaceNodeID())+"/rows/query", `{}`, "application/json", 404)

		preview := call("POST", "/api/v1/workspace/search", `{"query":"retained","table":{"path":"/data/customers.data"}}`, "application/json", 200)
		if err := json.Unmarshal(preview, &searchResponse); err != nil || len(searchResponse.Data.Items) != 1 || searchResponse.Data.Items[0].RowID != result.Data.Items[0].RowID {
			t.Fatalf("declared row search HTTP: %s %v", preview, err)
		}
		cliSearch, err := cli.CallFunction(t.Context(), "doc.search", jsontext.Value(`{"q":"retained","table":{"path":"/data/customers.data"}}`))
		if err != nil {
			t.Fatal(err)
		}
		var cliPreview WorkspaceSearchResp
		if err := json.Unmarshal([]byte(cliSearch), &cliPreview); err != nil || !reflect.DeepEqual(cliPreview, searchResponse.Data) {
			t.Fatalf("CLI search differs: %s %v", cliSearch, err)
		}
		if hits := cliPreview.Items[0].Hits; len(hits) != 1 || hits[0].Field != "need" || hits[0].FieldID != description.Data.Fields[1].ID || hits[0].Snippet != "retained" {
			t.Fatalf("search must return the current name and stable ID of the contributing column: %s", cliSearch)
		}
		source, err := store.EnsureChannel(t.Context(), "fixture", "offline-source")
		if err != nil {
			t.Fatal(err)
		}
		reportBody := fmt.Sprintf("Stored report survives source unavailability. [Evidence](morning://channels/%s/sessions/session/messages/message)", source.ID)
		reportReq, err := json.Marshal(map[string]any{"requestID": uuid.NewV7().String(), "path": "/data/report.md", "ifNoneMatch": "*", "content": reportBody})
		if err != nil {
			t.Fatal(err)
		}
		call("PUT", "/api/v1/workspace/files", string(reportReq), "application/json", 200)
		if _, err := channels.GetMessage(t.Context(), source.ID, "session", "message"); err == nil {
			t.Fatal("offline source without backup pretended readable")
		}
		reportRead := call("GET", "/api/v1/workspace/files?path=/data/report.md", "", "", 200)
		if !strings.Contains(string(reportRead), "Stored report survives source unavailability") {
			t.Fatal("source availability hid stored content")
		}
		sourcePreview := call("POST", "/api/v1/workspace/search", `{"query":"unavailability","kinds":["document"]}`, "application/json", 200)
		if err := json.Unmarshal(sourcePreview, &searchResponse); err != nil || len(searchResponse.Data.Items) != 1 || searchResponse.Data.Items[0].Path != "/data/report.md" {
			t.Fatalf("source availability hid search: %s %v", sourcePreview, err)
		}
		accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", AllChannels: true, MorningAccess: true})
		call("GET", "/api/v1/workspace/files?path=/data/http.md", "", "", 403)
		searchDenied := call("POST", "/api/v1/workspace/search", `{"query":"retained"}`, "application/json", 403)
		if strings.Contains(string(searchDenied), "customers.data") || strings.Contains(string(searchDenied), "retained") {
			t.Fatalf("search denial leaked content: %s", searchDenied)
		}
		denied := call("POST", "/api/v1/call", `{"name":"doc.read","args":{"path":"/data/http.md"}}`, "application/json", 403)
		if !jsontext.Value(denied).IsValid() {
			t.Fatal("invalid denial JSON")
		}
	})
}
