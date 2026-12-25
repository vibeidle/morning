package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"uuid"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWorkspaceConfirmedLocation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		library := workspace.New(store, nil)
		router := gin.New()
		(&Service{workspace: library}).initWorkspaceRouter(router.Group("/api/v1"))
		patch := func(section string) model.WorkspaceWriteResult {
			t.Helper()
			result, err := library.ApplyPatch(ctx, fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n%s\n*** End Patch\n", uuid.NewV7(), section))
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		mkdir := func(path string) {
			t.Helper()
			if result := patch("*** Add Directory: " + path); result.Status != "committed" {
				t.Fatal(result)
			}
		}
		read := func(target model.WorkspaceTarget) model.WorkspaceNodeView {
			t.Helper()
			view, err := library.Read(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			return view
		}
		at := func(path string) model.WorkspaceNodeView { t.Helper(); return read(model.WorkspaceTarget{Path: path}) }
		bind := func(view model.WorkspaceNodeView) *model.WorkspaceBinding {
			return &model.WorkspaceBinding{NodeID: view.Node.ID, AdmissionPath: view.Path}
		}
		rename := func(view model.WorkspaceNodeView, path string) {
			t.Helper()
			result, err := library.Move(ctx, model.WorkspaceMove{RequestID: uuid.NewV7().String(), Ref: bind(view), IfMatch: view.ETag, Destination: path})
			if err != nil || result.Status != "committed" {
				t.Fatalf("second actor move: %+v %v", result, err)
			}
		}
		mkdir("/data/a")
		mkdir("/topic/Q")
		result, err := library.CreateTable(ctx, jsontext.Value(`{"path":"/data/a/x.data","fields":[{"name":"Name","kind":"text"}]}`), uuid.NewV7().String())
		if err != nil || result.Status != "committed" {
			t.Fatalf("fixture table: %+v %v", result, err)
		}
		source, parent := at("/data/a/x.data"), at("/topic/Q")
		request := func() map[string]any {
			return map[string]any{"requestID": uuid.NewV7().String(), "ref": bind(source), "ifMatch": source.ETag, "expectedPath": source.Path, "destinationParentID": parent.Node.ID, "destination": "/topic/Q/x.data"}
		}
		send := func(body map[string]any, want string) {
			t.Helper()
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/workspace/files/move", strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			var response struct {
				Data struct {
					Code   string              `json:"code"`
					Status string              `json:"status"`
					Error  *WorkspaceErrorResp `json:"error"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			code := response.Data.Code
			if response.Data.Error != nil {
				code = response.Data.Error.Code
			}
			if code == "" {
				code = response.Data.Status
			}
			if code != want {
				actual := read(model.WorkspaceTarget{Ref: bind(source)})
				t.Fatalf("request %s: expected %s; HTTP %d %s; independent read: %s is at %s, parent %s", raw, want, rec.Code, rec.Body.String(), actual.Node.ID, actual.Path, actual.Node.ParentID)
			}
		}
		held := request()
		rename(parent, "/topic/old-Q")
		mkdir("/topic/Q")
		replacement := at("/topic/Q")
		send(held, "path_conflict")
		for _, selected := range []model.WorkspaceNodeView{parent, replacement} {
			children, err := library.List(ctx, model.WorkspaceTarget{Ref: bind(selected)}, "", 100)
			if err != nil || len(children) != 0 {
				t.Fatalf("directory %s received the table: %+v %v", selected.Node.ID, children, err)
			}
		}
		held["destinationParentID"] = replacement.Node.ID
		send(held, "idempotency_conflict")
		parent = replacement
		held = request()
		if result := patch("*** Add File: /data/a/x.md\n+Unchanged"); result.Status != "committed" {
			t.Fatal(result)
		}
		document := at("/data/a/x.md")
		documentMove := request()
		documentMove["ref"], documentMove["ifMatch"], documentMove["expectedPath"], documentMove["destination"] = bind(document), document.ETag, document.Path, "/topic/Q/x.md"
		rename(at("/data/a"), "/data/moved")
		send(held, "path_conflict")
		send(documentMove, "path_conflict")
		if follow := read(model.WorkspaceTarget{Ref: bind(document)}); follow.Node.ID != document.Node.ID || follow.Path != "/data/moved/x.md" || follow.ETag != document.ETag {
			t.Fatalf("an ancestor move must change only the document's location: %+v", follow)
		}
		current := read(model.WorkspaceTarget{Ref: bind(source)})
		if current.Path != "/data/moved/x.data" || current.Node.ID != source.Node.ID || current.ETag == source.ETag {
			t.Fatalf("ordinary binding: %+v", current)
		}
		source = current
		stale := request()
		stale["ifMatch"] = "not-the-displayed-etag"
		send(stale, "etag_conflict")
		missing := request()
		missing["ref"] = &model.WorkspaceBinding{NodeID: base.NewWorkspaceNodeID(), AdmissionPath: source.Path}
		send(missing, "not_found")
		mkdir("/topic/Q/occupied.data")
		occupied := request()
		occupied["destination"] = "/topic/Q/occupied.data"
		send(occupied, "key_conflict")
		for _, missing := range []string{"expectedPath", "destinationParentID", "ref"} {
			body := request()
			delete(body, missing)
			send(body, "invalid_field")
		}
		bad := request()
		bad["expectedPath"] = "/data/../moved/x.data"
		send(bad, "invalid_field")
		bad = request()
		bad["expectedPath"], bad["destinationParentID"] = nil, nil
		send(bad, "invalid_field")
		mkdir("/topic/Q/unrelated")
		valid := request()
		send(valid, "committed")
		send(valid, "committed")
		valid["expectedPath"] = "/data/elsewhere.data"
		send(valid, "idempotency_conflict")
		if got := read(model.WorkspaceTarget{Ref: bind(source)}); got.Path != "/topic/Q/x.data" || got.Node.ParentID != replacement.Node.ID {
			t.Fatalf("guarded move: %+v", got)
		}
		mkdir("/data/moved/nested")
		source, parent = at("/data/moved"), at("/data/moved/nested")
		cycle := request()
		cycle["destination"] = parent.Path + "/moved"
		send(cycle, "invalid_field")
		for _, kind := range []string{"Directory", "File"} {
			path := "/data/empty"
			if kind == "File" {
				path += ".md"
			}
			create := "*** Add " + kind + ": " + path
			if patch(create).Status != "committed" {
				t.Fatal(create)
			}
			selected := at(path)
			rename(selected, "/topic/"+selected.Node.Name)
			if patch(create).Status != "committed" {
				t.Fatal(create)
			}
			other := at(path)
			deleted := patch("*** Delete " + kind + ": " + path + "\n*** If Match: " + selected.ETag)
			if deleted.Error == nil || deleted.Error.Code != "etag_conflict" || at(path).Node.ID != other.Node.ID || read(model.WorkspaceTarget{Ref: bind(selected)}).Path != "/topic/"+selected.Node.Name {
				t.Fatalf("%s replacement delete: %+v", kind, deleted)
			}
		}
	})
}

func TestLibraryTableActionResources(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		const path = "/data/Leads.data"
		target, created := fixture.create(t, tableWire{"path": path, "fields": []tableWire{{"name": "名称", "kind": "text", "primary": true}}})
		read := func(endpoint string) TableReadResp {
			t.Helper()
			return portDecode[TableReadResp](t, fixture.resource(t, "GET", endpoint, nil))
		}
		table := read(target)
		view := portDecode[ViewReadResp](t, fixture.resource(t, "GET", target+"/views/"+string(created.DefaultViewID), nil))
		page := portDecode[RowsPageResp](t, fixture.resource(t, "POST", target+"/rows/query", tableWire{"view": created.DefaultViewID}))
		if len(table.Fields) != 1 || table.Primary == nil || *table.Primary != table.Fields[0].ID || len(table.Views) != 1 {
			t.Fatalf("unexpected new table: %+v", table)
		}
		if field := table.Fields[0]; field.Name != "名称" || field.Kind != "text" {
			t.Fatalf("expected an optional localized text primary: %+v", field)
		}
		if !view.IsDefault || view.View.ID != string(created.DefaultViewID) || view.ViewETag != created.DefaultViewETag {
			t.Fatalf("did not get the receipt's default view: %+v", view)
		}
		if page.Kind != "rows" || page.TableID != string(created.NodeID) || page.ViewID != view.View.ID || page.ViewETag != view.ViewETag || len(page.Items) != 0 {
			t.Fatalf("expected zero rows in the committed view: %+v", page)
		}
		row := committed(t, fixture.resource(t, "POST", target+"/rows", tableWire{"rows": []tableWire{{}}})).Items[0]
		doc := committed(t, fixture.resource(t, "PUT", "/files", tableWire{"path": "/data/readme.md", "content": "[Leads](/data/Leads.data)", "ifNoneMatch": "*", "requestID": uuid.NewV7().String()})).Items[0]
		source, _ := fixture.create(t, tableWire{"path": "/data/source.data", "fields": []tableWire{{"name": "Link", "kind": "file"}, {"name": "Related", "kind": "relation", "config": tableWire{"table": created.NodeID}}, {"name": "Evidence", "kind": "text", "description": "FieldNeedle"}}, "fullText": []string{"Evidence"}})
		preview := func(endpoint string) (url.Values, TableImpactResp) {
			t.Helper()
			definition := read(endpoint)
			guards := url.Values{"expectedPath": {definition.Path}, "ifDefinitionETag": {definition.DefinitionETag}, "ifTableMatch": {definition.TableETag}}
			impact := portDecode[TableImpactResp](t, fixture.resource(t, "DELETE", endpoint+"?preview=true&"+guards.Encode(), nil))
			if impact.Kind != "preview" || impact.Action != "dropTable" ||
				impact.TableID != definition.ID || impact.Path != definition.Path ||
				impact.DefinitionETag != definition.DefinitionETag || impact.TableETag != definition.TableETag {
				t.Fatalf("preview does not bind displayed facts: %+v", impact)
			}
			return guards, impact
		}
		confirm := func(endpoint string, guards url.Values, key string) model.WorkspaceWriteResult {
			t.Helper()
			return portDecode[model.WorkspaceWriteResult](t, fixture.http(t, "DELETE", "/workspace"+endpoint+"?"+guards.Encode(), nil, key, "synthetic", 200))
		}
		_, empty := preview(target)
		if len(empty.Dependents) != 1 || empty.Dependents[0].Reason != "relation_declaration" || empty.Counts.Rows != 1 || len(empty.Blockers) != 1 {
			t.Fatalf("unfilled relation must block drop: %+v", empty)
		}
		sourceRow := committed(t, fixture.resource(t, "POST", source+"/rows", tableWire{"rows": []tableWire{{"Link": created.NodeID, "Related": row.RowID, "Evidence": "RowNeedle"}}})).Items[0]
		fields := read(source).Fields
		for _, search := range []struct{ query, kind string }{{"FieldNeedle", "table"}, {"RowNeedle", "row"}} {
			hits := portDecode[WorkspaceSearchResp](t, fixture.resource(t, "POST", "/search", tableWire{"query": search.query, "path": "/data/source.data"}))
			if len(hits.Items) != 1 || hits.Items[0].Kind != search.kind || len(hits.Items[0].Hits) != 1 || hits.Items[0].Hits[0].FieldID != fields[2].ID || hits.Items[0].Hits[0].Field != fields[2].Name || search.kind == "row" && hits.Items[0].RowID != string(sourceRow.RowID) {
				t.Fatalf("search lost the field/row identity: %+v", hits)
			}
		}
		guards, impact := preview(target)
		reasons := []string{}
		for _, dependency := range impact.Dependents {
			reasons = append(reasons, dependency.Reason)
		}
		slices.Sort(reasons)
		if !slices.Equal(reasons, []string{"file_reference", "relation_declaration", "row_reference"}) {
			t.Fatalf("incomplete incoming references: %+v", impact.Dependents)
		}
		key := uuid.NewV7().String()
		blocked := confirm(target, guards, key)
		if blocked.Status != "failed" || blocked.RequestID != key || blocked.Error == nil || blocked.Error.Code != "reference_in_use" || read(target).ID != string(created.NodeID) {
			t.Fatalf("referenced table was not protected: %+v", blocked)
		}
		for _, endpoint := range []string{source, target} {
			guards, impact := preview(endpoint)
			key := uuid.NewV7().String()
			if dropped := confirm(endpoint, guards, key); dropped.Status != "committed" || dropped.RequestID != key || len(impact.Blockers) != 0 {
				t.Fatalf("drop: %+v", dropped)
			}
			if replay := confirm(endpoint, guards, key); replay.Status != "committed" || replay.RequestID != key || string(replay.Items[0].NodeID) != impact.TableID {
				t.Fatalf("drop replay: %+v", replay)
			}
		}
		preserved := portDecode[WorkspaceNodeResp](t, fixture.resource(t, "GET", "/files?nodeID="+string(doc.NodeID), nil))
		if preserved.ID != string(doc.NodeID) || len(preserved.Links) != 1 || preserved.Links[0].State != "broken" {
			t.Fatalf("Markdown link cascaded: %+v", preserved)
		}
	})
}
