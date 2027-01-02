package http

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// NotificationService provides independent notification consumer configuration, operational alerts, and delivery history.
type NotificationService interface {
	ConfigView(context.Context) (model.NotificationConfigView, error)
	UpdateConfig(context.Context, model.NotificationConfig) (model.NotificationConfigView, error)
	AlertConfig(context.Context) (model.NotificationAlertConfig, error)
	UpdateAlertConfig(context.Context, model.NotificationAlertConfig) (model.NotificationAlertConfig, error)
	Test(context.Context, string) (model.NotificationTestResult, error)
	Alerts(context.Context) (model.NotificationAlertsSnapshot, error)
	Ack(context.Context, string, bool, *time.Time) (model.NotificationAlert, error)
	AckAll(context.Context) (int64, error)
	Clear(context.Context, string) (bool, error)
	Deliveries(context.Context, base.NotificationDeliveryID, int) (model.NotificationDeliveriesPage, error)
}

func (s *Service) initNotificationRouter(api *gin.RouterGroup) {
	group := api.Group("/notifications", s.requireNotifications, s.requestTimeout)
	group.GET("/config", s.handleGetNotificationConfig)
	group.PUT("/config", s.handleUpdateNotificationConfig)
	group.POST("/test", s.handleTestNotification)
	group.GET("/alerts", s.handleGetNotificationAlerts)
	group.GET("/alerts/config", s.handleGetNotificationAlertConfig)
	group.PUT("/alerts/config", s.handleUpdateNotificationAlertConfig)
	group.POST("/alerts/ack", s.handleAckNotificationAlert)
	group.POST("/alerts/ack-all", s.handleAckAllNotificationAlerts)
	group.POST("/alerts/clear", s.handleClearNotificationAlert)
	group.GET("/deliveries", s.handleListNotificationDeliveries)
}

func (s *Service) requireNotifications(c *gin.Context) {
	if s.notifications == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

// handleGetNotificationConfig reads Desktop and IM notification consumer settings and resolved IM target metadata.
//
//	@Summary		Get notification configuration
//	@Description	Administrator only. Returns persisted desktop and IM notification consumer settings, desktop support flag, and resolved IM primary/fallback target metadata.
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

// handleUpdateNotificationConfig validates and saves Desktop and IM notification consumer settings.
//
//	@Summary		Update notification configuration
//	@Description	Administrator only. Validates and saves independent desktop and IM notification consumer preferences and IM primary/fallback targets.
//	@ID				updateNotificationConfig
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationConfigDTO	true	"Notification consumer configuration"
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

// handleTestNotification sends a test notification strictly using saved desktop or IM configuration.
//
//	@Summary		Send test notification
//	@Description	Administrator only. Dispatches a test notification through desktop or im strictly based on saved configuration.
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

// handleGetNotificationAlerts returns currently active operational alerts and counts.
//
//	@Summary		List active operational alerts
//	@Description	Administrator only. Returns active and unacknowledged counts along with currently active operational alerts sorted unacknowledged first.
//	@ID				getNotificationAlerts
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[NotificationAlertsResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/alerts [get]
func (s *Service) handleGetNotificationAlerts(c *gin.Context) {
	snap, err := s.notifications.Alerts(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationAlertsResp(snap))
}

// handleGetNotificationAlertConfig reads persisted built-in alert condition settings.
//
//	@Summary		Get alert condition configuration
//	@Description	Administrator only. Returns built-in operational alert toggles, consecutive automation failure threshold, and repeat reminder preference.
//	@ID				getNotificationAlertConfig
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[NotificationAlertConfigResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/alerts/config [get]
func (s *Service) handleGetNotificationAlertConfig(c *gin.Context) {
	cfg, err := s.notifications.AlertConfig(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationAlertConfigResp(cfg))
}

// handleUpdateNotificationAlertConfig validates and saves built-in alert condition settings.
//
//	@Summary		Update alert condition configuration
//	@Description	Administrator only. Validates and saves built-in operational alert toggles, consecutive automation failure threshold (1-20), and repeat reminder preference.
//	@ID				updateNotificationAlertConfig
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationAlertConfigReq	true	"Built-in alert condition configuration"
//	@Success		200		{object}	SuccessResp[NotificationAlertConfigResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid configuration"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Save failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/alerts/config [put]
func (s *Service) handleUpdateNotificationAlertConfig(c *gin.Context) {
	var req NotificationAlertConfigReq
	if !readConfigJSON(c, &req) {
		return
	}
	saved, err := s.notifications.UpdateAlertConfig(c.Request.Context(), notificationAlertConfigFromReq(req))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationAlertConfigResp(saved))
}

// handleAckNotificationAlert acknowledges or unacknowledges a single operational alert.
//
//	@Summary		Acknowledge or unacknowledge an operational alert
//	@Description	Administrator only. Sets or clears acknowledgedAt to stop or resume repeat reminders without removing the alert.
//	@ID				ackNotificationAlert
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationAckReq	true	"Acknowledge parameters"
//	@Success		200		{object}	SuccessResp[NotificationAlertResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid parameters"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		404		{object}	basehttp.Response	"Alert not found"
//	@Failure		default	{object}	basehttp.Response	"Update failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/alerts/ack [post]
func (s *Service) handleAckNotificationAlert(c *gin.Context) {
	var req NotificationAckReq
	if !readConfigJSON(c, &req) {
		return
	}
	acknowledged := true
	if req.Acknowledged != nil {
		acknowledged = *req.Acknowledged
	}
	updated, err := s.notifications.Ack(c.Request.Context(), req.DedupKey, acknowledged, req.SeenOccurredAt)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, notificationAlertResp(updated))
}

// handleAckAllNotificationAlerts acknowledges all currently unacknowledged operational alerts.
//
//	@Summary		Acknowledge all active operational alerts
//	@Description	Administrator only. Marks every currently unacknowledged operational alert as acknowledged.
//	@ID				ackAllNotificationAlerts
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[NotificationAckAllResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Update failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/alerts/ack-all [post]
func (s *Service) handleAckAllNotificationAlerts(c *gin.Context) {
	count, err := s.notifications.AckAll(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, NotificationAckAllResp{AcknowledgedCount: int(count)})
}

// handleClearNotificationAlert clears an event-based operational alert.
//
//	@Summary		Clear an operational alert
//	@Description	Administrator only. Clears outbox_failed, automation_failures (recording watermark), or webhook_drop (acknowledging drop windows). Rejects ongoing channel_offline alerts.
//	@ID				clearNotificationAlert
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NotificationClearReq	true	"Clear parameters"
//	@Success		200		{object}	SuccessResp[NotificationClearResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid or non-clearable alert"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		404		{object}	basehttp.Response	"Alert not found"
//	@Failure		default	{object}	basehttp.Response	"Delete failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/notifications/alerts/clear [post]
func (s *Service) handleClearNotificationAlert(c *gin.Context) {
	var req NotificationClearReq
	if !readConfigJSON(c, &req) {
		return
	}
	cleared, err := s.notifications.Clear(c.Request.Context(), req.DedupKey)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, NotificationClearResp{Cleared: cleared})
}

// handleListNotificationDeliveries returns bounded recent built-in Desktop and IM delivery receipts.
//
//	@Summary		List recent notification deliveries
//	@Description	Administrator only. Lists recent Desktop and IM delivery receipts newest-first (default 50, max 200) with cursor pagination via beforeID.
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
