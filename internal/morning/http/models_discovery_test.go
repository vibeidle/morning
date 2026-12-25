package http

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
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

func TestHTTPModelDiscoveryAutoAndLocalMagpie(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		magpieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1":
				fmt.Fprint(w, `{"name":"magpie"}`)
			case "/v1/models":
				fmt.Fprint(w, `{"data":[
					{"id":"magpie-pro","name":"Magpie Pro","kind":"llm","context_window":200000,"max_output_tokens":16384,"reasoning":true,"reasoning_levels":["none","low","medium","high","xhigh","ultra"],"service_tiers":[{"id":"priority","name":"Fast"}],"modalities":{"input":["text","image"]},"tool_call":true},
					{"id":"magpie-img","kind":"image"}
				]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer magpieSrv.Close()

		newAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-New-Api-Version", "0.6.0")
			fmt.Fprint(w, `{"data":[{"id":"claude-sonnet-4.5"},{"id":"text-embedding-3-small"}]}`)
		}))
		defer newAPISrv.Close()

		llmClient := llm.New(magpieSrv.Client(), nil)
		llmClient.SetLocalMagpieURL(magpieSrv.URL + "/v1")
		aiSvc := aiservice.New(store, setting.New(store), nil, llmClient)

		gin.SetMode(gin.TestMode)
		svc := &Service{ai: aiSvc}
		router := gin.New()
		router.POST("/api/v1/model-discovery", svc.handleModelDiscovery)
		router.POST("/api/v1/modelproviders", svc.handleCreateProvider)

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

		rec := doReq(http.MethodPost, "/api/v1/model-discovery", `{"localMagpie":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/model-discovery localMagpie = %d: %s", rec.Code, rec.Body.String())
		}
		var localResp struct {
			Data ModelDiscoveryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &localResp); err != nil {
			t.Fatalf("unmarshal localMagpie resp: %v", err)
		}
		if localResp.Data.DetectedPreset != "magpie" || localResp.Data.DetectedBaseURL != magpieSrv.URL+"/v1" {
			t.Fatalf("detected = (%q, %q), want (magpie, %s/v1)", localResp.Data.DetectedPreset, localResp.Data.DetectedBaseURL, magpieSrv.URL)
		}
		if len(localResp.Data.Items) != 1 || localResp.Data.Items[0].UpstreamModelID != "magpie-pro" || localResp.Data.Items[0].Model.ContextWindow != 200000 || localResp.Data.Items[0].Model.MaxOutputTokens != 16384 {
			t.Fatalf("unexpected localMagpie items: %+v", localResp.Data.Items)
		}
		if item := localResp.Data.Items[0]; !item.Info.Fast || len(item.Info.ReasoningLevels) != 5 || item.Info.ReasoningLevels[0] != "off" || item.Info.ReasoningLevels[4] != "xhigh" {
			t.Fatalf("unexpected localMagpie capabilities: model=%+v info=%+v", item.Model, item.Info)
		}

		autoBody := fmt.Sprintf(`{"preset":"auto","baseURL":%q,"apiKey":"sk-test"}`, newAPISrv.URL)
		autoRec := doReq(http.MethodPost, "/api/v1/model-discovery", autoBody)
		if autoRec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/model-discovery auto = %d: %s", autoRec.Code, autoRec.Body.String())
		}
		var autoResp struct {
			Data ModelDiscoveryResp `json:"data"`
		}
		if err := json.Unmarshal(autoRec.Body.Bytes(), &autoResp); err != nil {
			t.Fatalf("unmarshal auto resp: %v", err)
		}
		if autoResp.Data.DetectedPreset != "new-api" || autoResp.Data.DetectedBaseURL != newAPISrv.URL+"/v1" || len(autoResp.Data.Items) != 1 {
			t.Fatalf("unexpected auto resp: %+v", autoResp.Data)
		}

		createBody := fmt.Sprintf(`{"id":"magpie","name":"Magpie","preset":"magpie","baseURL":%q,"models":[{"modelID":"magpie-pro","contextWindow":200000}]}`, magpieSrv.URL)
		createRec := doReq(http.MethodPost, "/api/v1/modelproviders", createBody)
		if createRec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/modelproviders = %d: %s", createRec.Code, createRec.Body.String())
		}
		defID, err := aiSvc.DefaultModel(t.Context())
		if err != nil || defID != "magpie-pro" {
			t.Fatalf("DefaultModel after first provider create = (%q, %v), want magpie-pro", defID, err)
		}
	})
}
