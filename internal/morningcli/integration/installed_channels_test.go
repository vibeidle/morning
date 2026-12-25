package integration_test

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func installedEnvironment(t *testing.T, root, mode string) []string {
	t.Helper()
	entries := []map[string]any{
		{"name": "Installed example", "command": installedChannelBinary, "args": []string{"literal $HOME; echo never"}, "dir": root, "channelType": "installed-fixture", "accountID": "A", "enabled": true, "env": map[string]string{"EXAMPLE_LICENSE": "secret-value", "EXAMPLE_JSON_SECRET": "synthetic-api<&>key", "EXAMPLE_MODE": mode, "EXAMPLE_EMPTY": "", "HOME": root}},
		{"name": "Disabled", "command": filepath.Join(root, "absent"), "dir": root, "channelType": "installed-fixture", "accountID": "disabled", "enabled": false},
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return append(collectorEnvironment(t, root), "MORNING_INSTALLED_CHANNELS="+string(raw), "EXAMPLE_LICENSE=parent-value", "EXAMPLE_EMPTY=parent-value")
}

func installedPID(t *testing.T, root string) int {
	t.Helper()
	var pid int
	waitFor(t, "installed Channel PID", func() bool {
		raw, err := os.ReadFile(filepath.Join(root, "child.pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(string(raw))
		return err == nil
	})
	return pid
}

func installedGone(t *testing.T, pid int) {
	t.Helper()
	waitFor(t, "installed child exited", func() bool { _, alive := processParents(t)[pid]; return !alive })
}

func installedDetail(t *testing.T, server *morningProcess, key, phase string) string {
	t.Helper()
	var id string
	waitFor(t, "installed Channel "+phase, func() bool {
		code, raw := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels", "")
		if code != 200 || bytes.Contains(raw, []byte("secret-value")) {
			t.Fatalf("unsafe Channel list: status %d", code)
		}
		var list struct {
			Items []struct {
				ID           string `json:"id"`
				Type         string `json:"type"`
				AccountID    string `json:"accountID"`
				Online       bool   `json:"online"`
				ProcessState string `json:"processState"`
			} `json:"items"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range list.Items {
			if row.Type != "installed-fixture" {
				continue
			}
			if row.AccountID == "disabled" {
				t.Fatal("disabled entry was started")
			}
			if row.AccountID == "A" {
				id = row.ID
				found = row.ProcessState == phase && (phase != "online" || row.Online)
			}
		}
		return found
	})
	return id
}

func TestInstalledChannelLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real installed Channel and morning processes")
	}
	t.Parallel()
	root := collectorRoot(t)
	env := installedEnvironment(t, root, "")
	home := filepath.Join(root, "m")
	server := launchMorning(t, "sqlite", "", home, env...)
	key := operatorKey(t, server.origin)
	firstID := installedDetail(t, server, key, "online")
	pid := installedPID(t, root)
	code, raw := apiCall(t, server.origin, key, http.MethodPost, "/api/v1/channels/"+firstID+"/call", `{"name":"session.list","arguments":{}}`)
	if code != 200 || !bytes.Contains(raw, []byte("Example room")) || bytes.Contains(raw, []byte("secret-value")) {
		t.Fatalf("installed tool did not return fixture sessions: %d %s", code, raw)
	}
	code, raw = apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+firstID, "")
	if code != 200 || bytes.Contains(raw, []byte("secret-value")) || !bytes.Contains(raw, []byte(`"processState":"online"`)) {
		t.Fatalf("installed detail: %d", code)
	}
	server.stop()
	if strings.Contains(server.output(), "secret-value") {
		t.Fatal("child stdout or credentials leaked into parent output")
	}
	installedGone(t, pid)
	for _, kill := range []bool{true, false} {
		if err := os.Remove(filepath.Join(root, "child.pid")); err != nil {
			t.Fatal(err)
		}
		server = launchMorning(t, "sqlite", "", home, env...)
		if id := installedDetail(t, server, key, "online"); id != firstID {
			t.Fatal("restart changed fixed identity")
		}
		next := installedPID(t, root)
		if next == pid {
			t.Fatal("old child reconnected")
		}
		count := 0
		for child, parent := range processParents(t) {
			if parent == server.pid {
				count++
				if child != next {
					t.Fatal("unexpected child")
				}
			}
		}
		if count != 1 {
			t.Fatalf("owned children=%d want 1", count)
		}
		if kill {
			server.kill()
		} else {
			server.stop()
		}
		if strings.Contains(server.output(), "secret-value") {
			t.Fatal("credentials leaked into parent output")
		}
		installedGone(t, next)
		pid = next
	}
	logs, err := os.ReadFile(filepath.Join(home, "logs", "service.log"))
	if err != nil {
		t.Fatal(err)
	}
	structured := false
	for line := range bytes.SplitSeq(logs, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var outer struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(line, &outer); err != nil {
			t.Fatal(err)
		}
		text, ok := strings.CutPrefix(outer.Message, "Channel "+firstID+": ")
		if !ok || !strings.HasPrefix(text, "{") {
			continue
		}
		var record map[string]string
		if err := json.Unmarshal([]byte(text), &record); err != nil {
			t.Fatal(err)
		}
		if record["component"] == "fixture" {
			structured = true
			if record["message"] == "synthetic-api<&>key" {
				t.Fatal("configured credential leaked through ordinary JSON stderr into service.log")
			}
			if record["message"] != "[redacted]" || record["level"] != "error" {
				t.Fatalf("safe structured stderr lost: %s", text)
			}
		}
	}
	if !structured {
		t.Fatal("ordinary structured stderr missing from service.log")
	}
	if !bytes.Contains(logs, []byte("fixture started with license=[redacted]")) || bytes.Contains(logs, []byte("secret-value")) {
		t.Fatal("child stderr missing or credentials exposed")
	}
}

func TestInstalledChannelExitDiagnostic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real installed Channel and morning processes")
	}
	t.Parallel()
	for _, mode := range []string{"diagnostic", "secret-diagnostic"} {
		t.Run(mode, func(t *testing.T) {
			root := collectorRoot(t)
			env := installedEnvironment(t, root, mode)
			server := launchMorning(t, "sqlite", "", filepath.Join(root, "m"), env...)
			key := operatorKey(t, server.origin)
			id := installedDetail(t, server, key, "restarting")
			code, raw := apiCall(t, server.origin, key, http.MethodGet, "/api/v1/channels/"+id, "")
			want := "example.already_running: Another instance is running."
			if mode == "secret-diagnostic" {
				want = "example.failed: [redacted]"
			}
			if code != 200 || !bytes.Contains(raw, []byte(want)) || bytes.Contains(raw, []byte("secret-value")) {
				t.Fatalf("missing safe exit diagnostic: %d %s", code, raw)
			}
			server.stop()
			logs, err := os.ReadFile(filepath.Join(server.home, "logs", "service.log"))
			if err != nil || bytes.Contains(logs, []byte("secret-value")) {
				t.Fatal("unsafe logs", err)
			}
		})
	}
}

func TestInstalledChannelInvalidStartup(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real morning process")
	}
	t.Parallel()
	root := collectorRoot(t)
	home := filepath.Join(root, "m")
	env := installedEnvironment(t, root, "")
	env = append(env, `MORNING_INSTALLED_CHANNELS=[{"name":"Invalid","command":"relative-command","dir":"/","channelType":"example","accountID":"A","enabled":false,"env":{"KEY":"secret-value"}}]`, "MORNING_HOME="+home)
	cmd := exec.CommandContext(t.Context(), morningBinary, "server")
	cmd.Env = append(withoutMorningEnv(os.Environ()), env...)
	raw, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(raw, []byte("installed_channels[0].command")) || bytes.Contains(raw, []byte("secret-value")) {
		t.Fatalf("startup validation: %v %s", err, raw)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("invalid configuration created runtime home", err)
	}
}
