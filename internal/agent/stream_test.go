package agent_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
)

// TestCallsStreamByModelCapability checks that both structured and ordinary background calls select streaming by model capability; Agent does not configure it separately.
func TestCallsStreamByModelCapability(t *testing.T) {
	t.Parallel()
	const schema = `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`
	for _, structured := range []bool{false, true} {
		for _, supported := range []bool{false, true} {
			t.Run(fmt.Sprintf("structured=%v/streaming=%v", structured, supported), func(t *testing.T) {
				var sent *bool
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						Stream bool `json:"stream"`
					}
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Error(err)
					}
					sent = &body.Stream
					text := "report text"
					if structured {
						text = `{"ok":true}`
					}
					done, _ := json.Marshal(map[string]any{"id": "r", "status": "completed", "output": []any{map[string]any{"type": "message", "content": []any{map[string]string{"type": "output_text", "text": text}}}}})
					if body.Stream {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", done)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(done)
				}))
				defer server.Close()
				req := llm.Request{Model: llm.ResolvedModel{Protocol: llm.ProtocolResponses, BaseURL: server.URL, ForwardID: "m", SchemaMode: "native", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 8192, Streaming: supported}}}
				if structured {
					req.OutputSchema = jsontext.Value(schema)
				}
				_, err := agent.New(llm.New(server.Client(), nil), nil).Run(t.Context(), agent.Request{Model: req, MaxSteps: 1, TimeoutSeconds: 5}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if sent == nil || *sent != supported {
					t.Fatalf("request stream flag = %v, want %v", sent, supported)
				}
			})
		}
	}
}

// TestDroppedNullsPassOriginalSchema checks that optional nulls added by the model after strict nullability conversion are removed at the shared output boundary so the result passes the original schema.
func TestDroppedNullsPassOriginalSchema(t *testing.T) {
	t.Parallel()
	const schema = `{"type":"object","required":["items"],"additionalProperties":false,"$defs":{"note":{"type":"object","required":["text"],"additionalProperties":false,"properties":{"text":{"type":"string"},"at":{"type":"string","format":"date-time"}}}},"properties":{"items":{"type":"array","items":{"$ref":"#/$defs/note"}},"topic":{"type":"string","maxLength":10},"keep":{"type":["string","null"]}}}`
	const answer = `{"items":[{"text":"a","at":null},{"text":"b","at":"2026-10-21T09:00:00Z"}],"topic":null,"keep":null}`
	compiled, err := tool.CompileSchema(jsontext.Value(schema))
	if err != nil {
		t.Fatal(err)
	}
	if tool.ValidateJSON(compiled, jsontext.Value(answer)) == nil {
		t.Fatal("strict answer with optional nulls should fail the original schema")
	}
	got := llm.DropOptionalNulls(jsontext.Value(schema), answer)
	if err := tool.ValidateJSON(compiled, jsontext.Value(got)); err != nil {
		t.Fatalf("dropped output fails original schema: %v (%s)", err, got)
	}
	if want := `{"items":[{"text":"a"},{"text":"b","at":"2026-10-21T09:00:00Z"}],"keep":null}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
