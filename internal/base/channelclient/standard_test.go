package channelclient

import (
	"compress/gzip"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestNewStandardCalls(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "upstream-error"}[fail], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request ToolRequest
				if r.Method != "POST" || r.URL.Path != "/call" || json.UnmarshalRead(r.Body, &request) != nil || request.CallID == "" || request.Stream {
					t.Fatal("invalid tool request", request)
				}
				var args map[string]jsontext.Value
				if json.Unmarshal(request.Arguments, &args) != nil {
					t.Fatal("invalid arguments")
				}
				w.Header().Set("Content-Type", "application/json")
				if fail {
					w.WriteHeader(404)
					io.WriteString(w, `{"code":"common.not_found","message":"private diagnostics"}`)
					return
				}
				switch request.Name {
				case ToolSessionCreate:
					if string(args["name"]) != `"New"` || string(args["options"]) != `{"model":"test"}` {
						t.Error(args)
					}
					io.WriteString(w, `{"code":"ok","data":{"id":"s","name":"New","payload":{"runtime":{"model":"test"}}}}`)
				case ToolSessionCancel:
					if string(args["sessionID"]) != `"s"` {
						t.Error(args)
					}
					io.WriteString(w, `{"code":"ok","data":{"canceled":true}}`)
				case ToolSubmessageList:
					if string(args["sessionID"]) != `"s"` || string(args["messageID"]) != `"m"` || string(args["before"]) != `"END"` || string(args["limit"]) != "2" {
						t.Error(args)
					}
					io.WriteString(w, `{"code":"ok","data":{"items":[{"id":"m.0","position":0,"step":"step","type":"text","content":"hello"}],"pagination":{"has_more_before":false,"has_more_after":false}}}`)
				case ToolSubsessionGet:
					if string(args["subsessionID"]) != `"thread"` || string(args["sessionID"]) != `"s"` {
						t.Error(args)
					}
					io.WriteString(w, `{"code":"ok","data":{"id":"thread","sessionID":"s","anchorMessageID":"m","replyCount":2,"content":"reply"}}`)
				default:
					t.Error("unexpected tool", request.Name)
				}
			}))
			defer server.Close()
			client := New(rewriteTransport{server.URL}, time.Second)
			check := func(err error) {
				t.Helper()
				if fail && !errors.Is(err, errors.ErrNotFound) || !fail && err != nil {
					t.Fatal(err)
				}
			}
			session, err := client.CreateSession(t.Context(), "New", jsontext.Value(`{"model":"test"}`))
			check(err)
			canceled, err := client.CancelSession(t.Context(), "s")
			check(err)
			blocks, err := client.ListSubmessages(t.Context(), "s", "m", "", "END", 2)
			check(err)
			thread, err := client.GetSubsession(t.Context(), "s", "thread")
			check(err)
			if !fail && (session.ID != "s" || !canceled.Canceled || len(blocks.Items) != 1 || blocks.Items[0].Content != "hello" || thread.ReplyCount != 2) {
				t.Fatal(session, canceled, blocks, thread)
			}
		})
	}
}

func TestSyncGzip(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Error("gzip not requested")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		writer := gzip.NewWriter(w)
		defer writer.Close()
		io.WriteString(writer, ": ping\n\nid: 1\nevent: sync.header\ndata: {\"seq\":7}\n\nid: 2\nevent: sync.contact\ndata: {\"id\":\"alice\"}\n\nid: 3\nevent: sync.trailer\ndata: {\"seq\":7,\"contacts\":1}\n\nid: 4\nevent: done\ndata: {}\n\n")
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	contacts := 0
	result, err := client.Sync(t.Context(), false, func(record SyncRecord) error {
		if record.Contact == nil || record.Contact.ID != "alice" {
			t.Fatal(record)
		}
		contacts++
		return nil
	})
	if err != nil || result.Seq != 7 || result.Contacts != 1 || contacts != 1 {
		t.Fatal(result, err, contacts)
	}
}

func TestSyncTerminalAndHeaderCounts(t *testing.T) {
	t.Parallel()
	for name, frames := range map[string]string{
		"nonempty-done":          "id: 1\nevent: sync.header\ndata: {\"seq\":1}\n\nid: 2\nevent: sync.trailer\ndata: {\"seq\":1}\n\nid: 3\nevent: done\ndata: {\"unexpected\":true}\n\n",
		"header-count-injection": "id: 1\nevent: sync.header\ndata: {\"seq\":1,\"contacts\":1}\n\nid: 2\nevent: sync.trailer\ndata: {\"seq\":1,\"contacts\":1}\n\nid: 3\nevent: done\ndata: {}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, frames)
			}))
			defer server.Close()
			_, err := New(rewriteTransport{server.URL}, time.Second).Sync(t.Context(), false, func(SyncRecord) error { return nil })
			if err == nil {
				t.Fatal("invalid sync accepted")
			}
		})
	}
}

func TestDeclarationDiagnosticPaths(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ schema, path string }{
		{`{"type":"array"}`, "/inputSchema/type"},
		{`{"type":"object","$schema":"private"}`, "/inputSchema/$schema"},
	} {
		_, _, err := CompileTool(ToolSpec{Name: "custom.tool", InputSchema: jsontext.Value(test.schema)})
		if err == nil || errors.Describe(err).Detail != test.path {
			t.Fatal(test.path, err)
		}
	}
	_, _, err := CompileTool(ToolSpec{Name: "custom.tool", InputSchema: jsontext.Value(`{"type":"object","properties":{"count":{"minimum":"private"}}}`)})
	if err == nil || !strings.Contains(errors.Describe(err).Detail, "/inputSchema/properties/count/minimum") || strings.Contains(errors.Describe(err).Detail, "private") {
		t.Fatal("imprecise or unsafe schema diagnostic", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"code":"ok","data":{"items":[{"name":"channel.info","inputSchema":false,"readOnly":"ignored","title":123,"timeoutSeconds":2}]}}`)
	}))
	defer server.Close()
	items, err := New(rewriteTransport{server.URL}, time.Second).ListTools(t.Context())
	if err != nil || len(items) != 1 || items[0].TimeoutSeconds != 2 {
		t.Fatal("standard metadata was not ignored", items, err)
	}
}
