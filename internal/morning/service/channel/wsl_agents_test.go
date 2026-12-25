package channel

import (
	"context"
	stderrors "errors"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type fakeWSLInspector struct {
	mu         sync.Mutex
	available  bool
	running    []string
	listErr    error
	distros    map[string]wsl.DistroInfo
	onInspect  func(distro string)
	inspectLog []string
}

func (f *fakeWSLInspector) Available() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available
}

func (f *fakeWSLInspector) ListRunning(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return slices.Clone(f.running), nil
}

func (f *fakeWSLInspector) InspectDistro(_ context.Context, distro string) (wsl.DistroInfo, error) {
	f.mu.Lock()
	f.inspectLog = append(f.inspectLog, distro)
	hook := f.onInspect
	f.mu.Unlock()
	if hook != nil {
		hook(distro)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	info, ok := f.distros[distro]
	if !ok {
		return wsl.DistroInfo{}, errors.ErrNotFound
	}
	roots := make(map[string]string, len(info.Roots))
	maps.Copy(roots, info.Roots)
	info.Roots = roots
	return info, nil
}

func (f *fakeWSLInspector) setRunning(distros []string, err error) {
	f.mu.Lock()
	f.running = slices.Clone(distros)
	f.listErr = err
	f.mu.Unlock()
}

type wslCommandCall struct {
	agent     string
	distro    string
	accountID string
	uncRoot   string
	env       []string
}

func TestLocalAgentsWSLLifecycle(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := New(16, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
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
		inspector := &fakeWSLInspector{
			available: true,
			running:   []string{"Debian"},
			distros: map[string]wsl.DistroInfo{
				"Debian": {
					Name: "Debian",
					User: "alice",
					Home: "/home/alice",
					Roots: map[string]string{
						"claude": `\\wsl.localhost\Debian\home\alice\.claude`,
						"codex":  `\\wsl.localhost\Debian\home\alice\.codex`,
						"pi":     `\\wsl.localhost\Debian\home\alice\.pi\agent\sessions`,
						"agy":    `\\wsl.localhost\Debian\home\alice\.gemini\antigravity`,
					},
				},
			},
		}

		nativeCmd := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			account := lockedAccount
			if account == "" {
				account = "winuser@workstation"
			}
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}

		var cmdMu sync.Mutex
		var wslCalls []wslCommandCall
		wslCmd := func(_ context.Context, agent, distro, accountID, uncRoot string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			envKey, ok := wsl.AgentRootEnvKey(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			env := []string{
				"MORNING_LOCAL_AGENTS_TEST_SLEEP=1",
				"MORNING_AGENT_SESSION_ACCOUNT_ID=" + accountID,
				"MORNING_AGENT_SESSION_WSL_DISTRO=" + distro,
				envKey + "=" + uncRoot,
			}
			cmdMu.Lock()
			wslCalls = append(wslCalls, wslCommandCall{
				agent:     agent,
				distro:    distro,
				accountID: accountID,
				uncRoot:   uncRoot,
				env:       env,
			})
			cmdMu.Unlock()
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: accountID, DisplayName: spec.Title + " (WSL: " + distro + ")"},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     env,
				Grace:   time.Second,
			}, nil
		}

		nativeProbe := func(string) (string, bool) { return "", false }

		ctx := t.Context()
		manager, err := NewLocalAgents(ctx, channels, settings, nativeCmd, nativeProbe, WithWSL(WSLConfig{
			Inspector:    inspector,
			Command:      wslCmd,
			Hostname:     func(context.Context) (string, error) { return "workstation", nil },
			PollInterval: time.Hour,
		}))
		if err != nil {
			t.Fatalf("NewLocalAgents: %v", err)
		}
		t.Cleanup(manager.Close)

		items, err := manager.List(ctx)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		byAgent := make(map[string]model.LocalAgentStatus, len(items))
		for _, item := range items {
			byAgent[item.Agent] = item
		}
		if !byAgent["claude"].Available || byAgent["claude"].SourcePath != `\\wsl.localhost\Debian\home\alice\.claude` {
			t.Fatalf("claude WSL availability = %+v", byAgent["claude"])
		}
		if !byAgent["codex"].Available || byAgent["codex"].SourcePath != `\\wsl.localhost\Debian\home\alice\.codex` {
			t.Fatalf("codex WSL availability = %+v", byAgent["codex"])
		}
		if !byAgent["pi"].Available || byAgent["pi"].SourcePath != `\\wsl.localhost\Debian\home\alice\.pi\agent\sessions` {
			t.Fatalf("pi WSL availability = %+v", byAgent["pi"])
		}
		if byAgent["agy"].Available {
			t.Fatalf("agy must not be marked available from WSL: %+v", byAgent["agy"])
		}

		for _, agent := range []string{"claude", "codex", "pi", "agy"} {
			if _, err := manager.SetEnabled(ctx, agent, true); err != nil {
				t.Fatalf("SetEnabled(%s, true): %v", agent, err)
			}
		}

		cmdMu.Lock()
		gotCalls := slices.Clone(wslCalls)
		cmdMu.Unlock()
		seenAgents := make(map[string]wslCommandCall)
		for _, call := range gotCalls {
			seenAgents[call.agent] = call
		}
		if _, hasAgy := seenAgents["agy"]; hasAgy {
			t.Fatal("agy must not be spawned for WSL")
		}
		for _, want := range []struct {
			agent  string
			envKey string
			root   string
			title  string
		}{
			{"claude", "CLAUDE_CONFIG_DIR", `\\wsl.localhost\Debian\home\alice\.claude`, "Claude Code (WSL: Debian)"},
			{"codex", "CODEX_HOME", `\\wsl.localhost\Debian\home\alice\.codex`, "Codex (WSL: Debian)"},
			{"pi", "PI_CODING_AGENT_SESSION_DIR", `\\wsl.localhost\Debian\home\alice\.pi\agent\sessions`, "Pi (WSL: Debian)"},
		} {
			call, ok := seenAgents[want.agent]
			if !ok {
				t.Fatalf("missing WSL spawn for %s", want.agent)
			}
			if call.accountID != "alice@Debian.workstation" || call.distro != "Debian" || call.uncRoot != want.root {
				t.Fatalf("%s WSL call = %+v", want.agent, call)
			}
			if !slices.Contains(call.env, "MORNING_AGENT_SESSION_WSL_DISTRO=Debian") || !slices.Contains(call.env, want.envKey+"="+want.root) {
				t.Fatalf("%s WSL env = %v", want.agent, call.env)
			}
		}

		state, err := manager.readSetting(ctx)
		if err != nil {
			t.Fatal(err)
		}
		claudeWSLID := state.Agents["claude"].WSLChannels["Debian"]
		codexWSLID := state.Agents["codex"].WSLChannels["Debian"]
		if claudeWSLID == "" || codexWSLID == "" {
			t.Fatalf("missing persisted WSL channel IDs: claude=%q codex=%q", claudeWSLID, codexWSLID)
		}
		claudeRow, err := store.Channel(ctx, string(claudeWSLID))
		if err != nil || claudeRow.Name != "Claude Code (WSL: Debian)" || claudeRow.AccountID != "alice@Debian.workstation" {
			t.Fatalf("claude WSL channel row = %+v, err=%v", claudeRow, err)
		}
		if phase, _ := channels.LocalStatus(claudeWSLID); phase == "" || phase == "stopped" {
			t.Fatalf("claude WSL channel phase = %q, want active", phase)
		}

		inspector.setRunning(nil, stderrors.New("transient wsl error"))
		manager.syncWSL(ctx, nil)
		if phase, _ := channels.LocalStatus(claudeWSLID); phase == "" || phase == "stopped" {
			t.Fatalf("transient ListRunning error stopped claude WSL channel: phase=%q", phase)
		}

		inspector.setRunning(nil, nil)
		manager.syncWSL(ctx, nil)
		if phase, _ := channels.LocalStatus(claudeWSLID); phase != "stopped" {
			t.Fatalf("stopped distro did not stop claude WSL channel: phase=%q", phase)
		}
		if _, err := store.Channel(ctx, string(claudeWSLID)); err != nil {
			t.Fatalf("stopped distro removed claude WSL channel row: %v", err)
		}

		inspector.setRunning([]string{"Debian"}, nil)
		manager.syncWSL(ctx, nil)
		stateAfterRestart, err := manager.readSetting(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := stateAfterRestart.Agents["claude"].WSLChannels["Debian"]; got != claudeWSLID {
			t.Fatalf("restarted distro changed channel ID: got %q, want %q", got, claudeWSLID)
		}
		if phase, _ := channels.LocalStatus(claudeWSLID); phase == "" || phase == "stopped" {
			t.Fatalf("restarted distro did not restart claude WSL channel: phase=%q", phase)
		}

		if _, err := manager.SetEnabled(ctx, "claude", false); err != nil {
			t.Fatalf("SetEnabled(claude, false): %v", err)
		}
		if phase, _ := channels.LocalStatus(claudeWSLID); phase != "stopped" {
			t.Fatalf("disabling claude did not stop WSL claude channel: phase=%q", phase)
		}
		if !manager.IsChannelDisabled(claudeWSLID) {
			t.Fatal("disabled claude WSL channel did not report IsChannelDisabled=true")
		}
		if manager.IsChannelDisabled(codexWSLID) {
			t.Fatal("disabling claude marked codex WSL channel disabled")
		}
		if phase, _ := channels.LocalStatus(codexWSLID); phase == "" || phase == "stopped" {
			t.Fatalf("disabling claude stopped codex WSL channel: phase=%q", phase)
		}

		for _, agent := range []string{"codex", "pi", "agy"} {
			if _, err := manager.SetEnabled(ctx, agent, false); err != nil {
				t.Fatalf("cleanup disable %s: %v", agent, err)
			}
		}
	})
}

func TestLocalAgentSlowStopHelperProcess(t *testing.T) {
	releaseFile := os.Getenv("MORNING_LOCAL_AGENTS_TEST_RELEASE_FILE")
	if releaseFile == "" {
		return
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	if startedFile := os.Getenv("MORNING_LOCAL_AGENTS_TEST_STARTED_FILE"); startedFile != "" {
		_ = os.WriteFile(startedFile, []byte("started"), 0o600)
	}
	for {
		if _, err := os.Stat(releaseFile); err == nil {
			os.Exit(0)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLocalAgentsWSLRecheckBeforeInspectAndCacheRefresh(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		sockDir := t.TempDir()
		channels, err := New(16, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		channels.SetSocketAddress(filepath.Join(sockDir, "channel.sock"))
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		settings := setting.New(store)
		inspector := &fakeWSLInspector{
			available: true,
			running:   []string{"DistroA", "DistroB"},
			distros: map[string]wsl.DistroInfo{
				"DistroA": {
					Name:  "DistroA",
					User:  "alice",
					Home:  "/home/alice",
					Roots: map[string]string{"claude": `\\wsl.localhost\DistroA\home\alice\.claude`},
				},
				"DistroB": {
					Name:  "DistroB",
					User:  "bob",
					Home:  "/home/bob",
					Roots: map[string]string{"claude": `\\wsl.localhost\DistroB\home\bob\.claude`},
				},
			},
		}
		inspector.onInspect = func(distro string) {
			if distro == "DistroA" {
				inspector.setRunning([]string{"DistroA"}, nil)
			}
		}

		var nowMu sync.Mutex
		currentTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		nowFn := func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return currentTime
		}

		nativeCmd := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, _ := base.LookupLocalAgent(agent)
			account := lockedAccount
			if account == "" {
				account = "winuser@workstation"
			}
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}

		var startCountsMu sync.Mutex
		startCounts := make(map[string]int)
		wslCmd := func(_ context.Context, agent, distro, accountID, _ string) (LocalConfig, error) {
			spec, _ := base.LookupLocalAgent(agent)
			startCountsMu.Lock()
			startCounts[agent+"@"+distro]++
			startCountsMu.Unlock()
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: accountID, DisplayName: spec.Title + " (WSL: " + distro + ")"},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}

		ctx := t.Context()
		manager, err := NewLocalAgents(ctx, channels, settings, nativeCmd, func(string) (string, bool) { return "", false }, WithWSL(WSLConfig{
			Inspector:    inspector,
			Command:      wslCmd,
			Hostname:     func(context.Context) (string, error) { return "workstation", nil },
			PollInterval: time.Hour,
			InspectTTL:   60 * time.Second,
			Now:          nowFn,
		}))
		if err != nil {
			t.Fatalf("NewLocalAgents: %v", err)
		}
		t.Cleanup(manager.Close)

		inspector.mu.Lock()
		logSnapshot := slices.Clone(inspector.inspectLog)
		inspector.mu.Unlock()
		if slices.Contains(logSnapshot, "DistroB") {
			t.Fatalf("InspectDistro was called for DistroB even though it stopped during DistroA inspection: %v", logSnapshot)
		}

		if _, err := manager.SetEnabled(ctx, "claude", true); err != nil {
			t.Fatalf("enable claude: %v", err)
		}

		inspector.mu.Lock()
		inspector.distros["DistroA"].Roots["pi"] = `\\wsl.localhost\DistroA\home\alice\.pi\agent\sessions`
		inspector.mu.Unlock()

		if _, err := manager.SetEnabled(ctx, "pi", true); err != nil {
			t.Fatalf("enable pi: %v", err)
		}
		startCountsMu.Lock()
		piStarts := startCounts["pi@DistroA"]
		claudeStarts := startCounts["claude@DistroA"]
		startCountsMu.Unlock()
		if piStarts != 1 {
			t.Fatalf("pi@DistroA start count = %d, want 1 after newly created root", piStarts)
		}
		if claudeStarts != 1 {
			t.Fatalf("claude@DistroA start count = %d, want 1 (must not double-start)", claudeStarts)
		}

		inspector.mu.Lock()
		inspector.distros["DistroA"].Roots["codex"] = `\\wsl.localhost\DistroA\home\alice\.codex`
		inspector.mu.Unlock()
		nowMu.Lock()
		currentTime = currentTime.Add(61 * time.Second)
		nowMu.Unlock()
		manager.syncWSL(ctx, nil)

		items, err := manager.List(ctx)
		if err != nil {
			t.Fatalf("List after TTL refresh: %v", err)
		}
		var codexAvailable bool
		for _, item := range items {
			if item.Agent == "codex" {
				codexAvailable = item.Available && item.SourcePath == `\\wsl.localhost\DistroA\home\alice\.codex`
			}
		}
		if !codexAvailable {
			t.Fatalf("codex root added while distro running was not discovered after InspectTTL refresh: %+v", items)
		}
		startCountsMu.Lock()
		claudeStartsAfterTTL := startCounts["claude@DistroA"]
		piStartsAfterTTL := startCounts["pi@DistroA"]
		startCountsMu.Unlock()
		if claudeStartsAfterTTL != 1 || piStartsAfterTTL != 1 {
			t.Fatalf("TTL refresh double-started running collectors: claude=%d pi=%d", claudeStartsAfterTTL, piStartsAfterTTL)
		}

		for _, agent := range []string{"claude", "pi"} {
			if _, err := manager.SetEnabled(ctx, agent, false); err != nil {
				t.Fatalf("disable %s: %v", agent, err)
			}
		}
	})
}

func TestLocalAgentsListAndDisabledNotBlockedDuringStopLocal(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		tmpDir := t.TempDir()
		channels, err := New(8, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		channels.SetSocketAddress(filepath.Join(tmpDir, "channel.sock"))
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		settings := setting.New(store)
		startedFile := filepath.Join(tmpDir, "wsl-started")
		releaseFile := filepath.Join(tmpDir, "wsl-release")
		inspector := &fakeWSLInspector{
			available: true,
			running:   []string{"Debian"},
			distros: map[string]wsl.DistroInfo{
				"Debian": {
					Name:  "Debian",
					User:  "alice",
					Home:  "/home/alice",
					Roots: map[string]string{"claude": `\\wsl.localhost\Debian\home\alice\.claude`},
				},
			},
		}
		nativeCmd := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, _ := base.LookupLocalAgent(agent)
			account := lockedAccount
			if account == "" {
				account = "winuser@workstation"
			}
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentHelperProcess$"},
				Env:     []string{"MORNING_LOCAL_AGENTS_TEST_SLEEP=1"},
				Grace:   time.Second,
			}, nil
		}
		wslCmd := func(_ context.Context, agent, distro, accountID, _ string) (LocalConfig, error) {
			spec, _ := base.LookupLocalAgent(agent)
			return LocalConfig{
				Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: accountID, DisplayName: spec.Title + " (WSL: " + distro + ")"},
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestLocalAgentSlowStopHelperProcess$"},
				Env: []string{
					"MORNING_LOCAL_AGENTS_TEST_STARTED_FILE=" + startedFile,
					"MORNING_LOCAL_AGENTS_TEST_RELEASE_FILE=" + releaseFile,
				},
				Grace: 10 * time.Second,
			}, nil
		}
		ctx := t.Context()
		manager, err := NewLocalAgents(ctx, channels, settings, nativeCmd, func(string) (string, bool) { return "", false }, WithWSL(WSLConfig{
			Inspector:    inspector,
			Command:      wslCmd,
			Hostname:     func(context.Context) (string, error) { return "workstation", nil },
			PollInterval: time.Hour,
		}))
		if err != nil {
			t.Fatalf("NewLocalAgents: %v", err)
		}
		t.Cleanup(manager.Close)

		if _, err := manager.SetEnabled(ctx, "claude", true); err != nil {
			t.Fatalf("enable claude: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(startedFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := os.Stat(startedFile); err != nil {
			t.Fatalf("WSL helper process did not start in time: %v", err)
		}
		state, err := manager.readSetting(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wslID := state.Agents["claude"].WSLChannels["Debian"]

		var disableFinished atomic.Bool
		disableErr := make(chan error, 1)
		go func() {
			_, err := manager.SetEnabled(ctx, "claude", false)
			disableFinished.Store(true)
			disableErr <- err
		}()

		deadline = time.Now().Add(2 * time.Second)
		for !manager.IsChannelDisabled(wslID) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !manager.IsChannelDisabled(wslID) {
			_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
			<-disableErr
			t.Fatal("IsChannelDisabled did not observe disabled WSL channel while StopLocal was in progress")
		}
		listDone := make(chan error, 1)
		go func() {
			_, err := manager.List(ctx)
			listDone <- err
		}()
		select {
		case err := <-listDone:
			if err != nil {
				_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
				<-disableErr
				t.Fatalf("List during StopLocal failed: %v", err)
			}
		case <-time.After(1 * time.Second):
			_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
			<-disableErr
			t.Fatal("List blocked while StopLocal was waiting for child exit")
		}
		if disableFinished.Load() {
			t.Fatal("SetEnabled(claude, false) returned before slow child exited")
		}

		if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := <-disableErr; err != nil {
			t.Fatalf("SetEnabled(claude, false) error: %v", err)
		}
		if phase, _ := channels.LocalStatus(wslID); phase != "stopped" {
			t.Fatalf("WSL channel phase after disable = %q, want stopped", phase)
		}
	})
}
