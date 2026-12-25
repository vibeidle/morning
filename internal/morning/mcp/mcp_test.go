package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"encoding/json/v2"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	base "github.com/vibeidle/morning/internal/base/model"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/morningcli/platform"
)

type recordingMorningServer struct {
	mu          sync.Mutex
	channelID   string
	apiKey      string
	authFailure bool
	offline     bool
	requests    []string
}

func (s *recordingMorningServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())
		apiKey := s.apiKey
		authFailure := s.authFailure
		offline := s.offline
		channelID := s.channelID
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if apiKey != "" && r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"common.unauthenticated","message":"Invalid token ` + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") + `"}`))
			return
		}
		if authFailure {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"common.permission_denied","message":"Forbidden resource"}`))
			return
		}
		if offline {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"channel.offline","message":"Channel is offline"}`))
			return
		}

		rawPath := r.URL.EscapedPath()
		switch {
		case r.Method == http.MethodGet && rawPath == "/api/v1/channels":
			if r.URL.Query().Get("after") == "cur-ch-1" {
				_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"id":"` + channelID + `","morningID":"mo_01","morningName":"local","type":"discord","name":"secondary","displayName":"Secondary","online":false,"disabled":true,"messageBackupEnabled":true}],"pagination":{"has_more_before":true,"has_more_after":false,"before_cursor":"cur-ch-2"}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"id":"` + channelID + `","morningID":"mo_01","morningName":"local","type":"discord","name":"primary","alias":"work","displayName":"Work","accountID":"dc_1","selfID":"self_1","online":true,"messageBackupEnabled":true,"payload":{"region":"cn"}}],"pagination":{"has_more_before":false,"has_more_after":true,"after_cursor":"cur-ch-1"}}}`))
		case r.Method == http.MethodGet && rawPath == "/api/v1/directory":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"identityURI":"morning://channels/` + url.PathEscape(channelID) + `/contacts/alice","channelID":"` + channelID + `","channelType":"discord","kind":"contact","sourceID":"alice","name":"Alice","remark":"Partner","orphaned":false}],"pagination":{"has_more_before":false,"has_more_after":false},"coverage":{"excludedChannels":[{"channelID":"ch_remote_1","reason":"remote_directory"}]}}}`))
		case r.Method == http.MethodGet && rawPath == "/api/v1/channels/"+url.PathEscape(channelID)+"/sessions":
			if filter := r.URL.Query().Get("filter"); filter != "" && !strings.Contains(filter, `"groupID":"grp-1"`) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"common.invalid_argument","message":"Unsupported filter"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"channelID":"` + channelID + `","items":[{"id":"room/main","channelID":"` + channelID + `","name":"Main Room","groupID":"grp-1","lastMessageTime":"2026-12-05T10:00:00+08:00","content":"hello world"}],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		case r.Method == http.MethodGet && rawPath == "/api/v1/channels/"+url.PathEscape(channelID)+"/sessions/room%2Fmain/messages":
			if r.URL.Query().Get("source") == "backup" {
				w.Header().Set("X-Morning-Source", "backup")
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"channelID":"` + channelID + `","items":[{"id":"msg/1?v=2","channelID":"` + channelID + `","sessionID":"room/main","sessionName":"Main Room","senderID":"alice","senderName":"Alice","isSelf":false,"isMentionSelf":true,"time":"2026-12-05T10:00:00+08:00","type":"text","content":"hello needle","media":[{"url":"media://file_01","type":"image","name":"a.png","mimeType":"image/png","size":128}],"mentions":[{"contactID":"self_1","name":"Me","isSelf":true}],"submessages":[{"id":"sub_1","position":0,"type":"text","content":"nested","media":[],"mentions":[]}]}],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		case r.Method == http.MethodGet && rawPath == "/api/v1/channels/"+url.PathEscape(channelID)+"/sessions/"+url.PathEscape("12345678@group")+"/messages/"+url.PathEscape("msg:42=ok"):
			_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"msg:42=ok","channelID":"` + channelID + `","sessionID":"12345678@group","senderName":"Discord","type":"text","content":"discord room msg","media":[],"mentions":[]}}`))
		case r.Method == http.MethodGet && rawPath == "/api/v1/channels/"+url.PathEscape(channelID)+"/sessions/"+url.PathEscape("room/main")+"/messages/"+url.PathEscape("msg/1?v=2"):
			w.Header().Set("X-Morning-Source", "backup")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"msg/1?v=2","channelID":"` + channelID + `","sessionID":"room/main","sessionName":"Main Room","senderID":"alice","senderName":"Alice","isSelf":false,"isMentionSelf":false,"time":"2026-12-05T10:00:00+08:00","type":"text","content":"single message body","media":[],"mentions":[]}}`))
		case r.Method == http.MethodGet && strings.HasPrefix(rawPath, "/api/v1/channels/"+url.PathEscape(channelID)+"/sessions/room%2Fmain/messages/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"common.not_found","message":"Message not found"}`))
		case r.Method == http.MethodPost && rawPath == "/api/v1/messages/search":
			var body struct {
				Keyword    string   `json:"keyword"`
				ChannelIDs []string `json:"channelIDs"`
				SessionID  string   `json:"sessionID"`
				Source     string   `json:"source"`
				Limit      int      `json:"limit"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || body.Keyword == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"common.invalid_argument","message":"Invalid message search body"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"groups":[{"channelID":"` + channelID + `","mode":"live","matchSemantics":"literal_substring","items":[{"uri":"morning://channels/` + url.PathEscape(channelID) + `/sessions/room%2Fmain/messages/msg%2F1%3Fv%3D2","id":"msg/1?v=2","channelID":"` + channelID + `","sessionID":"room/main","sessionName":"Main Room","senderID":"alice","senderName":"Alice","isSelf":false,"isMentionSelf":false,"time":"2026-12-05T10:00:00+08:00","type":"text","content":"hello needle","media":[],"mentions":[]}],"pagination":{"afterCursor":"cur-ms-1","hasMore":true}}],"coverage":{"liveSearchedChannels":["` + channelID + `"],"backupSearchedChannels":[],"unsearchedChannels":[{"channelID":"ch_offline_1","reason":"offline_no_backup"}]}}}`))
		case r.Method == http.MethodGet && rawPath == "/api/v1/workspace/files":
			pathParam := r.URL.Query().Get("path")
			nodeParam := r.URL.Query().Get("nodeID")
			switch {
			case pathParam == "/notes/roadmap" || nodeParam == "node_doc_1":
				_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"node_doc_1","path":"/notes/roadmap","kind":"document","etag":"etag-doc-1","content":"# Roadmap\n\nShip v0.5","links":[{"input":"/notes/spec","path":"/notes/spec","reference":"morning://files/node_spec","state":"resolved"}],"refs":{"identities":{"morning://channels/` + url.PathEscape(channelID) + `/contacts/alice":{"kind":"contact","name":"Alice","channelID":"` + channelID + `","channelName":"Work","sourceID":"alice","avatarURL":"https://cdn.example.com/alice.png"}}}}}`))
			case pathParam == "/collections/Discord/客户反馈" || nodeParam == "node_tbl_1":
				_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"node_tbl_1","path":"/collections/Discord/客户反馈","kind":"table","etag":"etag-tbl-1","links":[]}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"common.not_found","message":"Node not found"}`))
			}
		case r.Method == http.MethodGet && rawPath == "/api/v1/workspace/files/list":
			switch r.URL.Query().Get("path") {
			case "/":
				_, _ = w.Write([]byte(`{"code":"ok","data":[{"id":"node_dir_1","path":"/collections","kind":"directory","etag":"e_dir_1","links":[]},{"id":"node_doc_1","path":"/notes/roadmap","kind":"document","etag":"etag-doc-1","links":[]}]}`))
			case "/collections":
				_, _ = w.Write([]byte(`{"code":"ok","data":[{"id":"node_dir_2","path":"/collections/Discord","kind":"directory","etag":"e_dir_2","links":[]}]}`))
			case "/collections/Discord":
				_, _ = w.Write([]byte(`{"code":"ok","data":[{"id":"node_tbl_1","path":"/collections/Discord/客户反馈","kind":"table","etag":"etag-tbl-1","links":[]}]}`))
			default:
				_, _ = w.Write([]byte(`{"code":"ok","data":[]}`))
			}
		case r.Method == http.MethodPost && rawPath == "/api/v1/workspace/tables/node_tbl_1/rows/query":
			var body struct {
				Keys string `json:"keys"`
			}
			_ = json.UnmarshalRead(r.Body, &body)
			if body.Keys != "name" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"common.invalid_argument","message":"expected keys=name from MCP"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"kind":"rows","tableID":"node_tbl_1","definitionETag":"def-1","viewID":"view_1","viewETag":"view-1","fields":[{"id":"fld_title","name":"Title","kind":"text"},{"id":"fld_status","name":"Status","kind":"select"}],"items":[{"rowID":"row_1","etag":"row-e1","values":{"Title":"Checkout issue","Status":"opt_open"}}],"refs":{"identities":{"morning://channels/` + url.PathEscape(channelID) + `/contacts/alice":{"kind":"contact","name":"Alice","channelID":"` + channelID + `","channelName":"Work","sourceID":"alice","avatarURL":"https://cdn.example.com/alice.png"}},"options":{"opt_open":{"id":"opt_open","name":"Open","color":"green"}}},"total":1,"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		case r.Method == http.MethodPost && rawPath == "/api/v1/workspace/search":
			var body struct {
				Query string   `json:"query"`
				Kinds []string `json:"kinds"`
				Path  string   `json:"path"`
				Limit int      `json:"limit"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || body.Query == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"common.invalid_argument","message":"Invalid search body"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"kind":"document","title":"Roadmap","path":"/notes/roadmap.md","reference":"morning://files/node_01","hits":[{"field":"body","terms":["roadmap"],"snippet":"...roadmap milestone..."}]}],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"common.not_found","message":"Not found"}`))
		}
	})
}

func startSocketPlatform(t *testing.T, h http.Handler) *platform.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "mmcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "channel.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; err != nil && !stderrors.Is(err, http.ErrServerClosed) {
			t.Errorf("socket server exit: %v", err)
		}
	})
	client := platform.NewLocal(sock)
	t.Cleanup(client.Close)
	return client
}

func connectInMemory(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- server.Run(t.Context(), serverTransport)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		if err := <-serverDone; err != nil && !stderrors.Is(err, context.Canceled) {
			t.Errorf("server run: %v", err)
		}
	})
	return session
}

func TestServerToolsSchemasAndAnnotations(t *testing.T) {
	t.Parallel()
	fixture := &recordingMorningServer{channelID: string(base.NewChannelID())}
	client := startSocketPlatform(t, fixture.handler())
	session := connectInMemory(t, morningmcp.NewServer(morningmcp.NewPlatformBackend(client)))

	res, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	wantRequired := map[string][]string{
		"channel.list":     nil,
		"directory.search": nil,
		"doc.read":         nil,
		"session.list":     {"channelID"},
		"message.list":     {"channelID", "sessionID"},
		"message.get":      {"channelID", "sessionID", "messageID"},
		"message.search":   {"keyword"},
		"search":           {"query"},
		"table.list":       nil,
		"table.query":      {"table"},
	}
	gotNames := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		gotNames = append(gotNames, tool.Name)
		if tool.Annotations == nil {
			t.Fatalf("tool %q missing annotations", tool.Name)
		}
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %q readOnlyHint = false, want true", tool.Name)
		}
		if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
			t.Errorf("tool %q destructiveHint = %v, want false", tool.Name, tool.Annotations.DestructiveHint)
		}
		if !tool.Annotations.IdempotentHint {
			t.Errorf("tool %q idempotentHint = false, want true", tool.Name)
		}
		if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Errorf("tool %q openWorldHint = %v, want false", tool.Name, tool.Annotations.OpenWorldHint)
		}
		if tool.InputSchema == nil || tool.OutputSchema == nil {
			t.Errorf("tool %q missing input or output schema", tool.Name)
		}
		rawSchema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal inputSchema for %q: %v", tool.Name, err)
		}
		var schema struct {
			Type     string   `json:"type"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(rawSchema, &schema); err != nil {
			t.Fatalf("unmarshal inputSchema for %q: %v", tool.Name, err)
		}
		if schema.Type != "object" {
			t.Errorf("tool %q inputSchema.type = %q, want object", tool.Name, schema.Type)
		}
		slices.Sort(schema.Required)
		wantReq := slices.Clone(wantRequired[tool.Name])
		slices.Sort(wantReq)
		if !slices.Equal(schema.Required, wantReq) {
			t.Errorf("tool %q required = %v, want %v", tool.Name, schema.Required, wantReq)
		}
	}
	slices.Sort(gotNames)
	wantNames := []string{"channel.list", "directory.search", "doc.read", "message.get", "message.list", "message.search", "search", "session.list", "table.list", "table.query"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("tools = %v, want %v", gotNames, wantNames)
	}

	templates, err := session.ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListResourceTemplates: %v", err)
	}
	if len(templates.ResourceTemplates) != 1 || templates.ResourceTemplates[0].URITemplate != morningmcp.MessageResourceTemplate {
		t.Fatalf("resource templates = %+v", templates.ResourceTemplates)
	}
}

func TestServerAllToolsAndResourcesEndToEnd(t *testing.T) {
	t.Parallel()
	chID := string(base.NewChannelID())
	fixture := &recordingMorningServer{channelID: chID}
	client := startSocketPlatform(t, fixture.handler())
	session := connectInMemory(t, morningmcp.NewServer(morningmcp.NewPlatformBackend(client)))

	chRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "channel.list",
		Arguments: map[string]any{"limit": 10},
	})
	if err != nil || chRes.IsError {
		t.Fatalf("channel.list: err=%v res=%+v", err, chRes)
	}
	var chOut morningmcp.ChannelListOutput
	if err := decodeToolText(chRes, &chOut); err != nil {
		t.Fatalf("decode channel.list: %v", err)
	}
	if chRes.StructuredContent == nil || len(chOut.Items) != 1 || chOut.Items[0].ID != chID || !chOut.Pagination.HasMoreAfter || chOut.Pagination.AfterCursor != "cur-ch-1" {
		t.Fatalf("unexpected channel.list output: %+v", chOut)
	}

	chPage2, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "channel.list",
		Arguments: map[string]any{"after": "cur-ch-1"},
	})
	if err != nil || chPage2.IsError {
		t.Fatalf("channel.list page 2: err=%v res=%+v", err, chPage2)
	}
	var chOut2 morningmcp.ChannelListOutput
	if err := decodeToolText(chPage2, &chOut2); err != nil {
		t.Fatalf("decode channel.list page 2: %v", err)
	}
	if len(chOut2.Items) != 1 || !chOut2.Items[0].Disabled || chOut2.Pagination.HasMoreAfter || !chOut2.Pagination.HasMoreBefore {
		t.Fatalf("unexpected channel.list page 2: %+v", chOut2)
	}

	dirRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "directory.search",
		Arguments: map[string]any{
			"kind":           "contact",
			"channelID":      chID,
			"keyword":        "Alice",
			"includeMembers": true,
			"limit":          20,
		},
	})
	if err != nil || dirRes.IsError {
		t.Fatalf("directory.search: err=%v res=%+v", err, dirRes)
	}
	var dirOut morningmcp.DirectorySearchOutput
	if err := decodeToolText(dirRes, &dirOut); err != nil {
		t.Fatalf("decode directory.search: %v", err)
	}
	wantAliceURI := "morning://channels/" + url.PathEscape(chID) + "/contacts/alice"
	if len(dirOut.Items) != 1 || dirOut.Items[0].SourceID != "alice" || dirOut.Items[0].IdentityURI != wantAliceURI || len(dirOut.Coverage.ExcludedChannels) != 1 || dirOut.Coverage.ExcludedChannels[0].Reason != "remote_directory" {
		t.Fatalf("unexpected directory.search output: %+v", dirOut)
	}

	badDirRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "directory.search",
		Arguments: map[string]any{"kind": "invalid"},
	})
	if err != nil || !badDirRes.IsError {
		t.Fatalf("invalid kind should return tool error: err=%v res=%+v", err, badDirRes)
	}

	sessRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "session.list",
		Arguments: map[string]any{
			"channelID": chID,
			"filter":    map[string]any{"groupID": "grp-1"},
			"limit":     20,
		},
	})
	if err != nil || sessRes.IsError {
		t.Fatalf("session.list: err=%v res=%+v", err, sessRes)
	}
	var sessOut morningmcp.SessionListOutput
	if err := decodeToolText(sessRes, &sessOut); err != nil {
		t.Fatalf("decode session.list: %v", err)
	}
	if len(sessOut.Items) != 1 || sessOut.Items[0].ID != "room/main" || sessOut.Items[0].GroupID != "grp-1" {
		t.Fatalf("unexpected session.list output: %+v", sessOut)
	}

	msgListRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "message.list",
		Arguments: map[string]any{
			"channelID": chID,
			"sessionID": "room/main",
			"start":     "2026-12-05T00:00:00+08:00",
			"end":       "2026-12-06T00:00:00+08:00",
			"senderID":  "alice",
			"type":      "text",
			"keyword":   "needle",
			"source":    "backup",
			"limit":     50,
		},
	})
	if err != nil || msgListRes.IsError {
		t.Fatalf("message.list: err=%v res=%+v", err, msgListRes)
	}
	var msgListOut morningmcp.MessageListOutput
	if err := decodeToolText(msgListRes, &msgListOut); err != nil {
		t.Fatalf("decode message.list: %v", err)
	}
	wantURI := morningmcp.FormatMessageURI(chID, "room/main", "msg/1?v=2")
	if !msgListOut.FromBackup || len(msgListOut.Items) != 1 || msgListOut.Items[0].URI != wantURI || len(msgListOut.Items[0].Media) != 1 || len(msgListOut.Items[0].Submessages) != 1 {
		t.Fatalf("unexpected message.list output: %+v", msgListOut)
	}

	msgGetRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "message.get",
		Arguments: map[string]any{
			"channelID": chID,
			"sessionID": "room/main",
			"messageID": "msg/1?v=2",
		},
	})
	if err != nil || msgGetRes.IsError {
		t.Fatalf("message.get: err=%v res=%+v", err, msgGetRes)
	}
	var msgGetOut morningmcp.MessageGetOutput
	if err := decodeToolText(msgGetRes, &msgGetOut); err != nil {
		t.Fatalf("decode message.get: %v", err)
	}
	if !msgGetOut.FromBackup || msgGetOut.Message.Content != "single message body" || msgGetOut.Message.URI != wantURI {
		t.Fatalf("unexpected message.get output: %+v", msgGetOut)
	}

	msgSearchRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "message.search",
		Arguments: map[string]any{
			"keyword": "needle",
			"source":  "auto",
			"limit":   20,
		},
	})
	if err != nil || msgSearchRes.IsError {
		t.Fatalf("message.search: err=%v res=%+v", err, msgSearchRes)
	}
	var msgSearchOut morningmcp.MessageSearchOutput
	if err := decodeToolText(msgSearchRes, &msgSearchOut); err != nil {
		t.Fatalf("decode message.search: %v", err)
	}
	if len(msgSearchOut.Groups) != 1 || msgSearchOut.Groups[0].ChannelID != chID || msgSearchOut.Groups[0].Mode != "live" || len(msgSearchOut.Groups[0].Items) != 1 || msgSearchOut.Groups[0].Items[0].URI != wantURI || !msgSearchOut.Groups[0].Pagination.HasMore || msgSearchOut.Groups[0].Pagination.AfterCursor != "cur-ms-1" {
		t.Fatalf("unexpected message.search output: %+v", msgSearchOut)
	}
	if !slices.Equal(msgSearchOut.Coverage.LiveSearchedChannels, []string{chID}) || len(msgSearchOut.Coverage.UnsearchedChannels) != 1 || msgSearchOut.Coverage.UnsearchedChannels[0].Reason != "offline_no_backup" {
		t.Fatalf("unexpected message.search coverage: %+v", msgSearchOut.Coverage)
	}

	searchRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "search",
		Arguments: map[string]any{
			"query": "roadmap",
			"kinds": []string{"document", "row"},
			"path":  "/notes",
			"limit": 25,
		},
	})
	if err != nil || searchRes.IsError {
		t.Fatalf("search: err=%v res=%+v", err, searchRes)
	}
	var searchOut morningmcp.SearchOutput
	if err := decodeToolText(searchRes, &searchOut); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if len(searchOut.Items) != 1 || searchOut.Items[0].Title != "Roadmap" || len(searchOut.Items[0].Hits) != 1 {
		t.Fatalf("unexpected search output: %+v", searchOut)
	}

	docRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "doc.read",
		Arguments: map[string]any{"path": "/notes/roadmap"},
	})
	if err != nil || docRes.IsError {
		t.Fatalf("doc.read: err=%v res=%+v", err, docRes)
	}
	var docOut morningmcp.DocReadOutput
	if err := decodeToolText(docRes, &docOut); err != nil {
		t.Fatalf("decode doc.read: %v", err)
	}
	if docOut.ID != "node_doc_1" || docOut.Kind != "document" || docOut.Content == nil || !strings.Contains(*docOut.Content, "Ship v0.5") || docOut.Refs == nil || len(docOut.Refs.Identities) != 1 {
		t.Fatalf("unexpected doc.read output: %+v", docOut)
	}
	if strings.Contains(firstText(docRes), "avatarURL") || strings.Contains(firstText(docRes), "cdn.example.com") {
		t.Fatalf("MCP doc.read must omit avatarURL: %s", firstText(docRes))
	}

	tblListRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "table.list",
		Arguments: map[string]any{"path": "/"},
	})
	if err != nil || tblListRes.IsError {
		t.Fatalf("table.list: err=%v res=%+v", err, tblListRes)
	}
	var tblListOut morningmcp.TableListOutput
	if err := decodeToolText(tblListRes, &tblListOut); err != nil {
		t.Fatalf("decode table.list: %v", err)
	}
	if len(tblListOut.Items) != 1 || tblListOut.Items[0].ID != "node_tbl_1" || tblListOut.Items[0].Name != "客户反馈" || tblListOut.Items[0].Path != "/collections/Discord/客户反馈" || tblListOut.Truncated {
		t.Fatalf("unexpected table.list output: %+v", tblListOut)
	}

	tblQueryRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "table.query",
		Arguments: map[string]any{
			"table":  "/collections/Discord/客户反馈",
			"fields": []string{"fld_title", "fld_status"},
			"limit":  20,
		},
	})
	if err != nil || tblQueryRes.IsError {
		t.Fatalf("table.query: err=%v res=%+v", err, tblQueryRes)
	}
	var tblQueryOut morningmcp.TableQueryOutput
	if err := decodeToolText(tblQueryRes, &tblQueryOut); err != nil {
		t.Fatalf("decode table.query: %v", err)
	}
	if tblQueryOut.TableID != "node_tbl_1" || len(tblQueryOut.Fields) != 2 || tblQueryOut.Fields[0].Name != "Title" || len(tblQueryOut.Items) != 1 || tblQueryOut.Items[0].RowID != "row_1" || tblQueryOut.Items[0].Values["Title"] != "Checkout issue" || tblQueryOut.Refs == nil || tblQueryOut.Refs.Options["opt_open"].Name != "Open" || len(tblQueryOut.Refs.Identities) != 1 {
		t.Fatalf("unexpected table.query output: %+v", tblQueryOut)
	}
	if strings.Contains(firstText(tblQueryRes), "avatarURL") || strings.Contains(firstText(tblQueryRes), "cdn.example.com") {
		t.Fatalf("MCP table.query must omit avatarURL: %s", firstText(tblQueryRes))
	}

	readRes, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: wantURI})
	if err != nil {
		t.Fatalf("ReadResource(%q): %v", wantURI, err)
	}
	if len(readRes.Contents) != 1 || readRes.Contents[0].MIMEType != "application/json" || readRes.Contents[0].URI != wantURI {
		t.Fatalf("unexpected ReadResource contents: %+v", readRes.Contents)
	}
	var resourceMsg morningmcp.MessageGetOutput
	if err := json.Unmarshal([]byte(readRes.Contents[0].Text), &resourceMsg); err != nil {
		t.Fatalf("decode resource JSON: %v", err)
	}
	if resourceMsg.Message.Content != "single message body" || resourceMsg.Message.SessionID != "room/main" || resourceMsg.Message.ID != "msg/1?v=2" {
		t.Fatalf("unexpected resource payload: %+v", resourceMsg)
	}

	discordURI := morningmcp.FormatMessageURI(chID, "12345678@group", "msg:42=ok")
	discordRes, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: discordURI})
	if err != nil || len(discordRes.Contents) != 1 || !strings.Contains(discordRes.Contents[0].Text, "discord room msg") {
		t.Fatalf("ReadResource(%q): err=%v res=%+v", discordURI, err, discordRes)
	}
}

func TestServerErrorsAndResourceValidation(t *testing.T) {
	t.Parallel()
	chID := string(base.NewChannelID())
	fixture := &recordingMorningServer{channelID: chID}
	client := startSocketPlatform(t, fixture.handler())
	session := connectInMemory(t, morningmcp.NewServer(morningmcp.NewPlatformBackend(client)))

	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"mutually exclusive cursors", "channel.list", map[string]any{"after": "a", "before": "b"}, "morningmcp.invalid_argument"},
		{"limit zero", "channel.list", map[string]any{"limit": 0}, "morningmcp.invalid_argument"},
		{"limit too high", "channel.list", map[string]any{"limit": 501}, "morningmcp.invalid_argument"},
		{"invalid source", "message.list", map[string]any{"channelID": chID, "sessionID": "room/main", "source": "live"}, "morningmcp.invalid_argument"},
		{"invalid search kind", "search", map[string]any{"query": "roadmap", "kinds": []string{"messages"}}, "morningmcp.invalid_argument"},
		{"removed setting search kind", "search", map[string]any{"query": "roadmap", "kinds": []string{"setting"}}, "morningmcp.invalid_argument"},
		{"blank search query", "search", map[string]any{"query": "   "}, "morningmcp.invalid_argument"},
		{"empty message.search keyword", "message.search", map[string]any{"keyword": ""}, "morningmcp.invalid_argument"},
		{"message.search invalid source", "message.search", map[string]any{"keyword": "hi", "source": "invalid"}, "morningmcp.invalid_argument"},
		{"message.search subsession without session", "message.search", map[string]any{"keyword": "hi", "channelIDs": []string{chID}, "subsessionID": "sub1"}, "morningmcp.invalid_argument"},
		{"message.search limit too high", "message.search", map[string]any{"keyword": "hi", "limit": 101}, "morningmcp.invalid_argument"},
		{"missing message 404", "message.get", map[string]any{"channelID": chID, "sessionID": "room/main", "messageID": "missing"}, "morningcli.platform_not_found"},
		{"doc.read neither path nor nodeID", "doc.read", map[string]any{}, "morningmcp.invalid_argument"},
		{"doc.read both path and nodeID", "doc.read", map[string]any{"path": "/notes/roadmap", "nodeID": "node_doc_1"}, "morningmcp.invalid_argument"},
		{"doc.read relative path", "doc.read", map[string]any{"path": "notes/roadmap"}, "morningmcp.invalid_argument"},
		{"doc.read missing 404", "doc.read", map[string]any{"path": "/notes/missing"}, "morningcli.platform_not_found"},
		{"table.list relative path", "table.list", map[string]any{"path": "collections"}, "morningmcp.invalid_argument"},
		{"table.list limit too high", "table.list", map[string]any{"limit": 101}, "morningmcp.invalid_argument"},
		{"table.query empty table", "table.query", map[string]any{"table": "  "}, "morningmcp.invalid_argument"},
		{"table.query on document path", "table.query", map[string]any{"table": "/notes/roadmap"}, "morningmcp.invalid_argument"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatalf("expected tool-level isError, got protocol error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected IsError=true, got %+v", res)
			}
			if res.StructuredContent != nil {
				t.Fatalf("error result must omit structuredContent, got %+v", res.StructuredContent)
			}
			text := firstText(res)
			if !strings.Contains(text, tc.want) {
				t.Fatalf("error text = %q, want substring %q", text, tc.want)
			}
		})
	}

	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "nonexistent.tool"}); err == nil {
		t.Fatal("expected protocol error for unknown tool")
	}

	badURIs := []string{
		"https://channels/" + chID + "/sessions/s1/messages/m1",
		"morning://files/node_01",
		"morning://channels/" + chID + "/sessions/s1/messages/m1?extra=1",
		"morning://channels/" + chID + "/sessions/s1/messages/m1#frag",
		"morning://channels/" + chID + "/sessions/%2e%2e/messages/m1",
		"morning://channels/" + chID + "/sessions/a%2F..%2Fb/messages/m1",
		"morning://channels/" + chID + "/sessions/..%5Cetc/messages/m1",
		"morning://channels/" + chID + "%2Fbad/sessions/s1/messages/m1",
		"morning://channels/" + chID + "/sessions/s1/messages/m1/extra",
		"morning://channels//sessions/s1/messages/m1",
		"morning://channels/" + chID + "/sessions/room%2Fmain/messages/missing-404",
	}
	for _, uri := range badURIs {
		t.Run("bad-uri:"+uri, func(t *testing.T) {
			_, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
			if err == nil {
				t.Fatalf("expected error for URI %q", uri)
			}
			var rpcErr *jsonrpc.Error
			if !stderrors.As(err, &rpcErr) {
				t.Fatalf("expected jsonrpc.Error for URI %q, got %T (%v)", uri, err, err)
			}
			if rpcErr.Code != jsonrpc.CodeInvalidParams {
				t.Fatalf("URI %q code = %d, want %d (%v)", uri, rpcErr.Code, jsonrpc.CodeInvalidParams, rpcErr)
			}
		})
	}

	fixture.mu.Lock()
	fixture.offline = true
	fixture.mu.Unlock()
	offlineRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "channel.list"})
	if err != nil || !offlineRes.IsError || !strings.Contains(firstText(offlineRes), "morningcli.platform_unavailable") {
		t.Fatalf("offline error: err=%v res=%+v", err, offlineRes)
	}
}

func TestUnauthorizedRedactsAPIKey(t *testing.T) {
	t.Parallel()
	const wrongSecret = "sk-super-secret-do-not-leak"
	fixture := &recordingMorningServer{channelID: string(base.NewChannelID()), apiKey: "expected-key"}
	srv := httptest.NewServer(fixture.handler())
	t.Cleanup(srv.Close)

	client, err := platform.New(srv.URL, wrongSecret)
	if err != nil {
		t.Fatalf("platform.New: %v", err)
	}
	t.Cleanup(client.Close)
	session := connectInMemory(t, morningmcp.NewServer(morningmcp.NewPlatformBackend(client)))

	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "channel.list"})
	if err != nil || !res.IsError {
		t.Fatalf("expected isError on 401, got err=%v res=%+v", err, res)
	}
	text := firstText(res)
	if strings.Contains(text, wrongSecret) {
		t.Fatalf("API key leaked in tool error text: %q", text)
	}
	if !strings.Contains(text, "morningcli.platform_unauthenticated") {
		t.Fatalf("expected unauthenticated code, got %q", text)
	}
}

func TestRunStdioStdoutContainsOnlyJSONRPCFrames(t *testing.T) {
	t.Parallel()
	chID := string(base.NewChannelID())
	fixture := &recordingMorningServer{channelID: chID}
	client := startSocketPlatform(t, fixture.handler())

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var stdoutCapture bytes.Buffer
	tapWriter := io.MultiWriter(s2cW, &stdoutCapture)

	serverDone := make(chan error, 1)
	go func() {
		err := morningmcp.RunStdio(t.Context(), morningmcp.NewPlatformBackend(client), c2sR, tapWriter)
		_ = s2cW.Close()
		serverDone <- err
	}()

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: "1.0.0"}, nil)
	session, err := mcpClient.Connect(t.Context(), &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("stdio connect: %v", err)
	}

	if _, err := session.ListTools(t.Context(), nil); err != nil {
		t.Fatalf("stdio ListTools: %v", err)
	}
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "channel.list"}); err != nil {
		t.Fatalf("stdio CallTool success: %v", err)
	}
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "channel.list", Arguments: map[string]any{"after": "a", "before": "b"}}); err != nil {
		t.Fatalf("stdio CallTool error: %v", err)
	}
	if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: morningmcp.FormatMessageURI(chID, "room/main", "msg/1?v=2")}); err != nil {
		t.Fatalf("stdio ReadResource: %v", err)
	}

	_ = session.Close()
	if err := <-serverDone; err != nil && !stderrors.Is(err, context.Canceled) {
		t.Fatalf("RunStdio exit: %v", err)
	}

	scanner := bufio.NewScanner(&stdoutCapture)
	frames := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("non-JSON line on stdout: %q (%v)", line, err)
		}
		if frame["jsonrpc"] != "2.0" {
			t.Fatalf("non-JSON-RPC 2.0 frame on stdout: %q", line)
		}
		frames++
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan stdout: %v", err)
	}
	if frames < 5 {
		t.Fatalf("expected at least 5 JSON-RPC frames on stdout, got %d", frames)
	}
}

func TestTableListTruncationBoundaries(t *testing.T) {
	t.Parallel()

	type nodeEntry struct {
		ID   string `json:"id"`
		Path string `json:"path"`
		Kind string `json:"kind"`
		ETag string `json:"etag"`
	}

	serveTree := func(t *testing.T, tree map[string][]nodeEntry) *mcp.ClientSession {
		t.Helper()
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v1/workspace/files/list" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"common.not_found","message":"not found"}`))
				return
			}
			dir := r.URL.Query().Get("path")
			after := r.URL.Query().Get("after")
			entries := tree[dir]
			start := 0
			if after != "" {
				start = len(entries)
				for i, entry := range entries {
					parts := strings.Split(entry.Path, "/")
					if parts[len(parts)-1] == after {
						start = i + 1
						break
					}
				}
			}
			page := entries[start:]
			if len(page) > 100 {
				page = page[:100]
			}
			raw, err := json.Marshal(struct {
				Code string      `json:"code"`
				Data []nodeEntry `json:"data"`
			}{Code: "ok", Data: page})
			if err != nil {
				t.Errorf("marshal tree page: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(raw)
		})
		client := startSocketPlatform(t, handler)
		return connectInMemory(t, morningmcp.NewServer(morningmcp.NewPlatformBackend(client)))
	}

	t.Run("exact_100_dirs_not_truncated", func(t *testing.T) {
		tree := map[string][]nodeEntry{}
		rootChildren := make([]nodeEntry, 0, 99)
		for i := 1; i <= 99; i++ {
			p := fmt.Sprintf("/d%03d", i)
			rootChildren = append(rootChildren, nodeEntry{ID: fmt.Sprintf("dir_%03d", i), Path: p, Kind: "directory", ETag: "e"})
		}
		tree["/"] = rootChildren
		tree["/d001"] = []nodeEntry{{ID: "tbl_1", Path: "/d001/t1", Kind: "table", ETag: "et1"}}
		tree["/d099"] = []nodeEntry{{ID: "tbl_99", Path: "/d099/t99", Kind: "table", ETag: "et99"}}

		session := serveTree(t, tree)
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      "table.list",
			Arguments: map[string]any{"path": "/"},
		})
		if err != nil || res.IsError {
			t.Fatalf("table.list: err=%v res=%+v", err, res)
		}
		var out morningmcp.TableListOutput
		if err := decodeToolText(res, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(out.Items) != 2 || out.Truncated {
			t.Fatalf("expected 2 items and truncated=false, got %+v", out)
		}
		if strings.Contains(firstText(res), `"truncated"`) {
			t.Fatalf("expected truncated field omitted when false, got %s", firstText(res))
		}
	})

	t.Run("over_100_dirs_truncated", func(t *testing.T) {
		tree := map[string][]nodeEntry{}
		rootChildren := make([]nodeEntry, 0, 100)
		for i := 1; i <= 100; i++ {
			p := fmt.Sprintf("/d%03d", i)
			rootChildren = append(rootChildren, nodeEntry{ID: fmt.Sprintf("dir_%03d", i), Path: p, Kind: "directory", ETag: "e"})
		}
		tree["/"] = rootChildren
		tree["/d001"] = []nodeEntry{{ID: "tbl_1", Path: "/d001/t1", Kind: "table", ETag: "et1"}}
		tree["/d100"] = []nodeEntry{{ID: "tbl_100", Path: "/d100/t100", Kind: "table", ETag: "et100"}}

		session := serveTree(t, tree)
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      "table.list",
			Arguments: map[string]any{"path": "/"},
		})
		if err != nil || res.IsError {
			t.Fatalf("table.list: err=%v res=%+v", err, res)
		}
		var out morningmcp.TableListOutput
		if err := decodeToolText(res, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(out.Items) != 1 || out.Items[0].ID != "tbl_1" || !out.Truncated {
			t.Fatalf("expected 1 item (tbl_1) and truncated=true, got %+v", out)
		}
	})

	t.Run("limit_truncation_and_exact_fit", func(t *testing.T) {
		tree := map[string][]nodeEntry{
			"/": {
				{ID: "tbl_1", Path: "/t1", Kind: "table", ETag: "e1"},
				{ID: "tbl_2", Path: "/t2", Kind: "table", ETag: "e2"},
				{ID: "dir_a", Path: "/a", Kind: "directory", ETag: "ea"},
			},
			"/a": {
				{ID: "tbl_3", Path: "/a/t3", Kind: "table", ETag: "e3"},
			},
		}
		session := serveTree(t, tree)

		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      "table.list",
			Arguments: map[string]any{"path": "/", "limit": 2},
		})
		if err != nil || res.IsError {
			t.Fatalf("table.list(limit=2): err=%v res=%+v", err, res)
		}
		var out morningmcp.TableListOutput
		if err := decodeToolText(res, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(out.Items) != 2 || !out.Truncated {
			t.Fatalf("expected 2 items and truncated=true, got %+v", out)
		}

		res, err = session.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      "table.list",
			Arguments: map[string]any{"path": "/", "limit": 3},
		})
		if err != nil || res.IsError {
			t.Fatalf("table.list(limit=3): err=%v res=%+v", err, res)
		}
		out = morningmcp.TableListOutput{}
		if err := decodeToolText(res, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(out.Items) != 3 || out.Truncated {
			t.Fatalf("expected 3 items and truncated=false, got %+v", out)
		}
		if strings.Contains(firstText(res), `"truncated"`) {
			t.Fatalf("expected truncated field omitted when false, got %s", firstText(res))
		}
	})
}

func decodeToolText(res *mcp.CallToolResult, target any) error {
	return json.Unmarshal([]byte(firstText(res)), target)
}

func firstText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			return text.Text
		}
	}
	return ""
}
