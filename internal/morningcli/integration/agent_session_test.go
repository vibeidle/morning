package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/pkg/errors"
)

func collectorEnvironment(t *testing.T, root string) []string {
	t.Helper()
	dirs := []string{"user", "claude/projects/project", "pi"}
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return []string{
		"HOME=" + filepath.Join(root, "user"),
		"USERPROFILE=" + filepath.Join(root, "user"),
		"CLAUDE_CONFIG_DIR=" + filepath.Join(root, "claude"),
		"CODEX_HOME=" + filepath.Join(root, "codex-deferred"),
		"XDG_DATA_HOME=" + filepath.Join(root, "xdg"),
		"PI_CODING_AGENT_DIR=" + filepath.Join(root, "pi"),
		"PI_CODING_AGENT_SESSION_DIR=" + filepath.Join(root, "pi"),
		"MORNING_ANTIGRAVITY_ROOTS=" + filepath.Join(root, "agy-deferred"),
		"MORNING_AGENT_SESSION_ACCOUNT_ID=synthetic@host",
		"GORACE=atexit_sleep_ms=0",
	}
}

func collectorRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "c")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	return root
}

func collectorCommand(t *testing.T, root string, env []string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, morningBinary, args...)
	cmd.Env = append(append(withoutMorningEnv(os.Environ()), env...), "MORNING_HOME="+root)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v: %s", args, err, raw)
	}
	return raw
}

func localAgentsState(t *testing.T, server *morningProcess, key string) map[string]morninghttp.LocalAgentResp {
	t.Helper()
	status, data := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/local-agents", "")
	var resp morninghttp.LocalAgentsResp
	if status != http.StatusOK || json.Unmarshal(data, &resp) != nil {
		t.Fatalf("local agents state: %d %s", status, data)
	}
	if len(resp.Items) != 4 {
		t.Fatalf("local agents count = %d, want 4", len(resp.Items))
	}
	byAgent := make(map[string]morninghttp.LocalAgentResp, len(resp.Items))
	for _, item := range resp.Items {
		byAgent[item.Agent] = item
	}
	return byAgent
}

func TestAgentSessionConsentLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()
	runDualBackend(t, func(t *testing.T, backend, dsn string) {
		root := collectorRoot(t)
		env := collectorEnvironment(t, root)
		home := filepath.Join(root, "m")
		historyA := filepath.Join(root, "claude/projects/project/session-a.jsonl")
		initialA := []byte(`{"type":"user","uuid":"u1","sessionId":"native-session-a","cwd":"/repo/a","timestamp":"2026-01-01T09:00:00Z","message":{"role":"user","content":"Synthetic question needle"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"native-session-a","timestamp":"2026-01-01T09:05:00Z","message":{"role":"assistant","content":[{"type":"text","text":"Synthetic answer"}],"stop_reason":"end_turn"}}
{"type":"user","uuid":"u2","parentUuid":"a1","sessionId":"native-session-a","cwd":"/repo/a","timestamp":"2026-01-02T10:00:00Z","message":{"role":"user","content":"Second day follow up"}}
`)
		historyB := filepath.Join(root, "claude/projects/project/session-b.jsonl")
		initialB := []byte(`{"type":"user","uuid":"ub1","sessionId":"native-session-b","cwd":"/repo/b","timestamp":"2026-01-01T11:00:00Z","message":{"role":"user","content":"Other workspace"}}
`)
		if err := os.WriteFile(historyA, initialA, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(historyB, initialB, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"agent-session", "status", "--json"},
			{"agent-session", "status", "--agent", "claude", "--json"},
			{"session", "--json"},
			{"session", "--agent", "claude", "s1"},
			{"agent-session", "stop", "--agent", "claude"},
		} {
			t.Run(strings.Join(args, "_"), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, morningBinary, args...)
				cmd.Env = append(append(withoutMorningEnv(os.Environ()), env...), "MORNING_HOME="+home)
				raw, err := cmd.CombinedOutput()
				stopping := len(args) >= 2 && args[0] == "agent-session" && args[1] == "stop"
				want := "morning daemon is not running"
				if stopping && err != nil || !stopping && (err == nil || cmd.ProcessState.ExitCode() != 1) || !bytes.Contains(raw, []byte(want)) {
					t.Errorf("offline command: %v: %s", err, raw)
				}
				if entries, err := os.ReadDir(filepath.Join(home, "agents")); !os.IsNotExist(err) {
					t.Errorf("disabled command created collector artifacts: %v %v", entries, err)
				}
			})
		}
		if t.Failed() {
			t.FailNow()
		}
		server := launchMorning(t, backend, dsn, home, env...)
		key := operatorKey(t, server.origin)
		agents := localAgentsState(t, server, key)
		for _, spec := range base.LocalAgentSpecs() {
			state := agents[spec.Agent]
			if state.Enabled || state.ChannelID != "" || state.Online || state.ProcessState != "stopped" || state.ChannelType != spec.ChannelType {
				t.Fatalf("fresh state %s: %+v", spec.Agent, state)
			}
		}
		if !agents["claude"].Available || agents["codex"].Available {
			t.Fatalf("availability detection wrong: claude=%v codex=%v", agents["claude"].Available, agents["codex"].Available)
		}
		if entries, err := os.ReadDir(filepath.Join(home, "agents")); !os.IsNotExist(err) {
			t.Fatalf("disabled collector artifacts: %v %v", entries, err)
		}
		requireLocalAgentChannelRows(t, server, key, 0)
		if got, err := os.ReadFile(historyA); err != nil || !bytes.Equal(got, initialA) {
			t.Fatalf("disabled history changed: %v", err)
		}

		for _, body := range []string{`{}`, `null`, `{"enabled":null}`, `{"enabled":"true"}`, `{"enabled":true,"extra":1}`, `{"enabled":true} {}`, `{"enabled":true} garbage`, `{"enabled":true}` + strings.Repeat(" ", 1<<20)} {
			status, _ := apiCall(t, server.origin, key, http.MethodPut, "/api/v1/local-agents/claude", body)
			if status != http.StatusBadRequest {
				t.Fatalf("invalid enable accepted: %d", status)
			}
		}
		if status, _ := apiCall(t, server.origin, key, http.MethodPut, "/api/v1/local-agents/unknown", `{"enabled":true}`); status != http.StatusBadRequest {
			t.Fatalf("unknown agent accepted: %d", status)
		}
		if status, _ := apiCall(t, server.origin, "", http.MethodPut, "/api/v1/local-agents/claude", `{"enabled":true}`); status != http.StatusUnauthorized {
			t.Fatalf("anonymous enable: %d", status)
		}
		if _, err := os.Stat(filepath.Join(home, "agents")); !os.IsNotExist(err) {
			t.Fatalf("invalid request created collector: %v", err)
		}

		collectorCommand(t, home, env, "agent-session", "enable", "claude", "--json")
		if code, _ := apiCall(t, server.origin, key, http.MethodPut, "/api/v1/local-agents/pi", `{"enabled":true}`); code != http.StatusOK {
			t.Fatalf("enable pi: %d", code)
		}
		var claudeState, piState morninghttp.LocalAgentResp
		waitFor(t, "claude and pi online", func() bool {
			all := localAgentsState(t, server, key)
			claudeState, piState = all["claude"], all["pi"]
			return claudeState.Online && piState.Online
		})
		claudeID, piID := claudeState.ChannelID, piState.ChannelID
		if claudeID == "" || piID == "" || claudeID == piID {
			t.Fatalf("expected distinct channel IDs, got claude=%q pi=%q", claudeID, piID)
		}
		if _, err := os.Stat(filepath.Join(home, ".env")); !os.IsNotExist(err) {
			t.Fatalf("local enable wrote configuration: %v", err)
		}
		claudeHome := filepath.Join(home, "agents", "claude")
		status, err := daemon.Status(t.Context(), claudeHome)
		if err != nil {
			t.Fatal(err)
		}
		childPID := status.Daemon.PID
		if childPID == server.pid {
			t.Fatal("collector runs inside morning")
		}
		if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
			nice := func(pid int) int {
				raw, err := exec.Command("ps", "-o", "nice=", "-p", strconv.Itoa(pid)).Output()
				if err != nil {
					t.Fatal(err)
				}
				n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			parentNice, childNice := nice(server.pid), nice(childPID)
			if childNice <= parentNice {
				t.Fatalf("child nice %d <= parent nice %d", childNice, parentNice)
			}
		}

		var sessions struct {
			Items []struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				IndexingState string `json:"indexingState"`
			} `json:"items"`
		}
		waitFor(t, "two synthetic claude sessions", func() bool {
			status, data := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+claudeID+"/sessions", "")
			if status != http.StatusOK {
				return false
			}
			if err := json.Unmarshal(data, &sessions); err != nil {
				t.Fatal(err)
			}
			return len(sessions.Items) == 2 && sessions.Items[0].IndexingState == "indexed" && sessions.Items[1].IndexingState == "indexed"
		})

		filterQuery := url.QueryEscape(`{"cwd":"/repo/a"}`)
		code, filteredData := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+claudeID+"/sessions?filter="+filterQuery, "")
		if code != http.StatusOK {
			t.Fatalf("filter.cwd HTTP %d: %s", code, filteredData)
		}
		var filteredSessions struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(filteredData, &filteredSessions); err != nil || len(filteredSessions.Items) != 1 {
			t.Fatalf("filter.cwd items = %s err=%v, want 1 session", filteredData, err)
		}
		sid := filteredSessions.Items[0].ID

		badFilter := url.QueryEscape(`{"agent":"claude"}`)
		if code, _ := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+claudeID+"/sessions?filter="+badFilter, ""); code != http.StatusBadRequest {
			t.Fatalf("deprecated filter.agent status = %d, want 400", code)
		}

		code, estData := apiCall(t, server.origin, key, http.MethodPost, "/api/v1/channels/"+claudeID+"/call",
			fmt.Sprintf(`{"name":"message.estimate","arguments":{"sessionID":%q,"g":"day"}}`, sid))
		if code != http.StatusOK || !bytes.Contains(estData, []byte(`"g":"day"`)) || !bytes.Contains(estData, []byte(`"messages":3`)) {
			t.Fatalf("message.estimate = %d %s", code, estData)
		}

		code, searchData := apiCall(t, server.origin, key, http.MethodPost, "/api/v1/channels/"+claudeID+"/call",
			fmt.Sprintf(`{"name":"message.search","arguments":{"sessionID":%q,"keyword":"needle"}}`, sid))
		if code != http.StatusOK || !bytes.Contains(searchData, []byte(`Synthetic question needle`)) {
			t.Fatalf("message.search = %d %s", code, searchData)
		}

		var envelope struct {
			Code string         `json:"code"`
			Data jsontext.Value `json:"data"`
		}
		if err := json.Unmarshal(collectorCommand(t, home, env, "session", "--agent", "claude", "--json"), &envelope); err != nil || envelope.Code != "ok" || !bytes.Contains(envelope.Data, []byte(sid)) {
			t.Fatalf("CLI sessions: code=%q data=%s %v", envelope.Code, envelope.Data, err)
		}

		indexPath := filepath.Join(claudeHome, "db/sessions.db")
		indexInfo, err := os.Stat(indexPath)
		if err != nil {
			t.Fatal(err)
		}

		collectorCommand(t, home, env, "agent-session", "disable", "claude")
		all := localAgentsState(t, server, key)
		claudeState, piState = all["claude"], all["pi"]
		if claudeState.Enabled || claudeState.Online || claudeState.ChannelID != claudeID {
			t.Fatalf("disabled claude: %+v", claudeState)
		}
		if !piState.Enabled || !piState.Online {
			t.Fatalf("disabling claude affected pi: %+v", piState)
		}
		assertCollectorGone(t, childPID, claudeHome)

		code, chData := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+claudeID, "")
		if code != http.StatusOK || !bytes.Contains(chData, []byte(`"disabled":true`)) {
			t.Fatalf("disabled channel projection = %d %s, want disabled:true", code, chData)
		}
		code, piData := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+piID, "")
		if code != http.StatusOK || bytes.Contains(piData, []byte(`"disabled":true`)) {
			t.Fatalf("enabled pi projection = %d %s, want no disabled flag", code, piData)
		}

		if code, _ := apiCall(t, server.origin, key, http.MethodPut, "/api/v1/local-agents/claude", `{"enabled":false}`); code != http.StatusOK {
			t.Fatalf("idempotent API disable: %d", code)
		}
		before, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(historyA, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := fmt.Fprintln(file, `{"type":"user","uuid":"u3","parentUuid":"u2","sessionId":"native-session-a","timestamp":"2026-01-02T10:01:00Z","message":{"role":"user","content":"Appended while disabled"}}`)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append: %v %v", writeErr, closeErr)
		}
		after, err := os.ReadFile(indexPath)
		if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
			t.Fatalf("disabled index changed: %v", err)
		}

		server.stop()
		env = append(env, "MORNING_AGENT_SESSION_ACCOUNT_ID=changed@host")
		server = launchMorning(t, backend, dsn, home, env...)
		waitFor(t, "pi restored online after restart", func() bool {
			all := localAgentsState(t, server, key)
			return !all["claude"].Enabled && all["claude"].ChannelID == claudeID && !all["claude"].Online && all["pi"].Enabled && all["pi"].Online
		})
		if code, _ := apiCall(t, server.origin, key, http.MethodPut, "/api/v1/local-agents/claude", `{"enabled":true}`); code != http.StatusOK {
			t.Fatalf("API re-enable: %d", code)
		}
		waitFor(t, "same claude Channel online", func() bool {
			claudeState = localAgentsState(t, server, key)["claude"]
			return claudeState.Online
		})
		if claudeState.ChannelID != claudeID {
			t.Fatalf("new identity: %+v", claudeState)
		}
		waitFor(t, "new append indexed", func() bool {
			_, data := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+claudeID+"/sessions/"+sid+"/messages", "")
			return bytes.Contains(data, []byte("Appended while disabled"))
		})
		info, err := os.Stat(indexPath)
		if err != nil || !os.SameFile(indexInfo, info) {
			t.Fatalf("index replaced: %v", err)
		}
		requireLocalAgentChannelRows(t, server, key, 2)

		status, err = daemon.Status(t.Context(), claudeHome)
		if err != nil {
			t.Fatal(err)
		}
		server.kill()
		assertCollectorStoppedAfterKill(t, status.Daemon.PID, claudeHome)
	})
}

func TestDeferredCodexSourceDirectoryDiscovery(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()
	root := collectorRoot(t)
	env := collectorEnvironment(t, root)
	home := filepath.Join(root, "m")
	codexRoot := filepath.Join(root, "codex-deferred")
	if _, err := os.Stat(codexRoot); !os.IsNotExist(err) {
		t.Fatalf("codex root should not exist initially: %v", err)
	}
	server := launchMorning(t, "sqlite", "", home, env...)
	key := operatorKey(t, server.origin)
	if code, _ := apiCall(t, server.origin, key, http.MethodPut, "/api/v1/local-agents/codex", `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("enable codex: %d", code)
	}
	var codexState morninghttp.LocalAgentResp
	waitFor(t, "codex online before source dir exists", func() bool {
		codexState = localAgentsState(t, server, key)["codex"]
		return codexState.Online
	})
	codexID := codexState.ChannelID
	sessionsDir := filepath.Join(codexRoot, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := strings.Join([]string{
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"codex-deferred-1","timestamp":"2026-01-01T00:00:00Z","cwd":"/repo/codex"}}`,
		`{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"Deferred hello"}}`,
		`{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Deferred reply"}]}}`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessionsDir, "rollout-2026-01-01T00-00-00-codex-deferred-1.jsonl"), []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "deferred codex session discovered without restart", func() bool {
		code, data := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+codexID+"/sessions", "")
		return code == http.StatusOK && bytes.Contains(data, []byte("/repo/codex"))
	})
}

func assertCollectorGone(t *testing.T, pid int, home string) {
	t.Helper()
	waitFor(t, "child process gone", func() bool { _, alive := processParents(t)[pid]; return !alive })
	if _, err := os.Stat(daemon.SocketPath(home)); !os.IsNotExist(err) {
		t.Fatalf("collector socket remains: %v", err)
	}
}

func assertCollectorStoppedAfterKill(t *testing.T, pid int, home string) {
	t.Helper()
	waitFor(t, "child process gone", func() bool { _, alive := processParents(t)[pid]; return !alive })
	if runtime.GOOS == "windows" {
		if _, err := daemon.Status(t.Context(), home); !errors.Is(err, daemon.ErrNotRunning) {
			t.Fatalf("collector status after parent kill = %v, want ErrNotRunning", err)
		}
		return
	}
	if _, err := os.Stat(daemon.SocketPath(home)); !os.IsNotExist(err) {
		t.Fatalf("collector socket remains: %v", err)
	}
}

func requireLocalAgentChannelRows(t *testing.T, server *morningProcess, key string, want int) {
	t.Helper()
	code, data := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels", "")
	var list struct {
		Items []struct {
			Type      string `json:"type"`
			AccountID string `json:"accountID"`
		} `json:"items"`
	}
	if code != http.StatusOK || json.Unmarshal(data, &list) != nil {
		t.Fatalf("channels: %d %s", code, data)
	}
	count := 0
	for _, row := range list.Items {
		if base.IsLocalAgentChannelType(row.Type) {
			count++
			if row.AccountID != "synthetic@host" {
				t.Fatalf("identity changed: %+v", row)
			}
		}
	}
	if count != want {
		t.Fatalf("collector registrations=%d want %d", count, want)
	}
}

func TestAgentSessionStartupFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	t.Parallel()
	root := collectorRoot(t)
	homeDir := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(homeDir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "agents", "pi"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := collectorEnvironment(t, root)
	server := launchMorning(t, "sqlite", "", homeDir, env...)
	key := operatorKey(t, server.origin)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, server.origin+"/api/v1/local-agents/pi", strings.NewReader(`{"enabled":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Code string `json:"code"`
	}
	if err := json.UnmarshalRead(resp.Body, &envelope); err != nil {
		resp.Body.Close()
		t.Fatalf("enable envelope: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || envelope.Code != "ok" {
		t.Fatalf("enable = %d %q", resp.StatusCode, envelope.Code)
	}
	var state morninghttp.LocalAgentResp
	waitFor(t, "first child failure", func() bool {
		state = localAgentsState(t, server, key)["pi"]
		return state.ProcessState == "restarting"
	})
	wantError := "morningcli.invalid_home: Invalid morning home directory"
	if !state.Enabled || state.Online || state.ProcessError != wantError {
		t.Fatalf("startup failure: %+v", state)
	}
	code, data := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+state.ChannelID, "")
	if code != http.StatusOK || !bytes.Contains(data, []byte(`"processState":"restarting"`)) || !bytes.Contains(data, []byte(`"online":false`)) || !bytes.Contains(data, []byte(`"processError":"`+wantError+`"`)) {
		t.Fatalf("Channel failure: %d %s", code, data)
	}
}
