package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave3BacklinksHTTPAndAgentToolParity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true, ExecutionID: "wave3-test"})

		targetRaw, err := f.catalog.Call(ctx, "doc.write", "", jsontext.Value(`{"path":"/Wiki/Hub","content":"# Knowledge Hub\n"}`))
		if err != nil {
			t.Fatalf("doc.write Hub: %v", err)
		}
		var targetWrite struct {
			Items []struct {
				NodeID string `json:"nodeID"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(targetRaw), &targetWrite); err != nil || len(targetWrite.Items) == 0 {
			t.Fatalf("parse target write: %s, %v", targetRaw, err)
		}
		hubID := targetWrite.Items[0].NodeID

		emptyReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/backlinks?targetKind=node&targetID="+hubID, nil)
		emptyReq.Header.Set("Authorization", "Bearer synthetic")
		emptyRec := httptest.NewRecorder()
		f.router.ServeHTTP(emptyRec, emptyReq)
		if emptyRec.Code != http.StatusOK {
			t.Fatalf("GET /backlinks empty status=%d body=%s", emptyRec.Code, emptyRec.Body.String())
		}
		if !strings.Contains(emptyRec.Body.String(), `"items":[]`) {
			t.Fatalf("empty backlinks must return items:[], got %s", emptyRec.Body.String())
		}

		for _, badQS := range []string{
			"",
			"?targetKind=invalid&targetID=" + hubID,
			"?targetKind=row&targetID=" + hubID,
			"?targetKind=node&targetID=" + hubID + "&targetRowID=row_01950000000070008000000000000001",
			"?targetKind=node&targetID=" + hubID + "&limit=500",
		} {
			badReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/backlinks"+badQS, nil)
			badReq.Header.Set("Authorization", "Bearer synthetic")
			badRec := httptest.NewRecorder()
			f.router.ServeHTTP(badRec, badReq)
			if badRec.Code != http.StatusBadRequest {
				t.Fatalf("GET /backlinks%s status=%d want 400 body=%s", badQS, badRec.Code, badRec.Body.String())
			}
		}

		_, err = f.catalog.Call(ctx, "doc.write", "", jsontext.Value(`{"path":"/Wiki/NoteA","content":"Links to [Hub](morning://files/`+hubID+`) for onboarding.\n"}`))
		if err != nil {
			t.Fatalf("doc.write NoteA: %v", err)
		}

		httpReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/backlinks?targetKind=node&targetID="+hubID, nil)
		httpReq.Header.Set("Authorization", "Bearer synthetic")
		httpRec := httptest.NewRecorder()
		f.router.ServeHTTP(httpRec, httpReq)
		if httpRec.Code != http.StatusOK {
			t.Fatalf("GET /backlinks status=%d body=%s", httpRec.Code, httpRec.Body.String())
		}
		var httpEnv struct {
			Data WorkspaceBacklinksResp `json:"data"`
		}
		if err := json.Unmarshal(httpRec.Body.Bytes(), &httpEnv); err != nil {
			t.Fatal(err)
		}
		if httpEnv.Data.Total != 1 || len(httpEnv.Data.Items) != 1 || httpEnv.Data.Items[0].SourcePath != "/Wiki/NoteA" {
			t.Fatalf("unexpected HTTP backlinks: %+v", httpEnv.Data)
		}

		toolByPath, err := f.catalog.Call(ctx, "doc.backlinks", "", jsontext.Value(`{"path":"/Wiki/Hub"}`))
		if err != nil {
			t.Fatalf("doc.backlinks by path: %v", err)
		}
		if !strings.Contains(toolByPath, `"/Wiki/NoteA"`) || !strings.Contains(toolByPath, `"total":1`) {
			t.Fatalf("unexpected doc.backlinks by path: %s", toolByPath)
		}

		toolByID, err := f.catalog.Call(ctx, "doc.backlinks", "", jsontext.Value(`{"targetKind":"node","targetID":"`+hubID+`"}`))
		if err != nil {
			t.Fatalf("doc.backlinks by targetID: %v", err)
		}
		if !strings.Contains(toolByID, `"/Wiki/NoteA"`) {
			t.Fatalf("unexpected doc.backlinks by targetID: %s", toolByID)
		}
	})
}
