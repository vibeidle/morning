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

// Notification delivery channel kinds.
const (
	NotificationChannelDesktop = "desktop"
	NotificationChannelIM      = "im"
	NotificationChannelWebhook = "webhook"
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
	NotificationMaxDeliveries    = 200
	NotificationDefaultPageLimit = 50
	NotificationMaxTitleRunes    = 120
	NotificationMaxSummaryRunes  = 300
	NotificationMaxDedupKeyRunes = 128
	NotificationMaxErrorRunes    = 200
	NotificationDefaultMuteHours = 24
	NotificationMaxMuteHours     = 24 * 30
)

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

// NotificationRoute configures delivery channel toggles for a single notification category.
type NotificationRoute struct {
	Enabled bool `json:"enabled"`
	Desktop bool `json:"desktop"`
	IM      bool `json:"im"`
	Webhook bool `json:"webhook"`
}

// NotificationRoutes groups per-source routing preferences.
type NotificationRoutes struct {
	Ops       NotificationRoute `json:"ops"`
	Attention NotificationRoute `json:"attention"`
	Custom    NotificationRoute `json:"custom"`
}

// NotificationConfig is the persisted settings["notifications.config"] payload.
type NotificationConfig struct {
	DesktopEnabled bool                  `json:"desktopEnabled"`
	DesktopSilent  bool                  `json:"desktopSilent"`
	IMEnabled      bool                  `json:"imEnabled"`
	IMPrimary      *NotificationIMTarget `json:"imPrimary,omitempty"`
	IMFallback     *NotificationIMTarget `json:"imFallback,omitempty"`
	WebhookEnabled bool                  `json:"webhookEnabled"`
	Routes         NotificationRoutes    `json:"routes"`
}

// DefaultNotificationConfig returns the safe out-of-box notification defaults:
// desktop on (with sound), IM strictly off, webhook on; ops & custom on all channels, attention desktop-only.
func DefaultNotificationConfig() NotificationConfig {
	return NotificationConfig{
		DesktopEnabled: true,
		DesktopSilent:  false,
		IMEnabled:      false,
		WebhookEnabled: true,
		Routes: NotificationRoutes{
			Ops:       NotificationRoute{Enabled: true, Desktop: true, IM: true, Webhook: true},
			Attention: NotificationRoute{Enabled: true, Desktop: true, IM: false, Webhook: false},
			Custom:    NotificationRoute{Enabled: true, Desktop: true, IM: true, Webhook: true},
		},
	}
}

// RouteFor returns the configured route for a notification category.
func (c NotificationConfig) RouteFor(category string) NotificationRoute {
	switch category {
	case NotificationCategoryOps:
		return c.Routes.Ops
	case NotificationCategoryAttention:
		return c.Routes.Attention
	case NotificationCategoryCustom:
		return c.Routes.Custom
	default:
		return NotificationRoute{}
	}
}

// Validate checks NotificationConfig invariants and normalizes empty target pointers.
func (c *NotificationConfig) Validate() error {
	if c.IMPrimary != nil {
		c.IMPrimary.ChannelID = base.ChannelID(strings.TrimSpace(string(c.IMPrimary.ChannelID)))
		c.IMPrimary.SessionID = strings.TrimSpace(c.IMPrimary.SessionID)
		if c.IMPrimary.ChannelID == "" && c.IMPrimary.SessionID == "" {
			c.IMPrimary = nil
		}
	}
	if c.IMFallback != nil {
		c.IMFallback.ChannelID = base.ChannelID(strings.TrimSpace(string(c.IMFallback.ChannelID)))
		c.IMFallback.SessionID = strings.TrimSpace(c.IMFallback.SessionID)
		if c.IMFallback.ChannelID == "" && c.IMFallback.SessionID == "" {
			c.IMFallback = nil
		}
	}
	if c.IMPrimary != nil {
		if err := c.IMPrimary.ChannelID.Validate(); err != nil {
			return errors.ErrInvalidArgument.New("Primary IM target requires a valid channelID.")
		}
		if !base.ValidKey(c.IMPrimary.SessionID) {
			return errors.ErrInvalidArgument.New("Primary IM target requires a valid sessionID.")
		}
	}
	if c.IMFallback != nil {
		if err := c.IMFallback.ChannelID.Validate(); err != nil {
			return errors.ErrInvalidArgument.New("Fallback IM target requires a valid channelID.")
		}
		if !base.ValidKey(c.IMFallback.SessionID) {
			return errors.ErrInvalidArgument.New("Fallback IM target requires a valid sessionID.")
		}
	}
	if c.IMEnabled && c.IMPrimary == nil {
		return errors.ErrInvalidArgument.New("Primary IM target is required when IM alerts are enabled.")
	}
	if c.IMPrimary != nil && c.IMFallback != nil && c.IMPrimary.Equal(c.IMFallback) {
		return errors.ErrInvalidArgument.New("Fallback IM target cannot be the same as the primary IM target.")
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

// NotificationConfigView is returned by GET /api/v1/notifications/config.
type NotificationConfigView struct {
	Config           NotificationConfig        `json:"config"`
	DesktopSupported bool                      `json:"desktopSupported"`
	IMPrimaryInfo    *NotificationIMTargetInfo `json:"imPrimaryInfo,omitempty"`
	IMFallbackInfo   *NotificationIMTargetInfo `json:"imFallbackInfo,omitempty"`
}

// NotificationState persists currently active operational health faults.
// Rows are deleted upon recovery or manual dismissal so the table stays bounded to active faults only.
type NotificationState struct {
	DedupKey         string     `json:"dedupKey" gorm:"column:dedup_key;type:text;primaryKey"`
	Kind             string     `json:"kind" gorm:"column:kind;type:text;not null"`
	SourceID         string     `json:"sourceID" gorm:"column:source_id;type:text;not null;default:''"`
	Title            string     `json:"title" gorm:"column:title;type:text;not null;default:''"`
	Summary          string     `json:"summary" gorm:"column:summary;type:text;not null;default:''"`
	Link             string     `json:"link" gorm:"column:link;type:text;not null;default:''"`
	FirstTriggeredAt time.Time  `json:"firstTriggeredAt" gorm:"column:first_triggered_at;type:time;not null"`
	LastNotifiedAt   *time.Time `json:"lastNotifiedAt,omitempty" gorm:"column:last_notified_at;type:time"`
	MutedUntil       *time.Time `json:"mutedUntil,omitempty" gorm:"column:muted_until;type:time"`
	UpdatedAt        time.Time  `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the physical table name for active operational fault states.
func (NotificationState) TableName() string { return "notification_states" }

// NotificationDelivery records bounded recent delivery receipts (newest 200 rows retained).
type NotificationDelivery struct {
	ID          base.NotificationDeliveryID `json:"id" gorm:"column:id;type:text;primaryKey"`
	DedupKey    string                      `json:"dedupKey" gorm:"column:dedup_key;type:text;not null;default:''"`
	Category    string                      `json:"category" gorm:"column:category;type:text;not null"`
	Kind        string                      `json:"kind" gorm:"column:kind;type:text;not null"`
	ChannelKind string                      `json:"channelKind" gorm:"column:channel_kind;type:text;not null"`
	Status      string                      `json:"status" gorm:"column:status;type:text;not null"`
	OutboxID    string                      `json:"outboxID,omitempty" gorm:"column:outbox_id;type:text;not null;default:''"`
	Title       string                      `json:"title" gorm:"column:title;type:text;not null;default:''"`
	Summary     string                      `json:"summary" gorm:"column:summary;type:text;not null;default:''"`
	Link        string                      `json:"link" gorm:"column:link;type:text;not null;default:''"`
	Error       string                      `json:"error,omitempty" gorm:"column:error;type:text;not null;default:''"`
	CreatedAt   time.Time                   `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the physical table name for notification delivery receipts.
func (NotificationDelivery) TableName() string { return "notification_deliveries" }

// NotificationEventPayload is the sanitized payload published on system.notification and system.notification_desktop.
type NotificationEventPayload struct {
	ID       string `json:"id,omitempty"`
	DedupKey string `json:"dedupKey,omitempty"`
	Category string `json:"category"`
	Kind     string `json:"kind"`
	Severity string `json:"severity,omitempty"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Link     string `json:"link,omitempty"`
	Silent   bool   `json:"silent,omitempty"`
	Recovery bool   `json:"recovery,omitempty"`
}

// NotificationHealthSnapshot is returned by GET /api/v1/notifications/health and published on system.notification_health.
type NotificationHealthSnapshot struct {
	ActiveCount int                 `json:"activeCount"`
	Items       []NotificationState `json:"items"`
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
