package morning

import (
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"uuid"

	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// TestDocEditThroughCall drives doc.edit through the public call endpoint and reads the document back.
func TestDocEditThroughCall(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		invoke := func(name, args string, status int) string {
			t.Helper()
			body := fmt.Sprintf(`{"name":%q,"args":%s}`, name, args)
			if status != 200 {
				req := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer test-admin-key")
				req.Header.Set("Content-Type", "application/json")
				out := httptest.NewRecorder()
				app.http.Handler().ServeHTTP(out, req)
				if out.Code != status {
					t.Fatalf("%s: status=%d want=%d body=%s", name, out.Code, status, out.Body)
				}
				return out.Body.String()
			}
			raw := apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/call", body, status)
			var response morninghttp.CallFunctionResp
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			return response.Output
		}
		type document struct {
			ETag    string `json:"etag"`
			Content string `json:"content"`
		}
		read := func() document {
			t.Helper()
			var out document
			if err := json.Unmarshal([]byte(invoke("doc.read", `{"path":"/data/edit.md"}`, 200)), &out); err != nil || out.ETag == "" {
				t.Fatalf("doc.read: %+v %v", out, err)
			}
			return out
		}
		invoke("doc.write", `{"path":"/data","mkdir":true}`, 200)
		invoke("doc.write", `{"path":"/data/edit.md","content":"alpha beta beta gamma"}`, 200)
		original := read()

		var edited struct {
			RequestID    string `json:"requestID"`
			Status       string `json:"status"`
			Path         string `json:"path"`
			ETag         string `json:"etag"`
			Replacements int    `json:"replacements"`
		}
		editArgs := func(requestID string) string {
			return fmt.Sprintf(`{"path":"/data/edit.md","ifMatch":%q,"requestID":%q,"edits":[{"oldText":"alpha","newText":"ALPHA"},{"oldText":"beta","newText":"B","replaceAll":true}]}`, original.ETag, requestID)
		}
		firstID := uuid.NewV7().String()
		out := invoke("doc.edit", editArgs(firstID), 200)
		if err := json.Unmarshal([]byte(out), &edited); err != nil {
			t.Fatal(out, err)
		}
		if edited.RequestID != firstID || edited.Status != "committed" || edited.Path != "/data/edit.md" || edited.Replacements != 3 || edited.ETag == "" || edited.ETag == original.ETag {
			t.Fatalf("doc.edit result = %s", out)
		}
		current := read()
		if current.Content != "ALPHA B B gamma" || current.ETag != edited.ETag {
			t.Fatalf("document after edit = %+v, want etag %s", current, edited.ETag)
		}
		if replay := invoke("doc.edit", editArgs(firstID), 200); replay != out {
			t.Fatalf("replaying the saved request = %s, want the original receipt %s", replay, out)
		}
		if body := invoke("doc.edit", editArgs(uuid.NewV7().String()), 409); !strings.Contains(body, "changed since ifMatch") {
			t.Fatalf("a new request with the old ifMatch: %s", body)
		}
		if body := invoke("doc.edit", strings.Replace(editArgs(firstID), `"newText":"ALPHA"`, `"newText":"OMEGA"`, 1), 409); !strings.Contains(body, "already identifies different parameters") {
			t.Fatalf("reusing the request ID with other edits: %s", body)
		}
		if after := read(); after != current {
			t.Fatalf("replays changed the document: %+v", after)
		}

		for _, tc := range []struct {
			name, args, message string
			status              int
		}{
			{"stale ifMatch", fmt.Sprintf(`{"path":"/data/edit.md","ifMatch":%q,"edits":[{"oldText":"gamma","newText":"G"}]}`, original.ETag), "changed since ifMatch", 409},
			{"missing text", `{"path":"/data/edit.md","edits":[{"oldText":"gamma","newText":"G"},{"oldText":"delta","newText":"D"}]}`, "Edit 2: oldText does not occur", 404},
			{"ambiguous text", `{"path":"/data/edit.md","edits":[{"oldText":"B","newText":"b"}]}`, "occurs 2 times", 400},
			{"missing document", `{"path":"/data/absent.md","edits":[{"oldText":"a","newText":"b"}]}`, "", 404},
		} {
			if body := invoke("doc.edit", tc.args, tc.status); !strings.Contains(body, tc.message) {
				t.Errorf("%s: %s", tc.name, body)
			}
		}
		if after := read(); after.Content != "ALPHA B B gamma" || after.ETag != edited.ETag {
			t.Fatalf("a refused edit changed the document: %+v", after)
		}
	})
}
