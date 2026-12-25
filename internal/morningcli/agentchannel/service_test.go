package agentchannel

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/query/querytest"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/id"
)

const testScope = "tester@example"

func fixtureSources(st *store.Store) map[string]query.SourceReader {
	sources := make(map[string]query.SourceReader)
	for _, agent := range []string{"claude", "codex", "pi", "agy", "test"} {
		sources[agent] = &querytest.Reader{Store: st, Agent: agent}
	}
	return sources
}

// newReader creates a temporary morning-cli index and returns a usable read-only projection.
func newReader(t *testing.T) (*store.Store, *query.Reader) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	home := t.TempDir()
	local, err := store.Open(context.Background(), home, testScope, zerolog.Nop(), store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	reader, err := query.Open(context.Background(), local, fixtureSources(local), nil, zerolog.Nop())
	if err != nil {
		_ = local.Close()
		t.Fatalf("query.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = local.Close()
	})
	return local, reader
}

// commit writes session and message projections; payload uses the Channel JSON contract.
func commit(t *testing.T, local *store.Store, sessionID string, messages ...channelmodel.Message) {
	t.Helper()
	if _, err := querytest.CommitFixtures(context.Background(), local, querytest.FixtureSession{
		Agent:    "claude",
		ID:       sessionID,
		CWD:      "/repo/a",
		Payload:  []byte(`{"agent":"claude","nativeSessionID":"native","cwd":"/repo/a","title":"Demo","updatedAt":"2026-01-01T00:00:00Z"}`),
		Messages: messages,
	}); err != nil {
		t.Fatalf("CommitFixtures: %v", err)
	}
}

// newService starts an SDK used only for local routing, without connecting to morning.
func newService(t *testing.T, reader *query.Reader, home string) *httptest.Server {
	t.Helper()
	service, err := New(Options{
		Agent:     "claude",
		Home:      home,
		Server:    "http://127.0.0.1:9",
		AccountID: testScope,
		Reader:    reader,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server := httptest.NewServer(service)
	t.Cleanup(server.Close)
	return server
}

type toolItem struct {
	Name        string         `json:"name"`
	ReadOnly    bool           `json:"readOnly"`
	InputSchema jsontext.Value `json:"inputSchema"`
	Stream      bool           `json:"stream"`
	Timeout     int            `json:"timeoutSeconds"`
}

// callTool calls a tool directly through the SDK's local /call route.
func callTool(t *testing.T, server *httptest.Server, name string, arguments string) (int, jsontext.Value) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"callID":    id.NewTypeID("call"),
		"name":      name,
		"arguments": jsontext.Value(arguments),
	})
	if err != nil {
		t.Fatalf("marshal call: %v", err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/call", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var envelope struct {
		Code *string        `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return response.StatusCode, envelope.Data
}

func TestToolDeclarationsAreReadOnlyAndFiltered(t *testing.T) {
	t.Parallel()
	_, reader := newReader(t)
	server := newService(t, reader, t.TempDir())

	response, err := http.Get(server.URL + "/tools")
	if err != nil {
		t.Fatalf("GET /tools: %v", err)
	}
	defer response.Body.Close()
	var listed struct {
		Data struct {
			Items []toolItem `json:"items"`
		} `json:"data"`
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read tools: %v", err)
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatalf("decode tools: %v", err)
	}
	names := make([]string, 0, len(listed.Data.Items))
	for _, item := range listed.Data.Items {
		names = append(names, item.Name)
		if !item.ReadOnly || item.Stream {
			t.Fatalf("tool %+v is not read-only JSON", item)
		}
	}
	slices.Sort(names)
	want := []string{
		"channel.info", "file.resolve", "message.estimate", "message.get", "message.list",
		"message.search", "session.get", "session.list", "submessage.list", "subsession.get",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	for _, item := range listed.Data.Items {
		if item.Name != "session.list" {
			continue
		}
		var schema struct {
			Properties struct {
				Filter struct {
					Properties struct {
						CWD struct {
							Type      string `json:"type"`
							MinLength int    `json:"minLength"`
						} `json:"cwd"`
					} `json:"properties"`
					AdditionalProperties *bool `json:"additionalProperties"`
				} `json:"filter"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(item.InputSchema, &schema); err != nil {
			t.Fatalf("decode filter schema: %v", err)
		}
		if schema.Properties.Filter.Properties.CWD.Type != "string" || schema.Properties.Filter.Properties.CWD.MinLength != 1 {
			t.Fatalf("filter cwd schema = %+v", schema.Properties.Filter.Properties.CWD)
		}
		if schema.Properties.Filter.AdditionalProperties == nil || *schema.Properties.Filter.AdditionalProperties {
			t.Fatal("filter schema must reject unknown properties")
		}
	}
}

func TestToolsReadLocalIndex(t *testing.T) {
	t.Parallel()
	local, reader := newReader(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	commit(t, local, "session-alpha", channelmodel.Message{
		ID: "message-alpha", SessionID: "session-alpha", SenderID: "user", Type: "text", Content: "hello world", Time: at,
	})
	server := newService(t, reader, t.TempDir())

	status, data := callTool(t, server, "session.list", `{"limit":10,"filter":{"cwd":"/repo/a"}}`)
	if status != http.StatusOK {
		t.Fatalf("session.list status = %d (%s)", status, data)
	}
	var sessions struct {
		Items []channelmodel.Session `json:"items"`
		Total *int64                 `json:"total"`
	}
	if err := json.Unmarshal(data, &sessions); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(sessions.Items) != 1 || sessions.Items[0].ID != "session-alpha" || sessions.Total == nil || *sessions.Total != 1 {
		t.Fatalf("sessions = %+v", sessions)
	}

	status, data = callTool(t, server, "message.list", `{"sessionID":"session-alpha","limit":10}`)
	if status != http.StatusOK {
		t.Fatalf("message.list status = %d (%s)", status, data)
	}
	var messages struct {
		Items []channelmodel.Message `json:"items"`
	}
	if err := json.Unmarshal(data, &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if len(messages.Items) != 1 || messages.Items[0].Content != "hello world" || messages.Items[0].SessionID != "session-alpha" {
		t.Fatalf("messages = %+v", messages)
	}

	status, data = callTool(t, server, "message.estimate", `{"sessionID":"session-alpha","g":"day"}`)
	if status != http.StatusOK {
		t.Fatalf("message.estimate status = %d (%s)", status, data)
	}
	var estimate channelmodel.MessageEstimate
	if err := json.Unmarshal(data, &estimate); err != nil {
		t.Fatalf("decode estimate: %v", err)
	}
	if estimate.G != "day" || estimate.Total.Messages != 1 || estimate.Total.TextBytes != int64(len("hello world")) || len(estimate.Items) != 1 {
		t.Fatalf("estimate = %+v", estimate)
	}

	status, data = callTool(t, server, "message.search", `{"sessionID":"session-alpha","keyword":"world"}`)
	if status != http.StatusOK {
		t.Fatalf("message.search status = %d (%s)", status, data)
	}
	var hits struct {
		Items []channelmodel.Message `json:"items"`
	}
	if err := json.Unmarshal(data, &hits); err != nil {
		t.Fatalf("decode search hits: %v", err)
	}
	if len(hits.Items) != 1 || hits.Items[0].ID != "message-alpha" {
		t.Fatalf("search hits = %+v", hits)
	}

	status, _ = callTool(t, server, "message.list", `{"sessionID":"session-alpha","keyword":"hello"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("message.list keyword status = %d, want 400", status)
	}

	status, _ = callTool(t, server, "message.get", `{"sessionID":"session-alpha","messageID":"missing"}`)
	if status != http.StatusNotFound {
		t.Fatalf("missing message status = %d, want 404", status)
	}

	status, _ = callTool(t, server, "session.list", `{"filter":{"agent":"claude"}}`)
	if status != http.StatusBadRequest {
		t.Fatalf("deprecated agent filter status = %d, want 400", status)
	}
}

func TestChannelSelfIDFiltersProjectedUserMessages(t *testing.T) {
	t.Parallel()
	local, reader := newReader(t)
	write, err := querytest.CommitSession(t.Context(), local, &provider.Session{
		Agent: "claude", NativeID: "root",
		Threads: []*provider.Thread{{NativeID: "root", Inputs: []provider.Input{{NativeID: "input", Text: "hello", Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}, Turns: []provider.Turn{{NativeID: "reply", Time: time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC), Status: provider.StatusSucceeded, Blocks: []provider.Block{{NativeID: "reply.0", Type: "text", Text: "assistant reply"}}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := write.OwnerID
	server := newService(t, reader, t.TempDir())
	status, data := callTool(t, server, "channel.info", `{}`)
	var info channelmodel.ChannelInfo
	if err := json.Unmarshal(data, &info); err != nil || status != http.StatusOK || info.SelfID == nil {
		t.Fatalf("channel.info = %d %s (%v)", status, data, err)
	}
	if *info.SelfID != "user:"+testScope {
		t.Fatalf("self ID = %q, want fixed user identity", *info.SelfID)
	}
	status, data = callTool(t, server, "message.list", `{"sessionID":"claude:root"}`)
	var all channelmodel.MessagePage
	if err := json.Unmarshal(data, &all); err != nil || status != http.StatusOK || len(all.Items) != 2 || all.Items[1].SenderID != "agent:claude" {
		t.Fatalf("unfiltered messages = %d %s (%v), want user and assistant", status, data, err)
	}
	args, err := json.Marshal(map[string]any{"sessionID": sessionID, "senderID": *info.SelfID})
	if err != nil {
		t.Fatal(err)
	}
	status, data = callTool(t, server, "message.list", string(args))
	var page channelmodel.MessagePage
	if err := json.Unmarshal(data, &page); err != nil || status != http.StatusOK || len(page.Items) != 1 {
		t.Fatalf("self messages = %d %s (%v)", status, data, err)
	}
	if !page.Items[0].IsSelf || page.Items[0].Content != "hello" || page.Items[0].SenderID != "user:"+testScope {
		t.Fatalf("projected self message = %+v", page.Items[0])
	}
}

func TestToolRecordTooLargeMapsToReason(t *testing.T) {
	t.Parallel()
	local, reader := newReader(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	commit(t, local, "session-huge", channelmodel.Message{
		ID: "message-huge", SessionID: "session-huge", Type: "text",
		Content: strings.Repeat("x", 3600<<10), Time: at,
	})
	server := newService(t, reader, t.TempDir())

	status, data := callTool(t, server, "message.list", `{"sessionID":"session-huge"}`)
	if status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (%s)", status, data)
	}
	var failure struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(data, &failure); err != nil || failure.Reason != "record_too_large" {
		t.Fatalf("data = %s, want reason record_too_large", data)
	}
	if reader.RecordTooLargeCount() == 0 {
		t.Fatal("record_too_large diagnostic counter was not incremented")
	}
}

func TestFilesServeControlledIDsWithRange(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dir := filepath.Join(home, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	fileID := id.NewTypeID("file")
	content := []byte("0123456789")
	if err := os.WriteFile(filepath.Join(dir, fileID), content, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	server := newService(t, nil, home)

	response, err := http.Get(server.URL + "/files/" + fileID + ".txt/name.txt")
	if err != nil {
		t.Fatalf("GET file: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("GET = %d %q", response.StatusCode, body)
	}
	if response.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Accept-Ranges = %q", response.Header.Get("Accept-Ranges"))
	}

	head, err := http.Head(server.URL + "/files/" + fileID)
	if err != nil {
		t.Fatalf("HEAD file: %v", err)
	}
	head.Body.Close()
	if head.StatusCode != http.StatusOK || head.ContentLength != int64(len(content)) {
		t.Fatalf("HEAD = %d length %d", head.StatusCode, head.ContentLength)
	}

	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/files/"+fileID, nil)
	request.Header.Set("Range", "bytes=2-4")
	ranged, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Range: %v", err)
	}
	rangedBody, _ := io.ReadAll(ranged.Body)
	ranged.Body.Close()
	if ranged.StatusCode != http.StatusPartialContent || string(rangedBody) != "234" {
		t.Fatalf("Range = %d %q", ranged.StatusCode, rangedBody)
	}

	for _, path := range []string{"/files/file_missing", "/files/..%2F..%2Fetc%2Fpasswd"} {
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", path, response.StatusCode)
		}
	}
}

func TestFileResolveReportsControlledResults(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dir := filepath.Join(home, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	fileID := id.NewTypeID("file")
	if err := os.WriteFile(filepath.Join(dir, fileID), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	server := newService(t, nil, home)
	refs := []string{
		"media://" + fileID,
		"media://" + fileID + ".txt/name.txt",
		"media://" + id.NewTypeID("file"),
		"media://other/not-a-file",
	}
	arguments, _ := json.Marshal(map[string]any{"refs": refs})
	status, data := callTool(t, server, "file.resolve", string(arguments))
	if status != http.StatusOK {
		t.Fatalf("file.resolve status = %d (%s)", status, data)
	}
	var result struct {
		Items []resolveItem `json:"items"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(result.Items) != len(refs) {
		t.Fatalf("items = %d, want %d", len(result.Items), len(refs))
	}
	for index, item := range result.Items {
		if item.Ref != refs[index] {
			t.Fatalf("item %d ref = %q", index, item.Ref)
		}
	}
	if result.Items[0].Error != "" || result.Items[1].Error != "" {
		t.Fatalf("existing files failed to resolve: %+v", result.Items[:2])
	}
	if result.Items[2].Error != "not_found" {
		t.Fatalf("missing file error = %q", result.Items[2].Error)
	}
	if result.Items[3].Error != "invalid" {
		t.Fatalf("foreign ref error = %q", result.Items[3].Error)
	}
}

func TestDisplayNameUsesHost(t *testing.T) {
	t.Parallel()
	if got := DisplayName("user@example-host"); got != "example-host" {
		t.Fatalf("DisplayName = %q", got)
	}
	if got := DisplayName("explicit-account"); got != "explicit-account" {
		t.Fatalf("DisplayName = %q", got)
	}
}

func TestDetailToolsEnforceRecordLimit(t *testing.T) {
	t.Parallel()
	local, reader := newReader(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	huge := strings.Repeat("x", 4<<20)
	sessionPayload, _ := json.Marshal(map[string]any{"agent": "claude", "nativeSessionID": "native-huge", "title": huge, "updatedAt": at.Format(time.RFC3339Nano)})
	subsessionPayload, _ := json.Marshal(map[string]any{"depth": 1, "evidence": huge})
	if _, err := querytest.CommitFixtures(context.Background(), local,
		querytest.FixtureSession{
			Agent:    "claude",
			ID:       "session-alpha",
			NativeID: "native",
			Payload:  []byte(`{"agent":"claude","nativeSessionID":"native","title":"Demo","updatedAt":"2026-01-01T00:00:00Z"}`),
			Messages: []channelmodel.Message{{
				ID: "message-huge", SessionID: "session-alpha", SenderID: "user", Type: "text",
				Content: strings.Repeat("x", 3600<<10), Time: at,
				Media: []channelmodel.Media{}, Mentions: []channelmodel.Mention{},
			}},
			Subsessions: []store.SubsessionWrite{{
				ID: "thread-huge", NativeID: "thread-huge",
				AnchorMessageID: "message-huge", Name: "thread", ReplyCount: 1, Payload: subsessionPayload,
			}},
		},
		querytest.FixtureSession{
			Agent:    "claude",
			ID:       "session-huge",
			NativeID: "native-huge",
			Payload:  sessionPayload,
			Messages: []channelmodel.Message{{
				ID: "message-small", SessionID: "session-huge", SenderID: "user", Type: "text",
				Content: "ok", Time: at,
			}},
		},
	); err != nil {
		t.Fatalf("CommitFixtures: %v", err)
	}
	server := newService(t, reader, t.TempDir())

	calls := []struct {
		name string
		args string
	}{
		{"message.list", `{"sessionID":"session-alpha"}`},
		{"message.get", `{"sessionID":"session-alpha","messageID":"message-huge"}`},
		{"session.list", `{"limit":10}`},
		{"session.get", `{"sessionID":"session-huge"}`},
		{"subsession.get", `{"sessionID":"session-alpha","subsessionID":"thread-huge"}`},
	}
	for _, call := range calls {
		status, data := callTool(t, server, call.name, call.args)
		if status != http.StatusInternalServerError {
			t.Fatalf("%s status = %d, want 500 (%s)", call.name, status, data)
		}
		var failure struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(data, &failure); err != nil || failure.Reason != "record_too_large" {
			t.Fatalf("%s data = %s, want reason record_too_large", call.name, data)
		}
	}
	if reader.RecordTooLargeCount() != int64(len(calls)) {
		t.Fatalf("record too large count = %d, want %d", reader.RecordTooLargeCount(), len(calls))
	}
}

func TestFilesRejectSymlinkedParentAndLeaf(t *testing.T) {
	t.Parallel()
	fileID := id.NewTypeID("file")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, fileID), []byte("outside secret"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	outsideHome := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(outsideHome, "files")); err != nil {
		t.Fatalf("symlink files: %v", err)
	}
	server := newService(t, nil, outsideHome)
	response, err := http.Get(server.URL + "/files/" + fileID)
	if err != nil {
		t.Fatalf("GET parent link: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound || bytes.Contains(body, []byte("outside secret")) {
		t.Fatalf("parent link = %d %q", response.StatusCode, body)
	}

	leafHome := t.TempDir()
	dir := filepath.Join(leafHome, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, fileID), filepath.Join(dir, fileID)); err != nil {
		t.Fatalf("symlink leaf: %v", err)
	}
	server = newService(t, nil, leafHome)
	response, err = http.Get(server.URL + "/files/" + fileID)
	if err != nil {
		t.Fatalf("GET leaf link: %v", err)
	}
	body, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound || bytes.Contains(body, []byte("outside secret")) {
		t.Fatalf("leaf link = %d %q", response.StatusCode, body)
	}
}

func TestFilesRejectInsideRootSymlinksAndDirectories(t *testing.T) {
	t.Parallel()
	fileID := id.NewTypeID("file")

	t.Run("inside-root symlink on files directory", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		realDir := filepath.Join(home, "real-files")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(realDir, fileID), []byte("inside secret"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink("real-files", filepath.Join(home, "files")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		server := newService(t, nil, home)
		response, err := http.Get(server.URL + "/files/" + fileID)
		if err != nil {
			t.Fatalf("GET inside parent link: %v", err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound || bytes.Contains(body, []byte("inside secret")) {
			t.Fatalf("inside parent link = %d %q", response.StatusCode, body)
		}
	})

	t.Run("inside-root symlink on leaf file", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		dir := filepath.Join(home, "files")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		target := filepath.Join(dir, id.NewTypeID("file"))
		if err := os.WriteFile(target, []byte("inside leaf target"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(filepath.Base(target), filepath.Join(dir, fileID)); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		server := newService(t, nil, home)
		response, err := http.Get(server.URL + "/files/" + fileID)
		if err != nil {
			t.Fatalf("GET inside leaf link: %v", err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound || bytes.Contains(body, []byte("inside leaf target")) {
			t.Fatalf("inside leaf link = %d %q", response.StatusCode, body)
		}
	})

	t.Run("directory target rejected", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		dirTarget := filepath.Join(home, "files", fileID)
		if err := os.MkdirAll(dirTarget, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		server := newService(t, nil, home)
		response, err := http.Get(server.URL + "/files/" + fileID)
		if err != nil {
			t.Fatalf("GET directory target: %v", err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("directory target = %d, want 404", response.StatusCode)
		}
	})
}

func TestFilesRejectAtomicLeafSwap(t *testing.T) {
	t.Parallel()
	fileID := id.NewTypeID("file")
	home := t.TempDir()
	dir := filepath.Join(home, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	leaf := filepath.Join(dir, fileID)
	if err := os.WriteFile(leaf, []byte("inside"), 0o600); err != nil {
		t.Fatalf("write inside: %v", err)
	}
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("outside secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	server := newService(t, nil, home)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			temp := filepath.Join(dir, ".swap")
			if err := os.Symlink(secret, temp); err != nil {
				continue
			}
			if err := os.Rename(temp, leaf); err != nil {
				_ = os.Remove(temp)
				continue
			}
			temp = filepath.Join(dir, ".swap")
			if err := os.WriteFile(temp, []byte("inside"), 0o600); err != nil {
				continue
			}
			_ = os.Rename(temp, leaf)
		}
	}()
	for index := range 200 {
		response, err := http.Get(server.URL + "/files/" + fileID)
		if err != nil {
			t.Fatalf("GET %d: %v", index, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode == http.StatusOK && string(body) != "inside" {
			close(stop)
			<-done
			t.Fatalf("iteration %d leaked %q", index, body)
		}
	}
	close(stop)
	<-done
}

func TestFileResolveAndFilesPreserveDescription(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dir := filepath.Join(home, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	fileID := id.NewTypeID("file")
	content := []byte("png-bytes")
	if err := os.WriteFile(filepath.Join(dir, fileID), content, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	for _, origin := range []string{"http://127.0.0.1:8080", "https://public.example.com"} {
		t.Run(origin, func(t *testing.T) {
			service, err := New(Options{Agent: "claude", Home: home, Server: origin, AccountID: testScope})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			server := httptest.NewServer(service)
			defer server.Close()

			response, err := http.Get(server.URL + "/files/" + fileID + ".png/image.png?token=abc")
			if err != nil {
				t.Fatalf("GET file: %v", err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
				t.Fatalf("GET = %d %q", response.StatusCode, body)
			}
			if got := response.Header.Get("Content-Type"); got != "image/png" {
				t.Fatalf("Content-Type = %q", got)
			}

			arguments, _ := json.Marshal(map[string]any{"refs": []string{"media://" + fileID + ".png/image.png"}})
			status, data := callTool(t, server, "file.resolve", string(arguments))
			if status != http.StatusOK {
				t.Fatalf("file.resolve = %d (%s)", status, data)
			}
			var resolved struct {
				Items []resolveItem `json:"items"`
			}
			if err := json.Unmarshal(data, &resolved); err != nil || len(resolved.Items) != 1 {
				t.Fatalf("decode resolve: %v (%s)", err, data)
			}
			if resolved.Items[0].Ref != "media://"+fileID+".png/image.png" {
				t.Fatalf("description lost: %+v", resolved.Items[0])
			}
			if resolved.Items[0].Error != "" || resolved.Items[0].URL != "" {
				t.Fatalf("resolve item = %+v, want empty url and no error", resolved.Items[0])
			}
		})
	}
}

func TestStateDirectory(t *testing.T) {
	t.Parallel()
	const origin = "http://127.0.0.1:8080"
	newServiceAt := func(t *testing.T, home string) error {
		t.Helper()
		_, err := New(Options{Agent: "claude", Home: home, Server: origin, AccountID: testScope})
		return err
	}
	t.Run("new install uses default permissions", func(t *testing.T) {
		home := t.TempDir()
		if err := newServiceAt(t, home); err != nil {
			t.Fatalf("New: %v", err)
		}
		info, err := os.Stat(filepath.Join(home, "connections"))
		if err != nil || info.Mode().Perm() != testutil.DefaultPermissions(0o755) {
			t.Fatalf("connections = %v, %v", info, err)
		}
	})
	t.Run("wide connections directory", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, "connections")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		if err := newServiceAt(t, home); err != nil {
			t.Fatalf("0755 connections directory: %v", err)
		}
	})
	t.Run("symlinked connections directory", func(t *testing.T) {
		home := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(home, "connections")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := newServiceAt(t, home); err == nil {
			t.Fatal("accepted a symlinked connections directory")
		}
	})
}

func TestSessionToolsExposeIndexingHeaders(t *testing.T) {
	t.Parallel()
	local, reader := newReader(t)
	if err := local.DiscoverPlaceholders(t.Context(), []store.SessionPlaceholder{{ID: "claude:pending", NativeID: "pending", Payload: []byte(`{"agent":"claude","title":"Pending"}`)}}); err != nil {
		t.Fatal(err)
	}
	server := newService(t, reader, t.TempDir())
	for _, name := range []string{"session.list", "session.get"} {
		args := `{"sessionID":"claude:pending"}`
		if name == "session.list" {
			args = `{}`
		}
		status, data := callTool(t, server, name, args)
		if status != http.StatusOK || !bytes.Contains(data, []byte(`"indexingState":"indexing"`)) {
			t.Fatalf("%s: %d %s", name, status, data)
		}
	}
}
