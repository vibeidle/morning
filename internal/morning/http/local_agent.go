package http

import (
	"context"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// LocalAgentService owns persisted per-agent consent, source probing, and collector supervision.
type LocalAgentService interface {
	List(context.Context) ([]model.LocalAgentStatus, error)
	SetEnabled(context.Context, string, bool) (model.LocalAgentStatus, error)
	IsChannelDisabled(base.ChannelID) bool
}

// handleLocalAgents lists all supported local coding agents and their runtime supervision state.
//
//	@Summary		List local coding agents
//	@Description	Administrator only. Returns the supported manageable local coding agents (claude, codex, pi, agy) in fixed order with detected source paths, persisted enabled flags, allocated Channel IDs, and live supervision state. Reading this resource never creates agent directories or indexes history.
//	@ID				listLocalAgents
//	@Tags			Channel
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LocalAgentsResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"Local agent control unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/local-agents [get]
func (s *Service) handleLocalAgents(c *gin.Context) {
	if s.localAgents == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	items, err := s.localAgents.List(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := LocalAgentsResp{Items: make([]LocalAgentResp, 0, len(items))}
	for _, item := range items {
		resp.Items = append(resp.Items, newLocalAgentResp(item))
	}
	basehttp.Success(c, resp)
}

// handleUpdateLocalAgent enables or disables collection for one local coding agent.
//
//	@Summary		Update a local coding agent
//	@Description	Administrator only. Enables or stops the supervised collector process for one local coding agent (claude, codex, pi, or agy). Enabling allocates a dedicated Channel if absent, locks the shared local accountID on first enable, and starts a lower-priority supervised child under MORNING_HOME/agents/<agent>; re-enabling a failed child retries startup. Disabling stops only that agent's child and retains its Channel identity and index database on disk. Cookie writes require same-origin protection.
//	@ID				updateLocalAgent
//	@Tags			Channel
//	@Accept			json
//	@Param			agent	path	string			true	"Local coding agent key"	Enums(claude,codex,pi,agy)
//	@Param			body	body	LocalAgentReq	true	"Required enabled flag; reject null, unknown fields and extra JSON values; at most 1 MiB"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LocalAgentResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid agent key or request body"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		409		{object}	basehttp.Response	"Channel already connected elsewhere"
//	@Failure		503		{object}	basehttp.Response	"Local agent control unavailable or unsupported on this OS"
//	@Failure		default	{object}	basehttp.Response	"Storage or startup failure; read current state before retrying"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/local-agents/{agent} [put]
func (s *Service) handleUpdateLocalAgent(c *gin.Context) {
	var uri LocalAgentURI
	if err := c.ShouldBindUri(&uri); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy."))
		return
	}
	var request LocalAgentReq
	if !readJSON(c, &request) {
		return
	}
	if s.localAgents == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	state, err := s.localAgents.SetEnabled(c.Request.Context(), uri.Agent, *request.Enabled)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, newLocalAgentResp(state))
}
