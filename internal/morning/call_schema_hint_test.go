package morning

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// TestRejectedWriteThroughCallShowsTargetSchema sends invalid skill.save and doc.edit calls through the Chat call
// wrapper and through morning.call inside execute: each failure reaches the model with its target's compact schema,
// the turn continues and nothing is saved.
func TestRejectedWriteThroughCallShowsTargetSchema(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection, func(c *conf.Config) { c.ModelProviders = nil })
		app.chat.SetTurnSidecar(nil)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		call := func(method, path, body string) jsontext.Value {
			t.Helper()
			return apiCall(t, server.URL, "test-admin-key", method, path, body, 200)
		}
		script := func(args string) string {
			code := fmt.Sprintf(`export default () => morning.call("skill.save", %s)`, args)
			raw, _ := json.Marshal(map[string]string{"filename": "edit.js", "code": code})
			return string(raw)
		}
		steps := []struct{ id, name, arguments, target string }{
			{"call_missing", "call", `{"name":"skill.save","args":{"op":"update","skillID":"house_rules"}}`, "skill.save"},
			{"script_missing", "execute", script(`{op: "update", skillID: "house_rules"}`), "skill.save"},
			{"script_unknown", "execute", script(`{op: "update", skillID: "absent_rules", content: "Rule version two."}`), "skill.save"},
			{"call_unknown", "call", `{"name":"skill.save","args":{"op":"update","skillID":"absent_rules","content":"Rule version two."}}`, "skill.save"},
			{"call_prepare_directory", "call", `{"name":"doc.write","args":{"path":"notes.md","content":"kept"}}`, ""},
			{"call_missing_document", "call", `{"name":"doc.edit","args":{"path":"absent.md","edits":[{"oldText":"a","newText":"b"}]}}`, "doc.edit"},
		}
		var mu sync.Mutex
		step := 0
		results := map[string]string{}
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			var request struct {
				Input []struct {
					Type   string `json:"type"`
					CallID string `json:"call_id"`
					Output string `json:"output"`
				} `json:"input"`
			}
			if err := json.Unmarshal(raw, &request); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			for _, item := range request.Input {
				if item.Type == "function_call_output" {
					results[item.CallID] = item.Output
				}
			}
			var output []any
			if step < len(steps) {
				s := steps[step]
				output = []any{map[string]any{"type": "function_call", "call_id": s.id, "name": s.name, "arguments": s.arguments}}
			} else {
				output = []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": "Done."}}}}
			}
			step++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if err := json.MarshalWrite(w, map[string]any{"id": "fixture", "status": "completed", "output": output}); err != nil {
				t.Error(err)
			}
		}))
		defer provider.Close()
		call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"fixture","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"fixture-model","contextWindow":64000,"streaming":false,"toolCalling":true}]}`, provider.URL))
		call("PUT", "/api/v1/settings", `{"defaultModelID":"fixture-model"}`)
		call("POST", "/api/v1/skills", `{"id":"house_rules","name":"House rules","content":"Rule version one."}`)

		expected := map[string]string{}
		for _, id := range []string{"skill.save", "doc.edit"} {
			var tool struct {
				InputSchema jsontext.Value `json:"inputSchema"`
			}
			if err := json.Unmarshal(call("GET", "/api/v1/tools/"+id, ""), &tool); err != nil {
				t.Fatal(err)
			}
			compact := agenttool.CompactSchema(tool.InputSchema)
			if compact == "" {
				t.Fatalf("%s has no compact schema", id)
			}
			expected[id] = "Expected input: " + compact + "."
		}

		execution, err := app.chat.Start(t.Context(), auth.LocalAdmin, model.SessionRef{}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Update the rules"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.chat.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, s := range steps {
			if s.target == "" {
				continue
			}
			if text := results[s.id]; !strings.Contains(text, expected[s.target]) {
				t.Errorf("%s: the model saw %q, want the target schema %q", s.id, text, expected[s.target])
			}
		}
		var skill struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(call("GET", "/api/v1/skills/house_rules", ""), &skill); err != nil || skill.Content != "Rule version one." {
			t.Fatalf("a rejected call changed the Skill: %+v %v", skill, err)
		}
		apiCall(t, server.URL, "test-admin-key", "GET", "/api/v1/skills/absent_rules", "", 404)
	})
}
