package channel

import (
	"context"
	"os"
	"path/filepath"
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
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestDeleteOfflineLocalAgentChannelDisablesSupervisor(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })

		channels, err := New(8, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, hub)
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
		command := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			account := lockedAccount
			if account == "" {
				account = "dev@host"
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
			return "/synthetic/" + agent, agent == "claude"
		}
		manager, err := NewLocalAgents(ctx, channels, settings, command, probe)
		if err != nil {
			t.Fatalf("NewLocalAgents: %v", err)
		}
		t.Cleanup(manager.Close)

		st, err := manager.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatalf("SetEnabled(claude, true): %v", err)
		}
		if st.ChannelID == "" || !st.Enabled || st.Online {
			t.Fatalf("unexpected status after enable: %+v", st)
		}

		prev, err := channels.ChannelDeletePreview(ctx, st.ChannelID)
		if err != nil {
			t.Fatalf("ChannelDeletePreview: %v", err)
		}
		if !prev.LocalAgent || !prev.LocalAgentEnabled || prev.Online || prev.Remote {
			t.Fatalf("unexpected preview for enabled offline local agent: %+v", prev)
		}

		sub, err := hub.Subscribe(event.ChannelRemoved, "delete-local-agent-test")
		if err != nil {
			t.Fatalf("hub.Subscribe: %v", err)
		}
		defer sub.Stop()

		if err := channels.DeleteChannelWithOptions(ctx, st.ChannelID, model.DeleteRemoteChannelOptions{DeleteBackup: true}); err != nil {
			t.Fatalf("DeleteChannelWithOptions: %v", err)
		}
		if _, err := store.Channel(ctx, string(st.ChannelID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected channel deleted, err=%v", err)
		}
		items, err := manager.List(ctx)
		if err != nil {
			t.Fatalf("manager.List: %v", err)
		}
		var claudeAfter model.LocalAgentStatus
		for _, item := range items {
			if item.Agent == "claude" {
				claudeAfter = item
			}
		}
		if claudeAfter.Enabled || claudeAfter.ChannelID != "" || claudeAfter.ProcessState != "stopped" {
			t.Fatalf("expected claude disabled & detached after delete, got %+v", claudeAfter)
		}
		select {
		case evt := <-sub.Events():
			if evt.Type != event.ChannelRemoved || evt.ChannelID != string(st.ChannelID) {
				t.Fatalf("expected channel.removed for %s, got %+v", st.ChannelID, evt)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for channel.removed event")
		}
	})
}

func TestDeleteEnabledLocalAgentWithoutSupervisorReturnsConflict(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channels, err := New(4, ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		ch, err := store.EnsureChannel(ctx, base.ChannelTypeClaudeCode, "dev@host")
		if err != nil {
			t.Fatal(err)
		}
		settings := setting.New(store)
		if err := settings.Set(ctx, localAgentsSetting, `{"accountID":"dev@host","agents":{"claude":{"enabled":true,"channelID":"`+string(ch.ID)+`"}}}`, "seed"); err != nil {
			t.Fatal(err)
		}
		err = channels.DeleteChannelWithOptions(ctx, ch.ID, model.DeleteRemoteChannelOptions{})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("expected ErrConflict when local agent supervisor unavailable, got: %v", err)
		}
		if _, err := store.Channel(ctx, string(ch.ID)); err != nil {
			t.Fatalf("channel should still exist after failed delete: %v", err)
		}
	})
}

func TestDeleteLocalChannelRejectsInFlightConnect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channels, err := New(4, ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		reg, err := channels.Register(ctx, "", true, model.Channel{
			ChannelType: "wechat",
			AccountID:   "acct_inflight_connect",
			Finger:      "finger_inflight_1",
			DisplayName: "Inflight",
		})
		if err != nil {
			t.Fatalf("Register: %v", err)
		}
		chID := base.ChannelID(reg.ChannelID)

		inUpgrade := make(chan struct{})
		releaseUpgrade := make(chan struct{})
		connectDone := make(chan error, 1)
		go func() {
			connectDone <- channels.Connect(ctx, chID, "finger_inflight_1", func() (*tunnel.Session, error) {
				close(inUpgrade)
				<-releaseUpgrade
				return nil, errors.ErrUnavailable.New("aborted synthetic upgrade")
			})
		}()

		select {
		case <-inUpgrade:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Connect upgrade")
		}

		delErr := channels.DeleteChannelWithOptions(ctx, chID, model.DeleteRemoteChannelOptions{})
		close(releaseUpgrade)
		<-connectDone

		if !errors.Is(delErr, errors.ErrConflict) {
			t.Fatalf("expected ErrConflict deleting channel with in-flight Connect, got: %v", delErr)
		}
		if _, err := store.Channel(ctx, string(chID)); err != nil {
			t.Fatalf("channel row should remain intact after rejected delete: %v", err)
		}
	})
}

func TestDeleteLocalChannelBlocksConcurrentConnectDuringDeletionWindow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channels, err := New(4, ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		reg, err := channels.Register(ctx, "", true, model.Channel{
			ChannelType: "wechat",
			AccountID:   "acct_window_race",
			Finger:      "finger_window_1",
			DisplayName: "WindowRace",
		})
		if err != nil {
			t.Fatalf("Register: %v", err)
		}
		chID := base.ChannelID(reg.ChannelID)

		inDelete := make(chan struct{})
		releaseDelete := make(chan struct{})
		channels.beforeLocalDelete = func(id base.ChannelID) {
			if id == chID {
				close(inDelete)
				<-releaseDelete
			}
		}

		delDone := make(chan error, 1)
		go func() {
			delDone <- channels.DeleteChannelWithOptions(ctx, chID, model.DeleteRemoteChannelOptions{})
		}()

		select {
		case <-inDelete:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for delete hook")
		}

		connErr := channels.Connect(ctx, chID, "finger_window_1", func() (*tunnel.Session, error) {
			t.Fatal("upgrade must not execute while channel is being deleted")
			return nil, errors.ErrUnavailable
		})
		if !errors.Is(connErr, errors.ErrConflict) && !errors.Is(connErr, errors.ErrUnauthenticated) {
			t.Fatalf("expected conflict or unauthenticated for Connect during delete, got: %v", connErr)
		}

		close(releaseDelete)
		if err := <-delDone; err != nil {
			t.Fatalf("DeleteChannelWithOptions: %v", err)
		}
		if channels.IsOnline(chID) {
			t.Fatal("deleted channel must not report IsOnline=true")
		}
		if _, err := store.Channel(ctx, string(chID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected channel deleted from store, got err=%v", err)
		}
	})
}

func TestDeleteLocalAgentHoldsAgentLockAcrossDBDeletion(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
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
		command := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			account := lockedAccount
			if account == "" {
				account = "dev@host"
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
			return "/synthetic/" + agent, agent == "claude"
		}
		manager, err := NewLocalAgents(ctx, channels, settings, command, probe)
		if err != nil {
			t.Fatalf("NewLocalAgents: %v", err)
		}
		t.Cleanup(manager.Close)

		st, err := manager.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatalf("SetEnabled(claude, true): %v", err)
		}
		oldID := st.ChannelID

		inDelete := make(chan struct{})
		releaseDelete := make(chan struct{})
		channels.beforeLocalDelete = func(id base.ChannelID) {
			if id == oldID {
				close(inDelete)
				<-releaseDelete
			}
		}

		delDone := make(chan error, 1)
		go func() {
			delDone <- channels.DeleteChannelWithOptions(ctx, oldID, model.DeleteRemoteChannelOptions{})
		}()

		select {
		case <-inDelete:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for beforeLocalDelete hook")
		}

		reEnableDone := make(chan model.LocalAgentStatus, 1)
		reEnableErr := make(chan error, 1)
		go func() {
			next, err := manager.SetEnabled(ctx, "claude", true)
			if err != nil {
				reEnableErr <- err
				return
			}
			reEnableDone <- next
		}()

		select {
		case next := <-reEnableDone:
			t.Fatalf("SetEnabled(true) completed before delete finished and bound to %s", next.ChannelID)
		case err := <-reEnableErr:
			t.Fatalf("SetEnabled(true) errored prematurely before delete finished: %v", err)
		case <-time.After(50 * time.Millisecond):
		}

		close(releaseDelete)
		if err := <-delDone; err != nil {
			t.Fatalf("DeleteChannelWithOptions: %v", err)
		}
		if _, err := store.Channel(ctx, string(oldID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected old channel %s deleted from store, got err=%v", oldID, err)
		}

		select {
		case err := <-reEnableErr:
			t.Fatalf("SetEnabled(true) after delete: %v", err)
		case next := <-reEnableDone:
			if next.ChannelID == "" || next.ChannelID == oldID {
				t.Fatalf("expected fresh channelID after delete, got %q (old=%q)", next.ChannelID, oldID)
			}
			if _, err := store.Channel(ctx, string(next.ChannelID)); err != nil {
				t.Fatalf("new channel %s missing in store: %v", next.ChannelID, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for SetEnabled(true) after delete")
		}
	})
}

func TestDeleteLocalAgentUnbindsEvenWhenCallerContextCancelsAfterCommit(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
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
		command := func(_ context.Context, agent, lockedAccount string) (LocalConfig, error) {
			spec, ok := base.LookupLocalAgent(agent)
			if !ok {
				return LocalConfig{}, errors.ErrInvalidArgument
			}
			account := lockedAccount
			if account == "" {
				account = "dev@host"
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
			return "/synthetic/" + agent, agent == "claude"
		}
		manager, err := NewLocalAgents(ctx, channels, settings, command, probe)
		if err != nil {
			t.Fatalf("NewLocalAgents: %v", err)
		}
		t.Cleanup(manager.Close)

		st, err := manager.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatalf("SetEnabled(claude, true): %v", err)
		}
		oldID := st.ChannelID

		reqCtx, cancelReq := context.WithCancel(ctx)
		store.OnChannelLabelsChanged(func(change db.ChannelLabelChange) {
			if change.ChannelID == oldID {
				cancelReq()
			}
		})

		if err := channels.DeleteChannelWithOptions(reqCtx, oldID, model.DeleteRemoteChannelOptions{}); err != nil {
			t.Fatalf("DeleteChannelWithOptions with post-commit cancel: %v", err)
		}
		store.OnChannelLabelsChanged(nil)

		list, err := manager.List(ctx)
		if err != nil {
			t.Fatalf("manager.List: %v", err)
		}
		for _, item := range list {
			if item.Agent == "claude" {
				if item.Enabled {
					t.Fatal("expected claude disabled after delete despite post-commit caller ctx cancellation")
				}
				if item.ChannelID != "" {
					t.Fatalf("expected claude channelID cleared after delete, got %q", item.ChannelID)
				}
			}
		}

		next, err := manager.SetEnabled(ctx, "claude", true)
		if err != nil {
			t.Fatalf("re-enable claude: %v", err)
		}
		if next.ChannelID == "" || next.ChannelID == oldID {
			t.Fatalf("expected fresh channelID on re-enable, got %q (old=%q)", next.ChannelID, oldID)
		}
	})
}
