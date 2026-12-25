package http

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestHTTPModelWildcardRouteAndEncoding(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		aiSvc := aiservice.New(store, setting.New(store), nil, llm.New(nil, nil))
		key := "sk-route-test"
		if _, err := aiSvc.CreateProvider(ctx, "relay", model.ProviderInput{
			Preset:  "custom-completions",
			BaseURL: "https://relay.example.test/v1",
			APIKey:  &key,
			Weight:  1,
			Models: []llm.ModelConfig{
				{ID: "gpt-5", Kind: llm.KindLLM, ContextWindow: 400000},
				{ID: "pie/auto/gpt-6.3-astra", Name: "GPT-6.3 Astra", Kind: llm.KindLLM, ContextWindow: 256000},
				{ID: "qwen3:32b", Kind: llm.KindLLM, ContextWindow: 32768},
				{ID: "claude-opus-4@20250514", Kind: llm.KindLLM, ContextWindow: 200000},
			},
		}); err != nil {
			t.Fatalf("CreateProvider: %v", err)
		}

		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()

		gin.SetMode(gin.TestMode)
		engine := newEngine(logs, nil)
		svc := &Service{ai: aiSvc, engine: engine}
		svc.initAIRouter(engine.Group("/api/v1"))

		doReq := func(method, target, body string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			return rec
		}

		listRec := doReq(http.MethodGet, "/api/v1/models", "")
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/models = %d: %s", listRec.Code, listRec.Body.String())
		}
		var listResp struct {
			Data ModelsResp `json:"data"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
			t.Fatalf("unmarshal list: %v", err)
		}
		if len(listResp.Data.Items) != 4 {
			t.Fatalf("GET /api/v1/models items = %d, want 4", len(listResp.Data.Items))
		}

		emptyRec := doReq(http.MethodGet, "/api/v1/models/", "")
		if emptyRec.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/v1/models/ = %d, want 400 (body=%s)", emptyRec.Code, emptyRec.Body.String())
		}

		for _, tc := range []struct {
			path     string
			wantID   string
			wantName string
		}{
			{"/api/v1/models/gpt-5", "gpt-5", "GPT-5"},
			{"/api/v1/models/pie/auto/gpt-6.3-astra", "pie/auto/gpt-6.3-astra", "GPT-6.3 Astra"},
			{"/api/v1/models/pie%2Fauto%2Fgpt-6.3-astra", "pie/auto/gpt-6.3-astra", "GPT-6.3 Astra"},
			{"/api/v1/models/qwen3:32b", "qwen3:32b", "qwen3:32b"},
			{"/api/v1/models/qwen3%3A32b", "qwen3:32b", "qwen3:32b"},
			{"/api/v1/models/claude-opus-4@20250514", "claude-opus-4@20250514", "claude-opus-4@20250514"},
		} {
			rec := doReq(http.MethodGet, tc.path, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200 (body=%s)", tc.path, rec.Code, rec.Body.String())
			}
			var got struct {
				Data AvailableModelResp `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.path, err)
			}
			if got.Data.Info.ID != tc.wantID || got.Data.Info.Name != tc.wantName {
				t.Fatalf("GET %s info = (%q, %q), want (%q, %q)", tc.path, got.Data.Info.ID, got.Data.Info.Name, tc.wantID, tc.wantName)
			}
		}

		notFoundRec := doReq(http.MethodGet, "/api/v1/models/unknown/model", "")
		if notFoundRec.Code != http.StatusNotFound {
			t.Fatalf("GET /api/v1/models/unknown/model = %d, want 404 (body=%s)", notFoundRec.Code, notFoundRec.Body.String())
		}

		for _, badPath := range []string{
			"/api/v1/models/pie%2F..%2Fescape",
			"/api/v1/models/bad%25id",
			"/api/v1/models/bad*model",
			"/api/v1/models/a//b",
		} {
			rec := doReq(http.MethodGet, badPath, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET %s = %d, want 400 (body=%s)", badPath, rec.Code, rec.Body.String())
			}
		}

		badCheckRec := doReq(http.MethodPost, "/api/v1/model-check", `{"modelID":"pie/auto/gpt-6.3-astra","providerID":"bad/id"}`)
		if badCheckRec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/v1/model-check invalid providerID = %d, want 400 (body=%s)", badCheckRec.Code, badCheckRec.Body.String())
		}
	})
}
