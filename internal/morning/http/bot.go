package http

import (
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func (s *Service) initBotRouter(api *gin.RouterGroup) {
	r := api.Group("/bots", s.requireBots)
	r.GET("", s.handleListBots)
	r.POST("", s.handleCreateBot)
	r.GET("/:botID", s.handleGetBot)
	r.PATCH("/:botID", s.handleUpdateBot)
	r.DELETE("/:botID", s.handleDeleteBot)
	r.POST("/:botID/disable", s.handleDisableBot)
	r.POST("/:botID/enable", s.handleEnableBot)
	r.POST("/:botID/detach", s.handleDetachBot)
}

func (s *Service) requireBots(c *gin.Context) {
	if s.bots == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

func botPath(c *gin.Context) (base.BotID, bool) {
	var uri BotURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	id := base.BotID(uri.BotID)
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", false
	}
	return id, true
}

// handleListBots lists Bots.
//
//	@Summary		List Bots
//	@Description	Administrator only. List configured Bots ordered by ascending ID, optionally filtered by enabled state.
//	@ID				listBots
//	@Tags			Automation
//	@Produce		json
//	@Param			enabled	query		bool	false	"Filter by enabled state"
//	@Success		200		{object}	SuccessResp[BotsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots [get]
func (s *Service) handleListBots(c *gin.Context) {
	var q BotQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	rows, err := s.bots.List(c.Request.Context(), q.Enabled)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	ids := make([]base.BotID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	counts, err := s.bots.AutomationCounts(c.Request.Context(), ids)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := BotsResp{Items: make([]BotResp, 0, len(rows))}
	for _, row := range rows {
		out.Items = append(out.Items, botResp(row, counts[row.ID]))
	}
	basehttp.Success(c, out)
}

// handleCreateBot creates a Bot.
//
//	@Summary		Create a Bot
//	@Description	Administrator only. Create a Bot with a server-generated immutable slug and optional initial SOUL document written via ifNoneMatch:*.
//	@ID				createBot
//	@Tags			Automation
//	@Accept			json
//	@Produce		json
//	@Param			body	body		CreateBotReq	true	"Bot configuration"
//	@Success		200		{object}	SuccessResp[BotResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted"
//	@Failure		404		{object}	basehttp.Response	"Referenced MCP server not found"
//	@Failure		409		{object}	basehttp.Response	"Slug allocation conflict"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots [post]
func (s *Service) handleCreateBot(c *gin.Context) {
	var req CreateBotReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.bots.Create(c.Request.Context(), req.changes())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, botResp(row, 0))
}

// handleGetBot gets a Bot.
//
//	@Summary		Get a Bot
//	@Description	Administrator only. Return the current Bot identity configuration and lifecycle state.
//	@ID				getBot
//	@Tags			Automation
//	@Produce		json
//	@Param			botID	path		string	true	"Bot TypeID (bot_ prefix)"
//	@Success		200		{object}	SuccessResp[BotResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted"
//	@Failure		404		{object}	basehttp.Response	"Bot not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots/{botID} [get]
func (s *Service) handleGetBot(c *gin.Context) {
	id, ok := botPath(c)
	if !ok {
		return
	}
	row, err := s.bots.Get(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	count, err := s.bots.AutomationCount(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, botResp(row, count))
}

// handleUpdateBot partially updates a Bot.
//
//	@Summary		Update a Bot
//	@Description	Administrator only. Partially update a Bot's identity configuration; omitted fields are preserved and slug is immutable.
//	@ID				updateBot
//	@Tags			Automation
//	@Accept			json
//	@Produce		json
//	@Param			botID	path		string			true	"Bot TypeID (bot_ prefix)"
//	@Param			body	body		UpdateBotReq	true	"Partial Bot configuration"
//	@Success		200		{object}	SuccessResp[BotResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted"
//	@Failure		404		{object}	basehttp.Response	"Bot not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots/{botID} [patch]
func (s *Service) handleUpdateBot(c *gin.Context) {
	id, ok := botPath(c)
	if !ok {
		return
	}
	var req UpdateBotReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.bots.Update(c.Request.Context(), id, req.changes())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	count, countErr := s.bots.AutomationCount(c.Request.Context(), id)
	if countErr != nil {
		xlog.WithError(zerolog.Ctx(c.Request.Context()).Warn().Str("botID", string(id)), countErr).Msg("Failed to read Bot automation count after update")
	}
	basehttp.Success(c, botResp(row, count))
}

// handleDeleteBot deletes an unreferenced Bot.
//
//	@Summary		Delete a Bot
//	@Description	Administrator only. Delete a Bot when no Automations or Chat sessions reference it; returns 409 with referencing IDs otherwise.
//	@ID				deleteBot
//	@Tags			Automation
//	@Produce		json
//	@Param			botID	path		string	true	"Bot TypeID (bot_ prefix)"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response						"Invalid input"
//	@Failure		401		{object}	basehttp.Response						"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response						"Operation not permitted"
//	@Failure		404		{object}	basehttp.Response						"Bot not found"
//	@Failure		409		{object}	FailureResp[BotReferenceConflictResp]	"Bot is still referenced by Automations or Chat sessions"
//	@Failure		default	{object}	basehttp.Response						"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots/{botID} [delete]
func (s *Service) handleDeleteBot(c *gin.Context) {
	id, ok := botPath(c)
	if !ok {
		return
	}
	if err := s.bots.Delete(c.Request.Context(), id); err != nil {
		if refErr, ok := errors.AsType[*model.BotReferenceConflictError](err); ok {
			basehttp.FailData(c, err, BotReferenceConflictResp{
				AutomationIDs:  refErr.References.AutomationIDs,
				ChatSessionIDs: refErr.References.ChatSessionIDs,
			})
			return
		}
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleDisableBot disables a Bot and cancels its pending and in-flight automatic work.
//
//	@Summary		Disable a Bot
//	@Description	Administrator only. Atomically disables the Bot, cancels queued runs, unstarted events, and automatic non-draft pending outbox targets while preserving drafts and manually approved sends, then cancels in-flight runs and debounce timers after commit.
//	@ID				disableBot
//	@Tags			Automation
//	@Produce		json
//	@Param			botID	path		string	true	"Bot TypeID (bot_ prefix)"
//	@Success		200		{object}	SuccessResp[BotDisableResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted"
//	@Failure		404		{object}	basehttp.Response	"Bot not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots/{botID}/disable [post]
func (s *Service) handleDisableBot(c *gin.Context) {
	id, ok := botPath(c)
	if !ok {
		return
	}
	summary, err := s.bots.Disable(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	count, countErr := s.bots.AutomationCount(c.Request.Context(), id)
	if countErr != nil {
		xlog.WithError(zerolog.Ctx(c.Request.Context()).Warn().Str("botID", string(id)), countErr).Msg("Failed to read Bot automation count after disable")
	}
	basehttp.Success(c, BotDisableResp{
		Bot:                    botResp(summary.Bot, count),
		CanceledRuns:           summary.CanceledRuns,
		CanceledQueuedRuns:     summary.CanceledQueuedRuns,
		CanceledEvents:         summary.CanceledEvents,
		CanceledOutboxTargets:  summary.CanceledOutboxTargets,
		CanceledPendingActions: summary.CanceledPendingActions,
		CanceledChatApprovals:  summary.CanceledChatApprovals,
	})
}

// handleEnableBot re-enables a Bot and reconciles expired schedules without catch-up runs.
//
//	@Summary		Enable a Bot
//	@Description	Administrator only. Re-enables the Bot, advances expired cron/interval schedules to the next future time, and disables once schedules that expired while disabled with an explicit scheduleError.
//	@ID				enableBot
//	@Tags			Automation
//	@Produce		json
//	@Param			botID	path		string	true	"Bot TypeID (bot_ prefix)"
//	@Success		200		{object}	SuccessResp[BotEnableResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted"
//	@Failure		404		{object}	basehttp.Response	"Bot not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots/{botID}/enable [post]
func (s *Service) handleEnableBot(c *gin.Context) {
	id, ok := botPath(c)
	if !ok {
		return
	}
	summary, err := s.bots.Enable(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	count, countErr := s.bots.AutomationCount(c.Request.Context(), id)
	if countErr != nil {
		xlog.WithError(zerolog.Ctx(c.Request.Context()).Warn().Str("botID", string(id)), countErr).Msg("Failed to read Bot automation count after enable")
	}
	basehttp.Success(c, BotEnableResp{
		Bot:                  botResp(summary.Bot, count),
		ExpiredOnceSchedules: summary.ExpiredOnceSchedules,
	})
}

// handleDetachBot detaches a plugin-owned Bot group into an editable user Bot and user Automations.
//
//	@Summary		Detach a plugin Bot group
//	@Description	Administrator only. Copies a plugin-owned Bot (writing its SOUL into /bots/<newSlug>/SOUL) together with all bound plugin rules into editable user resources in a single transaction, and disables the original plugin Bot. Rejects groups containing script rules with 409 plugin_group_has_script.
//	@ID				detachBot
//	@Tags			Automation
//	@Produce		json
//	@Param			botID	path		string	true	"Plugin-owned Bot TypeID (bot_ prefix)"
//	@Success		200		{object}	SuccessResp[BotDetachResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid Bot ID or Bot is not plugin-owned"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted"
//	@Failure		404		{object}	basehttp.Response	"Bot not found"
//	@Failure		409		{object}	basehttp.Response	"Plugin disabled/unapproved/loadError, group has script rules, or concurrent modification"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/bots/{botID}/detach [post]
func (s *Service) handleDetachBot(c *gin.Context) {
	if s.automations == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := botPath(c)
	if !ok {
		return
	}
	res, err := s.automations.DetachBot(c.Request.Context(), user.Subject, id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	autos := make([]AutomationResp, 0, len(res.Automations))
	for _, a := range res.Automations {
		ar, aErr := automationResp(a)
		if aErr != nil {
			basehttp.Fail(c, aErr)
			return
		}
		autos = append(autos, ar)
	}
	basehttp.Success(c, BotDetachResp{
		Bot:                      botResp(res.Bot, int64(len(autos))),
		Automations:              autos,
		ReferencingUserRuleCount: res.ReferencingUserRuleCount,
		ReferencingChatCount:     res.ReferencingChatCount,
		HasAgentRules:            res.HasAgentRules,
		PluginDependencies:       res.PluginDependencies,
	})
}
