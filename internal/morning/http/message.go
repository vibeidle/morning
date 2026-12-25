package http

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleMessages queries source message history.
//
//	@Summary		List session messages
//	@Description	Read the Channel online, falling back to an existing backup when unreachable; pass source=backup to query the local backup directly even while online. Limit defaults to 100, maximum 500. Switching sources during pagination returns 409; clear the cursor and query again. Time ranges are [start,end), using RFC3339 or YYYY-MM-DD (local midnight of the service process); specifying a time range excludes records with unknown times. A nonempty keyword is supported only for backup reads (offline fallback or explicit source=backup); an online source without source=backup returns 400 invalid_argument without forwarding the request. Use the Channel's search tool for online text search. Results are not automatically stored or converted into real-time events.
//
//	@Description	Sort messages by ascending time and ID; without a cursor, default to the latest page, or the start of the range when start is specified. start/end only filter; cursors only locate. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listSourceMessages
//	@Tags			Channel
//	@Param			channelID		path	string	true	"morning Channel resource ID"
//	@Param			sessionID		path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			start			query	string	false	"RFC3339 or YYYY-MM-DD (local midnight of the service process), inclusive"
//	@Param			end				query	string	false	"RFC3339 or YYYY-MM-DD (local midnight of the service process), exclusive"
//
//	@Param			type			query	string	false	"Exact match on standard message category"
//	@Param			keyword			query	string	false	"Case-sensitive literal substring match on backup content (offline fallback or source=backup); online sources without source=backup return 400; use the Channel search tool"	maxlength(4096)
//	@Param			senderID		query	string	false	"Exact match on source sender ID"
//	@Param			subsessionID	query	string	false	"Subsession ID; omission reads only the main timeline"
//	@Param			source			query	string	false	"Read target; specify backup to query the local backup copy directly even while online"				Enums(backup)
//
//	@Param			after			query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before			query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit			query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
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
//	@Success		200	{object}	SuccessResp[MessagesResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID}/messages [get]
//
//	@Header			200	{string}	X-Morning-Source	"backup for offline reads; content may be incomplete; online queries omit this header"
func (s *Service) handleMessages(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	key, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	s.messageHistory(c, resource, key)
}

// failSource Preserve safe data defined for source contract violations, such as invalid_subsession_graph.
func failSource(c *gin.Context, err error) {
	if tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err); ok {
		basehttp.FailData(c, err, tagged.Data())
		return
	}
	basehttp.Fail(c, err)
}

// messageHistory parses message filters and converts date boundaries to source parameters with time zones.
func (s *Service) messageHistory(c *gin.Context, resource model.Channel, key string) {
	var query MessageHistoryQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid message history query."))
		return
	}
	request, err := query.ToQuery(key)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	value, err := s.channels.ListMessages(c.Request.Context(), resource.ID, request)
	if err != nil {
		failSource(c, err)
		return
	}
	reverse := request.Before != "" || request.After == "" && request.Start == ""
	build := func(items []MessageResp) MessagesResp {
		return MessagesResp{ChannelID: string(resource.ID), Items: items, Pagination: paginationResp(value.Pagination), Total: value.Total}
	}
	items, err := MessageResps(value.Items)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	response := build(items)
	if pageResponseSize(response) > model.MaxResponseBytes {
		keep := fitItemWindow(func(values []MessageResp) any { return build(values) }, items, reverse)
		if keep < 1 || keep >= len(items) {
			basehttp.Fail(c, publicPageError())
			return
		}
		request.Limit = keep
		if value, err = s.channels.ListMessages(c.Request.Context(), resource.ID, request); err != nil {
			failSource(c, err)
			return
		}
		if items, err = MessageResps(value.Items); err != nil {
			basehttp.Fail(c, err)
			return
		}
		response = build(items)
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

// handleMessage queries a source message.
//
//	@Summary		Get a session message
//	@Description	Query the Channel online; when unreachable, read an existing backup and mark X-Morning-Source: backup. Use the full Channel, session, and message ID scope; do not fall back on source 404 or business errors.
//	@ID				getSourceMessage
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			sessionID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			messageID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[MessageResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID} [get]
//
//	@Header			200	{string}	X-Morning-Source	"backup for offline reads; content may be incomplete; online queries omit this header"
func (s *Service) handleMessage(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	messageID, ok := sourceKey(c, "messageID")
	if !ok {
		return
	}
	value, err := s.channels.GetMessage(c.Request.Context(), resource.ID, sessionID, messageID)
	if err != nil {
		failSource(c, err)
		return
	}
	if value.FromBackup {
		c.Header("X-Morning-Source", "backup")
	}
	response, err := NewMessageResp(value)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, http.StatusOK, response)
}

// MessageContextQuery parses optional before/after context counts for handleMessageContext.
type MessageContextQuery struct {
	Before *int `form:"before"`
	After  *int `form:"after"`
}

// MessageContextResp returns a target message with its surrounding chronological window.
type MessageContextResp struct {
	Target       MessageResp   `json:"target" binding:"required"`
	Items        []MessageResp `json:"items" binding:"required"`
	BeforeCursor string        `json:"beforeCursor,omitempty"`
	AfterCursor  string        `json:"afterCursor,omitempty"`
	FromBackup   bool          `json:"fromBackup,omitempty"`
}

// handleMessageContext reads a target message together with its surrounding chronological context window.
//
//	@Summary		Get message context window
//	@Description	Read one target message and up to before/after surrounding messages in chronological order, falling back to local backups when offline.
//	@ID				getChannelMessageContext
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			sessionID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			messageID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			before		query	int		false	"Messages before target (0-50, default 15)"
//	@Param			after		query	int		false	"Messages after target (0-50, default 15)"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[MessageContextResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid parameters"
//	@Failure		401	{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404	{object}	basehttp.Response	"Message not found"
//	@Failure		503	{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context [get]
//	@Header			200	{string}	X-Morning-Source	"backup when any part of the context window came from local backup; omitted otherwise"
func (s *Service) handleMessageContext(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	messageID, ok := sourceKey(c, "messageID")
	if !ok {
		return
	}
	var query MessageContextQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("before and after must be integers."))
		return
	}
	before, after := 15, 15
	if query.Before != nil {
		before = *query.Before
	}
	if query.After != nil {
		after = *query.After
	}
	res, err := s.channels.GetMessageContext(c.Request.Context(), string(resource.ID), sessionID, messageID, before, after)
	if err != nil {
		failSource(c, err)
		return
	}
	if res.FromBackup {
		c.Header("X-Morning-Source", "backup")
	}
	targetResp, err := NewMessageResp(res.Target)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]MessageResp, 0, len(res.Items))
	for _, m := range res.Items {
		itemResp, err := NewMessageResp(m)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		items = append(items, itemResp)
	}
	basehttp.JSON(c, http.StatusOK, MessageContextResp{
		Target:       targetResp,
		Items:        items,
		BeforeCursor: res.BeforeCursor,
		AfterCursor:  res.AfterCursor,
		FromBackup:   res.FromBackup,
	})
}

// handleMessageEstimate returns day or hour message bucket estimates for a session timeline.
//
//	@Summary		Get session message estimate
//	@Description	Call the Channel's message.estimate tool when online and declared. Otherwise fall back to aggregating local backup.db buckets (marking fromBackup=true and X-Morning-Source: backup) when a backup exists, or return 200 with declared=false and an empty items list when neither estimate source is available.
//	@ID				getSessionMessageEstimate
//	@Tags			Channel
//	@Param			channelID		path	string	true	"morning Channel resource ID"
//	@Param			sessionID		path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			start			query	string	false	"RFC3339 or YYYY-MM-DD (local midnight), inclusive"
//	@Param			end				query	string	false	"RFC3339 or YYYY-MM-DD (local midnight), exclusive"
//	@Param			subsessionID	query	string	false	"Subsession ID; omission reads only the main timeline"
//	@Param			g				query	string	false	"Bucket granularity"	Enums(day,hour)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[MessageEstimateResp]
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID}/messages/estimate [get]
//	@Header			200	{string}	X-Morning-Source	"backup when aggregated from local backup.db; omitted otherwise"
func (s *Service) handleMessageEstimate(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	var query MessageEstimateQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid message estimate query."))
		return
	}
	request, err := query.ToQuery(sessionID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result, err := s.channels.EstimateSessionMessages(c.Request.Context(), resource.ID, request)
	if err != nil {
		failSource(c, err)
		return
	}
	if result.FromBackup {
		c.Header("X-Morning-Source", "backup")
	}
	basehttp.JSON(c, http.StatusOK, NewMessageEstimateResp(result))
}

// handleChannelMessages queries Channel message history for one source session.
//
//	@Summary		List Channel messages
//	@Description	Read the source online, falling back to an existing backup when unreachable; pass source=backup to query the local backup directly even while online, or return unavailable if no backup exists. Time ranges are [start,end), using RFC3339 or YYYY-MM-DD (local midnight of the service process); specifying a range excludes records with unknown times. limit defaults to 100, maximum 500; switching sources during pagination returns 409, requiring a fresh query without the cursor. A nonempty keyword is supported only for backup reads (offline fallback or explicit source=backup); an online source without source=backup returns 400 invalid_argument without forwarding the request. Use the Channel's search tool for online text search.
//
//	@Description	Sort messages by ascending time and ID; without a cursor, default to the latest page, or the start of the range when start is specified. start/end only filter; cursors only locate. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listChannelMessages
//	@Tags			Channel
//	@Param			channelID		path	string	true	"morning Channel ID"
//	@Param			sessionID		query	string	true	"Source session ID"
//	@Param			start			query	string	false	"RFC3339 or YYYY-MM-DD (local midnight of the service process), inclusive"
//	@Param			end				query	string	false	"RFC3339 or YYYY-MM-DD (local midnight of the service process), exclusive"
//
//	@Param			type			query	string	false	"Exact match on standard message category"
//	@Param			keyword			query	string	false	"Case-sensitive literal substring match on backup content (offline fallback or source=backup); online sources without source=backup return 400; use the Channel search tool"	maxlength(4096)
//	@Param			senderID		query	string	false	"Exact match on source sender ID"
//	@Param			subsessionID	query	string	false	"Subsession ID; omission reads only the main timeline"
//	@Param			source			query	string	false	"Read target; specify backup to query the local backup copy directly even while online"				Enums(backup)
//
//	@Param			after			query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before			query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit			query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Success		200		{object}	SuccessResp[MessagesResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/messages [get]
//
//	@Header			200	{string}	X-Morning-Source	"backup for offline reads; content may be incomplete; online queries omit this header"
func (s *Service) handleChannelMessages(c *gin.Context) {
	key := c.Query("sessionID")
	if !base.ValidKey(key) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("sessionID is required."))
		return
	}
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	s.messageHistory(c, resource, key)
}

// handleSend sends a message synchronously.
//
//	@Summary		Send a Channel message
//
//	@Description	External Channels call message.send once and return messages/data, without creating outbox work or automatically retrying; retain already sent messages on failure. When stream=true, external Channels forward sent, message, submessage, submessage.delta, done, and error SSE frames (input completes at sent; external Channel event:error payloads use basehttp.Response with semantic string code, message, and optional safe data), while built-in Chat streams use ChatStreamEvent. Channel write permission and a source sessionID are required.
//
//	@ID				sendMessage
//
//	@x-sse-schema	"#/components/schemas/http.ChatStreamEvent"
//
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			X-Call-ID	header	string	false	"Optional call_ UUIDv7 TypeID; invalid returns 400, existing returns 409; response headers return the actual value"
//	@Accept			json
//	@Param			body	body	SendReq	true	"Operation request; at most 1 MiB; reject unknown fields and extra JSON values"
//	@Produce		json
//	@Header			200		{string}	X-Call-ID					"Actual call ID"
//	@Failure		400		{object}	basehttp.Response			"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response			"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response			"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response			"Resource not found"
//	@Failure		409		{object}	basehttp.Response			"Binding conflict, sync baseline conflict, duplicate call ID, or Chat busy with another principal"
//	@Failure		503		{object}	basehttp.Response			"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response			"Business or storage failure; do not blindly retry writes"
//	@Success		200		{object}	ChatStreamEvent				"stream=true: built-in Chat SSE frames"
//	@Success		200		{object}	SuccessResp[SendDirectResp]	"stream=false: 200 returns messages/data (same shape as the sent frame); stream=true: built-in Chat returns ChatStreamEvent SSE, external Channels return sent/message/submessage/submessage.delta/done/error SSE frames with basehttp.Response JSON on event:error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/messages [post]
func (s *Service) handleSend(c *gin.Context) {
	resource, ok := s.toolResource(c, "message.send")
	if !ok {
		return
	}
	var request SendReq
	if !readJSON(c, &request) {
		return
	}
	value, err := request.ContentItems()
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	callID, ok := callIDFrom(c)
	if !ok {
		return
	}

	principal := auth.FromContext(c.Request.Context())
	callerKind, callerID := "direct_send", principal.Subject
	if principal.APIKeyID != "" {
		callerID = principal.APIKeyID
	}
	requestValue := model.DirectSend{CallID: callID, ChannelID: resource.ID, SessionID: request.SessionID, SubsessionID: request.SubsessionID, AnchorMessageID: request.AnchorMessageID, Contents: value, Options: request.Options, Stream: request.Stream, CallerKind: callerKind, CallerID: callerID}
	if request.Stream {
		s.streamSend(c, resource.ID, requestValue)
		return
	}
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Now().Add(s.channels.ToolCallTimeout(resource.ID, "message.send") + 5*time.Second))
	result, err := s.channels.SendMessage(c.Request.Context(), requestValue)
	_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
	response := sendDirectResp(result)
	if err != nil {
		if len(response.Messages) == 0 {
			if remote, ok := errors.AsType[interface {
				error
				Data() map[string]any
			}](err); ok {
				basehttp.FailData(c, err, remote.Data())
				return
			}
			basehttp.Fail(c, err)
			return
		}
		basehttp.FailData(c, err, response)
		return
	}
	basehttp.Success(c, response)
}

// handleSubsession gets a source subsession.
//
//	@Summary		Get a session subsession
//	@Description	Query the Channel online; offline, read the backup subsessions table and fall back to the anchor message's subsessions array if no record exists. The anchor may be in any subsession of the same root session; do not fall back on source 404 or business errors.
//	@ID				getSubsession
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			sessionID	path	string	true	"Resource key; percent-encode the source ID"
//	@Param			subID		path	string	true	"Resource key; percent-encode the subsession ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[SubsessionResp]
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID}/subsessions/{subID} [get]
//
//	@Header			200	{string}	X-Morning-Source	"backup for offline reads"
func (s *Service) handleSubsession(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	subsessionID, ok := sourceKey(c, "subID")
	if !ok {
		return
	}
	value, fromBackup, err := s.channels.GetSubsession(c.Request.Context(), resource.ID, sessionID, subsessionID)
	if err != nil {
		failSource(c, err)
		return
	}
	if fromBackup {
		c.Header("X-Morning-Source", "backup")
	}
	basehttp.JSON(c, http.StatusOK, SubsessionResp{ID: value.ID, SessionID: value.SessionID, AnchorMessageID: value.AnchorMessageID, Name: value.Name, ReplyCount: int(value.ReplyCount), LastReplyTime: value.LastReplyTime, Content: value.Content, Payload: value.Payload.Bytes()})
}

// handleSubmessages gets a message's content blocks on demand.
//
//	@Summary		List message submessages
//	@Description	Channels forward submessage.list when online and return 503 when offline (external submessages are not persisted and have no server fallback). Return ascending position order; without a cursor, read from the earliest item; before=END reads from the end. Cursors compare only position; after and before are mutually exclusive.
//	@ID				listSourceSubmessages
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Param			sessionID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			messageID	path	string	true	"Resource key; percent-encode the source ID as a complete path segment"
//	@Param			after		query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before		query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit		query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[SubmessagesResp]
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/submessages [get]
func (s *Service) handleSubmessages(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	messageID, ok := sourceKey(c, "messageID")
	if !ok {
		return
	}
	var query HistoryQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid submessage history query."))
		return
	}
	if err := query.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	page, err := s.channels.ListSubmessages(c.Request.Context(), resource.ID, model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, After: query.After, Before: query.Before, Limit: query.Limit})
	if err != nil {
		failSource(c, err)
		return
	}
	request := model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, After: query.After, Before: query.Before, Limit: query.Limit}
	fromEnd := request.Before != ""
	build := func(items []SubmessageResp) SubmessagesResp {
		return SubmessagesResp{Items: items, Pagination: paginationResp(page.Pagination)}
	}
	items, err := SubmessageResps(page.Items)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	response := build(items)
	if pageResponseSize(response) > model.MaxResponseBytes {
		keep := fitItemWindow(func(values []SubmessageResp) any { return build(values) }, items, fromEnd)
		if keep < 1 || keep >= len(items) {
			basehttp.Fail(c, publicPageError())
			return
		}
		request.Limit = keep
		if page, err = s.channels.ListSubmessages(c.Request.Context(), resource.ID, request); err != nil {
			failSource(c, err)
			return
		}
		if items, err = SubmessageResps(page.Items); err != nil {
			basehttp.Fail(c, err)
			return
		}
		response = build(items)
		if pageResponseSize(response) > model.MaxResponseBytes {
			basehttp.Fail(c, publicPageError())
			return
		}
	}
	basehttp.JSON(c, http.StatusOK, response)
}
