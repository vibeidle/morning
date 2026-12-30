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
