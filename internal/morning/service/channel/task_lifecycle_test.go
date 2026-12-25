package channel_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

type taskChannelAuthorizer struct{}

func (taskChannelAuthorizer) ChannelAccess(_ context.Context, authorization string) (*auth.Principal, error) {
	if _, ok := auth.ParseBearer([]string{authorization}, false); !ok {
		return nil, errors.ErrUnauthenticated
	}
	return &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture", ChannelAccess: true}, nil
}

// TestChannelTasksSDKExpiryAndRestart uses real SDK reports and public reads across a recovered identity.
func TestChannelTasksSDKExpiryAndRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real SDK Channel and SQLite")
	}
	t.Parallel()
	store := channeltest.Store(t)
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "tasks"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "reader"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	var handler atomic.Value
	assemble := func() *service.Service {
		manager, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, taskChannelAuthorizer{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		s, err := morninghttp.New(morninghttp.Deps{Config: baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576}, Logs: logs, Auth: authentication, Channels: manager, CallTimeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		handler.Store(s.Handler())
		t.Cleanup(func() { manager.Close() })
		return manager
	}
	manager := assemble()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.Load().(http.Handler).ServeHTTP(w, r) }))
	defer server.Close()
	stateDir := t.TempDir()
	source, err := sdk.New(sdk.Config{MorningURL: server.URL, Key: "fixture", StateDir: stateDir, Info: channelmodel.Info{ChannelType: "fixture", AccountID: "lifecycle"}})
	if err != nil {
		t.Fatal(err)
	}
	wait := func(ready func() bool) {
		t.Helper()
		deadline := time.NewTimer(time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for !ready() {
			select {
			case <-deadline.C:
				t.Fatal("task lifecycle result not visible")
			case <-tick.C:
			}
		}
	}
	run := func() func() {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- source.Run(ctx) }()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(time.Second):
				t.Error("SDK did not stop")
			}
		}
		t.Cleanup(stop)
		wait(func() bool { return manager.IsOnline(base.ChannelID(source.ChannelID())) })
		return stop
	}
	read := func() []channelmodel.Task {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/v1/channels/"+source.ChannelID()+"/tasks", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer reader")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result struct {
			Data struct {
				Items []channelmodel.Task `json:"items"`
			} `json:"data"`
		}
		if err := json.UnmarshalRead(resp.Body, &result); err != nil || resp.StatusCode != 200 {
			t.Fatalf("task read: %d %v", resp.StatusCode, err)
		}
		return result.Data.Items
	}
	report := func(id string) {
		t.Helper()
		if _, err := source.StartTask(channelmodel.Task{ID: id, Type: "index", Title: "Current work", State: "running"}); err != nil {
			t.Fatal(err)
		}
		wait(func() bool { return len(read()) > 0 })
	}
	stop := run()
	report("expires")
	id := source.ChannelID()
	service.AgeReadyHeartbeatForTest(t, manager, base.ChannelID(id))
	if got := read(); len(got) != 0 {
		t.Fatalf("expired heartbeat exposed tasks: %+v", got)
	}
	credentials, err := os.ReadDir(stateDir)
	if err != nil || len(credentials) != 1 {
		t.Fatal(credentials, err)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, credentials[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Finger       string                    `json:"finger"`
		Registration channelmodel.Registration `json:"registration"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if err := manager.Heartbeat(base.ChannelID(id), saved.Finger); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 0 {
		t.Fatal("late heartbeat revived expired task list")
	}
	report("expires-again")
	service.AgeReadyHeartbeatForTest(t, manager, base.ChannelID(id))
	service.ExpireForTest(manager, time.Now())
	stop()
	stop = run()
	if source.ChannelID() != id || len(read()) != 0 {
		t.Fatal("Key recovery replayed tasks or changed identity")
	}
	report("restart")
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	stop()
	manager = assemble()
	if got := read(); len(got) != 0 {
		t.Fatalf("server restart restored tasks from the same database: %+v", got)
	}
	run()
	if source.ChannelID() != id || len(read()) != 0 {
		t.Fatal("restart recovery replayed tasks")
	}
}
