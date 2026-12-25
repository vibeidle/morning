package main

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChannelTemplatesDistinguishUnknownToolAndMissingResource(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		src  string
	}{
		{"python-stdio", renderPythonStdioScaffold("sample", "t2")},
		{"python-ws", renderPythonWSScaffold("sample", "t2")},
		{"ts-stdio", renderTypeScriptStdioScaffold("sample", "t2")},
		{"ts-ws", renderTypeScriptWSScaffold("sample", "t2")},
		{"go-jsonrpc", renderGoJSONRPCCore("sample", "t2")},
	}
	for _, tc := range cases {
		t.Run("source_"+tc.name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(tc.src, "1404") {
				t.Fatalf("%s still references legacy code 1404", tc.name)
			}
			if !strings.Contains(tc.src, "channel.tool_not_found") {
				t.Fatalf("%s missing channel.tool_not_found for unknown tools", tc.name)
			}
			if !strings.Contains(tc.src, "common.not_found") {
				t.Fatalf("%s missing common.not_found for missing resources", tc.name)
			}
		})
	}

	verifyStdioTarget := func(t *testing.T, cmdName string, cmdArgs ...string) {
		t.Helper()
		runRaw := func(name string, arguments map[string]any) (int, string) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), cmdName, cmdArgs...)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatalf("start %s: %v", cmdName, err)
			}
			defer func() {
				_ = stdin.Close()
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}()

			req, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "tools/call",
				"params": map[string]any{
					"callID":    string(base.NewToolCallID()),
					"name":      name,
					"arguments": arguments,
				},
			})
			if _, err := stdin.Write(append(req, '\n')); err != nil {
				t.Fatalf("write request: %v", err)
			}
			line, err := bufio.NewReader(stdout).ReadBytes('\n')
			if err != nil {
				t.Fatalf("read response for %s: %v stderr=%s", name, err, stderr.String())
			}
			var resp struct {
				Error *struct {
					Code int `json:"code"`
					Data struct {
						Code string `json:"code"`
					} `json:"data"`
				} `json:"error"`
			}
			if err := json.Unmarshal(line, &resp); err != nil || resp.Error == nil {
				t.Fatalf("expected JSON-RPC error for %s, got %s err=%v", name, string(line), err)
			}
			return resp.Error.Code, resp.Error.Data.Code
		}

		unknownCode, unknownSemantic := runRaw("custom.undeclared", map[string]any{})
		if unknownCode != 404 || unknownSemantic != "channel.tool_not_found" {
			t.Fatalf("undeclared tool: rpcCode=%d data.code=%q want 404 / channel.tool_not_found", unknownCode, unknownSemantic)
		}
		missingCode, missingSemantic := runRaw("session.get", map[string]any{"sessionID": "missing-session"})
		if missingCode != 404 || missingSemantic != "common.not_found" {
			t.Fatalf("missing session.get: rpcCode=%d data.code=%q want 404 / common.not_found", missingCode, missingSemantic)
		}

		cmd := exec.CommandContext(t.Context(), cmdName, cmdArgs...)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatalf("start %s for client test: %v", cmdName, err)
		}
		peer := channelrpc.NewPeer(channelrpc.NewStdioStream(stdout, stdin, io.NopCloser(strings.NewReader(""))), channelrpc.PeerOptions{})
		t.Cleanup(func() {
			_ = peer.Close()
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		client := channelclient.NewRPC(peer, 5*time.Second, channelclient.RPCOptions{})

		_, errUnknown := client.CallTool(t.Context(), channelclient.ToolRequest{
			CallID:    string(base.NewToolCallID()),
			Name:      "custom.undeclared",
			Arguments: jsontext.Value(`{}`),
			ReadOnly:  true,
		}, nil)
		if !errors.Is(errUnknown, base.ErrToolNotFound) {
			t.Fatalf("client undeclared tool: err=%v want ErrToolNotFound", errUnknown)
		}

		_, errMissing := client.CallTool(t.Context(), channelclient.ToolRequest{
			CallID:    string(base.NewToolCallID()),
			Name:      "session.get",
			Arguments: jsontext.Value(`{"sessionID":"missing-session"}`),
			ReadOnly:  true,
		}, nil)
		if !errors.Is(errMissing, errors.ErrNotFound) || errors.Is(errMissing, base.ErrToolNotFound) {
			t.Fatalf("client missing session.get: err=%v want ErrNotFound and NOT ErrToolNotFound", errMissing)
		}
	}

	t.Run("live_python_stdio", func(t *testing.T) {
		t.Parallel()
		pythonPath, err := exec.LookPath("python3")
		if err != nil {
			t.Skip("python3 not installed")
		}
		dir := filepath.Join(t.TempDir(), "py-w1")
		var out, stderr bytes.Buffer
		if code := execute(t.Context(), []string{"channel", "create", "pyw1", "--lang", "python", "--transport", "stdio", "--tier", "t2", "--out", dir}, nil, &out, &stderr); code != 0 {
			t.Fatalf("create python/stdio: %s", &stderr)
		}
		verifyStdioTarget(t, pythonPath, filepath.Join(dir, "channel.py"))
	})

	t.Run("live_ts_stdio", func(t *testing.T) {
		t.Parallel()
		nodePath, err := exec.LookPath("node")
		if err != nil {
			t.Skip("node not installed")
		}
		dir := filepath.Join(t.TempDir(), "ts-w1")
		var out, stderr bytes.Buffer
		if code := execute(t.Context(), []string{"channel", "create", "tsw1", "--lang", "ts", "--transport", "stdio", "--tier", "t2", "--out", dir}, nil, &out, &stderr); code != 0 {
			t.Fatalf("create ts/stdio: %s", &stderr)
		}
		verifyStdioTarget(t, nodePath, filepath.Join(dir, "channel.ts"))
	})

	t.Run("live_go_stdio", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "go-w1")
		var out, stderr bytes.Buffer
		if code := execute(t.Context(), []string{"channel", "create", "gow1", "--lang", "go", "--transport", "stdio", "--tier", "t2", "--out", dir}, nil, &out, &stderr); code != 0 {
			t.Fatalf("create go/stdio: %s", &stderr)
		}
		bin := testBinaryPath(dir, "gow1-bin")
		build := exec.Command("go", "build", "-o", bin, ".")
		build.Dir = dir
		if bOut, err := build.CombinedOutput(); err != nil {
			t.Fatalf("go build go/stdio failed: %v\n%s", err, string(bOut))
		}
		verifyStdioTarget(t, bin)
	})
}
