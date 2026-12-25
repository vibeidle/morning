package http

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestSessionsQueryFilterSingleParameter(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, target, filter string
		valid                bool
	}{
		{"omitted", "/api/v1/channels/c/sessions", "", true},
		{"empty-object", "/api/v1/channels/c/sessions?filter=%7B%7D", "{}", true},
		{"object", "/api/v1/channels/c/sessions?filter=%7B%22agent%22%3A%22codex%22%7D", `{"agent":"codex"}`, true},
		{"duplicate-equal", "/api/v1/channels/c/sessions?filter=%7B%7D&filter=%7B%7D", "", false},
		{"duplicate-empty", "/api/v1/channels/c/sessions?filter=&filter=%7B%7D", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Request = httptest.NewRequest(http.MethodGet, test.target, nil)
			query, ok := sessionsQuery(context)
			if ok != test.valid {
				t.Fatalf("valid=%v want %v status=%d", ok, test.valid, recorder.Code)
			}
			if !ok {
				if recorder.Code != http.StatusBadRequest {
					t.Fatalf("duplicate filter status %d", recorder.Code)
				}
				return
			}
			if query.Filter != test.filter {
				t.Fatalf("filter=%q want %q", query.Filter, test.filter)
			}
		})
	}
}

func TestSessionsQueryPagination(t *testing.T) {
	t.Parallel()
	cursor := strings.Repeat("é", 4096)
	for _, test := range []struct {
		name, query string
		valid       bool
	}{
		{"last limit", "limit=500", true},
		{"over limit", "limit=501", false},
		{"last cursor byte", "after=" + url.QueryEscape(cursor), true},
		{"extra cursor byte", "before=" + url.QueryEscape(cursor+"x"), false},
		{"both directions", "after=A&before=B", false},
		{"end after", "after=END", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(response)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/?"+test.query, nil)
			query, ok := sessionsQuery(ctx)
			if ok != test.valid || !ok && response.Code != http.StatusBadRequest || test.query == "limit=500" && query.Limit != 500 {
				t.Fatalf("accepted=%v limit=%d HTTP %d", ok, query.Limit, response.Code)
			}
		})
	}
}
