package http

import (
	"encoding/json/jsontext"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"uuid"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

type subtreeWirePreview struct {
	ETag    string `json:"etag"`
	Count   int    `json:"count"`
	Samples []struct {
		Name string `json:"name"`
	} `json:"samples"`
	Blocker *struct {
		TargetName string `json:"targetName"`
		SourcePath string `json:"sourcePath"`
		FieldName  string `json:"fieldName"`
	} `json:"blocker"`
}

func subtreePatch(t *testing.T, fixture tablePortFixture, sections string) {
	t.Helper()
	patch := "*** Begin Patch\n*** Request ID: " + uuid.NewV7().String() + "\n*** Atomic: patch\n" + sections + "\n*** End Patch\n"
	request := httptest.NewRequestWithContext(t.Context(), "POST", "/api/v1/workspace/files/apply-patch", strings.NewReader(patch))
	request.Header.Set("Content-Type", "text/plain")
	request.Header.Set("Authorization", "Bearer synthetic")
	recorder := httptest.NewRecorder()
	fixture.router.ServeHTTP(recorder, request)
	if recorder.Code != 200 {
		t.Fatalf("seed failed: %d %s", recorder.Code, recorder.Body)
	}
	committed(t, portDecode[struct {
		Data jsontext.Value `json:"data"`
	}](t, recorder.Body.Bytes()).Data)
}

func subtreePath(t *testing.T, fixture tablePortFixture, path string) string {
	t.Helper()
	node := portDecode[WorkspaceNodeResp](t, fixture.resource(t, "GET", "/files?"+url.Values{"path": {path}}.Encode(), nil))
	return "/workspace/files/subtree?" + url.Values{"nodeID": {node.ID}, "expectedPath": {path}}.Encode()
}

func readSubtreePreview(t *testing.T, fixture tablePortFixture, endpoint string) subtreeWirePreview {
	t.Helper()
	return portDecode[subtreeWirePreview](t, fixture.http(t, "DELETE", endpoint+"&preview=true", nil, "", "Bearer synthetic", 200))
}

func requireLibraryPaths(t *testing.T, fixture tablePortFixture, status int, paths ...string) {
	t.Helper()
	for _, path := range paths {
		fixture.http(t, "GET", "/workspace/files?"+url.Values{"path": {path}}.Encode(), nil, "", "Bearer synthetic", status)
	}
}

func TestWorkspaceSubtreeDeletesExactlyThePreview(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		subtreePatch(t, fixture, "*** Add Directory: /Archive\n*** Add Directory: /Archive/Notes\n*** Add File: /Archive/Notes/Design handbook.md\n+Compass\n*** Add File: /Outside.md\n+Outside")
		customers, customer := fixture.create(t, tableWire{"path": "/Archive/Customers.data", "fields": []tableWire{{"name": "Name", "kind": "text"}, {"name": "Page", "kind": "file"}}})
		committed(t, fixture.resource(t, "POST", customers+"/rows", tableWire{"rows": []tableWire{{"Name": "Beacon", "Page": "/Archive/Notes/Design handbook.md"}}}))
		endpoint := subtreePath(t, fixture, "/Archive")
		fixture.http(t, "DELETE", endpoint, nil, "", "Bearer synthetic", 400)
		fixture.http(t, "DELETE", endpoint+"&preview=true", nil, "", "", 401)
		preview := readSubtreePreview(t, fixture, endpoint)
		var names []string
		for _, sample := range preview.Samples {
			names = append(names, sample.Name)
		}
		slices.Sort(names)
		if preview.ETag == "" || preview.Count != 4 || preview.Blocker != nil || !slices.Equal(names, []string{"Customers.data", "Design handbook.md", "Notes"}) {
			t.Fatalf("expected root and three descendants (internal page link is not a blocker): %+v", preview)
		}
		paths := []string{"/Archive", "/Archive/Notes", "/Archive/Notes/Design handbook.md", "/Archive/Customers.data"}
		requireLibraryPaths(t, fixture, 200, paths...)
		requestID := uuid.NewV7().String()
		endpoint += "&" + url.Values{"ifMatch": {preview.ETag}}.Encode()
		for range 2 {
			raw := fixture.http(t, "DELETE", endpoint, nil, requestID, "Bearer synthetic", 200)
			receipt := committed(t, raw)
			if receipt.Items[0].Count == nil || *receipt.Items[0].Count != 4 || receipt.CurrentResourceMissing {
				t.Fatalf("expected original count 4 in deletion receipt: %s", raw)
			}
			requireLibraryPaths(t, fixture, 404, paths...)
		}
		requireLibraryPaths(t, fixture, 200, "/Outside.md")
		fixture.http(t, "GET", "/workspace/tables/"+string(customer.NodeID), nil, "", "Bearer synthetic", 404)
		for _, term := range []string{"Compass", "Beacon"} {
			if hits := portDecode[WorkspaceSearchResp](t, fixture.resource(t, "POST", "/search", tableWire{"query": term})).Items; len(hits) != 0 {
				t.Errorf("deleted subtree still matches %q: %+v", term, hits)
			}
		}
	})
}

func TestWorkspaceSubtreeRefusesReferencedLaterChild(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		paths := []string{"/Projects", "/Projects/A.md", "/Projects/B.md", "/Projects/C.md", "/Projects/D.md", "/Projects/People.data"}
		sections := "*** Add Directory: /Projects\n*** Add Directory: /Archive"
		for _, path := range paths[1:5] {
			sections += "\n*** Add File: " + path + "\n+Early child"
		}
		subtreePatch(t, fixture, sections)
		_, people := fixture.create(t, tableWire{"path": paths[5], "fields": []tableWire{{"name": "Name", "kind": "text"}}})
		endpoint := subtreePath(t, fixture, "/Projects")
		before := readSubtreePreview(t, fixture, endpoint)
		if before.Blocker != nil || before.Count != 6 || len(before.Samples) != 5 {
			t.Fatalf("expected five confirmable descendants: %+v", before)
		}
		fixture.create(t, tableWire{"path": "/Archive/Tasks.data", "fields": []tableWire{{"name": "Name", "kind": "text"}, {"name": "Assignee", "kind": "relation", "config": tableWire{"table": people.NodeID}}}})
		after := readSubtreePreview(t, fixture, endpoint)
		if after.Blocker == nil || after.Blocker.TargetName != "People.data" || after.Blocker.SourcePath != "/Archive/Tasks.data" || after.Blocker.FieldName != "Assignee" {
			t.Errorf("expected People blocked by Tasks › Assignee: %+v", after.Blocker)
		}
		for _, preview := range []subtreeWirePreview{before, after} {
			raw := fixture.http(t, "DELETE", endpoint+"&"+url.Values{"ifMatch": {preview.ETag}}.Encode(), nil, uuid.NewV7().String(), "Bearer synthetic", 200)
			receipt := portDecode[WorkspaceWriteResp](t, raw)
			if receipt.Status != "failed" || receipt.Committed == nil || *receipt.Committed || receipt.Error == nil || receipt.Error.Code != "reference_in_use" || !strings.Contains(receipt.Error.Message, "Tasks › Assignee") {
				t.Errorf("expected atomic refusal naming the referrer: %s", raw)
			}
			children := portDecode[[]WorkspaceNodeResp](t, fixture.resource(t, "GET", "/files/list?path=%2FProjects", nil))
			var actual []string
			for _, child := range children {
				actual = append(actual, child.Path)
			}
			if !slices.Equal(actual, paths[1:]) {
				t.Errorf("refusal must preserve all five children: got %v", actual)
			}
			requireLibraryPaths(t, fixture, 200, paths...)
		}
	})
}

func TestWorkspaceSubtreeRequiresFreshConfirmation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		subtreePatch(t, fixture, "*** Add Directory: /Archive\n*** Add Directory: /Archive/Notes\n*** Add File: /Archive/Notes/Design handbook.md\n+Draft\n*** Add File: /Archive/Old.md\n+Draft")
		endpoint := subtreePath(t, fixture, "/Archive")
		preview := readSubtreePreview(t, fixture, endpoint)
		for _, addition := range []string{"/Archive/New.md", "/Archive/Notes/Nested.md"} {
			subtreePatch(t, fixture, "*** Add File: "+addition+"\n+Second client")
			raw := fixture.http(t, "DELETE", endpoint+"&"+url.Values{"ifMatch": {preview.ETag}}.Encode(), nil, uuid.NewV7().String(), "Bearer synthetic", 200)
			receipt := portDecode[WorkspaceWriteResp](t, raw)
			if receipt.Status != "failed" || receipt.Committed == nil || *receipt.Committed || receipt.Error == nil || receipt.Error.Code != "etag_conflict" {
				t.Errorf("expected stale guard to refuse removal of %s: %s", addition, raw)
			}
			requireLibraryPaths(t, fixture, 200, addition, "/Archive", "/Archive/Notes/Design handbook.md", "/Archive/Old.md")
			current := readSubtreePreview(t, fixture, endpoint)
			if current.Count != preview.Count+1 || current.ETag == preview.ETag {
				t.Errorf("expected a new ETag and %d visible items: %+v", preview.Count+1, current)
			}
			preview = current
		}
		receipt := committed(t, fixture.http(t, "DELETE", endpoint+"&"+url.Values{"ifMatch": {preview.ETag}}.Encode(), nil, uuid.NewV7().String(), "Bearer synthetic", 200))
		if receipt.Items[0].Count == nil || *receipt.Items[0].Count != 6 {
			t.Fatalf("expected all six freshly confirmed nodes: %+v", receipt.Items)
		}
	})
}

func TestWorkspaceSubtreeExternalPageLink(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		subtreePatch(t, fixture, "*** Add Directory: /Projects\n*** Add File: /Projects/Design handbook.md\n+Synthetic guidelines")
		fixture.http(t, "DELETE", subtreePath(t, fixture, "/")+"&preview=true", nil, "", "Bearer synthetic", 403)
		fixture.http(t, "DELETE", subtreePath(t, fixture, "/Projects/Design handbook.md")+"&preview=true", nil, "", "Bearer synthetic", 400)
		tasks, _ := fixture.create(t, tableWire{"path": "/Tasks.data", "fields": []tableWire{{"name": "Page", "kind": "file"}}})
		committed(t, fixture.resource(t, "POST", tasks+"/rows", tableWire{"rows": []tableWire{{"Page": "/Projects/Design handbook.md"}}}))
		endpoint := subtreePath(t, fixture, "/Projects")
		preview := readSubtreePreview(t, fixture, endpoint)
		if preview.Blocker == nil || preview.Blocker.TargetName != "Design handbook.md" || preview.Blocker.FieldName != "Page" || preview.Blocker.SourcePath != "/Tasks.data" {
			t.Fatalf("expected outside page link to block deletion: %+v", preview.Blocker)
		}
		raw := fixture.http(t, "DELETE", endpoint+"&"+url.Values{"ifMatch": {preview.ETag}}.Encode(), nil, uuid.NewV7().String(), "Bearer synthetic", 200)
		receipt := portDecode[WorkspaceWriteResp](t, raw)
		if receipt.Error == nil || receipt.Error.Code != "reference_in_use" || receipt.Error.SubtreeReference == nil || receipt.Error.SubtreeReference.TargetKind != "document" {
			t.Fatalf("expected structured refusal for the page target: %s", raw)
		}
		requireLibraryPaths(t, fixture, 200, "/Projects", "/Projects/Design handbook.md", "/Tasks.data")
	})
}

func TestWorkspaceSubtreeRollsBackAfterDelete(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		subtreePatch(t, fixture, "*** Add Directory: /Projects\n*** Add File: /Projects/Design handbook.md\n+Rollback needle")
		endpoint := subtreePath(t, fixture, "/Projects")
		preview := readSubtreePreview(t, fixture, endpoint)
		callback := handle.Write().Callback().Delete()
		const fail = "test:subtree-after-delete"
		if err := callback.After("gorm:delete").Register(fail, func(tx *gorm.DB) {
			if tx.Statement.Table == "workspace_nodes" && tx.RowsAffected == 2 {
				tx.AddError(model.WorkspaceFailure("invalid_field", "Injected failure after subtree rows were deleted"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		query := endpoint + "&" + url.Values{"ifMatch": {preview.ETag}}.Encode()
		raw := fixture.http(t, "DELETE", query, nil, uuid.NewV7().String(), "Bearer synthetic", 200)
		if err := callback.Remove(fail); err != nil {
			t.Fatal(err)
		}
		receipt := portDecode[WorkspaceWriteResp](t, raw)
		if receipt.Status != "failed" || receipt.Error == nil || receipt.Error.Message != "Injected failure after subtree rows were deleted" {
			t.Fatalf("write did not observe the injected failure: %s", raw)
		}
		requireLibraryPaths(t, fixture, 200, "/Projects", "/Projects/Design handbook.md")
		if hits := portDecode[WorkspaceSearchResp](t, fixture.resource(t, "POST", "/search", tableWire{"query": "Rollback needle"})).Items; len(hits) != 1 {
			t.Fatalf("rolled-back subtree no longer searchable: %+v", hits)
		}
		committed(t, fixture.http(t, "DELETE", query, nil, uuid.NewV7().String(), "Bearer synthetic", 200))
		requireLibraryPaths(t, fixture, 404, "/Projects", "/Projects/Design handbook.md")
	})
}
