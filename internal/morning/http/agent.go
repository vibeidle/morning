package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"

	"github.com/gin-gonic/gin"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) initAgentRouter(api *gin.RouterGroup) {
	r := api.Group("/agentsessions", s.requireAgentSessions)
	r.GET("", s.handleAgentSessions)
	r.GET("/:agentSessionID", s.handleAgentSession)
	r.GET("/:agentSessionID/entries", s.handleAgentEntries)
	api.GET("/agententries/:entryID", s.requireAgentSessions, s.handleAgentEntry)
}
func (s *Service) requireAgentSessions(c *gin.Context) {
	if s.agentSessions == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}
func agentPath(c *gin.Context) (AgentURI, bool) {
	var uri AgentURI
	if c.ShouldBindUri(&uri) != nil || base.AgentSessionID(uri.SessionID).Validate() != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return uri, false
	}
	return uri, true
}

// handleAgentSession returns the context identity.
//
//	@Summary		Get an Agent session
//	@Description	Administrator only the context identity, message cursors, and current summary location, without message bodies. A Session stores no permanent system prompt; each loop uses new configuration, and new executions are rejected while the same Session is active. The Chat send endpoint returns agentSessionID; this endpoint does not create sessions.
//	@ID				getAgentSession
//	@Tags			Agent session
//	@Produce		json
//	@Param			agentSessionID	path		string	true	"Agent session TypeID"
//	@Success		200				{object}	SuccessResp[AgentSessionResp]
//
//	@Failure		400				{object}	basehttp.Response	"Invalid parameter or TypeID"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404				{object}	basehttp.Response	"Session or message not found"
//
//	@Failure		default			{object}	basehttp.Response	"Invalid identity or read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/agentsessions/{agentSessionID} [get]
func (s *Service) handleAgentSession(c *gin.Context) {
	uri, ok := agentPath(c)
	if !ok {
		return
	}
	row, err := s.agentSessions.AgentSession(c.Request.Context(), base.AgentSessionID(uri.SessionID))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, AgentSessionResp{ID: string(row.ID), LastSeq: row.LastSeq, CompactionID: string(row.CompactionID), CreatedAt: row.CreatedAt.Local(), UpdatedAt: row.UpdatedAt.Local()})
}

// entryResp assembles one record; when contents is non-nil, use the prefetched batch bodies for the main body to avoid per-item list queries.
func (s *Service) entryResp(ctx context.Context, row agentmodel.Entry, detail bool, contents map[base.TraceContentID]trace.Content) (AgentEntryResp, error) {
	v := AgentEntryResp{ID: string(row.ID), SessionID: string(row.SessionID), Seq: row.Seq, InputEntryID: string(row.InputEntryID), Kind: row.Kind, Role: row.Role, Source: row.Source, Status: row.Status, Error: row.Error, ModelID: row.ModelID, ProviderID: row.ProviderID, ReportedModel: row.ReportedModel, ForwardID: row.ForwardID, ProviderRequestID: row.ProviderRequestID, Metadata: row.Metadata.Bytes(), ToolID: row.ToolID, AssistantEntryID: string(row.AssistantEntryID), ProviderCallID: row.ProviderCallID, StartedAt: row.StartedAt.Local(), FinishedAt: row.FinishedAt.Local()}
	if detail && !row.Hooks.IsSQLNull() {
		hooks, err := row.Hooks.Decode[[]agentmodel.HookRecord]()
		if err != nil {
			return v, err
		}
		for _, hook := range hooks {
			v.Hooks = append(v.Hooks, AgentHookResp{Package: hook.Package, Point: hook.Point, Step: hook.Step, Decision: hook.Decision, Ms: hook.Ms})
		}
	}
	if !row.Execution.IsSQLNull() {
		x, err := row.Execution.Decode[agentmodel.Execution]()
		if err != nil {
			return v, err
		}
		ids := make([]string, len(x.OutputEntryIDs))
		for i, id := range x.OutputEntryIDs {
			ids[i] = string(id)
		}
		v.Execution = &AgentExecutionResp{Config: x.Config, Status: x.Status, Error: x.Error, StartedAt: x.StartedAt.Local(), FinishedAt: x.FinishedAt.Local(), OutputEntryIDs: ids, Limitations: x.Limitations}
	}
	if !row.Compaction.IsSQLNull() {
		x, err := row.Compaction.Decode[agentmodel.Compaction]()
		if err != nil {
			return v, err
		}
		ids := make([]string, len(x.PinnedEntryIDs))
		for i, id := range x.PinnedEntryIDs {
			ids[i] = string(id)
		}
		v.Compaction = &AgentCompactionResp{PinnedEntryIDs: ids, CoveredThroughSeq: x.CoveredThroughSeq, TokensBefore: x.TokensBefore, TokensAfter: x.TokensAfter}
	}
	if !row.Usage.IsSQLNull() {
		usage, err := row.Usage.Decode[llm.Usage]()
		if err != nil {
			return v, err
		}
		v.Usage = &AgentUsageResp{Input: usage.Input, Output: usage.Output, CacheRead: usage.CacheRead, CacheWrite: usage.CacheWrite, Reasoning: usage.Reasoning, Total: usage.Total}
	}
	if row.ContentID != "" {
		var c trace.Content
		var err error
		if contents != nil {
			var found bool
			if c, found = contents[row.ContentID]; !found {
				return v, errors.ErrNotFound
			}
		} else if c, err = s.agentSessions.AgentContent(ctx, row.SessionID, row.ContentID); err != nil {
			return v, err
		}
		if c.Format == "text" {
			v.Summary = c.Data
		} else if v.Content, err = agentMessagesResp(c.Data); err != nil {
			return v, err
		}
	}
	if detail && row.RequestContentID != "" {
		c, err := s.agentSessions.AgentContent(ctx, row.SessionID, row.RequestContentID)
		if err != nil {
			return v, err
		}
		if row.Role == "assistant" || row.Kind == "compaction" {
			var snap agentmodel.RequestSnapshot
			if err := json.Unmarshal([]byte(c.Data), &snap); err != nil {
				return v, err
			}
			for _, media := range snap.Media {
				v.Media = append(v.Media, AgentMediaResp{URL: media.Ref.Media.URL, ChannelID: string(media.Ref.ChannelID), Type: media.Ref.Media.Type, Transport: media.Transport})
			}
			request := &AgentRequestResp{Parameters: snap.Parameters, Messages: []AgentMessageResp{}}
			for i, p := range snap.Inputs {
				if p.Truncated {
					request.Truncated = append(request.Truncated, i)
				}
				body, err := s.agentSessions.AgentContent(ctx, row.SessionID, p.ContentID)
				if err != nil {
					return v, err
				}
				m, err := llm.DecodeMessage([]byte(body.Data))
				if err != nil {
					return v, err
				}
				request.Messages = append(request.Messages, agentMessageResp(m))
			}
			v.Request = request
		} else {
			v.Invocation = jsontext.Value(c.Data)
		}
	}
	if detail && row.ModelContentID != "" {
		c, err := s.agentSessions.AgentContent(ctx, row.SessionID, row.ModelContentID)
		if err != nil {
			return v, err
		}
		if v.ModelContent, err = agentMessagesResp(c.Data); err != nil {
			return v, err
		}
	}
	return v, nil
}

// agentMessagesResp reads the saved message array without replay validation because failed model output may contain incomplete calls.
func agentMessagesResp(data string) ([]AgentMessageResp, error) {
	var messages []llm.Message
	if err := json.Unmarshal([]byte(data), &messages); err != nil {
		return nil, err
	}
	out := make([]AgentMessageResp, len(messages))
	for i, m := range messages {
		out[i] = agentMessageResp(m)
	}
	return out, nil
}

func agentMessageResp(m llm.Message) AgentMessageResp {
	v := AgentMessageResp{ToolKind: m.ToolKind, ToolTransport: m.ToolTransport, Role: m.Role, Parts: make([]AgentPartResp, len(m.Parts)), ToolCallID: m.ToolCallID, ToolName: m.ToolName, IsError: m.IsError}
	if m.Origin != nil {
		v.Origin = &AgentOriginResp{Protocol: m.Origin.Protocol, ProviderID: m.Origin.ProviderID, Model: m.Origin.Model}
	}
	for i, p := range m.Parts {
		part := AgentPartResp{Type: p.Type, Text: p.Text, Native: p.Native, Unread: p.Unread}
		if p.Media != nil {
			part.Media = &AgentMediaRefResp{URL: p.Media.Media.URL, ChannelID: string(p.Media.ChannelID), Type: p.Media.Media.Type, Name: p.Media.Media.Name, MIMEType: p.Media.Media.MIMEType}
		}
		if p.ToolCall != nil {
			part.ToolCall = &AgentToolCallResp{Kind: p.ToolCall.Kind, Input: p.ToolCall.Input, Transport: p.ToolCall.Transport, ID: p.ToolCall.ID, Name: p.ToolCall.Name, Arguments: p.ToolCall.Arguments}
		}
		v.Parts[i] = part
	}
	return v
}

// handleAgentEntries paginates the actual conversation.
//
//	@Summary		List Agent messages
//	@Description	Administrator only; paginate by ascending seq, default 100 and maximum 500 items; without a cursor, read the latest page. Return full message bodies and input execution receipts; inputEntryID can filter one loop. Read model request snapshots, media transfer modes, and transformed tool results through individual message details.
//
//	@Description	Administrator only. Sort messages by ascending seq; without a cursor, read the latest page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listAgentEntries
//	@Tags			Agent session
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Param			agentSessionID	path		string	true	"Agent session TypeID"
//	@Param			inputEntryID	query		string	false	"Initial input message ID"
//	@Success		200				{object}	SuccessResp[AgentEntriesResp]
//
//	@Failure		400				{object}	basehttp.Response	"Invalid parameter or TypeID"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404				{object}	basehttp.Response	"Session or message not found"
//
//	@Failure		default			{object}	basehttp.Response	"Invalid parameter or read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/agentsessions/{agentSessionID}/entries [get]
func (s *Service) handleAgentEntries(c *gin.Context) {
	uri, ok := agentPath(c)
	if !ok {
		return
	}
	var q AgentEntriesQuery
	if c.ShouldBindQuery(&q) != nil || q.InputEntryID != "" && base.AgentEntryID(q.InputEntryID).Validate() != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	if page.After == "" && page.Before == "" {
		page.Before = database.KeyPageEnd
	}
	rows, pagination, err := readList(c, page, func(p model.Page) ([]agentmodel.Entry, error) {
		var after, before int64
		var err error
		if p.After != "" {
			after, err = strconv.ParseInt(p.After, 10, 64)
			if err != nil || after < 1 {
				return nil, errors.ErrInvalidArgument
			}
		}
		if p.Before == database.KeyPageEnd {
			before = -1
		} else if p.Before != "" {
			before, err = strconv.ParseInt(p.Before, 10, 64)
			if err != nil || before < 1 {
				return nil, errors.ErrInvalidArgument
			}
		}
		return s.agentSessions.AgentEntries(c.Request.Context(), base.AgentSessionID(uri.SessionID), base.AgentEntryID(q.InputEntryID), after, before, p.Limit)
	}, func(v agentmodel.Entry) string { return strconv.FormatInt(v.Seq, 10) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := AgentEntriesResp{Items: []AgentEntryResp{}, Pagination: pagination}
	ids := make([]base.TraceContentID, 0, len(rows))
	for _, row := range rows {
		if row.ContentID != "" {
			ids = append(ids, row.ContentID)
		}
	}
	contents, err := s.agentSessions.AgentContents(c.Request.Context(), base.AgentSessionID(uri.SessionID), ids)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	for _, row := range rows {
		v, err := s.entryResp(c.Request.Context(), row, false, contents)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		out.Items = append(out.Items, v)
	}
	basehttp.Success(c, out)
}

// handleAgentEntry returns model request or tool execution details.
//
//	@Summary		Get Agent message details
//	@Description	Administrator only; locate the message by its global ID and include its Agent session in the response. Bodies contain protocol-independent messages and content blocks; raw provider items are audited only in native. An assistant message includes the actual model request (protocol parameters and ordered messages), normalized usage, and start/end times; a tool message includes invocation arguments, results, and the initiating message identity; the initial user message's execution describes the entire loop state. Initial input and tool details include lightweight hook records when present; the entry list does not expand them. Media retains stable references and url/base64/unread transfer modes without expanding binary content; compaction messages provide the summary and coverage boundaries in summary without deleting original messages.
//	@ID				getAgentEntry
//	@Tags			Agent session
//	@Produce		json
//	@Param			entryID	path		string	true	"Message TypeID"
//	@Success		200		{object}	SuccessResp[AgentEntryResp]
//
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter or TypeID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Session or message not found"
//
//	@Failure		default	{object}	basehttp.Response	"Record not found or read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/agententries/{entryID} [get]
func (s *Service) handleAgentEntry(c *gin.Context) {
	var uri AgentEntryURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	row, err := s.agentSessions.AgentEntry(c.Request.Context(), base.AgentEntryID(uri.EntryID))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	v, err := s.entryResp(c.Request.Context(), row, true, nil)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, v)
}

// handleAgentSessions paginates independent contexts.
//
//	@Summary		List Agent sessions
//	@Description	Administrator only; paginate by ascending TypeID, default 100 and maximum 500 items; return context metadata and query message bodies by session.
//
//	@Description	Administrator only. Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listAgentSessions
//	@Tags			Agent session
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Success		200		{object}	SuccessResp[AgentSessionsResp]
//
//	@Failure		400		{object}	basehttp.Response	"Invalid parameter or TypeID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//
//	@Failure		default	{object}	basehttp.Response	"Invalid parameter or read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/agentsessions [get]
func (s *Service) handleAgentSessions(c *gin.Context) {
	page, ok := listPage(c)
	if !ok {
		return
	}
	rows, pagination, err := readList(c, page, func(page model.Page) ([]agentmodel.Session, error) {
		return s.agentSessions.AgentSessions(c.Request.Context(), base.AgentSessionID(page.After), page.Before, page.Limit)
	}, func(v agentmodel.Session) string { return string(v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := AgentSessionsResp{Pagination: pagination, Items: []AgentSessionResp{}}
	for _, row := range rows {
		out.Items = append(out.Items, AgentSessionResp{ID: string(row.ID), LastSeq: row.LastSeq, CompactionID: string(row.CompactionID), CreatedAt: row.CreatedAt.Local(), UpdatedAt: row.UpdatedAt.Local()})
	}
	basehttp.Success(c, out)
}
