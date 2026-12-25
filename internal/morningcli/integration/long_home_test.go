package integration_test

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	morningdb "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/pkg/database"
)

// TestLongHomeLifecycle gives cleanup its own deadline so it can stop the test's process after cancellation.
func TestLongHomeLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()
	for _, agent := range []string{"claude", "codex", "pi", "agy"} {
		suffix := filepath.ToSlash(daemon.SocketPath(filepath.Join("/agents", agent)))
		if len(suffix) > 32 {
			t.Fatalf("agent %q socket suffix %q is %d bytes, want <= 32", agent, suffix, len(suffix))
		}
		if runtime.GOOS == "darwin" {
			boundaryHome := "/" + strings.Repeat("a", 70)
			full := daemon.SocketPath(filepath.Join(boundaryHome, "agents", agent))
			if len(full) >= 104 {
				t.Fatalf("agent %q socket path %q is %d bytes, want < 104", agent, full, len(full))
			}
		}
	}
	root := filepath.Join(t.TempDir(), strings.Repeat("long", 40))
	if err := os.MkdirAll(filepath.Join(root, "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	dbCfg := database.DefaultConfig(database.SQLite)
	dbCfg.SQLite.Path = filepath.Join(root, "db", "morning.db")
	handle, err := database.Open(t.Context(), dbCfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	store := morningdb.New(handle)
	if err := store.Migrate(t.Context()); err != nil {
		_ = handle.Close()
		t.Fatal(err)
	}
	if err := setting.New(store).Set(t.Context(), "localAgents", `{"accountID":"synthetic@host","agents":{"claude":{"enabled":true}}}`, "test seed"); err != nil {
		_ = handle.Close()
		t.Fatal(err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	installedRaw, err := json.Marshal([]map[string]any{{
		"name":        "Long Home Socket",
		"command":     morningBinary,
		"args":        []string{"--version"},
		"dir":         root,
		"channelType": "example",
		"accountID":   "long-home-sock",
		"enabled":     true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	foreground := launchMorning(t, "sqlite", "", root, "MORNING_INSTALLED_CHANNELS="+string(installedRaw))
	userHome := t.TempDir()
	command := func(home string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, morningBinary, args...)
		cmd.Env = append(withoutMorningEnv(os.Environ()),
			"HOME="+userHome, "MORNING_HOME="+home, "MORNING_HTTP_ADDR=127.0.0.1:0",
			"MORNING_ADMIN_KEY="+testAdminKey,
			"MORNING_AGENT_SESSION_SERVER=http://127.0.0.1:1", "MORNING_AGENT_SESSION_ACCOUNT_ID=synthetic@host")
		return cmd.CombinedOutput()
	}
	cases := [][]string{
		{"server", "start"}, {"server", "status"}, {"server", "stop"},
		{"agent-session", "status"}, {"session", "--json"},
	}
	for _, agent := range []string{"claude", "codex", "pi", "agy"} {
		cases = append(cases,
			[]string{"agent-session", "start", "--agent", agent},
			[]string{"agent-session", "start", "--agent", agent, "--foreground"},
			[]string{"agent-session", "status", "--agent", agent},
			[]string{"agent-session", "stop", "--agent", agent},
		)
	}
	for _, args := range cases {
		raw, err := command(root, args...)
		if err == nil {
			t.Fatalf("%v succeeded, want socket-path-too-long: %s", args, raw)
		}
		wantCode, wantDetail := "morningcli.socket_path_too_long", "Set MORNING_HOME to a shorter path"
		if !strings.Contains(string(raw), wantCode) || !strings.Contains(string(raw), wantDetail) {
			t.Fatalf("%v: %v: %s", args, err, raw)
		}
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, foreground.origin+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("foreground health = %d", response.StatusCode)
	}
	agentsReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, foreground.origin+"/api/v1/local-agents", nil)
	if err != nil {
		t.Fatal(err)
	}
	agentsReq.Header.Set("Authorization", "Bearer "+testAdminKey)
	agentsResp, err := http.DefaultClient.Do(agentsReq)
	if err != nil {
		t.Fatal(err)
	}
	var agentsEnvelope struct {
		Code string `json:"code"`
		Data struct {
			Items []struct {
				Agent        string `json:"agent"`
				Enabled      bool   `json:"enabled"`
				ProcessState string `json:"processState"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.UnmarshalRead(agentsResp.Body, &agentsEnvelope); err != nil {
		agentsResp.Body.Close()
		t.Fatal(err)
	}
	agentsResp.Body.Close()
	if agentsResp.StatusCode != http.StatusOK || agentsEnvelope.Code != "ok" {
		t.Fatalf("local-agents status=%d code=%q", agentsResp.StatusCode, agentsEnvelope.Code)
	}
	var sawClaude bool
	for _, item := range agentsEnvelope.Data.Items {
		if item.Agent == "claude" {
			sawClaude = true
			if !item.Enabled || item.ProcessState != "stopped" {
				t.Fatalf("pre-seeded claude status = %+v, want enabled=true processState=stopped", item)
			}
		}
	}
	if !sawClaude {
		t.Fatal("claude missing from /api/v1/local-agents")
	}
	enableReq, err := http.NewRequestWithContext(t.Context(), http.MethodPut, foreground.origin+"/api/v1/local-agents/pi", strings.NewReader(`{"enabled":true}`))
	if err != nil {
		t.Fatal(err)
	}
	enableReq.Header.Set("Authorization", "Bearer "+testAdminKey)
	enableReq.Header.Set("Content-Type", "application/json")
	enableResp, err := http.DefaultClient.Do(enableReq)
	if err != nil {
		t.Fatal(err)
	}
	enableResp.Body.Close()
	if enableResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("enabling local agent without socket = %d, want 503", enableResp.StatusCode)
	}
	if _, err := os.Lstat(daemon.SocketPath(root)); !os.IsNotExist(err) {
		t.Fatalf("long-home control socket exists: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "run", "channel.sock")); !os.IsNotExist(err) {
		t.Fatalf("long-home Channel socket exists: %v", err)
	}
	logs, err := os.ReadFile(filepath.Join(root, "logs", "service.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(logs), "the Channel socket and local Channels are unavailable") != 1 {
		t.Fatalf("missing or repeated Channel socket warning: %s", logs)
	}
	if !strings.Contains(string(logs), "Skipping local Agent auto-start") {
		t.Fatalf("missing local Agent auto-start skip warning: %s", logs)
	}
	if !strings.Contains(string(logs), "Skipping local Channel auto-start") {
		t.Fatalf("missing local Channel auto-start skip warning: %s", logs)
	}
	foreground.stop()
}

func TestShortHomeBackgroundIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()
	baseDir := "/tmp"
	if runtime.GOOS == "windows" {
		baseDir = ""
	}
	root, err := os.MkdirTemp(baseDir, "morning-control-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	homes := []string{filepath.Join(root, "a"), filepath.Join(root, "b")}
	command := func(home string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, morningBinary, args...)
		cmd.Env = append(withoutMorningEnv(os.Environ()), "HOME="+root,
			"MORNING_HOME="+home, "MORNING_HTTP_ADDR=127.0.0.1:0",
			"MORNING_ADMIN_KEY="+testAdminKey)
		return cmd.CombinedOutput()
	}
	for _, home := range homes {
		t.Cleanup(func() {
			if raw, err := command(home, "server", "stop"); err != nil {
				t.Errorf("cleanup: %v: %s", err, raw)
			}
		})
	}
	readStatus := func(home string, args ...string) ipc.Status {
		t.Helper()
		raw, err := command(home, args...)
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, raw)
		}
		var envelope struct {
			Code string     `json:"code"`
			Data ipc.Status `json:"data"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Code != "ok" || envelope.Data.Daemon.State != "running" {
			t.Fatalf("status: %s", raw)
		}
		return envelope.Data
	}
	readStatus(homes[0], "server", "start", "--json")
	started := readStatus(homes[1], "server", "start", "--json")
	first := readStatus(homes[0], "server", "status", "--json")
	second := readStatus(homes[1], "server", "status", "--json")
	if repeated := readStatus(homes[1], "server", "start", "--json"); repeated.Daemon.PID != started.Daemon.PID {
		t.Fatalf("repeated start changed the service PID: first=%d repeated=%d", started.Daemon.PID, repeated.Daemon.PID)
	}
	if first.Daemon.PID == second.Daemon.PID || second.Daemon.PID != started.Daemon.PID {
		t.Fatalf("instances confused: foreground=%+v background=%+v start=%+v", first.Daemon, second.Daemon, started.Daemon)
	}
	for i, status := range []ipc.Status{first, second} {
		home, err := filepath.EvalSymlinks(homes[i])
		if err != nil {
			t.Fatal(err)
		}
		if status.Daemon.Home != home {
			t.Fatalf("home=%q, want %q", status.Daemon.Home, home)
		}
	}
	if raw, err := command(homes[0], "server", "stop"); err != nil {
		t.Fatalf("stop: %v: %s", err, raw)
	}
	if current := readStatus(homes[1], "server", "status", "--json"); current.Daemon.PID != second.Daemon.PID {
		t.Fatalf("stopping foreground changed background: %+v", current.Daemon)
	}
	if output, err := command(homes[1], "server", "stop"); err != nil {
		t.Fatalf("stop: %v: %s", err, output)
	}
	for _, home := range homes {
		if output, err := command(home, "server", "status", "--json"); err == nil || !strings.Contains(string(output), "morning is not running; run morning server start") {
			t.Fatalf("status after stop: %v: %s", err, output)
		}
		if _, err := os.Stat(daemon.SocketPath(home)); !os.IsNotExist(err) {
			t.Fatalf("control socket remains: %v", err)
		}
	}
}
