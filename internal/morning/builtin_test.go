package morning

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestFreshInstanceHasNoBundledAnalysis(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		request := func(method, path string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(method, path, nil)
			req = req.WithContext(auth.LocalContext(req.Context()))
			response := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(response, req)
			return response
		}
		var plugins struct {
			Data morninghttp.PluginListResp `json:"data"`
		}
		response := request(http.MethodGet, "/api/v1/plugins")
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &plugins) != nil || len(plugins.Data.Items) != 0 {
			t.Fatalf("fresh plugin list should be empty: %d %s", response.Code, response.Body)
		}
		if rootPool := request(http.MethodGet, "/api/v1/workspace/files?path=/morning-core-pipeline"); rootPool.Code != http.StatusNotFound {
			t.Fatalf("fresh instance created root pool /morning-core-pipeline: %d %s", rootPool.Code, rootPool.Body)
		}
		for _, path := range []string{"/api/v1/analysis/progress/read", "/api/v1/analysis/progress/failures", "/api/v1/analysis/commits"} {
			response = request(http.MethodPost, path)
			if response.Code != http.StatusNotFound {
				t.Fatalf("analysis endpoint remains: %s %d %s", path, response.Code, response.Body)
			}
		}
		for _, table := range []string{"analysis_progress_partitions", "analysis_progress_ranges", "entities", "entity_sources", "workspace_entity_refs"} {
			if app.database.Read().Migrator().HasTable(table) {
				t.Errorf("fresh database created %s", table)
			}
		}
		for _, removed := range []string{"recap.summarize", "extract.collect", "local-todo.on_message", "analysis_commit", "analysis_record_failure", "analysis_progress"} {
			var result struct {
				Data struct {
					Output string `json:"output"`
				} `json:"data"`
			}
			raw, _ := json.Marshal(map[string]any{"name": "search", "args": map[string]string{"q": removed}})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/call", strings.NewReader(string(raw)))
			req = req.WithContext(auth.LocalContext(req.Context()))
			req.Header.Set("Content-Type", "application/json")
			out := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(out, req)
			var found struct {
				Items []struct {
					Name string `json:"name"`
				} `json:"items"`
			}
			if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &result) != nil || json.Unmarshal([]byte(result.Data.Output), &found) != nil {
				t.Errorf("search response for removed function %q: %d %s", removed, out.Code, out.Body)
				continue
			}
			for _, item := range found.Items {
				if item.Name == removed {
					t.Errorf("search returned removed function %q: %s", removed, result.Data.Output)
				}
			}
		}
	})
}
