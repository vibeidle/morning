package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/confm"
)

func newTestMCPAPIHandler(channelID, expectedKey string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if expectedKey != "" && r.Header.Get("Authorization") != "Bearer "+expectedKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"common.unauthenticated","message":"Unauthorized"}`))
			return
		}
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /api/v1/channels":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"id":"` + channelID + `","morningID":"mo_01","type":"mock","name":"demo","displayName":"Demo","online":true,"messageBackupEnabled":false}],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		case "GET /api/v1/channels/" + url.PathEscape(channelID) + "/sessions/room%2F1/messages/m1":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"id":"m1","channelID":"` + channelID + `","sessionID":"room/1","senderName":"Bob","type":"text","content":"cli mcp ok","media":[],"mentions":[]}}`))
		case "POST /api/v1/workspace/search":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"kind":"document","title":"Spec","path":"/spec.md","reference":"morning://files/node_01","hits":[{"field":"body","terms":["spec"],"snippet":"spec hit"}]}],"pagination":{"has_more_before":false,"has_more_after":false}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"common.not_found","message":"Not found"}`))
		}
	})
}

// TestMCPCommandLocalSocketAndStdoutHygiene runs serially because it sets MORNING_HOME.
func TestMCPCommandLocalSocketAndStdoutHygiene(t *testing.T) {
	home, err := os.MkdirTemp("", "mmcp-cli-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("MORNING_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	chID := string(base.NewChannelID())
	ln, err := net.Listen("unix", filepath.Join(home, "run", "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: newTestMCPAPIHandler(chID, "")}
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-srvDone; err != nil && err != http.ErrServerClosed {
			t.Errorf("server exit: %v", err)
		}
	})

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var stdoutCapture, stderr bytes.Buffer
	exitCh := make(chan int, 1)
	go func() {
		code := execute(t.Context(), []string{"mcp"}, c2sR, io.MultiWriter(s2cW, &stdoutCapture), &stderr)
		_ = s2cW.Close()
		exitCh <- code
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "cli-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	want := []string{"channel.list", "directory.search", "doc.read", "message.get", "message.list", "message.search", "search", "session.list", "table.list", "table.query"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}

	chRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "channel.list"})
	if err != nil || chRes.IsError {
		t.Fatalf("channel.list: err=%v res=%+v", err, chRes)
	}
	searchRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": "spec"}})
	if err != nil || searchRes.IsError {
		t.Fatalf("search: err=%v res=%+v", err, searchRes)
	}
	uri := morningmcp.FormatMessageURI(chID, "room/1", "m1")
	readRes, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if err != nil || len(readRes.Contents) != 1 || !strings.Contains(readRes.Contents[0].Text, "cli mcp ok") {
		t.Fatalf("ReadResource: err=%v res=%+v", err, readRes)
	}

	_ = session.Close()
	if code := <-exitCh; code != 0 {
		t.Fatalf("morning mcp exited %d, stderr=%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr output: %q", stderr.String())
	}
	scanner := bufio.NewScanner(&stdoutCapture)
	frames := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil || frame["jsonrpc"] != "2.0" {
			t.Fatalf("stray non-JSON-RPC stdout line: %q (%v)", line, err)
		}
		frames++
	}
	if frames < 4 {
		t.Fatalf("expected >=4 JSON-RPC frames on stdout, got %d", frames)
	}
}

func TestMCPCommandRemoteURLAndAPIKey(t *testing.T) {
	t.Parallel()
	const token = "remote-mcp-secret-token"
	chID := string(base.NewChannelID())
	srv := httptest.NewServer(newTestMCPAPIHandler(chID, token))
	t.Cleanup(srv.Close)

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var stderr bytes.Buffer
	exitCh := make(chan int, 1)
	go func() {
		code := execute(t.Context(), []string{"mcp", "--url", srv.URL, "--api-key", token}, c2sR, s2cW, &stderr)
		_ = s2cW.Close()
		exitCh <- code
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "remote-cli-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "channel.list"})
	if err != nil || res.IsError {
		t.Fatalf("remote channel.list: err=%v res=%+v", err, res)
	}
	_ = session.Close()
	if code := <-exitCh; code != 0 || stderr.Len() != 0 {
		t.Fatalf("remote morning mcp exit=%d stderr=%q", code, stderr.String())
	}
}

func TestMCPCommandFlagValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"mcp", "--help"}, 0, "morning mcp"},
		{[]string{"mcp", "--url", "http://127.0.0.1:8080"}, 1, ""},
		{[]string{"mcp", "--api-key", "secret-val"}, 1, ""},
		{[]string{"mcp", "--url", "not-a-url", "--api-key", "secret-val"}, 1, ""},
		{[]string{"mcp", "--unknown=secret-val"}, 2, ""},
		{[]string{"mcp", "--env-file", "missing"}, 2, ""},
		{[]string{"mcp", "extra-arg"}, 2, ""},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := execute(t.Context(), tc.args, strings.NewReader(""), &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("code=%d want=%d stdout=%q stderr=%q", code, tc.code, stdout.String(), stderr.String())
			}
			if tc.code == 0 {
				if stderr.Len() != 0 || !strings.Contains(stdout.String(), tc.out) {
					t.Fatalf("help mismatch: stdout=%q stderr=%q", stdout.String(), stderr.String())
				}
				return
			}
			if stdout.Len() != 0 {
				t.Fatalf("non-zero exit wrote to stdout: %q", stdout.String())
			}
			if strings.Contains(stderr.String(), "secret-val") {
				t.Fatalf("secret leaked on stderr: %q", stderr.String())
			}
		})
	}
}

// TestMCPCommandAgainstRealMorningService verifies morning mcp over a real in-process Morning server and Unix socket.
func TestMCPCommandAgainstRealMorningService(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: boots real Morning service with SQLite")
	}
	home, err := os.MkdirTemp("", "mmcp-real-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("MORNING_HOME", home)

	defaults := &conf.Config{Home: home}
	cfg, err := confm.Decode[conf.Config](confm.WithEnvPrefix(defaults.EnvPrefix()), confm.WithSetDefault(defaults.SetDefaults), confm.WithEnvFiles())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Home = home
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.Log.Level = "disabled"
	accounttest.Configure(t, cfg)

	srvCtx, cancelSrv := context.WithCancel(t.Context())
	ready := make(chan struct{})
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- morning.RunReady(srvCtx, *cfg, func(*morning.Service) { close(ready) })
	}()
	t.Cleanup(func() {
		cancelSrv()
		if err := <-srvDone; err != nil {
			t.Errorf("real morning service exit: %v", err)
		}
	})
	<-ready

	sockTransport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(home, "run", "channel.sock"))
		},
	}
	httpClient := &http.Client{Transport: sockTransport}
	t.Cleanup(sockTransport.CloseIdleConnections)

	writeReq, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://socket/api/v1/workspace/files", strings.NewReader(`{"path":"/mcp-notes.md","content":"# MCP Verification\n\nMorning stdio MCP server integration needle.","ifNoneMatch":"*"}`))
	if err != nil {
		t.Fatal(err)
	}
	writeReq.Header.Set("Content-Type", "application/json")
	writeResp, err := httpClient.Do(writeReq)
	if err != nil {
		t.Fatalf("seed workspace file: %v", err)
	}
	_ = writeResp.Body.Close()
	if writeResp.StatusCode != http.StatusOK {
		t.Fatalf("seed workspace file status = %d", writeResp.StatusCode)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var stderr bytes.Buffer
	exitCh := make(chan int, 1)
	go func() {
		code := execute(t.Context(), []string{"mcp"}, c2sR, s2cW, &stderr)
		_ = s2cW.Close()
		exitCh <- code
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "real-srv-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	chRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "channel.list"})
	if err != nil || chRes.IsError {
		t.Fatalf("real channel.list: err=%v res=%+v", err, chRes)
	}

	searchRes, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "search",
		Arguments: map[string]any{"query": "integration needle", "kinds": []string{"document"}},
	})
	if err != nil || searchRes.IsError {
		t.Fatalf("real search: err=%v res=%+v", err, searchRes)
	}
	var searchOut morningmcp.SearchOutput
	if text, ok := searchRes.Content[0].(*mcp.TextContent); !ok || json.Unmarshal([]byte(text.Text), &searchOut) != nil {
		t.Fatalf("decode real search: %+v", searchRes.Content)
	}
	if len(searchOut.Items) != 1 || searchOut.Items[0].Path != "/mcp-notes.md" {
		t.Fatalf("unexpected real search results: %+v", searchOut)
	}

	_ = session.Close()
	if code := <-exitCh; code != 0 || stderr.Len() != 0 {
		t.Fatalf("real morning mcp exit=%d stderr=%q", code, stderr.String())
	}
}
