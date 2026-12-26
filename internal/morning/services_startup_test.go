//go:build darwin || linux

package morning

import (
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/testutil/execjobtest"
)

func TestMorningStartupRecoversManagedServicesWithChannelAddress(t *testing.T) {
	t.Parallel()
	home, err := os.MkdirTemp("", "ms-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	cfg, logs := newSchemaTestConfig(t, home)
	cfg.PluginAutoApprove = true

	app1, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatalf("first startup failed: %v", err)
	}

	const pkg = "startup-svc"
	workDir := t.TempDir()
	outFile := filepath.Join(workDir, "started.txt")
	pidFile := filepath.Join(workDir, "svc.pid")
	script := execjobtest.Script(t, workDir, "echo-sock", `
printf 'ADDR=%s\nSUP=%s\nDATA=%s\n' "$MORNING_CHANNEL_ADDRESS" "$MORNING_SERVICE_SUPERVISED" "$MORNING_PLUGIN_DATA_DIR" > "$1"
printf '%s\n' "$$" > "$2"
while IFS= read -r _; do :; done
`)
	bundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        pkg,
			Description: "Startup managed service test",
			Version:     "1.0.0",
			Permissions: []string{model.PluginPermExec},
			Tools: map[string]model.PluginTool{
				"start": {
					Description:  "start",
					Script:       "start.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
		},
		Files: map[string][]byte{
			"start.js": []byte(`export default input => morning.exec.startService(input)`),
		},
	}

	adminCtx := auth.WithPrincipal(
		morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true}),
		&auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin},
	)
	if _, err := app1.plugins.Install(adminCtx, bundle, ""); err != nil {
		_ = app1.Close()
		t.Fatalf("install plugin: %v", err)
	}
	snap, err := app1.plugins.Accept(adminCtx, pkg+".start", jsontext.Value(`{"name":"daemon","argv":["`+script+`","`+outFile+`","`+pidFile+`"]}`))
	if err != nil {
		_ = app1.Close()
		t.Fatalf("accept tool: %v", err)
	}
	if _, err := app1.plugins.Run(adminCtx, snap, nil); err != nil {
		_ = app1.Close()
		t.Fatalf("run startService: %v", err)
	}

	readPID := func() int {
		raw, err := os.ReadFile(pidFile)
		if err != nil || !strings.HasSuffix(string(raw), "\n") {
			return 0
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid
	}
	waitCond := func(cond func() bool, msg string) {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for !cond() {
			select {
			case <-tick.C:
			case <-deadline.C:
				t.Fatal(msg)
			}
		}
	}

	var pid1 int
	waitCond(func() bool {
		pid1 = readPID()
		return pid1 > 0 && execjobtest.Alive(pid1)
	}, "managed service did not start in app1")

	if err := app1.Close(); err != nil {
		t.Fatalf("app1 close failed: %v", err)
	}
	waitCond(func() bool { return !execjobtest.Alive(pid1) }, "app1.Close() did not stop managed service")
	_ = os.Remove(outFile)

	cfg2, logs2 := newSchemaTestConfig(t, home)
	cfg2.PluginAutoApprove = true
	app2, err := New(t.Context(), *cfg2, logs2, auth.Verifiers{})
	if err != nil {
		t.Fatalf("second startup failed: %v", err)
	}
	t.Cleanup(func() { _ = app2.Close() })

	var pid2 int
	waitCond(func() bool {
		pid2 = readPID()
		raw, err := os.ReadFile(outFile)
		return pid2 > 0 && pid2 != pid1 && execjobtest.Alive(pid2) && err == nil && strings.Contains(string(raw), "SUP=1\n")
	}, "app2 did not recover managed service on startup")

	rawOut, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	wantSock := app2.channels.SocketAddress()
	if wantSock == "" {
		t.Fatal("expected non-empty channel socket address after ListenChannel")
	}
	if !strings.Contains(string(rawOut), "ADDR="+wantSock+"\n") {
		t.Fatalf("recovered managed service missing MORNING_CHANNEL_ADDRESS=%s; got:\n%s", wantSock, rawOut)
	}
}
