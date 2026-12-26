package channel

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestRegisterReconnectOverCanceledConnectingBinding verifies that a binding already canceled by teardown
// does not trigger a spurious 409 Conflict during immediate reconnect, while a live connecting binding still does.
func TestRegisterReconnectOverCanceledConnectingBinding(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		manager, err := New(4, ToolConfig{
			Timeout:        time.Second,
			TimeoutMax:     60 * time.Second,
			RetentionDays:  7,
			RetentionCount: 1000,
		}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()

		info := model.Channel{
			ChannelType: "mock",
			AccountID:   "reconnect-race",
			Finger:      "finger-1",
		}
		reg, err := manager.Register(t.Context(), "", true, info)
		if err != nil {
			t.Fatalf("initial Register failed: %v", err)
		}
		channelID := base.ChannelID(reg.ChannelID)

		manager.mu.Lock()
		live := manager.bindings[channelID]
		if live == nil {
			manager.mu.Unlock()
			t.Fatal("expected active binding after initial Register")
		}
		live.connecting = true
		live.heartbeat = time.Now()
		manager.mu.Unlock()

		if _, err := manager.Register(t.Context(), "", true, model.Channel{
			ChannelType: info.ChannelType,
			AccountID:   info.AccountID,
			Finger:      "finger-2",
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("Register over live connecting binding = %v, want ErrConflict", err)
		}

		manager.mu.Lock()
		live.cancel()
		manager.mu.Unlock()

		reconnected, err := manager.Register(t.Context(), "", true, model.Channel{
			ChannelType: info.ChannelType,
			AccountID:   info.AccountID,
			Finger:      "finger-3",
		})
		if err != nil {
			t.Fatalf("Register over canceled connecting binding failed: %v", err)
		}
		if reconnected.ChannelID != reg.ChannelID {
			t.Fatalf("reconnected ChannelID = %q, want %q", reconnected.ChannelID, reg.ChannelID)
		}

		manager.mu.Lock()
		replaced := manager.bindings[channelID]
		manager.mu.Unlock()
		if replaced == nil || replaced == live || replaced.ctx.Err() != nil {
			t.Fatalf("expected canceled binding to be replaced by a live binding")
		}
	})
}
