package morning

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/agent/tool"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestCredentialBoundary verifies HTTP tools refuse undeclared environment secrets before network IO,
// and model calls send only the key resolved for their provider.
// It runs serially because it sets MORNING_TEST_ALLOWED_SECRET, MORNING_TEST_BLOCKED_SECRET and MORNING_CREDENTIAL_REFS.
func TestCredentialBoundary(t *testing.T) {
	const allowedRef, blockedRef = "MORNING_TEST_ALLOWED_SECRET", "MORNING_TEST_BLOCKED_SECRET"
	t.Setenv(allowedRef, "allowed-test-secret")
	t.Setenv(blockedRef, "blocked-test-secret")
	t.Setenv("MORNING_CREDENTIAL_REFS", `["`+allowedRef+`"]`)
	cfg := loadConfig(t)
	credentials := credentialResolver(cfg.CredentialRefs)
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer allowed-test-secret" {
			t.Error("outbound request used an unexpected credential")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"response","status":"completed","output":[]}`))
	}))
	defer upstream.Close()
	for _, ref := range []string{blockedRef, allowedRef} {
		t.Run("tool/"+ref, func(t *testing.T) {
			before := calls.Load()
			resolved, err := tool.ResolveHTTP("test", "test", "test", tool.HTTPToolConfig{URL: upstream.URL, Method: "POST", CredentialRef: ref, InputSchema: jsontext.Value(`{"type":"object"}`)})
			if err == nil {
				_, err = (&tool.HTTP{Credentials: credentials}).Execute(t.Context(), resolved, jsontext.Value(`{}`))
			}
			if ref == blockedRef {
				if !errors.Is(err, errors.ErrPermissionDenied) || calls.Load() != before {
					t.Fatalf("undeclared credential reached network or returned wrong error: %v", err)
				}
			} else if err != nil || calls.Load() != before+1 {
				t.Fatalf("declared credential did not make one successful request: %v", err)
			}
		})
	}
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()

		requests := make(chan string, 4)
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests <- r.URL.Path + " " + r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"response","status":"completed","output":[]}`)
		}))
		defer provider.Close()
		for _, id := range []string{"alpha", "beta"} {
			body := fmt.Sprintf(`{"id":%q,"preset":"custom-responses","baseURL":%q,"apiKey":%q,"models":[{"modelID":"test","kind":"llm","contextWindow":8192}]}`, id, provider.URL+"/"+id, id+"-provider-secret")
			apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/modelproviders", body, 200)
		}
		for _, id := range []string{"alpha", "beta", "alpha"} {
			raw := apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/model-check", fmt.Sprintf(`{"modelID":"test","providerID":%q}`, id), 200)
			var checked morninghttp.ModelCheckResp
			if err := json.Unmarshal(raw, &checked); err != nil || !checked.Success || checked.ProviderID != id {
				t.Fatalf("provider check = %+v, %v", checked, err)
			}
			select {
			case got := <-requests:
				if want := "/" + id + "/responses Bearer " + id + "-provider-secret"; got != want {
					t.Fatalf("provider request = %q, want %q", got, want)
				}
			default:
				t.Fatal("model check did not reach provider")
			}
		}
		if len(requests) != 0 {
			t.Fatal("model check made extra provider requests")
		}
	})
	if _, err := credentialResolver(nil)(t.Context(), allowedRef); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("empty deployment list allowed a credential: %v", err)
	}
}
