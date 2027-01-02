package event

import (
	"slices"
	"strings"
	"testing"
)

func TestDomainOf(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want Domain
	}{
		{"run.finished", DomainAutomation},
		{"run.failed", DomainAutomation},
		{"outbox.drafted", DomainAutomation},
		{"outbox.finished", DomainAutomation},
		{"pending_action.updated", DomainAutomation},
		{"automation.updated", DomainAutomation},
		{"bot.updated", DomainSystem},
		{"plugin.changed", DomainSystem},
		{"plugin.config_changed", DomainSystem},
		{"system.health", DomainSystem},
		{"chat.approval.updated", DomainSystem},
		{"chat.session.updated", DomainSystem},
		{"view.kv_changed", DomainSystem},
		{"event.outcome_updated", DomainSystem},
		{"morning.events.gap", DomainSystem},
		{"webhook.test", DomainSystem},
		{"directory.updated", DomainChannel},
		{"message.created", DomainChannel},
		{"subsession.updated", DomainChannel},
		{"channel.updated", DomainChannel},
		{"channel.status", DomainChannel},
		{"slack.database.changed", DomainChannel},
		{"rpa.invoice.failed", DomainChannel},
	}
	for _, tc := range cases {
		if got := DomainOf(tc.name); got != tc.want {
			t.Errorf("DomainOf(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestValidEventName(t *testing.T) {
	t.Parallel()
	valid := []string{
		"message.created",
		"message.updated",
		"message.removed",
		"subsession.updated",
		"channel.updated",
		"channel.status",
		"sync.delta",
		"tools.changed",
		"resources.changed",
		"run.finished",
		"outbox.drafted",
		"outbox.finished",
		"pending_action.updated",
		"bot.updated",
		"plugin.changed",
		"plugin.config_changed",
		"plugin.view_event",
		"chat.approval.updated",
		"chat.session.updated",
		"view.kv_changed",
		"event.outcome_updated",
		"morning.events.gap",
		"webhook.test",
		"discord.process.changed",
		"discord.database.changed",
		"discord.account.changed",
		"slack.process.changed",
		"slack.database.changed",
		"slack.account.changed",
		"rpa.invoice.failed",
		"a.b.c.d",
		"a1.b_2",
		strings.Repeat("a", 63) + "." + strings.Repeat("b", 64),
	}
	for _, name := range valid {
		if !ValidEventName(name) {
			t.Errorf("ValidEventName(%q) = false, want true", name)
		}
	}
	invalid := []string{
		"",
		" ",
		"custom",
		"a.b.c.d.e",
		"group.membersChanged",
		"Slack.event",
		"slack.事件",
		"rpa_1.step-2",
		"1a.b",
		"a.2b",
		"_a.b",
		"a._b",
		".a.b",
		"a.b.",
		"a..b",
		"message created",
		"a\tb",
		"a\nb",
		"a/b",
		"slack.*",
		"a?b",
		"a[0]",
		"a]b",
		`a\b`,
		strings.Repeat("a", 64) + "." + strings.Repeat("b", 64),
	}
	for _, name := range invalid {
		if ValidEventName(name) {
			t.Errorf("ValidEventName(%q) = true, want false", name)
		}
	}
}

func TestChannelAllowedAndClosedStandardPrefixes(t *testing.T) {
	t.Parallel()
	allowed := []string{
		MessageCreated,
		MessageUpdated,
		MessageRemoved,
		SubsessionUpdated,
		ChannelUpdated,
		SyncDelta,
		ToolsChanged,
		ResourcesChanged,
		"discord.process.changed",
		"slack.database.changed",
		"rpa.invoice.failed",
	}
	for _, name := range allowed {
		if !IsAllowedChannelEvent(name) {
			t.Errorf("IsAllowedChannelEvent(%q) = false (reason=%q), want true", name, ChannelEventRejectionReason(name))
		}
	}

	rejected := []string{
		"",
		"custom",
		"Slack.事件",
		"group.membersChanged",
		"message.create",
		"message.deleted",
		"subsession.created",
		"channel.status",
		"channel.offline",
		"channel.created",
		"sync.full",
		"tools.updated",
		"resources.updated",
		"contact.foo",
		"contact.updated",
		"contact.removed",
		"group.updated",
		"group.removed",
		"session.updated",
		"submessage.updated",
		"webhook.test",
		"webhook.custom",
		"directory.updated",
		"run.finished",
		"outbox.updated",
		"chat.session.updated",
	}
	for _, name := range rejected {
		if IsAllowedChannelEvent(name) {
			t.Errorf("IsAllowedChannelEvent(%q) = true, want false", name)
		}
		if ChannelEventRejectionReason(name) == "" {
			t.Errorf("ChannelEventRejectionReason(%q) = empty, want non-empty", name)
		}
	}
}

func TestWebhookAndAutomationExclusions(t *testing.T) {
	t.Parallel()
	whExcluded := []Event{
		{Type: SyncDelta},
		{Type: ToolsChanged},
		{Type: ResourcesChanged},
		{Type: EventOutcomeUpdated},
		{Type: EventsGap},
		{Type: PluginViewEvent},
		{Type: SystemNotificationDesktop},
		{Type: SystemNotificationHealth},
		{Type: ViewKVChanged},
		{Type: ChatApprovalUpdated},
		{Type: ChatSessionUpdated},
		{Type: WebhookTest},
		{Type: "chat.anything"},
		{Type: "view.anything"},
		{Type: "event.anything"},
		{Type: "morning.anything"},
		{Type: "webhook.anything"},
		{Type: "contact.updated"},
		{Type: "group.updated"},
		{Type: "session.updated"},
		{Type: "submessage.updated"},
		{ChatSessionID: "chat_1", Type: "message.created"},
		{ChatSessionID: "chat_1", Type: ChatSessionUpdated},
	}
	for _, ev := range whExcluded {
		if !WebhookExcluded(ev) {
			t.Errorf("WebhookExcluded(%+v) = false, want true", ev)
		}
	}
	whAllowed := []Event{
		{ChannelID: "ch_1", Type: "message.created"},
		{ChannelID: "ch_1", Type: "subsession.updated"},
		{ChannelID: "ch_1", Type: "channel.updated"},
		{ChannelID: "ch_1", Type: "slack.alert"},
		{Type: RunFinished},
		{Type: OutboxDrafted},
		{Type: OutboxUpdated},
		{Type: OutboxFinished},
		{Type: PendingActionUpdated},
		{Type: BotUpdated},
		{Type: PluginChanged},
		{Type: SystemAlert},
		{Type: SystemAttentionReminder},
		{Type: SystemCustomNotification},
		{Type: DirectoryUpdated},
		{ChannelID: "ch_1", Type: ChannelStatus},
		{ChannelID: "ch_1", Type: ChannelOffline},
	}
	for _, ev := range whAllowed {
		if WebhookExcluded(ev) {
			t.Errorf("WebhookExcluded(%+v) = true, want false", ev)
		}
	}

	autoExcluded := []string{
		SyncDelta, ToolsChanged, ResourcesChanged, EventOutcomeUpdated, EventsGap,
		PluginViewEvent, ViewKVChanged, ChatApprovalUpdated, ChatSessionUpdated, WebhookTest,
		"chat.x", "view.x", "event.x", "morning.x", "webhook.x",
		"message.created", "message.updated", "run.finished", "automation.x",
		"outbox.drafted", "outbox.updated", "pending_action.updated", ChannelStatus,
		BotUpdated, "bot.x", PluginChanged, "plugin.x", "system.x", SystemAlert, SystemAttentionReminder, SystemCustomNotification, SystemNotificationDesktop, SystemNotificationHealth, DirectoryUpdated, "directory.x",
		"contact.updated", "group.updated", "session.updated", "submessage.updated",
	}
	for _, name := range autoExcluded {
		if !AutomationExcluded(name) {
			t.Errorf("AutomationExcluded(%q) = false, want true", name)
		}
	}
	autoAllowed := []string{"slack.alert", "rpa.failed", "channel.updated", "channel.offline", "subsession.updated"}
	for _, name := range autoAllowed {
		if AutomationExcluded(name) {
			t.Errorf("AutomationExcluded(%q) = true, want false", name)
		}
	}
}

func TestValidatePattern(t *testing.T) {
	t.Parallel()
	webhookValid := []string{
		"message.created", "message.*", "message[.]*", "slack.*", "run.*", "run[.]*", "automation.*",
		"system.*", "directory.*", "directory.updated", "outbox.updated", "*.failed", "*", "rpa.step_?",
		"bot.updated", "plugin.changed", "channel.updated", "channel.status", "channel.offline", "channel.off*", "channel.stat*", "channel.*", "subsession.updated", "subsession.*",
	}
	for _, p := range webhookValid {
		if err := ValidatePattern(p, PatternTargetWebhook); err != nil {
			t.Errorf("ValidatePattern(%q, webhook) = %v, want nil", p, err)
		}
	}
	webhookInvalid := []string{
		"", " ", "a b", "a/b", "bad[", "custom", "Slack.Event", "message.create", "channel.foo",
		strings.Repeat("a", 129),
		SyncDelta, "sync.*", "sync.delt[a]",
		ToolsChanged, "tools.*",
		ResourcesChanged, "resources.*",
		EventOutcomeUpdated, "event.*", "event.outcome_update[d]",
		EventsGap, "morning.*",
		PluginViewEvent, "plugin.view_even[t]",
		ViewKVChanged, "view.*",
		WebhookTest, "webhook.*",
		ChatApprovalUpdated, ChatSessionUpdated, "chat.*", "ch[a]t.*", "chat.foo.*", "chat.[a-z][a-z]", "ch[a]t.[a-z][a-z]",
		"contact.*", "contact.updated", "group.*", "group.updated", "session.*", "submessage.*",
		"message.delet*", "subsession.create*", "channel.foo*",
		"message[.]delet*", "subsession[.]create*", `message\.delet*`, "chat[.]*",
	}
	for _, p := range webhookInvalid {
		if err := ValidatePattern(p, PatternTargetWebhook); err == nil {
			t.Errorf("ValidatePattern(%q, webhook) = nil, want error", p)
		}
	}

	autoValid := []string{"slack.alert", "slack.*", "rpa.*", "rpa.invoice.*", "channel.*", "channel.updated", "channel.offline", "channel.off*", "channel.offlin[e]", "subsession.updated", "subsession.*"}
	for _, p := range autoValid {
		if err := ValidatePattern(p, PatternTargetAutomation); err != nil {
			t.Errorf("ValidatePattern(%q, automation) = %v, want nil", p, err)
		}
	}
	autoInvalid := []string{
		"", "*", "*.failed", "we*", "we*.failed", ".foo", "?foo.bar", "bad[", "a/b", "custom", "Slack.*",
		strings.Repeat("a", 64) + "." + strings.Repeat("b", 64),
		"message.created", "message.*", "run.*", "run.finished", "automation.*",
		"outbox.*", "outbox.updated", "pending_action.*", "bot.*", "plugin.*", "system.*", "directory.*", "directory.updated",
		"chat.*", "view.*", "event.*", "morning.*", "webhook.*",
		"sync.*", "tools.*", "resources.*", "contact.*", "group.*", "session.*", "submessage.*",
		ChannelStatus, "channel.foo", "channel.stat*", "message.delet*", "subsession.create*", "message[.]delet*", "subsession[.]create*",
		"run.[a-z][a-z]", "[r]un.[a-z][a-z]", "outbox.[a-z][a-z]", "chat.[a-z][a-z]", "message.[a-z][a-z]",
		SyncDelta, "sync.delt[a]", "channel.statu[s]", ToolsChanged, ResourcesChanged, EventOutcomeUpdated, PluginViewEvent, ViewKVChanged,
	}
	for _, p := range autoInvalid {
		if err := ValidatePattern(p, PatternTargetAutomation); err == nil {
			t.Errorf("ValidatePattern(%q, automation) = nil, want error", p)
		}
	}
}

func TestPatternDomains(t *testing.T) {
	t.Parallel()
	cases := []struct {
		pattern string
		want    []Domain
	}{
		{"slack.*", []Domain{DomainChannel}},
		{"slack.alert", []Domain{DomainChannel}},
		{"message.*", []Domain{DomainChannel}},
		{"directory.*", []Domain{DomainChannel}},
		{"run.*", []Domain{DomainAutomation}},
		{"run.finished", []Domain{DomainAutomation}},
		{"outbox.*", []Domain{DomainAutomation}},
		{"pending_action.*", []Domain{DomainAutomation}},
		{"automation.*", []Domain{DomainAutomation}},
		{"bot.*", []Domain{DomainSystem}},
		{"plugin.*", []Domain{DomainSystem}},
		{"system.*", []Domain{DomainSystem}},
		{"run*", []Domain{DomainChannel, DomainAutomation}},
		{"out*", []Domain{DomainChannel, DomainAutomation}},
		{"a*", []Domain{DomainChannel, DomainAutomation}},
		{"b*", []Domain{DomainChannel, DomainSystem}},
		{"s*", []Domain{DomainChannel, DomainSystem}},
		{"p*", []Domain{DomainChannel, DomainAutomation, DomainSystem}},
		{"c*", []Domain{DomainChannel}},
		{"v*", []Domain{DomainChannel}},
		{"e*", []Domain{DomainChannel}},
		{"m*", []Domain{DomainChannel}},
		{"w*", []Domain{DomainChannel}},
		{"we*", []Domain{DomainChannel}},
		{"[cw]*", []Domain{DomainChannel}},
		{"[rb]*", []Domain{DomainChannel, DomainAutomation, DomainSystem}},
		{"[r]un.*", []Domain{DomainAutomation}},
		{"run[.]*", []Domain{DomainAutomation}},
		{`run\.*`, []Domain{DomainAutomation}},
		{"[r][u][n][.]*", []Domain{DomainAutomation}},
		{"run[._]*", []Domain{DomainChannel, DomainAutomation}},
		{"[b]ot.*", []Domain{DomainSystem}},
		{"bot[.]*", []Domain{DomainSystem}},
		{"????.*", []Domain{DomainChannel}},
		{"???.*", []Domain{DomainChannel, DomainAutomation, DomainSystem}},
		{"*", []Domain{DomainChannel, DomainAutomation, DomainSystem}},
		{"*.failed", []Domain{DomainChannel, DomainAutomation, DomainSystem}},
	}
	for _, tc := range cases {
		got := PatternDomains(tc.pattern)
		if !slices.Equal(got, tc.want) {
			t.Errorf("PatternDomains(%q) = %v, want %v", tc.pattern, got, tc.want)
		}
	}
}

func TestBuiltinCatalogConsistency(t *testing.T) {
	t.Parallel()
	items := BuiltinEvents()
	if len(items) == 0 {
		t.Fatal("BuiltinEvents() is empty")
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item.Type] {
			t.Errorf("duplicate builtin event %q", item.Type)
		}
		seen[item.Type] = true
		if !ValidEventName(item.Type) {
			t.Errorf("builtin event %q fails ValidEventName", item.Type)
		}
		if !IsBuiltinEvent(item.Type) {
			t.Errorf("IsBuiltinEvent(%q) = false", item.Type)
		}
		if item.Domain != DomainOf(item.Type) || item.Durable != DurableEventType(item.Type) || item.WebhookEligible != !WebhookExcludedName(item.Type) || item.AutomationEligible != !AutomationExcluded(item.Type) {
			t.Errorf("builtin event %+v disagrees with policy helpers", item)
		}
	}
	if !seen[ChannelUpdated] || !seen[SubsessionUpdated] || !seen[PluginViewEvent] {
		t.Errorf("BuiltinEvents missing expected core events: %+v", items)
	}
	if seen["contact.updated"] || seen["group.updated"] || seen["group.membersChanged"] {
		t.Errorf("BuiltinEvents still contains deleted directory events: %+v", items)
	}
}

func TestPluginEmittedAndRemoteLifecyclePolicy(t *testing.T) {
	t.Parallel()
	long132 := "plugin." + strings.Repeat("p", 60) + "." + strings.Repeat("a", 64)
	long136 := "plugin." + strings.Repeat("p", 64) + "." + strings.Repeat("a", 64)
	for _, name := range []string{"plugin.ev-demo.hello", "plugin.cycle-guard.ping", "plugin.daily_digest.ready", long132, long136} {
		if !IsPluginEmittedEvent(name) {
			t.Errorf("IsPluginEmittedEvent(%q) = false, want true", name)
		}
		if !DurableEventType(name) {
			t.Errorf("DurableEventType(%q) = false, want true", name)
		}
		if !IsReservedSystemEvent(name) || IsAllowedChannelEvent(name) {
			t.Errorf("plugin-emitted event %q must stay reserved from channels/links", name)
		}
		if AutomationExcluded(name) {
			t.Errorf("AutomationExcluded(%q) = true, want false", name)
		}
		if err := ValidatePattern(name, PatternTargetAutomation); err != nil {
			t.Errorf("ValidatePattern(%q, automation) = %v, want nil", name, err)
		}
		if err := ValidatePattern(name, PatternTargetWebhook); err != nil {
			t.Errorf("ValidatePattern(%q, webhook) = %v, want nil", name, err)
		}
	}
	tooLong137 := "plugin." + strings.Repeat("p", 65) + "." + strings.Repeat("a", 64)
	if IsPluginEmittedEvent(tooLong137) || DurableEventType(tooLong137) {
		t.Errorf("137-byte plugin event must be rejected")
	}
	if err := ValidatePattern(tooLong137, PatternTargetAutomation); err == nil {
		t.Errorf("ValidatePattern(137-byte plugin, automation) = nil, want error")
	}
	if err := ValidatePattern("slack."+strings.Repeat("a", 123), PatternTargetWebhook); err == nil {
		t.Errorf("ValidatePattern(129-byte non-plugin, webhook) = nil, want error")
	}
	for _, name := range []string{PluginChanged, PluginConfigChanged, PluginViewEvent, "plugin.x", "plugin.*"} {
		if IsPluginEmittedEvent(name) {
			t.Errorf("IsPluginEmittedEvent(%q) = true, want false", name)
		}
		if DurableEventType(name) {
			t.Errorf("DurableEventType(%q) = true, want false", name)
		}
	}
	for _, internalEv := range []string{RemoteUpdated, ChannelDirectoryUpdated, ChannelRemoved} {
		if !IsReservedSystemEvent(internalEv) || IsAllowedChannelEvent(internalEv) {
			t.Errorf("internal event %q must be reserved", internalEv)
		}
		if !WebhookExcludedName(internalEv) || !AutomationExcluded(internalEv) {
			t.Errorf("internal event %q must be excluded from webhooks and automations", internalEv)
		}
	}
}
