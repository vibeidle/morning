package http

import (
	"bytes"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave4DashboardHTTPContractAndPK1(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)

		doJSON := func(method, target string, payload any) *httptest.ResponseRecorder {
			var body []byte
			if payload != nil {
				var err error
				body, err = json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(method, target, bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer synthetic")
			if payload != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			f.router.ServeHTTP(rec, req)
			return rec
		}

		spec := `{"version":1,"description":"HTTP pulse","widgets":[{"id":"w1","type":"kpi","title":"Active Leads","span":6,"op":"count"}]}`
		putRec := doJSON("PUT", "/api/v1/workspace/files", WorkspaceFileWriteReq{
			RequestID:   uuid.NewV7().String(),
			Path:        "/reports/Q4Pulse",
			Kind:        "dashboard",
			Content:     spec,
			IfNoneMatch: "*",
		})
		if putRec.Code != 200 {
			t.Fatalf("PUT dashboard status=%d body=%s", putRec.Code, putRec.Body.String())
		}
		var writeResp SuccessResp[WorkspaceWriteResp]
		if err := json.Unmarshal(putRec.Body.Bytes(), &writeResp); err != nil {
			t.Fatal(err)
		}
		if writeResp.Data.Status != "committed" || len(writeResp.Data.Items) != 1 {
			t.Fatalf("unexpected write response: %+v", writeResp.Data)
		}
		dashETag := writeResp.Data.Items[0].ETag
		dashID := writeResp.Data.Items[0].NodeID

		getRec := doJSON("GET", "/api/v1/workspace/files?path=/reports/Q4Pulse", nil)
		if getRec.Code != 200 {
			t.Fatalf("GET dashboard status=%d body=%s", getRec.Code, getRec.Body.String())
		}
		var nodeResp SuccessResp[WorkspaceNodeResp]
		if err := json.Unmarshal(getRec.Body.Bytes(), &nodeResp); err != nil {
			t.Fatal(err)
		}
		if nodeResp.Data.Kind != "dashboard" || nodeResp.Data.ID != dashID || nodeResp.Data.Content == nil || !strings.Contains(*nodeResp.Data.Content, "Active Leads") {
			t.Fatalf("unexpected GET dashboard response: %+v", nodeResp.Data)
		}

		listRec := doJSON("GET", "/api/v1/workspace/files/list?path=/reports", nil)
		if listRec.Code != 200 {
			t.Fatalf("GET list status=%d body=%s", listRec.Code, listRec.Body.String())
		}
		var listResp SuccessResp[[]WorkspaceNodeResp]
		if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
			t.Fatal(err)
		}
		if len(listResp.Data) != 1 || listResp.Data[0].Kind != "dashboard" || listResp.Data[0].Content != nil {
			t.Fatalf("list must omit dashboard content: %+v", listResp.Data)
		}

		nodesRec := doJSON("GET", "/api/v1/workspace/nodes?kind=dashboard&limit=100", nil)
		if nodesRec.Code != 200 {
			t.Fatalf("GET /nodes?kind=dashboard status=%d body=%s", nodesRec.Code, nodesRec.Body.String())
		}
		var nodesResp SuccessResp[[]WorkspaceNodeMatchResp]
		if err := json.Unmarshal(nodesRec.Body.Bytes(), &nodesResp); err != nil {
			t.Fatal(err)
		}
		if len(nodesResp.Data) != 1 || nodesResp.Data[0].Kind != "dashboard" || nodesResp.Data[0].NodeID != dashID {
			t.Fatalf("unexpected /nodes?kind=dashboard response: %+v", nodesResp.Data)
		}

		searchRec := doJSON("POST", "/api/v1/workspace/search", WorkspaceSearchReq{
			Query: "Active Leads",
			Kinds: []string{"dashboard"},
		})
		if searchRec.Code != 200 {
			t.Fatalf("POST search status=%d body=%s", searchRec.Code, searchRec.Body.String())
		}
		var searchResp SuccessResp[WorkspaceSearchResp]
		if err := json.Unmarshal(searchRec.Body.Bytes(), &searchResp); err != nil {
			t.Fatal(err)
		}
		if len(searchResp.Data.Items) != 1 || searchResp.Data.Items[0].Kind != "dashboard" {
			t.Fatalf("expected dashboard search hit, got: %+v", searchResp.Data)
		}

		patchReq := httptest.NewRequest("POST", "/api/v1/workspace/files/apply-patch", strings.NewReader(
			"*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Update File: /reports/Q4Pulse\n*** If Match: "+dashETag+"\n@@\n-Active\n+Broken\n*** End Patch\n",
		))
		patchReq.Header.Set("Authorization", "Bearer synthetic")
		patchReq.Header.Set("Content-Type", "text/plain")
		patchRec := httptest.NewRecorder()
		f.router.ServeHTTP(patchRec, patchReq)
		var patchUpdResp SuccessResp[WorkspaceWriteResp]
		_ = json.Unmarshal(patchRec.Body.Bytes(), &patchUpdResp)
		if patchRec.Code == 200 && patchUpdResp.Data.Status == "committed" {
			t.Fatalf("expected patch update on dashboard to fail, got committed: %s", patchRec.Body.String())
		}

		delReq := httptest.NewRequest("POST", "/api/v1/workspace/files/apply-patch", strings.NewReader(
			"*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Delete File: /reports/Q4Pulse\n*** If Match: "+dashETag+"\n*** End Patch\n",
		))
		delReq.Header.Set("Authorization", "Bearer synthetic")
		delReq.Header.Set("Content-Type", "text/plain")
		delRec := httptest.NewRecorder()
		f.router.ServeHTTP(delRec, delReq)
		if delRec.Code != 200 {
			t.Fatalf("patch delete dashboard status=%d body=%s", delRec.Code, delRec.Body.String())
		}
		var delResp SuccessResp[WorkspaceWriteResp]
		if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil {
			t.Fatal(err)
		}
		if delResp.Data.Status != "committed" {
			t.Fatalf("expected patch delete dashboard committed, got %+v", delResp.Data)
		}

		badFilterRec := doJSON("PUT", "/api/v1/workspace/files", WorkspaceFileWriteReq{
			RequestID:   uuid.NewV7().String(),
			Path:        "/reports/BadFilter",
			Kind:        "dashboard",
			Content:     `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"Bad","filter":{}}]}`,
			IfNoneMatch: "*",
		})
		var badFilterResp SuccessResp[WorkspaceWriteResp]
		_ = json.Unmarshal(badFilterRec.Body.Bytes(), &badFilterResp)
		if badFilterResp.Data.Status == "committed" || badFilterResp.Data.Error == nil || badFilterResp.Data.Error.Code != "invalid_field" {
			t.Fatalf("expected failed invalid_field receipt for malformed widget filter, got status=%d body=%s", badFilterRec.Code, badFilterRec.Body.String())
		}
	})
}
