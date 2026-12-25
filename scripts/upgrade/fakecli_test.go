package main

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	fakeCLISpecEnv       = "MORNING_UPGRADE_FAKE_CLI_SPEC"
	fakeCLITrailerPrefix = "\nMORNING_UPGRADE_FAKE_CLI:"
	fakeCLITrailerSuffix = "\n"
	fakeCLITailLimit     = 64 * 1024
)

type fakeCLISpec struct {
	ArgsLog              string `json:"argsLog,omitempty"`
	VersionOut           string `json:"versionOut,omitempty"`
	StandaloneStatusOut  string `json:"standaloneStatusOut,omitempty"`
	HelpOut              string `json:"helpOut,omitempty"`
	HelpExit             int    `json:"helpExit,omitempty"`
	HasHelp              bool   `json:"hasHelp,omitempty"`
	AgentStatusOut       string `json:"agentStatusOut,omitempty"`
	AlwaysAgentStatusOut string `json:"alwaysAgentStatusOut,omitempty"`
	RequireExactNoAgent  bool   `json:"requireExactNoAgent,omitempty"`
	RequireAgent         string `json:"requireAgent,omitempty"`
	ChannelOut           string `json:"channelOut,omitempty"`
	AlwaysExitZero       bool   `json:"alwaysExitZero,omitempty"`
}

func TestMain(m *testing.M) {
	if raw := os.Getenv(fakeCLISpecEnv); raw != "" {
		os.Exit(runFakeCLISpec([]byte(raw), os.Args[1:]))
	}
	if exe, err := os.Executable(); err == nil {
		if raw := readFakeCLITrailer(exe); len(raw) > 0 {
			os.Exit(runFakeCLISpec(raw, os.Args[1:]))
		}
	}
	os.Exit(m.Run())
}

func readFakeCLITrailer(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	size := info.Size()
	offset := max(size-fakeCLITailLimit, 0)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	tail, err := io.ReadAll(io.LimitReader(f, fakeCLITailLimit))
	if err != nil {
		return nil
	}
	prefix := []byte(fakeCLITrailerPrefix)
	idx := bytes.LastIndex(tail, prefix)
	if idx < 0 {
		return nil
	}
	rest := tail[idx+len(prefix):]
	before, _, ok := bytes.Cut(rest, []byte{'\n'})
	if !ok {
		return nil
	}
	return before
}

func runFakeCLISpec(raw []byte, args []string) int {
	var spec fakeCLISpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if spec.ArgsLog != "" {
		if f, err := os.OpenFile(spec.ArgsLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
			_, _ = fmt.Fprintln(f, strings.Join(args, " "))
			_ = f.Close()
		}
	}
	if spec.AlwaysExitZero {
		return 0
	}
	if len(args) >= 1 && args[0] == "version" && spec.VersionOut != "" {
		fmt.Fprintln(os.Stdout, spec.VersionOut)
		return 0
	}
	if len(args) >= 2 && args[0] == "status" && args[1] == "--json" && spec.StandaloneStatusOut != "" {
		fmt.Fprintln(os.Stdout, spec.StandaloneStatusOut)
		return 0
	}
	if len(args) >= 3 && args[0] == "agent-session" && args[1] == "status" && args[2] == "--help" && spec.HasHelp {
		if spec.HelpOut != "" {
			fmt.Fprint(os.Stdout, spec.HelpOut)
		}
		return spec.HelpExit
	}
	if len(args) >= 3 && args[0] == "agent-session" && args[1] == "status" && args[2] == "--json" {
		if spec.AlwaysAgentStatusOut != "" {
			fmt.Fprintln(os.Stdout, spec.AlwaysAgentStatusOut)
			return 0
		}
		if spec.RequireExactNoAgent {
			if len(args) == 3 && spec.AgentStatusOut != "" {
				fmt.Fprintln(os.Stdout, spec.AgentStatusOut)
				return 0
			}
			return 2
		}
		if spec.RequireAgent != "" {
			if len(args) >= 5 && args[3] == "--agent" && args[4] == spec.RequireAgent && spec.AgentStatusOut != "" {
				fmt.Fprintln(os.Stdout, spec.AgentStatusOut)
				return 0
			}
			return 2
		}
		if spec.AgentStatusOut != "" {
			fmt.Fprintln(os.Stdout, spec.AgentStatusOut)
			return 0
		}
	}
	if len(args) >= 1 && args[0] == "channel" && spec.ChannelOut != "" {
		fmt.Fprintln(os.Stdout, spec.ChannelOut)
		return 0
	}
	return 2
}

func writeFakeCLI(t *testing.T, path string, spec fakeCLISpec) string {
	t.Helper()
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(filepath.Ext(path), ".exe") {
			path += ".exe"
		}
		if err := copyFile(self, path, 0755); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0755)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(fakeCLITrailerPrefix)); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if _, err := f.Write(encoded); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(fakeCLITrailerSuffix)); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	escapedSpec := strings.ReplaceAll(string(encoded), "'", `'\''`)
	escapedSelf := strings.ReplaceAll(self, "'", `'\''`)
	script := fmt.Sprintf("#!/bin/sh\nexport %s='%s'\nexec '%s' \"$@\"\n", fakeCLISpecEnv, escapedSpec, escapedSelf)
	writeTest(t, path, script)
	return path
}
