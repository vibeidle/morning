package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	const rawInput = "中文\n引号\"反斜杠\\结尾\n"
	rawCalls := 0
	arguments := `{"text":"quote: \"hello\"\n$(literal)","number":42}`
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/toolcatalog":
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
			if input.Name == "fs_apply_patch" {
				var text string
				if err := json.Unmarshal(input.Args, &text); err != nil || text != rawInput {
					t.Errorf("raw input changed: %q %v", text, err)
				}
				rawCalls++
				_, _ = w.Write([]byte(`{"code":"ok","data":{"output":"raw receipt"}}`))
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
		{[]string{"call", "fixture.write", "--args", arguments, "--request-key", "accepted-call"}, `{"written":42}`},
	} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), tc.args, nil, &out, &diagnostic); code != 0 || !strings.Contains(out.String(), tc.output) {
			t.Fatal(tc.args, code, out.String(), diagnostic.String())
		}
	}
	file := filepath.Join(home, "raw.txt")
	if err := os.WriteFile(file, []byte(rawInput), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{file, "-"} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), []string{"call", "fs_apply_patch", "--input-file", name}, strings.NewReader(rawInput), &out, &diagnostic); code != 0 || !strings.Contains(out.String(), "raw receipt") {
			t.Fatal(name, code, out.String(), diagnostic.String())
		}
	}
	for _, args := range [][]string{{"call", "fs_apply_patch", "--args", "{}", "--input-file", file}, {"call", "fs_apply_patch", "--input-file", file + ".missing"}} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), args, nil, &out, &diagnostic); code == 0 {
			t.Fatal("invalid raw arguments accepted", args)
		}
	}
	if rawCalls != 2 {
		t.Fatalf("raw calls=%d", rawCalls)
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
}

type discardScriptRecords struct{}

func (discardScriptRecords) Save(context.Context, scriptmodel.Record) error { return nil }
