package morning

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestAssembledScriptCatalogHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		key, err := apikey.New(db.New(app.database)).Create(t.Context(), &model.APIKey{Name: "script integration", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		invoke := func(name string, args jsontext.Value) string {
			t.Helper()
			body, err := json.Marshal(struct {
				Name string         `json:"name"`
				Args jsontext.Value `json:"args"`
			}{name, args})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+key.Key)
			req.Header.Set("Content-Type", "application/json")
			out := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(out, req)
			if out.Code != http.StatusOK {
				t.Fatalf("call %s: %d %s", name, out.Code, out.Body.String())
			}
			var response struct {
				Data struct {
					Output string `json:"output"`
				} `json:"data"`
			}
			if err := json.Unmarshal(out.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			return response.Data.Output
		}
		raw := invoke("execute", jsontext.Value(`{"filename":"local.ts","code":"export default function(input: number){morning.call('skill.list',{});return input+1}","input":41}`))
		var result struct {
			ReceiptID      string `json:"receiptID"`
			Output         int    `json:"output"`
			WriteAttempted bool   `json:"writeAttempted"`
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Output != 42 || result.WriteAttempted || result.ReceiptID == "" {
			t.Fatal(raw, err)
		}
		args, err := json.Marshal(struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}{"script_receipt", result.ReceiptID})
		if err != nil {
			t.Fatal(err)
		}
		receipt := invoke("system.audit", args)
		if !strings.Contains(receipt, `skill.list`) || !strings.Contains(receipt, `local.ts`) {
			t.Fatal("assembly did not persist script tree", receipt)
		}
		for _, tc := range []struct{ code, detail string }{
			{`return 37;`, "probe.js:1:1"},
			{`module.exports = async () => 37;`, "default function"},
			{`export default () => ({requestID: morning.requestID})`, "$.requestID"},
		} {
			body, err := json.Marshal(map[string]any{"name": "execute", "args": map[string]string{"filename": "probe.js", "code": tc.code}})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+key.Key)
			req.Header.Set("Content-Type", "application/json")
			out := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(out, req)
			if out.Code != http.StatusBadRequest || !strings.Contains(out.Body.String(), tc.detail) || !strings.Contains(out.Body.String(), "export a default function returning JSON") {
				t.Fatalf("script failure: status=%d body=%s", out.Code, out.Body.String())
			}
			var envelope struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(out.Body.Bytes(), &envelope); err != nil || envelope.Code != "common.invalid_argument" {
				t.Fatalf("invalid argument code: %s %v", out.Body.String(), err)
			}
		}

	})
}
