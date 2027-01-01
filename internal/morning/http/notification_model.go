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

// NotificationRouteDTO configures delivery channel toggles for one notification source category.
type NotificationRouteDTO struct {
	Enabled bool `json:"enabled"`
	Desktop bool `json:"desktop"`
	IM      bool `json:"im"`
	Webhook bool `json:"webhook"`
}

// NotificationRoutesDTO groups routing toggles for ops, attention, and custom sources.
type NotificationRoutesDTO struct {
	Ops       NotificationRouteDTO `json:"ops"`
	Attention NotificationRouteDTO `json:"attention"`
	Custom    NotificationRouteDTO `json:"custom"`
}

// NotificationConfigDTO is the notification channel and routing configuration.
type NotificationConfigDTO struct {
	DesktopEnabled bool                     `json:"desktopEnabled"`
	DesktopSilent  bool                     `json:"desktopSilent"`
	IMEnabled      bool                     `json:"imEnabled"`
	IMPrimary      *NotificationIMTargetDTO `json:"imPrimary,omitempty"`
	IMFallback     *NotificationIMTargetDTO `json:"imFallback,omitempty"`
	WebhookEnabled bool                     `json:"webhookEnabled"`
	Routes         NotificationRoutesDTO    `json:"routes"`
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
	Channel string `json:"channel" binding:"required" enums:"desktop,im,webhook"`
}

// NotificationTestResp is returned by POST /api/v1/notifications/test.
type NotificationTestResp struct {
	Channel    string `json:"channel" enums:"desktop,im,webhook"`
	Status     string `json:"status" enums:"dispatched,pending,sent,skipped,failed"`
	DeliveryID string `json:"deliveryID,omitempty"`
	OutboxID   string `json:"outboxID,omitempty"`
	Error      string `json:"error,omitempty"`
}

// NotificationStateResp represents one currently active operational fault.
type NotificationStateResp struct {
	DedupKey         string     `json:"dedupKey"`
	Kind             string     `json:"kind" enums:"channel_offline,automation_failures,outbox_failed,webhook_drop"`
	SourceID         string     `json:"sourceID"`
	Title            string     `json:"title"`
	Summary          string     `json:"summary"`
	Link             string     `json:"link"`
	FirstTriggeredAt time.Time  `json:"firstTriggeredAt"`
	LastNotifiedAt   *time.Time `json:"lastNotifiedAt,omitempty"`
	MutedUntil       *time.Time `json:"mutedUntil,omitempty"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// NotificationHealthResp is returned by GET /api/v1/notifications/health.
type NotificationHealthResp struct {
	ActiveCount int                     `json:"activeCount"`
	Items       []NotificationStateResp `json:"items"`
}

// NotificationMuteReq is the request body for POST /api/v1/notifications/states/mute.
type NotificationMuteReq struct {
	DedupKey      string `json:"dedupKey" binding:"required"`
	DurationHours *int   `json:"durationHours,omitempty"`
}

// NotificationDismissReq is the request body for POST /api/v1/notifications/states/dismiss.
type NotificationDismissReq struct {
	DedupKey string `json:"dedupKey" binding:"required"`
}

// NotificationDismissResp is returned by POST /api/v1/notifications/states/dismiss.
type NotificationDismissResp struct {
	Deleted bool `json:"deleted"`
}

// NotificationDeliveryResp represents one delivery receipt in GET /api/v1/notifications/deliveries.
type NotificationDeliveryResp struct {
	ID          string    `json:"id"`
	DedupKey    string    `json:"dedupKey"`
	Category    string    `json:"category" enums:"ops,attention,custom,test"`
	Kind        string    `json:"kind"`
	ChannelKind string    `json:"channelKind" enums:"desktop,im,webhook"`
	Status      string    `json:"status" enums:"dispatched,pending,sent,skipped,failed"`
	OutboxID    string    `json:"outboxID,omitempty"`
	Title       string    `json:"title"`
	Summary     string    `json:"summary"`
	Link        string    `json:"link"`
	Error       string    `json:"error,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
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
		DesktopEnabled: dto.DesktopEnabled,
		DesktopSilent:  dto.DesktopSilent,
		IMEnabled:      dto.IMEnabled,
		WebhookEnabled: dto.WebhookEnabled,
		Routes: model.NotificationRoutes{
			Ops: model.NotificationRoute{
				Enabled: dto.Routes.Ops.Enabled,
				Desktop: dto.Routes.Ops.Desktop,
				IM:      dto.Routes.Ops.IM,
				Webhook: dto.Routes.Ops.Webhook,
			},
			Attention: model.NotificationRoute{
				Enabled: dto.Routes.Attention.Enabled,
				Desktop: dto.Routes.Attention.Desktop,
				IM:      dto.Routes.Attention.IM,
				Webhook: dto.Routes.Attention.Webhook,
			},
			Custom: model.NotificationRoute{
				Enabled: dto.Routes.Custom.Enabled,
				Desktop: dto.Routes.Custom.Desktop,
				IM:      dto.Routes.Custom.IM,
				Webhook: dto.Routes.Custom.Webhook,
			},
		},
	}
	if dto.IMPrimary != nil {
		cfg.IMPrimary = &model.NotificationIMTarget{
			ChannelID: base.ChannelID(dto.IMPrimary.ChannelID),
			SessionID: dto.IMPrimary.SessionID,
		}
	}
	if dto.IMFallback != nil {
		cfg.IMFallback = &model.NotificationIMTarget{
			ChannelID: base.ChannelID(dto.IMFallback.ChannelID),
			SessionID: dto.IMFallback.SessionID,
		}
	}
	return cfg
}

func notificationConfigResp(v model.NotificationConfigView) NotificationConfigResp {
	cfg := NotificationConfigDTO{
		DesktopEnabled: v.Config.DesktopEnabled,
		DesktopSilent:  v.Config.DesktopSilent,
		IMEnabled:      v.Config.IMEnabled,
		WebhookEnabled: v.Config.WebhookEnabled,
		Routes: NotificationRoutesDTO{
			Ops: NotificationRouteDTO{
				Enabled: v.Config.Routes.Ops.Enabled,
				Desktop: v.Config.Routes.Ops.Desktop,
				IM:      v.Config.Routes.Ops.IM,
				Webhook: v.Config.Routes.Ops.Webhook,
			},
			Attention: NotificationRouteDTO{
				Enabled: v.Config.Routes.Attention.Enabled,
				Desktop: v.Config.Routes.Attention.Desktop,
				IM:      v.Config.Routes.Attention.IM,
				Webhook: v.Config.Routes.Attention.Webhook,
			},
			Custom: NotificationRouteDTO{
				Enabled: v.Config.Routes.Custom.Enabled,
				Desktop: v.Config.Routes.Custom.Desktop,
				IM:      v.Config.Routes.Custom.IM,
				Webhook: v.Config.Routes.Custom.Webhook,
			},
		},
	}
	if v.Config.IMPrimary != nil {
		cfg.IMPrimary = &NotificationIMTargetDTO{
			ChannelID: string(v.Config.IMPrimary.ChannelID),
			SessionID: v.Config.IMPrimary.SessionID,
		}
	}
	if v.Config.IMFallback != nil {
		cfg.IMFallback = &NotificationIMTargetDTO{
			ChannelID: string(v.Config.IMFallback.ChannelID),
			SessionID: v.Config.IMFallback.SessionID,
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

func notificationStateResp(st model.NotificationState) NotificationStateResp {
	return NotificationStateResp{
		DedupKey:         st.DedupKey,
		Kind:             st.Kind,
		SourceID:         st.SourceID,
		Title:            st.Title,
		Summary:          st.Summary,
		Link:             st.Link,
		FirstTriggeredAt: st.FirstTriggeredAt,
		LastNotifiedAt:   st.LastNotifiedAt,
		MutedUntil:       st.MutedUntil,
		UpdatedAt:        st.UpdatedAt,
	}
}

func notificationHealthResp(snap model.NotificationHealthSnapshot) NotificationHealthResp {
	items := make([]NotificationStateResp, 0, len(snap.Items))
	for _, st := range snap.Items {
		items = append(items, notificationStateResp(st))
	}
	return NotificationHealthResp{
		ActiveCount: snap.ActiveCount,
		Items:       items,
	}
}

func notificationDeliveriesResp(page model.NotificationDeliveriesPage) NotificationDeliveriesResp {
	items := make([]NotificationDeliveryResp, 0, len(page.Items))
	for _, d := range page.Items {
		items = append(items, NotificationDeliveryResp{
			ID:          string(d.ID),
			DedupKey:    d.DedupKey,
			Category:    d.Category,
			Kind:        d.Kind,
			ChannelKind: d.ChannelKind,
			Status:      d.Status,
			OutboxID:    d.OutboxID,
			Title:       d.Title,
			Summary:     d.Summary,
			Link:        d.Link,
			Error:       d.Error,
			CreatedAt:   d.CreatedAt,
		})
	}
	return NotificationDeliveriesResp{
		Items:   items,
		HasMore: page.HasMore,
	}
}
