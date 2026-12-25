package morning

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestToolSurfaceModelBytes measures actual Responses request bodies for two fixed operations.
// Fixture responses drive the declared discovery path; no live model or credentials are used.
func TestToolSurfaceModelBytes(t *testing.T) {
	t.Parallel()
	cfg := loadConfig(t)
	cfg.ModelProviders = nil
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	var mu sync.Mutex
	var operation string
	var arguments jsontext.Value
	var phase, definitions, instructions, requests, inputBytes int
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		var request struct {
			Tools        jsontext.Value `json:"tools"`
			Instructions string         `json:"instructions"`
			Input        []struct {
				Type   string `json:"type"`
				Output string `json:"output"`
			} `json:"input"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		requests++
		inputBytes += len(raw)
		if phase == 0 {
			definitions = len(request.Tools)
			instructions = len(request.Instructions)
		}
		discovery := strings.Contains(string(request.Tools), `"name":"search"`)
		var output any
		name, args := operation, arguments
		if discovery && phase == 0 {
			name = "search"
			args, err = json.Marshal(map[string]string{"q": operation})
		}
		if discovery && phase == 1 {
			name = "call"
			args, err = json.Marshal(map[string]any{"name": operation, "args": arguments})
		}
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		if !discovery && phase == 0 || discovery && phase < 2 {
			output = []any{map[string]any{"type": "function_call", "id": "item", "call_id": "call_fixture", "name": name, "arguments": string(args), "status": "completed"}}
		} else {
			var actual struct {
				Content string `json:"content"`
			}
			last := request.Input[len(request.Input)-1]
			want := "Preserve exact receipts."
			if operation == "skill.save" {
				want = "Keep exact receipts."
			}
			if last.Type != "function_call_output" || json.Unmarshal([]byte(last.Output), &actual) != nil || actual.Content != want {
				t.Errorf("actual target result missing: %+v", last)
			}
			output = []any{map[string]any{"type": "message", "id": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "Completed fixture operation."}}}}
		}
		phase++
		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, map[string]any{"id": "response", "status": "completed", "output": output}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(provider.Close)
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	app.chat.SetTurnSidecar(nil)
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(app.http.Handler())
	t.Cleanup(server.Close)
	providerBody, err := json.Marshal(map[string]any{"id": "fixture", "preset": "custom-responses", "baseURL": provider.URL, "models": []any{map[string]any{"modelID": "fixture-model", "contextWindow": 128000, "streaming": false, "toolCalling": true}}})
	if err != nil {
		t.Fatal(err)
	}
	apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/modelproviders", string(providerBody), 200)
	apiCall(t, server.URL, "test-admin-key", "PUT", "/api/v1/settings", `{"defaultModelID":"fixture-model"}`, 200)
	apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/skills", `{"id":"read_fixture","name":"Read fixture","content":"Preserve exact receipts."}`, 200)
	for _, arm := range []string{"frozen"} {
		for _, task := range []struct {
			name, prompt string
			args         jsontext.Value
		}{
			{"skill.list", "Read the method read_fixture.", jsontext.Value(`{"skillID":"read_fixture"}`)},
			{"skill.save", "Create method write_fixture named Write fixture with content Keep exact receipts.", jsontext.Value(`{"op":"create","skillID":"write_fixture","name":"Write fixture","content":"Keep exact receipts."}`)},
		} {
			mu.Lock()
			operation, arguments, phase, definitions, requests, inputBytes = task.name, task.args, 0, 0, 0, 0
			mu.Unlock()
			execution, err := app.chat.Start(t.Context(), auth.LocalAdmin, model.SessionRef{}, model.OutboxContentItem{Type: base.MessageTypeText, Content: task.prompt}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := app.chat.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			if requests != 3 || definitions == 0 || definitions > 1700 {
				t.Errorf("task %s: requests=%d definition_bytes=%d, want 3 requests through search and call within 1700 bytes", task.name, requests, definitions)
			}
			t.Logf("arm=%s task=%s definition_bytes=%d instruction_bytes=%d actual_model_input_bytes=%d requests=%d", arm, task.name, definitions, instructions, inputBytes, requests)
			mu.Unlock()
		}
		apiCall(t, server.URL, "test-admin-key", "GET", "/api/v1/skills/write_fixture", "", 200)
		apiCall(t, server.URL, "test-admin-key", "DELETE", "/api/v1/skills/write_fixture", "", 200)
	}
}
