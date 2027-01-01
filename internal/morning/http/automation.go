package http

import (
	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) initAutomationRouter(api *gin.RouterGroup) {
	r := api.Group("/automations", s.requireAutomations)
	r.GET("", s.handleAutomations)
	r.POST("", s.handleCreateAutomation)
	r.PUT("", s.handleUpsertAutomation)
	r.POST("/preview-history", s.requestTimeout, s.handlePreviewAutomationHistory)
	r.GET("/:automationID", s.handleAutomation)
	r.PUT("/:automationID", s.handleUpdateAutomation)
	r.DELETE("/:automationID", s.handleDeleteAutomation)
	r.POST("/:automationID/detach", s.handleDetachAutomation)
	r.GET("/:automationID/sessions", s.handleAutomationSessions)
	r.POST("/:automationID/runs", s.handleStartAutomation)
	r.POST("/:automationID/trial", s.handleTrialAutomation)
}
func (s *Service) requireAutomations(c *gin.Context) {
	if s.automations == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}
func automationPath(c *gin.Context) (base.TaskID, bool) {
	var uri AutomationURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	id := base.TaskID(uri.AutomationID)
	if err := id.Validate(); err != nil {
		failAutomation(c, err)
		return "", false
	}
	return id, true
}
func (s *Service) attachPersonAdvisories(c *gin.Context, resp *AutomationResp) {
	if s.entities == nil || resp == nil {
		return
	}
	if len(resp.Senders.Allow) == 0 && len(resp.Senders.Deny) == 0 {
		return
	}
	advisories, err := s.entities.PersonAccountAdvisories(c.Request.Context(), model.SenderSelection{
		Allow: resp.Senders.Allow,
		Deny:  resp.Senders.Deny,
	})
	if err != nil || len(advisories) == 0 {
		return
	}
	out := make([]PersonAccountAdvisoryResp, 0, len(advisories))
	for _, adv := range advisories {
		missing := make([]PersonAccountResp, 0, len(adv.MissingAccounts))
		for _, acc := range adv.MissingAccounts {
			missing = append(missing, personAccountResp(acc))
		}
		out = append(out, PersonAccountAdvisoryResp{
			PersonID:        string(adv.PersonID),
			DisplayName:     adv.DisplayName,
			List:            adv.List,
			MissingAccounts: missing,
		})
	}
	resp.PersonAccountAdvisories = out
}

func (s *Service) attachLastRun(resp *AutomationResp, runs map[string]executionmodel.Run) {
	if resp == nil || len(runs) == 0 {
		return
	}
	if r, ok := runs[resp.ID]; ok {
		resp.LastRun = &AutomationLastRunResp{
			ID:        string(r.ID),
			Status:    r.Status,
			StartedAt: r.StartedAt.Local(),
		}
	}
}

func (s *Service) attachEventSourceUnavailable(resp *AutomationResp, pkgMap map[string]model.PluginPackage) {
	if resp == nil || resp.Trigger != "event" || len(resp.Events) == 0 || pkgMap == nil {
		return
	}
	resp.EventSourceUnavailableReason, resp.EventSourceUnavailablePartial = model.ComputeEventSourceUnavailable(resp.Events, pkgMap)
}

func (s *Service) writeAutomation(c *gin.Context, row model.Automation, err error) {
	if err != nil {
		failAutomation(c, err)
		return
	}
	value, err := automationResp(row)
	if err != nil {
		failAutomation(c, err)
		return
	}
	s.attachPersonAdvisories(c, &value)
	if s.plugins != nil && value.Trigger == "event" && len(value.Events) > 0 {
		if pkgMap, pErr := s.plugins.PackageSnapshotMap(c.Request.Context()); pErr == nil {
			s.attachEventSourceUnavailable(&value, pkgMap)
		}
	}
	if s.executions != nil {
		if latest, lErr := s.executions.LatestRunsByAutomation(c.Request.Context(), []string{value.ID}); lErr == nil {
			s.attachLastRun(&value, latest)
		}
	}
	basehttp.Success(c, value)
}

// handleAutomations lists Automations.
//
//	@Summary		List Automations
//	@Description	Administrator only; paginate by ascending TypeID, default 100 and maximum 500 items; use pagination flags to determine whether more records exist.
//
//	@Description	Administrator only. Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listAutomations
//	@Tags			Automation
//
//	@Param			after	query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before	query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit	query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//
//	@Produce		json
//	@Success		200		{object}	SuccessResp[AutomationsResp]
//	@Failure		400		{object}	basehttp.Response					"Invalid input"
//	@Failure		401		{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404		{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		409		{object}	basehttp.Response					"Automation is running"
//	@Failure		default	{object}	basehttp.Response					"Storage, source, or execution admission failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations [get]
func (s *Service) handleAutomations(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	rows, pagination, err := readList(c, page, func(page model.Page) ([]model.Automation, error) {
		return s.automations.List(c.Request.Context(), user.Subject, page)
	}, func(v model.Automation) string { return string(v.ID) })
	if err != nil {
		failAutomation(c, err)
		return
	}
	var latestRuns map[string]executionmodel.Run
	if s.executions != nil && len(rows) > 0 {
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, string(row.ID))
		}
		if latest, lErr := s.executions.LatestRunsByAutomation(c.Request.Context(), ids); lErr == nil {
			latestRuns = latest
		}
	}
	var pkgMap map[string]model.PluginPackage
	if s.plugins != nil && len(rows) > 0 {
		hasEventRule := false
		for _, row := range rows {
			if row.Trigger == "event" && len(row.Events) > 0 {
				hasEventRule = true
				break
			}
		}
		if hasEventRule {
			if pm, pErr := s.plugins.PackageSnapshotMap(c.Request.Context()); pErr == nil {
				pkgMap = pm
			}
		}
	}
	result := AutomationsResp{Pagination: pagination, Items: []AutomationResp{}}
	for _, row := range rows {
		value, err := automationResp(row)
		if err != nil {
			failAutomation(c, err)
			return
		}
		s.attachPersonAdvisories(c, &value)
		s.attachEventSourceUnavailable(&value, pkgMap)
		s.attachLastRun(&value, latestRuns)
		result.Items = append(result.Items, value)
	}
	basehttp.Success(c, result)
}

// handleAutomation gets an Automation.
//
//	@Summary		Get an Automation
//	@Description	Administrator only; return the latest configuration and schedule state; admitted executions use the Run snapshot, so later Automation changes do not alter in-flight configuration.
//	@ID				getAutomation
//	@Tags			Automation
//	@Produce		json
//	@Param			automationID	path		string	true	"Automation TypeID (task_ prefix)"
//	@Success		200				{object}	SuccessResp[AutomationResp]
//	@Failure		400				{object}	basehttp.Response					"Invalid input"
//	@Failure		401				{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404				{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		409				{object}	basehttp.Response					"Automation already has a running execution"
//	@Failure		default			{object}	basehttp.Response					"Storage, source, or execution admission failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/{automationID} [get]
func (s *Service) handleAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := automationPath(c)
	if !ok {
		return
	}
	row, err := s.automations.Get(c.Request.Context(), user.Subject, id)
	s.writeAutomation(c, row, err)
}

// handleCreateAutomation creates an Automation.
//
//	@Summary		Create an Automation
//	@Description	Administrator only. Create with a script, agent, or installed function action; no package is automatically installed. Library targets freeze stable IDs and follow moves. Sources, sender filters, schedules, debounceSeconds, dedupKey and permissionMode retain their independent contracts. Unknown fields and top-level null are rejected.
//	@ID				createAutomation
//	@Tags			Automation
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateAutomationReq	true	"Work configuration"
//	@Success		200		{object}	SuccessResp[AutomationResp]
//	@Failure		400		{object}	basehttp.Response					"Invalid input"
//	@Failure		401		{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404		{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		409		{object}	basehttp.Response					"Automation is running or dedupKey conflict"
//	@Failure		default	{object}	basehttp.Response					"Storage, source, or execution admission failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations [post]
func (s *Service) handleCreateAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var req CreateAutomationReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.automations.Create(c.Request.Context(), user.Subject, req.changes())
	s.writeAutomation(c, row, err)
}

// handleUpsertAutomation upserts an Automation by dedupKey.
//
//	@Summary		Update or create an Automation by dedupKey
//	@Description	Administrator only. Finds an existing Automation matching dedupKey (regardless of enabled state), updates supplied fields in place, defaults enabled to true unless explicitly set to false, and recalculates nextRunAt; creates a new Automation when absent.
//	@ID				upsertAutomation
//	@Tags			Automation
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateAutomationReq	true	"Work configuration with non-empty dedupKey"
//	@Success		200		{object}	SuccessResp[AutomationResp]
//	@Failure		400		{object}	basehttp.Response					"Invalid input"
//	@Failure		401		{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404		{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		409		{object}	basehttp.Response					"Conflict"
//	@Failure		default	{object}	basehttp.Response					"Storage, source, or execution admission failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations [put]
func (s *Service) handleUpsertAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var req CreateAutomationReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.automations.Upsert(c.Request.Context(), user.Subject, req.changes())
	s.writeAutomation(c, row, err)
}

// handleUpdateAutomation updates an Automation.
//
//	@Summary		Update an Automation
//	@Description	Administrator only. Partial top-level updates preserve omitted fields, replace zero values, clear empty arrays and reject null. A supplied action replaces the whole action. Script, agent, and installed function edits validate current inputs. Unchanged accepted actions preserve stable bindings. Only schedule field changes recompute the schedule. Disabling an Automation stops new automatic triggers and cancels manual Runs waiting at that moment. Claimed Runs continue with their accepted snapshots. Later explicit manual starts are still admitted.
//	@ID				updateAutomation
//	@Tags			Automation
//	@Produce		json
//	@Param			automationID	path	string	true	"Automation TypeID (task_ prefix)"
//	@Accept			json
//	@Param			body	body		UpdateAutomationReq	true	"Work configuration"
//	@Success		200		{object}	SuccessResp[AutomationResp]
//	@Failure		400		{object}	basehttp.Response					"Invalid input"
//	@Failure		401		{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404		{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		409		{object}	basehttp.Response					"Automation is running"
//	@Failure		default	{object}	basehttp.Response					"Storage, source, or execution admission failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/{automationID} [put]
func (s *Service) handleUpdateAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := automationPath(c)
	if !ok {
		return
	}
	var req UpdateAutomationReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.automations.Update(c.Request.Context(), user.Subject, id, req.changes())
	s.writeAutomation(c, row, err)
}

// handleDeleteAutomation deletes an Automation.
//
//	@Summary		Delete an Automation
//	@Description	Administrator only; physically delete configuration without canceling in-flight Runs or deleting Library documents, tables, reports, and call records. Cancel the Run separately to stop execution; repeated deletion returns 404.
//	@ID				deleteAutomation
//	@Tags			Automation
//	@Produce		json
//	@Param			automationID	path		string	true	"Automation TypeID (task_ prefix)"
//	@Success		200				{object}	basehttp.Response
//	@Failure		400				{object}	basehttp.Response					"Invalid input"
//	@Failure		401				{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404				{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		409				{object}	basehttp.Response					"Automation already has a running execution"
//	@Failure		default			{object}	basehttp.Response					"Storage, source, or execution admission failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/{automationID} [delete]
func (s *Service) handleDeleteAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := automationPath(c)
	if !ok {
		return
	}
	if err := s.automations.Delete(c.Request.Context(), user.Subject, id); err != nil {
		failAutomation(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleAutomationSessions gets Automation session state.
//
//	@Summary		Get Automation session state
//	@Description	Administrator only. Return recorded pending messages and skip accounting per source session. Pending messages are projected from durable event executions; reads create no state. Unknown started work is never replayed.
//	@ID				listAutomationSessions
//	@Tags			Automation
//	@Produce		json
//	@Param			automationID	path		string	true	"Automation TypeID (task_ prefix)"
//	@Success		200				{object}	SuccessResp[AutomationSessionsResp]
//	@Failure		400				{object}	basehttp.Response					"Invalid input"
//	@Failure		401				{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404				{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		default			{object}	basehttp.Response					"Storage or source read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/{automationID}/sessions [get]
func (s *Service) handleAutomationSessions(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := automationPath(c)
	if !ok {
		return
	}
	rows, err := s.automations.Sessions(c.Request.Context(), user.Subject, id)
	if err != nil {
		failAutomation(c, err)
		return
	}
	result := AutomationSessionsResp{Items: make([]AutomationSessionStateResp, 0, len(rows))}
	for _, row := range rows {
		item := AutomationSessionStateResp{ChannelID: string(row.ChannelID), SessionID: row.SessionID, PendingMessageID: row.PendingMessageID, SkippedCount: row.SkippedCount, LastSkipReason: row.LastSkipReason, LastProcessedMsgID: row.LastProcessedMsgID, UpdatedAt: row.UpdatedAt.Local()}
		if row.LastSkipAt != nil {
			at := row.LastSkipAt.Local()
			item.LastSkipAt = &at
		}
		if row.LastProcessedAt != nil {
			at := row.LastProcessedAt.Local()
			item.LastProcessedAt = &at
		}
		result.Items = append(result.Items, item)
	}
	basehttp.Success(c, result)
}

// handleStartAutomation starts an Automation.
//
//	@Summary		Run an Automation
//	@Description	Administrator only. Commit a Run with frozen input and source rules and return its final ID. Explicit starts queue in admission order per Automation. At 256 waiting Runs only the oldest non-scheduled waiting Run is evicted; if all 256 waiting Runs are committed scheduled cycles, explicit start fails with 503 backpressure instead of evicting scheduled work. At execution start the host rechecks authorization, accepted targets and the action input. Started effects are never automatically replayed.
//	@ID				startAutomation
//	@Tags			Automation
//	@Produce		json
//	@Param			automationID	path		string	true	"Automation TypeID (task_ prefix)"
//	@Success		200				{object}	SuccessResp[RunResp]
//	@Failure		400				{object}	basehttp.Response					"Invalid input"
//	@Failure		401				{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404				{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		default			{object}	basehttp.Response					"Storage, source, or execution admission failure"
//	@Failure		409				{object}	FailureResp[LibraryErrorResp]		"Installed function or source conflict; a missing or incompatible bound field returns schema_changed and its fieldID"
//	@Failure		503				{object}	basehttp.Response					"Required function or source unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/{automationID}/runs [post]
func (s *Service) handleStartAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := automationPath(c)
	if !ok {
		return
	}
	row, err := s.automations.Start(c.Request.Context(), user.Subject, id)
	if err != nil {
		failAutomation(c, err)
		return
	}
	basehttp.Success(c, runResp(row))
}

// handleTrialAutomation dry-runs an Automation with zero business side effects.
//
//	@Summary		Trial-run an Automation
//	@Description	Administrator only. Simulate an Automation with optional synthetic message or event input and zero business side effects (no Outbox, pending actions, channel writes, watermarks, or session budget mutations). Function and script actions return only the step-by-step decision chain; agent actions execute in an isolated run_kind=trial session with dryRun=true and collect proposed replies and actions.
//	@ID				trialAutomation
//	@Tags			Automation
//	@Accept			json
//	@Produce		json
//	@Param			automationID	path		string				true	"Automation TypeID (task_ prefix)"
//	@Param			body			body		AutomationTrialReq	false	"Optional synthetic message or event sample"
//	@Success		200				{object}	SuccessResp[AutomationTrialResp]
//	@Failure		400				{object}	basehttp.Response					"Invalid input"
//	@Failure		401				{object}	basehttp.Response					"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response					"Operation not permitted"
//	@Failure		404				{object}	FailureResp[AutomationFailureResp]	"Reference not found"
//	@Failure		503				{object}	basehttp.Response					"Required runtime unavailable"
//	@Failure		default			{object}	basehttp.Response					"Storage or execution failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/{automationID}/trial [post]
func (s *Service) handleTrialAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := automationPath(c)
	if !ok {
		return
	}
	var req AutomationTrialReq
	if c.Request.ContentLength > 0 || c.GetHeader("Content-Type") != "" {
		if !readJSON(c, &req) {
			return
		}
	}
	result, err := s.automations.Trial(c.Request.Context(), user.Subject, id, req.domain())
	if err != nil {
		failAutomation(c, err)
		return
	}
	basehttp.Success(c, automationTrialResp(result))
}

// handlePreviewAutomationHistory estimates the metadata-level historical impact of a message Automation draft without saving or issuing upstream RPCs.
//
//	@Summary		Preview historical impact of a message Automation draft
//	@Description	Administrator only. Strictly read-only dry-run against recent message.created metadata in event_log (zero DB writes, zero Runs, zero upstream GetMessage or GetSessionReadOnly calls). Returns aggregate counts, per-session deltas, and bounded samples.
//	@ID				previewAutomationHistory
//	@Tags			Automation
//	@Accept			json
//	@Produce		json
//	@Param			body	body		PreviewAutomationHistoryReq	true	"Draft message Automation matching criteria"
//	@Success		200		{object}	SuccessResp[PreviewAutomationHistoryResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Operation not permitted (e.g. plugin-managed Automation)"
//	@Failure		404		{object}	basehttp.Response	"Referenced Automation, Bot, or Channel not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/preview-history [post]
func (s *Service) handlePreviewAutomationHistory(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var req PreviewAutomationHistoryReq
	if !readConfigJSON(c, &req) {
		return
	}
	result, err := s.automations.PreviewHistory(c.Request.Context(), user.Subject, req.domain())
	if err != nil {
		failAutomation(c, err)
		return
	}
	basehttp.Success(c, previewAutomationHistoryResp(result))
}

// handleDetachAutomation detaches a standalone plugin-owned Automation rule into an editable user Automation.
//
//	@Summary		Detach a standalone plugin Automation
//	@Description	Administrator only. Copies a standalone plugin-owned Automation (not bound to a plugin Bot and not kind="script") into an editable user Automation and disables the original plugin rule in a single transaction.
//	@ID				detachAutomation
//	@Tags			Automation
//	@Produce		json
//	@Param			automationID	path		string	true	"Plugin-owned Automation TypeID (task_ prefix)"
//	@Success		200				{object}	SuccessResp[AutomationDetachResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid Automation ID or Automation is not plugin-owned"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Operation not permitted"
//	@Failure		404				{object}	basehttp.Response	"Automation not found"
//	@Failure		409				{object}	basehttp.Response	"Automation belongs to a Bot group, is a script rule, plugin not ready, or concurrent modification"
//	@Failure		default			{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/automations/{automationID}/detach [post]
func (s *Service) handleDetachAutomation(c *gin.Context) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := automationPath(c)
	if !ok {
		return
	}
	res, err := s.automations.DetachAutomation(c.Request.Context(), user.Subject, id)
	if err != nil {
		failAutomation(c, err)
		return
	}
	ar, err := automationResp(res.Automation)
	if err != nil {
		failAutomation(c, err)
		return
	}
	basehttp.Success(c, AutomationDetachResp{
		Automation:         ar,
		PermissionMode:     res.PermissionMode,
		PluginDependencies: res.PluginDependencies,
	})
}

// failAutomation preserves actionable diagnostics for accepted resources and fields.
func failAutomation(c *gin.Context, err error) {
	if errors.Describe(err).Code == "automation.target_missing" {
		basehttp.FailData(c, err, AutomationFailureResp{Reason: "target_missing"})
		return
	}
	if field, ok := errors.AsType[*model.LibraryError](err); ok && field.Code == "schema_changed" {
		libraryError(c, field)
		return
	}
	basehttp.Fail(c, err)
}
