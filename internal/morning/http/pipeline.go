package http

import (
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) initPipelineRouter(api *gin.RouterGroup) {
	r := api.Group("", s.requirePipeline)
	r.GET("/webhooks", s.handleWebhooks)
	r.POST("/webhooks", s.handleCreateWebhook)
	r.POST("/webhooks/test", s.handleProbeWebhookURL)
	r.GET("/webhooks/:webhookID", s.handleWebhook)
	r.PUT("/webhooks/:webhookID", s.handleUpdateWebhook)
	r.DELETE("/webhooks/:webhookID", s.handleDeleteWebhook)
	r.GET("/webhooks/:webhookID/calls", s.handleWebhookCalls)
	r.POST("/webhooks/:webhookID/calls/:callID/redeliver", s.handleRedeliverWebhookCall)
	r.POST("/webhooks/:webhookID/test", s.handleTestWebhook)
	r.GET("/webhooks/:webhookID/drops", s.handleWebhookDrops)
	r.POST("/webhooks/:webhookID/drops/ack", s.handleAckWebhookDrops)
}

func (s *Service) requirePipeline(c *gin.Context) {
	if s.pipeline == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

func webhookPath(c *gin.Context) (base.WebhookID, bool) {
	var uri WebhookURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	id := base.WebhookID(uri.WebhookID)
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", false
	}
	return id, true
}

func webhookCallPath(c *gin.Context) (base.WebhookID, base.WebhookCallID, bool) {
	var uri WebhookCallURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", "", false
	}
	whID := base.WebhookID(uri.WebhookID)
	if err := whID.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", "", false
	}
	callID := base.WebhookCallID(uri.CallID)
	if err := callID.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", "", false
	}
	return whID, callID, true
}

func collectWebhookSessionRefs(rows []model.Webhook) []model.SessionRef {
	var refs []model.SessionRef
	for _, row := range rows {
		if row.Scope.IsSQLNull() || len(row.Scope.Bytes()) == 0 {
			continue
		}
		scope, err := row.Scope.Decode[model.WebhookScope]()
		if err != nil {
			continue
		}
		for _, r := range scope.Channels {
			for _, sid := range r.SessionIDs {
				if r.ChannelID != "" && sid != "" {
					refs = append(refs, model.SessionRef{ChannelID: r.ChannelID, SessionID: sid})
				}
			}
		}
	}
	return refs
}

func (s *Service) writeWebhook(c *gin.Context, row model.Webhook, err error) {
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	ctx := c.Request.Context()
	summaries, sumErr := s.pipeline.WebhookSummaries(ctx, []base.WebhookID{row.ID})
	if sumErr != nil {
		basehttp.Fail(c, sumErr)
		return
	}
	var sessionNames map[string]string
	if refs := collectWebhookSessionRefs([]model.Webhook{row}); len(refs) > 0 {
		names, nameErr := s.pipeline.ResolveSessionNames(ctx, refs)
		if nameErr != nil {
			basehttp.Fail(c, nameErr)
			return
		}
		sessionNames = names
	}
	value, err := webhookResp(row, summaries[row.ID], sessionNames)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, value)
}

func (s *Service) saveWebhookChanges(c *gin.Context, id base.WebhookID, changes model.WebhookChanges) {
	row, err := s.pipeline.SaveWebhook(c.Request.Context(), id, changes)
	s.writeWebhook(c, row, err)
}

// handleWebhooks lists webhooks.
//
//	@Summary		List webhooks
//	@Description	Administrator only; return all configurations by ID with 24h delivery summary and unacknowledged drop alerts.
//	@ID				listWebhooks
//	@Tags			Webhook
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WebhooksResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Resource is still running"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks [get]
func (s *Service) handleWebhooks(c *gin.Context) {
	rows, err := s.pipeline.Webhooks(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	ids := make([]base.WebhookID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	ctx := c.Request.Context()
	summaries, err := s.pipeline.WebhookSummaries(ctx, ids)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	var sessionNames map[string]string
	if refs := collectWebhookSessionRefs(rows); len(refs) > 0 {
		names, nameErr := s.pipeline.ResolveSessionNames(ctx, refs)
		if nameErr != nil {
			basehttp.Fail(c, nameErr)
			return
		}
		sessionNames = names
	}
	result := WebhooksResp{Items: []WebhookResp{}}
	for _, row := range rows {
		value, err := webhookResp(row, summaries[row.ID], sessionNames)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		result.Items = append(result.Items, value)
	}
	basehttp.Success(c, result)
}

// handleCreateWebhook creates a webhook.
//
//	@Summary		Create a webhook
//	@Description	Administrator only; enabled by default. Subscribes to exact names or Glob patterns with domain-scoped source filters and per-target isolated delivery workers.
//	@ID				createWebhook
//	@Tags			Webhook
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateWebhookReq	true	"Forwarding configuration"
//	@Success		200		{object}	SuccessResp[WebhookResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Resource is still running"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks [post]
func (s *Service) handleCreateWebhook(c *gin.Context) {
	var req CreateWebhookReq
	if !readConfigJSON(c, &req) {
		return
	}
	changes, err := webhookChangesFromInput(req.Name, req.URL, req.Secret, req.Scope, req.Events, req.Status, req.Metadata)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.saveWebhookChanges(c, "", changes)
}

// handleWebhook gets a webhook.
//
//	@Summary		Get a webhook
//	@Description	Administrator only; return current configuration with 24h summary and unacknowledged drop alerts.
//	@ID				getWebhook
//	@Tags			Webhook
//	@Produce		json
//	@Param			webhookID	path		string	true	"Short rule ID"
//	@Success		200			{object}	SuccessResp[WebhookResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource is still running"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID} [get]
func (s *Service) handleWebhook(c *gin.Context) {
	id, ok := webhookPath(c)
	if !ok {
		return
	}
	row, err := s.pipeline.Webhook(c.Request.Context(), id)
	s.writeWebhook(c, row, err)
}

// handleUpdateWebhook updates a webhook.
//
//	@Summary		Update a webhook
//	@Description	Administrator only; partial top-level updates preserve omitted fields and replace zero values; null is rejected.
//	@ID				updateWebhook
//	@Tags			Webhook
//	@Produce		json
//	@Accept			json
//	@Param			webhookID	path		string				true	"Short rule ID"
//	@Param			body		body		UpdateWebhookReq	true	"Fields to update"
//	@Success		200			{object}	SuccessResp[WebhookResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource is still running"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID} [put]
func (s *Service) handleUpdateWebhook(c *gin.Context) {
	id, ok := webhookPath(c)
	if !ok {
		return
	}
	var req UpdateWebhookReq
	if !readConfigJSON(c, &req) {
		return
	}
	changes, err := webhookChangesFromInput(req.Name, req.URL, req.Secret, req.Scope, req.Events, req.Status, req.Metadata)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.saveWebhookChanges(c, id, changes)
}

// handleDeleteWebhook deletes a webhook.
//
//	@Summary		Delete a webhook
//	@Description	Administrator only; physically delete configuration while retaining delivery and drop history.
//	@ID				deleteWebhook
//	@Tags			Webhook
//	@Produce		json
//	@Param			webhookID	path		string	true	"Short rule ID"
//	@Success		200			{object}	basehttp.Response
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource is still running"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID} [delete]
func (s *Service) handleDeleteWebhook(c *gin.Context) {
	id, ok := webhookPath(c)
	if !ok {
		return
	}
	if err := s.pipeline.DeleteWebhook(c.Request.Context(), id); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleWebhookCalls queries forwarding calls.
//
//	@Summary		List webhook calls
//	@Description	Administrator only; sort stably by ascending ID; retains up to 500 succeeded and 500 failed calls (<= 64 MiB, 7 days) per webhook.
//	@ID				listWebhookCalls
//	@Tags			Webhook
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//	@Param			status	query	string	false	"Filter by delivery status"																			Enums(succeeded, failed)
//	@Produce		json
//	@Param			webhookID	path		string	true	"Short rule ID"
//	@Success		200			{object}	SuccessResp[WebhookCallsResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Resource is still running"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID}/calls [get]
func (s *Service) handleWebhookCalls(c *gin.Context) {
	id, ok := webhookPath(c)
	if !ok {
		return
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	status := strings.TrimSpace(c.Query("status"))
	switch status {
	case "", "succeeded", "failed":
	default:
		basehttp.Fail(c, errors.ErrInvalidArgument.Newf("Unsupported webhook call status %q", status))
		return
	}
	rows, pagination, err := readList(c, page, func(page model.Page) ([]model.WebhookCall, error) {
		return s.pipeline.Calls(c.Request.Context(), id, status, base.WebhookCallID(page.After), page.Before, page.Limit)
	}, func(v model.WebhookCall) string { return string(v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result := WebhookCallsResp{Pagination: pagination, Items: []WebhookCallResp{}}
	for _, row := range rows {
		result.Items = append(result.Items, webhookCallResp(row))
	}
	basehttp.Success(c, result)
}

// handleTestWebhook sends a synchronous diagnostic webhook.test delivery.
//
//	@Summary		Send test webhook
//	@Description	Administrator only; sends a single webhook.test diagnostic event synchronously without automatic retries.
//	@ID				testWebhook
//	@Tags			Webhook
//	@Produce		json
//	@Param			webhookID	path		string	true	"Short rule ID"
//	@Success		200			{object}	SuccessResp[WebhookTestResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID}/test [post]
func (s *Service) handleTestWebhook(c *gin.Context) {
	id, ok := webhookPath(c)
	if !ok {
		return
	}
	call, err := s.pipeline.TestWebhook(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, WebhookTestResp{
		CallID:            string(call.ID),
		EventID:           call.EventID,
		Status:            call.Status,
		StatusCode:        call.StatusCode,
		DurationMs:        call.DurationMs,
		Error:             call.Error,
		ResponseBody:      call.ResponseBody,
		ResponseTruncated: call.ResponseTruncated,
	})
}

// handleProbeWebhookURL tests an unsaved or edited webhook URL synchronously without persisting a delivery call.
//
//	@Summary		Test unsaved webhook URL
//	@Description	Administrator only; sends a single signed webhook.test diagnostic event to the supplied URL without creating a webhook_calls row.
//	@ID				probeWebhookURL
//	@Tags			Webhook
//	@Accept			json
//	@Produce		json
//	@Param			body	body		WebhookProbeReq	true	"Target URL and optional secret or webhookID"
//	@Success		200		{object}	SuccessResp[WebhookProbeResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid URL, secret, or webhookID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator permission required"
//	@Failure		404		{object}	basehttp.Response	"Referenced webhook not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/test [post]
func (s *Service) handleProbeWebhookURL(c *gin.Context) {
	var req WebhookProbeReq
	if !readJSON(c, &req) {
		return
	}
	res, err := s.pipeline.ProbeWebhookURL(c.Request.Context(), req.URL, req.Secret, base.WebhookID(req.WebhookID))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, WebhookProbeResp{
		OK:         res.OK,
		StatusCode: res.StatusCode,
		LatencyMs:  res.LatencyMs,
		Error:      res.Error,
	})
}

// handleRedeliverWebhookCall manually redelivers a prior webhook call using the current URL/Secret and original event ID.
//
//	@Summary		Redeliver webhook call
//	@Description	Administrator only; resends a prior call synchronously with the original event_id (webhook-id) and incremented attempt_no. Returns 409 if the webhook is disabled or deleted.
//	@ID				redeliverWebhookCall
//	@Tags			Webhook
//	@Produce		json
//	@Param			webhookID	path		string	true	"Short rule ID"
//	@Param			callID		path		string	true	"Delivery call ID"
//	@Success		200			{object}	SuccessResp[WebhookCallResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		409			{object}	basehttp.Response	"Webhook is disabled or deleted"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID}/calls/{callID}/redeliver [post]
func (s *Service) handleRedeliverWebhookCall(c *gin.Context) {
	whID, callID, ok := webhookCallPath(c)
	if !ok {
		return
	}
	call, err := s.pipeline.RedeliverCall(c.Request.Context(), whID, callID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, webhookCallResp(call))
}

// handleWebhookDrops lists retained queue-overflow drop windows for a webhook.
//
//	@Summary		List webhook drops
//	@Description	Administrator only; returns retained queue-overflow drop windows ordered newest first.
//	@ID				listWebhookDrops
//	@Tags			Webhook
//	@Produce		json
//	@Param			webhookID	path		string	true	"Short rule ID"
//	@Success		200			{object}	SuccessResp[WebhookDropsResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID}/drops [get]
func (s *Service) handleWebhookDrops(c *gin.Context) {
	id, ok := webhookPath(c)
	if !ok {
		return
	}
	rows, err := s.pipeline.Drops(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]WebhookDropResp, 0, len(rows))
	for _, row := range rows {
		items = append(items, webhookDropResp(row))
	}
	basehttp.Success(c, WebhookDropsResp{Items: items})
}

// handleAckWebhookDrops marks unacknowledged drop windows up to until as handled (idempotent).
//
//	@Summary		Acknowledge webhook drops
//	@Description	Administrator only; marks unacknowledged drop windows with ended_at <= until as handled. Idempotent; subsequent drops start a new window.
//	@ID				ackWebhookDrops
//	@Tags			Webhook
//	@Accept			json
//	@Produce		json
//	@Param			webhookID	path		string				true	"Short rule ID"
//	@Param			body		body		AckWebhookDropsReq	true	"Acknowledge boundary"
//	@Success		200			{object}	SuccessResp[AckWebhookDropsResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		default		{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/webhooks/{webhookID}/drops/ack [post]
func (s *Service) handleAckWebhookDrops(c *gin.Context) {
	id, ok := webhookPath(c)
	if !ok {
		return
	}
	var req AckWebhookDropsReq
	if !readJSON(c, &req) {
		return
	}
	acked, err := s.pipeline.AckDrops(c.Request.Context(), id, req.Until)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, AckWebhookDropsResp{Acknowledged: acked})
}
