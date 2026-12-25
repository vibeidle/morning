package cli

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"

	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestChannelRequiresPlatformCredentials runs serially because testHome sets MORNING_HOME.
func TestChannelRequiresPlatformCredentials(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database")
	}
	home := testHome(t)
	writeEnvFile(t, home, "http://127.0.0.1:18080", 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr syncBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- Execute(ctx, []string{"start", "--agent", "claude", "--foreground"}, &stdout, &stderr)
	}()
	waitIndexReady(t, home)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_, _ = daemon.Stop(context.Background(), home)
			cancel()
		}
	})

	code, out, errText := execute(t, "channel", "--json")
	if code != 1 {
		t.Fatalf("channel without API key = code %d stderr %q", code, errText)
	}
	envelope := decodeSingleContainer(t, out)
	if envelope.Code == "" || envelope.Code == "ok" || !strings.Contains(strings.ToLower(envelope.Message), "platform credentials") {
		t.Fatalf("envelope = %+v, want missing-credentials failure", envelope)
	}
	if !strings.Contains(strings.ToLower(errText), "platform credentials") {
		t.Fatalf("stderr = %q, want missing-credentials diagnostic", errText)
	}

	status, err := daemon.Status(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	if status.Platform.State != ipc.PlatformAbsent {
		t.Fatalf("status.platform = %+v, want absent", status.Platform)
	}

	if code, out, errText := execute(t, "stop", "--agent", "claude"); code != 0 {
		t.Fatalf("stop = code %d stdout %q stderr %q", code, out, errText)
	}
	stopped = true
	select {
	case exitCode := <-exited:
		if exitCode != 0 {
			t.Fatalf("foreground start exit = %d stderr %q", exitCode, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("foreground daemon did not exit after stop")
	}
}

// TestChannelBrowseEndToEnd verifies Channel browsing with a real morning server, SDK registration, and daemon.
// It runs serially because it sets CLAUDE_CONFIG_DIR.
// The SDK connects the tunnel before the server finishes its readiness probe.
func TestChannelBrowseEndToEnd(t *testing.T) {
	origin, apiKey := startMorningForCLI(t)

	home := testHome(t)
	claudeDir := filepath.Join(os.Getenv("MORNING_HOME"), "sources", "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	writeClaudeFixture(t, claudeDir)
	boundaryNative := []string{"", "\x00", "\u2003", "~", "~b.AA", "a:b/c", "x.turn", strings.Repeat("a", 511), strings.Repeat("b", 512), strings.Repeat("c", 513)}
	boundaryIDs := make([]string, len(boundaryNative))
	boundaryPath := filepath.Join(claudeDir, "projects", "-tmp-demo", "sess-e2e.jsonl")
	fixture, err := os.ReadFile(boundaryPath)
	if err != nil {
		t.Fatal(err)
	}
	ordinal := strings.Count(string(fixture), "\n")
	for i, native := range boundaryNative {
		ordinal++
		key := provider.NativeKey(native)
		if native == "" || len(key) > 512 {
			key = provider.PositionKey("sess-e2e", ordinal)
		}
		boundaryIDs[i] = key
		raw, err := json.Marshal(map[string]any{"type": "user", "uuid": native, "sessionId": "sess-e2e", "timestamp": "2026-01-02T00:00:00Z", "message": map[string]string{"role": "user", "content": key}})
		if err != nil {
			t.Fatal(err)
		}
		fixture = append(fixture, append(raw, '\n')...)
	}
	writeFixtureFile(t, boundaryPath, string(fixture))
	t.Setenv("MORNING_AGENT_SESSION_ACCOUNT_ID", "morning-s7")
	writeEnvFileWithAPIKey(t, home, origin, apiKey, 0o600)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr syncBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- Execute(ctx, []string{"start", "--agent", "claude", "--foreground"}, &stdout, &stderr)
	}()
	waitIndexReady(t, home)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_, _ = daemon.Stop(context.Background(), home)
			cancel()
		}
	})

	waitForStatus(t, home, exited, func(status *ipc.Status) bool {
		return status.Channel.State == ipc.ChannelOnline && status.Platform.State == ipc.PlatformVerified
	})

	waitCtx := testutil.Context(t)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	channelID := ""
	for channelID == "" {
		code, out, errText := execute(t, "channel", "--json")
		if code != 0 {
			t.Fatalf("channel = code %d stdout %q stderr %q", code, out, errText)
		}
		var channels platform.Page[platform.Channel]
		env := decodeSingleContainer(t, out)
		if env.Code != "ok" {
			t.Fatalf("channel envelope = %+v", env)
		}
		if err := json.Unmarshal(env.Data, &channels); err != nil {
			t.Fatalf("decode channels: %v", err)
		}
		for _, item := range channels.Items {
			if item.Type == "claude-code" && item.Online {
				channelID = item.ID
			}
		}
		if channelID == "" {
			select {
			case code := <-exited:
				t.Fatalf("foreground daemon exited before the channel became online: %d", code)
			case <-waitCtx.Done():
				t.Fatalf("no online morning channel: %+v", channels.Items)
			case <-tick.C:
			}
		}
	}

	code, out, errText := execute(t, "channel", channelID, "session", "--json")
	if code != 0 {
		t.Fatalf("channel session = code %d stdout %q stderr %q", code, out, errText)
	}
	env := decodeSingleContainer(t, out)
	var sessions platform.Page[channelmodel.Session]
	if env.Code != "ok" {
		t.Fatalf("session envelope = %+v", env)
	}
	if err := json.Unmarshal(env.Data, &sessions); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(sessions.Items) != 1 || sessions.Items[0].ID != "claude:sess-e2e" {
		t.Fatalf("channel sessions = %+v, want the local projection", sessions.Items)
	}

	code, out, errText = execute(t, "channel", channelID, "session", "claude:sess-e2e", "message", "--limit", "100", "--json")
	if code != 0 {
		t.Fatalf("channel messages = code %d stdout %q stderr %q", code, out, errText)
	}
	env = decodeSingleContainer(t, out)
	var messages platform.Page[channelmodel.Message]
	if env.Code != "ok" {
		t.Fatalf("message envelope = %+v", env)
	}
	if err := json.Unmarshal(env.Data, &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if len(messages.Items) == 0 || messages.Items[0].ID != "u1" {
		t.Fatalf("channel messages = %+v, want local messages", messages.Items)
	}

	for _, id := range boundaryIDs {
		for _, prefix := range [][]string{{}, {"channel", channelID}} {
			args := append(prefix, "session", "claude:sess-e2e", "message", id, "--json")
			code, out, stderr := execute(t, args...)
			if code != 0 {
				t.Fatalf("boundary CLI %q: %d %s %s", id, code, out, stderr)
			}
			envelope := decodeSingleContainer(t, out)
			var message channelmodel.Message
			if err := json.Unmarshal(envelope.Data, &message); err != nil || message.ID != id || message.Content != id {
				t.Fatalf("boundary HTTP/CLI %q: %+v %v", id, message, err)
			}
		}
	}
	if code, out, errText := execute(t, "stop", "--agent", "claude"); code != 0 {
		t.Fatalf("stop = code %d stdout %q stderr %q", code, out, errText)
	}
	stopped = true
	select {
	case exitCode := <-exited:
		if exitCode != 0 {
			t.Fatalf("foreground start exit = %d stderr %q", exitCode, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("foreground daemon did not exit after stop")
	}
}

// startMorningForCLI starts a complete morning server with SQLite and a temporary HOME, returning its origin and administrator API Key.
// Cleanup closes idle http.DefaultClient connections first so they cannot delay graceful shutdown.
func startMorningForCLI(t *testing.T) (string, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database")
	}
	t.Setenv("MORNING_HOME", t.TempDir())
	cfg, err := confm.Load[conf.Config]()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	accounttest.Configure(t, cfg)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	cfg.HTTP.Addr = listener.Addr().String()
	_ = listener.Close()
	cfg.Log = xlog.LogConfig{Level: "disabled"}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- morning.Run(runCtx, *cfg) }()
	t.Cleanup(func() {
		http.DefaultClient.CloseIdleConnections()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("morning run: %v", err)
		}
	})
	origin := "http://" + cfg.HTTP.Addr
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(origin + "/health")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return origin, operatorKeyForCLI(t, origin)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("morning did not become healthy")
	return "", ""
}

// operatorKeyForCLI logs in as the administrator and reads the default API Key; credentials stay within the test process.
func operatorKeyForCLI(t *testing.T, origin string) string {
	t.Helper()
	return "test-admin-key"
}

func writeEnvFileWithAPIKey(t *testing.T, home, server, apiKey string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(os.Getenv("MORNING_HOME"), ".env")
	content := "MORNING_AGENT_SESSION_SERVER=" + server + "\nMORNING_AGENT_SESSION_API_KEY=" + apiKey + "\n"
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
}

func waitForStatus(t *testing.T, home string, exited <-chan int, condition func(*ipc.Status) bool) *ipc.Status {
	t.Helper()
	ctx, cancel := context.WithCancel(testutil.Context(t))
	defer cancel()
	ready := make(chan *ipc.Status, 1)
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			status, err := daemon.Status(ctx, home)
			if err == nil && condition(status) {
				ready <- status
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	select {
	case status := <-ready:
		return status
	case code := <-exited:
		t.Fatalf("foreground daemon exited before status satisfied the condition: %d", code)
	case <-ctx.Done():
		t.Fatalf("status did not satisfy the condition: %v", ctx.Err())
	}
	return nil
}
