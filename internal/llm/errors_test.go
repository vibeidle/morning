package llm

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

// TestModelFailureProvenance checks real adapter responses rather than matching diagnostic text.
func TestModelFailureProvenance(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, protocol, body string
		status               int
		stream               bool
		want                 error
	}{
		{name: "503", status: 503, want: ErrTransient},
		{name: "429", status: 429, want: ErrTransient},
		{name: "truncated JSON", body: `{"status":`, want: ErrTransient},
		{name: "missing stop reason", protocol: ProtocolCompletions, body: `{"choices":[{"message":{"content":"partial"}}]}`, want: ErrResponse},
		{name: "gemini stream 503", protocol: ProtocolGemini, stream: true, body: "data: {\"error\":{\"code\":503,\"status\":\"UNAVAILABLE\"}}\n\n", want: ErrTransient},
		{name: "400", status: 400, body: `{"error":{"message":"context_length_exceeded"}}`, want: ErrResponse},
		{name: "400 unrelated param", status: 400, body: `{"error":{"message":"Invalid value for 'temperature': must be between 0 and 2","param":"temperature","type":"invalid_request_error"}}`, want: ErrResponse},
		{name: "400 missing messages", status: 400, body: `{"error":{"message":"Missing required parameter: 'messages'","param":"messages"}}`, want: ErrResponse},
		{name: "400 strict json_schema unsupported", status: 400, body: `{"error":{"message":"json_schema with strict mode is not supported by this model; private input","type":"invalid_request_error"}}`, want: ErrStrictSchemaUnsupported},
		{name: "400 response_format additionalProperties", status: 400, body: `{"error":{"message":"Invalid schema for response_format 'output': 'additionalProperties' is required to be supplied and to be false. private input","param":"response_format"}}`, want: ErrStrictSchemaUnsupported},
		{name: "400 text.format unsupported", status: 400, body: `{"error":{"message":"text.format is not supported by this model"}}`, want: ErrStrictSchemaUnsupported},
		{name: "400 strict param unsupported", status: 400, body: `{"error":{"message":"Unsupported parameter: 'strict'","param":"response_format.json_schema.strict"}}`, want: ErrStrictSchemaUnsupported},
		{name: "400 additionalProperties unsupported", status: 400, body: `{"error":{"message":"additionalProperties is not supported"}}`, want: ErrStrictSchemaUnsupported},
		{name: "429 ignores strict text", status: 429, body: `{"error":{"message":"strict schema rate limit"}}`, want: ErrTransient},
		{name: "500 ignores strict text", status: 500, body: `{"error":{"message":"strict schema internal error"}}`, want: ErrTransient},
		{name: "overflow beats strict text", status: 400, body: `{"error":{"code":"context_length_exceeded","message":"strict schema private input"}}`, want: ErrContextOverflow},
		{name: "overflow", status: 400, body: `{"error":{"code":"context_length_exceeded","message":"private input"}}`, want: ErrContextOverflow},
		{name: "responses length", body: `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`, want: ErrLength},
		{name: "responses filter", body: `{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[]}`, want: ErrContentFilter},
		{name: "responses failed context", body: `{"status":"failed","error":{"code":"context_length_exceeded"},"output":[]}`, want: ErrContextOverflow},
		{name: "responses stream length", stream: true, body: "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"output\":[]}}\n\n", want: ErrLength},
		{name: "responses stream overloaded", stream: true, body: "data: {\"type\":\"error\",\"code\":\"server_error\"}\n\n", want: ErrTransient},
		{name: "completions length", protocol: ProtocolCompletions, body: `{"choices":[{"message":{"content":"partial"},"finish_reason":"length"}]}`, want: ErrLength},
		{name: "completions filter", protocol: ProtocolCompletions, body: `{"choices":[{"message":{"content":""},"finish_reason":"content_filter"}]}`, want: ErrContentFilter},
		{name: "completions stream filter", protocol: ProtocolCompletions, stream: true, body: "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n", want: ErrContentFilter},
		{name: "anthropic length", protocol: ProtocolAnthropic, body: `{"content":[],"stop_reason":"max_tokens"}`, want: ErrLength},
		{name: "anthropic filter", protocol: ProtocolAnthropic, body: `{"content":[],"stop_reason":"refusal"}`, want: ErrContentFilter},
		{name: "anthropic context", protocol: ProtocolAnthropic, body: `{"content":[],"stop_reason":"model_context_window_exceeded"}`, want: ErrContextOverflow},
		{name: "anthropic stream overloaded", protocol: ProtocolAnthropic, stream: true, body: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n", want: ErrTransient},
		{name: "gemini length", protocol: ProtocolGemini, body: `{"candidates":[{"content":{"parts":[]},"finishReason":"MAX_TOKENS"}]}`, want: ErrLength},
		{name: "gemini stream prompt filter", protocol: ProtocolGemini, stream: true, body: "data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"}}\n\n", want: ErrContentFilter},
		{name: "gemini filter", protocol: ProtocolGemini, body: `{"promptFeedback":{"blockReason":"SAFETY"}}`, want: ErrContentFilter},
		{name: "gemini stream filter", protocol: ProtocolGemini, stream: true, body: "data: {\"candidates\":[{\"content\":{\"parts\":[]},\"finishReason\":\"SAFETY\"}]}\n\n", want: ErrContentFilter},
		{name: "stream disconnect", stream: true, body: "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n", want: ErrTransient},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			protocol := tc.protocol
			if protocol == "" {
				protocol = ProtocolResponses
			}
			_, err := New(server.Client(), nil).Generate(t.Context(), Request{Model: ResolvedModel{BaseURL: server.URL, Protocol: protocol, ForwardID: "test", Info: ModelInfo{Kind: KindLLM, ContextWindow: 32000, Streaming: tc.stream}}, Messages: []Message{TextMessage(RoleUser, "hello")}}, nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if strings.Contains(errors.Describe(err).Detail, "private input") {
				t.Fatal("provider input leaked")
			}
		})
	}
}
