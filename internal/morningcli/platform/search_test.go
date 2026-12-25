package platform

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkspaceSearchAndMessageSource(t *testing.T) {
	t.Parallel()
	var gotSource string
	var gotSearch struct {
		Query string   `json:"query"`
		Kinds []string `json:"kinds"`
		Path  string   `json:"path"`
		Limit int      `json:"limit"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case http.MethodPost + " /api/v1/workspace/search":
			if err := json.UnmarshalRead(r.Body, &gotSearch); err != nil {
				t.Errorf("decode search: %v", err)
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"kind":"document","title":"Doc","path":"/doc.md","reference":"morning://files/node_01","hits":[{"field":"body","terms":["needle"],"snippet":"a needle"}]}],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		case http.MethodGet + " /api/v1/channels/ch_1/sessions/s_1/messages":
			gotSource = r.URL.Query().Get("source")
			w.Header().Set("X-Morning-Source", "backup")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"channelID":"ch_1","items":[],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	client, err := New(srv.URL, "test-key")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(client.Close)

	searchPage, err := client.WorkspaceSearch(t.Context(), WorkspaceSearchOptions{
		Limit: 15,
		Query: "needle",
		Kinds: []string{"document"},
		Path:  "/doc.md",
	})
	if err != nil {
		t.Fatalf("WorkspaceSearch: %v", err)
	}
	if gotSearch.Query != "needle" || gotSearch.Path != "/doc.md" || gotSearch.Limit != 15 || len(searchPage.Items) != 1 {
		t.Fatalf("unexpected search call/result: req=%+v page=%+v", gotSearch, searchPage)
	}

	msgPage, err := client.Messages(t.Context(), "ch_1", "s_1", MessageOptions{
		Limit:   10,
		Source:  "backup",
		Keyword: "needle",
	})
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if gotSource != "backup" || !msgPage.FromBackup {
		t.Fatalf("unexpected message source: source=%q fromBackup=%v", gotSource, msgPage.FromBackup)
	}
}
