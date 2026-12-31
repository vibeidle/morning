package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	scriptruntime "github.com/vibeidle/morning/internal/script"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
)

// TestToolCommandsSerializeJSONAndPreserveResults runs serially because it sets MORNING_HOME.
func TestToolCommandsSerializeJSONAndPreserveResults(t *testing.T) {
	home, err := os.MkdirTemp("", "mtools-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("MORNING_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "run"), 0755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(home, "run", "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	const jsonFileInput = `{"text":"中文\n引号\"反斜杠\\结尾","count":3}`
	fileCalls := 0
	arguments := `{"text":"quote: \"hello\"\n$(literal)","number":42}`
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/toolcatalog":
			if names := r.URL.Query()["names"]; len(names) > 0 {
				if !slices.Equal(names, []string{"doc.read", "message.search"}) {
					t.Errorf("names query = %v", names)
				}
				_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"name":"doc.read"},{"name":"message.search"}],"truncated":false}}`))
				return
			}
			if r.URL.Query().Get("q") != "fixture write" {
				t.Error("query changed", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"name":"fixture.write"}],"truncated":false}}`))
		case "POST /api/v1/call":
			var input struct {
				RequestKey string         `json:"requestKey"`
				Name       string         `json:"name"`
				Args       jsontext.Value `json:"args"`
			}
			if err := json.UnmarshalRead(r.Body, &input, json.RejectUnknownMembers(true)); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if input.Name == "doc.write" {
				var parsed struct {
					Text  string `json:"text"`
					Count int    `json:"count"`
				}
				if err := json.Unmarshal(input.Args, &parsed); err != nil || parsed.Text != "中文\n引号\"反斜杠\\结尾" || parsed.Count != 3 {
					t.Errorf("json input file changed: %s %v", string(input.Args), err)
				}
				fileCalls++
				_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"json file receipt"}}`))
				return
			}
			if input.Name != "fixture.write" && input.Name != "fixture.partial" || string(input.Args) != arguments {
				t.Errorf("serialized call changed: %+v", input)
			}
			if input.Name == "fixture.write" && input.RequestKey != "accepted-call" {
				t.Errorf("request key = %q", input.RequestKey)
			}
			if input.Name == "fixture.partial" {
				w.WriteHeader(502)
				_, _ = w.Write([]byte(`{"code":"common.upstream_error","message":"Partial failure","data":{"output":"{\"written\":1}"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"written\":42}"}}`))
		default:
			t.Error("unexpected route", r.URL.Path)
			w.WriteHeader(404)
		}
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	})
	for _, tc := range []struct {
		args   []string
		output string
	}{
		{[]string{"tools", "search", "fixture", "write"}, `"name":"fixture.write"`},
		{[]string{"tools", "search", "--name", "doc.read", "--name", "message.search"}, `"name":"doc.read"`},
		{[]string{"call", "fixture.write", "--args", arguments, "--request-key", "accepted-call"}, `{"written":42}`},
	} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), tc.args, nil, &out, &diagnostic); code != 0 || !strings.Contains(out.String(), tc.output) {
			t.Fatal(tc.args, code, out.String(), diagnostic.String())
		}
	}
	file := filepath.Join(home, "args.json")
	if err := os.WriteFile(file, []byte(jsonFileInput), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{file, "-"} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), []string{"call", "doc.write", "--input-file", name}, strings.NewReader(jsonFileInput), &out, &diagnostic); code != 0 || !strings.Contains(out.String(), "json file receipt") {
			t.Fatal(name, code, out.String(), diagnostic.String())
		}
	}
	for _, args := range [][]string{
		{"call", "doc.write", "--args", "{}", "--input-file", file},
		{"call", "doc.write", "--input-file", file + ".missing"},
		{"call", "doc.write", "--input-file", "-"},
	} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), args, strings.NewReader("not valid json"), &out, &diagnostic); code == 0 {
			t.Fatal("invalid json arguments accepted", args)
		}
	}
	if fileCalls != 2 {
		t.Fatalf("file calls=%d", fileCalls)
	}
	var partial, failure bytes.Buffer
	if code := execute(t.Context(), []string{"call", "fixture.partial", "--args", arguments}, nil, &partial, &failure); code == 0 || !strings.Contains(partial.String(), `{"written":1}`) {
		t.Fatal("partial failure output lost", code, partial.String(), failure.String())
	}
	var out, diagnostic bytes.Buffer
	if code := execute(t.Context(), []string{"call", "fixture.write", "--args", `{} {}`}, nil, &out, &diagnostic); code == 0 {
		t.Fatal("invalid JSON accepted")
	}
}

// TestLocalScriptFixAndRerunUsesHost runs serially because it sets MORNING_HOME.
func TestLocalScriptFixAndRerunUsesHost(t *testing.T) {
	home, err := os.MkdirTemp("", "mscript-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("MORNING_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(home, "run", "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	engine := scriptruntime.New()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string                `json:"name"`
			Args scriptruntime.Request `json:"args"`
		}
		if err := json.UnmarshalRead(r.Body, &in, json.RejectUnknownMembers(true)); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if r.Method != "POST" || r.URL.Path != "/api/v1/call" || in.Name != "execute" {
			t.Error("separate ungoverned CLI path", r.URL.Path, in.Name)
		}
		result, err := engine.Run(r.Context(), in.Args, "test", nil, discardScriptRecords{}, scriptruntime.DefaultLimits())
		raw, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			t.Error(marshalErr)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		envelope := struct {
			Code    string `json:"code"`
			Message string `json:"message,omitempty"`
			Data    struct {
				Output string `json:"output"`
			} `json:"data"`
		}{Code: "ok"}
		envelope.Data.Output = string(raw)
		if err != nil {
			envelope.Code = "common.invalid_argument"
			envelope.Message = err.Error()
			w.WriteHeader(400)
		}
		if err := json.MarshalWrite(w, envelope); err != nil {
			t.Error(err)
		}
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	})
	file := filepath.Join(home, "method.ts")
	if err := os.WriteFile(file, []byte("export default function(input: number){\n return (\n}"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	args := []string{"script", "run", file, "--input", "41"}
	if code := execute(t.Context(), args, nil, &out, &diagnostic); code == 0 || !strings.Contains(diagnostic.String(), "method.ts:3:") {
		t.Fatal(code, out.String(), diagnostic.String())
	}
	if err := os.WriteFile(file, []byte("export default function(input: number){return input+1}"), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), args, nil, &out, &diagnostic); code != 0 || !strings.Contains(out.String(), `"output":42`) {
		t.Fatal(code, out.String(), diagnostic.String())
	}
	out.Reset()
	diagnostic.Reset()
	stdinScript := "export default function(input: { n: number }) { return input.n * 2; }"
	if code := execute(t.Context(), []string{"script", "run", "-", "--input", `{"n":21}`}, strings.NewReader(stdinScript), &out, &diagnostic); code != 0 || !strings.Contains(out.String(), `"output":42`) {
		t.Fatalf("script run - failed: code=%d out=%s err=%s", code, out.String(), diagnostic.String())
	}
	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"script", "run", "-"}, strings.NewReader(strings.Repeat("a", (64<<10)+1)), &out, &diagnostic); code == 0 || !strings.Contains(diagnostic.String(), "64 KiB") {
		t.Fatalf("oversized stdin script accepted: code=%d err=%s", code, diagnostic.String())
	}
}

func TestToolCommandsRemoteModeAndSkillPrint(t *testing.T) {
	home, err := os.MkdirTemp("", "mremote-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("MORNING_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(home, "run", "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	var localHits atomic.Int64
	localServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Errorf("local socket request unexpectedly carried Authorization: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"name":"local.tool"}],"truncated":false}}`))
	})}
	localDone := make(chan error, 1)
	go func() { localDone <- localServer.Serve(listener) }()
	t.Cleanup(func() {
		_ = localServer.Close()
		<-localDone
	})

	var remoteAuth string
	remoteServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if remoteAuth != "Bearer admin-key" && remoteAuth != "Bearer env-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"common.unauthenticated","message":"invalid token"}`))
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/toolcatalog":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[{"name":"remote.tool"}],"truncated":false}}`))
		case "POST /api/v1/call":
			_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"{\"remote\":true}"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteServer.Close()

	t.Setenv("MORNING_URL", remoteServer.URL)
	t.Setenv("MORNING_API_KEY", "env-key")

	var out, diagnostic bytes.Buffer
	if code := execute(t.Context(), []string{"tools", "search", "local"}, nil, &out, &diagnostic); code != 0 || !strings.Contains(out.String(), `"local.tool"`) {
		t.Fatalf("MORNING_URL must be ignored without --url: code=%d out=%s err=%s", code, out.String(), diagnostic.String())
	}
	if localHits.Load() != 1 {
		t.Fatalf("expected local socket hit, got %d", localHits.Load())
	}

	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"tools", "search", "--api-key", "admin-key", "local"}, nil, &out, &diagnostic); code == 0 || !strings.Contains(diagnostic.String(), "--api-key requires --url") || strings.Contains(diagnostic.String(), "Invalid command or arguments") {
		t.Fatalf("--api-key without --url: code=%d err=%s", code, diagnostic.String())
	}
	if localHits.Load() != 1 {
		t.Fatalf("--api-key without --url must not fall back to socket: hits=%d", localHits.Load())
	}

	t.Setenv("MORNING_API_KEY", "")
	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"tools", "search", "--url", remoteServer.URL + "/", "--name", "doc.read"}, nil, &out, &diagnostic); code == 0 || strings.Contains(diagnostic.String(), "Invalid command or arguments") || strings.Contains(diagnostic.String(), "MORNING_AGENT_SESSION_API_KEY") {
		t.Fatalf("--url missing key should return clear cliFailure: code=%d err=%s", code, diagnostic.String())
	}
	if localHits.Load() != 1 {
		t.Fatalf("--url missing key must not fall back to socket: hits=%d", localHits.Load())
	}

	t.Setenv("MORNING_API_KEY", "env-key")
	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"tools", "search", "--url", remoteServer.URL + "///", "--name", "remote.tool"}, nil, &out, &diagnostic); code != 0 || !strings.Contains(out.String(), `"remote.tool"`) || remoteAuth != "Bearer env-key" {
		t.Fatalf("--url with trailing slash + env key: code=%d out=%s err=%s auth=%q", code, out.String(), diagnostic.String(), remoteAuth)
	}

	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"call", "doc.read", "--url", remoteServer.URL + "/", "--api-key", "admin-key", "--input-file", "-"}, strings.NewReader(`{"id":"1"}`), &out, &diagnostic); code != 0 || !strings.Contains(out.String(), `"remote":true`) || remoteAuth != "Bearer admin-key" {
		t.Fatalf("remote call with --api-key precedence: code=%d out=%s err=%s auth=%q", code, out.String(), diagnostic.String(), remoteAuth)
	}

	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"script", "run", "-", "--url", remoteServer.URL + "/", "--api-key", "admin-key"}, strings.NewReader("export default () => 1"), &out, &diagnostic); code != 0 || !strings.Contains(out.String(), `"remote":true`) {
		t.Fatalf("remote script run -: code=%d out=%s err=%s", code, out.String(), diagnostic.String())
	}

	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"tools", "search", "--url", remoteServer.URL, "--api-key", "wrong-key", "--name", "remote.tool"}, nil, &out, &diagnostic); code == 0 || strings.Contains(diagnostic.String(), "MORNING_AGENT_SESSION_API_KEY") || strings.Contains(diagnostic.String(), "agent-session") {
		t.Fatalf("remote 401 guidance leaked collector hints: code=%d err=%s", code, diagnostic.String())
	}
	if localHits.Load() != 1 {
		t.Fatalf("remote error must never fall back to local socket: hits=%d", localHits.Load())
	}

	emptyHome := t.TempDir()
	t.Setenv("MORNING_HOME", emptyHome)
	out.Reset()
	diagnostic.Reset()
	if code := execute(t.Context(), []string{"skill", "print"}, nil, &out, &diagnostic); code != 0 || out.String() != morningmcp.SkillMarkdown() {
		t.Fatalf("morning skill print mismatch: code=%d len=%d want=%d err=%s", code, out.Len(), len(morningmcp.SkillMarkdown()), diagnostic.String())
	}
}

func TestToolCommandsValidateRemoteFlagsBeforeReadingStdin(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	t.Setenv("MORNING_API_KEY", "")

	cases := []struct {
		name     string
		args     []string
		wantText string
	}{
		{
			name:     "call stdin missing remote key",
			args:     []string{"call", "doc.write", "--input-file", "-", "--url", "http://127.0.0.1:5031"},
			wantText: "MORNING_API_KEY",
		},
		{
			name:     "call stdin api-key without url",
			args:     []string{"call", "doc.write", "--input-file", "-", "--api-key", "secret"},
			wantText: "--api-key requires --url",
		},
		{
			name:     "script stdin missing remote key",
			args:     []string{"script", "run", "-", "--url", "http://127.0.0.1:5031"},
			wantText: "MORNING_API_KEY",
		},
		{
			name:     "script stdin api-key without url",
			args:     []string{"script", "run", "-", "--api-key", "secret"},
			wantText: "--api-key requires --url",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pw.Close()
			defer pr.Close()

			type result struct {
				code int
				err  string
			}
			done := make(chan result, 1)
			go func() {
				var out, diagnostic bytes.Buffer
				code := execute(t.Context(), tc.args, pr, &out, &diagnostic)
				done <- result{code: code, err: diagnostic.String()}
			}()

			select {
			case res := <-done:
				if res.code == 0 || !strings.Contains(res.err, tc.wantText) {
					t.Fatalf("args=%v code=%d err=%q want substring %q", tc.args, res.code, res.err, tc.wantText)
				}
			case <-time.After(2 * time.Second):
				_ = pw.Close()
				t.Fatalf("args=%v blocked waiting for stdin EOF instead of failing immediately on invalid remote flags", tc.args)
			}
		})
	}
}

type discardScriptRecords struct{}

func (discardScriptRecords) Save(context.Context, scriptmodel.Record) error { return nil }
