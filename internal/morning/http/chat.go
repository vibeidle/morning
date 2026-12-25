package http

import (
	"context"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChatService provides morning chat sessions and interactive execution; the domain validates the currently valid identity.
type ChatService interface {
	CancelQuestion(context.Context, string, string, base.AgentEntryID) (model.ChatQuestion, error)
	Questions(context.Context, string, string) ([]model.ChatQuestion, error)
	Answer(context.Context, string, string, base.AgentEntryID, []model.QuestionAnswer) (model.ChatQuestion, error)
	ResumeQuestion(context.Context, string, string, base.AgentEntryID) (model.ChatQuestion, error)
	Approvals(context.Context, string, string) ([]model.ChatApproval, error)
	DecideApproval(context.Context, string, string, base.AgentEntryID, model.ChatApprovalDecisionInput) (model.ChatApproval, error)
	ResumeApproval(context.Context, string, string, base.AgentEntryID) (model.ChatApproval, error)
	Config(context.Context) (model.ChatConfig, error)
	UpdateConfig(context.Context, string, model.ChatChanges) (model.ChatConfig, error)
	UpdateSession(context.Context, string, string, model.ChatSessionUpdate) (model.ChatSession, error)
	DeleteSession(context.Context, string, string) error
	CreateSession(context.Context, string, string, ...model.ChatSessionUpdate) (model.ChatSession, error)
	ListSessions(context.Context, string, string, string, string, bool, int) (model.ChatSessionPage, error)
	Session(context.Context, string) (model.ChatSession, error)
	Messages(context.Context, model.MessageQuery) (model.ChatMessagePage, error)
	Message(context.Context, string, string) (model.ChatMessage, error)
	Submessages(context.Context, model.SubmessageQuery) (model.SubmessagePage, error)
	Submessage(context.Context, string, string, string) (model.Submessage, error)
	Start(context.Context, string, model.SessionRef, model.OutboxContentItem, func(model.ChatEvent), ...model.ChatStartOption) (model.ChatExecution, error)
	Wait(context.Context, base.AgentSessionID, base.AgentEntryID) error
	CancelSession(context.Context, string, model.SessionRef) (bool, error)
}

func (s *Service) requireChat(c *gin.Context) {
	if s.chat == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

// handleChatConfig gets the current default Chat configuration.
//
//	@Summary		Get morning chat configuration
//
//	@Description	Administrator only. Return the instance defaults for subsequent built-in Chat turns. Changes to these defaults do not affect a turn already in progress.
//
//	@ID				getChatConfig
//	@Tags			Morning chat
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChatConfigResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid configuration"
//	@Failure		404		{object}	basehttp.Response	"Configured resource not found"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/config [get]
func (s *Service) handleChatConfig(c *gin.Context) {
	cfg, err := s.chat.Config(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatConfigResp(cfg))
}

// handleUpdateChatConfig partially updates Chat configuration.
//
//	@Summary		Update morning chat configuration
//
//	@Description	Administrator only. Update the instance defaults for subsequent built-in Chat turns. Omitted fields are preserved; null is rejected, arrays replace in full, and zero values restore default budgets. A turn already in progress keeps its configuration.
//
//	@ID				updateChatConfig
//	@Tags			Morning chat
//	@Accept			json
//	@Produce		json
//	@Param			body	body		UpdateChatConfigReq	true	"Partial top-level update"
//	@Success		200		{object}	SuccessResp[ChatConfigResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid configuration"
//	@Failure		404		{object}	basehttp.Response	"Configured resource not found"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Update failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/config [put]
func (s *Service) handleUpdateChatConfig(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var req UpdateChatConfigReq
	if !readConfigJSON(c, &req) {
		return
	}
	cfg, err := s.chat.UpdateConfig(c.Request.Context(), u.Subject, req.changes())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatConfigResp(cfg))
}

func (s *Service) initChatRouter(r *gin.RouterGroup) {
	r.POST("/messages", s.handleChatSend)
	r.GET("/sessions/:sessionID/questions", s.requestTimeout, s.handleChatQuestions)
	r.POST("/sessions/:sessionID/questions/:questionID/answer", s.requestTimeout, s.handleAnswerQuestion)
	r.POST("/sessions/:sessionID/questions/:questionID/resume", s.requestTimeout, s.handleResumeQuestion)
	r.GET("/sessions/:sessionID/approvals", s.requestTimeout, s.handleChatApprovals)
	r.POST("/sessions/:sessionID/approvals/:entryID", s.handleDecideChatApproval)
	r.POST("/sessions/:sessionID/approvals/:entryID/resume", s.requestTimeout, s.handleResumeChatApproval)
	r.GET("/config", s.requestTimeout, s.handleChatConfig)
	r.PUT("/config", s.requestTimeout, s.handleUpdateChatConfig)
	r.GET("/sessions", s.requestTimeout, s.handleChatSessions)
	r.POST("/sessions", s.requestTimeout, s.handleCreateChatSession)
	r.GET("/sessions/:sessionID", s.requestTimeout, s.handleChatSession)
	r.PUT("/sessions/:sessionID", s.requestTimeout, s.handleUpdateChatSession)
	r.DELETE("/sessions/:sessionID", s.requestTimeout, s.handleDeleteChatSession)
	r.POST("/sessions/:sessionID/cancel", s.handleChatCancel)
	r.GET("/sessions/:sessionID/messages", s.requestTimeout, s.handleChatMessages)
	r.GET("/sessions/:sessionID/messages/:messageID", s.requestTimeout, s.handleChatMessage)
	r.GET("/sessions/:sessionID/messages/:messageID/submessages", s.requestTimeout, s.handleChatSubmessages)
	r.GET("/sessions/:sessionID/messages/:messageID/submessages/:submessageID", s.requestTimeout, s.handleChatSubmessage)
}

// handleChatSend sends a morning chat message.
//
//	@Summary		Send a morning chat message
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity. Accept one content item without mentions, reply targets or source options. Omitted sessionID creates a conversation. JSON returns after admission. stream=true emits sent first, followed by message, submessage and submessage.delta frames, then done; error describes failures. HTTP disconnect does not cancel execution; reread saved history without replay or automatic retry. Another principal or a finishing turn returns 409.
//
//	@Failure		409	{object}	basehttp.Response	"Conversation busy"
//
//	@ID				sendChatMessage
//	@Tags			Morning chat
//	@Produce		json
//	@Accept			json
//	@Param			body	body		ChatSendReq	true	"Operation request; at most 1 MiB; reject unknown fields and extra JSON values"
//	@Success		200		{object}	SuccessResp[ChatSendResp]
//	@Success		200		{object}	ChatStreamEvent	"stream=true: each SSE data frame"
//	@x-sse-schema	"#/components/schemas/http.ChatStreamEvent"
//	@Failure		400		{object}	basehttp.Response	"Invalid request"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		404		{object}	basehttp.Response	"Record not found"
//	@Failure		503		{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/messages [post]
func (s *Service) handleChatSend(c *gin.Context) {
	var request ChatSendReq
	if !readJSON(c, &request) {
		return
	}
	permissionMode := ""
	if request.PermissionMode != "" {
		mode, err := model.NormalizeChatPermissionMode(request.PermissionMode)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		permissionMode = mode
	}
	value, err := request.ContentItems()
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if len(value) != 1 || len(value[0].Mentions) > 0 || value[0].ReplyToMessageID != "" || request.SubsessionID != "" || request.AnchorMessageID != "" || len(request.Options) > 0 {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("morning chat accepts one message without source options"))
		return
	}
	s.sendChat(c, request.SessionID, value[0], request.Stream, permissionMode)
}

// handleChatSessions lists morning chat sessions.
//
//	@Summary		List morning chat sessions
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity. after and before are mutually exclusive; before=END reads the last page. limit defaults to 100 and is at most 500. Optional keyword matches name or preview content as a case-insensitive literal substring (at most 200 bytes). Optional botID filters sessions bound to that Bot; general=true restricts to global Morning sessions (mutually exclusive with botID). Each item reports running=true while a turn is active. Order by lastMessageTime descending and ID ascending.
//	@ID				listChatSessions
//	@Tags			Morning chat
//	@Produce		json
//	@Param			after	query		string	false	"Read after this opaque cursor"													maxlength(8192)
//	@Param			before	query		string	false	"Read before this cursor; END locates the last page"							maxlength(8192)
//	@Param			limit	query		int		false	"Page size"																		default(100)	minimum(1)	maximum(500)
//	@Param			keyword	query		string	false	"Case-insensitive literal substring filter over name and preview content"		maxlength(200)
//	@Param			botID	query		string	false	"Filter sessions bound to this Bot ID (mutually exclusive with general=true)"	maxlength(128)
//	@Param			general	query		bool	false	"When true, list only global Morning sessions without a bound Bot"
//	@Success		200		{object}	SuccessResp[ChatSessionsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		404		{object}	basehttp.Response	"Record not found"
//	@Failure		503		{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions [get]
func (s *Service) handleChatSessions(c *gin.Context) {
	var q ChatSessionsQuery
	if c.ShouldBindQuery(&q) != nil || q.Validate() != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	fetch := func(limit int) (model.ChatSessionPage, error) {
		return s.chat.ListSessions(c.Request.Context(), q.After, q.Before, q.Keyword, q.BotID, q.General, limit)
	}
	page, err := fetch(q.Limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	build := func() ChatSessionsResp {
		result := ChatSessionsResp{Items: []ChatSessionResp{}, Pagination: paginationResp(page.Pagination)}
		for _, row := range page.Items {
			result.Items = append(result.Items, chatSessionResp(row))
		}
		return result
	}
	result := build()
	if pageResponseSize(result) > model.MaxResponseBytes {
		keep := fitItemWindow(func(items []ChatSessionResp) any {
			return ChatSessionsResp{Items: items, Pagination: result.Pagination}
		}, result.Items, q.Before != "")
		if keep < 1 || keep >= len(result.Items) {
			basehttp.Fail(c, publicPageError())
			return
		}
		page, err = fetch(keep)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		result = build()
		if pageResponseSize(result) > model.MaxResponseBytes {
			basehttp.Fail(c, publicPageError())
			return
		}
	}
	basehttp.Success(c, result)
}

// handleCreateChatSession creates a morning chat session.
//
//	@Summary		Create a morning chat session
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity.
//	@ID				createChatSession
//	@Tags			Morning chat
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateChatSessionReq	true	"Operation request; at most 1 MiB; reject unknown fields and extra JSON values"
//	@Success		200		{object}	SuccessResp[ChatSessionResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		404		{object}	basehttp.Response	"Record not found"
//	@Failure		503		{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions [post]
func (s *Service) handleCreateChatSession(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var req CreateChatSessionReq
	if !readJSON(c, &req) {
		return
	}
	var opts []model.ChatSessionUpdate
	if req.BotID != "" || req.ModelID != "" || req.Reasoning != "" || req.FastMode {
		var u model.ChatSessionUpdate
		if req.BotID != "" {
			u.BotID = &req.BotID
		}
		if req.ModelID != "" {
			u.ModelID = &req.ModelID
		}
		if req.Reasoning != "" {
			u.Reasoning = &req.Reasoning
		}
		if req.FastMode {
			u.FastMode = &req.FastMode
		}
		opts = append(opts, u)
	}
	row, err := s.chat.CreateSession(c.Request.Context(), u.Subject, req.Name, opts...)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatSessionResp(row))
}

// handleChatSession gets a morning chat session.
//
//	@Summary		Get a morning chat session
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity. Reports running=true while a turn is active.
//	@ID				getChatSession
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Resource key; percent-encode as one path segment"
//	@Success		200			{object}	SuccessResp[ChatSessionResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid request"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Record not found"
//	@Failure		503			{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default		{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID} [get]
func (s *Service) handleChatSession(c *gin.Context) {
	id, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	row, err := s.chat.Session(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatSessionResp(row))
}

// handleDeleteChatSession deletes a morning chat session and its messages while retaining Agent execution records.
//
//	@Summary		Delete a morning chat session
//	@Description	Administrator only, including local socket clients. Cancels any active turn or pending questionnaire, then deletes the chat session, its messages, and its reply blocks in one transaction while preserving Agent session audit records and workspace files.
//	@ID				deleteChatSession
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Management Chat ID; percent-encode as one path segment"
//	@Success		200			{object}	basehttp.Response
//	@Failure		400			{object}	basehttp.Response	"Invalid request"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Record not found"
//	@Failure		503			{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default		{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID} [delete]
func (s *Service) handleDeleteChatSession(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	if err := s.chat.DeleteSession(c.Request.Context(), u.Subject, id); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleChatCancel cancels a morning chat turn.
//
//	@Summary		Cancel a morning chat turn
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity. Returns canceled=false when idle; completed tool effects are not rolled back. While awaiting input, only the original caller may cancel: write one {"status":"canceled"} result without waking the model. Read the questions endpoint for the existing terminal receipt; repeated cancellation writes nothing. Other administrators may supersede a question by sending a new message.
//
//	@Param			questionID	query	string	false	"Cancel only this questionnaire; a terminal card returns its existing receipt"
//
//	@ID				cancelChatSession
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Resource key; percent-encode as one path segment"
//	@Success		200			{object}	SuccessResp[ChatCancelResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid request"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Record not found"
//	@Failure		503			{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default		{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/cancel [post]
func (s *Service) handleChatCancel(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	if questionID := c.Query("questionID"); questionID != "" {
		q, err := s.chat.CancelQuestion(c.Request.Context(), u.Subject, id, base.AgentEntryID(questionID))
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		receipt := chatQuestionResp(q)
		basehttp.Success(c, ChatCancelResp{Canceled: q.Status == "canceled", Question: &receipt})
		return
	}
	canceled, err := s.chat.CancelSession(c.Request.Context(), u.Subject, model.SessionRef{SessionID: id})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, ChatCancelResp{Canceled: canceled})
}

// handleChatMessages lists morning chat messages.
//
//	@Summary		List morning chat messages
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity. after and before are mutually exclusive; before=END reads the last page. limit defaults to 100 and is at most 500. Order by time and ID ascending; default to the latest page. Time bounds are [start,end), accepting RFC3339 or local YYYY-MM-DD; unknown times are excluded by time bounds.
//	@ID				listChatMessages
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID		path		string	true	"Resource key; percent-encode as one path segment"
//	@Param			after			query		string	false	"Read after this opaque cursor"							maxlength(8192)
//	@Param			before			query		string	false	"Read before this cursor; END locates the last page"	maxlength(8192)
//	@Param			limit			query		int		false	"Page size"												default(100)	minimum(1)	maximum(500)
//	@Param			start			query		string	false	"Optional start filter"
//	@Param			end				query		string	false	"Optional end filter"
//	@Param			type			query		string	false	"Optional type filter"
//	@Param			keyword			query		string	false	"Optional keyword filter"
//	@Param			senderID		query		string	false	"Optional senderID filter"
//	@Param			subsessionID	query		string	false	"Optional subsessionID filter"
//	@Success		200				{object}	SuccessResp[ChatMessagesResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid request"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Administrator required"
//	@Failure		404				{object}	basehttp.Response	"Record not found"
//	@Failure		503				{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default			{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/messages [get]
func (s *Service) handleChatMessages(c *gin.Context) {
	id, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	var q MessageHistoryQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	query, err := q.ToQuery(id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	page, err := s.chat.Messages(c.Request.Context(), query)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	build := func() (ChatMessagesResp, error) {
		result := ChatMessagesResp{Items: []ChatMessageResp{}, Pagination: paginationResp(page.Pagination)}
		for _, row := range page.Items {
			v, err := chatMessageResp(row)
			if err != nil {
				return result, err
			}
			result.Items = append(result.Items, v)
		}
		return result, nil
	}
	result, err := build()
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if pageResponseSize(result) > model.MaxResponseBytes {
		keep := fitItemWindow(func(items []ChatMessageResp) any {
			return ChatMessagesResp{Items: items, Pagination: result.Pagination}
		}, result.Items, query.Before != "" || query.After == "" && query.Start == "")
		if keep < 1 || keep >= len(result.Items) {
			basehttp.Fail(c, publicPageError())
			return
		}
		query.Limit = keep
		page, err = s.chat.Messages(c.Request.Context(), query)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		result, err = build()
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		if pageResponseSize(result) > model.MaxResponseBytes {
			basehttp.Fail(c, publicPageError())
			return
		}
	}
	basehttp.Success(c, result)
}

// handleChatMessage gets a morning chat message.
//
//	@Summary		Get a morning chat message
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity.
//	@ID				getChatMessage
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Resource key; percent-encode as one path segment"
//	@Param			messageID	path		string	true	"Resource key; percent-encode as one path segment"
//	@Success		200			{object}	SuccessResp[ChatMessageResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid request"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Record not found"
//	@Failure		503			{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default		{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/messages/{messageID} [get]
func (s *Service) handleChatMessage(c *gin.Context) {
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	id, ok := sourceKey(c, "messageID")
	if !ok {
		return
	}
	row, err := s.chat.Message(c.Request.Context(), sessionID, id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result, err := chatMessageResp(row)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, result)
}

// handleChatSubmessages lists morning chat reply blocks.
//
//	@Summary		List morning chat reply blocks
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity. after and before are mutually exclusive; before=END reads the last page. limit defaults to 100 and is at most 500. Order by position ascending; cursors compare only position.
//	@ID				listChatSubmessages
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Resource key; percent-encode as one path segment"
//	@Param			messageID	path		string	true	"Resource key; percent-encode as one path segment"
//	@Param			after		query		string	false	"Read after this opaque cursor"							maxlength(8192)
//	@Param			before		query		string	false	"Read before this cursor; END locates the last page"	maxlength(8192)
//	@Param			limit		query		int		false	"Page size"												default(100)	minimum(1)	maximum(500)
//	@Success		200			{object}	SuccessResp[SubmessagesResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid request"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Record not found"
//	@Failure		503			{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default		{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages [get]
func (s *Service) handleChatSubmessages(c *gin.Context) {
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	id, ok := sourceKey(c, "messageID")
	if !ok {
		return
	}
	var q HistoryQuery
	if c.ShouldBindQuery(&q) != nil || q.Validate() != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	page, err := s.chat.Submessages(c.Request.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: id, After: q.After, Before: q.Before, Limit: q.Limit})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items, err := SubmessageResps(page.Items)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result := SubmessagesResp{Items: items, Pagination: paginationResp(page.Pagination)}
	if pageResponseSize(result) > model.MaxResponseBytes {
		keep := fitItemWindow(func(items []SubmessageResp) any {
			return SubmessagesResp{Items: items, Pagination: result.Pagination}
		}, items, q.Before != "")
		if keep < 1 || keep >= len(items) {
			basehttp.Fail(c, publicPageError())
			return
		}
		page, err = s.chat.Submessages(c.Request.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: id, After: q.After, Before: q.Before, Limit: keep})
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		items, err = SubmessageResps(page.Items)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		result = SubmessagesResp{Items: items, Pagination: paginationResp(page.Pagination)}
		if pageResponseSize(result) > model.MaxResponseBytes {
			basehttp.Fail(c, publicPageError())
			return
		}
	}
	basehttp.Success(c, result)
}

// handleChatSubmessage gets a morning chat reply block.
//
//	@Summary		Get a morning chat reply block
//	@Description	Administrator only, including local socket clients. Keys without administration permission receive 403. Records belong to morning chat and have no Channel identity.
//	@ID				getChatSubmessage
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID		path		string	true	"Resource key; percent-encode as one path segment"
//	@Param			messageID		path		string	true	"Resource key; percent-encode as one path segment"
//	@Param			submessageID	path		string	true	"Resource key; percent-encode as one path segment"
//	@Success		200				{object}	SuccessResp[SubmessageResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid request"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Administrator required"
//	@Failure		404				{object}	basehttp.Response	"Record not found"
//	@Failure		503				{object}	basehttp.Response	"Chat unavailable"
//	@Failure		default			{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/messages/{messageID}/submessages/{submessageID} [get]
func (s *Service) handleChatSubmessage(c *gin.Context) {
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	messageID, ok := sourceKey(c, "messageID")
	if !ok {
		return
	}
	id, ok := sourceKey(c, "submessageID")
	if !ok {
		return
	}
	row, err := s.chat.Submessage(c.Request.Context(), sessionID, messageID, id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result, err := NewSubmessageResp(row)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, result)
}
