package http

import (
	"encoding/json/v2"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleSessions lists source sessions.
//
//	@Summary		List sessions
//	@Description	Read Channel sessions online, falling back to an existing backup when unreachable; append local backup progress. limit defaults to 100, maximum 500; sort by descending latest message time and ascending session ID. Switching sources during pagination returns 409; clear the cursor and query again. Queries do not publish historical events.
//
//	@Description	Sort by descending lastMessageTime and ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@Description	filter is one URL-encoded JSON object, validated against the source's session.list declaration and forwarded unchanged; omission equals {}. After decoding, allow at most 4096 bytes and container depth 4; duplicate object keys or repeated filter parameters return 400. A nonempty filter requires an online source; offline returns 503. An empty filter can still read backups and return X-Morning-Source: backup.
//
//	@Description	Discover session.list inputSchema.properties.filter through the Channel tools endpoint. Explicitly declared groupID/contactID keys match literal, case-sensitive associations before paging; both keys use AND. Undeclared association keys return 400, never an empty successful page. Keep the same filter when continuing a cursor; changing it returns 400.
//
//	@ID				listSourceSessions
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//
//	@Param			after		query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before		query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit		query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//	@Param			filter		query	string	false	"URL-encoded JSON filter object; omission equals an empty object"
//
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[SessionsResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions [get]
//
//	@Header			200	{string}	X-Morning-Source	"backup for offline reads; content may be incomplete; online queries omit this header"
func (s *Service) handleSessions(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	query, ok := sessionsQuery(c)
	if !ok {
		return
	}
	value, err := s.channels.ListSessions(c.Request.Context(), resource.ID, query.After, query.Before, query.Filter, query.Limit)
	if err != nil {
		failSource(c, err)
		return
	}
	fromEnd := query.Before != ""
	build := func(items []SessionResp) SessionsResp {
		return SessionsResp{ChannelID: string(resource.ID), Items: items, Pagination: paginationResp(value.Pagination), Total: value.Total}
	}
	response := build(SessionResps(value.Items))
	if pageResponseSize(response) > model.MaxResponseBytes {
		keep := fitItemWindow(func(values []SessionResp) any { return build(values) }, response.Items, fromEnd)
		if keep < 1 || keep >= len(response.Items) {
			basehttp.Fail(c, publicPageError())
			return
		}
		query.Limit = keep
		if value, err = s.channels.ListSessions(c.Request.Context(), resource.ID, query.After, query.Before, query.Filter, keep); err != nil {
			failSource(c, err)
			return
		}
		response = build(SessionResps(value.Items))
		if pageResponseSize(response) > model.MaxResponseBytes {
			basehttp.Fail(c, publicPageError())
			return
		}
	}
	if value.FromBackup {
		c.Header("X-Morning-Source", "backup")
	}
	basehttp.JSON(c, http.StatusOK, response)
}

// handleSearchSessions searches sessions within a single Channel across backup, L1 directory, and bounded online results.
//
//	@Summary		List matching Channel sessions
//	@Description	Lightweight single-channel session lookup merging local backup sessions, L1 directory contacts and groups (with remark and pinyin matching), and a bounded online first-page fallback when needed. Requires read permission on the target Channel.
//	@ID				searchSourceSessions
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			q			query	string	false	"Keyword matching session name, ID, remark, pinyin, or preview; empty returns recent sessions"	maxlength(4096)
//	@Param			limit		query	int		false	"Maximum number of items to return"																default(50)	minimum(1)	maximum(100)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[SessionSearchResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid query parameters"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/search [get]
func (s *Service) handleSearchSessions(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	limit := 50
	if rawLimit := c.Query("limit"); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 || parsed > 100 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be an integer between 1 and 100."))
			return
		}
		limit = parsed
	}
	q := c.Query("q")
	if len(q) > 4096 {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("q exceeds maximum length."))
		return
	}
	result, err := s.channels.SearchSessions(c.Request.Context(), resource.ID, q, limit)
	if err != nil {
		failSource(c, err)
		return
	}
	basehttp.JSON(c, http.StatusOK, NewSessionSearchResp(string(resource.ID), result))
}

// handleSourceSession queries a source session.
//
//	@Summary		Get a session
//	@Description	Query online by source session key, falling back to an existing backup when unreachable. Append the session's local backup progress; do not infer targets from names.
//	@ID				getSourceSession
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			sessionID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[SessionResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID} [get]
//
//	@Header			200	{string}	X-Morning-Source	"backup for offline reads; content may be incomplete; online queries omit this header"
func (s *Service) handleSourceSession(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	key, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	value, err := s.channels.GetSession(c.Request.Context(), resource.ID, key)
	if err != nil {
		failSource(c, err)
		return
	}
	if value.FromBackup {
		c.Header("X-Morning-Source", "backup")
	}
	basehttp.JSON(c, http.StatusOK, NewSessionResp(value))
}

// handleCancelSession cancels the session's current reply; returns canceled=false when nothing is running.
//
//	@Summary		Cancel a session reply
//	@Description	Requires permission to call session.cancel on the Channel. If nothing is running, return 200 with canceled=false rather than an error. Completed tool side effects are not rolled back.
//	@ID				cancelSourceSession
//	@Tags			Channel
//	@Produce		json
//	@Param			channelID	path		string	true	"morning Channel resource ID"
//	@Param			sessionID	path		string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Success		200			{object}	SuccessResp[SessionCancelResp]
//	@Failure		400			{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401			{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404			{object}	basehttp.Response	"Resource not found"
//	@Failure		503			{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default		{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID}/cancel [post]
func (s *Service) handleCancelSession(c *gin.Context) {
	resource, ok := s.toolResource(c, "session.cancel")
	if !ok {
		return
	}
	key, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}

	principal := auth.FromContext(c.Request.Context())
	callerKind, callerID := principal.Kind, principal.Subject
	if principal.APIKeyID != "" {
		callerKind, callerID = "apikey", principal.APIKeyID
	}
	arguments, err := json.Marshal(map[string]string{"sessionID": key})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	raw, err := s.channels.CallTool(c.Request.Context(), model.ToolInvocation{CallID: base.NewToolCallID(), ChannelID: resource.ID, Name: "session.cancel", Arguments: arguments, CallerKind: callerKind, CallerID: callerID}, nil)
	if err != nil {
		failSource(c, err)
		return
	}
	var canceled struct {
		Canceled bool `json:"canceled"`
	}
	if json.Unmarshal(raw, &canceled) != nil {
		basehttp.Fail(c, errors.ErrUpstream.New("Invalid Channel session.cancel result."))
		return
	}
	basehttp.Success(c, SessionCancelResp{Canceled: canceled.Canceled})
}
