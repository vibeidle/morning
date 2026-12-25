package morning

import (
	"encoding/json/v2"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/conf"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestEnvironmentKeyReturnsAfterRestart(t *testing.T) {
	databasetest.Serial("changes process environment: MORNING_HOME and MORNING_ADMIN_KEY")
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		t.Setenv("MORNING_HOME", t.TempDir())
		const key = "sk-synthetic-environment"
		for _, stage := range []struct{ name, override string }{{"managed", key}, {"unmanaged", ""}, {"managed_again", key}} {
			if !t.Run(stage.name, func(t *testing.T) {
				t.Setenv("MORNING_ADMIN_KEY", stage.override)
				if stage.override == "" {
					if err := os.Unsetenv("MORNING_ADMIN_KEY"); err != nil {
						t.Fatal(err)
					}
				}
				cfg, err := confm.Load[conf.Config]()
				if err != nil {
					t.Fatal(err)
				}
				cfg.HTTP.Addr = "127.0.0.1:0"
				cfg.JWT.PrivateKey = accounttest.JWT(t).PrivateKey
				cfg.Database.Backend = string(connection.Backend)
				cfg.Database.SQLitePath = connection.SQLite.Path
				cfg.Database.PostgresDSN = connection.Postgres.DSN
				logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
				if err != nil {
					t.Fatal(err)
				}
				defer logs.Close()
				app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
				if err != nil {
					t.Fatalf("restart with environment key %s must succeed: %v", stage.name, err)
				}
				defer func() {
					if err := app.Close(); err != nil {
						t.Error(err)
					}
				}()
				server := httptest.NewServer(app.http.Handler())
				defer server.Close()
				var principal morninghttp.PrincipalResp
				raw := apiCall(t, server.URL, "", "POST", "/api/v1/login", `{"key":"`+key+`"}`, 200)
				if err := json.Unmarshal(raw, &principal); err != nil {
					t.Fatal(err)
				}
				if !principal.Admin || principal.Kind != "apikey" {
					t.Fatalf("environment key cannot sign in as admin: %+v", principal)
				}
				var list morninghttp.APIKeysResp
				raw = apiCall(t, server.URL, key, "GET", "/api/v1/apikeys", "", 200)
				if err := json.Unmarshal(raw, &list); err != nil {
					t.Fatal(err)
				}
				if len(list.Items) != 1 || list.Total != 1 {
					t.Fatalf("unexpected default or duplicate key: %+v", list)
				}
				item := list.Items[0]
				if item.Key != key || !item.Admin || item.ReadOnly != (stage.override != "") || item.Name == "default" {
					t.Fatalf("unexpected environment key: %+v", item)
				}
				root := "/api/v1/apikeys/" + item.ID
				if stage.override == "" {
					apiCall(t, server.URL, key, "PUT", root, `{"name":"Retained admin"}`, 200)
				} else {
					apiCall(t, server.URL, key, "PUT", root, `{"name":"Must not change"}`, 409)
					apiCall(t, server.URL, key, "PUT", root+"/key", `{"key":""}`, 409)
					apiCall(t, server.URL, key, "DELETE", root, "", 409)
				}
			}) {
				return
			}
		}
	})
}
