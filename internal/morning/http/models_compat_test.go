package http

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
)

func TestHTTPModelProviderCompatDisablePromptCacheKeyRoundTrip(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		aiSvc := aiservice.New(store, setting.New(store), nil, nil)

		gin.SetMode(gin.TestMode)
		svc := &Service{ai: aiSvc}
		router := gin.New()
		router.GET("/api/v1/modelpresets", svc.handleModelPresets)
		router.GET("/api/v1/modelproviders", svc.handleProviders)
		router.POST("/api/v1/modelproviders", svc.handleCreateProvider)
		router.PUT("/api/v1/modelproviders/:id", svc.handleUpdateProvider)

		doReq := func(method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}

		presetsRec := doReq(http.MethodGet, "/api/v1/modelpresets", "")
		if presetsRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/modelpresets = %d: %s", presetsRec.Code, presetsRec.Body.String())
		}
		var presetsResp struct {
			Data struct {
				Items []struct {
					ID     string         `json:"id"`
					Compat map[string]any `json:"compat"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(presetsRec.Body.Bytes(), &presetsResp); err != nil {
			t.Fatalf("unmarshal presets: %v", err)
		}
		var arkCompat map[string]any
		for _, item := range presetsResp.Data.Items {
			if item.ID == "volcengine" {
				arkCompat = item.Compat
			}
		}
		if got, _ := arkCompat["disablePromptCacheKey"].(bool); !got {
			t.Fatalf("volcengine preset compat missing disablePromptCacheKey=true: %v", arkCompat)
		}

		createBody := `{
			"id": "custom-gw",
			"name": "Custom Gateway",
			"preset": "custom-responses",
			"baseURL": "https://gateway.example.test/v1",
			"apiKey": "sk-test",
			"compat": {
				"disablePromptCacheKey": true
			},
			"models": [
				{"modelID": "gw-model", "kind": "llm", "contextWindow": 128000}
			]
		}`
		createRec := doReq(http.MethodPost, "/api/v1/modelproviders", createBody)
		if createRec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/modelproviders = %d: %s", createRec.Code, createRec.Body.String())
		}
		var created struct {
			Data struct {
				ID     string         `json:"id"`
				Compat map[string]any `json:"compat"`
			} `json:"data"`
		}
		if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
			t.Fatalf("unmarshal create resp: %v", err)
		}
		if got, _ := created.Data.Compat["disablePromptCacheKey"].(bool); !got {
			t.Fatalf("create response compat missing disablePromptCacheKey=true: %s", createRec.Body.String())
		}

		listRec := doReq(http.MethodGet, "/api/v1/modelproviders", "")
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/modelproviders = %d: %s", listRec.Code, listRec.Body.String())
		}
		var listed struct {
			Data struct {
				Items []struct {
					ID     string         `json:"id"`
					Compat map[string]any `json:"compat"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
			t.Fatalf("unmarshal list resp: %v", err)
		}
		if len(listed.Data.Items) != 1 {
			t.Fatalf("expected 1 provider, got %d", len(listed.Data.Items))
		}
		if got, _ := listed.Data.Items[0].Compat["disablePromptCacheKey"].(bool); !got {
			t.Fatalf("GET /modelproviders lost disablePromptCacheKey=true: %s", listRec.Body.String())
		}

		roundTripCompat, err := json.Marshal(listed.Data.Items[0].Compat)
		if err != nil {
			t.Fatalf("marshal compat: %v", err)
		}
		updateBody := `{"name":"Custom Gateway Renamed","compat":` + string(roundTripCompat) + `}`
		updateRec := doReq(http.MethodPut, "/api/v1/modelproviders/custom-gw", updateBody)
		if updateRec.Code != http.StatusOK {
			t.Fatalf("PUT /api/v1/modelproviders/custom-gw = %d: %s", updateRec.Code, updateRec.Body.String())
		}
		var updated struct {
			Data struct {
				Compat map[string]any `json:"compat"`
			} `json:"data"`
		}
		if err := json.Unmarshal(updateRec.Body.Bytes(), &updated); err != nil {
			t.Fatalf("unmarshal update resp: %v", err)
		}
		if got, _ := updated.Data.Compat["disablePromptCacheKey"].(bool); !got {
			t.Fatalf("PUT round-trip lost disablePromptCacheKey=true: %s", updateRec.Body.String())
		}

		resolvedCustom, err := aiSvc.SelectModel(ctx, "custom-gw/gw-model", llm.Requirements{})
		if err != nil {
			t.Fatalf("SelectModel custom-gw/gw-model: %v", err)
		}
		rawCustom, err := llm.RequestBody(llm.Request{
			Model:    resolvedCustom,
			Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "hello")},
			CacheKey: "chat:fixture",
		})
		if err != nil {
			t.Fatalf("RequestBody custom-gw: %v", err)
		}
		var bodyCustom map[string]jsontext.Value
		if err := json.Unmarshal(rawCustom, &bodyCustom); err != nil {
			t.Fatalf("unmarshal custom body: %v", err)
		}
		if _, exists := bodyCustom["prompt_cache_key"]; exists {
			t.Fatalf("custom Responses provider with disablePromptCacheKey=true must omit prompt_cache_key: %s", rawCustom)
		}

		openaiCreate := `{
			"id": "openai-std",
			"name": "OpenAI Standard",
			"preset": "openai",
			"apiKey": "sk-openai",
			"models": [
				{"modelID": "gpt-4.1", "kind": "llm", "contextWindow": 128000}
			]
		}`
		if rec := doReq(http.MethodPost, "/api/v1/modelproviders", openaiCreate); rec.Code != http.StatusOK {
			t.Fatalf("POST openai provider = %d: %s", rec.Code, rec.Body.String())
		}
		resolvedOpenAI, err := aiSvc.SelectModel(ctx, "openai-std/gpt-4.1", llm.Requirements{})
		if err != nil {
			t.Fatalf("SelectModel openai-std/gpt-4.1: %v", err)
		}
		rawWithKey, err := llm.RequestBody(llm.Request{
			Model:    resolvedOpenAI,
			Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "hello")},
			CacheKey: "chat:fixture",
		})
		if err != nil {
			t.Fatalf("RequestBody openai with key: %v", err)
		}
		var bodyWithKey map[string]jsontext.Value
		if err := json.Unmarshal(rawWithKey, &bodyWithKey); err != nil {
			t.Fatalf("unmarshal openai body: %v", err)
		}
		if got := string(bodyWithKey["prompt_cache_key"]); got != `"chat:fixture"` {
			t.Fatalf("standard OpenAI prompt_cache_key = %s, want %q", got, "chat:fixture")
		}
		rawNoKey, err := llm.RequestBody(llm.Request{
			Model:    resolvedOpenAI,
			Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "hello")},
		})
		if err != nil {
			t.Fatalf("RequestBody openai without key: %v", err)
		}
		var bodyNoKey map[string]jsontext.Value
		if err := json.Unmarshal(rawNoKey, &bodyNoKey); err != nil {
			t.Fatalf("unmarshal openai no-key body: %v", err)
		}
		if _, exists := bodyNoKey["prompt_cache_key"]; exists {
			t.Fatalf("standard OpenAI with empty CacheKey must omit prompt_cache_key: %s", rawNoKey)
		}

		arkCreate := `{
			"id": "ark-main",
			"name": "Ark",
			"preset": "volcengine",
			"apiKey": "sk-ark",
			"models": [
				{"modelID": "doubao", "kind": "llm", "contextWindow": 128000}
			]
		}`
		if rec := doReq(http.MethodPost, "/api/v1/modelproviders", arkCreate); rec.Code != http.StatusOK {
			t.Fatalf("POST ark provider = %d: %s", rec.Code, rec.Body.String())
		}
		resolvedArk, err := aiSvc.SelectModel(ctx, "ark-main/doubao", llm.Requirements{})
		if err != nil {
			t.Fatalf("SelectModel ark-main/doubao: %v", err)
		}
		rawArk, err := llm.RequestBody(llm.Request{
			Model:    resolvedArk,
			Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "hello")},
			CacheKey: "chat:fixture",
		})
		if err != nil {
			t.Fatalf("RequestBody ark: %v", err)
		}
		var bodyArk map[string]jsontext.Value
		if err := json.Unmarshal(rawArk, &bodyArk); err != nil {
			t.Fatalf("unmarshal ark body: %v", err)
		}
		if _, exists := bodyArk["prompt_cache_key"]; exists {
			t.Fatalf("Ark preset must omit prompt_cache_key: %s", rawArk)
		}
	})
}
