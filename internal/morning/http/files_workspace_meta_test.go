package http

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/file"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave2WorkspaceMetaSummaryAndTools(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true, ExecutionID: "wave2-test"})

		_, err := f.catalog.Call(ctx, "doc.write", "", jsontext.Value(`{"path":"/Guide/Welcome","content":"# Intro\n\n## Details\nBody\n"}`))
		if err != nil {
			t.Fatalf("doc.write: %v", err)
		}

		metaReq := httptest.NewRequest(http.MethodPatch, "/api/v1/workspace/files/meta", strings.NewReader(`{"path":"/Guide/Welcome","description":"Onboarding guide","tags":["Guide","Core"]}`))
		metaReq.Header.Set("Content-Type", "application/json")
		metaReq.Header.Set("Authorization", "Bearer synthetic")
		metaRec := httptest.NewRecorder()
		f.router.ServeHTTP(metaRec, metaReq)
		if metaRec.Code != http.StatusOK {
			t.Fatalf("PATCH /files/meta status=%d body=%s", metaRec.Code, metaRec.Body.String())
		}
		var metaEnv struct {
			Data WorkspaceNodeResp `json:"data"`
		}
		if err := json.Unmarshal(metaRec.Body.Bytes(), &metaEnv); err != nil {
			t.Fatal(err)
		}
		if metaEnv.Data.Description != "Onboarding guide" || !slices.Equal(metaEnv.Data.Tags, []string{"Guide", "Core"}) {
			t.Fatalf("unexpected meta resp: %+v", metaEnv.Data)
		}

		sumReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/summary", nil)
		sumReq.Header.Set("Authorization", "Bearer synthetic")
		sumRec := httptest.NewRecorder()
		f.router.ServeHTTP(sumRec, sumReq)
		if sumRec.Code != http.StatusOK {
			t.Fatalf("GET /summary status=%d body=%s", sumRec.Code, sumRec.Body.String())
		}
		var sumEnv struct {
			Data WorkspaceSummaryResp `json:"data"`
		}
		if err := json.Unmarshal(sumRec.Body.Bytes(), &sumEnv); err != nil {
			t.Fatal(err)
		}
		if sumEnv.Data.Counts.All != 1 || sumEnv.Data.Counts.Document != 1 || len(sumEnv.Data.Tags) != 2 {
			t.Fatalf("unexpected summary: %+v", sumEnv.Data)
		}

		nodesReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/nodes?tag=Guide&tag=Core", nil)
		nodesReq.Header.Set("Authorization", "Bearer synthetic")
		nodesRec := httptest.NewRecorder()
		f.router.ServeHTTP(nodesRec, nodesReq)
		if nodesRec.Code != http.StatusOK {
			t.Fatalf("GET /nodes?tag status=%d body=%s", nodesRec.Code, nodesRec.Body.String())
		}
		var nodesEnv struct {
			Data []WorkspaceNodeMatchResp `json:"data"`
		}
		if err := json.Unmarshal(nodesRec.Body.Bytes(), &nodesEnv); err != nil {
			t.Fatal(err)
		}
		if len(nodesEnv.Data) != 1 || nodesEnv.Data[0].Description != "Onboarding guide" {
			t.Fatalf("unexpected nodes by tag: %+v", nodesEnv.Data)
		}

		outlineRaw, err := f.catalog.Call(ctx, "doc.read", "", jsontext.Value(`{"path":"/Guide/Welcome","mode":"outline"}`))
		if err != nil {
			t.Fatalf("doc.read outline: %v", err)
		}
		var outline struct {
			Content    *string                 `json:"content"`
			TotalLines int                     `json:"totalLines"`
			Headings   []model.MarkdownHeading `json:"headings"`
			Tags       []string                `json:"tags"`
		}
		if err := json.Unmarshal([]byte(outlineRaw), &outline); err != nil {
			t.Fatal(err)
		}
		if outline.Content != nil || outline.TotalLines != 4 || len(outline.Headings) != 2 || outline.Headings[1].Text != "Details" {
			t.Fatalf("unexpected doc.read outline: %+v", outline)
		}

		_, err = f.catalog.Call(ctx, "doc.manage", "", jsontext.Value(`{"op":"meta","path":"/Guide/Welcome","tags":["Guide","Updated"]}`))
		if err != nil {
			t.Fatalf("doc.manage meta: %v", err)
		}
		listRaw, err := f.catalog.Call(ctx, "doc.list", "", jsontext.Value(`{"tags":["Updated"]}`))
		if err != nil {
			t.Fatalf("doc.list tags: %v", err)
		}
		if !strings.Contains(listRaw, "/Guide/Welcome") || strings.Contains(listRaw, `"etag"`) {
			t.Fatalf("unexpected doc.list(tags): %s", listRaw)
		}

		editRaw, err := f.catalog.Call(ctx, "doc.edit", "", jsontext.Value(`{"ref":{"nodeID":"`+metaEnv.Data.ID+`","admissionPath":"/Guide/Welcome"},"prepend":"Header\n","append":"\nFooter"}`))
		if err != nil {
			t.Fatalf("doc.edit ref+append/prepend: %v", err)
		}
		if !strings.Contains(editRaw, `"replacements":2`) {
			t.Fatalf("unexpected doc.edit result: %s", editRaw)
		}

		_, err = f.catalog.Call(ctx, "table.create", "", jsontext.Value(`{"table":"/Guide/Tasks","description":"Task tracker","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Details","kind":"text","config":{"display":"long"}}]}`))
		if err != nil {
			t.Fatalf("table.create: %v", err)
		}
		_, err = f.catalog.Call(ctx, "table.upsert", "", jsontext.Value(`{"table":"/Guide/Tasks","rows":[{"Title":"T1","Details":"Some details"}]}`))
		if err != nil {
			t.Fatalf("table.upsert: %v", err)
		}
		schemaRaw, err := f.catalog.Call(ctx, "table.schema", "", jsontext.Value(`{"table":"/Guide/Tasks","includeSample":2}`))
		if err != nil {
			t.Fatalf("table.schema: %v", err)
		}
		if !strings.Contains(schemaRaw, `"description":"Task tracker"`) || !strings.Contains(schemaRaw, `"rowCount":1`) || !strings.Contains(schemaRaw, `"sampleRows"`) {
			t.Fatalf("unexpected table.schema: %s", schemaRaw)
		}

		clearReq := httptest.NewRequest(http.MethodPatch, "/api/v1/workspace/files/meta", strings.NewReader(`{"path":"/Guide/Welcome","description":"","tags":[]}`))
		clearReq.Header.Set("Content-Type", "application/json")
		clearReq.Header.Set("Authorization", "Bearer synthetic")
		clearRec := httptest.NewRecorder()
		f.router.ServeHTTP(clearRec, clearReq)
		if clearRec.Code != http.StatusOK {
			t.Fatalf("clear meta status=%d body=%s", clearRec.Code, clearRec.Body.String())
		}
		if !strings.Contains(clearRec.Body.String(), `"description":""`) || !strings.Contains(clearRec.Body.String(), `"tags":[]`) {
			t.Fatalf("cleared PATCH /files/meta must emit empty description and tags array: %s", clearRec.Body.String())
		}

		allNodesReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/nodes?kind=document", nil)
		allNodesReq.Header.Set("Authorization", "Bearer synthetic")
		allNodesRec := httptest.NewRecorder()
		f.router.ServeHTTP(allNodesRec, allNodesReq)
		if allNodesRec.Code != http.StatusOK {
			t.Fatalf("GET /nodes kind=document status=%d body=%s", allNodesRec.Code, allNodesRec.Body.String())
		}
		if !strings.Contains(allNodesRec.Body.String(), `"description":""`) || !strings.Contains(allNodesRec.Body.String(), `"tags":[]`) {
			t.Fatalf("GET /nodes must always emit description and tags keys: %s", allNodesRec.Body.String())
		}

		docListEmptyMeta, err := f.catalog.Call(ctx, "doc.list", "", jsontext.Value(`{"kind":"document"}`))
		if err != nil {
			t.Fatalf("doc.list kind=document: %v", err)
		}
		if !strings.Contains(docListEmptyMeta, `"description":""`) || !strings.Contains(docListEmptyMeta, `"tags":[]`) || strings.Contains(docListEmptyMeta, `"etag"`) {
			t.Fatalf("doc.list must emit empty description/tags and omit document etag: %s", docListEmptyMeta)
		}

		_, err = f.catalog.Call(ctx, "doc.write", "", jsontext.Value(`{"path":"/Guide/Empty","content":""}`))
		if err != nil {
			t.Fatalf("doc.write empty: %v", err)
		}
		emptyOutlineRaw, err := f.catalog.Call(ctx, "doc.read", "", jsontext.Value(`{"path":"/Guide/Empty","mode":"outline"}`))
		if err != nil {
			t.Fatalf("doc.read empty outline: %v", err)
		}
		if !strings.Contains(emptyOutlineRaw, `"totalLines":0`) || !strings.Contains(emptyOutlineRaw, `"headings":[]`) {
			t.Fatalf("empty doc.read outline must emit totalLines:0 and headings:[]: %s", emptyOutlineRaw)
		}

		_, err = f.catalog.Call(ctx, "doc.write", "", jsontext.Value(`{"path":"/Guide/PlainLine","content":"Just one plain paragraph"}`))
		if err != nil {
			t.Fatalf("doc.write plain line: %v", err)
		}
		plainOutlineRaw, err := f.catalog.Call(ctx, "doc.read", "", jsontext.Value(`{"path":"/Guide/PlainLine","mode":"outline"}`))
		if err != nil {
			t.Fatalf("doc.read plain outline: %v", err)
		}
		if !strings.Contains(plainOutlineRaw, `"totalLines":1`) || !strings.Contains(plainOutlineRaw, `"headings":[]`) {
			t.Fatalf("headingless doc.read outline must emit totalLines:1 and headings:[]: %s", plainOutlineRaw)
		}
	})
}

func TestWave2FileOriginFilteringAndProvenance(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := file.New(store, objects, nil, nil, "")
		if err := files.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}

		localFile, err := files.Upload(t.Context(), &model.File{Name: "local.png", MimeType: "image/png"}, bytes.NewReader([]byte("pngdata")))
		if err != nil {
			t.Fatal(err)
		}
		if localFile.OriginKind != model.FileOriginLocal || localFile.OriginChannelID != "" || localFile.ChannelID != "" {
			t.Fatalf("unexpected local file origin: %+v", localFile)
		}

		chFileID := base.NewFileID()
		now := time.Now().UTC()
		known := &model.File{
			ID:        chFileID,
			Role:      model.FileRoleKnown,
			ChannelID: "ch_telegram",
			Name:      "tg-photo.jpg",
			Ext:       ".jpg",
			Size:      12,
			MimeType:  "image/jpeg",
			Hash:      "abc123",
			Status:    model.FileStatusSuccess,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateFile(t.Context(), known); err != nil {
			t.Fatal(err)
		}
		archived := *known
		archived.InstanceID = "inst_1"
		archived.PrimaryStorageID = "disk"
		if err := store.ManageKnownFile(t.Context(), &archived); err != nil {
			t.Fatal(err)
		}
		gotArchived, err := store.File(t.Context(), chFileID)
		if err != nil {
			t.Fatal(err)
		}
		if gotArchived.ChannelID != "" || gotArchived.OriginKind != model.FileOriginChannel || gotArchived.OriginChannelID != "ch_telegram" {
			t.Fatalf("unexpected archived file provenance: channelID=%q originKind=%q originChannelID=%q", gotArchived.ChannelID, gotArchived.OriginKind, gotArchived.OriginChannelID)
		}

		legacyID := base.NewFileID()
		if err := store.CreateFile(t.Context(), &model.File{
			ID:               legacyID,
			Role:             model.FileRoleManaged,
			Name:             "legacy.txt",
			Ext:              ".txt",
			Size:             5,
			MimeType:         "text/plain",
			Status:           model.FileStatusSuccess,
			PrimaryStorageID: "disk",
			CreatedAt:        now,
			UpdatedAt:        now,
		}); err != nil {
			t.Fatal(err)
		}

		svc := &Service{files: files}
		router := gin.New()
		router.GET("/api/v1/files", svc.handleFiles)

		queryFiles := func(qs string, wantStatus int) FilesResp {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/files"+qs, nil))
			if rec.Code != wantStatus {
				t.Fatalf("GET /api/v1/files%s status=%d want=%d body=%s", qs, rec.Code, wantStatus, rec.Body.String())
			}
			var env struct {
				Data FilesResp `json:"data"`
			}
			if wantStatus == http.StatusOK {
				if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
					t.Fatal(err)
				}
			}
			return env.Data
		}

		if got := queryFiles("?source=local", http.StatusOK); got.Total != 1 || got.Items[0].ID != string(localFile.ID) || got.Items[0].OriginKind != "local" {
			t.Fatalf("source=local: %+v", got)
		}
		if got := queryFiles("?source=channel", http.StatusOK); got.Total != 1 || got.Items[0].ID != string(chFileID) || got.Items[0].OriginChannelID != "ch_telegram" {
			t.Fatalf("source=channel: %+v", got)
		}
		if got := queryFiles("?originChannelID=ch_telegram", http.StatusOK); got.Total != 1 || got.Items[0].ID != string(chFileID) {
			t.Fatalf("originChannelID: %+v", got)
		}
		if got := queryFiles("?source=unknown", http.StatusOK); got.Total != 1 || got.Items[0].ID != string(legacyID) || got.Items[0].OriginKind != "" {
			t.Fatalf("source=unknown: %+v", got)
		}
		queryFiles("?source=local&originChannelID=ch_telegram", http.StatusBadRequest)
		queryFiles("?source=unknown&originChannelID=ch_telegram", http.StatusBadRequest)
	})
}
