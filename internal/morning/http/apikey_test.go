package http

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestAPIKeyStatusAndExpiredAtContract(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newAccountFixture(t, store, "http://127.0.0.1:8080", nil)
		call := func(method, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+f.adminKey)
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			f.api.Handler().ServeHTTP(w, req)
			return w
		}

		w := call(http.MethodPost, "/api/v1/apikeys", `{"name":"default-status"}`)
		if w.Code != http.StatusCreated {
			t.Fatalf("POST default status = %d: %s", w.Code, w.Body.String())
		}
		var created struct {
			Data APIKeyResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if created.Data.Status != model.APIKeyStatusActive {
			t.Fatalf("default status = %d, want %d", created.Data.Status, model.APIKeyStatusActive)
		}
		if strings.Contains(w.Body.String(), "expiredAt") {
			t.Fatalf("response still contains expiredAt: %s", w.Body.String())
		}

		w = call(http.MethodPost, "/api/v1/apikeys", `{"name":"disabled-create","status":2}`)
		if w.Code != http.StatusCreated {
			t.Fatalf("POST status=2 = %d: %s", w.Code, w.Body.String())
		}

		for _, body := range []string{
			`{"name":"bad0","status":0}`,
			`{"name":"bad4","status":4}`,
			`{"name":"bad5","status":5}`,
			`{"name":"badExp","expiredAt":null}`,
		} {
			if w := call(http.MethodPost, "/api/v1/apikeys", body); w.Code != http.StatusBadRequest {
				t.Fatalf("POST %s = %d, want 400: %s", body, w.Code, w.Body.String())
			}
		}

		if w := call(http.MethodPut, "/api/v1/apikeys/"+created.Data.ID, `{"status":2}`); w.Code != http.StatusOK {
			t.Fatalf("PUT status=2 = %d: %s", w.Code, w.Body.String())
		}
		if w := call(http.MethodPut, "/api/v1/apikeys/"+created.Data.ID, `{"status":1}`); w.Code != http.StatusOK {
			t.Fatalf("PUT status=1 = %d: %s", w.Code, w.Body.String())
		}
		for _, body := range []string{
			`{"status":0}`,
			`{"status":4}`,
			`{"status":5}`,
			`{"expiredAt":null}`,
		} {
			if w := call(http.MethodPut, "/api/v1/apikeys/"+created.Data.ID, body); w.Code != http.StatusBadRequest {
				t.Fatalf("PUT %s = %d, want 400: %s", body, w.Code, w.Body.String())
			}
		}

		for _, query := range []string{"status=1", "status=2"} {
			if w := call(http.MethodGet, "/api/v1/apikeys?"+query, ""); w.Code != http.StatusOK {
				t.Fatalf("GET ?%s = %d, want 200: %s", query, w.Code, w.Body.String())
			}
		}
		for _, query := range []string{"status=0", "status=4", "status=5"} {
			if w := call(http.MethodGet, "/api/v1/apikeys?"+query, ""); w.Code != http.StatusBadRequest {
				t.Fatalf("GET ?%s = %d, want 400: %s", query, w.Code, w.Body.String())
			}
		}
	})
}

func TestAPIKeyLegacyStatusHTTPRejected(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newAccountFixture(t, store, "http://127.0.0.1:8080", nil)
		key, err := f.keys.Create(t.Context(), &model.APIKey{Name: "legacy-http"})
		if err != nil {
			t.Fatal(err)
		}
		callMe := func(rawKey string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/me", nil)
			req.Header.Set("Authorization", "Bearer "+rawKey)
			w := httptest.NewRecorder()
			f.api.Handler().ServeHTTP(w, req)
			return w
		}

		if w := callMe(key.Key); w.Code != http.StatusOK {
			t.Fatalf("active key GET /api/v1/me = %d, want 200: %s", w.Code, w.Body.String())
		}
		for _, st := range []int{0, model.APIKeyStatusDisabled, 4, 5} {
			if err := store.UpdateAPIKeyFields(t.Context(), key.ID, map[string]any{"status": st}); err != nil {
				t.Fatalf("UpdateAPIKeyFields(status=%d): %v", st, err)
			}
			if w := callMe(key.Key); w.Code != http.StatusUnauthorized {
				t.Fatalf("legacy status=%d GET /api/v1/me = %d, want 401: %s", st, w.Code, w.Body.String())
			}
		}
		if err := store.UpdateAPIKeyFields(t.Context(), key.ID, map[string]any{"status": model.APIKeyStatusActive}); err != nil {
			t.Fatalf("restore active status: %v", err)
		}
		if w := callMe(key.Key); w.Code != http.StatusOK {
			t.Fatalf("restored active key GET /api/v1/me = %d, want 200: %s", w.Code, w.Body.String())
		}
	})
}
