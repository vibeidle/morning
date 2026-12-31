package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCLI runs serially because it sets MORNING_HOME.
func TestCLI(t *testing.T) {
	t.Setenv("MORNING_HOME", "")
	for _, tc := range []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"help"}, 0, "Usage:"},
		{[]string{"--help"}, 0, "Usage:"},
		{[]string{"server", "-h"}, 0, "morning server [command]"},
		{[]string{"server", "start", "-h"}, 0, "morning server start"},
		{[]string{"server", "stop", "-h"}, 0, "morning server stop"},
		{[]string{"server", "status", "-h"}, 0, "morning server status"},
		{[]string{"apikey", "create", "-h"}, 0, "morning apikey create"},
		{[]string{"apikey", "rotate", "-h"}, 0, "morning apikey rotate"},
		{[]string{"version"}, 0, "morning version"},
		{[]string{"version", "--all"}, 0, "morning "},
		{[]string{"--version"}, 0, "morning version"},
		{[]string{"--env-file", "missing", "version"}, 0, "morning version"},
		{[]string{"version", "--env-file", "missing"}, 0, "morning version"},
		{[]string{"unknown-secret"}, 2, ""},
		{[]string{"server", "--unknown=secret"}, 2, ""},
		{[]string{"server", "--env-file"}, 2, ""},
		{[]string{"version", "extra-secret"}, 2, ""},
		{[]string{"server"}, 1, ""},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := execute(t.Context(), tc.args, nil, &stdout, &stderr)
			if code != tc.code || (tc.out != "" && !strings.Contains(stdout.String(), tc.out)) {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, &stdout, &stderr)
			}
			if code == 0 && stderr.Len() != 0 || code != 0 && (stdout.Len() != 0 || !strings.Contains(stderr.String(), "error [")) {
				t.Fatalf("incorrect streams: stdout=%q stderr=%q", &stdout, &stderr)
			}
			if strings.Contains(stderr.String(), "secret") {
				t.Fatalf("raw input leaked: %s", &stderr)
			}
		})
	}
}

// TestBareAndUnknownCommand runs serially because it sets MORNING_HOME.
func TestBareAndUnknownCommand(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "192.0.2.1 1 192.0.2.2 2")
	home := filepath.Join(t.TempDir(), "unused")
	t.Setenv("MORNING_HOME", home)
	for _, args := range [][]string{nil, {"fixture-missing"}} {
		var stdout, stderr bytes.Buffer
		code := execute(t.Context(), args, nil, &stdout, &stderr)
		if len(args) == 0 {
			if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Cannot start the desktop app") || !strings.Contains(stderr.String(), "morning server start") {
				t.Fatalf("bare command: code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
		} else if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Invalid command or arguments") {
			t.Fatalf("%v: code=%d stdout=%s stderr=%s", args, code, &stdout, &stderr)
		}
		if _, err := os.Stat(home); !os.IsNotExist(err) {
			t.Fatalf("%v created MORNING_HOME: %v", args, err)
		}
	}
}

// TestCanceledStartupAndExplicitMissingFile runs serially because it sets MORNING_HOME.
func TestCanceledStartupAndExplicitMissingFile(t *testing.T) {
	t.Setenv("MORNING_HOME", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stdout, stderr bytes.Buffer
	if code := execute(ctx, []string{"server"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("canceled startup code=%d stderr=%s", code, &stderr)
	}
	if code := execute(ctx, []string{"server", "--env-file="}, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("missing explicit file code=%d", code)
	}
}

// shortTempDir creates a short temporary directory so Unix domain sockets stay
// within macOS's 104-byte sun_path limit under the default long TMPDIR.
func shortTempDir(t *testing.T, prefix string) string {
	t.Helper()
	base := ""
	if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestUnifiedCommands runs serially because it sets MORNING_HOME.
func TestUnifiedCommands(t *testing.T) {
	t.Setenv("MORNING_HOME", shortTempDir(t, "morning-cmd-*"))
	for _, tc := range []struct {
		args []string
		code int
		text string
	}{
		{[]string{"agent-session", "start", "--help"}, 0, "morning agent-session start"},
		{[]string{"agent-session", "enable", "--help"}, 0, "morning agent-session enable"},
		{[]string{"agent-session", "disable", "--help"}, 0, "morning agent-session disable"},
		{[]string{"agent-session", "enable", "--foreground", "--json"}, 2, `"code":"morningcli.usage"`},
		{[]string{"agent-session", "disable", "extra", "--json"}, 2, `"code":"morningcli.usage"`},
		{[]string{"session", "--help"}, 0, "morning session"},
		{[]string{"channel", "example", "tool", "--help"}, 0, "morning channel <ref> tool"},
		{[]string{"session", "--json", "create"}, 2, `"code":"morningcli.action_not_implemented"`},
		{[]string{"server", "status", "--json"}, 1, `"code":"common.unavailable"`},
		{[]string{"agent-session", "status", "--json"}, 1, `"code":"morningcli.daemon_not_running"`},
	} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), tc.args, nil, &out, &diagnostic); code != tc.code || !strings.Contains(out.String(), tc.text) {
			t.Fatalf("%v: code=%d stdout=%s stderr=%s", tc.args, code, &out, &diagnostic)
		}
	}
	for _, args := range [][]string{
		{"agent-session", "enable", "--foreground", "--json=0"},
		{"agent-session", "enable", "--foreground", "--json=False"},
		{"channel", "create", "--bogus", "--json=0"},
		{"channel", "check", "--bogus", "--json=False"},
	} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), args, nil, &out, &diagnostic); code != 2 || out.Len() != 0 || diagnostic.Len() == 0 {
			t.Fatalf("%v: code=%d stdout=%q stderr=%q, want non-JSON error on stderr", args, code, out.String(), diagnostic.String())
		}
	}
}

func TestWrappedCommandHelp(t *testing.T) {
	t.Parallel()
	for _, path := range [][]string{
		{"session"},
		{"channel"},
		{"agent-session"},
		{"agent-session", "start"},
		{"channel", "example", "session", "sample", "message"},
	} {
		var direct, topic, diagnostic bytes.Buffer
		if code := execute(t.Context(), append(append([]string{}, path...), "--help"), nil, &direct, &diagnostic); code != 0 {
			t.Fatalf("%v --help: code=%d stderr=%s", path, code, &diagnostic)
		}
		if code := execute(t.Context(), append([]string{"help"}, path...), nil, &topic, &diagnostic); code != 0 {
			t.Fatalf("help %v: code=%d stderr=%s", path, code, &diagnostic)
		}
		if topic.String() != direct.String() || diagnostic.Len() != 0 {
			t.Fatalf("help %v differs from --help:\n%s\nwant:\n%s\nstderr: %s", path, &topic, &direct, &diagnostic)
		}
	}
}

// TestCollectorStartAcceptsSharedConfigurationDirectory runs serially because it sets MORNING_HOME.
// Its invalid origin keeps even a failing test from starting a collector or reading history.
func TestCollectorStartAcceptsSharedConfigurationDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MORNING_HOME", root)
	t.Setenv("MORNING_AGENT_SESSION_SERVER", "http://127.0.0.1:18080/invalid")
	if err := os.MkdirAll(filepath.Join(root, "agents", "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:18080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"agent-session", "start", "--agent", "claude", "--json"}, {"agent-session", "start", "--agent", "claude", "--foreground", "--json"}} {
		var out, diagnostic bytes.Buffer
		code := execute(t.Context(), args, nil, &out, &diagnostic)
		if code != 1 || !strings.Contains(diagnostic.String(), "morningcli.invalid_server") || !strings.Contains(out.String(), `"code":"morningcli.invalid_server"`) {
			t.Fatalf("%v: code=%d stdout=%s stderr=%s", args, code, &out, &diagnostic)
		}
	}
}

func TestUpdateSourceBuildRefusal(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "check"}} {
		var out, stderr bytes.Buffer
		code := execute(t.Context(), args, strings.NewReader(""), &out, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "came from source") || out.Len() != 0 {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out.String(), stderr.String())
		}
	}
}

func TestLegacyMCPSubcommandRemoved(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	code := execute(t.Context(), []string{"mcp"}, strings.NewReader(""), &out, &stderr)
	if code != 2 {
		t.Fatalf("morning mcp exit code = %d, want 2 (removed); out=%q err=%q", code, out.String(), stderr.String())
	}
}
