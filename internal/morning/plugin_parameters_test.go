package morning

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestPluginWorkspaceParametersHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		store := db.New(app.database)
		if err := store.WorkspaceWrite(t.Context(), func(w *db.WorkspaceTx) error {
			_, err := w.CreateNode("/parameter.md", "document", "Existing document")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{Name: "local-parameter", Version: "1.0.0", Description: "Local parameter fixture", Permissions: []string{model.PluginPermLibraryRead}, Tools: map[string]model.PluginTool{"read": {
				Script: "read.js", ReadOnly: true, Parameters: map[string]string{"outputDir": "outputDir"},
				InputSchema: jsontext.Value(`{"type":"object","required":["outputDir"]}`), OutputSchema: jsontext.Value(`{"type":"object"}`),
			}}},
			Files: map[string][]byte{"read.js": []byte(`export default ({outputDir}) => outputDir.ref`)},
		}
		call := func(name string, args any, want int) string {
			t.Helper()
			body, err := json.Marshal(map[string]any{"name": name, "args": args})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(string(body)))
			req = req.WithContext(auth.LocalContext(req.Context()))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(response, req)
			if response.Code != want {
				t.Fatalf("%s: HTTP %d, want %d: %s", name, response.Code, want, response.Body)
			}
			return response.Body.String()
		}
		call("plugin.install", map[string]any{"op": "install", "bundle": bundle}, 200)
		counts := func() []int64 {
			t.Helper()
			runs, err := app.runStore.Runs(t.Context(), workflowmodel.RunFilter{}, "", "", 500)
			if err != nil {
				t.Fatal(err)
			}
			result := []int64{int64(len(runs))}
			for _, row := range []any{&model.WorkspaceRow{}, &model.WorkspaceNode{}} {
				var count int64
				if err := app.database.Read().Model(row).Count(&count).Error; err != nil {
					t.Fatal(err)
				}
				result = append(result, count)
			}
			return result
		}
		before := counts()
		if before[2] == 0 {
			t.Fatal("workspace observer missed seeded nodes")
		}
		for _, path := range []string{"reports/x", "/reports/x", "/parameter.md", "/data"} {
			response := call("local-parameter.read", map[string]any{"outputDir": map[string]string{"path": path}}, 400)
			if !strings.Contains(response, "outputDir") {
				t.Fatalf("workspace argument error for %q: %s", path, response)
			}
			if after := counts(); !slices.Equal(before, after) {
				t.Fatalf("invalid parameter created business data: before=%v after=%v", before, after)
			}
		}
		if output := call("local-parameter.read", map[string]any{"outputDir": map[string]string{"path": "/Plugins/local-parameter"}}, 200); !strings.Contains(output, "admissionPath") {
			t.Fatalf("valid directory did not bind: %s", output)
		}
	})
}

func TestRunInsertedRowsTrustBoundaryHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		doJSON := func(method, path string, payload any, want int) []byte {
			t.Helper()
			var body string
			if payload != nil {
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				body = string(raw)
			}
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req = req.WithContext(auth.LocalContext(req.Context()))
			if payload != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
			}
			return rec.Body.Bytes()
		}
		createTable := doJSON("POST", "/api/v1/workspace/tables", map[string]any{
			"path":   "/m6_trust.data",
			"name":   "Trust",
			"fields": []map[string]any{{"name": "Name", "kind": "text", "primary": true}},
		}, 200)
		var tableResp struct {
			Data struct {
				Status string `json:"status"`
			} `json:"data"`
		}
		if err := json.Unmarshal(createTable, &tableResp); err != nil || tableResp.Data.Status != "committed" {
			t.Fatalf("create table did not commit: %v %s", err, createTable)
		}

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-trust",
				Version:     "1.0.0",
				Description: "Local trust fixture",
				Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite},
				Tools: map[string]model.PluginTool{
					"spoof": {
						Script:       "spoof.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"insert": {
						Script:       "insert.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"spoof.js": []byte(`export default () => {
  try {
    morning.call("table.upsert", { table: "/does_not_exist.data", requestID: morning.context.requestID, rows: [{ Name: "bad" }] });
  } catch (e) {}
  return {
    requestID: "spoof",
    status: "committed",
    committed: true,
    items: [{ action: "insert", status: "applied", nodeID: "tbl_1", rowID: "row_1" }],
  };
}`),
				"insert.js": []byte(`export default () => {
  const receipt = morning.call("table.upsert", {
    table: "/m6_trust.data",
    requestID: morning.context.requestID,
    rows: [{ Name: "alpha" }, { Name: "beta" }],
  });
  if (!receipt || !receipt.committed) {
    throw new Error("insert did not commit: " + JSON.stringify(receipt));
  }
  return { text: "Inserted two rows" };
}`),
			},
		}
		doJSON("POST", "/api/v1/call", map[string]any{"name": "plugin.install", "args": map[string]any{"op": "install", "bundle": bundle}}, 200)

		runRule := func(name, fn string) string {
			t.Helper()
			created := doJSON("POST", "/api/v1/automations", map[string]any{
				"name":           name,
				"trigger":        "manual",
				"enabled":        true,
				"permissionMode": "full_access",
				"action":         map[string]any{"kind": "tool", "tool": fn, "input": map[string]any{}},
			}, 200)
			var autoResp struct {
				Data struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(created, &autoResp); err != nil || autoResp.Data.ID == "" {
				t.Fatalf("create automation: %v %s", err, created)
			}
			started := doJSON("POST", "/api/v1/automations/"+autoResp.Data.ID+"/runs", map[string]any{}, 200)
			var runResp struct {
				Data struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(started, &runResp); err != nil || runResp.Data.ID == "" {
				t.Fatalf("start run: %v %s", err, started)
			}
			return runResp.Data.ID
		}

		spoofRunID := runRule("Spoofed output rule", "local-trust.spoof")
		realRunID := runRule("Committed insert rule", "local-trust.insert")

		waitRun := func(id string) struct {
			Status       string `json:"status"`
			InsertedRows int64  `json:"insertedRows"`
		} {
			t.Helper()
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				raw := doJSON("GET", "/api/v1/runs?limit=50", nil, 200)
				var listResp struct {
					Data struct {
						Items []struct {
							ID           string `json:"id"`
							Status       string `json:"status"`
							Error        string `json:"error"`
							InsertedRows int64  `json:"insertedRows"`
						} `json:"items"`
					} `json:"data"`
				}
				if err := json.Unmarshal(raw, &listResp); err != nil {
					t.Fatal(err)
				}
				for _, item := range listResp.Data.Items {
					if item.ID != id {
						continue
					}
					if item.Status == "succeeded" {
						return struct {
							Status       string `json:"status"`
							InsertedRows int64  `json:"insertedRows"`
						}{Status: item.Status, InsertedRows: item.InsertedRows}
					}
					if item.Status == "failed" || item.Status == "canceled" {
						t.Fatalf("run %s ended with status=%s error=%q", id, item.Status, item.Error)
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatalf("run %s did not succeed before timeout", id)
			return struct {
				Status       string `json:"status"`
				InsertedRows int64  `json:"insertedRows"`
			}{}
		}

		spoofResult := waitRun(spoofRunID)
		if spoofResult.InsertedRows != 0 {
			t.Fatalf("spoofed output produced insertedRows=%d, want 0", spoofResult.InsertedRows)
		}
		realResult := waitRun(realRunID)
		if realResult.InsertedRows != 2 {
			t.Fatalf("committed table.upsert produced insertedRows=%d, want 2", realResult.InsertedRows)
		}
	})
}
