package llm

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/net/http2"

	"github.com/vibeidle/morning/pkg/errors"
)

// TestResponseBodyResetPreservesTransportCause covers every model response reader,
// including structured streams whose unfinished JSON must not hide the transport error.
func TestResponseBodyResetPreservesTransportCause(t *testing.T) {
	t.Parallel()
	cases := []struct{ protocol, partial string }{
		{ProtocolSystemOne, ""},
		{ProtocolResponses, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"{\\\"answer\\\":\"}\n\n"},
		{ProtocolCompletions, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"answer\\\":\"}}]}\n\n"},
		{ProtocolAnthropic, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"partial\",\"content\":[]}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"{\\\"answer\\\":\"}}\n\n"},
		{ProtocolGemini, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"{\\\"answer\\\":\"}]}}]}\n\n"},
	}
	for _, tc := range cases {
		modes := []string{"JSON", "stream", "structured stream"}
		if tc.protocol == ProtocolSystemOne {
			modes = modes[:1]
		}
		for _, mode := range modes {
			t.Run(tc.protocol+"/"+mode, func(t *testing.T) {
				provider := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.ProtoMajor != 2 {
						t.Errorf("provider protocol = %s, want HTTP/2", r.Proto)
					}
					partial := `{"status":`
					w.Header().Set("Content-Type", "application/json")
					if mode != "JSON" {
						w.Header().Set("Content-Type", "text/event-stream")
						partial = tc.partial
					}
					_, _ = io.WriteString(w, partial)
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}))
				provider.EnableHTTP2 = true
				provider.StartTLS()
				defer provider.Close()
				request := Request{Model: ResolvedModel{BaseURL: provider.URL, Protocol: tc.protocol, ForwardID: "test", SchemaMode: "prompt", Info: ModelInfo{Kind: KindLLM, ContextWindow: 32000, Streaming: mode != "JSON"}}, Messages: []Message{TextMessage(RoleUser, "report")}}
				if mode == "structured stream" {
					request.OutputSchema = jsontext.Value(`{"type":"object"}`)
				}
				client := New(provider.Client(), nil)
				var result Response
				var err error
				if tc.protocol == ProtocolSystemOne {
					_, err = client.Decide(t.Context(), systemOneModel(provider.URL), map[string]string{"goal": "report"}, "Decide.")
				} else {
					result, err = client.Generate(t.Context(), request, nil)
				}
				if !errors.Is(err, ErrTransient) {
					t.Fatalf("body reset = %v, want transient transport failure", err)
				}
				if _, ok := errors.AsType[http2.StreamError](err); !ok {
					t.Fatalf("HTTP/2 stream reset cause was lost: %v", err)
				}
				if mode != "JSON" && result.Text != `{"answer":` {
					t.Fatalf("partial model output lost: %+v", result)
				}
			})
		}
	}
}
