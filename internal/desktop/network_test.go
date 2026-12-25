package desktop

import (
	stderrors "errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestSharingMenu(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   model.LANSharing
		label   string
		checked bool
		enabled bool
	}{
		{"http off", model.LANSharing{HTTPEnabled: false}, "Share on local network — unavailable", false, false},
		{"http off with saved lan", model.LANSharing{Enabled: true, HTTPEnabled: false}, "Share on local network — unavailable", false, false},
		{"http on local", model.LANSharing{HTTPEnabled: true, Enabled: false}, "Share on local network", false, true},
		{"http on lan", model.LANSharing{HTTPEnabled: true, Enabled: true}, "Share on local network", true, true},
		{"fixed loopback", model.LANSharing{HTTPEnabled: true, ReadOnly: true, Reason: "MORNING_HTTP_ADDR fixes the listener"}, "Share on local network — MORNING_HTTP_ADDR fixes the listener", false, false},
		{"fixed wildcard", model.LANSharing{HTTPEnabled: true, Enabled: true, ReadOnly: true, Reason: "MORNING_HTTP_ADDR fixes the listener"}, "Share on local network — MORNING_HTTP_ADDR fixes the listener", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			label, checked, enabled := sharingMenu(tc.state)
			if label != tc.label || checked != tc.checked || enabled != tc.enabled {
				t.Fatalf("menu = (%q, checked=%v, enabled=%v), want (%q, checked=%v, enabled=%v)", label, checked, enabled, tc.label, tc.checked, tc.enabled)
			}
		})
	}
}

func TestTrayAgentLabel(t *testing.T) {
	claudeSpec, _ := base.LookupLocalAgent(base.LocalAgentClaude)
	piSpec, _ := base.LookupLocalAgent(base.LocalAgentPi)
	for _, locale := range []struct {
		tag         string
		connecting  string
		unavailable string
		off         string
		enabledTwo  string
		failedOne   string
		claudeOn    string
		piAbsent    string
	}{
		{
			tag:         "en",
			connecting:  "Local Agents — connecting",
			unavailable: "Local Agents — unavailable",
			off:         "Local Agents — Off",
			enabledTwo:  "Local Agents — 2 enabled",
			failedOne:   "Local Agents — 1 failed",
			claudeOn:    "Claude Code — Online",
			piAbsent:    "Pi — Not detected",
		},
		{
			tag:         "zh-Hans",
			connecting:  "本机 Agent — 正在连接",
			unavailable: "本机 Agent — 不可用",
			off:         "本机 Agent — 未启用",
			enabledTwo:  "本机 Agent — 已启用 2 项",
			failedOne:   "本机 Agent — 1 项启动失败",
			claudeOn:    "Claude Code — 在线",
			piAbsent:    "Pi — 未检测到目录",
		},
	} {
		t.Run(locale.tag, func(t *testing.T) {
			t.Setenv("MYGO_LOCALE", locale.tag)
			if got := (trayLabels{agent: trayConnecting}).agentsLabel(); got != locale.connecting {
				t.Errorf("connecting = %q, want %q", got, locale.connecting)
			}
			if got := (trayLabels{agent: trayUnavailable}).agentsLabel(); got != locale.unavailable {
				t.Errorf("unavailable = %q, want %q", got, locale.unavailable)
			}
			offState := trayLabels{agent: trayReady, agents: []localAgentState{
				{Agent: "claude", Title: "Claude Code", Supported: true, Available: true, Enabled: false, ProcessState: "stopped"},
				{Agent: "pi", Title: "Pi", Supported: true, Available: false, Enabled: false, ProcessState: "stopped"},
			}}
			if got := offState.agentsLabel(); got != locale.off {
				t.Errorf("off = %q, want %q", got, locale.off)
			}
			if got, checked, enabled := offState.agentItemState(piSpec); got != locale.piAbsent || checked || !enabled {
				t.Errorf("pi absent = (%q, %v, %v), want (%q, false, true)", got, checked, enabled, locale.piAbsent)
			}
			enabledState := trayLabels{agent: trayReady, agents: []localAgentState{
				{Agent: "claude", Title: "Claude Code", Supported: true, Available: true, Enabled: true, ProcessState: "online"},
				{Agent: "codex", Title: "Codex", Supported: true, Available: true, Enabled: true, ProcessState: "starting"},
			}}
			if got := enabledState.agentsLabel(); got != locale.enabledTwo {
				t.Errorf("enabled = %q, want %q", got, locale.enabledTwo)
			}
			if got, checked, enabled := enabledState.agentItemState(claudeSpec); got != locale.claudeOn || !checked || !enabled {
				t.Errorf("claude online = (%q, %v, %v), want (%q, true, true)", got, checked, enabled, locale.claudeOn)
			}
			failedState := trayLabels{agent: trayReady, agents: []localAgentState{
				{Agent: "claude", Title: "Claude Code", Supported: true, Available: true, Enabled: true, ProcessState: "failed"},
			}}
			if got := failedState.agentsLabel(); got != locale.failedOne {
				t.Errorf("failed = %q, want %q", got, locale.failedOne)
			}
		})
	}
}

func TestSocketLANSharing(t *testing.T) {
	ctx, _, client := nativeTestService(t)
	var state struct {
		Enabled   bool   `json:"enabled"`
		ReadOnly  bool   `json:"readOnly"`
		Reason    string `json:"reason"`
		PublicURL string `json:"publicURL"`
	}
	if err := socketJSON(ctx, client, "GET", "/api/v1/lan-sharing", nil, &state); err != nil {
		t.Fatal(err)
	}
	if state.Enabled || !state.ReadOnly || !strings.Contains(state.Reason, "MORNING_HTTP_ADDR") || state.PublicURL == "" {
		t.Fatalf("sharing state lost: %+v", state)
	}
	err := socketJSON(ctx, client, "PUT", "/api/v1/lan-sharing", map[string]bool{"enabled": true}, nil)
	if e, ok := stderrors.AsType[*socketError](err); !ok || e.status != http.StatusConflict {
		t.Fatalf("fixed listener accepted change: %v", err)
	}
}

// TestSocketLANSharingFailures uses a short home because named subtests can exceed the macOS socket path limit of 104 bytes.
func TestSocketLANSharingFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"unauthorized", "", 401}, {"read only", `{"message":"MORNING_HTTP_ADDR fixes the listener"}`, 409},
		{"malformed", "not json", 200}, {"redirect", `{"code":302}`, 302},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := os.MkdirTemp("", "m400-lan-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(home) })
			if err := os.MkdirAll(filepath.Join(home, "run"), 0700); err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("unix", filepath.Join(home, "run", "channel.sock"))
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/lan-sharing" {
					t.Error("followed API redirect")
					w.WriteHeader(500)
					return
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})}
			done := make(chan error, 1)
			go func() { done <- server.Serve(listener) }()
			defer func() {
				server.Close()
				if err := <-done; err != http.ErrServerClosed {
					t.Error(err)
				}
			}()
			client := socketClient(home)
			defer client.CloseIdleConnections()
			if err := socketJSON(t.Context(), client, "PUT", "/api/v1/lan-sharing", map[string]bool{"enabled": true}, nil); err == nil {
				t.Fatal("failed operation reported success")
			}
		})
	}
}
