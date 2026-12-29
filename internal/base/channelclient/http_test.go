package channelclient

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestRemoteErrorRetainsReason retains only agreed safe fields without propagating other data.
func TestRemoteErrorRetainsReason(t *testing.T) {
	t.Parallel()
	failure := remoteError(http.StatusServiceUnavailable, jsontext.Value(`{"reason":"action_required","maxBytes":16777216,"retryAfterSeconds":30,"secret":"leak"}`))
	remote, ok := errors.AsType[*RemoteError](failure)
	if !ok || len(remote.Data()) != 3 || remote.Data()["reason"] != "action_required" || remote.Data()["maxBytes"] != int64(16777216) || remote.Data()["retryAfterSeconds"] != int64(30) {
		t.Fatal(failure)
	}
	if !errors.Is(failure, errors.ErrUnavailable) || errors.Describe(failure).Kind != errors.Unavailable {
		t.Fatal(failure)
	}
	plain := remoteError(http.StatusServiceUnavailable, nil)
	if _, ok := errors.AsType[*RemoteError](plain); ok || !errors.Is(plain, errors.ErrUnavailable) {
		t.Fatal(plain)
	}
	if _, ok := errors.AsType[*RemoteError](remoteError(http.StatusServiceUnavailable, jsontext.Value(`{"reason":1}`))); ok {
		t.Fatal("non-string reason retained")
	}
}

func TestResourceHTTPPartialResults(t *testing.T) {
	t.Parallel()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/call" {
			t.Error(r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(502)
		w.Write([]byte(`{"code":"common.upstream_error","data":{"messages":[{"id":"sent","sessionID":"room","type":"text","content":"hello"}]},"message":"secret remote diagnostics"}`))
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	result, err := client.SendMessage(t.Context(), SendReq{SessionID: "room", Contents: []SendContent{{Type: "text", Content: "hello"}}})
	if !errors.Is(err, errors.ErrUpstream) || len(result.Messages) != 1 || result.Messages[0].ID != "sent" || calls != 1 {
		t.Fatal(result, err, calls)
	}
}

// Raw JSON contract tests do not share SDK encoders, preventing the same wrong tag from masking errors on both sides.
func TestResourceHTTPRawContract(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ToolRequest
		if r.Method != "POST" || r.URL.Path != "/call" || json.UnmarshalRead(r.Body, &request) != nil {
			t.Error("unexpected transport", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if request.Name == ToolChannelInfo {
			io.WriteString(w, `{"code":"ok","data":{"selfID":"demo","displayName":"Account name","avatarURL":"avatar"}}`)
		} else {
			io.WriteString(w, `{"code":"ok","data":{}}`)
		}
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	info, err := client.Info(t.Context())
	if err != nil || info.SelfID == nil || *info.SelfID != "demo" || info.DisplayName == nil || *info.DisplayName != "Account name" || info.AvatarURL == nil || *info.AvatarURL != "avatar" {
		t.Fatal(info, err)
	}
	if _, err := client.CallTool(t.Context(), ToolRequest{Name: "no_result", Arguments: jsontext.Value(`{}`)}, nil); err != nil {
		t.Fatal(err)
	}
}

// The server independently validates fixed HTTP fields without importing SDK encoders or client models.
func TestChannelHTTPRequestContract(t *testing.T) {
	t.Parallel()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/call" {
			t.Error("unexpected request", r.URL.Path)
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"code":"common.not_found"}`))
			return
		}
		var request map[string]jsontext.Value
		if json.Unmarshal(raw, &request) != nil {
			t.Errorf("call wire: %s", raw)
			return
		}
		switch string(request["name"]) {
		case `"message.send"`:
			var arguments struct {
				SessionID string `json:"sessionID"`
				Contents  []struct {
					Type  string `json:"type"`
					Media []struct {
						URL string `json:"url"`
					} `json:"media"`
					Mentions []struct {
						ContactID string `json:"contactID"`
					} `json:"mentions"`
				} `json:"contents"`
			}
			if json.Unmarshal(request["arguments"], &arguments) != nil || arguments.SessionID != "room/1" || len(arguments.Contents) != 1 || arguments.Contents[0].Type != "image" || len(arguments.Contents[0].Media) != 1 || arguments.Contents[0].Media[0].URL != "https://storage.example/file" || len(arguments.Contents[0].Mentions) != 1 || arguments.Contents[0].Mentions[0].ContactID != "alice" {
				t.Errorf("send wire: %s", raw)
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"messages":[{"id":"native/1","sessionID":"room/1","type":"image","content":"","media":[{"url":"https://storage.example/file","type":"image"}],"mentions":[{"contactID":"alice"}]}]}}`))
		case `"contact.get"`:
			_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"alice","phones":["00123"],"isContact":true,"payload":{"id":9007199254740993},"futureField":true}}`))
		case `"group.rename"`:
			if string(request["arguments"]) != `{"name":"new"}` || len(request["Name"]) != 0 || r.Header.Get("Accept") != "application/json" {
				t.Errorf("action wire: %s", raw)
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"renamed":true}}`))
		default:
			t.Error("unexpected tool", string(request["name"]))
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"code":"common.not_found"}`))
		}
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	result, err := client.SendMessage(t.Context(), SendReq{SessionID: "room/1", Contents: []SendContent{{Type: "image", Media: []SendMedia{{URL: "https://storage.example/file", Type: "image"}}, Mentions: []base.Mention{{ContactID: "alice"}}}}})
	if err != nil || len(result.Messages) != 1 || result.Messages[0].ID != "native/1" {
		t.Fatal(result, err)
	}
	action, err := client.CallTool(t.Context(), ToolRequest{Name: "group.rename", Arguments: jsontext.Value(`{"name":"new"}`)}, nil)
	if err != nil || string(action) != `{"renamed":true}` {
		t.Fatal(action, err)
	}
	contact, err := client.GetContact(t.Context(), "alice")
	if err != nil || len(contact.Phones) != 1 || contact.Phones[0] != "00123" || !contact.IsContact || string(contact.Payload) != `{"id":9007199254740993}` {
		t.Fatal(contact, err)
	}
	if calls != 3 {
		t.Fatal("unexpected replay", calls)
	}
}

type responseBodyTransport func(*http.Request) (*http.Response, error)

func (f responseBodyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestResponseBodyTimeout(t *testing.T) {
	t.Parallel()
	for _, fullSync := range []bool{false, true} {
		t.Run(map[bool]string{false: "json", true: "fullSync"}[fullSync], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				transport := responseBodyTransport(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					contentType := "application/json"
					if fullSync {
						contentType = "text/event-stream"
					}
					reader, writer := io.Pipe()
					go func() {
						<-r.Context().Done()
						_ = writer.CloseWithError(r.Context().Err())
					}()
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}}, Body: reader}, nil
				})
				client := New(transport, time.Second)
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				defer cancel()
				var err error
				if fullSync {
					_, err = client.Sync(ctx, false, func(SyncRecord) error { return nil })
				} else {
					_, err = client.Info(ctx)
				}
				if !errors.Is(err, errors.ErrUpstreamTimeout) {
					t.Fatalf("body timeout classified as %v", err)
				}
				if calls.Load() != 1 {
					t.Fatal("request was replayed", calls.Load())
				}
			})
		})
	}
}

func TestSourceIDsPreserveDotSegments(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /call", func(w http.ResponseWriter, r *http.Request) {
		var request ToolRequest
		_ = json.UnmarshalRead(r.Body, &request)
		var args map[string]string
		_ = json.Unmarshal(request.Arguments, &args)
		var data any
		switch request.Name {
		case ToolContactGet:
			data = ContactResp{ID: args["contactID"]}
		case ToolGroupGet:
			data = GroupResp{ID: args["groupID"], Members: []GroupMemberResp{}}
		case ToolSessionGet:
			data = SessionResp{ID: args["sessionID"]}
		case ToolMessageGet:
			data = MessageResp{ID: args["messageID"], SessionID: args["sessionID"], Type: "text"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, map[string]any{"code": "ok", "data": data})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	for _, key := range []string{".", "..", "a/b", "a+b%", ".literal"} {
		t.Run(key, func(t *testing.T) {
			if _, err := client.GetContact(t.Context(), key); err != nil {
				t.Error("contact", err)
			}
			if _, err := client.GetGroup(t.Context(), key); err != nil {
				t.Error("group", err)
			}
			if _, err := client.GetSession(t.Context(), key); err != nil {
				t.Error("session", err)
			}
			if _, err := client.GetMessage(t.Context(), "room", key); err != nil {
				t.Error("message", err)
			}
		})
	}
}

func TestMessageQueryWireParameters(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ToolRequest
		_ = json.UnmarshalRead(r.Body, &request)
		var arguments map[string]jsontext.Value
		_ = json.Unmarshal(request.Arguments, &arguments)
		q := url.Values{}
		for key, raw := range arguments {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				value = string(raw)
			}
			q.Set(key, value)
		}
		expected := map[string]string{"sessionID": "room/+", "start": "2026-09-01", "end": "2026-10-01T00:00:00+08:00", "before": "opaque/+", "limit": "50", "type": "text", "senderID": "alice/+"}
		if len(q) != len(expected) {
			t.Error(q)
		}
		for key, value := range expected {
			if q.Get(key) != value {
				t.Errorf("%s=%q want %q", key, q.Get(key), value)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"code":"ok","data":{"items":[],"pagination":{"after_cursor":"continued","has_more_before":false,"has_more_after":true},"total":0}}`))
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	page, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "room/+", Start: "2026-09-01", End: "2026-10-01T00:00:00+08:00", Before: "opaque/+", Limit: 50, Type: "text", SenderID: "alice/+"})
	if err != nil || page.Pagination.AfterCursor != "continued" || page.Total == nil || *page.Total != 0 {
		t.Fatal(page, err)
	}
}

func TestSourcePageMetadata(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"sessions", "messages"} {
		for _, tc := range []struct {
			name         string
			cursor       string
			total        *int64
			count, limit int
			invalid      bool
		}{
			{name: "negative-total", total: new(int64(-1)), invalid: true},
			{name: "oversized-cursor", cursor: strings.Repeat("x", 4097), invalid: true},
			{name: "explicit-limit", count: 2, limit: 1, invalid: true},
			{name: "default-limit", count: 101, invalid: true},
			{name: "empty-continuation", cursor: "next", total: new(int64(0))},
			{name: "unknown-total", count: 1, cursor: "m"},
			{name: "single-page-no-cursors", count: 1},
			{name: "reserved-boundary", count: 1, cursor: "END", invalid: true},
		} {
			t.Run(resource+"/"+tc.name, func(t *testing.T) {
				items := make([]any, tc.count)
				for i := range items {
					items[i] = MessageResp{ID: "m", SessionID: "s", Type: "text"}
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.MarshalWrite(w, map[string]any{"code": "ok", "data": map[string]any{"items": items, "pagination": base.Pagination{AfterCursor: tc.cursor, HasMoreAfter: tc.cursor != ""}, "total": tc.total}})
				}))
				defer server.Close()
				client := New(rewriteTransport{server.URL}, time.Second)
				var err error
				if resource == "sessions" {
					_, err = client.ListSessions(t.Context(), "", "", SessionFilter{}, tc.limit)
				} else {
					_, err = client.ListMessages(t.Context(), MessageQuery{SessionID: "s", Limit: tc.limit})
				}
				invalid := tc.invalid || tc.count == 0 && resource == "sessions" && tc.cursor != ""
				if invalid && !errors.Is(err, errors.ErrUpstream) || !invalid && err != nil {
					t.Fatalf("page validation: %v", err)
				}
			})
		}
	}
}

func TestGroupRequiresCompleteMembers(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ToolRequest
		_ = json.UnmarshalRead(r.Body, &request)
		var args map[string]string
		_ = json.Unmarshal(request.Arguments, &args)
		w.Header().Set("Content-Type", "application/json")
		members := `[]`
		if args["groupID"] == "null" {
			members = `null`
		}
		if args["groupID"] == "missing" {
			io.WriteString(w, `{"code":"ok","data":{"id":"missing"}}`)
			return
		}
		fmt.Fprintf(w, `{"code":"ok","data":{"id":%q,"members":%s}}`, args["groupID"], members)
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	group, err := client.GetGroup(t.Context(), "empty")
	if err != nil || group.Members == nil || len(group.Members) != 0 {
		t.Fatal(group, err)
	}
	for _, id := range []string{"missing", "null"} {
		if _, err := client.GetGroup(t.Context(), id); !errors.Is(err, errors.ErrUpstream) {
			t.Fatal(id, err)
		}
	}
}

func TestSourcePagesOmitAbsentCursors(t *testing.T) {
	t.Parallel()
	for _, cursor := range []struct{ after, before string }{{}, {after: "opaque/+"}, {before: "opaque/+"}, {before: "END"}} {
		t.Run(cursor.after+"/"+cursor.before, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request ToolRequest
				_ = json.UnmarshalRead(r.Body, &request)
				var arguments map[string]jsontext.Value
				_ = json.Unmarshal(request.Arguments, &arguments)
				q := url.Values{}
				for key, raw := range arguments {
					var value string
					if json.Unmarshal(raw, &value) != nil {
						value = string(raw)
					}
					q.Set(key, value)
				}
				if q.Has("after") != (cursor.after != "") || q.Has("before") != (cursor.before != "") || q.Get("after") != cursor.after || q.Get("before") != cursor.before {
					t.Errorf("unexpected cursor parameters: %s", r.URL.RawQuery)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
			}))
			defer server.Close()
			client := New(rewriteTransport{server.URL}, time.Second)
			if _, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "room", After: cursor.after, Before: cursor.before}); err != nil {
				t.Fatal(err)
			}
			if _, err := client.ListSessions(t.Context(), cursor.after, cursor.before, SessionFilter{}, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestSourcePageDirectionContract checks strict correspondence between direction flags and cursors through each resource's HTTP entry point.
func TestSourcePageDirectionContract(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"sessions", "messages", "submessages"} {
		for mask := range 16 {
			for _, count := range []int{0, 1} {
				t.Run(fmt.Sprintf("%s/%d/items=%d", resource, mask, count), func(t *testing.T) {
					p := base.Pagination{HasMoreBefore: mask&1 != 0, HasMoreAfter: mask&2 != 0}
					if mask&4 != 0 {
						p.BeforeCursor = "first"
					}
					if mask&8 != 0 {
						p.AfterCursor = "last"
					}
					items := []map[string]string{}
					if count > 0 {
						items = append(items, map[string]string{"id": "item", "contactID": "member", "sessionID": "s", "type": "text"})
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						_ = json.MarshalWrite(w, map[string]any{"code": "ok", "data": map[string]any{"items": items, "pagination": p}})
					}))
					defer server.Close()
					client := New(rewriteTransport{server.URL}, time.Second)
					var err error
					switch resource {
					case "sessions":
						_, err = client.ListSessions(t.Context(), "", "", SessionFilter{}, 1)
					case "submessages":
						_, err = client.ListSubmessages(t.Context(), "s", "m", "", "", 1)
					case "messages":
						_, err = client.ListMessages(t.Context(), MessageQuery{SessionID: "s", Limit: 1})
					}
					valid := p.HasMoreBefore == (p.BeforeCursor != "") && p.HasMoreAfter == (p.AfterCursor != "")
					currentMore := p.HasMoreAfter
					if resource == "messages" {
						currentMore = p.HasMoreBefore
					}
					if valid && count == 0 && currentMore {
						valid = false
					}
					if valid && err != nil || !valid && !errors.Is(err, errors.ErrUpstream) {
						t.Fatalf("valid=%t metadata=%+v error=%v", valid, p, err)
					}
				})
			}
		}
	}
}

func TestSourcePageRequiresExplicitMetadata(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"sessions", "messages", "submessages"} {
		for _, items := range []string{`[]`, `[{"id":"item","contactID":"member","sessionID":"s","type":"text"}]`} {
			for _, tc := range []struct {
				name, data string
				valid      bool
			}{
				{"complete", `{"items":` + items + `,"pagination":{"has_more_before":false,"has_more_after":false}}`, true},
				{"missing-data", "", false},
				{"null-data", "null", false},
				{"missing-pagination", `{"items":` + items + `}`, false},
				{"null-pagination", `{"items":` + items + `,"pagination":null}`, false},
				{"empty-pagination", `{"items":` + items + `,"pagination":{}}`, false},
				{"missing-before", `{"items":` + items + `,"pagination":{"has_more_after":false}}`, false},
				{"missing-after", `{"items":` + items + `,"pagination":{"has_more_before":false}}`, false},
				{"null-flag", `{"items":` + items + `,"pagination":{"has_more_before":null,"has_more_after":false}}`, false},
				{"null-cursor", `{"items":` + items + `,"pagination":{"has_more_before":false,"has_more_after":false,"before_cursor":null}}`, false},
				{"empty-cursor", `{"items":` + items + `,"pagination":{"has_more_before":false,"has_more_after":false,"after_cursor":""}}`, false},
			} {
				t.Run(resource+"/"+tc.name+"/"+items, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						body := `{"code":"ok"`
						if tc.data != "" {
							body += `,"data":` + tc.data
						}
						io.WriteString(w, body+`}`)
					}))
					defer server.Close()
					client := New(rewriteTransport{server.URL}, time.Second)
					var err error
					switch resource {
					case "sessions":
						_, err = client.ListSessions(t.Context(), "", "", SessionFilter{}, 1)
					case "submessages":
						_, err = client.ListSubmessages(t.Context(), "s", "m", "", "", 1)
					case "messages":
						_, err = client.ListMessages(t.Context(), MessageQuery{SessionID: "s", Limit: 1})
					}
					if tc.valid && err != nil || !tc.valid && !errors.Is(err, errors.ErrUpstream) {
						t.Fatalf("valid=%t error=%v", tc.valid, err)
					}
				})
			}
		}
	}
}

type failingRoundTripper struct{ err error }

func (f failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

type timeoutNetErr struct{}

func (timeoutNetErr) Error() string   { return "i/o timeout" }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return true }

var _ net.Error = timeoutNetErr{}

func TestTransportErrorDistinguishesReadOnly(t *testing.T) {
	t.Parallel()
	disconnectErr := io.ErrUnexpectedEOF
	timeoutErr := timeoutNetErr{}

	roDisconnect := transportError(disconnectErr, true)
	if !errors.Is(roDisconnect, errors.ErrUpstream) || !strings.Contains(roDisconnect.Error(), "Channel read failed.") || strings.Contains(roDisconnect.Error(), "native operation may have executed") {
		t.Fatalf("readOnly disconnect: %v", roDisconnect)
	}
	roTimeout := transportError(timeoutErr, true)
	if !errors.Is(roTimeout, errors.ErrUpstreamTimeout) || !strings.Contains(roTimeout.Error(), "Channel read timed out.") || strings.Contains(roTimeout.Error(), "native operation may have executed") {
		t.Fatalf("readOnly timeout: %v", roTimeout)
	}
	rwDisconnect := transportError(disconnectErr, false)
	if !errors.Is(rwDisconnect, errors.ErrUpstream) || !strings.Contains(rwDisconnect.Error(), "native operation may have executed") {
		t.Fatalf("write disconnect: %v", rwDisconnect)
	}
	rwTimeout := transportError(timeoutErr, false)
	if !errors.Is(rwTimeout, errors.ErrUpstreamTimeout) || !strings.Contains(rwTimeout.Error(), "native operation may have executed") {
		t.Fatalf("write timeout: %v", rwTimeout)
	}

	client := New(failingRoundTripper{err: disconnectErr}, time.Second)
	if _, err := client.CallTool(t.Context(), ToolRequest{Name: "custom.read", Arguments: jsontext.Value(`{}`), ReadOnly: true}, nil); !errors.Is(err, errors.ErrUpstream) || !strings.Contains(err.Error(), "Channel read failed.") || strings.Contains(err.Error(), "native operation may have executed") {
		t.Fatalf("CallTool ReadOnly=true: %v", err)
	}
	if _, err := client.CallTool(t.Context(), ToolRequest{Name: "custom.write", Arguments: jsontext.Value(`{}`), ReadOnly: false}, nil); !errors.Is(err, errors.ErrUpstream) || !strings.Contains(err.Error(), "native operation may have executed") {
		t.Fatalf("CallTool ReadOnly=false: %v", err)
	}
	if _, err := client.ListTools(t.Context()); !errors.Is(err, errors.ErrUpstream) || !strings.Contains(err.Error(), "Channel read failed.") || strings.Contains(err.Error(), "native operation may have executed") {
		t.Fatalf("ListTools: %v", err)
	}
	if _, err := client.ListResources(t.Context(), ""); !errors.Is(err, errors.ErrUpstream) || !strings.Contains(err.Error(), "Channel read failed.") || strings.Contains(err.Error(), "native operation may have executed") {
		t.Fatalf("ListResources: %v", err)
	}
	if _, err := client.ReadResource(t.Context(), "file:///a"); !errors.Is(err, errors.ErrUpstream) || !strings.Contains(err.Error(), "Channel read failed.") || strings.Contains(err.Error(), "native operation may have executed") {
		t.Fatalf("ReadResource: %v", err)
	}
	if err := mapRPCTransportError(disconnectErr, true); !errors.Is(err, errors.ErrUpstream) || !strings.Contains(err.Error(), "Channel read failed.") || strings.Contains(err.Error(), "native operation may have executed") {
		t.Fatalf("mapRPCTransportError readOnly=true: %v", err)
	}
	if err := mapRPCTransportError(disconnectErr, false); !errors.Is(err, errors.ErrUpstream) || !strings.Contains(err.Error(), "native operation may have executed") {
		t.Fatalf("mapRPCTransportError readOnly=false: %v", err)
	}
}

type blockingStreamTransport struct {
	mode string
}

type blockingBody struct {
	ctx context.Context
}

func (b blockingBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (blockingBody) Close() error { return nil }

func (tr blockingStreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	switch tr.mode {
	case "headers":
		<-req.Context().Done()
		return nil, req.Context().Err()
	case "json":
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       blockingBody{ctx: req.Context()},
		}, nil
	default:
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       blockingBody{ctx: req.Context()},
		}, nil
	}
}

func TestHTTPStreamingIdleTimeoutDistinguishesReadOnly(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"headers", "json", "sse"} {
		for _, readOnly := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/readOnly=%t", mode, readOnly), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					client := New(blockingStreamTransport{mode: mode}, time.Second)
					_, err := client.CallTool(t.Context(), ToolRequest{
						Name:      ToolSyncPull,
						Arguments: jsontext.Value(`{}`),
						Stream:    true,
						ReadOnly:  readOnly,
					}, func(ToolFrame) error { return nil })
					report := errors.Describe(err)
					if !errors.Is(err, errors.ErrUpstreamTimeout) || report.Code != "common.upstream_timeout" || report.Kind != errors.UpstreamTimeout {
						t.Fatalf("mode=%s readOnly=%t: err=%v report=%+v", mode, readOnly, err, report)
					}
					if readOnly {
						if report.Detail != "Channel read timed out." {
							t.Fatalf("readOnly idle timeout detail=%q, want %q", report.Detail, "Channel read timed out.")
						}
					} else if err != errors.ErrUpstreamTimeout || report.Detail != "" {
						t.Fatalf("write idle timeout err=%v detail=%q, want bare ErrUpstreamTimeout", err, report.Detail)
					}
				})
			})
		}
	}
}
