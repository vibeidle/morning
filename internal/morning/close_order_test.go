package morning

import (
	"context"
	"encoding/json/jsontext"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/internal/workflow"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestServiceCloseDrainsExecutionBeforePluginsAndChannelSocket verifies that Service.Close keeps
// plugins and channel.sock available while in-flight workflow Runs drain, closes both before
// returning, and tolerates repeated calls.
func TestServiceCloseDrainsExecutionBeforePluginsAndChannelSocket(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: assembled application opens databases")
	}
	t.Parallel()
	home, err := os.MkdirTemp("", "mclose-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	defaults := &conf.Config{Home: home}
	cfg, err := confm.Decode[conf.Config](confm.WithEnvPrefix(defaults.EnvPrefix()), confm.WithSetDefault(defaults.SetDefaults), confm.WithEnvFiles())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Home = home
	cfg.PluginAutoApprove = true
	cfg.Log.Level = "disabled"
	accounttest.Configure(t, cfg)
	logs, err := xlog.Open(cfg.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	adminCtx := morningtool.WithAccess(auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	bundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "draincheck",
			Version:     "1.0.0",
			Description: "Drain check fixture",
			Tools: map[string]model.PluginTool{
				"ping": {
					Script:       "ping.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
					ReadOnly:     true,
				},
			},
		},
		Files: map[string][]byte{
			"ping.js": []byte(`export default () => ({ok:true})`),
		},
	}
	if _, err := app.plugins.Install(adminCtx, bundle, ""); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(home, "run", "channel.sock")
	if conn, err := net.DialTimeout("unix", socketPath, time.Second); err != nil {
		t.Fatalf("channel.sock positive control failed: %v", err)
	} else {
		_ = conn.Close()
	}

	type drainObservation struct {
		pluginErr error
		socketErr error
	}
	started := make(chan struct{})
	observed := make(chan drainObservation, 1)
	rawConfig, err := sqltype.EncodeJSON(model.RunConfig{Subject: auth.LocalAdmin})
	if err != nil {
		t.Fatal(err)
	}
	run := workflowmodel.Run{
		ID:         base.NewRunID(),
		OriginKind: "api",
		Status:     "running",
		Config:     rawConfig,
		StartedAt:  time.Now(),
	}
	if _, err := app.runs.Start(t.Context(), run, func(runCtx context.Context, _ workflowmodel.Run, _ *workflow.Flow) (workflow.Outcome, error) {
		close(started)
		<-runCtx.Done()
		_, pluginErr := app.plugins.Resolve(adminCtx, "draincheck.ping")
		conn, socketErr := net.DialTimeout("unix", socketPath, time.Second)
		if conn != nil {
			_ = conn.Close()
		}
		observed <- drainObservation{pluginErr: pluginErr, socketErr: socketErr}
		return workflow.Outcome{Status: "canceled"}, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	<-started

	if err := app.Close(); err != nil {
		t.Fatalf("first Service.Close failed: %v", err)
	}
	obs := <-observed
	if obs.pluginErr != nil {
		t.Errorf("plugins closed before runs drained: %v", obs.pluginErr)
	}
	if obs.socketErr != nil {
		t.Errorf("channel.sock closed before runs/channels drained: %v", obs.socketErr)
	}
	if _, err := app.plugins.Resolve(adminCtx, "draincheck.ping"); err == nil {
		t.Errorf("plugins still accepted calls after Service.Close")
	}
	if conn, err := net.DialTimeout("unix", socketPath, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Errorf("channel.sock still accepted connections after Service.Close")
	}
	if err := app.Close(); err != nil {
		t.Fatalf("second Service.Close failed: %v", err)
	}
}
