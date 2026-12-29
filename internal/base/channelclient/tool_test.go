package channelclient

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestToolDeclarations(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "Upper", "one..two", "one-dash", strings.Repeat("a", 65)} {
		if _, _, err := CompileTool(ToolSpec{Name: name, InputSchema: jsontext.Value(`{"type":"object"}`)}); err == nil {
			t.Fatal("accepted invalid name", name)
		}
	}
	for _, schema := range []string{`{"type":"array"}`, `{"type":"object","$schema":"http://json-schema.org/draft-07/schema#"}`, `{"type":"object","properties":{"x":{"$ref":"https://untrusted.invalid/schema"}}}`} {
		if _, _, err := CompileTool(ToolSpec{Name: "custom.tool", InputSchema: jsontext.Value(schema)}); err == nil {
			t.Fatal("accepted invalid schema", schema)
		}
	}
	spec, schema, err := CompileTool(ToolSpec{Name: "custom.tool", InputSchema: jsontext.Value(`{"type":"object","required":["count"],"properties":{"count":{"type":"integer","minimum":1}}}`)})
	if err != nil || spec.Name != "custom.tool" {
		t.Fatal(spec, err)
	}
	if err := ValidateArguments(schema, jsontext.Value(`{"count":0}`)); !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(errors.Describe(err).Detail, "/count") {
		t.Fatal("missing first invalid path", err)
	}
	if err := ValidateArguments(schema, jsontext.Value(`{"count":1}`)); err != nil {
		t.Fatal(err)
	}
	spec, _, err = CompileTool(ToolSpec{Name: ToolMessageSend, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"array"}`)})
	if err != nil || spec.ReadOnly || !spec.Stream {
		t.Fatal("standard metadata not overridden", spec, err)
	}
}

func TestToolWireResults(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, body, media string
		status            int
		stream            bool
		failure           error
	}{
		{"object", `{"code":"ok","data":{"answer":42}}`, "application/json", 200, false, nil},
		{"large-object", `{"code":"ok","data":{"value":"` + strings.Repeat("x", 2<<20) + `"}}`, "application/json", 200, false, nil},
		{"missing-object", `{"code":"ok"}`, "application/json", 200, false, errors.ErrUpstream},
		{"null-object", `{"code":"ok","data":null}`, "application/json", 200, false, errors.ErrUpstream},
		{"array", `{"code":"ok","data":[]}`, "application/json", 200, false, errors.ErrUpstream},
		{"error-before-data", `{"code":"channel.tool_not_found","data":[]}`, "application/json", 404, false, base.ErrToolNotFound},
		{"tool-not-found-wrong-success-status", `{"code":"channel.tool_not_found"}`, "application/json", 200, false, errors.ErrUpstream},
		{"tool-not-found-wrong-error-status", `{"code":"channel.tool_not_found"}`, "application/json", 500, false, errors.ErrUpstream},
		{"tool-not-found-wrong-client-status", `{"code":"channel.tool_not_found"}`, "application/json", 400, false, errors.ErrUpstream},
		{"resource-not-found", `{"code":"common.not_found"}`, "application/json", 404, false, errors.ErrNotFound},
		{"unknown-extension", `{"code":"vendor.custom_denied"}`, "application/json", 403, false, errors.ErrPermissionDenied},
		{"sse", ": ping\n\nid: 1\nevent: progress\ndata: {\"count\":1}\n\nid: 2\nevent: done\ndata: {}\n\n", "text/event-stream", 200, true, nil},
		{"truncated", "id: 1\nevent: progress\ndata: {}\n\n", "text/event-stream", 200, true, errors.ErrUpstream},
		{"sequence", "id: 2\nevent: done\ndata: {}\n\n", "text/event-stream", 200, true, errors.ErrUpstream},
		{"oversized-frame", "id: 1\nevent: done\ndata: {\"value\":\"" + strings.Repeat("x", (4<<20)-11) + "\"}\n\n", "text/event-stream", 200, true, errors.ErrUpstream},
		{"sse-error", "id: 1\nevent: progress\ndata: {\"count\":1}\n\nid: 2\nevent: error\ndata: {\"code\":\"channel.tool_not_found\",\"message\":\"secret\"}\n\n", "text/event-stream", 200, true, base.ErrToolNotFound},
		{"sse-error-partial", "id: 1\nevent: progress\ndata: {\"count\":1}\n\nid: 2\nevent: error\ndata: {\"code\":\"common.internal\",\"message\":\"secret\",\"data\":{\"completed\":1}}\n\n", "text/event-stream", 200, true, errors.ErrUpstream},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", test.media)
				writer.WriteHeader(test.status)
				writer.Write([]byte(test.body))
			}))
			defer server.Close()
			client := New(rewriteTransport{server.URL}, time.Second)
			var frames []ToolFrame
			result, err := client.CallTool(t.Context(), ToolRequest{CallID: string(base.NewToolCallID()), Name: "custom.tool", Arguments: jsontext.Value(`{}`), Stream: test.stream}, func(frame ToolFrame) error {
				frames = append(frames, frame)
				if strings.Contains(string(frame.Data), "secret") {
					t.Error("upstream diagnostic leaked")
				}
				return nil
			})
			if test.failure == nil && err != nil || test.failure != nil && !errors.Is(err, test.failure) {
				t.Fatal(err)
			}
			switch test.name {
			case "object", "large-object":
				want := `{"answer":42}`
				if test.name == "large-object" {
					want = `{"value":"` + strings.Repeat("x", 2<<20) + `"}`
				}
				if string(result) != want || len(frames) != 0 {
					t.Fatalf("JSON result changed: length=%d, callbacks=%d", len(result), len(frames))
				}
			case "sse":
				want := []ToolFrame{{}, {ID: 1, Event: "progress", Data: jsontext.Value(`{"count":1}`)}, {ID: 2, Event: "done", Data: jsontext.Value(`{}`)}}
				if string(result) != `{}` || !reflect.DeepEqual(frames, want) {
					t.Fatalf("SSE delivery changed: result=%s, frames=%+v", result, frames)
				}
			case "sse-error", "sse-error-partial":
				wantResult := ""
				wantError := `{"code":"channel.tool_not_found","message":"Tool not found"}`
				if test.name == "sse-error-partial" {
					wantResult = `{"completed":1}`
					wantError = `{"code":"common.upstream_error","message":"Channel operation failed; known partial results are retained.","data":{"completed":1}}`
				}
				want := []ToolFrame{{}, {ID: 1, Event: "progress", Data: jsontext.Value(`{"count":1}`)}, {ID: 2, Event: "error", Data: jsontext.Value(wantError)}}
				if string(result) != wantResult || !reflect.DeepEqual(frames, want) {
					t.Fatalf("SSE error delivery changed: result=%s, frames=%+v; want result=%s, frames=%+v", result, frames, wantResult, want)
				}
			}
		})
	}
}

func TestToolDeclarationWireTimeout(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		field string
		valid bool
	}{{"", true}, {`,"timeoutSeconds":1`, true}, {`,"timeoutSeconds":0`, false}, {`,"timeoutSeconds":null`, false}, {`,"timeoutSeconds":-1`, false}} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			writer.Write([]byte(`{"code":"ok","data":{"items":[{"name":"custom.tool","inputSchema":{"type":"object"}` + test.field + `}]}}`))
		}))
		client := New(rewriteTransport{server.URL}, time.Second)
		_, err := client.ListTools(t.Context())
		server.Close()
		if (err == nil) != test.valid {
			t.Fatal(test, err)
		}
		if !test.valid && !errors.Is(err, ErrToolsInvalid) {
			t.Fatal("declaration error not distinguished from remote status", err)
		}
	}
}

func TestToolDeclarationWireName(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		item  map[string]any
		valid bool
	}{
		{"custom", map[string]any{"name": "custom.tool", "title": "Custom"}, true},
		{"missing", map[string]any{}, false},
		{"number", map[string]any{"name": 42}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := testClient(t, http.StatusOK, map[string]any{"code": "ok", "data": map[string]any{"items": []map[string]any{{"name": ToolSessionList, "title": 42}, test.item}}})
			tools, err := client.ListTools(t.Context())
			if test.valid {
				if err != nil || len(tools) != 2 || tools[0].Name != ToolSessionList || tools[1].Name != "custom.tool" || tools[1].Title != "Custom" {
					t.Fatal(tools, err)
				}
			} else if !errors.Is(err, ErrToolsInvalid) || errors.Describe(err).Detail != "Invalid tool declaration at /items/1/name." {
				t.Fatalf("invalid name: %v", err)
			}
		})
	}
}

func TestToolDeclarationHTTPStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []int{200, 201, 400, 503} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(status)
			writer.Write([]byte(`{"code":"ok","data":{"items":[]}}`))
		}))
		client := New(rewriteTransport{server.URL}, time.Second)
		_, err := client.ListTools(t.Context())
		server.Close()
		if (err == nil) != (status == 200) || errors.Is(err, ErrToolsInvalid) {
			t.Fatal(status, err)
		}
	}
}

func TestSessionListFilterDeclaration(t *testing.T) {
	t.Parallel()
	spec, schema, err := CompileTool(ToolSpec{Name: ToolSessionList})
	if err != nil {
		t.Fatal(err)
	}
	for _, arguments := range []string{`{}`, `{"filter":{}}`, `{"filter":{ }}`} {
		if err := ValidateArguments(schema, jsontext.Value(arguments)); err != nil {
			t.Fatalf("default filter rejected %s: %v", arguments, err)
		}
	}
	for _, arguments := range []string{`{"filter":{"agent":"codex"}}`, `{"filter":[]}`, `{"filter":null}`} {
		if err := ValidateArguments(schema, jsontext.Value(arguments)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("default filter accepted %s: %v", arguments, err)
		}
	}
	if !strings.Contains(string(spec.InputSchema), `"maxProperties":0`) {
		t.Fatal("default filter schema", string(spec.InputSchema))
	}
}

func TestSessionListFilterDeclarationMerge(t *testing.T) {
	t.Parallel()
	declared := `{"type":"object","properties":{"limit":{"type":"integer","maximum":10},"filter":{"type":"object","properties":{"agent":{"enum":["claude","codex"]}},"additionalProperties":false}},"required":["filter"]}`
	spec, schema, err := CompileTool(ToolSpec{Name: ToolSessionList, Title: "Custom", ReadOnly: false, InputSchema: jsontext.Value(declared), TimeoutSeconds: 30})
	if err != nil || spec.Title != ToolSessionList || !spec.ReadOnly || spec.TimeoutSeconds != 30 {
		t.Fatalf("standard metadata not preserved: %+v %v", spec, err)
	}
	for _, arguments := range []string{`{"filter":{}}`, `{"filter":{"agent":"codex"}}`, `{"limit":50}`} {
		if err := ValidateArguments(schema, jsontext.Value(arguments)); err != nil {
			t.Fatalf("specialized filter rejected %s: %v", arguments, err)
		}
	}
	for _, arguments := range []string{`{"filter":{"agent":"unknown"}}`, `{"filter":[]}`, `{"filter":{"extra":true}}`} {
		if err := ValidateArguments(schema, jsontext.Value(arguments)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("specialized filter accepted %s: %v", arguments, err)
		}
	}
	if strings.Contains(string(spec.InputSchema), `"maximum":10`) {
		t.Fatal("source changed the fixed limit maximum")
	}
}

func TestSessionListFilterDeclarationRejected(t *testing.T) {
	t.Parallel()
	for name, filter := range map[string]string{
		"ref":             `{"type":"object","properties":{"x":{"$ref":"#/$defs/x"}},"$defs":{"x":{"type":"string"}}}`,
		"deep-defs":       `{"type":"object","properties":{"a":{"type":"object","$defs":{"s":{"type":"string"}}}}}`,
		"dynamic-ref":     `{"type":"object","properties":{"x":{"$dynamicRef":"#meta"}}}`,
		"required":        `{"type":"object","required":["agent"]}`,
		"min-properties":  `{"type":"object","minProperties":1}`,
		"all-of-required": `{"type":"object","allOf":[{"required":["agent"]}]}`,
		"not-empty":       `{"type":"object","not":{"maxProperties":0}}`,
		"boolean-schema":  `false`,
		"uncompilable":    `{"type":"object","properties":{"x":{"type":"bogus"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			schema := `{"type":"object","properties":{"filter":` + filter + `}}`
			_, _, err := CompileTool(ToolSpec{Name: ToolSessionList, InputSchema: jsontext.Value(schema)})
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("accepted filter declaration: %v", err)
			}
		})
	}
}

func TestListSessionsFilterWire(t *testing.T) {
	t.Parallel()
	var calls int
	var arguments map[string]jsontext.Value
	status := 200
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		var call ToolRequest
		if json.UnmarshalRead(request.Body, &call) != nil || json.Unmarshal(call.Arguments, &arguments) != nil {
			t.Fatal("invalid tool request")
		}
		writer.Header().Set("Content-Type", "application/json")
		if status != 200 {
			writer.WriteHeader(status)
			writer.Write([]byte(`{"code":"common.unavailable"}`))
			return
		}
		writer.Write([]byte(`{"code":"ok","data":{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	list := func(after, raw string) error {
		filter, err := ParseSessionFilter(raw)
		if err != nil {
			return err
		}
		_, err = client.ListSessions(t.Context(), after, "", filter, 1)
		return err
	}
	if err := list("cursor-a", `{ "z" : 1e2, "agent" : "codex" }`); err != nil {
		t.Fatal(err)
	}
	canonical, err := NormalizeFilter([]byte(arguments["filter"]))
	if err != nil || canonical != `{"agent":"codex","z":1e2}` || string(arguments["filter"]) != `{"z":1e2,"agent":"codex"}` || string(arguments["limit"]) != "1" || string(arguments["after"]) != `"cursor-a"` {
		t.Fatalf("filter not passed through: %v %v", arguments, err)
	}
	arguments = nil
	if err := list("", ""); err != nil {
		t.Fatal(err)
	}
	if _, exists := arguments["filter"]; exists {
		t.Fatal("empty filter must be omitted", arguments)
	}
	calls = 0
	arguments = nil
	if err := list("", `{"a":1,"a":2}`); !errors.Is(err, errors.ErrInvalidArgument) || calls != 0 {
		t.Fatal("invalid filter reached the source", calls, err)
	}
	for _, test := range []struct {
		status int
		want   error
	}{{401, errors.ErrUnauthenticated}, {404, errors.ErrNotFound}, {409, errors.ErrConflict}} {
		status = test.status
		if err := list("", `{"agent":"codex"}`); !errors.Is(err, test.want) {
			t.Fatal(test.status, err)
		}
	}
}

func TestMessageListDeclarationRejectsKeyword(t *testing.T) {
	t.Parallel()
	spec, schema, err := CompileTool(ToolSpec{Name: ToolMessageList, InputSchema: jsontext.Value(`{"type":"object","properties":{"keyword":{"type":"string"}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateArguments(schema, jsontext.Value(`{"sessionID":"s","type":"text","senderID":"alice"}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(spec.InputSchema), `"keyword"`) {
		t.Fatalf("message.list advertises keyword: %s", spec.InputSchema)
	}
	if err := ValidateArguments(schema, jsontext.Value(`{"sessionID":"s","keyword":"needle"}`)); err == nil {
		t.Fatal("message.list accepted keyword")
	}
}

func TestToolWireErrorPassthroughAndRedaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		readOnly     bool
		wantTarget   error
		wantDetail   string
		wantData     map[string]any
		forbidSecret bool
	}{
		{
			name:       "readonly-403-with-meta",
			status:     403,
			body:       `{"code":"common.permission_denied","message":"需要管理员权限\n继续","data":{"errorCode":"source.privilege_required","hint":"使用特权参数重启后重试","secret":"leak"}}`,
			readOnly:   true,
			wantTarget: errors.ErrPermissionDenied,
			wantDetail: "需要管理员权限 继续",
			wantData:   map[string]any{"errorCode": "source.privilege_required", "hint": "使用特权参数重启后重试"},
		},
		{
			name:       "readonly-404-with-meta",
			status:     404,
			body:       `{"code":"common.not_found","message":"未找到指定规格","data":{"errorCode":"source.spec_not_found","hint":"请先查询可用规格"}}`,
			readOnly:   true,
			wantTarget: errors.ErrNotFound,
			wantDetail: "未找到指定规格",
			wantData:   map[string]any{"errorCode": "source.spec_not_found", "hint": "请先查询可用规格"},
		},
		{
			name:       "readonly-503-action-required",
			status:     503,
			body:       `{"code":"channel.action_required","message":"账号需要重新登录","data":{"reason":"action_required","errorCode":"source.login_required","hint":"请扫码","retryAfterSeconds":30}}`,
			readOnly:   true,
			wantTarget: errors.ErrUnavailable,
			wantDetail: "账号需要重新登录",
			wantData:   map[string]any{"reason": "action_required", "errorCode": "source.login_required", "hint": "请扫码", "retryAfterSeconds": int64(30)},
		},
		{
			name:       "413-content-too-large",
			status:     413,
			body:       `{"code":"file.too_large","message":"File exceeds limit","data":{"maxBytes":1024}}`,
			readOnly:   true,
			wantTarget: errors.ErrContentTooLarge,
			wantDetail: "File exceeds limit",
			wantData:   map[string]any{"maxBytes": int64(1024)},
		},
		{
			name:         "500-drops-secret-message-and-data",
			status:       500,
			body:         `{"code":"common.internal","message":"internal secret stack","data":{"secret":"leak","errorCode":"internal.fail"}}`,
			readOnly:     true,
			wantTarget:   errors.ErrUpstream,
			forbidSecret: true,
		},
		{
			name:         "tool-not-found-drops-secret-message-and-data",
			status:       404,
			body:         `{"code":"channel.tool_not_found","message":"secret tool info","data":{"secret":"leak","errorCode":"tool.missing"}}`,
			readOnly:     true,
			wantTarget:   base.ErrToolNotFound,
			forbidSecret: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(tc.status)
				_, _ = writer.Write([]byte(tc.body))
			}))
			defer server.Close()
			client := New(rewriteTransport{server.URL}, time.Second)
			result, err := client.CallTool(t.Context(), ToolRequest{CallID: string(base.NewToolCallID()), Name: "custom.read", Arguments: jsontext.Value(`{}`), ReadOnly: tc.readOnly}, nil)
			if !errors.Is(err, tc.wantTarget) {
				t.Fatalf("err = %v, want %v", err, tc.wantTarget)
			}
			if tc.readOnly && len(result) != 0 {
				t.Fatalf("read-only failure returned raw result: %s", result)
			}
			report := errors.Describe(err)
			if tc.forbidSecret {
				if strings.Contains(report.Detail, "secret") || strings.Contains(report.Message, "secret") || strings.Contains(err.Error(), "secret") {
					t.Fatalf("secret leaked in error: %v (%+v)", err, report)
				}
				if remote, ok := errors.AsType[*RemoteError](err); ok && len(remote.Data()) > 0 {
					t.Fatalf("unexpected remote data on %s: %#v", tc.name, remote.Data())
				}
				return
			}
			if report.Detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", report.Detail, tc.wantDetail)
			}
			remote, ok := errors.AsType[*RemoteError](err)
			if !ok {
				t.Fatalf("expected *RemoteError, got %T (%v)", err, err)
			}
			if !reflect.DeepEqual(remote.Data(), tc.wantData) {
				t.Fatalf("data = %#v, want %#v", remote.Data(), tc.wantData)
			}
		})
	}
}
