package http

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// NotificationIMTargetDTO selects a specific Channel and Session for IM reminder delivery.
type NotificationIMTargetDTO struct {
	ChannelID string `json:"channelID" binding:"required"`
	SessionID string `json:"sessionID" binding:"required"`
}

// NotificationSourceFilterDTO selects which producer categories a consumer receives.
type NotificationSourceFilterDTO struct {
	Ops       bool `json:"ops"`
	Attention bool `json:"attention"`
	Custom    bool `json:"custom"`
}

// DesktopNotificationConfigDTO configures the desktop app notification consumer.
type DesktopNotificationConfigDTO struct {
	Enabled bool                        `json:"enabled"`
	Silent  bool                        `json:"silent"`
	Sources NotificationSourceFilterDTO `json:"sources"`
}

// IMNotificationConfigDTO configures the IM chat notification consumer.
type IMNotificationConfigDTO struct {
	Enabled  bool                        `json:"enabled"`
	Primary  *NotificationIMTargetDTO    `json:"primary,omitempty"`
	Fallback *NotificationIMTargetDTO    `json:"fallback,omitempty"`
	Sources  NotificationSourceFilterDTO `json:"sources"`
}

// NotificationConfigDTO holds independent desktop and IM consumer notification preferences.
type NotificationConfigDTO struct {
	Desktop DesktopNotificationConfigDTO `json:"desktop"`
	IM      IMNotificationConfigDTO      `json:"im"`
}

// NotificationIMTargetInfoResp describes resolved display metadata for a configured IM target.
type NotificationIMTargetInfoResp struct {
	ChannelID   string `json:"channelID"`
	ChannelName string `json:"channelName"`
	ChannelType string `json:"channelType,omitempty"`
	Online      bool   `json:"online"`
	SessionID   string `json:"sessionID"`
	SessionName string `json:"sessionName"`
	SessionType string `json:"sessionType,omitempty"`
}

// NotificationConfigResp is returned by GET and PUT /api/v1/notifications/config.
type NotificationConfigResp struct {
	Config           NotificationConfigDTO         `json:"config"`
	DesktopSupported bool                          `json:"desktopSupported"`
	IMPrimaryInfo    *NotificationIMTargetInfoResp `json:"imPrimaryInfo,omitempty"`
	IMFallbackInfo   *NotificationIMTargetInfoResp `json:"imFallbackInfo,omitempty"`
}

// NotificationTestReq is the request body for POST /api/v1/notifications/test.
type NotificationTestReq struct {
	Channel string `json:"channel" binding:"required" enums:"desktop,im"`
}

// NotificationTestResp is returned by POST /api/v1/notifications/test.
type NotificationTestResp struct {
	Channel    string `json:"channel" enums:"desktop,im"`
	Status     string `json:"status" enums:"dispatched,pending,sent,skipped,failed"`
	DeliveryID string `json:"deliveryID,omitempty"`
	OutboxID   string `json:"outboxID,omitempty"`
	Error      string `json:"error,omitempty"`
}

// NotificationAlertResp represents one active operational alert grouped by fault domain.
type NotificationAlertResp struct {
	DedupKey         string     `json:"dedupKey"`
	FaultDomain      string     `json:"faultDomain"`
	Kind             string     `json:"kind" enums:"channel_offline,automation_failures,outbox_failed,webhook_drop"`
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

// NotificationAlertsResp is returned by GET /api/v1/notifications/alerts.
type NotificationAlertsResp struct {
	ActiveCount         int                     `json:"activeCount"`
	UnacknowledgedCount int                     `json:"unacknowledgedCount"`
	Items               []NotificationAlertResp `json:"items"`
}

// NotificationAlertToggleReq configures whether a built-in operational alert kind is enabled.
type NotificationAlertToggleReq struct {
	Enabled *bool `json:"enabled" binding:"required"`
}

// NotificationAutomationFailuresReq configures the repeated automation failures alert kind.
type NotificationAutomationFailuresReq struct {
	Enabled   *bool `json:"enabled" binding:"required"`
	Threshold *int  `json:"threshold" binding:"required"`
}

// NotificationAlertConfigReq is the full request body for PUT /api/v1/notifications/alerts/config.
type NotificationAlertConfigReq struct {
	ChannelOffline     *NotificationAlertToggleReq        `json:"channelOffline" binding:"required"`
	AutomationFailures *NotificationAutomationFailuresReq `json:"automationFailures" binding:"required"`
	OutboxFailed       *NotificationAlertToggleReq        `json:"outboxFailed" binding:"required"`
	WebhookDrop        *NotificationAlertToggleReq        `json:"webhookDrop" binding:"required"`
	RepeatReminders    *bool                              `json:"repeatReminders" binding:"required"`
}

// NotificationAlertToggleDTO represents an enabled toggle in alert condition responses.
type NotificationAlertToggleDTO struct {
	Enabled bool `json:"enabled"`
}

// NotificationAutomationFailuresDTO represents repeated automation failure alert settings in responses.
type NotificationAutomationFailuresDTO struct {
	Enabled   bool `json:"enabled"`
	Threshold int  `json:"threshold"`
}

// NotificationAlertConfigResp is returned by GET and PUT /api/v1/notifications/alerts/config.
type NotificationAlertConfigResp struct {
	ChannelOffline     NotificationAlertToggleDTO        `json:"channelOffline"`
	AutomationFailures NotificationAutomationFailuresDTO `json:"automationFailures"`
	OutboxFailed       NotificationAlertToggleDTO        `json:"outboxFailed"`
	WebhookDrop        NotificationAlertToggleDTO        `json:"webhookDrop"`
	RepeatReminders    bool                              `json:"repeatReminders"`
}

// NotificationAckReq is the request body for POST /api/v1/notifications/alerts/ack.
type NotificationAckReq struct {
	DedupKey       string     `json:"dedupKey" binding:"required"`
	Acknowledged   *bool      `json:"acknowledged,omitempty"`
	SeenOccurredAt *time.Time `json:"seenOccurredAt,omitempty"`
}

// NotificationAckAllResp is returned by POST /api/v1/notifications/alerts/ack-all.
type NotificationAckAllResp struct {
	AcknowledgedCount int `json:"acknowledgedCount"`
}

// NotificationClearReq is the request body for POST /api/v1/notifications/alerts/clear.
type NotificationClearReq struct {
	DedupKey string `json:"dedupKey" binding:"required"`
}

// NotificationClearResp is returned by POST /api/v1/notifications/alerts/clear.
type NotificationClearResp struct {
	Cleared bool `json:"cleared"`
}

// NotificationDeliveryResp represents one Desktop or IM delivery receipt in GET /api/v1/notifications/deliveries.
type NotificationDeliveryResp struct {
	ID             string    `json:"id"`
	DedupKey       string    `json:"dedupKey"`
	Category       string    `json:"category" enums:"ops,attention,custom,test"`
	Kind           string    `json:"kind"`
	FaultDomain    string    `json:"faultDomain"`
	SourceName     string    `json:"sourceName"`
	ChannelType    string    `json:"channelType,omitempty"`
	AlertEventType string    `json:"alertEventType,omitempty"`
	ItemCount      int       `json:"itemCount"`
	ChannelKind    string    `json:"channelKind" enums:"desktop,im"`
	Status         string    `json:"status" enums:"dispatched,pending,sent,skipped,failed"`
	OutboxID       string    `json:"outboxID,omitempty"`
	Title          string    `json:"title"`
	Summary        string    `json:"summary"`
	Link           string    `json:"link"`
	Error          string    `json:"error,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
}

// NotificationDeliveriesResp is returned by GET /api/v1/notifications/deliveries.
type NotificationDeliveriesResp struct {
	Items   []NotificationDeliveryResp `json:"items"`
	HasMore bool                       `json:"hasMore"`
}

// NotificationDeliveriesQuery binds query parameters for GET /api/v1/notifications/deliveries.
type NotificationDeliveriesQuery struct {
	BeforeID string `form:"beforeID"`
	Limit    int    `form:"limit"`
}

func notificationConfigFromDTO(dto NotificationConfigDTO) model.NotificationConfig {
	cfg := model.NotificationConfig{
		Desktop: model.DesktopNotificationConfig{
			Enabled: dto.Desktop.Enabled,
			Silent:  dto.Desktop.Silent,
			Sources: model.NotificationSourceFilter{
				Ops:       dto.Desktop.Sources.Ops,
				Attention: dto.Desktop.Sources.Attention,
				Custom:    dto.Desktop.Sources.Custom,
			},
		},
		IM: model.IMNotificationConfig{
			Enabled: dto.IM.Enabled,
			Sources: model.NotificationSourceFilter{
				Ops:       dto.IM.Sources.Ops,
				Attention: dto.IM.Sources.Attention,
				Custom:    dto.IM.Sources.Custom,
			},
		},
	}
	if dto.IM.Primary != nil {
		cfg.IM.Primary = &model.NotificationIMTarget{
			ChannelID: base.ChannelID(dto.IM.Primary.ChannelID),
			SessionID: dto.IM.Primary.SessionID,
		}
	}
	if dto.IM.Fallback != nil {
		cfg.IM.Fallback = &model.NotificationIMTarget{
			ChannelID: base.ChannelID(dto.IM.Fallback.ChannelID),
			SessionID: dto.IM.Fallback.SessionID,
		}
	}
	return cfg
}

func notificationConfigResp(v model.NotificationConfigView) NotificationConfigResp {
	cfg := NotificationConfigDTO{
		Desktop: DesktopNotificationConfigDTO{
			Enabled: v.Config.Desktop.Enabled,
			Silent:  v.Config.Desktop.Silent,
			Sources: NotificationSourceFilterDTO{
				Ops:       v.Config.Desktop.Sources.Ops,
				Attention: v.Config.Desktop.Sources.Attention,
				Custom:    v.Config.Desktop.Sources.Custom,
			},
		},
		IM: IMNotificationConfigDTO{
			Enabled: v.Config.IM.Enabled,
			Sources: NotificationSourceFilterDTO{
				Ops:       v.Config.IM.Sources.Ops,
				Attention: v.Config.IM.Sources.Attention,
				Custom:    v.Config.IM.Sources.Custom,
			},
		},
	}
	if v.Config.IM.Primary != nil {
		cfg.IM.Primary = &NotificationIMTargetDTO{
			ChannelID: string(v.Config.IM.Primary.ChannelID),
			SessionID: v.Config.IM.Primary.SessionID,
		}
	}
	if v.Config.IM.Fallback != nil {
		cfg.IM.Fallback = &NotificationIMTargetDTO{
			ChannelID: string(v.Config.IM.Fallback.ChannelID),
			SessionID: v.Config.IM.Fallback.SessionID,
		}
	}
	resp := NotificationConfigResp{
		Config:           cfg,
		DesktopSupported: v.DesktopSupported,
	}
	if v.IMPrimaryInfo != nil {
		resp.IMPrimaryInfo = &NotificationIMTargetInfoResp{
			ChannelID:   string(v.IMPrimaryInfo.ChannelID),
			ChannelName: v.IMPrimaryInfo.ChannelName,
			ChannelType: v.IMPrimaryInfo.ChannelType,
			Online:      v.IMPrimaryInfo.Online,
			SessionID:   v.IMPrimaryInfo.SessionID,
			SessionName: v.IMPrimaryInfo.SessionName,
			SessionType: v.IMPrimaryInfo.SessionType,
		}
	}
	if v.IMFallbackInfo != nil {
		resp.IMFallbackInfo = &NotificationIMTargetInfoResp{
			ChannelID:   string(v.IMFallbackInfo.ChannelID),
			ChannelName: v.IMFallbackInfo.ChannelName,
			ChannelType: v.IMFallbackInfo.ChannelType,
			Online:      v.IMFallbackInfo.Online,
			SessionID:   v.IMFallbackInfo.SessionID,
			SessionName: v.IMFallbackInfo.SessionName,
			SessionType: v.IMFallbackInfo.SessionType,
		}
	}
	return resp
}

func notificationAlertConfigFromReq(req NotificationAlertConfigReq) model.NotificationAlertConfig {
	return model.NotificationAlertConfig{
		ChannelOffline: model.NotificationAlertToggle{
			Enabled: *req.ChannelOffline.Enabled,
		},
		AutomationFailures: model.NotificationAutomationFailuresConfig{
			Enabled:   *req.AutomationFailures.Enabled,
			Threshold: *req.AutomationFailures.Threshold,
		},
		OutboxFailed: model.NotificationAlertToggle{
			Enabled: *req.OutboxFailed.Enabled,
		},
		WebhookDrop: model.NotificationAlertToggle{
			Enabled: *req.WebhookDrop.Enabled,
		},
		RepeatReminders: *req.RepeatReminders,
	}
}

func notificationAlertConfigResp(cfg model.NotificationAlertConfig) NotificationAlertConfigResp {
	return NotificationAlertConfigResp{
		ChannelOffline: NotificationAlertToggleDTO{
			Enabled: cfg.ChannelOffline.Enabled,
		},
		AutomationFailures: NotificationAutomationFailuresDTO{
			Enabled:   cfg.AutomationFailures.Enabled,
			Threshold: cfg.AutomationFailures.Threshold,
		},
		OutboxFailed: NotificationAlertToggleDTO{
			Enabled: cfg.OutboxFailed.Enabled,
		},
		WebhookDrop: NotificationAlertToggleDTO{
			Enabled: cfg.WebhookDrop.Enabled,
		},
		RepeatReminders: cfg.RepeatReminders,
	}
}

func notificationAlertResp(a model.NotificationAlert) NotificationAlertResp {
	return NotificationAlertResp{
		DedupKey:         a.DedupKey,
		FaultDomain:      a.FaultDomain,
		Kind:             a.Kind,
		SourceID:         a.SourceID,
		SourceName:       a.SourceName,
		ChannelType:      a.ChannelType,
		Title:            a.Title,
		Summary:          a.Summary,
		Link:             a.Link,
		OccurrenceCount:  a.OccurrenceCount,
		SuppressedCount:  a.SuppressedCount,
		FirstTriggeredAt: a.FirstTriggeredAt,
		LastOccurredAt:   a.LastOccurredAt,
		LastNotifiedAt:   a.LastNotifiedAt,
		AcknowledgedAt:   a.AcknowledgedAt,
		UpdatedAt:        a.UpdatedAt,
	}
}

func notificationAlertsResp(snap model.NotificationAlertsSnapshot) NotificationAlertsResp {
	items := make([]NotificationAlertResp, 0, len(snap.Items))
	for _, a := range snap.Items {
		items = append(items, notificationAlertResp(a))
	}
	return NotificationAlertsResp{
		ActiveCount:         snap.ActiveCount,
		UnacknowledgedCount: snap.UnacknowledgedCount,
		Items:               items,
	}
}

func notificationDeliveriesResp(page model.NotificationDeliveriesPage) NotificationDeliveriesResp {
	items := make([]NotificationDeliveryResp, 0, len(page.Items))
	for _, d := range page.Items {
		items = append(items, NotificationDeliveryResp{
			ID:             string(d.ID),
			DedupKey:       d.DedupKey,
			Category:       d.Category,
			Kind:           d.Kind,
			FaultDomain:    d.FaultDomain,
			SourceName:     d.SourceName,
			ChannelType:    d.ChannelType,
			AlertEventType: d.AlertEventType,
			ItemCount:      d.ItemCount,
			ChannelKind:    d.ChannelKind,
			Status:         d.Status,
			OutboxID:       d.OutboxID,
			Title:          d.Title,
			Summary:        d.Summary,
			Link:           d.Link,
			Error:          d.Error,
			CreatedAt:      d.CreatedAt,
		})
	}
	return NotificationDeliveriesResp{
		Items:   items,
		HasMore: page.HasMore,
	}
}
