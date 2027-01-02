// Package event defines shared facts, naming-rule policies, and lock-free subscription primitives for in-process and external events.
package event

import (
	"context"
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// PublishResult reports the immediate admission outcome of publishing an event.
type PublishResult string

const (
	// Accepted means the event was durably committed or accepted by at least one live consumer without drops.
	Accepted PublishResult = "accepted"
	// Dropped means at least one non-blocking live consumer queue overflowed.
	Dropped PublishResult = "dropped"
	// NoSubscribers means no live consumer matched and the event was not durably committed.
	NoSubscribers PublishResult = "no_subscribers"
	// Rejected means the individual event failed validation and was not admitted.
	Rejected PublishResult = "rejected"
)

// ErrClosed indicates that the event hub has stopped admission.
var ErrClosed = errors.Define("event.closed", errors.Unavailable, "Event hub is closed", "Create a new hub before publishing or subscribing; a closed hub cannot be restarted.")

// Standard and Morning-owned event names.
const (
	// MessageCreated reports a new message snapshot.
	MessageCreated = "message.created"
	// MessageUpdated reports an updated message snapshot.
	MessageUpdated = "message.updated"
	// MessageRemoved reports removal of a message within a session.
	MessageRemoved = "message.removed"
	// ChannelUpdated updates mutable account information.
	ChannelUpdated = "channel.updated"
	// ChannelStatus reports whether the Channel connection is ready or offline, with data {"online": bool}; only morning publishes it.
	ChannelStatus = "channel.status"
	// ChannelOffline reports a sustained Channel outage lasting past the offline debounce threshold, with data {"since": RFC3339}; only morning publishes it.
	ChannelOffline = "channel.offline"
	// ChannelDirectoryUpdated reports a Channel's L1 directory sync state or progress change; only morning publishes it.
	ChannelDirectoryUpdated = "channel.directory.updated"
	// ChannelRemoved reports that a retained offline remote Channel has been deleted; only morning publishes it.
	ChannelRemoved = "channel.removed"
	// DirectoryUpdated reports a batched directory sync summary with data {"full": bool, "contacts": int, "groups": int}; only morning publishes it.
	DirectoryUpdated = "directory.updated"
	// ToolsChanged requests a tool declaration refresh.
	ToolsChanged = "tools.changed"
	// ResourcesChanged requests a resource declaration refresh.
	ResourcesChanged = "resources.changed"
	// SyncDelta is handled only by the Channel sync consumer.
	SyncDelta = "sync.delta"
	// SubsessionUpdated reports a change to the authoritative source subsession summary.
	SubsessionUpdated = "subsession.updated"
	// RunFinished reports a Run's persisted terminal status and carries only locator fields.
	RunFinished = "run.finished"
	// OutboxDrafted reports an outbound task persisted as a draft.
	OutboxDrafted = "outbox.drafted"
	// OutboxUpdated reports a non-terminal state or candidate change on an outbound task.
	OutboxUpdated = "outbox.updated"
	// OutboxFinished reports an outbound task reaching a terminal status.
	OutboxFinished = "outbox.finished"
	// PendingActionUpdated reports a background Run pending action being queued, decided, resolved, or canceled; only morning publishes it.
	PendingActionUpdated = "pending_action.updated"
	// ChatApprovalUpdated reports a Chat 4A tool approval changing state; only morning publishes it.
	ChatApprovalUpdated = "chat.approval.updated"
	// ChatSessionUpdated reports an assistant chat session metadata or suggestion change; only morning publishes it.
	ChatSessionUpdated = "chat.session.updated"
	// BotUpdated reports a Bot changing enabled/stopEpoch state; only morning publishes it.
	BotUpdated = "bot.updated"
	// RemoteUpdated reports a remote device link, share request, ACK, or ownership claim change; only morning publishes it.
	RemoteUpdated = "remote.updated"
	// PluginChanged reports a change to an installed plugin's lifecycle or bundle digest; only morning publishes it.
	PluginChanged = "plugin.changed"
	// PluginViewEvent delivers a plugin backend notification to its own active views; only morning publishes it.
	PluginViewEvent = "plugin.view_event"
	// PluginConfigChanged reports a change to an installed plugin's effective configuration; only morning publishes it.
	PluginConfigChanged = "plugin.config_changed"
	// ViewKVChanged reports a put or delete on the shared view KV store; only morning publishes it.
	ViewKVChanged = "view.kv_changed"
	// EventOutcomeUpdated notifies admin WebSocket clients that event execution or delivery outcomes changed; only morning publishes it.
	EventOutcomeUpdated = "event.outcome_updated"
	// EventsGap notifies a WebSocket client that its volatile queue overflowed.
	EventsGap = "morning.events.gap"
	// WebhookTest is the synchronous diagnostic event sent by webhook test and probe endpoints; only morning publishes it.
	WebhookTest = "webhook.test"
	// SystemAlert delivers operational health alert triggers, digests, reminders, and recoveries; only morning publishes it.
	SystemAlert = "system.alert"
	// SystemAttentionReminder delivers coalesced pending-attention reminders; only morning publishes it.
	SystemAttentionReminder = "system.attention_reminder"
	// SystemCustomNotification delivers controlled custom alerts from plugins and automation scripts; only morning publishes it.
	SystemCustomNotification = "system.custom_notification"
	// SystemNotificationDesktop delivers native desktop notification events to desktop subscribers; only morning publishes it.
	SystemNotificationDesktop = "system.notification_desktop"
	// SystemNotificationHealth notifies admin UI clients that active operational alerts changed; only morning publishes it.
	SystemNotificationHealth = "system.notification_health"
)

var reservedSystemEvents = [...]string{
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

// ReservedSystemEvents returns a fresh slice of well-known system-owned event types that Channels and links must not emit.
func ReservedSystemEvents() []string {
	out := make([]string, len(reservedSystemEvents))
	copy(out, reservedSystemEvents[:])
	return out
}

// IsReservedSystemEvent reports whether eventType is reserved for morning itself by prefix or exact name.
func IsReservedSystemEvent(eventType string) bool {
	return IsReservedPrefix(eventType)
}

// Event includes server ownership; Type is the subscription name and Data is an unparsed read-only JSON object.
type Event struct {
	// ID is the local instance's evt_ UUIDv7 stamped at Hub publish entry; never serialized over Link JSON.
	ID string `json:"-"`

	// Durable reports whether this event instance was durably committed to local event_log; internal only, never serialized.
	Durable bool `json:"-"`

	// AdmittedAt records the exact durable event_log.admitted_at timestamp when committed; internal only, never serialized.
	AdmittedAt time.Time `json:"-"`

	// Visited is private link ancestry retained by live observers, never public event output.
	Visited []base.MorningID `json:"-"`

	// Visibility controls non-admin delivery for plugin/view events ("admin" or "all"); internal only, never serialized.
	Visibility string `json:"-"`

	// ViewerKey restricts private view KV events to connections matching this viewerKey; internal only, never serialized.
	ViewerKey string `json:"-"`

	// ChatSessionID identifies administrator-only morning chat notifications, never Channel events.
	ChatSessionID string `json:"chatSessionID,omitempty"`

	// ChannelID is the Channel containing the referenced session; empty for Run/outbox events.
	ChannelID string `json:"channelID,omitempty"`

	// Type is the topic name, defined by the implementation and subscribed to as needed by consumers.
	Type string `json:"type"`

	// Time is the source occurrence time.
	Time time.Time `json:"time,omitzero"`

	// Data retains the unparsed event payload.
	Data jsontext.Value `json:"data"`
}

type nonAdminFilterKey struct{}

// WithNonAdminFilter attaches a callback indicating whether the current subscriber is non-admin,
// so admin-only fields such as sourceSessionID are stripped from plugin.changed payloads on delivery.
func WithNonAdminFilter(ctx context.Context, isNonAdmin func() bool) context.Context {
	if isNonAdmin == nil {
		return ctx
	}
	return context.WithValue(ctx, nonAdminFilterKey{}, isNonAdmin)
}

// NonAdminFilterFromContext returns the non-admin predicate attached by WithNonAdminFilter, if any.
func NonAdminFilterFromContext(ctx context.Context) func() bool {
	fn, _ := ctx.Value(nonAdminFilterKey{}).(func() bool)
	return fn
}
