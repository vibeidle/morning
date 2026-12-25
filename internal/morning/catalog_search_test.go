package morning

import (
	"encoding/json/v2"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestAssembledCatalogSearchRanking(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		for _, tc := range []struct {
			query string
			want  []string
			top   int
		}{
			{"read messages from channel", []string{"message.read"}, 5},
			{"contact lookup channel directory search", []string{"channel.directory", "directory.search"}, 5},
			{"table query rows", []string{"table.query"}, 5},
			{"message.read", []string{"message.read"}, 1},
		} {
			t.Run(tc.query, func(t *testing.T) {
				req := httptest.NewRequest("GET", "/api/v1/toolcatalog?q="+url.QueryEscape(tc.query), nil)
				req = req.WithContext(auth.LocalContext(req.Context()))
				response := httptest.NewRecorder()
				app.http.Handler().ServeHTTP(response, req)
				var envelope struct {
					Data model.ToolSearch `json:"data"`
				}
				if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &envelope) != nil {
					t.Fatalf("search: %d %s", response.Code, response.Body)
				}
				names := []string{}
				for _, item := range envelope.Data.Items[:min(tc.top, len(envelope.Data.Items))] {
					names = append(names, item.Name)
				}
				t.Logf("top %d: %v", tc.top, names)
				for _, want := range tc.want {
					if !slices.Contains(names, want) {
						t.Errorf("top %d = %v; missing %s", tc.top, names, want)
					}
				}
			})
		}
	})
}
