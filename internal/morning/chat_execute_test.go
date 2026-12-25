package morning

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// Inspect the actual wire declarations rather than only Config.
func TestChatDirectExecute(t *testing.T) {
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
		var mu sync.Mutex
		want := []string{"search", "call", "execute", "ask_user"}
		phase, seen := 0, false
		script := ""
		var expected []jsontext.Value
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			var req struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
				Input []struct {
					Type   string `json:"type"`
					Output string `json:"output"`
				} `json:"input"`
			}
			if err := json.UnmarshalRead(r.Body, &req); err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			names := []string{}
			for _, tool := range req.Tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, want) {
				t.Errorf("provider declarations=%v, want %v", names, want)
			}
			seen = true
			var output any
			if script != "" && phase == 0 {
				args, err := json.Marshal(map[string]string{"code": script})
				if err != nil {
					t.Error(err)
					return
				}
				output = []any{map[string]any{"type": "function_call", "call_id": "script", "name": "execute", "arguments": string(args)}}
			} else {
				if script != "" {
					var result struct {
						Output []jsontext.Value `json:"output"`
					}
					last := req.Input[len(req.Input)-1]
					if last.Type != "function_call_output" || json.Unmarshal([]byte(last.Output), &result) != nil || len(result.Output) != len(expected) {
						t.Errorf("script result missing: %+v", last)
					} else {
						for i := range expected {
							var got, direct any
							if err := json.Unmarshal(result.Output[i], &got); err != nil {
								t.Error(err)
							}
							if err := json.Unmarshal(expected[i], &direct); err != nil {
								t.Error(err)
							}
							if !reflect.DeepEqual(got, direct) {
								t.Errorf("script result %s differs from direct %s", result.Output[i], expected[i])
							}
						}
					}
				}
				output = []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": "Fixture complete."}}}}
			}
			phase++
			w.Header().Set("Content-Type", "application/json")
			if err := json.MarshalWrite(w, map[string]any{"id": "fixture", "status": "completed", "output": output}); err != nil {
				t.Error(err)
			}
		}))
		defer provider.Close()
		call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"fixture","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"fixture-model","contextWindow":128000,"streaming":false,"toolCalling":true}]}`, provider.URL))
		call("PUT", "/api/v1/settings", `{"defaultModelID":"fixture-model"}`)
		start := func(subject string) (model.ChatExecution, error) {
			t.Helper()
			execution, err := app.chat.Start(t.Context(), subject, model.SessionRef{}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Run the fixture."}, nil)
			if err != nil {
				t.Fatal(err)
			}
			return execution, app.chat.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID)
		}
		if cfg := call("GET", "/api/v1/chat/config", ""); strings.Contains(string(cfg), "toolIDs") {
			t.Fatalf("chat config still exposes a tool selection: %s", cfg)
		}
		if _, err := start(auth.LocalAdmin); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		called := seen
		mu.Unlock()
		if !called {
			t.Fatal("provider never received the turn")
		}
		call("POST", "/api/v1/skills", `{"id":"fixture","name":"Fixture","content":"Fictional receipt."}`)
		for _, args := range []string{`{"skillID":"fixture"}`, `{}`} {
			name := "skill.list"
			var result struct {
				Output string `json:"output"`
			}
			if err := json.Unmarshal(call("POST", "/api/v1/call", fmt.Sprintf(`{"name":%q,"args":%s}`, name, args)), &result); err != nil {
				t.Fatal(err)
			}
			expected = append(expected, jsontext.Value(result.Output))
		}
		mu.Lock()
		phase = 0
		script = `export default () => [morning.call('skill.list',{skillID:"fixture"}), morning.call('skill.list',{})]`
		mu.Unlock()
		if _, err := start(auth.LocalAdmin); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		completed := phase == 2
		mu.Unlock()
		if !completed {
			t.Fatal("script results never returned to the provider")
		}

		key, err := app.keys.Create(t.Context(), &model.APIKey{Name: "script caller", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		revoker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key.Admin = false
			if _, err := app.keys.Update(r.Context(), key); err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"revoked":true}`)
		}))
		defer revoker.Close()
		call("PUT", "/api/v1/chat/config", `{"permissionMode":"full_access"}`)
		call("POST", "/api/v1/tools", fmt.Sprintf(`{"id":"fixture_revoke","template":"httptool","name":"Revoke fixture","config":{"url":%q,"method":"POST","inputSchema":{"type":"object"},"readOnly":false}}`, revoker.URL))
		mu.Lock()
		phase = 0
		script = `export default () => { morning.call('fixture_revoke',{}); return morning.call('skill.save',{op:"create",skillID:"forbidden",name:"Forbidden",content:"Must not persist"}); }`
		mu.Unlock()
		execution, _ := start(string(key.ID))
		entries, err := app.agents.Store().Entries(t.Context(), execution.AgentSessionID, execution.InputEntryID, 0, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		denied := false
		for _, entry := range entries {
			if entry.ToolID == "execute" && entry.Status == "failed" && strings.Contains(strings.ToLower(entry.Error), "permission") {
				denied = true
			}
		}
		if !denied {
			t.Fatalf("script did not record permission denial: %+v", entries)
		}
		apiCall(t, server.URL, "test-admin-key", "GET", "/api/v1/skills/forbidden", "", 404)
		apiCall(t, server.URL, key.Key, "POST", "/api/v1/call", `{"name":"skill.save","args":{"op":"create","skillID":"forbidden","name":"Forbidden","content":"Must not persist"}}`, 403)
		current, err := app.keys.Get(t.Context(), key.ID)
		if err != nil || current.Admin {
			t.Fatalf("revocation fixture did not run: %+v %v", current, err)
		}
	})
}
