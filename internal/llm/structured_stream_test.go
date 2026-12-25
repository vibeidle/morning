package llm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestStructuredStreamStopsRepeatedMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		chunks  []string
		invalid bool
	}{
		{"whitespace_stall", []string{`{"summary":"done"`, strings.Repeat(" ", 2048), strings.Repeat("\n\t", 1024)}, true},
		{"string_whitespace", []string{`{"summary":"`, strings.Repeat(" ", 5000), `\"text\""}`}, false},
		{"formatted", []string{`{`, strings.Repeat(" ", 3000), `"summary":`, strings.Repeat(" ", 3000), `"done"}`}, false},
		{"multiple_values", []string{`{} {}`}, true},
		{"malformed", []string{`{"summary":]`}, true},
		{"duplicate", []string{`{"summary":"one",`, `"sum`, `mary":"one",`}, true},
		{"escaped_duplicate", []string{`{"summary":"one",`, `"sum\u006dary":`}, true},
		{"separate_objects", []string{`[{"summary":"one"},`, `{"summary":"one"}]`}, false},
		{"unicode_escape_chunks", []string{`{"summary":"\u4f`, `60\u597d"}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(stopped)
				w.Header().Set("Content-Type", "text/event-stream")
				for _, chunk := range tc.chunks {
					raw, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "delta": chunk})
					fmt.Fprintf(w, "data: %s\n\n", raw)
					w.(http.Flusher).Flush()
				}
				if tc.invalid {
					<-r.Context().Done()
					return
				}
				raw, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"id": "response1", "status": "completed", "output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": strings.Join(tc.chunks, "")}}}}}})
				fmt.Fprintf(w, "data: %s\n\n", raw)
			}))
			defer server.Close()
			waitCtx := testutil.Context(t)
			ctx, cancel := context.WithCancel(waitCtx)
			defer cancel()
			result, err := New(server.Client(), nil).Generate(ctx, Request{Model: testModel(server.URL), OutputSchema: jsontext.Value(`{}`)}, nil)
			if tc.invalid {
				if tc.name == "whitespace_stall" {
					if !errors.Is(err, ErrStructuredOutputStalled) || errors.Describe(err).Kind != errors.Upstream {
						t.Fatalf("stalled generation was not stopped: %v", err)
					}
				} else if tc.name == "malformed" || tc.name == "multiple_values" {
					if _, ok := errors.AsType[*jsontext.SyntacticError](err); !ok || !errors.Is(err, ErrOutputSchema) {
						t.Fatalf("lost syntax cause needed for output correction: %v", err)
					}
				} else if !errors.Is(err, ErrOutputSchema) || !errors.Is(err, jsontext.ErrDuplicateName) || !strings.Contains(err.Error(), "duplicate") {
					t.Fatalf("did not stop duplicate generation: %v", err)
				}
				if result.Status == "completed" || len(result.Message.Parts) == 0 || result.Text == "" {
					t.Fatal("aborted output lost or reported complete", result)
				}
			} else if err != nil || result.Text != strings.Join(tc.chunks, "") {
				t.Fatal("valid structured output rejected", result, err)
			}
			select {
			case <-stopped:
			case <-waitCtx.Done():
				t.Fatalf("stream handler did not stop: %v", waitCtx.Err())
			}
		})
	}
}

func TestStructuredStreamInterrupted(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"observer", "context", "request_timeout"} {
		t.Run(cause, func(t *testing.T) {
			stopped := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(stopped)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"{\\\"summary\\\":\"}\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer server.Close()
			waitCtx := testutil.Context(t)
			ctx, cancel := context.WithCancel(waitCtx)
			defer cancel()
			timeoutCtx, stopTimeout := context.WithCancelCause(ctx)
			defer stopTimeout(nil)
			ctx = timeoutCtx
			timeoutErr := errors.ErrUpstreamTimeout.Wrap(context.DeadlineExceeded, "Model request exceeded its 600-second time limit")
			observerErr := errors.ErrConflict.New("observer stopped")
			var wantErr error = observerErr
			if cause == "context" {
				wantErr = context.Canceled
			}
			if cause == "request_timeout" {
				wantErr = timeoutErr
			}
			result, err := New(server.Client(), nil).Generate(ctx, Request{Model: testModel(server.URL), OutputSchema: jsontext.Value(`{}`)}, func(event Event) error {
				if event.Type != "text_delta" {
					t.Fatalf("unexpected event: %s", event.Type)
				}
				if cause == "request_timeout" {
					stopTimeout(timeoutErr)
					return nil
				}
				if cause == "context" {
					cancel()
					return nil
				}
				return observerErr
			})
			if !errors.Is(err, wantErr) {
				t.Fatalf("interruption cause lost: %v", err)
			}
			if cause == "context" && errors.Describe(err).Kind != errors.Canceled {
				t.Fatalf("stream cancellation was reported as an upstream failure: %v", errors.Describe(err))
			}
			if cause == "request_timeout" && errors.Describe(err).Kind != errors.UpstreamTimeout {
				t.Fatal("lost request timeout classification", err)
			}
			if result.Status != "interrupted" || result.Text != `{"summary":` || len(result.Message.Parts) != 1 {
				t.Fatal("partial output lost or reported complete", result)
			}
			select {
			case <-stopped:
			case <-waitCtx.Done():
				t.Fatalf("stream handler did not stop: %v", waitCtx.Err())
			}
		})
	}
}

func TestStructuredStreamTerminalOnly(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"response1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"{\\\"summary\\\":\\\"done\\\"}\"}]}],\"usage\":{\"output_tokens\":5}}}\n\n")
	}))
	defer server.Close()
	waitCtx := testutil.Context(t)
	ctx, cancel := context.WithCancel(waitCtx)
	defer cancel()
	result, err := New(server.Client(), nil).Generate(ctx, Request{Model: testModel(server.URL), OutputSchema: jsontext.Value(`{}`)}, nil)
	if err != nil || result.ID != "response1" || result.Status != "completed" || result.Text != `{"summary":"done"}` || len(result.Message.Parts) != 1 || result.Usage == nil || result.Usage.Output != 5 {
		t.Fatal("terminal-only output lost or rejected", result, err)
	}
}
