package http

import (
	"context"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// NotificationService provides unified notification configuration, operational health, and delivery history.
type NotificationService interface {
	ConfigView(context.Context) (model.NotificationConfigView, error)
	UpdateConfig(context.Context, model.NotificationConfig) (model.NotificationConfigView, error)
	Test(context.Context, string) (model.NotificationTestResult, error)
	Health(context.Context) (model.NotificationHealthSnapshot, error)
	Mute(context.Context, string, int) (model.NotificationState, error)
	Dismiss(context.Context, string) (bool, error)
	Deliveries(context.Context, base.NotificationDeliveryID, int) (model.NotificationDeliveriesPage, error)
}

func (s *Service) initNotificationRouter(api *gin.RouterGroup) {
	group := api.Group("/notifications", s.requireNotifications, s.requestTimeout)
	group.GET("/config", s.handleGetNotificationConfig)
	group.PUT("/config", s.handleUpdateNotificationConfig)
	group.POST("/test", s.handleTestNotification)
	group.GET("/health", s.handleGetNotificationHealth)
	group.POST("/states/mute", s.handleMuteNotificationState)
	group.POST("/states/dismiss", s.handleDismissNotificationState)
	group.GET("/deliveries", s.handleListNotificationDeliveries)
}

func (s *Service) requireNotifications(c *gin.Context) {
	if s.notifications == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

// handleGetNotificationConfig reads unified notification settings and resolved IM target metadata.
//
//	@Summary		Get notification configuration
//	@Description	Administrator only. Returns persisted notification channel settings, desktop notification support flag, and resolved IM primary/fallback target info.
//	@ID				getNotificationConfig
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[NotificationConfigResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/config [get]
func (s *Service) handleGetNotificationConfig(c *gin.Context) {
	view, err := s.notifications.ConfigView(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationConfigResp(view))
}

// handleUpdateNotificationConfig validates and saves unified notification settings.
//
//	@Summary		Update notification configuration
//	@Description	Administrator only. Validates and saves delivery channel toggles, IM primary/fallback targets, and per-source routing preferences.
//	@ID				updateNotificationConfig
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationConfigDTO	true	"Notification configuration"
//	@Success		200		{object}	SuccessResp[NotificationConfigResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid configuration"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Save failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/config [put]
func (s *Service) handleUpdateNotificationConfig(c *gin.Context) {
	var req NotificationConfigDTO
	if !readConfigJSON(c, &req) {
		return
	}
	view, err := s.notifications.UpdateConfig(c.Request.Context(), notificationConfigFromDTO(req))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationConfigResp(view))
}

// handleTestNotification sends a test notification strictly using the currently saved configuration.
//
//	@Summary		Send test notification
//	@Description	Administrator only. Dispatches a test notification through desktop, im, or webhook strictly based on saved configuration.
//	@ID				testNotification
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationTestReq	true	"Target delivery channel"
//	@Success		200		{object}	SuccessResp[NotificationTestResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid channel"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		409		{object}	basehttp.Response	"Channel disabled or unconfigured"
//	@Failure		default	{object}	basehttp.Response	"Dispatch failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/test [post]
func (s *Service) handleTestNotification(c *gin.Context) {
	var req NotificationTestReq
	if !readConfigJSON(c, &req) {
		return
	}
	res, err := s.notifications.Test(c.Request.Context(), req.Channel)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, NotificationTestResp{
		Channel:    res.Channel,
		Status:     res.Status,
		DeliveryID: string(res.DeliveryID),
		OutboxID:   res.OutboxID,
		Error:      res.Error,
	})
}

// handleGetNotificationHealth returns currently active operational faults.
//
//	@Summary		Get operational health snapshot
//	@Description	Administrator only. Returns the count and list of currently active operational faults (excluding attention approval items).
//	@ID				getNotificationHealth
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[NotificationHealthResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/health [get]
func (s *Service) handleGetNotificationHealth(c *gin.Context) {
	snap, err := s.notifications.Health(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationHealthResp(snap))
}

// handleMuteNotificationState mutes or unmutes an active operational fault state.
//
//	@Summary		Mute or unmute an active operational fault
//	@Description	Administrator only. Sets mutedUntil for durationHours (default 24) or clears mute when durationHours is 0.
//	@ID				muteNotificationState
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationMuteReq	true	"Mute parameters"
//	@Success		200		{object}	SuccessResp[NotificationStateResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameters"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		404		{object}	basehttp.Response	"State not found"
//	@Failure		default	{object}	basehttp.Response	"Update failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/states/mute [post]
func (s *Service) handleMuteNotificationState(c *gin.Context) {
	var req NotificationMuteReq
	if !readConfigJSON(c, &req) {
		return
	}
	hours := model.NotificationDefaultMuteHours
	if req.DurationHours != nil {
		hours = *req.DurationHours
	}
	updated, err := s.notifications.Mute(c.Request.Context(), req.DedupKey, hours)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationStateResp(updated))
}

// handleDismissNotificationState manually dismisses an active operational fault state.
//
//	@Summary		Dismiss an active operational fault
//	@Description	Administrator only. Removes an active operational fault row by dedupKey.
//	@ID				dismissNotificationState
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationDismissReq	true	"Dismiss parameters"
//	@Success		200		{object}	SuccessResp[NotificationDismissResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameters"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Delete failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/states/dismiss [post]
func (s *Service) handleDismissNotificationState(c *gin.Context) {
	var req NotificationDismissReq
	if !readConfigJSON(c, &req) {
		return
	}
	deleted, err := s.notifications.Dismiss(c.Request.Context(), req.DedupKey)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, NotificationDismissResp{Deleted: deleted})
}

// handleListNotificationDeliveries returns bounded recent notification delivery receipts.
//
//	@Summary		List recent notification deliveries
//	@Description	Administrator only. Lists recent notification delivery receipts newest-first (default 50, max 200) with cursor pagination via beforeID.
//	@ID				listNotificationDeliveries
//	@Tags			System
//	@Produce		json
//	@Param			beforeID	query		string	false	"Optional cursor returning deliveries older than this ntf_ ID"
//	@Param			limit		query		int		false	"Page size (default 50, max 200)"
//	@Success		200			{object}	SuccessResp[NotificationDeliveriesResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid query parameters"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		default		{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/deliveries [get]
func (s *Service) handleListNotificationDeliveries(c *gin.Context) {
	var q NotificationDeliveriesQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	page, err := s.notifications.Deliveries(c.Request.Context(), base.NotificationDeliveryID(q.BeforeID), q.Limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationDeliveriesResp(page))
}
