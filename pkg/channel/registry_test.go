package channel_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/channeltest"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

func testService(t *testing.T) *channel.Service {
	t.Helper()
	service, err := channel.New(channel.Config{MorningURL: "http://localhost:8080", Info: model.Info{ChannelType: "test", AccountID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func requestTool(service *channel.Service, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", "/call", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	service.ServeHTTP(response, request)
	return response
}

func TestToolRegistry(t *testing.T) {
	t.Parallel()
	service := testService(t)
	spec := model.ToolSpec{Name: "test.echo", InputSchema: jsontext.Value(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"],"additionalProperties":false}`), ReadOnly: true}
	type input struct {
		Value string `json:"value"`
	}
	if err := channel.Tool(service, spec, func(ctx context.Context, in input) (input, error) { return in, nil }); err != nil {
		t.Fatal(err)
	}
	copy(spec.InputSchema, bytes.Repeat([]byte{' '}, len(spec.InputSchema)))
	if err := service.Tool(model.ToolSpec{Name: "test.echo"}, func(context.Context, *channel.Call) error { return nil }); !errors.Is(err, errors.ErrConflict) {
		t.Fatal("duplicate", err)
	}
	for _, test := range []struct {
		args   any
		status int
	}{
		{map[string]string{"value": "hello"}, 200},
		{map[string]int{"value": 1}, 400},
		{map[string]string{"value": "hello", "extra": "no"}, 400},
		{[]string{}, 400},
	} {
		response, err := channeltest.Call(service, "test.echo", test.args)
		if err != nil || response.Code != test.status {
			t.Fatal(response, err)
		}
		if test.status == 200 && !strings.Contains(response.Body.String(), `"value":"hello"`) {
			t.Fatal(response.Body.String())
		}
	}
	for _, body := range []string{
		`{"callID":"bad","name":"test.echo"}`,
		`{"callID":"CALL","name":"test.echo","arguments":{"value":"a","value":"b"}}`,
		`{"callID":"CALL","name":"test.echo","arguments":{"value":"a"},"extra":true}`,
		`{"callID":"CALL","name":"test.echo"} {}`,
		`{"callID":"CALL","name":"test.echo","arguments":{"value":"` + strings.Repeat("a", 1<<20) + `"}}`,
	} {
		response := requestTool(service, strings.ReplaceAll(body, "CALL", id.NewTypeID("call")))
		if response.Code != 400 {
			t.Fatal(response.Code, response.Body.String())
		}
	}
	unknown, err := channeltest.Call(service, "missing", nil)
	if err != nil || unknown.Code != 404 || !strings.Contains(unknown.Body.String(), `"code":"channel.tool_not_found"`) {
		t.Fatal(unknown, err)
	}
	response := httptest.NewRecorder()
	service.ServeHTTP(response, httptest.NewRequest("GET", "/tools", nil))
	var listing struct {
		Code string `json:"code"`
		Data struct {
			Items []model.ToolSpec `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil || listing.Code != "ok" || len(listing.Data.Items) != 1 || listing.Data.Items[0].Name != "test.echo" || !listing.Data.Items[0].ReadOnly {
		t.Fatal(response.Body.String(), err)
	}
	for _, path := range []string{"/missing", "/files/missing"} {
		response := httptest.NewRecorder()
		service.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != 404 {
			t.Fatal(path, response.Code)
		}
	}
	for _, route := range []struct{ method, path string }{{"POST", "/tools"}, {"GET", "/call"}, {"POST", "/files/test"}} {
		response := httptest.NewRecorder()
		service.ServeHTTP(response, httptest.NewRequest(route.method, route.path, nil))
		if response.Code != 405 || !strings.Contains(response.Body.String(), `"code":"common.method_not_allowed"`) {
			t.Fatal(response.Code, response.Body.String())
		}
	}
}

func TestSessionListRawFilterBounds(t *testing.T) {
	t.Parallel()
	service := testService(t)
	spec := model.ToolSpec{Name: model.ToolSessionList, InputSchema: jsontext.Value(`{"type":"object","properties":{"filter":{"type":"object"}}}`)}
	if err := service.Tool(spec, func(_ context.Context, call *channel.Call) error {
		return call.JSON(map[string]bool{"accepted": true})
	}); err != nil {
		t.Fatal(err)
	}
	sized := func(size int) string {
		return `{"a":"` + strings.Repeat("x", size-len(`{"a":""}`)) + `"}`
	}
	for _, test := range []struct {
		name   string
		filter string
		status int
	}{
		{"exact limit", sized(4096), 200},
		{"over limit", sized(4097), 400},
		{"depth 4", `{"a":{"b":{"c":{}}}}`, 200},
		{"depth 5", `{"a":{"b":{"c":{"d":{}}}}}`, 400},
		{"whitespace padding", "{" + strings.Repeat(" ", 4095) + "}", 400},
		{"duplicate keys", `{"a":1,"a":2}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := `{"callID":"` + id.NewTypeID("call") + `","name":"session.list","arguments":{"filter":` + test.filter + `}}`
			response := requestTool(service, body)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			if test.status == 200 && !strings.Contains(response.Body.String(), `"data":{"accepted":true}`) {
				t.Fatalf("missing tool result: %s", response.Body.String())
			}
		})
	}
}

func TestNonSessionListFilterArgumentIsNotInterpreted(t *testing.T) {
	t.Parallel()
	service := testService(t)
	spec := model.ToolSpec{Name: "test.filter", InputSchema: jsontext.Value(`{"type":"object","properties":{"filter":{"type":"object"}}}`)}
	if err := service.Tool(spec, func(_ context.Context, call *channel.Call) error {
		return call.JSON(call.Arguments)
	}); err != nil {
		t.Fatal(err)
	}
	body := `{"callID":"` + id.NewTypeID("call") + `","name":"test.filter","arguments":{"filter":{"a":{"b":{"c":{"d":{}}}}}}}`
	response := requestTool(service, body)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"data":{"filter":{"a":{"b":{"c":{"d":{}}}}}}`) {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
}

func TestMiddlewareFilesAndNoArguments(t *testing.T) {
	t.Parallel()
	service := testService(t)
	for _, number := range []int{1, 2} {
		if err := service.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("X-Middleware", strconv.Itoa(number))
				next.ServeHTTP(w, r)
				if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/files/") {
					_, _ = fmt.Fprintf(w, "/%d", number)
				}
			})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.Tool(model.ToolSpec{Name: "test.empty", InputSchema: []byte(`{"type":"object","additionalProperties":false}`)}, func(ctx context.Context, call *channel.Call) error {
		if call.CallID == "" || call.Name != "test.empty" || call.Request.Method != "POST" || string(call.Arguments) != "{}" {
			t.Error("missing call metadata", call)
		}
		return call.JSON(map[string]any{})
	}); err != nil {
		t.Fatal(err)
	}
	if err := service.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-File", "yes")
		if r.Method == "GET" {
			_, _ = w.Write([]byte("file"))
		}
	})); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "HEAD"} {
		response := httptest.NewRecorder()
		service.ServeHTTP(response, httptest.NewRequest(method, "/files/test", nil))
		if response.Code != 200 || response.Header().Get("X-File") != "yes" || method == "HEAD" && response.Body.Len() != 0 || !slices.Equal(response.Header().Values("X-Middleware"), []string{"1", "2"}) || method == "GET" && response.Body.String() != "file/2/1" {
			t.Fatal(response.Code, response.Header(), response.Body.String())
		}
	}
	response := requestTool(service, `{"callID":"`+id.NewTypeID("call")+`","name":"test.empty"}`)
	if response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	response, err := channeltest.Call(service, "test.empty", nil)
	if err != nil || response.Code != 200 {
		t.Fatal(response, err)
	}
}

func TestStrictTypedTool(t *testing.T) {
	t.Parallel()
	service := testService(t)
	type input struct {
		Value string `json:"value"`
	}
	if err := channel.Tool(service, model.ToolSpec{Name: "test.typed", InputSchema: []byte(`{"type":"object"}`)}, func(_ context.Context, value input) (input, error) {
		return value, nil
	}); err != nil {
		t.Fatal(err)
	}
	response, err := channeltest.Call(service, "test.typed", map[string]string{"extra": "x"})
	if err != nil || response.Code != 400 {
		t.Fatal(response, err)
	}
	response, err = channeltest.Call(service, "test.typed", map[string]string{"value": "accepted"})
	if err != nil || response.Code != 200 {
		t.Fatal("valid typed arguments rejected", response, err)
	}
	var result struct {
		Data input `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Data.Value != "accepted" {
		t.Fatal("typed result lost", result, err)
	}
}

// TestStreamAndErrors runs serially because its synctest bubble owns the timers and goroutines.
func TestStreamAndErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := testService(t)
		if err := service.Tool(model.ToolSpec{Name: "test.stream", Stream: true, InputSchema: []byte(`{"type":"object"}`)}, func(ctx context.Context, call *channel.Call) error {
			if !call.Stream {
				return call.JSON(map[string]bool{"json": true})
			}
			if err := call.JSON(map[string]any{}); err == nil {
				t.Error("JSON accepted on stream")
			}
			stream, err := call.SSE()
			if err != nil {
				return err
			}
			time.Sleep(16 * time.Second)
			if err := stream.Event("progress", map[string]any{"text": "a\nb"}); err != nil {
				return err
			}
			if err := stream.Done(map[string]any{}); err != nil {
				return err
			}
			if err := stream.Done(map[string]any{}); err == nil {
				t.Error("duplicate terminal frame")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		response := requestTool(service, `{"callID":"`+id.NewTypeID("call")+`","name":"test.stream","stream":true}`)
		body := response.Body.String()
		if response.Header().Get("Content-Type") != "text/event-stream" || !response.Flushed || strings.Count(body, ": ping\n\n") != 2 || !strings.Contains(body, "id: 1\nevent: progress\ndata: {\"text\":\"a\\nb\"}\n\n") || !strings.HasSuffix(body, "id: 2\nevent: done\ndata: {}\n\n") {
			t.Fatal(body)
		}
		response, err := channeltest.Call(service, "test.stream", nil)
		if err != nil || response.Code != 200 || !strings.Contains(response.Body.String(), `"json":true`) {
			t.Fatal(response, err)
		}
	})
	for _, test := range []struct {
		name string
		fail error
		code int
		want string
	}{
		{"test.unavailable", channel.Unavailable("Not logged in"), 503, "Not logged in"},
		{"test.action", channel.ActionRequired("Scan code"), 503, `"reason":"action_required"`},
		{"test.missing", channel.ToolNotFound(), 404, `"code":"channel.tool_not_found"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := testService(t)
			if err := service.Tool(model.ToolSpec{Name: test.name, Stream: true, InputSchema: []byte(`{"type":"object"}`)}, func(ctx context.Context, call *channel.Call) error {
				if !call.Stream {
					return test.fail
				}
				stream, err := call.SSE()
				if err != nil {
					return err
				}
				return stream.Error(test.fail, nil)
			}); err != nil {
				t.Fatal(err)
			}
			response, err := channeltest.Call(service, test.name, nil)
			if err != nil || response.Code != test.code || !strings.Contains(response.Body.String(), test.want) {
				t.Fatal(response, err)
			}
			response = requestTool(service, `{"callID":"`+id.NewTypeID("call")+`","name":"`+test.name+`","stream":true}`)
			if response.Code != 200 || !strings.Contains(response.Body.String(), "event: error\n") || !strings.Contains(response.Body.String(), test.want) {
				t.Fatal(response.Body.String())
			}
		})
	}
}

func TestResponseLimitsAndModes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"scalar", "oversized", "sse_on_json", "unsupported_stream", "partial"} {
		t.Run(mode, func(t *testing.T) {
			service := testService(t)
			if err := service.Tool(model.ToolSpec{Name: "test.result", InputSchema: []byte(`{"type":"object"}`)}, func(ctx context.Context, call *channel.Call) error {
				switch mode {
				case "scalar":
					return call.JSON([]string{})
				case "oversized":
					return call.JSON(map[string]string{"text": strings.Repeat("x", 4<<20)})
				case "sse_on_json":
					_, err := call.SSE()
					return err
				case "partial":
					return call.Fail(errors.ErrUpstream, map[string]string{"native": "executed"})
				default:
					t.Error("unsupported stream reached handler")
					return nil
				}
			}); err != nil {
				t.Fatal(err)
			}
			response := requestTool(service, `{"callID":"`+id.NewTypeID("call")+`","name":"test.result","stream":`+map[bool]string{true: "true", false: "false"}[mode == "unsupported_stream"]+`}`)
			if mode == "partial" {
				if response.Code != 502 || !strings.Contains(response.Body.String(), `"native":"executed"`) {
					t.Fatal(response.Body.String())
				}
			} else if response.Code != 400 {
				t.Fatal(response.Code, response.Body.String())
			}
		})
	}
}

func TestStreamHandlerReturnCompletes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"success", "failure", "explicit-done", "explicit-error"} {
		t.Run(mode, func(t *testing.T) {
			service := testService(t)
			if err := service.Tool(model.ToolSpec{Name: "test.return", Stream: true, InputSchema: []byte(`{"type":"object"}`)}, func(_ context.Context, call *channel.Call) error {
				stream, err := call.SSE()
				if err != nil {
					return err
				}
				if err := stream.Event("progress", map[string]bool{"ok": true}); err != nil {
					return err
				}
				switch mode {
				case "failure":
					return errors.ErrUnavailable
				case "explicit-done":
					return stream.Done(map[string]bool{"finished": true})
				case "explicit-error":
					if err := stream.Error(errors.ErrUnavailable, nil); err != nil {
						return err
					}
					return errors.ErrInternal
				default:
					return nil
				}
			}); err != nil {
				t.Fatal(err)
			}
			response := requestTool(service, `{"callID":"`+id.NewTypeID("call")+`","name":"test.return","stream":true}`)
			body := response.Body.String()
			terminal := "done"
			if mode == "failure" || mode == "explicit-error" {
				terminal = "error"
			}
			if !strings.Contains(body, "id: 2\nevent: "+terminal+"\n") || strings.Count(body, "event: done\n")+strings.Count(body, "event: error\n") != 1 || terminal == "error" && !strings.Contains(body, `"code":"common.unavailable"`) || mode == "explicit-done" && !strings.Contains(body, `"finished":true`) {
				t.Fatal("missing or duplicate terminal frame", body)
			}
		})
	}
}

func TestDetach(t *testing.T) {
	t.Parallel()
	type contextKey struct{}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), contextKey{}, "value"))
	cancel()
	detached := channel.Detach(ctx)
	if detached.Err() != nil || detached.Done() != nil || detached.Value(contextKey{}) != "value" {
		t.Fatal("detach lost values or cancellation remains")
	}
}

// gzipFlushWriter verifies the middleware contract: flush compression and HTTP.
type gzipFlushWriter struct {
	*httptest.ResponseRecorder
	compressed *gzip.Writer
	snapshots  []string
}

func (w *gzipFlushWriter) Write(raw []byte) (int, error) { return w.compressed.Write(raw) }
func (w *gzipFlushWriter) FlushError() error {
	if err := w.compressed.Flush(); err != nil {
		return err
	}
	w.ResponseRecorder.Flush()
	reader, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(reader)
	reader.Close()
	if err != nil && err != io.ErrUnexpectedEOF {
		return err
	}
	w.snapshots = append(w.snapshots, string(raw))
	return nil
}

// TestSSEGzipFlushAndFrameLimit runs serially because its synctest bubble owns the timers and goroutines.
func TestSSEGzipFlushAndFrameLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := testService(t)
		response := &gzipFlushWriter{ResponseRecorder: httptest.NewRecorder()}
		response.compressed = gzip.NewWriter(response.ResponseRecorder)
		if err := service.Tool(model.ToolSpec{Name: "test.compressed", Stream: true, InputSchema: []byte(`{"type":"object"}`)}, func(_ context.Context, call *channel.Call) error {
			stream, err := call.SSE()
			if err != nil {
				return err
			}
			time.Sleep(16 * time.Second)
			for _, value := range []any{[]string{}, map[string]string{"text": strings.Repeat("x", 4<<20)}} {
				if err := stream.Event("invalid", value); err == nil {
					t.Error("invalid frame accepted")
				}
			}
			if err := stream.Event("progress", map[string]bool{"ok": true}); err != nil {
				return err
			}
			return stream.Done(map[string]any{})
		}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/call", strings.NewReader(`{"callID":"`+id.NewTypeID("call")+`","name":"test.compressed","stream":true}`))
		req.Header.Set("Content-Type", "application/json")
		response.Header().Set("Content-Encoding", "gzip")
		service.ServeHTTP(response, req)
		if err := response.compressed.Close(); err != nil {
			t.Fatal(err)
		}
		if len(response.snapshots) != 4 || response.snapshots[0] != ": ping\n\n" || strings.Count(response.snapshots[1], ": ping\n\n") != 2 || !strings.Contains(response.snapshots[2], "id: 1\nevent: progress\n") || !strings.Contains(response.snapshots[3], "id: 2\nevent: done\n") {
			t.Fatal("gzip buffered a frame or ping", response.snapshots)
		}
	})
}

type flushFailureWriter struct {
	*httptest.ResponseRecorder
	flushes int
}

func (w *flushFailureWriter) FlushError() error {
	w.flushes++
	if w.flushes > 1 {
		return io.ErrClosedPipe
	}
	return nil
}

func TestSSEWriteFailureTerminates(t *testing.T) {
	t.Parallel()
	service := testService(t)
	if err := service.Tool(model.ToolSpec{Name: "test.failure", Stream: true, InputSchema: []byte(`{"type":"object"}`)}, func(_ context.Context, call *channel.Call) error {
		stream, err := call.SSE()
		if err != nil {
			return err
		}
		if err := stream.Event("progress", map[string]any{}); err != io.ErrClosedPipe {
			t.Error("flush error lost", err)
		}
		if err := stream.Done(map[string]any{}); !errors.Is(err, errors.ErrConflict) {
			t.Error("failed stream accepted another frame", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	response := &flushFailureWriter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest("POST", "/call", strings.NewReader(`{"callID":"`+id.NewTypeID("call")+`","name":"test.failure","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	service.ServeHTTP(response, req)
	if strings.Contains(response.Body.String(), "event: done") {
		t.Fatal("done written after failed flush")
	}
}

// Open schemas do not imply support for the reserved exact association filters.
func TestSessionAssociationFilterDeclaration(t *testing.T) {
	t.Parallel()
	for _, declaration := range []string{`{"type":"object","maxProperties":0}`, `{"type":"object"}`, `{"type":"object","properties":{"groupID":{"type":"string"}}}`} {
		t.Run(declaration, func(t *testing.T) {
			service := testService(t)
			spec := model.ToolSpec{Name: model.ToolSessionList, InputSchema: jsontext.Value(`{"type":"object","properties":{"filter":` + declaration + `}}`)}
			if err := channel.Tool(service, spec, func(_ context.Context, query model.PageQuery) (model.SessionPage, error) {
				return model.SessionPage{Items: []model.Session{{ID: "actual-session", GroupID: "group-A"}}}, nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, filter := range []string{`{}`, `{"contactID":"contact-A"}`, `{"groupID":"group-A"}`} {
				response, err := channeltest.Call(service, model.ToolSessionList, map[string]any{"filter": jsontext.Value(filter)})
				if err != nil {
					t.Fatal(err)
				}
				supported := filter == `{}` || strings.Contains(declaration, `"groupID"`) && strings.Contains(filter, `"groupID"`)
				if supported {
					if response.Code != 200 || !strings.Contains(response.Body.String(), `"id":"actual-session"`) {
						t.Fatal(response.Code, response.Body.String())
					}
				} else if response.Code != 400 || !strings.Contains(response.Body.String(), "Unsupported session association filter") {
					t.Fatalf("filter %s: %d %s", filter, response.Code, response.Body.String())
				}
			}
		})
	}
}

func TestSessionAssociationFilterValues(t *testing.T) {
	t.Parallel()
	service := testService(t)
	spec := model.ToolSpec{Name: model.ToolSessionList, InputSchema: jsontext.Value(`{"type":"object","properties":{"filter":{"type":"object","properties":{"groupID":{},"contactID":{}}}}}`)}
	if err := channel.Tool(service, spec, func(_ context.Context, query model.PageQuery) (map[string]jsontext.Value, error) {
		return map[string]jsontext.Value{"filter": query.Filter}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"groupID", "contactID"} {
		for _, value := range []string{`null`, `""`, `1`, `true`, `[]`, `{}`, `"literal-%_/Case"`} {
			response, err := channeltest.Call(service, model.ToolSessionList, map[string]any{"filter": map[string]jsontext.Value{key: jsontext.Value(value)}})
			if err != nil {
				t.Fatal(err)
			}
			want := 400
			if value == `"literal-%_/Case"` {
				want = 200
			}
			if response.Code != want {
				t.Fatalf("%s=%s: %d %s", key, value, response.Code, response.Body.String())
			}
			if want == 200 && !strings.Contains(response.Body.String(), value) {
				t.Fatalf("literal changed: %s", response.Body.String())
			}
		}
	}
}
