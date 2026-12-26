package channel

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestLocalAgentHelperProcess(t *testing.T) {
	if os.Getenv("MORNING_LOCAL_AGENTS_TEST_SLEEP") != "1" {
		return
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	<-ch
	os.Exit(0)
}

func TestLocalAgentsLifecycleAndIsolation(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := New(8, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		channels.SetSocketAddress(filepath.Join(t.TempDir(), "channel.sock"))
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		settings := setting.New(store)
		var commandCalls int
		command := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			commandCalls++
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			account := lockedAccount
			if account == "" {
				account = "alice@workstation"
			}
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}
		probe := func(agent string) (string, bool) {
			return "/synthetic/" + agent, agent == "claude" || agent == "codex"
		}
		ctx := t.Context()
		manager, err := NewLocalAgents(ctx, channels, settings, command, probe)
		if err != nil {
			t.Fatalf("NewLocalAgents: %v", err)
		}
		if commandCalls != 0 {
			t.Fatalf("NewLocalAgents invoked command %d times with nothing enabled", commandCalls)
		}

		items, err := manager.List(ctx)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(items) != 4 {
			t.Fatalf("List len = %d, want 4", len(items))
		}
		wantOrder := []struct {
			agent, channelType, title string
			available                 bool
		}{
			{"claude", "claude-code", "Claude Code", true},
			{"codex", "codex", "Codex", true},
			{"pi", "pi", "Pi", false},
			{"agy", "antigravity", "Antigravity", false},
		}
		for i, want := range wantOrder {
			got := items[i]
			if got.Agent != want.agent || got.ChannelType != want.channelType || got.Title != want.title || got.Available != want.available || got.Enabled || got.ProcessState != "stopped" || got.ChannelID != "" || !got.Supported {
				t.Fatalf("items[%d] = %+v, want %+v", i, got, want)
			}
		}
		if commandCalls != 0 {
			t.Fatalf("List invoked command %d times", commandCalls)
		}

		if _, err := manager.SetEnabled(ctx, "unknown", true); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("unknown agent error = %v, want ErrInvalidArgument", err)
		}

		claudeStatus, err := manager.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatalf("enable claude: %v", err)
		}
		if !claudeStatus.Enabled || claudeStatus.ChannelID == "" || claudeStatus.ChannelType != "claude-code" {
			t.Fatalf("claude status = %+v", claudeStatus)
		}
		if manager.IsChannelDisabled(claudeStatus.ChannelID) {
			t.Fatal("enabled claude channel reported disabled")
		}
		claudeRow, err := store.Channel(ctx, string(claudeStatus.ChannelID))
		if err != nil || claudeRow.Name != "Claude Code" || claudeRow.AccountID != "alice@workstation" {
			t.Fatalf("claude row = %+v, err = %v", claudeRow, err)
		}

		codexStatus, err := manager.SetEnabled(ctx, "codex", true)
		if err != nil {
			t.Fatalf("enable codex: %v", err)
		}
		if !codexStatus.Enabled || codexStatus.ChannelID == "" || codexStatus.ChannelID == claudeStatus.ChannelID {
			t.Fatalf("codex status = %+v (claude=%s)", codexStatus, claudeStatus.ChannelID)
		}
		codexRow, err := store.Channel(ctx, string(codexStatus.ChannelID))
		if err != nil || codexRow.Name != "Codex" || codexRow.AccountID != "alice@workstation" {
			t.Fatalf("codex row = %+v, err = %v", codexRow, err)
		}

		disabledClaude, err := manager.SetEnabled(ctx, "claude", false)
		if err != nil {
			t.Fatalf("disable claude: %v", err)
		}
		if disabledClaude.Enabled || disabledClaude.ChannelID != claudeStatus.ChannelID || disabledClaude.ProcessState != "stopped" {
			t.Fatalf("disabled claude = %+v", disabledClaude)
		}
		if !manager.IsChannelDisabled(claudeStatus.ChannelID) {
			t.Fatal("disabled claude channel did not report disabled")
		}
		if manager.IsChannelDisabled(codexStatus.ChannelID) {
			t.Fatal("disabling claude affected codex disabled flag")
		}
		if phase, _ := channels.LocalStatus(codexStatus.ChannelID); phase == "stopped" || phase == "" {
			t.Fatalf("disabling claude stopped codex: phase=%q", phase)
		}

		reenabledClaude, err := manager.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatalf("re-enable claude: %v", err)
		}
		if !reenabledClaude.Enabled || reenabledClaude.ChannelID != claudeStatus.ChannelID {
			t.Fatalf("re-enabled claude = %+v, want reused channel %s", reenabledClaude, claudeStatus.ChannelID)
		}
		if manager.IsChannelDisabled(claudeStatus.ChannelID) {
			t.Fatal("re-enabled claude channel still reported disabled")
		}

		if _, err := manager.SetEnabled(ctx, "codex", false); err != nil {
			t.Fatalf("disable codex: %v", err)
		}
		if _, err := manager.SetEnabled(ctx, "claude", false); err != nil {
			t.Fatalf("disable claude again: %v", err)
		}

		restarted, err := NewLocalAgents(ctx, channels, settings, command, probe)
		if err != nil {
			t.Fatalf("restart NewLocalAgents: %v", err)
		}
		if !restarted.IsChannelDisabled(claudeStatus.ChannelID) || !restarted.IsChannelDisabled(codexStatus.ChannelID) {
			t.Fatal("restarted manager did not restore disabled cache")
		}
	})
}

func TestLocalAgentsUnsupportedOS(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := New(4, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		manager := &LocalAgents{
			ctx:       t.Context(),
			channels:  channels,
			settings:  setting.New(store),
			supported: false,
			disabled:  make(map[base.ChannelID]bool),
		}
		items, err := manager.List(t.Context())
		if err != nil || len(items) != 4 {
			t.Fatalf("List = %+v, %v", items, err)
		}
		for _, item := range items {
			if item.Supported {
				t.Fatalf("item %s reported supported on unsupported OS", item.Agent)
			}
		}
		if _, err := manager.SetEnabled(t.Context(), "claude", true); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("enable on unsupported OS = %v, want ErrUnavailable", err)
		}
		if got, err := manager.SetEnabled(t.Context(), "claude", false); err != nil || got.Enabled {
			t.Fatalf("disable on unsupported OS = %+v, %v", got, err)
		}
	})
}

func TestLocalAgentsSkipsAutoStartWithoutSocketAddress(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := New(4, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		settings := setting.New(store)
		if err := settings.Set(t.Context(), localAgentsSetting, `{"accountID":"alice@workstation","agents":{"claude":{"enabled":true}}}`, "seed"); err != nil {
			t.Fatal(err)
		}
		command := func(_ context.Context, agent, account string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}
		manager, err := NewLocalAgents(t.Context(), channels, settings, command, nil)
		if err != nil {
			t.Fatalf("NewLocalAgents without socket address should degrade cleanly, got: %v", err)
		}
		items, err := manager.List(t.Context())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		var found bool
		for _, item := range items {
			if item.Agent == "claude" {
				found = true
				if !item.Enabled || item.ProcessState != "stopped" {
					t.Fatalf("claude status = %+v, want enabled=true processState=stopped", item)
				}
			}
		}
		if !found {
			t.Fatal("claude agent missing from List")
		}
	})
}

func TestLocalAgentsIgnoresRetiredOpenCodeConfig(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := New(4, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		channels.SetSocketAddress(filepath.Join(t.TempDir(), "channel.sock"))
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		ctx := t.Context()
		legacyChannel, err := store.EnsureChannel(ctx, base.ChannelTypeOpenCode, "alice@workstation")
		if err != nil {
			t.Fatal(err)
		}
		settings := setting.New(store)
		seed := `{"accountID":"alice@workstation","agents":{"opencode":{"enabled":true,"channelID":"` + string(legacyChannel.ID) + `"},"claude":{"enabled":false}}}`
		if err := settings.Set(ctx, localAgentsSetting, seed, "legacy opencode seed"); err != nil {
			t.Fatal(err)
		}
		var commandCalls int
		command := func(_ context.Context, agent, _ string) (LocalConfig, error) {
			commandCalls++
			t.Errorf("command unexpectedly invoked for %q during legacy opencode startup", agent)
			return LocalConfig{}, errors.ErrInvalidArgument
		}
		probe := func(agent string) (string, bool) {
			return "/synthetic/" + agent, false
		}
		manager, err := NewLocalAgents(ctx, channels, settings, command, probe)
		if err != nil {
			t.Fatalf("NewLocalAgents failed with legacy enabled opencode config: %v", err)
		}
		if commandCalls != 0 {
			t.Fatalf("NewLocalAgents launched %d processes for retired opencode config, want 0", commandCalls)
		}
		items, err := manager.List(ctx)
		if err != nil {
			t.Fatalf("List with legacy opencode config: %v", err)
		}
		if len(items) != 4 {
			t.Fatalf("List len = %d, want 4 (%+v)", len(items), items)
		}
		for i, wantAgent := range []string{"claude", "codex", "pi", "agy"} {
			if items[i].Agent != wantAgent {
				t.Fatalf("items[%d].Agent = %q, want %q", i, items[i].Agent, wantAgent)
			}
		}
		if manager.IsChannelDisabled(legacyChannel.ID) {
			t.Fatal("retired opencode channel should not be flagged as disabled managed agent")
		}
		for _, enabled := range []bool{true, false} {
			if _, err := manager.SetEnabled(ctx, "opencode", enabled); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("SetEnabled(opencode, %v) = %v, want ErrInvalidArgument", enabled, err)
			}
		}
	})
}

// TestDisabledLocalAgentEmitsZeroChannelOfflineOnDisableAndRestart verifies M1:
// Explicitly disabling a local agent channel and restarting Morning while disabled emits zero channel.offline events,
// while an enabled unconnected local channel still emits channel.offline after the threshold.
func TestDisabledLocalAgentEmitsZeroChannelOfflineOnDisableAndRestart(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		settings := setting.New(store)
		sockDir := t.TempDir()
		command := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			account := lockedAccount
			if account == "" {
				account = "alice@workstation"
			}
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}
		probe := func(agent string) (string, bool) {
			return "/synthetic/" + agent, agent == "claude" || agent == "codex"
		}

		hub1, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub1.Close()
		hub1.SetAdmission(store, MessageValue)
		sub1, err := hub1.Subscribe(event.ChannelOffline, "m1-disable-live")
		if err != nil {
			t.Fatal(err)
		}
		defer sub1.Stop()

		channels1, err := New(8, ToolConfig{Timeout: time.Second}, store, nil, hub1)
		if err != nil {
			t.Fatal(err)
		}
		channels1.SetSocketAddress(filepath.Join(sockDir, "channel1.sock"))
		channels1.SetOfflineThreshold(100 * time.Millisecond)
		if err := channels1.Start(ctx); err != nil {
			t.Fatal(err)
		}
		manager1, err := NewLocalAgents(ctx, channels1, settings, command, probe)
		if err != nil {
			t.Fatal(err)
		}

		claudeStatus, err := manager1.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatal(err)
		}
		codexStatus, err := manager1.SetEnabled(ctx, "codex", true)
		if err != nil {
			t.Fatal(err)
		}

		channels1.mu.Lock()
		if child := channels1.children[claudeStatus.ChannelID]; child != nil {
			bCtx, bCancel := context.WithCancel(ctx)
			b := &binding{info: model.Channel{ID: claudeStatus.ChannelID, ChannelType: claudeStatus.ChannelType}, online: true, ctx: bCtx, cancel: bCancel}
			channels1.bindings[claudeStatus.ChannelID] = b
			child.binding = b
		}
		channels1.mu.Unlock()

		if _, err := manager1.SetEnabled(ctx, "claude", false); err != nil {
			t.Fatalf("disable claude: %v", err)
		}
		if !manager1.IsChannelDisabled(claudeStatus.ChannelID) {
			t.Fatal("claude channel must report disabled after SetEnabled(false)")
		}

		select {
		case got := <-sub1.Events():
			if got.ChannelID == string(claudeStatus.ChannelID) {
				t.Fatalf("disabling claude emitted unexpected channel.offline: %+v", got)
			}
		case <-time.After(220 * time.Millisecond):
		}

		manager1.Close()
		if err := channels1.Close(); err != nil {
			t.Fatal(err)
		}
		rows1, err := store.ListEventAdmissions(ctx, claudeStatus.ChannelID, model.Page{Limit: 10})
		if err != nil || len(rows1) != 0 {
			t.Fatalf("disabled claude event_log rows before restart = %+v (%v), want 0", rows1, err)
		}

		hub2, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub2.Close()
		hub2.SetAdmission(store, MessageValue)
		sub2, err := hub2.Subscribe(event.ChannelOffline, "m1-restart")
		if err != nil {
			t.Fatal(err)
		}
		defer sub2.Stop()

		channels2, err := New(8, ToolConfig{Timeout: time.Second}, store, nil, hub2)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels2.Close() })
		channels2.SetSocketAddress(filepath.Join(sockDir, "channel2.sock"))
		channels2.SetOfflineThreshold(100 * time.Millisecond)
		if err := channels2.Start(ctx); err != nil {
			t.Fatal(err)
		}
		manager2, err := NewLocalAgents(ctx, channels2, settings, command, probe)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(manager2.Close)

		sawCodexOffline := false
		deadline := time.After(450 * time.Millisecond)
		for {
			select {
			case got := <-sub2.Events():
				if got.ChannelID == string(claudeStatus.ChannelID) {
					t.Fatalf("disabled claude emitted channel.offline after restart: %+v", got)
				}
				if got.ChannelID == string(codexStatus.ChannelID) {
					sawCodexOffline = true
				}
			case <-deadline:
				if !sawCodexOffline {
					t.Fatal("enabled unconnected codex channel did not emit channel.offline after restart")
				}
				rowsClaude, err := store.ListEventAdmissions(ctx, claudeStatus.ChannelID, model.Page{Limit: 10})
				if err != nil || len(rowsClaude) != 0 {
					t.Fatalf("disabled claude event_log rows after restart = %+v (%v), want 0", rowsClaude, err)
				}
				rowsCodex, err := store.ListEventAdmissions(ctx, codexStatus.ChannelID, model.Page{Limit: 10})
				if err != nil || len(rowsCodex) == 0 || rowsCodex[0].Type != event.ChannelOffline {
					t.Fatalf("enabled codex event_log rows after restart = %+v (%v), want channel.offline", rowsCodex, err)
				}
				return
			}
		}
	})
}

type blockingLocalAgentSettings struct {
	inner   LocalAgentSettings
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingLocalAgentSettings) Get(ctx context.Context, key string) (string, error) {
	if key == localAgentsSetting {
		b.once.Do(func() { close(b.entered) })
		select {
		case <-b.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return b.inner.Get(ctx, key)
}

func (b *blockingLocalAgentSettings) Set(ctx context.Context, key, value, desc string) error {
	return b.inner.Set(ctx, key, value, desc)
}

// TestDelayedSettingsLoadDoesNotEmitChannelOfflineForDisabledAgent verifies M1 startup ordering:
// If persisted settings loading in NewLocalAgents is delayed past offlineThreshold after channels.Start,
// disabled local agent channels emit 0 channel.offline events and 0 event_log rows, while enabled unconnected channels still emit 1.
func TestDelayedSettingsLoadDoesNotEmitChannelOfflineForDisabledAgent(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		settings := setting.New(store)
		sockDir := t.TempDir()
		command := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			account := lockedAccount
			if account == "" {
				account = "bob@workstation"
			}
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}
		probe := func(agent string) (string, bool) {
			return "/synthetic/" + agent, agent == "claude" || agent == "codex"
		}

		channels1, err := New(8, ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		channels1.SetSocketAddress(filepath.Join(sockDir, "c1.sock"))
		manager1, err := NewLocalAgents(ctx, channels1, settings, command, probe)
		if err != nil {
			t.Fatal(err)
		}
		claudeStatus, err := manager1.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatal(err)
		}
		codexStatus, err := manager1.SetEnabled(ctx, "codex", true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := manager1.SetEnabled(ctx, "claude", false); err != nil {
			t.Fatal(err)
		}
		manager1.Close()
		if err := channels1.Close(); err != nil {
			t.Fatal(err)
		}

		hub2, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub2.Close()
		hub2.SetAdmission(store, MessageValue)
		sub2, err := hub2.Subscribe(event.ChannelOffline, "m1-delayed-settings")
		if err != nil {
			t.Fatal(err)
		}
		defer sub2.Stop()

		channels2, err := New(8, ToolConfig{Timeout: time.Second}, store, nil, hub2)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels2.Close() })
		channels2.SetSocketAddress(filepath.Join(sockDir, "c2.sock"))
		channels2.SetOfflineThreshold(100 * time.Millisecond)
		if err := channels2.Start(ctx); err != nil {
			t.Fatal(err)
		}

		slowSettings := &blockingLocalAgentSettings{
			inner:   settings,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		type initResult struct {
			mgr *LocalAgents
			err error
		}
		initDone := make(chan initResult, 1)
		go func() {
			mgr, initErr := NewLocalAgents(ctx, channels2, slowSettings, command, probe)
			initDone <- initResult{mgr: mgr, err: initErr}
		}()

		select {
		case <-slowSettings.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("NewLocalAgents did not reach settings.Get")
		}

		select {
		case premature := <-sub2.Events():
			t.Fatalf("channel.offline fired before persisted disabled settings finished loading: %+v", premature)
		case <-time.After(250 * time.Millisecond):
		}

		close(slowSettings.release)
		res := <-initDone
		if res.err != nil {
			t.Fatalf("NewLocalAgents after release: %v", res.err)
		}
		t.Cleanup(res.mgr.Close)

		codexCount := 0
		firstTimer := time.NewTimer(3 * time.Second)
		defer firstTimer.Stop()
		for codexCount == 0 {
			select {
			case got := <-sub2.Events():
				if got.ChannelID == string(claudeStatus.ChannelID) {
					t.Fatalf("disabled claude emitted channel.offline after delayed settings load: %+v", got)
				}
				if got.ChannelID == string(codexStatus.ChannelID) {
					codexCount++
				}
			case <-firstTimer.C:
				t.Fatalf("enabled unconnected codex channel.offline count = %d, want 1", codexCount)
			}
		}

		quietTimer := time.NewTimer(250 * time.Millisecond)
		defer quietTimer.Stop()
		for {
			select {
			case got := <-sub2.Events():
				if got.ChannelID == string(claudeStatus.ChannelID) {
					t.Fatalf("disabled claude emitted channel.offline after delayed settings load: %+v", got)
				}
				if got.ChannelID == string(codexStatus.ChannelID) {
					codexCount++
				}
			case <-quietTimer.C:
				if codexCount != 1 {
					t.Fatalf("enabled unconnected codex channel.offline count = %d, want 1", codexCount)
				}
				rowsClaude, err := store.ListEventAdmissions(ctx, claudeStatus.ChannelID, model.Page{Limit: 10})
				if err != nil || len(rowsClaude) != 0 {
					t.Fatalf("disabled claude event_log rows = %+v (%v), want 0", rowsClaude, err)
				}
				rowsCodex, err := store.ListEventAdmissions(ctx, codexStatus.ChannelID, model.Page{Limit: 10})
				if err != nil || len(rowsCodex) != 1 || rowsCodex[0].Type != event.ChannelOffline {
					t.Fatalf("enabled codex event_log rows = %+v (%v), want 1 channel.offline", rowsCodex, err)
				}
				return
			}
		}
	})
}
