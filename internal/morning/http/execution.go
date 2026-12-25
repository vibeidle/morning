package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func runResp(v executionmodel.Run) RunResp {
	resp := RunResp{ID: string(v.ID), AutomationID: v.AutomationID, BotID: v.BotID, ChannelID: v.ChannelID, SessionID: v.SessionID, OriginKind: v.OriginKind, RunKind: v.RunKind, HasPrimaryReport: v.HasPrimaryReport, Status: v.Status, Stage: v.Stage, CompletedSteps: v.CompletedSteps, TotalSteps: v.TotalSteps, Error: v.Error, Title: v.Title, Summary: v.Summary, InsertedRows: v.InsertedRows, DeadlineAt: v.DeadlineAt.Local(), StartedAt: v.StartedAt.Local(), FinishedAt: v.FinishedAt.Local()}
	if !v.Config.IsSQLNull() {
		var cfg model.RunConfig
		if json.Unmarshal(v.Config.Bytes(), &cfg) == nil {
			resp.EventID = cfg.EventID
			resp.AgentLoopSessionID = string(cfg.AgentLoopSessionID)
			resp.ContinuesRunID = string(cfg.Origin.ContinuesRunID)
		}
	}
	return resp
}

func hydratedRunResp(v executionmodel.Run, botNames map[string]string, attentionCounts map[base.RunID]int64) RunResp {
	resp := runResp(v)
	if v.BotID != "" && len(botNames) > 0 {
		resp.BotName = botNames[v.BotID]
	}
	if len(attentionCounts) > 0 {
		resp.ProducedAttentionCount = attentionCounts[v.ID]
	}
	return resp
}
func stepRunResp(v executionmodel.StepRun) StepRunResp {
	return StepRunResp{Needs: []string(v.Needs), AgentSessions: []AgentInputResp{}, ID: string(v.ID), RunID: string(v.RunID), Name: v.Name, Status: v.Status, Error: v.Error, StartedAt: v.StartedAt.Local(), FinishedAt: v.FinishedAt.Local()}
}

func stepDetailResp(d model.StepDetail) StepRunResp {
	v := stepRunResp(d.Step)
	for _, input := range d.AgentInputs {
		v.AgentSessions = append(v.AgentSessions, AgentInputResp{
			SessionID:    string(input.SessionID),
			InputEntryID: string(input.InputEntryID),
			Status:       input.Status,
		})
	}
	v.Input = d.Input
	v.Output = d.Output
	return v
}

func paginationFromKeys(scope string, hasMoreBefore bool, beforeKey string, hasMoreAfter bool, afterKey string) (PaginationResp, error) {
	meta := PaginationResp{
		HasMoreBefore: hasMoreBefore,
		HasMoreAfter:  hasMoreAfter,
	}
	if hasMoreBefore {
		meta.BeforeCursor = keyCursor(scope, beforeKey)
	}
	if hasMoreAfter {
		meta.AfterCursor = keyCursor(scope, afterKey)
	}
	for _, cursor := range []*string{meta.BeforeCursor, meta.AfterCursor} {
		if cursor != nil && len(*cursor) > 8192 {
			return PaginationResp{}, errors.ErrResourceExhausted.New("List cursor exceeds size limit")
		}
	}
	return meta, nil
}
func (s *Service) initExecutionRouter(api *gin.RouterGroup) {
	r := api.Group("/runs", s.requireExecution)
	r.GET("", s.handleRuns)
	r.GET("/:runID", s.handleRun)
	r.GET("/:runID/trace", s.handleRunTrace)
	r.GET("/:runID/steps", s.handleSteps)
	api.GET("/stepruns/:stepID", s.requireExecution, s.handleStep)
	r.POST("/:runID/cancel", s.handleCancelRun)
	r.POST("/:runID/continue", s.handleContinueRun)
	r.DELETE("/:runID", s.handleDeleteRun)
}
func (s *Service) requireExecution(c *gin.Context) {
	if s.executions == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}
func runPath(c *gin.Context) (base.RunID, bool) {
	var uri RunURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	id := base.RunID(uri.RunID)
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", false
	}
	return id, true
}

// handleRuns lists Runs.
//
//	@Summary		List Runs
//	@Description	Administrator only. Lists load neither configuration nor bodies. status describes the whole execution; stage describes the processing phase, so completed may still mean partial. completedSteps/totalSteps indicate only current-stage progress, including failed work items.
//
//	@Description	Administrator only. Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listRuns
//	@Tags			Run
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before and cursor"								maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after and cursor; END locates the last page"	maxlength(8192)
//	@Param			cursor	query	string	false	"Opaque id DESC cursor for the Runs workbench list; mutually exclusive with after and before"					maxlength(256)
//	@Param			limit	query	int		false	"Maximum number of items to return"																				default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Param			view			query		string	false	"Workbench slice: reports, bots, or all (default)"	Enums(reports,bots,all)
//	@Param			botID			query		string	false	"Filter Runs by frozen admission Bot ID; empty means unrestricted"
//	@Param			botOnly			query		bool	false	"When true and botID is empty, return only Runs with a frozen Bot ID"
//	@Param			q				query		string	false	"Case-insensitive literal substring filter on search_text (supports arbitrary Chinese substrings, max 200 bytes)"
//	@Param			hideQuiet		query		bool	false	"When true, hide quiet succeeded runs without report, inserted rows, summary, or Outbox/pending_action outputs"
//	@Param			automationID	query		string	false	"Exact source Automation ID; empty means unrestricted"
//	@Param			originKind		query		string	false	"Comma-separated launch origins (api, chat, schedule, message, event); empty means unrestricted"
//	@Param			source			query		string	false	"Semantic launch group: automation, chat, or direct"	Enums(automation,chat,direct)
//	@Param			status			query		string	false	"Comma-separated admission or execution statuses (queued, claimed, running, succeeded, partial, failed, canceled, evicted, interrupted); empty means unrestricted"
//	@Success		200				{object}	SuccessResp[RunsResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid input or ID"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404				{object}	basehttp.Response	"Execution or record not found"
//	@Failure		409				{object}	basehttp.Response	"Operation not allowed in the current state"
//	@Failure		default			{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/runs [get]
func (s *Service) handleRuns(c *gin.Context) {
	var q RunListQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	cursor := strings.TrimSpace(q.Cursor)
	var page model.Page
	if cursor != "" {
		if c.Query("after") != "" || c.Query("before") != "" || c.Query("page") != "" || c.Query("pageSize") != "" {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("cursor is mutually exclusive with after/before"))
			return
		}
		if err := base.RunID(cursor).Validate(); err != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid run cursor"))
			return
		}
		var lq ListQuery
		if c.ShouldBindQuery(&lq) != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid limit"))
			return
		}
		page.Limit = lq.Limit
		if page.Limit == 0 {
			page.Limit = 100
		}
	} else {
		var ok bool
		page, ok = listPage(c)
		if !ok {
			return
		}
	}
	filter, view, ok := parseRunFilter(q)
	if !ok {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}

	res, err := s.executions.ListRuns(c.Request.Context(), model.RunListQuery{
		Filter: filter,
		View:   view,
		Cursor: base.RunID(cursor),
		After:  base.RunID(page.After),
		Before: page.Before,
		Limit:  page.Limit,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	pagination, err := paginationFromKeys(c.Request.URL.Path, res.HasMoreBefore, res.BeforeKey, res.HasMoreAfter, res.AfterKey)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := RunsResp{
		Pagination:               pagination,
		Items:                    make([]RunResp, 0, len(res.Items)),
		Queued:                   make([]RunResp, 0, len(res.Queued)),
		QueuedTotal:              res.QueuedTotal,
		Runs:                     make([]RunResp, 0, len(res.Runs)),
		RunsTotal:                res.RunsTotal,
		UnrecordedTerminals:      make([]RunResp, 0, len(res.UnrecordedTerminals)),
		UnrecordedTerminalsTotal: res.UnrecordedTerminalsTotal,
		NextCursor:               res.NextCursor,
	}
	for _, row := range res.Items {
		resp.Items = append(resp.Items, hydratedRunResp(row, res.BotNames, res.ProducedAttentionCounts))
	}
	for _, row := range res.Queued {
		resp.Queued = append(resp.Queued, hydratedRunResp(row, res.BotNames, res.ProducedAttentionCounts))
	}
	for _, row := range res.Runs {
		resp.Runs = append(resp.Runs, hydratedRunResp(row, res.BotNames, res.ProducedAttentionCounts))
	}
	for _, row := range res.UnrecordedTerminals {
		resp.UnrecordedTerminals = append(resp.UnrecordedTerminals, hydratedRunResp(row, res.BotNames, res.ProducedAttentionCounts))
	}
	basehttp.Success(c, resp)
}

var (
	validRunOriginKinds = []string{model.RunOriginAPI, model.RunOriginChat, model.RunOriginSchedule, model.RunOriginMessage, model.RunOriginEvent}
	validRunStatuses    = []string{"queued", "claimed", "running", "succeeded", "partial", "failed", "canceled", "evicted", "interrupted"}
	validRunSources     = []string{"automation", "chat", "direct"}
	validRunViews       = []string{"reports", "bots", "all"}
)

func parseCSVAllowlist(raw string, allowed []string) ([]string, bool) {
	var values []string
	for part := range strings.SplitSeq(raw, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		if !slices.Contains(allowed, item) {
			return nil, false
		}
		if !slices.Contains(values, item) {
			values = append(values, item)
		}
	}
	return values, true
}

// parseRunFilter validates view, query, comma-separated origins/statuses, and the optional source group before reaching storage.
func parseRunFilter(q RunListQuery) (executionmodel.RunFilter, string, bool) {
	view := strings.TrimSpace(q.View)
	if view != "" && !slices.Contains(validRunViews, view) {
		return executionmodel.RunFilter{}, "", false
	}
	keyword := strings.TrimSpace(q.Q)
	if len(keyword) > 200 {
		return executionmodel.RunFilter{}, "", false
	}
	origins, ok := parseCSVAllowlist(q.OriginKind, validRunOriginKinds)
	if !ok {
		return executionmodel.RunFilter{}, "", false
	}
	statuses, ok := parseCSVAllowlist(q.Status, validRunStatuses)
	if !ok {
		return executionmodel.RunFilter{}, "", false
	}
	source := strings.TrimSpace(q.Source)
	if source != "" && !slices.Contains(validRunSources, source) {
		return executionmodel.RunFilter{}, "", false
	}
	botID := strings.TrimSpace(q.BotID)
	if botID != "" && base.BotID(botID).Validate() != nil {
		return executionmodel.RunFilter{}, "", false
	}
	filter := executionmodel.RunFilter{
		BotID:        botID,
		HasBotOnly:   q.BotOnly,
		AutomationID: q.AutomationID,
		OriginKinds:  origins,
		Source:       source,
		Statuses:     statuses,
		Query:        keyword,
		HideQuiet:    q.HideQuiet,
	}
	return filter, view, true
}

// handleRun gets one execution.
//
//	@Summary		Get a Run
//	@Description	Administrator only. Return frozen configuration, input, status, results and up to 200 step summaries. Continue steps with stepsPagination.after_cursor. Read input/output from step details and Agent sessions. An Outbox receipt reports actual delivery; terminal execution status alone does not prove delivery. Failed executions may retain readable results and completed effects.
//	@ID				getRun
//	@Tags			Run
//	@Produce		json
//	@Param			runID	path		string	true	"Run TypeID"
//	@Success		200		{object}	SuccessResp[RunDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Execution or record not found"
//	@Failure		409		{object}	basehttp.Response	"Operation not allowed in the current state"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/runs/{runID} [get]
func (s *Service) handleRun(c *gin.Context) {
	id, ok := runPath(c)
	if !ok {
		return
	}
	detail, err := s.executions.RunDetail(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	row := detail.Run
	out := RunDetailResp{
		ID:                 string(row.ID),
		AutomationID:       row.AutomationID,
		BotID:              row.BotID,
		BotName:            detail.Hydration.BotName,
		ChannelID:          row.ChannelID,
		SessionID:          row.SessionID,
		OriginKind:         row.OriginKind,
		RunKind:            row.RunKind,
		HasPrimaryReport:   row.HasPrimaryReport,
		Status:             row.Status,
		Stage:              row.Stage,
		CompletedSteps:     row.CompletedSteps,
		TotalSteps:         row.TotalSteps,
		Error:              row.Error,
		Title:              row.Title,
		Summary:            row.Summary,
		InsertedRows:       row.InsertedRows,
		Usage:              usageRespFromLLM(detail.Usage),
		AgentLoopSessionID: detail.AgentLoopSessionID,
		ContinuesRunID:     string(detail.ContinuesRunID),
		ScriptReceiptID:    detail.ScriptReceiptID,
		DeadlineAt:         row.DeadlineAt.Local(),
		StartedAt:          row.StartedAt.Local(),
		FinishedAt:         row.FinishedAt.Local(),
		Input:              detail.Input,
		Result:             detail.Result,
		Steps:              make([]StepRunResp, 0, len(detail.Steps)),
	}
	if len(detail.Hydration.ProducedAttention) > 0 {
		out.ProducedAttention = make([]RunProducedAttentionResp, 0, len(detail.Hydration.ProducedAttention))
		for _, item := range detail.Hydration.ProducedAttention {
			out.ProducedAttention = append(out.ProducedAttention, RunProducedAttentionResp{
				Kind:   item.Kind,
				ID:     item.ID,
				Title:  item.Title,
				Status: item.Status,
				Bucket: item.Bucket,
			})
		}
	}
	out.Config, err = localExecutionConfig(row.Config.Bytes())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if !row.Config.IsSQLNull() {
		var cfg model.RunConfig
		if json.Unmarshal(row.Config.Bytes(), &cfg) == nil {
			out.EventID = cfg.EventID
		}
	}
	for _, target := range detail.Targets {
		out.Targets = append(out.Targets, ExecutionTargetResp{Ref: WorkspaceBindingDTO{NodeID: string(target.Ref.NodeID), AdmissionPath: target.Ref.AdmissionPath}, RowID: string(target.RowID)})
	}
	if detail.HasMoreSteps && len(detail.Steps) > 0 {
		out.StepsPagination.HasMoreAfter = true
		scope := c.Request.URL.Path + "/steps"
		out.StepsPagination.AfterCursor = keyCursor(scope, string(detail.Steps[len(detail.Steps)-1].Step.ID))
	}
	for _, step := range detail.Steps {
		out.Steps = append(out.Steps, stepDetailResp(step))
	}
	basehttp.Success(c, out)
}

// handleSteps lists execution steps.
//
//	@Summary		List execution steps
//	@Description	Administrator only; paginate by ascending step creation TypeID, default 100 and maximum 500 items. This does not represent the actual start or completion order of parallel steps. Return status, needs, and Agent session locations; step details return input/output.
//
//	@Description	Administrator only. Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listRunSteps
//	@Tags			Run
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Param			runID	path		string	true	"Run TypeID"
//	@Success		200		{object}	SuccessResp[StepRunsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Execution or record not found"
//	@Failure		409		{object}	basehttp.Response	"Operation not allowed in the current state"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/runs/{runID}/steps [get]
func (s *Service) handleSteps(c *gin.Context) {
	id, ok := runPath(c)
	if !ok {
		return
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	res, err := s.executions.ListSteps(c.Request.Context(), id, base.StepRunID(page.After), page.Before, page.Limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	pagination, err := paginationFromKeys(c.Request.URL.Path, res.HasMoreBefore, res.BeforeKey, res.HasMoreAfter, res.AfterKey)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := StepRunsResp{Pagination: pagination, Items: make([]StepRunResp, 0, len(res.Items))}
	for _, row := range res.Items {
		resp.Items = append(resp.Items, stepDetailResp(row))
	}
	basehttp.Success(c, resp)
}

// handleCancelRun cancels an in-flight execution.
//
//	@Summary		Cancel an in-flight execution
//	@Description	Administrator only; success means only cancellation was requested. Continue reading the Run to observe its terminal state; completed external actions are not undone and no automatic retry occurs.
//	@ID				cancelRun
//	@Tags			Run
//	@Produce		json
//	@Param			runID	path		string	true	"Run TypeID"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid input or ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Execution or record not found"
//	@Failure		409		{object}	basehttp.Response	"Operation not allowed in the current state"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/runs/{runID}/cancel [post]
func (s *Service) handleCancelRun(c *gin.Context) {
	id, ok := runPath(c)
	if !ok {
		return
	}
	if err := s.executions.Cancel(c.Request.Context(), id); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleContinueRun starts a continuation Run in the same Agent loop session of a terminal Agent Run.
//
//	@Summary		Continue a terminal Agent Run
//	@Description	Administrator only. Admits a new Run reusing the target terminal Agent Run's exact Agent loop session and Prompt Cache key. Serializes exclusively on the session lane inside the admission transaction and returns 409 if the target Run is non-terminal or another Run is already active on that session.
//	@ID				continueRun
//	@Tags			Run
//	@Accept			json
//	@Produce		json
//	@Param			runID	path		string			true	"Parent terminal Agent Run TypeID"
//	@Param			body	body		ContinueRunReq	true	"Continuation prompt and optional overrides"
//	@Success		200		{object}	SuccessResp[RunResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input, non-agent Run, or no resumable session"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Run not found"
//	@Failure		409		{object}	basehttp.Response	"Target Run is non-terminal or Agent session is busy"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/runs/{runID}/continue [post]
func (s *Service) handleContinueRun(c *gin.Context) {
	if s.automations == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := runPath(c)
	if !ok {
		return
	}
	var req ContinueRunReq
	if !readJSON(c, &req) {
		return
	}
	run, err := s.automations.ContinueRun(c.Request.Context(), user.Subject, model.RunOrigin{Kind: model.RunOriginAPI, Subject: user.Subject}, id, model.ContinueRunInput{
		Prompt:   req.Prompt,
		Model:    req.Model,
		MaxSteps: req.MaxSteps,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, runResp(run))
}

// handleDeleteRun deletes a Run.
//
//	@Summary		Delete a Run
//	@Description	Administrator only; cleanup is allowed only after the main execution and associated notifications finish, otherwise return 409. Physically delete this Run, steps, and report bodies; retain independent Agent sessions, Library documents and tables, and shared files. Repeated deletion returns not found.
//	@ID				deleteRun
//	@Tags			Run
//	@Produce		json
//	@Param			runID	path		string	true	"Run TypeID"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid input or ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Execution or record not found"
//	@Failure		409		{object}	basehttp.Response	"Operation not allowed in the current state"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/runs/{runID} [delete]
func (s *Service) handleDeleteRun(c *gin.Context) {
	id, ok := runPath(c)
	if !ok {
		return
	}
	if err := s.executions.Delete(c.Request.Context(), id); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleStep gets a step's business input/output and Agent sessions.
//
//	@Summary		Get an execution step
//	@Description	Administrator only; return step status and business input/output. Locate model and tool interactions through sessionID/inputEntryID in agentSessions; one step may have multiple loops (such as initial extraction and one correction), while purely programmatic steps return an empty array. Agent call success does not imply subsequent business validation or writes succeeded; use the step's status/error. Message-reading steps (read_messages, read_messages_N, read_wave_N, read_recent) output a paginated message object (items, messages, page, totalPages); outputPage starts at 1 and is ignored by other steps.
//	@ID				getRunStep
//	@Tags			Run
//	@Produce		json
//	@Param			stepID		path		string	true	"Step TypeID"
//	@Param			outputPage	query		integer	false	"Output page for a message-reading step, starting at 1"	default(1)	minimum(1)
//	@Success		200			{object}	SuccessResp[StepRunResp]
//	@Failure		default		{object}	basehttp.Response	"Step not found or read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/stepruns/{stepID} [get]
func (s *Service) handleStep(c *gin.Context) {
	var uri StepURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	var q StepDetailQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	detail, err := s.executions.StepDetail(c.Request.Context(), base.StepRunID(uri.StepID), q.OutputPage)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	v := stepDetailResp(detail)
	if detail.MessagesPage != nil {
		v.Output, err = json.Marshal(StepMessagesResp{
			Messages:   detail.MessagesPage.Messages,
			Page:       detail.MessagesPage.Page,
			TotalPages: detail.MessagesPage.TotalPages,
			Items:      detail.MessagesPage.Items,
		})
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	basehttp.Success(c, v)
}

// localExecutionConfig converts only host-defined time fields while preserving the semantics of other frozen JSON unchanged.
// The trigger event's own time converts; its untrusted data never does.
func localExecutionConfig(raw jsontext.Value) (jsontext.Value, error) {
	return localTimes(raw, func(object map[string]jsontext.Value) error {
		if v, ok := object["triggerMessage"]; ok && v.Kind() == '{' {
			out, err := localExecutionConfig(v)
			if err != nil {
				return err
			}
			object["triggerMessage"] = out
		}
		if v, ok := object["invocation"]; ok && v.Kind() == '{' {
			out, err := localTimes(v, func(invocation map[string]jsontext.Value) error {
				if ev, ok := invocation["event"]; ok && ev.Kind() == '{' {
					out, err := localTimes(ev, nil, "time")
					if err != nil {
						return err
					}
					invocation["event"] = out
				}
				return nil
			})
			if err != nil {
				return err
			}
			object["invocation"] = out
		}
		return nil
	}, "startAt", "endAt", "time")
}

// localTimes converts the named top-level time fields of a JSON object, then lets nested handle selected children.
func localTimes(raw jsontext.Value, nested func(map[string]jsontext.Value) error, keys ...string) (jsontext.Value, error) {
	var object map[string]jsontext.Value
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	for _, key := range keys {
		if v, ok := object[key]; ok {
			var at time.Time
			if err := json.Unmarshal(v, &at); err != nil {
				return nil, err
			}
			if !at.IsZero() {
				at = at.Local()
			}
			out, err := json.Marshal(at)
			if err != nil {
				return nil, err
			}
			object[key] = out
		}
	}
	if nested != nil {
		if err := nested(object); err != nil {
			return nil, err
		}
	}
	return json.Marshal(object, json.Deterministic(true))
}
