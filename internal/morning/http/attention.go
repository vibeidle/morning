package http

import (
	"context"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// AttentionService provides the unified read-only pending-confirmation and attention projection.
type AttentionService interface {
	List(context.Context, string, model.AttentionQuery) (model.AttentionResult, error)
}

func (s *Service) initAttentionRouter(api *gin.RouterGroup) {
	api.GET("/attention", s.requestTimeout, s.requireAttention, s.handleAttention)
}

func (s *Service) requireAttention(c *gin.Context) {
	if s.attention == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

// handleAttention lists unified pending confirmations, alerts, and morning.db resolved history.
//
//	@Summary		List unified attention items
//	@Description	Administrator only. Projects pending Outbox drafts (outbox), background pending_actions plus Chat 4A tool approvals (action), Chat questions (question), uncertain/circuit-broken/expired alerts (attention), all pending buckets combined (all, capped at 500 with truncated=true), or single-DB morning.db keyset-paginated resolved history (resolved, where cursor applies).
//	@ID				listAttention
//	@Tags			Outbox
//	@Produce		json
//	@Param			bucket	query		string	false	"Bucket filter: all (default), outbox, action, question, attention, or resolved"	Enums(all, outbox, action, question, attention, resolved)
//	@Param			botID	query		string	false	"Optional Bot TypeID filter (bot_ prefix)"
//	@Param			q		query		string	false	"Optional case-insensitive literal substring filter (max 200 bytes)"
//	@Param			cursor	query		string	false	"Opaque cursor (effective only for bucket=resolved)"
//	@Param			limit	query		int		false	"Maximum items to return (default 50, max 500)"
//	@Success		200		{object}	SuccessResp[AttentionResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid bucket, botID, cursor, or query"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/attention [get]
func (s *Service) handleAttention(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var q AttentionQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	res, err := s.attention.List(c.Request.Context(), u.Subject, model.AttentionQuery{
		Bucket: q.Bucket,
		BotID:  q.BotID,
		Q:      q.Q,
		Cursor: q.Cursor,
		Limit:  q.Limit,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, attentionResp(res))
}
