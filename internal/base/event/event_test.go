package event

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestLinkAncestryAndIDNeverSerialize(t *testing.T) {
	t.Parallel()
	id := base.NewMorningID()
	value := Event{ID: "evt_01test", ChannelID: string(base.NewChannelID()), Type: "message.created", Data: []byte(`{"id":"synthetic"}`), Visited: []base.MorningID{id}}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), string(id)) || strings.Contains(string(raw), "visited") || strings.Contains(string(raw), "evt_01test") {
		t.Fatalf("private ancestry or local ID leaked: %s", raw)
	}
	if !strings.Contains(string(raw), "synthetic") {
		t.Fatalf("event payload lost: %s", raw)
	}
}

func TestReservedSystemEvents(t *testing.T) {
	t.Parallel()
	got := ReservedSystemEvents()
	want := []string{
		RunFinished,
		OutboxDrafted,
		OutboxUpdated,
		OutboxFinished,
		PendingActionUpdated,
		ChatApprovalUpdated,
		ChatSessionUpdated,
		BotUpdated,
		RemoteUpdated,
		ChannelStatus,
		ChannelOffline,
		ChannelDirectoryUpdated,
		ChannelRemoved,
		DirectoryUpdated,
		PluginChanged,
		PluginViewEvent,
		PluginConfigChanged,
		ViewKVChanged,
		EventOutcomeUpdated,
		WebhookTest,
		SystemAlert,
		SystemAttentionReminder,
		SystemCustomNotification,
		SystemNotificationDesktop,
		SystemNotificationHealth,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ReservedSystemEvents() = %v, want %v", got, want)
	}
	for _, name := range want {
		if !IsReservedSystemEvent(name) {
			t.Errorf("IsReservedSystemEvent(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"bot.anything", "run.custom", "outbox.custom", "pending_action.x", "plugin.x", "system.x", "automation.x", "event.x", "chat.x", "view.x", "morning.x", "webhook.x", "directory.x"} {
		if !IsReservedSystemEvent(name) || !IsReservedPrefix(name) {
			t.Errorf("reserved prefix %q not rejected", name)
		}
	}
	for _, allowed := range []string{"", SyncDelta, ChannelUpdated, ToolsChanged, ResourcesChanged, MessageCreated, "custom.notice", "slack.alert"} {
		if IsReservedSystemEvent(allowed) {
			t.Errorf("IsReservedSystemEvent(%q) = true, want false", allowed)
		}
	}
	got[0] = "mutated"
	if ReservedSystemEvents()[0] != RunFinished {
		t.Fatalf("ReservedSystemEvents returned a shared backing array")
	}
}
