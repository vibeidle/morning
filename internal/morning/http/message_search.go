package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleChannelMessageSearch searches messages within a single authorized Channel using Channel-first routing.
//
//	@Summary		Get Channel message search results
//	@Description	Search messages within one authorized Channel across all sessions or scoped by sessionID/subsessionID. Routes online Channels declaring message.search first, degrades to local backup.db when enabled (marking degradedFrom=live on auto fallback), forwards remote Channels to their owning peer, and discloses blind spots in coverage. Passing after locks the search mode and returns 409 Conflict if that mode is no longer available.
//	@ID				searchChannelMessages
//	@Tags			Channel
//	@Param			channelID		path	string	true	"morning Channel resource ID"
//	@Param			keyword			query	string	true	"Case-sensitive literal substring to search (1..4096 characters)"	minlength(1)	maxlength(4096)
//	@Param			sessionID		query	string	false	"Optional source session ID filter"
//	@Param			subsessionID	query	string	false	"Optional subsession ID filter (requires sessionID)"
//	@Param			senderID		query	string	false	"Optional exact source sender ID filter"
//	@Param			start			query	string	false	"Inclusive lower time bound in RFC3339 or YYYY-MM-DD format"
//	@Param			end				query	string	false	"Exclusive upper time bound in RFC3339 or YYYY-MM-DD format"
//	@Param			type			query	string	false	"Optional exact standard message type filter"
//	@Param			source			query	string	false	"Search source mode"										Enums(auto,live,backup)
//	@Param			after			query	string	false	"Opaque cursor returned in group pagination.afterCursor"	maxlength(8192)
//	@Param			limit			query	int		false	"Maximum number of items to return"							default(20)	minimum(1)	maximum(100)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[MessageSearchResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid query or cursor"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks Channel read permission"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		409		{object}	basehttp.Response	"Cursor source mode is no longer available"
//	@Failure		default	{object}	basehttp.Response	"Service or upstream failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/messages/search [get]
//	@Header			200	{string}	X-Morning-Source	"backup when served from local backup.db; omitted otherwise"
func (s *Service) handleChannelMessageSearch(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	var query ChannelMessageSearchQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid message search query."))
		return
	}
	request, err := query.ToQuery()
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result, err := s.channels.SearchChannelMessages(c.Request.Context(), resource.ID, request)
	if err != nil {
		failSource(c, err)
		return
	}
	resp, err := NewMessageSearchResp(result)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if len(result.Groups) == 1 && result.Groups[0].Mode == model.MessageSearchModeBackup || len(result.Coverage.BackupSearchedChannels) > 0 && len(result.Coverage.LiveSearchedChannels) == 0 {
		c.Header("X-Morning-Source", "backup")
	}
	basehttp.JSON(c, http.StatusOK, resp)
}

// handleSearchMessages executes Channel-first federated message search across authorized Channels.
//
//	@Summary		Search messages across Channels
//	@Description	Channel-first federated literal substring search across authorized Channels, grouped by Channel without cross-source score blending. Prioritizes online Channels declaring message.search, falls back to local backup.db (marking degradedFrom=live on auto fallback), forwards remote Channels to their owning peer, and discloses all unsearched Channels in coverage. Single-source pagination via cursor locks both channelID and mode, returning 409 Conflict if that mode is unavailable. Instance links are rejected with 403.
//	@ID				searchMessages
//	@Tags			Channel
//	@Accept			json
//	@Param			body	body	MessageSearchReq	true	"Federated message search request"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[MessageSearchResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid search parameters or cursor"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Permission denied or InstanceLink caller"
//	@Failure		404		{object}	basehttp.Response	"Requested Channel not found"
//	@Failure		409		{object}	basehttp.Response	"Cursor source mode is no longer available"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/messages/search [post]
func (s *Service) handleSearchMessages(c *gin.Context) {
	if p := auth.FromContext(c.Request.Context()); p != nil && p.Kind == auth.InstanceLink {
		basehttp.Fail(c, errors.ErrPermissionDenied.New("Instance links cannot query global message search."))
		return
	}
	var req MessageSearchReq
	if !readJSON(c, &req) {
		return
	}
	query, err := req.ToQuery()
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result, err := s.channels.SearchMessages(c.Request.Context(), query)
	if err != nil {
		failSource(c, err)
		return
	}
	resp, err := NewMessageSearchResp(result)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, resp)
}
