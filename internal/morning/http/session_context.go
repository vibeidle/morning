package http

import (
	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleSessionContext returns a context bundle for external agents to pull.
//
//	@Summary		Get a session context bundle
//	@Description	Read-only recent source messages and Automation session accounting under Channel read permission. No model calls, Run creation or workspace writes. Messages are chronological, default 20 and maximum 200; after returns messages after the specified anchor. Offline sources fail without partial results.
//	@ID				getSessionContext
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			sessionID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			limit		query	int		false	"Maximum recent message count"	default(20)	minimum(1)	maximum(200)
//	@Param			after		query	string	false	"Read after this source message ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[SessionContextResp]
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/sessions/{channelID}/{sessionID}/context [get]
func (s *Service) handleSessionContext(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	var query SessionContextQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid session context query."))
		return
	}
	ctx := c.Request.Context()
	request := model.MessageQuery{SessionID: sessionID, Limit: query.Limit}
	if request.Limit == 0 {
		request.Limit = sessionContextDefaultMessages
	}
	items, err := s.channels.SessionContextMessages(ctx, resource.ID, request, query.After)
	if err != nil {
		failSource(c, err)
		return
	}
	messages, err := MessageResps(items)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	states, err := s.automations.SessionStates(ctx, resource.ID, sessionID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	response := SessionContextResp{ChannelID: string(resource.ID), SessionID: sessionID, Messages: messages, Automations: make([]SessionContextAutomationResp, 0, len(states))}
	for _, row := range states {
		response.Automations = append(response.Automations, sessionContextAutomationResp(row))
	}
	basehttp.JSON(c, 200, response)
}
