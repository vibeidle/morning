package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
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
			"?targetKind=node&targetID=" + hubID + "&limit=0",
			"?targetKind=node&targetID=" + hubID + "&limit=-1",
			"?targetKind=node&targetID=" + hubID + "&limit=101",
			"?targetKind=node&targetID=" + hubID + "&limit=",
			"?targetKind=node&targetID=" + hubID + "&limit=abc",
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
		_, err = f.catalog.Call(ctx, "doc.write", "", jsontext.Value(`{"path":"/Wiki/NoteB","content":"Second ref morning://files/`+hubID+` here.\n"}`))
		if err != nil {
			t.Fatalf("doc.write NoteB: %v", err)
		}

		lim1Req := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/backlinks?targetKind=node&targetID="+hubID+"&limit=1", nil)
		lim1Req.Header.Set("Authorization", "Bearer synthetic")
		lim1Rec := httptest.NewRecorder()
		f.router.ServeHTTP(lim1Rec, lim1Req)
		if lim1Rec.Code != http.StatusOK {
			t.Fatalf("GET /backlinks limit=1 status=%d body=%s", lim1Rec.Code, lim1Rec.Body.String())
		}
		var lim1Env struct {
			Data WorkspaceBacklinksResp `json:"data"`
		}
		if err := json.Unmarshal(lim1Rec.Body.Bytes(), &lim1Env); err != nil {
			t.Fatal(err)
		}
		if lim1Env.Data.Total != 2 || len(lim1Env.Data.Items) != 1 || !lim1Env.Data.HasMore || lim1Env.Data.NextAfter == "" {
			t.Fatalf("M7 limit=1 unexpected page: %+v", lim1Env.Data)
		}

		lim100Req := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/backlinks?targetKind=node&targetID="+hubID+"&limit=100", nil)
		lim100Req.Header.Set("Authorization", "Bearer synthetic")
		lim100Rec := httptest.NewRecorder()
		f.router.ServeHTTP(lim100Rec, lim100Req)
		if lim100Rec.Code != http.StatusOK {
			t.Fatalf("GET /backlinks limit=100 status=%d body=%s", lim100Rec.Code, lim100Rec.Body.String())
		}
		var lim100Env struct {
			Data WorkspaceBacklinksResp `json:"data"`
		}
		if err := json.Unmarshal(lim100Rec.Body.Bytes(), &lim100Env); err != nil {
			t.Fatal(err)
		}
		if lim100Env.Data.Total != 2 || len(lim100Env.Data.Items) != 2 || lim100Env.Data.HasMore {
			t.Fatalf("M7 limit=100 unexpected page: %+v", lim100Env.Data)
		}

		callTool := func(args string, wantCode int) []string {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/call", strings.NewReader(`{"name":"doc.backlinks","args":`+args+`}`))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			f.router.ServeHTTP(rec, req)
			if rec.Code != wantCode {
				t.Fatalf("POST /api/v1/call doc.backlinks args=%s status=%d want %d body=%s", args, rec.Code, wantCode, rec.Body.String())
			}
			if wantCode != http.StatusOK {
				return nil
			}
			var callEnv struct {
				Data struct {
					Output string `json:"output"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &callEnv); err != nil {
				t.Fatal(err)
			}
			var page WorkspaceBacklinksResp
			if err := json.Unmarshal([]byte(callEnv.Data.Output), &page); err != nil {
				t.Fatalf("parse tool output %s: %v", callEnv.Data.Output, err)
			}
			paths := make([]string, 0, len(page.Items))
			for _, item := range page.Items {
				paths = append(paths, item.SourcePath)
			}
			slices.Sort(paths)
			return paths
		}
		wantPaths := []string{"/Wiki/NoteA", "/Wiki/NoteB"}
		for name, args := range map[string]string{
			"nodeID":     `{"nodeID":"` + hubID + `"}`,
			"ref.nodeID": `{"ref":{"nodeID":"` + hubID + `"}}`,
			"path":       `{"path":"/Wiki/Hub"}`,
			"explicit":   `{"targetKind":"node","targetID":"` + hubID + `"}`,
		} {
			got := callTool(args, http.StatusOK)
			if !slices.Equal(got, wantPaths) {
				t.Fatalf("M6 doc.backlinks %s got %v want %v", name, got, wantPaths)
			}
		}
		callTool(`{"nodeID":"`+hubID+`","path":"/Wiki/Hub"}`, http.StatusBadRequest)
		callTool(`{"nodeID":"`+hubID+`","targetKind":"node","targetID":"`+hubID+`"}`, http.StatusBadRequest)

		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", Admin: true})
		secretFieldName := "morning://channels/ch_secret/sessions/s77"
		tblNoPreview, err := f.domain.CreateTable(adminCtx, jsontext.Value(`{
			"path":"/Wiki/SecretFieldOnly",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"`+secretFieldName+`","kind":"file"}
			]
		}`), uuid.NewV7().String())
		if err != nil || tblNoPreview.Status != "committed" {
			t.Fatalf("CreateTable SecretFieldOnly: %+v, %v", tblNoPreview, err)
		}
		if insRes, err := f.domain.Insert(adminCtx, jsontext.Value(`"`+string(tblNoPreview.Items[0].NodeID)+`"`), jsontext.Value(`{
			"rows":[{"Title":"plain-no-preview","`+secretFieldName+`":"morning://files/`+hubID+`"}]
		}`), uuid.NewV7().String()); err != nil || insRes.Status != "committed" {
			t.Fatalf("Insert SecretFieldOnly: %+v, %v", insRes, err)
		}

		tblWithPreview, err := f.domain.CreateTable(adminCtx, jsontext.Value(`{
			"path":"/Wiki/SecretFieldPreview",
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"`+secretFieldName+`","kind":"file"},
				{"name":"morning://channels/ch_secret/sessions/s78","kind":"text"}
			]
		}`), uuid.NewV7().String())
		if err != nil || tblWithPreview.Status != "committed" {
			t.Fatalf("CreateTable SecretFieldPreview: %+v, %v", tblWithPreview, err)
		}
		if insRes, err := f.domain.Insert(adminCtx, jsontext.Value(`"`+string(tblWithPreview.Items[0].NodeID)+`"`), jsontext.Value(`{
			"rows":[{"Title":"plain-with-preview","`+secretFieldName+`":"morning://files/`+hubID+`","morning://channels/ch_secret/sessions/s78":"Details morning://channels/ch_secret/sessions/s79"}]
		}`), uuid.NewV7().String()); err != nil || insRes.Status != "committed" {
			t.Fatalf("Insert SecretFieldPreview: %+v, %v", insRes, err)
		}

		f.accounts.principal.Store(&auth.Principal{
			Subject:            "fixture-key",
			Kind:               auth.APIKey,
			APIKeyID:           "fixture-key",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: "ch_other", ReadOnly: true}},
		})
		readerReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/backlinks?targetKind=node&targetID="+hubID, nil)
		readerReq.Header.Set("Authorization", "Bearer synthetic")
		readerRec := httptest.NewRecorder()
		f.router.ServeHTTP(readerRec, readerReq)
		if readerRec.Code != http.StatusOK {
			t.Fatalf("M1 reader GET /backlinks status=%d body=%s", readerRec.Code, readerRec.Body.String())
		}
		var readerEnv struct {
			Data WorkspaceBacklinksResp `json:"data"`
		}
		if err := json.Unmarshal(readerRec.Body.Bytes(), &readerEnv); err != nil {
			t.Fatal(err)
		}
		foundNoPreview := false
		foundWithPreview := false
		for _, item := range readerEnv.Data.Items {
			if strings.Contains(item.SourceFieldName, "ch_secret") || strings.Contains(item.Excerpt, "ch_secret") {
				t.Fatalf("M1: unauthorized channel URI leaked to restricted reader: %+v", item)
			}
			if utf8.RuneCountInString(item.Excerpt) > 160 {
				t.Fatalf("M1: excerpt exceeded 160 runes: %q", item.Excerpt)
			}
			if item.SourceRowTitle == "plain-no-preview" {
				foundNoPreview = true
				if !strings.Contains(item.SourceFieldName, "morning://redacted/") || !strings.Contains(item.Excerpt, "morning://redacted/") {
					t.Fatalf("M1 no-preview row expected redacted field name and excerpt, got %+v", item)
				}
			}
			if item.SourceRowTitle == "plain-with-preview" {
				foundWithPreview = true
				if !strings.Contains(item.SourceFieldName, "morning://redacted/") || !strings.Contains(item.Excerpt, "morning://redacted/") {
					t.Fatalf("M1 with-preview row expected redacted field name and excerpt, got %+v", item)
				}
			}
		}
		if !foundNoPreview || !foundWithPreview {
			t.Fatalf("M1: expected both visible strong-ref rows in restricted reader response, got %+v", readerEnv.Data.Items)
		}
	})
}
