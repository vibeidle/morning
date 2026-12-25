package http

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// requireOutbox checks that the send service is configured before entering the handler.
func (s *Service) requireOutbox(c *gin.Context) {
	if s.outbox == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

// outboxFilter parses filter parameters; all authorized principals share tasks.
func (s *Service) outboxFilter(c *gin.Context) (model.OutboxFilter, bool) {
	var q OutboxQuery
	if c.ShouldBindQuery(&q) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return model.OutboxFilter{}, false
	}
	statuses, ok := parseOutboxStatuses(q.Status)
	if !ok {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Status must be a comma-separated list of outbox statuses."))
		return model.OutboxFilter{}, false
	}
	requested := q.Requested
	if requested != "" && requested != model.OutboxRequestedSend && requested != model.OutboxRequestedDraft {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("requested must be send or draft."))
		return model.OutboxFilter{}, false
	}
	if len(q.Q) > 200 {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("q must be at most 200 bytes."))
		return model.OutboxFilter{}, false
	}
	return model.OutboxFilter{
		Subject:          q.Subject,
		Statuses:         statuses,
		ChannelID:        q.ChannelID,
		SessionID:        q.SessionID,
		AuthorKind:       q.AuthorKind,
		RunID:            q.RunID,
		AutomationID:     q.AutomationID,
		BotID:            q.BotID,
		TriggerSessionID: q.TriggerSessionID,
		Requested:        requested,
		Q:                q.Q,
	}, true
}

// parseOutboxStatuses parses a comma-separated status list; an empty string means no filtering.
func parseOutboxStatuses(raw string) ([]string, bool) {
	var statuses []string
	for part := range strings.SplitSeq(raw, ",") {
		status := strings.TrimSpace(part)
		if status == "" {
			continue
		}
		if !model.IsValidOutboxStatus(status) {
			return nil, false
		}
		statuses = append(statuses, status)
	}
	return statuses, true
}

// authorizedTask gets a task.
func (s *Service) authorizedTask(c *gin.Context) (*model.Outbox, bool) {
	var uri OutboxURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return nil, false
	}
	task, err := s.outbox.GetTask(c.Request.Context(), uri.OutboxID)
	if err != nil {
		basehttp.Fail(c, err)
		return nil, false
	}
	return task, true
}

// handleCreateOutboxTask submits an outbound task.
//
//	@Summary		Create an outbound task
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Commit the task, candidates, and all targets in one transaction; every target must identify an existing Channel; morning chat uses its separate API.
//	@Description	The author is always the current user: Cookie sessions record the user ID; API Keys record the Key ID. author_kind=user is treated as authorized to send.
//	@Description	For requested=send, check authorization, circuit breaking, and candidates in order; the first failing rule downgrades the entire task to draft and writes holdReason, without splitting delivery. requested=draft persists directly as draft. Each Channel sends one message at a time in arrival order with no fixed rate. Outbox targets are claimed by task priority and creation order; drafts do not queue.
//	@Description	For a send, a future scheduledAt sets status to scheduled. An omitted or already due time queues the task immediately. Drafts retain scheduledAt until approval.
//	@Description	With trigger.messageID, replace the same author's previous draft records for the same triggering session with canceled(superseded).
//	@ID				createOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateOutboxReq	true	"Request"
//	@Success		202		{object}	SuccessResp[OutboxTaskResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404		{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409		{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox [post]
func (s *Service) handleCreateOutboxTask(c *gin.Context) {
	var req CreateOutboxReq
	if !readJSON(c, &req) {
		return
	}
	if vs := model.ViewScopeFromContext(c.Request.Context()); vs != nil {
		if !vs.SlotWritable() {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("View slot scope is read-only"))
			return
		}
		if req.Requested != model.OutboxRequestedDraft {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("Views may only create outbox drafts"))
			return
		}
		for _, target := range req.Targets {
			if !vs.CanWriteChannel(target.ChannelID) {
				basehttp.Fail(c, errors.ErrPermissionDenied.New("Channel write is outside the view scope"))
				return
			}
		}
		if req.Trigger != nil && req.Trigger.ChannelID != "" && !vs.CanReadChannel(req.Trigger.ChannelID) {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("Trigger channel is outside the view scope"))
			return
		}
	}
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	draft := model.OutboxDraft{
		Targets:      incomingTargets(req.Targets),
		Candidates:   incomingCandidates(req.Candidates),
		AuthorChoice: req.AuthorChoice,
		Requested:    req.Requested,
		Reason:       req.Reason,
		AuthorKind:   model.OutboxAuthorPrincipal,
		AuthorID:     outboxActor(c, u),
		Trigger:      incomingTrigger(req.Trigger),
		Options:      req.Options,
		Priority:     req.Priority,
		ScheduledAt:  req.ScheduledAt,

		Name:    req.Name,
		Subject: string(u.Subject),
	}
	task, err := s.outbox.CreateTask(c.Request.Context(), draft)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, http.StatusAccepted, NewOutboxTaskResp(*task))
}

// handleListOutboxTasks queries send tasks.
//
//	@Summary		List send tasks
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Return paginated task summaries and actual target counts.
//
//	@Description	Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listOutbox
//	@Tags			Outbox
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Param			subject				query		string	false	"Filter by submitting principal"
//	@Param			status				query		string	false	"Filter by comma-separated status values (such as draft or pending,scheduled,running); empty means no filtering"
//	@Param			authorKind			query		string	false	"Filter by author kind"
//	@Param			runID				query		string	false	"Filter by source Run"
//	@Param			automationID		query		string	false	"Filter by source Automation"
//	@Param			botID				query		string	false	"Filter by owning Bot"
//	@Param			triggerSessionID	query		string	false	"Filter by triggering message's session"
//	@Param			channelID			query		string	false	"Filter by target channelID"
//	@Param			sessionID			query		string	false	"Filter by target sessionID; channelID is also required"
//	@Param			requested			query		string	false	"Filter by author intent: send or draft"																		Enums(send, draft)
//	@Param			q					query		string	false	"Case-insensitive substring search across task name, reason, ID, target sessionID, or Bot name (max 200 bytes)"	maxlength(200)
//	@Success		200					{object}	SuccessResp[OutboxListResp]
//	@Failure		400					{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401					{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403					{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404					{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409					{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default				{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox [get]
func (s *Service) handleListOutboxTasks(c *gin.Context) {
	f, ok := s.outboxFilter(c)
	if !ok {
		return
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	var total int64
	rows, pagination, err := readList(c, page, func(page model.Page) ([]model.Outbox, error) {
		f.Page = page
		rows, count, err := s.outbox.ListTasks(c.Request.Context(), f)
		total = count
		return rows, err
	}, func(v model.Outbox) string { return v.ID })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	hydration, err := s.outbox.HydrateTasks(c.Request.Context(), rows, nil)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := OutboxListResp{Pagination: pagination, Items: []OutboxTaskResp{}, Total: total}
	for _, r := range rows {
		item := NewOutboxTaskResp(r)
		applyOutboxHydration(&item, hydration)
		resp.Items = append(resp.Items, item)
	}
	basehttp.Success(c, resp)
}

// handleGetOutboxTask queries task details.
//
//	@Summary		Get a send task
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Return candidates, status, governance fields, counts, and all targets.
//	@ID				getOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Param			outboxID	path		string	true	"Resource ID"
//	@Success		200			{object}	SuccessResp[OutboxTaskResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID} [get]
func (s *Service) handleGetOutboxTask(c *gin.Context) {
	var uri OutboxURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	detail, err := s.outbox.GetTaskWithTargets(c.Request.Context(), uri.OutboxID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	hydration, err := s.outbox.HydrateTasks(c.Request.Context(), []model.Outbox{detail.Task}, map[string][]model.OutboxTarget{detail.Task.ID: detail.Targets})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp, err := outboxDetailResp(detail, hydration)
	if err != nil {
		basehttp.Fail(c, errors.ErrInternal.Wrap(err, "Invalid outbox candidate snapshot."))
		return
	}
	basehttp.Success(c, resp)
}

// outboxDetailResp fills task details with candidates, options, and hydrated targets.
func outboxDetailResp(detail model.OutboxDetail, hydration model.OutboxHydration) (OutboxTaskResp, error) {
	resp := NewOutboxTaskResp(detail.Task)
	resp.Candidates = make([]OutboxCandidateResp, len(detail.Candidates))
	for i, candidate := range detail.Candidates {
		value, err := NewOutboxCandidateResp(candidate)
		if err != nil {
			return OutboxTaskResp{}, err
		}
		resp.Candidates[i] = value
	}
	resp.Options = detail.Task.Options.Bytes()
	resp.Targets = make([]OutboxTargetDetailResp, len(detail.Targets))
	for i, target := range detail.Targets {
		resp.Targets[i] = NewHydratedOutboxTargetDetailResp(target, hydration)
	}
	if resp.BotID != "" {
		resp.BotName = hydration.BotNames[resp.BotID]
	}
	if preview := hydration.ContentPreviews[resp.ID]; preview != "" {
		resp.ContentPreview = preview
	}
	return resp, nil
}

// handleUpdateOutboxTask updates a scheduled task.
//
//	@Summary		Update a scheduled task
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Only scheduled tasks can change name/scheduledAt; omission or null preserves the value; at least one non-null field is required.
//	@Description	A new scheduledAt must be in the future. A time at or before now returns 400 and leaves the task unchanged.
//	@ID				updateOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Param			outboxID	path	string	true	"Resource ID"
//	@Accept			json
//	@Param			body	body		UpdateOutboxReq	true	"Request"
//	@Success		200		{object}	SuccessResp[OutboxTaskResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404		{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409		{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID} [put]
func (s *Service) handleUpdateOutboxTask(c *gin.Context) {
	var uri OutboxURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	var req UpdateOutboxReq
	if !readJSON(c, &req) {
		return
	}
	if req.ScheduledAt == nil && req.Name == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	if err := s.outbox.UpdateScheduledTask(c.Request.Context(), uri.OutboxID, req.ScheduledAt, req.Name); err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.handleGetOutboxTask(c)
}

// handleCancelOutboxTask cancels a send task.
//
//	@Summary		Cancel a send task
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Cancel unexecuted targets in scheduled/pending/running tasks; while running, record only cancellation intent and retain actual results of in-flight calls.
//	@Description	draft requires discard rather than cancel; terminal tasks return 409; already canceled tasks return idempotently with a cancellation count of 0 for this request.
//	@ID				cancelOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Param			outboxID	path		string	true	"Resource ID"
//	@Success		200			{object}	SuccessResp[OutboxCancelResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/cancel [post]
func (s *Service) handleCancelOutboxTask(c *gin.Context) {
	task, ok := s.authorizedTask(c)
	if !ok {
		return
	}
	count, updated, err := s.outbox.CancelTask(c.Request.Context(), task.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, OutboxCancelResp{Canceled: count, Task: NewOutboxTaskResp(*updated)})
}

// handleApproveOutboxTask approves a draft.
//
//	@Summary		Approve a draft
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Require status=draft, expectedRevision, idempotent requestID, candidateIndex, and matching candidateDigest.
//	@Description	Same actor, requestID, and payload digest returns the committed receipt idempotently; differing payloads or stale revisions/digests return 409. Multi-target approvals forbid replyToMessageID and mentions.
//	@ID				approveOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Accept			json
//	@Param			outboxID	path		string				true	"Resource ID"
//	@Param			body		body		ApproveOutboxReq	true	"Request"
//	@Success		200			{object}	SuccessResp[OutboxTaskResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/approve [post]
func (s *Service) handleApproveOutboxTask(c *gin.Context) {
	task, ok := s.authorizedTask(c)
	if !ok {
		return
	}
	var req ApproveOutboxReq
	if !readJSON(c, &req) {
		return
	}
	if req.ExpectedRevision == nil || req.CandidateIndex == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	approved, err := s.outbox.ApproveTask(c.Request.Context(), task.ID, model.OutboxApproveInput{
		ExpectedRevision:  *req.ExpectedRevision,
		RequestID:         req.RequestID,
		CandidateIndex:    *req.CandidateIndex,
		CandidateDigest:   req.CandidateDigest,
		ExcludedTargetIDs: req.ExcludedTargetIDs,
		Approver:          outboxActor(c, u),
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, NewOutboxTaskResp(*approved))
}

// handleDiscardOutboxTask discards a draft.
//
//	@Summary		Discard a draft
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Require status=draft; set the resource and all pending targets to canceled(user) and publish a terminal event. Non-draft returns 409.
//	@ID				discardOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Param			outboxID	path		string	true	"Resource ID"
//	@Success		200			{object}	SuccessResp[OutboxTaskResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/discard [post]
func (s *Service) handleDiscardOutboxTask(c *gin.Context) {
	task, ok := s.authorizedTask(c)
	if !ok {
		return
	}
	discarded, err := s.outbox.DiscardTask(c.Request.Context(), task.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, NewOutboxTaskResp(*discarded))
}

// handleAddOutboxCandidate appends a candidate.
//
//	@Summary		Append a candidate
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Require status=draft; user edits create a new row at position=max+1 without changing previous candidates. Non-draft returns 409.
//	@ID				addOutboxCandidate
//	@Tags			Outbox
//	@Produce		json
//	@Accept			json
//	@Param			outboxID	path		string					true	"Resource ID"
//	@Param			body		body		AddOutboxCandidateReq	true	"Request"
//	@Success		200			{object}	SuccessResp[OutboxCandidateResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/candidates [post]
func (s *Service) handleAddOutboxCandidate(c *gin.Context) {
	task, ok := s.authorizedTask(c)
	if !ok {
		return
	}
	var req AddOutboxCandidateReq
	if !readJSON(c, &req) {
		return
	}
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	candidate, err := s.outbox.AddCandidate(c.Request.Context(), task.ID, outgoingContents(req.Contents), req.Rationale, model.OutboxAuthorPrincipal, outboxActor(c, u))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp, err := NewOutboxCandidateResp(*candidate)
	if err != nil {
		basehttp.Fail(c, errors.ErrInternal.Wrap(err, "Invalid outbox candidate snapshot."))
		return
	}
	basehttp.Success(c, resp)
}

// handleUpdateOutboxCandidate updates the current principal's working candidate in place using CAS digest matching.
//
//	@Summary		Update a working candidate
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Require status=draft and matching expectedCandidateDigest for the current principal's working candidate; stale or out-of-order updates return 409 without incrementing parent revision.
//	@ID				updateOutboxCandidate
//	@Tags			Outbox
//	@Produce		json
//	@Accept			json
//	@Param			outboxID	path		string						true	"Resource ID"
//	@Param			position	path		int							true	"Candidate position"
//	@Param			body		body		UpdateOutboxCandidateReq	true	"Request"
//	@Success		200			{object}	SuccessResp[OutboxCandidateResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/candidates/{position} [put]
func (s *Service) handleUpdateOutboxCandidate(c *gin.Context) {
	var uri OutboxCandidateURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	var req UpdateOutboxCandidateReq
	if !readJSON(c, &req) {
		return
	}
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	candidate, err := s.outbox.UpdateCandidate(
		c.Request.Context(),
		uri.OutboxID,
		uri.Position,
		outboxActor(c, u),
		outgoingContents(req.Contents),
		req.Rationale,
		req.ExpectedCandidateDigest,
		req.ExpectedEditVersion,
	)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp, err := NewOutboxCandidateResp(*candidate)
	if err != nil {
		basehttp.Fail(c, errors.ErrInternal.Wrap(err, "Invalid outbox candidate snapshot."))
		return
	}
	basehttp.Success(c, resp)
}

// handleResolveOutboxTask manually resolves an uncertain or partially delivered outbox task.
//
//	@Summary		Resolve an uncertain send task
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Mark an uncertain or partial outbox record resolved, or create a new draft containing selected remaining content items.
//	@ID				resolveOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Accept			json
//	@Param			outboxID	path		string				true	"Resource ID"
//	@Param			body		body		ResolveOutboxReq	true	"Request"
//	@Success		200			{object}	SuccessResp[OutboxResolveResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/resolve [post]
func (s *Service) handleResolveOutboxTask(c *gin.Context) {
	task, ok := s.authorizedTask(c)
	if !ok {
		return
	}
	var req ResolveOutboxReq
	if !readJSON(c, &req) {
		return
	}
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	res, err := s.outbox.ResolveTask(c.Request.Context(), task.ID, model.OutboxResolveInput{
		Action:                 req.Action,
		RequestID:              req.RequestID,
		SelectedContentIndexes: req.SelectedContentIndexes,
		Note:                   req.Note,
		Actor:                  outboxActor(c, u),
		Subject:                string(u.Subject),
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := OutboxResolveResp{Task: NewOutboxTaskResp(res.Task)}
	if res.Draft != nil {
		draft := NewOutboxTaskResp(*res.Draft)
		out.Draft = &draft
	}
	basehttp.Success(c, out)
}

// outboxActor returns the request's author or approver identifier: API key ID or administrator kind.
func outboxActor(c *gin.Context, u *auth.Principal) string {
	if p := auth.FromContext(c.Request.Context()); p != nil && p.APIKeyID != "" {
		return p.APIKeyID
	}
	return string(u.Subject)
}

// handleRetryOutboxTask explicitly retries a failed task.
//
//	@Summary		Retry a send task
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Only terminal tasks can be retried; create a unique successor from failed targets, returning it on repeated requests, up to five retries. Sending may repeat; check native results first.
//	@ID				retryOutbox
//	@Tags			Outbox
//	@Produce		json
//	@Param			outboxID	path		string	true	"Resource ID"
//	@Success		200			{object}	SuccessResp[OutboxTaskResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404			{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409			{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/retry [post]
func (s *Service) handleRetryOutboxTask(c *gin.Context) {
	task, ok := s.authorizedTask(c)
	if !ok {
		return
	}
	next, err := s.outbox.RetryTask(c.Request.Context(), task.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, NewOutboxTaskResp(*next))
}

// handleGetOutboxTargets paginates task targets.
//
//	@Summary		List task targets
//	@Description	Administrator only. Valid user accounts only; tasks are globally shared. Sort stably by ascending position and optionally filter by target status.
//
//	@Description	Without a cursor, read the first page; before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listOutboxTargets
//	@Tags			Outbox
//
//	@Param			outboxID	path	string	true	"Resource ID"
//	@Param			status		query	string	false	"Filter by target status"
//	@Param			after		query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"								maxlength(8192)
//	@Param			before		query	string	false	"Read the page before this opaque cursor; mutually exclusive with before; END locates the last page"	maxlength(8192)
//	@Param			limit		query	int		false	"Maximum number of items to return"																		default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Success		200		{object}	SuccessResp[OutboxTargetListResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or status"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Insufficient permission"
//	@Failure		404		{object}	basehttp.Response	"Record not found or not visible"
//	@Failure		409		{object}	basehttp.Response	"State or concurrency conflict"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/outbox/{outboxID}/targets [get]
func (s *Service) handleGetOutboxTargets(c *gin.Context) {
	var uri OutboxURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	var query OutboxTargetQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	var total int64
	rows, pagination, err := readList(c, page, func(page model.Page) ([]model.OutboxTarget, error) {
		rows, count, err := s.outbox.ListTargets(c.Request.Context(), uri.OutboxID, query.Status, page)
		total = count
		return rows, err
	}, func(v model.OutboxTarget) string { return strconv.FormatInt(v.Position, 10) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	hydration, err := s.outbox.HydrateTasks(c.Request.Context(), []model.Outbox{{ID: uri.OutboxID}}, map[string][]model.OutboxTarget{uri.OutboxID: rows})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := OutboxTargetListResp{Pagination: pagination, Items: []OutboxTargetDetailResp{}, Total: total}
	for _, row := range rows {
		resp.Items = append(resp.Items, NewHydratedOutboxTargetDetailResp(row, hydration))
	}
	basehttp.Success(c, resp)
}

// initOutboxRouter registers user send operations and global admin query endpoints.
func (s *Service) initOutboxRouter(api *gin.RouterGroup) {
	api = api.Group("", s.requireOutbox)
	api.GET("/outbox", s.handleListOutboxTasks)
	api.POST("/outbox", s.handleCreateOutboxTask)
	api.GET("/outbox/:outboxID", s.handleGetOutboxTask)
	api.PUT("/outbox/:outboxID", s.handleUpdateOutboxTask)
	api.POST("/outbox/:outboxID/approve", s.handleApproveOutboxTask)
	api.POST("/outbox/:outboxID/discard", s.handleDiscardOutboxTask)
	api.POST("/outbox/:outboxID/candidates", s.handleAddOutboxCandidate)
	api.PUT("/outbox/:outboxID/candidates/:position", s.handleUpdateOutboxCandidate)
	api.POST("/outbox/:outboxID/cancel", s.handleCancelOutboxTask)
	api.POST("/outbox/:outboxID/retry", s.handleRetryOutboxTask)
	api.POST("/outbox/:outboxID/resolve", s.handleResolveOutboxTask)
	api.GET("/outbox/:outboxID/targets", s.handleGetOutboxTargets)
}
