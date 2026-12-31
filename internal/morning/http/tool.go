package http

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleChannelTools lists aggregate tool summaries.
//
//	@Summary		List Channel tools
//	@Description	Return only held tools, using read for read-only declarations and write for others; sort by ascending channelID and name, default 100 and maximum 500 items. Split q on whitespace; match each term case-insensitively in name, title, or description. Offline Channels fall back to their last persisted tool snapshot with online=false. When excludeStandard=true, standard protocol tools are omitted and only Channel extension tools are returned.
//	@ID				listChannelTools
//	@Tags			Channel
//	@Param			q				query	string	false	"AND match on keywords"
//	@Param			channelID		query	string	false	"Source ID equality filter"
//	@Param			excludeStandard	query	bool	false	"Exclude standard protocol tools and return only Channel extension tools"	default(false)
//	@Param			after			query	string	false	"Exclusive lower-bound cursor, mutually exclusive with before"				maxlength(8192)
//	@Param			before			query	string	false	"Exclusive upper-bound cursor; END reads the last page"						maxlength(8192)
//	@Param			limit			query	int		false	"Default 100, maximum 500"													default(100)	minimum(1)	maximum(500)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChannelToolsResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channeltools [get]
func (service *Service) handleChannelTools(ctx *gin.Context) {
	page, ok := parseListPage(ctx, func(key string) bool {
		channelID, name, found := strings.Cut(key, "\x00")
		return found && base.ChannelID(channelID).Validate() == nil && name != ""
	})
	if !ok {
		return
	}
	channelID := base.ChannelID(ctx.Query("channelID"))
	if channelID != "" && channelID.Validate() != nil {
		basehttp.Fail(ctx, errors.ErrInvalidArgument)
		return
	}
	excludeStandardFlag, ok := queryBool(ctx, "excludeStandard")
	if !ok {
		return
	}
	excludeStandard := excludeStandardFlag != nil && *excludeStandardFlag
	items, err := service.channels.SearchTools(ctx.Request.Context(), channelID, ctx.Query("q"))
	if err != nil {
		basehttp.Fail(ctx, err)
		return
	}
	readable := items[:0]
	for _, item := range items {
		if excludeStandard && channelclient.IsStandardTool(item.Name) {
			continue
		}
		if auth.FromContext(ctx.Request.Context()).CanCallTool(string(item.ChannelID), item.ReadOnly) {
			readable = append(readable, item)
		}
	}
	items = readable
	rows, pagination, err := readList(ctx, page, func(page model.Page) ([]model.ChannelTool, error) { return toolPage(items, page) }, toolPosition)
	if err != nil {
		basehttp.Fail(ctx, err)
		return
	}
	response := ChannelToolsResp{Items: []ChannelToolResp{}, Pagination: pagination}
	for _, item := range rows {
		response.Items = append(response.Items, ChannelToolResp{ChannelID: string(item.ChannelID), Name: item.Name, Title: item.Title, Description: item.Description, ReadOnly: item.ReadOnly, Stream: item.Stream, Online: item.Online})
	}
	basehttp.Success(ctx, response)
}

func toolPosition(tool model.ChannelTool) string { return string(tool.ChannelID) + "\x00" + tool.Name }

func toolPage(items []model.ChannelTool, page model.Page) ([]model.ChannelTool, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	start, end := 0, len(items)
	if page.After != "" {
		start, _ = slices.BinarySearchFunc(items, page.After, func(item model.ChannelTool, key string) int { return strings.Compare(toolPosition(item), key) })
		for start < end && toolPosition(items[start]) == page.After {
			start++
		}
	}
	if page.Before != "" {
		if page.Before != database.KeyPageEnd {
			end, _ = slices.BinarySearchFunc(items, page.Before, func(item model.ChannelTool, key string) int { return strings.Compare(toolPosition(item), key) })
		}
		start = max(0, end-limit)
	} else {
		end = min(end, start+limit)
	}
	return items[start:end], nil
}

// handleTools reads full declarations.
//
//	@Summary		List source tools
//	@Description	Return one Channel's full normalized declarations and online status; an invalid declaration clears the entire set and returns safe diagnostics through toolsError.
//	@ID				listChannelToolSpecs
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChannelToolSpecsResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/tools [get]
func (service *Service) handleChannelToolSpecs(ctx *gin.Context) {
	resource, ok := service.toolResource(ctx, "")
	if !ok {
		return
	}
	items, online, diagnostic, err := service.channels.Tools(ctx.Request.Context(), resource.ID)
	if err != nil {
		basehttp.Fail(ctx, err)
		return
	}
	response := ChannelToolSpecsResp{Items: []ChannelToolSpecResp{}, Online: online, ToolsError: diagnostic}
	for _, item := range items {
		if auth.FromContext(ctx.Request.Context()).CanCallTool(string(resource.ID), item.ReadOnly) {
			response.Items = append(response.Items, channelToolSpecResp(item))
		}
	}
	basehttp.Success(ctx, response)
}

// handleTool reads one full declaration.
//
//	@Summary		Get a source tool
//	@Description	Read one full cached declaration without executing the tool; missing entries return HTTP 404 with code channel.tool_not_found.
//	@ID				getChannelToolSpec
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel ID"
//	@Param			name		path	string	true	"Full tool name"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChannelToolSpecResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/tools/{name} [get]
func (service *Service) handleChannelToolSpec(ctx *gin.Context) {
	resource, ok := service.toolResource(ctx, "")
	if !ok {
		return
	}
	items, _, _, err := service.channels.Tools(ctx.Request.Context(), resource.ID)
	if err != nil {
		basehttp.Fail(ctx, err)
		return
	}
	for _, item := range items {
		if item.Name == ctx.Param("name") && auth.FromContext(ctx.Request.Context()).CanCallTool(string(resource.ID), item.ReadOnly) {
			basehttp.Success(ctx, channelToolSpecResp(item))
			return
		}
	}
	writeToolFailure(ctx, base.ErrToolNotFound, nil)
}

// handleCallTool executes an explicit JSON or SSE call.
//
//	@Summary		Call a source tool
//	@Description	Require read for read-only tools and write for other tools; execute once without automatic retries or writes to business data or outbox. Validate arguments against the declaration; stream:true is allowed only when declared supported. Non-read-only calls continue to a result or timeout and log it after client disconnect; message.send retains caller cancellation until it acquires its per-Channel send slot. Authorize the tool before dispatch; administrators retain source offline and unknown-tool errors for local Channels, while linked Channels return 403 common.permission_denied for tools not granted by the remote Channel. SSE buffers at most 64 frames; after a slow client disconnects, continue reading the actual result of non-read-only operations.
//	@ID				callChannelTool
//	@Tags			Channel
//	@Param			channelID	path	string		true	"morning Channel ID"
//	@Param			X-Call-ID	header	string		false	"Optional call_ UUIDv7 TypeID; invalid returns 400, existing returns 409; response headers return the actual value"
//	@Param			body		body	CallToolReq	true	"At most 1 MiB; reject unknown fields and extra JSON values; Accept is ignored"
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	SuccessResp[ChannelToolResultResp]
//	@Success		200	{object}	ChannelToolResultResp
//	@x-sse-schema	"#/components/schemas/http.ChannelToolResultResp"
//	@Header			200		{string}	X-Call-ID	"Actual call ID"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/call [post]
func (service *Service) handleCallTool(ctx *gin.Context) {
	callID, ok := callIDFrom(ctx)
	if !ok {
		return
	}
	var input CallToolReq
	if !readJSON(ctx, &input) {
		return
	}
	resource, ok := service.toolResource(ctx, input.Name)
	if !ok {
		return
	}
	principal := auth.FromContext(ctx.Request.Context())
	request := model.ToolInvocation{CallID: callID, ChannelID: resource.ID, Name: input.Name, Arguments: input.Arguments, Stream: input.Stream, Detach: true, CallerKind: principal.Kind, CallerID: principal.Subject}
	if principal.APIKeyID != "" {
		request.CallerKind, request.CallerID = "apikey", principal.APIKeyID
	}
	controller := http.NewResponseController(ctx.Writer)
	if !input.Stream {
		_ = controller.SetWriteDeadline(time.Now().Add(service.channels.ToolCallTimeout(resource.ID, input.Name) + 5*time.Second))
		result, err := service.channels.CallTool(ctx.Request.Context(), request, nil)
		_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err != nil {
			writeToolFailure(ctx, err, result)
			return
		}
		basehttp.Success(ctx, result)
		return
	}
	_ = controller.SetWriteDeadline(time.Now().Add(60*time.Second + 5*time.Second))
	callContext, cancel := context.WithCancel(ctx.Request.Context())
	defer cancel()
	frames := make(chan model.ToolFrame, 64)
	completed := make(chan toolCompletion, 1)
	var disconnected atomic.Bool
	defer disconnected.Store(true)
	go func() {
		result, err := service.channels.CallTool(callContext, request, func(frame model.ToolFrame) error {
			if disconnected.Load() {
				return nil
			}
			select {
			case frames <- frame:
			default:
				disconnected.Store(true)
				cancel()
			}
			return nil
		})
		completed <- toolCompletion{result: result, err: err}
	}()
	opened := false
	terminal := false
	sequence := 0
	write := func(frame model.ToolFrame) bool {
		if !opened {
			ctx.Header("Content-Type", "text/event-stream")
			ctx.Header("Cache-Control", "no-cache, no-transform")
			ctx.Header("X-Accel-Buffering", "no")
			opened = true
		}
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		var err error
		if frame.ID == 0 {
			_, err = fmt.Fprint(ctx.Writer, ": ping\n\n")
		} else {
			if strings.ContainsAny(frame.Event, "\r\n") {
				return false
			}
			data := jsontext.Value(bytes.Clone(frame.Data))
			if err = data.Compact(); err != nil {
				return false
			}
			sequence = frame.ID
			terminal = frame.Event == "done" || frame.Event == "error"
			_, err = fmt.Fprintf(ctx.Writer, "id: %d\nevent: %s\ndata: %s\n\n", frame.ID, frame.Event, data)
		}
		return err == nil && controller.Flush() == nil
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-callContext.Done():
			return
		case frame := <-frames:
			if !write(frame) {
				return
			}
		case <-ticker.C:
			if opened && !terminal && !write(model.ToolFrame{}) {
				return
			}
		case completion := <-completed:
			for len(frames) > 0 {
				if !write(<-frames) {
					return
				}
			}
			if completion.err != nil && !terminal {
				if !opened {
					writeToolFailure(ctx, completion.err, completion.result)
					return
				}
				report := errors.Describe(completion.err)
				data, _ := json.Marshal(basehttp.Response{
					Code:          report.Code,
					Message:       cmp.Or(report.Detail, report.Message),
					MessageParams: report.Params,
					Data:          completion.result,
				}, base.LocalTimes)
				write(model.ToolFrame{ID: sequence + 1, Event: "error", Data: data})
			}
			return
		}
	}
}

type toolCompletion struct {
	result jsontext.Value
	err    error
}

// callIDFrom reads optional X-Call-ID; generates it when absent and writes it to the response header.
func callIDFrom(ctx *gin.Context) (base.ToolCallID, bool) {
	values := ctx.Request.Header.Values("X-Call-ID")
	provided := len(values) > 0
	callID := base.ToolCallID(ctx.GetHeader("X-Call-ID"))
	if provided && (len(values) != 1 || callID.Validate() != nil) {
		basehttp.Fail(ctx, errors.ErrInvalidArgument.New("Invalid X-Call-ID."))
		return "", false
	}
	if !provided {
		callID = base.NewToolCallID()
	}
	ctx.Header("X-Call-ID", string(callID))
	return callID, true
}

func writeToolFailure(ctx *gin.Context, err error, result jsontext.Value) {
	if errors.Is(err, base.ErrToolNotFound) {
		basehttp.FailData(ctx, err, result)
		return
	}
	if len(result) > 0 {
		basehttp.FailData(ctx, err, result)
		return
	}
	if tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err); ok {
		if data := tagged.Data(); len(data) > 0 {
			basehttp.FailData(ctx, err, data)
			return
		}
	}
	basehttp.Fail(ctx, err)
}

// handleToolCalls reads sensitive call logs.
//
//	@Summary		List tool call logs
//	@Description	Administrator only. Sort by ascending ID, default 100 and maximum 500 items. start/end define a half-open call start-time range; arguments/result may be truncated, and original byte counts indicate truncation. Queries do not trigger cleanup.
//	@ID				listToolCalls
//	@Tags			Channel
//	@Param			channelID	query	string	false	"Source ID"
//	@Param			name		query	string	false	"Full tool name"
//	@Param			status		query	string	false	"running, succeeded, failed"
//	@Param			callerKind	query	string	false	"local_admin, apikey, internal, agent_run, direct_send, task, chat, mcp"
//	@Param			callerID	query	string	false	"Non-secret caller ID"
//	@Param			start		query	string	false	"Inclusive start, RFC3339"
//	@Param			end			query	string	false	"Exclusive end, RFC3339"
//	@Param			after		query	string	false	"Exclusive lower-bound cursor"							maxlength(8192)
//	@Param			before		query	string	false	"Exclusive upper-bound cursor; END reads the last page"	maxlength(8192)
//	@Param			limit		query	int		false	"Default 100, maximum 500"								default(100)	minimum(1)	maximum(500)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ToolCallsResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/toolcalls [get]
func (service *Service) handleToolCalls(ctx *gin.Context) {
	page, ok := parseListPage(ctx, func(key string) bool { return base.ToolCallID(key).Validate() == nil })
	if !ok {
		return
	}
	filter := model.ToolCallFilter{ChannelID: ctx.Query("channelID"), Name: ctx.Query("name"), Status: ctx.Query("status"), CallerKind: ctx.Query("callerKind"), CallerID: ctx.Query("callerID")}
	if filter.ChannelID != "" && base.ChannelID(filter.ChannelID).Validate() != nil || filter.Status != "" && filter.Status != "running" && filter.Status != "succeeded" && filter.Status != "failed" || filter.CallerKind != "" && filter.CallerKind != auth.LocalAdmin && filter.CallerKind != "apikey" && filter.CallerKind != "internal" && filter.CallerKind != "agent_run" && filter.CallerKind != "direct_send" && filter.CallerKind != "task" && filter.CallerKind != "chat" && filter.CallerKind != "mcp" {
		basehttp.Fail(ctx, errors.ErrInvalidArgument)
		return
	}
	for _, bound := range []struct {
		name  string
		value *time.Time
	}{{"start", &filter.Start}, {"end", &filter.End}} {
		if raw := ctx.Query(bound.name); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || parsed.UnixMilli() < 0 {
				basehttp.Fail(ctx, errors.ErrInvalidArgument.New("Invalid time range."))
				return
			}
			*bound.value = parsed
		}
	}
	if !filter.Start.IsZero() && !filter.End.IsZero() && !filter.Start.Before(filter.End) {
		basehttp.Fail(ctx, errors.ErrInvalidArgument)
		return
	}
	rows, pagination, err := readList(ctx, page, func(page model.Page) ([]model.ToolCall, error) {
		return service.channels.ToolCalls(ctx.Request.Context(), filter, page)
	}, func(row model.ToolCall) string { return string(row.ID) })
	if err != nil {
		basehttp.Fail(ctx, err)
		return
	}
	response := ToolCallsResp{Items: []ToolCallResp{}, Pagination: pagination}
	for _, row := range rows {
		response.Items = append(response.Items, toolCallResp(row))
	}
	basehttp.Success(ctx, response)
}

// handleToolCall reads one sensitive log record.
//
//	@Summary		Get a tool call log
//	@Description	Administrator only. Retention policies may delete logs, so 404 does not mean the call never occurred.
//	@ID				getToolCall
//	@Tags			Channel
//	@Param			callID	path	string	true	"call_ UUIDv7 TypeID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ToolCallResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/toolcalls/{callID} [get]
func (service *Service) handleToolCall(ctx *gin.Context) {
	callID := base.ToolCallID(ctx.Param("callID"))
	if err := callID.Validate(); err != nil {
		basehttp.Fail(ctx, err)
		return
	}
	row, err := service.channels.ToolCall(ctx.Request.Context(), callID)
	if err != nil {
		basehttp.Fail(ctx, err)
		return
	}
	basehttp.Success(ctx, toolCallResp(row))
}
