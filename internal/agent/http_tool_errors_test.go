package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/errors"
)

type bodyCancelTransport struct {
	http.RoundTripper
	cancel context.CancelFunc
}

func (tr bodyCancelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := tr.RoundTripper.RoundTrip(req)
	if err == nil && req.URL.Path == "/failure" {
		resp.Body = bodyCancelReader{ReadCloser: resp.Body, cancel: tr.cancel}
	}
	return resp, err
}

type bodyCancelReader struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (r bodyCancelReader) Read(p []byte) (int, error) {
	r.cancel()
	return r.ReadCloser.Read(p)
}

// TestHTTPBodyFailuresInToolTurn cancels during the body read so the headers alone cannot establish success.
func TestHTTPBodyFailuresInToolTurn(t *testing.T) {
	for _, scenario := range []string{"interrupted", "oversized", "canceled"} {
		for _, readOnly := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/readOnly=%v", scenario, readOnly), func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				recoverable := scenario != "canceled"
				var mu sync.Mutex
				var requests []string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					requests = append(requests, r.URL.Path)
					mu.Unlock()
					if r.URL.Path == "/failure" {
						if scenario == "oversized" {
							_, _ = io.WriteString(w, strings.Repeat("x", (16<<20)+1))
							return
						}
						w.Header().Set("Content-Length", "100")
						_, _ = io.WriteString(w, "private partial response")
						if scenario == "canceled" {
							w.(http.Flusher).Flush()
							<-r.Context().Done()
						}
						return
					}
					_, _ = io.WriteString(w, "completed")
				}))
				defer server.Close()
				req := request("perform HTTP calls", "")
				for _, id := range []string{"first", "failure", "last"} {
					method := http.MethodGet
					if id == "failure" && !readOnly {
						method = http.MethodPost
					}
					selected, err := tool.ResolveHTTP(id, id, "", tool.HTTPToolConfig{
						URL: server.URL + "/" + id, Method: method, ReadOnly: id != "failure" || readOnly,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					})
					if err != nil {
						t.Fatal(err)
					}
					req.Tools = append(req.Tools, selected)
				}
				model := generateFunc(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if len(r.Messages) == 1 {
						return callsResponse(
							llm.ToolCall{ID: "before", Name: "first", Arguments: jsontext.Value(`{}`)},
							llm.ToolCall{ID: "broken", Name: "failure", Arguments: jsontext.Value(`{}`)},
							llm.ToolCall{ID: "after", Name: "last", Arguments: jsontext.Value(`{}`)},
						), nil
					}
					if !recoverable {
						t.Error("fatal failure reached a continuation model request")
					}
					if len(r.Messages) != 5 {
						t.Fatalf("missing tool results: %+v", r.Messages)
					}
					msg := r.Messages[3]
					wantError := "HTTP tool response body read failed"
					if scenario == "oversized" {
						wantError = "HTTP tool result exceeds 16 MiB; use a paginated endpoint"
					}
					if msg.Role != llm.RoleTool || msg.ToolCallID != "broken" || !msg.IsError || !strings.Contains(msg.Text(), wantError) {
						t.Fatalf("model did not receive the correlated actionable error: %+v", msg)
					}
					if !readOnly && !strings.HasPrefix(msg.Text(), "Note: this tool failed after execution started and side effects may have occurred;") {
						t.Fatalf("write HTTP failure missing prepended warning: %q", msg.Text())
					}
					if strings.Contains(msg.Text(), "private partial response") || strings.Contains(msg.Text(), "unexpected EOF") {
						t.Errorf("raw upstream response leaked: %q", msg.Text())
					}
					return response("answered after HTTP failure"), nil
				})
				projected := map[string]agent.ToolProjection{}
				req.Hooks.ToolResult = func(_ context.Context, p agent.ToolProjection) { projected[p.ProviderCallID] = p }
				client := server.Client()
				if scenario == "canceled" {
					client.Transport = bodyCancelTransport{RoundTripper: client.Transport, cancel: cancel}
				}
				result, err := agent.New(model, &tool.HTTP{Client: client}).Run(ctx, req, nil)
				if recoverable {
					if err != nil || result.Response.Text != "answered after HTTP failure" || result.WriteAttempted != !readOnly {
						t.Fatalf("HTTP failure ended the turn or lost write provenance: answer=%q writeAttempted=%v err=%v", result.Response.Text, result.WriteAttempted, err)
					}
				} else {
					if err == nil || result.Response.Text != "" || result.WriteAttempted != !readOnly {
						t.Fatalf("fatal failure did not end the turn: result=%+v err=%v", result, err)
					}
					wantStatus := "failed"
					if scenario == "canceled" {
						wantStatus = "canceled"
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("cancellation cause lost: %v", err)
						}
					}
					if p := projected["after"]; p.Status != wantStatus || !strings.Contains(p.Error, "not executed") {
						t.Fatalf("missing unexecuted sibling outcome: %+v", p)
					}
					if p := projected["broken"]; p.Status != wantStatus {
						t.Fatalf("incorrect failed call outcome: %+v", p)
					}
				}
				wantRequests := []string{"/first", "/failure"}
				if recoverable {
					wantRequests = append(wantRequests, "/last")
				}
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(requests, wantRequests) {
					t.Fatalf("HTTP requests = %v, want %v", requests, wantRequests)
				}
			})
		}
	}
}
