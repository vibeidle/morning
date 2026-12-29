package llm

import (
	"encoding/json/v2"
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

func TestStructuredProviderErrorMetadataAndPrivacy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		protocol string
		status   int
		stream   bool
		headers  map[string]string
		body     string
		secret   string
		wantErr  error
		wantMeta ProviderErrorMeta
	}{
		{
			name:     "http 400 content_policy_violation with x-request-id",
			status:   http.StatusBadRequest,
			headers:  map[string]string{"x-request-id": "req_abc"},
			body:     `{"error":{"code":"content_policy_violation","type":"invalid_request_error","message":"SECRET_USER_TEXT_123"}}`,
			secret:   "SECRET_USER_TEXT_123",
			wantErr:  ErrContentFilter,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "content_policy_violation", Type: "invalid_request_error", RequestID: "req_abc"},
		},
		{
			name:     "http 400 invalid_prompt with request-id header",
			status:   http.StatusBadRequest,
			headers:  map[string]string{"request-id": "req_def"},
			body:     `{"error":{"code":"invalid_prompt","type":"invalid_request_error","message":"SECRET_USER_TEXT_456"}}`,
			secret:   "SECRET_USER_TEXT_456",
			wantErr:  ErrContentFilter,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "invalid_prompt", Type: "invalid_request_error", RequestID: "req_def"},
		},
		{
			name:     "http 400 upstream_error with json request_id",
			status:   http.StatusBadRequest,
			body:     `{"error":{"code":"upstream_error","type":"upstream_error","message":"RAW_UPSTREAM_BODY"},"request_id":"req_json_1"}`,
			secret:   "RAW_UPSTREAM_BODY",
			wantErr:  ErrResponse,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "upstream_error", Type: "upstream_error", RequestID: "req_json_1"},
		},
		{
			name:     "http 400 transient code not swallowed",
			status:   http.StatusBadRequest,
			headers:  map[string]string{"x-request-id": "req_rl"},
			body:     `{"error":{"code":"rate_limit_exceeded","type":"rate_limit_error","message":"SECRET_RL_TEXT"}}`,
			secret:   "SECRET_RL_TEXT",
			wantErr:  ErrTransient,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "rate_limit_exceeded", Type: "rate_limit_error", RequestID: "req_rl"},
		},
		{
			name:     "http 400 length code not swallowed",
			status:   http.StatusBadRequest,
			body:     `{"error":{"code":"max_output_tokens","type":"invalid_request_error","message":"SECRET_LEN_TEXT"}}`,
			secret:   "SECRET_LEN_TEXT",
			wantErr:  ErrLength,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "max_output_tokens", Type: "invalid_request_error"},
		},
		{
			name:     "http 400 context overflow preserves metadata",
			status:   http.StatusBadRequest,
			headers:  map[string]string{"x-request-id": "req_ctx"},
			body:     `{"error":{"code":"context_length_exceeded","type":"invalid_request_error","message":"SECRET_CTX_TEXT"}}`,
			secret:   "SECRET_CTX_TEXT",
			wantErr:  ErrContextOverflow,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "context_length_exceeded", Type: "invalid_request_error", RequestID: "req_ctx"},
		},
		{
			name:     "http 400 message text alone never triggers content filter",
			status:   http.StatusBadRequest,
			body:     `{"error":{"type":"invalid_request_error","message":"content_policy_violation SECRET_NO_GUESS"}}`,
			secret:   "SECRET_NO_GUESS",
			wantErr:  ErrResponse,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Type: "invalid_request_error"},
		},
		{
			name:     "responses stream error frame preserves code and header requestID",
			protocol: ProtocolResponses,
			stream:   true,
			headers:  map[string]string{"x-request-id": "req_sse_1"},
			body:     "data: {\"type\":\"error\",\"code\":\"content_policy_violation\",\"message\":\"SECRET_STREAM_TEXT\"}\n\n",
			secret:   "SECRET_STREAM_TEXT",
			wantErr:  ErrContentFilter,
			wantMeta: ProviderErrorMeta{Code: "content_policy_violation", Type: "error", RequestID: "req_sse_1"},
		},
		{
			name:     "anthropic stream error preserves nested type and json request_id",
			protocol: ProtocolAnthropic,
			stream:   true,
			body:     "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"SECRET_ANTH_TEXT\"},\"request_id\":\"req_anth_1\"}\n\n",
			secret:   "SECRET_ANTH_TEXT",
			wantErr:  ErrTransient,
			wantMeta: ProviderErrorMeta{Type: "overloaded_error", RequestID: "req_anth_1"},
		},
		{
			name:     "gemini http 400 array status PROHIBITED_CONTENT",
			protocol: ProtocolGemini,
			status:   http.StatusBadRequest,
			headers:  map[string]string{"x-request-id": "req_gem_1"},
			body:     `[{"error":{"code":400,"status":"PROHIBITED_CONTENT","message":"SECRET_GEM_TEXT"}}]`,
			secret:   "SECRET_GEM_TEXT",
			wantErr:  ErrContentFilter,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "400", Type: "PROHIBITED_CONTENT", RequestID: "req_gem_1"},
		},
		{
			name:     "http 400 numeric status preserves context overflow and metadata",
			status:   http.StatusBadRequest,
			body:     `{"status":400,"request_id":"req_num","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"SECRET_REVIEW_2"}}`,
			secret:   "SECRET_REVIEW_2",
			wantErr:  ErrContextOverflow,
			wantMeta: ProviderErrorMeta{HTTPStatus: 400, Code: "context_length_exceeded", Type: "invalid_request_error", RequestID: "req_num"},
		},
		{
			name:     "responses http 200 failed json redacts metadata and keeps outer request_id",
			protocol: ProtocolResponses,
			status:   http.StatusOK,
			body:     `{"id":"resp_fail_1","status":"failed","request_id":"req_top","error":{"code":"content_policy_violation","type":"invalid_request_error","message":"SECRET_REVIEW_1"},"output":[]}`,
			secret:   "SECRET_REVIEW_1",
			wantErr:  ErrContentFilter,
			wantMeta: ProviderErrorMeta{Code: "content_policy_violation", Type: "invalid_request_error", RequestID: "req_top"},
		},
		{
			name:     "responses sse response.failed redacts metadata and keeps outer request_id",
			protocol: ProtocolResponses,
			stream:   true,
			body:     "data: {\"type\":\"response.failed\",\"request_id\":\"req_top\",\"response\":{\"id\":\"resp_fail_2\",\"status\":\"failed\",\"error\":{\"code\":\"content_policy_violation\",\"type\":\"invalid_request_error\",\"message\":\"SECRET_REVIEW_1\"},\"output\":[]}}\n\n",
			secret:   "SECRET_REVIEW_1",
			wantErr:  ErrContentFilter,
			wantMeta: ProviderErrorMeta{Code: "content_policy_violation", Type: "invalid_request_error", RequestID: "req_top"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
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
			resp, err := New(server.Client(), nil).Generate(t.Context(), Request{
				Model: ResolvedModel{
					BaseURL:   server.URL,
					Protocol:  protocol,
					ForwardID: "test",
					Info:      ModelInfo{Kind: KindLLM, ContextWindow: 32000, Streaming: tc.stream},
				},
				Messages: []Message{TextMessage(RoleUser, "hello")},
			}, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if strings.Contains(string(resp.Metadata), tc.secret) {
				t.Fatalf("Response.Metadata leaked upstream message secret %q: %s", tc.secret, string(resp.Metadata))
			}

			gotMeta, ok := ErrorMeta(err)
			if !ok {
				t.Fatalf("ErrorMeta(%v) = (_, false), want ok=true", err)
			}
			if gotMeta != tc.wantMeta {
				t.Fatalf("ErrorMeta = %+v, want %+v", gotMeta, tc.wantMeta)
			}

			rep := errors.Describe(err)
			if tc.wantMeta.HTTPStatus > 0 && rep.Params["httpStatus"] != tc.wantMeta.HTTPStatus {
				t.Fatalf("Report.Params[httpStatus] = %#v, want %d", rep.Params["httpStatus"], tc.wantMeta.HTTPStatus)
			}
			if tc.wantMeta.Code != "" && rep.Params["code"] != tc.wantMeta.Code {
				t.Fatalf("Report.Params[code] = %#v, want %q", rep.Params["code"], tc.wantMeta.Code)
			}
			if tc.wantMeta.Type != "" && rep.Params["type"] != tc.wantMeta.Type {
				t.Fatalf("Report.Params[type] = %#v, want %q", rep.Params["type"], tc.wantMeta.Type)
			}
			if tc.wantMeta.RequestID != "" && rep.Params["requestID"] != tc.wantMeta.RequestID {
				t.Fatalf("Report.Params[requestID] = %#v, want %q", rep.Params["requestID"], tc.wantMeta.RequestID)
			}

			serialized, mErr := json.Marshal(rep)
			if mErr != nil {
				t.Fatalf("marshal report: %v", mErr)
			}
			for label, text := range map[string]string{
				"err.Error()":   err.Error(),
				"Report.Detail": rep.Detail,
				"Report.Text()": rep.Text(),
				"Report JSON":   string(serialized),
			} {
				if strings.Contains(text, tc.secret) {
					t.Fatalf("%s leaked upstream message secret %q: %s", label, tc.secret, text)
				}
			}
		})
	}
}
