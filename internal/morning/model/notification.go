package model

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Notification source categories.
const (
	NotificationCategoryOps       = "ops"
	NotificationCategoryAttention = "attention"
	NotificationCategoryCustom    = "custom"
	NotificationCategoryTest      = "test"
)

// Notification kinds.
const (
	NotificationKindChannelOffline     = "channel_offline"
	NotificationKindAutomationFailures = "automation_failures"
	NotificationKindOutboxFailed       = "outbox_failed"
	NotificationKindWebhookDrop        = "webhook_drop"
	NotificationKindAttention          = "attention"
	NotificationKindCustom             = "custom"
	NotificationKindTest               = "test"
)

// Notification alert event types emitted on system.alert and stored on delivery receipts.
const (
	NotificationAlertEventTriggered = "triggered"
	NotificationAlertEventReminder  = "reminder"
	NotificationAlertEventDigest    = "digest"
	NotificationAlertEventResolved  = "resolved"
)

// Notification built-in consumer channel kinds (webhooks subscribe directly to Event Bus).
const (
	NotificationChannelDesktop = "desktop"
	NotificationChannelIM      = "im"
)

// Notification delivery statuses.
const (
	NotificationStatusDispatched = "dispatched"
	NotificationStatusPending    = "pending"
	NotificationStatusSent       = "sent"
	NotificationStatusSkipped    = "skipped"
	NotificationStatusFailed     = "failed"
)

// Notification structured error codes stored in notification_deliveries.error.
const (
	NotificationErrorIMTargetOffline = "im_target_offline"
	NotificationErrorIMExpired       = "im_expired"
)

// NotificationOutboxAuthorID is the fixed AuthorID stamped on IM reminder Outbox tasks
// (paired with OutboxAuthorPrincipal) so the notification engine never self-triggers on its own tasks.
const NotificationOutboxAuthorID = "system:notify"

// Notification retention and sanitization limits.
const (
	NotificationMaxDeliveries                     = 200
	NotificationDefaultPageLimit                  = 50
	NotificationMaxTitleRunes                     = 120
	NotificationMaxSummaryRunes                   = 300
	NotificationMaxDedupKeyRunes                  = 128
	NotificationMaxErrorRunes                     = 200
	NotificationAutomationFailureThresholdMin     = 1
	NotificationAutomationFailureThresholdMax     = 20
	NotificationAutomationFailureThresholdDefault = 3
)

// NotificationAlertToggle configures whether a built-in operational alert kind is enabled.
type NotificationAlertToggle struct {
	Enabled bool `json:"enabled"`
}

// NotificationAutomationFailuresConfig configures the repeated automation failures alert kind.
type NotificationAutomationFailuresConfig struct {
	Enabled   bool `json:"enabled"`
	Threshold int  `json:"threshold"`
}

// NotificationAlertConfig is the persisted settings["notifications.alert_config"] payload.
type NotificationAlertConfig struct {
	ChannelOffline     NotificationAlertToggle              `json:"channelOffline"`
	AutomationFailures NotificationAutomationFailuresConfig `json:"automationFailures"`
	OutboxFailed       NotificationAlertToggle              `json:"outboxFailed"`
	WebhookDrop        NotificationAlertToggle              `json:"webhookDrop"`
	RepeatReminders    bool                                 `json:"repeatReminders"`
}

// DefaultNotificationAlertConfig returns the default built-in alert condition settings:
// all 4 kinds enabled, threshold 3, repeat reminders enabled.
func DefaultNotificationAlertConfig() NotificationAlertConfig {
	return NotificationAlertConfig{
		ChannelOffline: NotificationAlertToggle{Enabled: true},
		AutomationFailures: NotificationAutomationFailuresConfig{
			Enabled:   true,
			Threshold: NotificationAutomationFailureThresholdDefault,
		},
		OutboxFailed:    NotificationAlertToggle{Enabled: true},
		WebhookDrop:     NotificationAlertToggle{Enabled: true},
		RepeatReminders: true,
	}
}

// KindEnabled reports whether the given operational alert kind is enabled.
// Unknown kinds default to enabled so future alert types are not silently hidden.
func (c NotificationAlertConfig) KindEnabled(kind string) bool {
	switch kind {
	case NotificationKindChannelOffline:
		return c.ChannelOffline.Enabled
	case NotificationKindAutomationFailures:
		return c.AutomationFailures.Enabled
	case NotificationKindOutboxFailed:
		return c.OutboxFailed.Enabled
	case NotificationKindWebhookDrop:
		return c.WebhookDrop.Enabled
	default:
		return true
	}
}

// DisabledKinds returns the built-in operational alert kinds currently disabled.
func (c NotificationAlertConfig) DisabledKinds() []string {
	var out []string
	if !c.ChannelOffline.Enabled {
		out = append(out, NotificationKindChannelOffline)
	}
	if !c.AutomationFailures.Enabled {
		out = append(out, NotificationKindAutomationFailures)
	}
	if !c.OutboxFailed.Enabled {
		out = append(out, NotificationKindOutboxFailed)
	}
	if !c.WebhookDrop.Enabled {
		out = append(out, NotificationKindWebhookDrop)
	}
	return out
}

// Validate checks NotificationAlertConfig invariants.
func (c NotificationAlertConfig) Validate() error {
	if c.AutomationFailures.Threshold < NotificationAutomationFailureThresholdMin ||
		c.AutomationFailures.Threshold > NotificationAutomationFailureThresholdMax {
		return errors.ErrInvalidArgument.Newf(
			"Automation failure threshold must be between %d and %d.",
			NotificationAutomationFailureThresholdMin,
			NotificationAutomationFailureThresholdMax,
		)
	}
	return nil
}

// NotificationIMTarget selects a specific Channel and Session for IM reminder delivery.
type NotificationIMTarget struct {
	ChannelID base.ChannelID `json:"channelID"`
	SessionID string         `json:"sessionID"`
}

// Equal reports whether two IM targets point to the exact same channel and session.
func (t *NotificationIMTarget) Equal(other *NotificationIMTarget) bool {
	if t == nil || other == nil {
		return false
	}
	return t.ChannelID == other.ChannelID && t.SessionID == other.SessionID
}

// NotificationSourceFilter selects which notification producer categories a consumer receives.
type NotificationSourceFilter struct {
	Ops       bool `json:"ops"`
	Attention bool `json:"attention"`
	Custom    bool `json:"custom"`
}

// Allows reports whether the source filter accepts the given notification category.
func (f NotificationSourceFilter) Allows(category string) bool {
	switch category {
	case NotificationCategoryOps:
		return f.Ops
	case NotificationCategoryAttention:
		return f.Attention
	case NotificationCategoryCustom:
		return f.Custom
	default:
		return false
	}
}

// DesktopNotificationConfig configures the native desktop app notification consumer.
type DesktopNotificationConfig struct {
	Enabled bool                     `json:"enabled"`
	Silent  bool                     `json:"silent"`
	Sources NotificationSourceFilter `json:"sources"`
}

// IMNotificationConfig configures the IM chat notification consumer.
type IMNotificationConfig struct {
	Enabled  bool                     `json:"enabled"`
	Primary  *NotificationIMTarget    `json:"primary,omitempty"`
	Fallback *NotificationIMTarget    `json:"fallback,omitempty"`
	Sources  NotificationSourceFilter `json:"sources"`
}

// NotificationConfig is the persisted settings["notifications.config"] payload.
type NotificationConfig struct {
	Desktop DesktopNotificationConfig `json:"desktop"`
	IM      IMNotificationConfig      `json:"im"`
}

// DefaultNotificationConfig returns the safe out-of-box consumer defaults:
// desktop on (all 3 sources, with sound) and IM strictly off (ops & custom selected when turned on).
func DefaultNotificationConfig() NotificationConfig {
	return NotificationConfig{
		Desktop: DesktopNotificationConfig{
			Enabled: true,
			Silent:  false,
			Sources: NotificationSourceFilter{Ops: true, Attention: true, Custom: true},
		},
		IM: IMNotificationConfig{
			Enabled: false,
			Sources: NotificationSourceFilter{Ops: true, Attention: false, Custom: true},
		},
	}
}

// Validate checks NotificationConfig invariants and normalizes empty target pointers.
func (c *NotificationConfig) Validate() error {
	if c.IM.Primary != nil {
		c.IM.Primary.ChannelID = base.ChannelID(strings.TrimSpace(string(c.IM.Primary.ChannelID)))
		c.IM.Primary.SessionID = strings.TrimSpace(c.IM.Primary.SessionID)
		if c.IM.Primary.ChannelID == "" && c.IM.Primary.SessionID == "" {
			c.IM.Primary = nil
		}
	}
	if c.IM.Fallback != nil {
		c.IM.Fallback.ChannelID = base.ChannelID(strings.TrimSpace(string(c.IM.Fallback.ChannelID)))
		c.IM.Fallback.SessionID = strings.TrimSpace(c.IM.Fallback.SessionID)
		if c.IM.Fallback.ChannelID == "" && c.IM.Fallback.SessionID == "" {
			c.IM.Fallback = nil
		}
	}
	if c.IM.Primary != nil {
		if err := c.IM.Primary.ChannelID.Validate(); err != nil {
			return errors.ErrInvalidArgument.New("Primary IM target requires a valid channelID.")
		}
		if !base.ValidKey(c.IM.Primary.SessionID) {
			return errors.ErrInvalidArgument.New("Primary IM target requires a valid sessionID.")
		}
	}
	if c.IM.Fallback != nil {
		if err := c.IM.Fallback.ChannelID.Validate(); err != nil {
			return errors.ErrInvalidArgument.New("Fallback IM target requires a valid channelID.")
		}
		if !base.ValidKey(c.IM.Fallback.SessionID) {
			return errors.ErrInvalidArgument.New("Fallback IM target requires a valid sessionID.")
		}
	}
	if c.IM.Enabled {
		if c.IM.Primary == nil {
			return errors.ErrInvalidArgument.New("Primary IM target is required when IM alerts are enabled.")
		}
		if c.IM.Fallback != nil && c.IM.Primary.Equal(c.IM.Fallback) {
			return errors.ErrInvalidArgument.New("Fallback IM target cannot be the same as the primary IM target.")
		}
	}
	return nil
}

// NotificationIMTargetInfo describes resolved display metadata for a configured IM target.
type NotificationIMTargetInfo struct {
	ChannelID   base.ChannelID `json:"channelID"`
	ChannelName string         `json:"channelName"`
	ChannelType string         `json:"channelType,omitempty"`
	Online      bool           `json:"online"`
	SessionID   string         `json:"sessionID"`
	SessionName string         `json:"sessionName"`
	SessionType string         `json:"sessionType,omitempty"`
}

// NotificationConfigView is returned by GET and PUT /api/v1/notifications/config.
type NotificationConfigView struct {
	Config           NotificationConfig        `json:"config"`
	DesktopSupported bool                      `json:"desktopSupported"`
	IMPrimaryInfo    *NotificationIMTargetInfo `json:"imPrimaryInfo,omitempty"`
	IMFallbackInfo   *NotificationIMTargetInfo `json:"imFallbackInfo,omitempty"`
}

// NotificationState persists currently active operational alerts grouped by fault domain.
// Rows are deleted upon auto-recovery or manual clear so the table stays bounded to active faults only.
type NotificationState struct {
	DedupKey         string     `json:"dedupKey" gorm:"column:dedup_key;type:text;primaryKey"`
	FaultDomain      string     `json:"faultDomain" gorm:"column:fault_domain;type:text;not null;default:''"`
	Kind             string     `json:"kind" gorm:"column:kind;type:text;not null"`
	SourceID         string     `json:"sourceID" gorm:"column:source_id;type:text;not null;default:''"`
	SourceName       string     `json:"sourceName" gorm:"column:source_name;type:text;not null;default:''"`
	Title            string     `json:"title" gorm:"column:title;type:text;not null;default:''"`
	Summary          string     `json:"summary" gorm:"column:summary;type:text;not null;default:''"`
	Link             string     `json:"link" gorm:"column:link;type:text;not null;default:''"`
	OccurrenceCount  int        `json:"occurrenceCount" gorm:"column:occurrence_count;type:bigint;not null;default:1"`
	SuppressedCount  int        `json:"suppressedCount" gorm:"column:suppressed_count;type:bigint;not null;default:0"`
	FirstTriggeredAt time.Time  `json:"firstTriggeredAt" gorm:"column:first_triggered_at;type:time;not null"`
	LastOccurredAt   time.Time  `json:"lastOccurredAt" gorm:"column:last_occurred_at;type:time;not null"`
	LastNotifiedAt   *time.Time `json:"lastNotifiedAt,omitempty" gorm:"column:last_notified_at;type:time"`
	AcknowledgedAt   *time.Time `json:"acknowledgedAt,omitempty" gorm:"column:acknowledged_at;type:time"`
	UpdatedAt        time.Time  `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the physical table name for active operational alerts.
func (NotificationState) TableName() string { return "notification_states" }

// NotificationAlert enriches a persisted NotificationState with resolved UI metadata such as channelType.
type NotificationAlert struct {
	DedupKey         string     `json:"dedupKey"`
	FaultDomain      string     `json:"faultDomain"`
	Kind             string     `json:"kind"`
	SourceID         string     `json:"sourceID"`
	SourceName       string     `json:"sourceName"`
	ChannelType      string     `json:"channelType,omitempty"`
	Title            string     `json:"title"`
	Summary          string     `json:"summary"`
	Link             string     `json:"link"`
	OccurrenceCount  int        `json:"occurrenceCount"`
	SuppressedCount  int        `json:"suppressedCount"`
	FirstTriggeredAt time.Time  `json:"firstTriggeredAt"`
	LastOccurredAt   time.Time  `json:"lastOccurredAt"`
	LastNotifiedAt   *time.Time `json:"lastNotifiedAt,omitempty"`
	AcknowledgedAt   *time.Time `json:"acknowledgedAt,omitempty"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// NotificationAlertFromState converts a persisted NotificationState into a NotificationAlert.
func NotificationAlertFromState(st NotificationState, channelType string) NotificationAlert {
	return NotificationAlert{
		DedupKey:         st.DedupKey,
		FaultDomain:      st.FaultDomain,
		Kind:             st.Kind,
		SourceID:         st.SourceID,
		SourceName:       st.SourceName,
		ChannelType:      channelType,
		Title:            st.Title,
		Summary:          st.Summary,
		Link:             st.Link,
		OccurrenceCount:  st.OccurrenceCount,
		SuppressedCount:  st.SuppressedCount,
		FirstTriggeredAt: st.FirstTriggeredAt,
		LastOccurredAt:   st.LastOccurredAt,
		LastNotifiedAt:   st.LastNotifiedAt,
		AcknowledgedAt:   st.AcknowledgedAt,
		UpdatedAt:        st.UpdatedAt,
	}
}

// NotificationAlertsSnapshot is returned by GET /api/v1/notifications/alerts and published on system.notification_health.
type NotificationAlertsSnapshot struct {
	ActiveCount         int                 `json:"activeCount"`
	UnacknowledgedCount int                 `json:"unacknowledgedCount"`
	Items               []NotificationAlert `json:"items"`
}

// NotificationDelivery records bounded recent delivery receipts for built-in Desktop and IM consumers (newest 200 rows).
type NotificationDelivery struct {
	ID             base.NotificationDeliveryID `json:"id" gorm:"column:id;type:text;primaryKey"`
	DedupKey       string                      `json:"dedupKey" gorm:"column:dedup_key;type:text;not null;default:''"`
	Category       string                      `json:"category" gorm:"column:category;type:text;not null"`
	Kind           string                      `json:"kind" gorm:"column:kind;type:text;not null"`
	FaultDomain    string                      `json:"faultDomain" gorm:"column:fault_domain;type:text;not null;default:''"`
	SourceName     string                      `json:"sourceName" gorm:"column:source_name;type:text;not null;default:''"`
	ChannelType    string                      `json:"channelType,omitempty" gorm:"-"`
	AlertEventType string                      `json:"alertEventType,omitempty" gorm:"column:alert_event_type;type:text;not null;default:''"`
	ItemCount      int                         `json:"itemCount" gorm:"column:item_count;type:bigint;not null;default:0"`
	ChannelKind    string                      `json:"channelKind" gorm:"column:channel_kind;type:text;not null"`
	Status         string                      `json:"status" gorm:"column:status;type:text;not null"`
	OutboxID       string                      `json:"outboxID,omitempty" gorm:"column:outbox_id;type:text;not null;default:''"`
	Title          string                      `json:"title" gorm:"column:title;type:text;not null;default:''"`
	Summary        string                      `json:"summary" gorm:"column:summary;type:text;not null;default:''"`
	Link           string                      `json:"link" gorm:"column:link;type:text;not null;default:''"`
	Error          string                      `json:"error,omitempty" gorm:"column:error;type:text;not null;default:''"`
	CreatedAt      time.Time                   `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the physical table name for notification delivery receipts.
func (NotificationDelivery) TableName() string { return "notification_deliveries" }

// NotificationEventPayload is the sanitized payload published on system.alert,
// system.attention_reminder, system.custom_notification, and system.notification_desktop.
type NotificationEventPayload struct {
	ID              string `json:"id,omitempty"`
	DedupKey        string `json:"dedupKey,omitempty"`
	Category        string `json:"category"`
	Kind            string `json:"kind"`
	AlertEventType  string `json:"alertEventType,omitempty"`
	FaultDomain     string `json:"faultDomain,omitempty"`
	SourceID        string `json:"sourceID,omitempty"`
	SourceName      string `json:"sourceName,omitempty"`
	OccurrenceCount int    `json:"occurrenceCount,omitempty"`
	SuppressedCount int    `json:"suppressedCount,omitempty"`
	ItemCount       int    `json:"itemCount,omitempty"`
	Severity        string `json:"severity,omitempty"`
	Title           string `json:"title"`
	Summary         string `json:"summary"`
	Link            string `json:"link,omitempty"`
	Silent          bool   `json:"silent,omitempty"`
	Recovery        bool   `json:"recovery,omitempty"`
}

// NotificationDeliveriesPage is returned by GET /api/v1/notifications/deliveries.
type NotificationDeliveriesPage struct {
	Items   []NotificationDelivery `json:"items"`
	HasMore bool                   `json:"hasMore"`
}

// NotificationTestResult is returned by POST /api/v1/notifications/test.
type NotificationTestResult struct {
	Channel    string                      `json:"channel"`
	Status     string                      `json:"status"`
	DeliveryID base.NotificationDeliveryID `json:"deliveryID,omitempty"`
	OutboxID   string                      `json:"outboxID,omitempty"`
	Error      string                      `json:"error,omitempty"`
}

// NotificationSendInput is the input accepted by morning.notify.send.
type NotificationSendInput struct {
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	DedupKey string `json:"dedupKey,omitempty"`
	Link     string `json:"link,omitempty"`
	Severity string `json:"severity,omitempty"`
}

// NotificationSendResult is returned by morning.notify.send.
type NotificationSendResult struct {
	Sent       bool   `json:"sent"`
	Deduped    bool   `json:"deduped,omitempty"`
	DedupKey   string `json:"dedupKey,omitempty"`
	Dispatched int    `json:"dispatched,omitempty"`
}

// SanitizeNotificationText collapses whitespace to single spaces, removes control characters,
// and truncates to maxRunes runes.
func SanitizeNotificationText(raw string, maxRunes int) string {
	if raw == "" || maxRunes <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxRunes*4))
	inSpace := true
	count := 0
	for _, r := range raw {
		if unicode.IsSpace(r) {
			if !inSpace {
				if count >= maxRunes {
					break
				}
				b.WriteByte(' ')
				count++
				inSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
		inSpace = false
	}
	return strings.TrimSpace(b.String())
}

// ValidateNotificationLink checks that link is empty or a safe internal relative app path.
// It rejects schemes (http:, javascript:), protocol-relative URLs (//), backslashes, and control chars.
func ValidateNotificationLink(link string) (string, error) {
	trimmed := strings.TrimSpace(link)
	if trimmed == "" {
		return "", nil
	}
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || strings.ContainsRune(trimmed, '\\') {
		return "", errors.ErrInvalidArgument.New("Notification link must be a relative in-app path starting with '/'.")
	}
	if utf8.RuneCountInString(trimmed) > 512 {
		return "", errors.ErrInvalidArgument.New("Notification link exceeds maximum length.")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.ErrInvalidArgument.New("Notification link contains invalid characters.")
		}
	}
	return trimmed, nil
}
