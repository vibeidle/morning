package morning

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// callAsLocalAdmin sends one call through the public call endpoint, the same Catalog.Call path the management Chat uses,
// and returns the whole response body so outputs and error messages are both inspected.
func callAsLocalAdmin(t *testing.T, app *Service, name, args string) (string, int) {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(fmt.Sprintf(`{"name":%q,"args":%s}`, name, args)))
	req = req.WithContext(auth.LocalContext(req.Context()))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.http.Handler().ServeHTTP(rec, req)
	return rec.Body.String(), rec.Code
}

// succeed calls a tool that must succeed and returns its serialized output.
func succeed(t *testing.T, app *Service, name, args string) string {
	t.Helper()
	body, status := callAsLocalAdmin(t, app, name, args)
	return toolOutput(t, name+" "+args, body, status)
}

func toolOutput(t *testing.T, name, body string, status int) string {
	t.Helper()
	var envelope struct {
		Data struct {
			Output string `json:"output"`
		} `json:"data"`
	}
	if status != 200 || json.Unmarshal([]byte(body), &envelope) != nil || envelope.Data.Output == "" {
		t.Fatalf("%s: status=%d body=%s", name, status, body)
	}
	return envelope.Data.Output
}

// TestSecretToolOutputsNeverCarryRawCredentials calls the credential-bearing management tools with synthetic secrets and
// checks every serialized result the model would see: raw API keys, provider keys and storage secrets never appear.
func TestSecretToolOutputsNeverCarryRawCredentials(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		ctx := t.Context()
		refuse := func(name, body, secret string) {
			t.Helper()
			if strings.Contains(body, secret) {
				t.Errorf("%s returned the raw credential %q: %s", name, secret, body)
			}
		}

		t.Run("apikey", func(t *testing.T) {
			type keyView struct {
				ID     base.APIKeyID `json:"id"`
				Prefix string        `json:"prefix"`
			}
			created := succeed(t, app, "apikey.manage", `{"op":"create","name":"Fixture key","allChannels":true,"allChannelsReadOnly":true}`)
			var view keyView
			if err := json.Unmarshal([]byte(created), &view); err != nil || view.ID == "" {
				t.Fatalf("apikey.manage create = %s (%v)", created, err)
			}
			check := func(name, body string, raw string) {
				t.Helper()
				if len(raw) <= 7 {
					t.Fatalf("generated key %q is too short to tell a prefix from the key", raw)
				}
				refuse(name, body, raw)
			}
			stored, err := app.keys.Get(ctx, view.ID)
			if err != nil {
				t.Fatal(err)
			}
			check("apikey.manage create", created, stored.Key)
			if len(view.Prefix) > 7 || !strings.HasPrefix(stored.Key, view.Prefix) {
				t.Errorf("create prefix %q is not a short prefix of the key", view.Prefix)
			}

			rotated := succeed(t, app, "apikey.manage", `{"op":"rotate","keyID":"`+string(view.ID)+`"}`)
			current, err := app.keys.Get(ctx, view.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Key == stored.Key {
				t.Fatal("rotate kept the old raw key")
			}
			check("apikey.manage rotate", rotated, current.Key)
			check("apikey.manage rotate", rotated, stored.Key)
			if err := json.Unmarshal([]byte(rotated), &view); err != nil || len(view.Prefix) > 7 || !strings.HasPrefix(current.Key, view.Prefix) {
				t.Errorf("rotate prefix %q is not a short prefix of the new key (%v)", view.Prefix, err)
			}

			one := succeed(t, app, "apikey.list", `{"keyID":"`+string(view.ID)+`"}`)
			check("apikey.list one", one, current.Key)
			listed := succeed(t, app, "apikey.list", `{}`)
			check("apikey.list", listed, current.Key)
			if !strings.Contains(listed, string(view.ID)) {
				t.Fatalf("apikey.list did not include the fixture key: %s", listed)
			}
		})

		t.Run("model provider", func(t *testing.T) {
			secret := "sk-fixture-provider-SENTINEL-7c1e9a0b-only-in-storage"
			succeed(t, app, "model.provider", `{"op":"create","id":"fixture-llm","preset":"openai","name":"Fixture LLM","models":[{"modelID":"fixture-model"}]}`)
			req := httptest.NewRequest("PUT", "/api/v1/modelproviders/fixture-llm", strings.NewReader(`{"apiKey":"`+secret+`"}`))
			req = req.WithContext(auth.LocalContext(req.Context()))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatalf("store provider key: %d %s", rec.Code, rec.Body)
			}
			core := "provider-SENTINEL-7c1e9a0b"
			for _, call := range []struct{ name, args string }{
				{"model.provider", `{"op":"update","id":"fixture-llm","name":"Fixture LLM renamed"}`},
				{"model.list", `{"kind":"providers"}`},
				{"model.list", `{}`},
				{"model.list", `{"kind":"model","modelID":"fixture-model"}`},
			} {
				body, status := callAsLocalAdmin(t, app, call.name, call.args)
				out := toolOutput(t, call.name, body, status)
				refuse(call.name+" "+call.args, body, secret)
				refuse(call.name+" "+call.args, body, core)
				if call.args == `{"kind":"providers"}` && !strings.Contains(out, `"apiKey":"sk-f`) {
					t.Errorf("model.list providers lost the configured key mask: %s", out)
				}
			}
		})

		t.Run("storage", func(t *testing.T) {
			secret, session := "fixture-storage-SECRET-4d2b8e61-never-echoed", "fixture-storage-SESSION-93a7c5f0-never-echoed"
			unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
			defer unavailable.Close()
			config := fmt.Sprintf(`{"bucket_name":"fixture-bucket","region":"us-east-1","endpoint":%q,"access_key":"AKFIXTURE","secret_key":%q,"session":%q,"use_path_style":true}`, unavailable.URL, secret, session)
			created := succeed(t, app, "storage.manage", `{"op":"create","storageID":"fixture-s3","type":"s3","name":"Fixture S3","config":`+config+`}`)
			var view struct {
				Config map[string]any `json:"config"`
			}
			if err := json.Unmarshal([]byte(created), &view); err != nil || view.Config["secret_key"] == nil {
				t.Fatalf("storage.manage create = %s (%v)", created, err)
			}
			view.Config["bucket_name"] = "fixture-bucket-2"
			masked, err := json.Marshal(view.Config)
			if err != nil {
				t.Fatal(err)
			}
			calls := []struct {
				name, args string
				ok         bool
			}{
				{"storage.manage", `{"op":"create","storageID":"fixture-s3","type":"s3","name":"Fixture S3","config":` + config + `}`, false},
				{"storage.manage", `{"op":"update","storageID":"fixture-s3","type":"s3","name":"Fixture S3","config":` + string(masked) + `}`, true},
				{"storage.manage", `{"op":"test","storageID":"fixture-s3"}`, true},
				{"storage.manage", `{"op":"set_default","storageID":"fixture-s3"}`, false},
				{"storage.list", `{}`, true},
				{"storage.list", `{"storageID":"fixture-s3"}`, true},
			}
			refuse("storage.manage create", created, secret)
			refuse("storage.manage create", created, session)
			for _, call := range calls {
				body, status := callAsLocalAdmin(t, app, call.name, call.args)
				if call.ok {
					toolOutput(t, call.name+" "+call.args, body, status)
				} else if status == 200 {
					t.Fatalf("%s %s unexpectedly succeeded: %s", call.name, call.args, body)
				}
				refuse(call.name+" "+call.args, body, secret)
				refuse(call.name+" "+call.args, body, session)
			}
			row, err := db.New(app.database).Storage(ctx, "fixture-s3")
			if err != nil {
				t.Fatal(err)
			}
			saved, err := row.Config.Decode[map[string]any]()
			if err != nil {
				t.Fatal(err)
			}
			if saved["secret_key"] != secret || saved["bucket_name"] != "fixture-bucket-2" {
				t.Fatalf("masked update did not keep the saved secret: %v", saved)
			}
		})
	})
}
