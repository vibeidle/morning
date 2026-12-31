package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
)

func (s *Service) initTableRouter(read, write *gin.RouterGroup) {
	write.POST("/tables", s.createWorkspaceTable)
	read.GET("/tables/:id", s.describeWorkspaceTable)
	write.PATCH("/tables/:id", s.updateWorkspaceTableSettings)
	write.DELETE("/tables/:id", s.deleteWorkspaceTable)
	write.POST("/tables/:id/fields", s.addWorkspaceTableField)
	write.PATCH("/tables/:id/fields/:fid", s.updateWorkspaceTableField)
	write.POST("/tables/:id/fields/:fid/convert", s.convertWorkspaceTableField)
	write.DELETE("/tables/:id/fields/:fid", s.deleteWorkspaceTableField)
	read.GET("/tables/:id/views", s.listWorkspaceTableViews)
	write.POST("/tables/:id/views", s.createWorkspaceTableView)
	read.GET("/tables/:id/views/:vid", s.getWorkspaceTableView)
	write.PATCH("/tables/:id/views/:vid", s.updateWorkspaceTableView)
	write.DELETE("/tables/:id/views/:vid", s.deleteWorkspaceTableView)
	read.POST("/tables/:id/rows/query", s.queryWorkspaceRows)
	read.POST("/tables/:id/rows/window", s.windowWorkspaceRows)
	write.POST("/tables/:id/rows", s.insertWorkspaceTableRows)
	write.PATCH("/tables/:id/rows", s.updateWorkspaceTableRows)
	write.POST("/tables/:id/rows/delete", s.deleteWorkspaceTableRows)
	write.POST("/batches", s.workspaceBatch)
}

// createWorkspaceTable handles the POST resource.
//
//	@Summary		Create workspace table
//	@Description	Create a workspace table at an absent suffixless path (missing parent directories are created automatically); the receipt identifies the new table, definition and default view.
//	@ID				createWorkspaceTable
//	@Tags			Workspace
//	@Accept			json
//	@Param			body			body	TableCreateReq	true	"TableCreate parameters"
//	@Param			Idempotency-Key	header	string			false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables [post]
func (s *Service) createWorkspaceTable(c *gin.Context) {
	key, ok := tableKey(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.column")
	if !ok {
		return
	}
	r, err := s.workspace.CreateTable(c.Request.Context(), body, key)
	s.workspaceWriteResponse(c, r, err)
}

// describeWorkspaceTable handles the GET resource.
//
//	@Summary		Get workspace table
//	@Description	Read the complete field dictionary and default view without scanning rows; other views are summaries. Requires administrator authority or an API key with workspaceRead (instance links are denied).
//	@ID				describeWorkspaceTable
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableReadResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id} [get]
func (s *Service) describeWorkspaceTable(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	r, err := s.workspace.ReadTable(c.Request.Context(), target)
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	basehttp.Success(c, tableReadResponse(r))
}

// updateWorkspaceTableSettings handles the PATCH resource.
//
//	@Summary		Update workspace table settings
//	@Description	Change only supplied settings under the observed definition version; supplying name renames the table node within its current directory (returning a failed receipt with key_conflict on duplicate name), and clearing the primary does not move the file.
//	@ID				updateWorkspaceTableSettings
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableSettingsReq	true	"TableSettings parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id} [patch]
func (s *Service) updateWorkspaceTableSettings(c *gin.Context) {
	s.fieldResource(c, "tableSettings", "name description primary indexes fullText recordPage", "ifDefinitionETag requestID")
}

// deleteWorkspaceTable handles the DELETE resource.
//
//	@Summary		Delete workspace table
//	@Description	Preview the current path and effects under both observed guards; the same guards commit deletion.
//	@ID				deleteWorkspaceTable
//	@Tags			Workspace
//	@Param			id					path	string	true	"Table node ID"
//	@Param			ifDefinitionETag	query	string	true	"Observed definition version"
//	@Param			ifTableMatch		query	string	true	"Observed whole-table version"
//	@Param			expectedPath		query	string	false	"Observed current path"
//	@Param			preview				query	boolean	false	"Request an impact preview"
//	@Param			Idempotency-Key		header	string	false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableImpactResp]
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id} [delete]
func (s *Service) deleteWorkspaceTable(c *gin.Context) {
	s.fieldResource(c, "dropTable", "", "ifDefinitionETag ifTableMatch expectedPath preview")
}

// addWorkspaceTableField handles the POST resource.
//
//	@Summary		Add workspace table field
//	@Description	Add one typed column before or after an optional neighbor; use the field ID returned in the receipt. Optionally guard the edit with the observed whole-table version in ifTableMatch.
//	@ID				addWorkspaceTableField
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableAddFieldReq	true	"TableAddField parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/fields [post]
func (s *Service) addWorkspaceTableField(c *gin.Context) {
	s.fieldResource(c, "add", "field position", "ifDefinitionETag ifTableMatch requestID")
}

// updateWorkspaceTableField handles the PATCH resource.
//
//	@Summary		Update workspace table field
//	@Description	Rename or configure one column by ID or once-encoded name. Removing options in use returns force_required with impact unless force:true is supplied; include that preview's tableETag as ifTableMatch with the forced retry.
//	@ID				updateWorkspaceTableField
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Param			fid	path	string	true	"Field ID or name encoded as one path segment"
//	@Accept			json
//	@Param			body			body	TablePatchFieldReq	true	"TablePatchField parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableImpactResp]
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/fields/{fid} [patch]
func (s *Service) updateWorkspaceTableField(c *gin.Context) {
	s.fieldResource(c, "configure", "name description config optionOps", "ifDefinitionETag ifTableMatch requestID preview force")
}

// convertWorkspaceTableField handles the POST resource.
//
//	@Summary		Convert workspace table field
//	@Description	Apply conversion directly when it preserves all values. Otherwise the receipt reports force_required with the affected-row count and samples; retry with force:true and the reviewed preview tableETag as ifTableMatch to clear only incompatible values.
//	@ID				convertWorkspaceTableField
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Param			fid	path	string	true	"Field ID or name encoded as one path segment"
//	@Accept			json
//	@Param			body			body	TableConvertFieldReq	true	"TableConvertField parameters"
//	@Param			Idempotency-Key	header	string					false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableImpactResp]
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/fields/{fid}/convert [post]
func (s *Service) convertWorkspaceTableField(c *gin.Context) {
	s.fieldResource(c, "convert", "to replacementPrimary", "ifDefinitionETag ifTableMatch requestID preview force")
}

// deleteWorkspaceTableField handles the DELETE resource.
//
//	@Summary		Delete workspace table field
//	@Description	Remove a field with the observed definition version. Removing stored values requires force:true and the reviewed preview tableETag as ifTableMatch; preview is optional and read-only.
//	@ID				deleteWorkspaceTableField
//	@Tags			Workspace
//	@Param			id					path	string	true	"Table node ID"
//	@Param			fid					path	string	true	"Field ID or name encoded as one path segment"
//	@Param			replacementPrimary	query	string	false	"Replacement primary field ID or name"
//	@Param			ifDefinitionETag	query	string	true	"Observed definition version"
//	@Param			ifTableMatch		query	string	false	"Reviewed whole-table version; required when force:true"
//	@Param			preview				query	boolean	false	"Request an impact preview"
//	@Param			force				query	boolean	false	"Allow removal of stored values"
//	@Param			Idempotency-Key		header	string	false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableImpactResp]
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/fields/{fid} [delete]
func (s *Service) deleteWorkspaceTableField(c *gin.Context) {
	s.fieldResource(c, "remove", "replacementPrimary", "ifDefinitionETag ifTableMatch preview force")
}

// listWorkspaceTableViews handles the GET resource.
//
//	@Summary		List workspace table views
//	@Description	Return summaries, default first then normalized name and stable identity; use the view resource for layout. Requires administrator authority or an API key with workspaceRead (instance links are denied).
//	@ID				listWorkspaceTableViews
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[[]QViewResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/views [get]
func (s *Service) listWorkspaceTableViews(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	r, err := s.workspace.ListViews(c.Request.Context(), target)
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	basehttp.Success(c, tableList(r, qViewResponse))
}

// createWorkspaceTableView handles the POST resource.
//
//	@Summary		Create workspace table view
//	@Description	Save a table layout and typed conditions without changing the definition version; use its returned ID and version.
//	@ID				createWorkspaceTableView
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableCreateViewReq	true	"TableCreateView parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/views [post]
func (s *Service) createWorkspaceTableView(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	key, ok := tableKey(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.column")
	if !ok {
		return
	}
	r, err := s.workspace.CreateView(c.Request.Context(), target, body, key)
	s.workspaceWriteResponse(c, r, err)
}

// getWorkspaceTableView handles the GET resource.
//
//	@Summary		Get workspace table view
//	@Description	Return the complete layout with its actual version, retained expressions and repair diagnostics. Requires administrator authority or an API key with workspaceRead (instance links are denied).
//	@ID				getWorkspaceTableView
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Param			vid	path	string	true	"View ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ViewReadResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/views/{vid} [get]
func (s *Service) getWorkspaceTableView(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	r, err := s.workspace.ReadView(c.Request.Context(), target, base.WorkspaceViewID(c.Param("vid")))
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	basehttp.Success(c, viewReadResponse(r))
}

// updateWorkspaceTableView handles the PATCH resource.
//
//	@Summary		Update workspace table view
//	@Description	Replace supplied collections under the observed view ETag. Explicit null clears the filter; omitted members stay unchanged.
//	@ID				updateWorkspaceTableView
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Param			vid	path	string	true	"View ID"
//	@Accept			json
//	@Param			body			body	TablePatchViewReq	true	"TablePatchView parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/views/{vid} [patch]
func (s *Service) updateWorkspaceTableView(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	key, ok := tableKey(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.column")
	if !ok {
		return
	}
	r, err := s.workspace.UpdateView(c.Request.Context(), target, base.WorkspaceViewID(c.Param("vid")), body, key)
	s.workspaceWriteResponse(c, r, err)
}

// deleteWorkspaceTableView handles the DELETE resource.
//
//	@Summary		Delete workspace table view
//	@Description	Delete the guarded view, never the last one; identify the surviving default when it changes.
//	@ID				deleteWorkspaceTableView
//	@Tags			Workspace
//	@Param			id				path	string	true	"Table node ID"
//	@Param			vid				path	string	true	"View ID"
//	@Param			ifViewETag		query	string	true	"Observed view version"
//	@Param			Idempotency-Key	header	string	false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/views/{vid} [delete]
func (s *Service) deleteWorkspaceTableView(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	key, ok := tableKey(c)
	if !ok {
		return
	}
	q, ok := deleteConditions(c, "ifViewETag")
	if !ok {
		return
	}
	var tag string
	if json.Unmarshal(q["ifViewETag"], &tag) != nil {
		tableFailure(c, "invalid_field", "Expected ifViewETag")
		return
	}
	r, err := s.workspace.DeleteView(c.Request.Context(), target, base.WorkspaceViewID(c.Param("vid")), tag, key)
	s.workspaceWriteResponse(c, r, err)
}

// queryWorkspaceRows handles the POST resource.
//
//	@Summary		Query workspace table rows
//	@Description	Select one variant: view-aware keyset rows, ordered exact locators, or numeric statistics. Pages default to 100 (maximum 500); one-field cellOnly reads may use 258 KiB. Requires administrator authority or an API key with workspaceRead (instance links are denied); identity, message, and session cells from unauthorized Channels are redacted to deterministic morning://redacted/{hmac} placeholders in values and omitted from refs.
//	@ID				queryWorkspaceRows
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body	body	TableQueryReq	true	"TableQuery parameters"
//	@Param			body	body	TableExactReq	true	"TableExact parameters"
//	@Param			body	body	TableStatsReq	true	"TableStats parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RowsPageResp]
//	@Success		200		{object}	SuccessResp[ExactResultResp]
//	@Success		200		{object}	SuccessResp[StatsPageResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/rows/query [post]
func (s *Service) queryWorkspaceRows(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.query")
	if !ok {
		return
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(body, &members); err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	ctx := c.Request.Context()
	switch {
	case members["rows"] != nil:
		r, err := s.workspace.Exact(ctx, target, body)
		if err != nil {
			workspaceError(c, s.publicWorkspaceError(err))
			return
		}
		basehttp.Success(c, exactResultResponse(r))
	case members["aggregate"] != nil:
		r, err := s.workspace.Stats(ctx, target, body)
		if err != nil {
			workspaceError(c, s.publicWorkspaceError(err))
			return
		}
		basehttp.Success(c, statsPageResponse(r))
	case members["where"] != nil:
		tableFailure(c, "invalid_field", "Use filter for resource queries")
	default:
		r, err := s.workspace.Rows(ctx, target, body)
		if err != nil {
			workspaceError(c, s.publicWorkspaceError(err))
			return
		}
		basehttp.Success(c, rowsPageResponse(r))
	}
}

// windowWorkspaceRows handles the POST single-stage viewport window resource.
//
//	@Summary		Read workspace table rows window
//	@Description	Read an offset-based viewport window in a single request with UTF-8 safe text preview truncation (cellPreviewBytes default 512, 0 disables), linear byte-budget trimming (<= 256 KiB, never returning limit_exceeded), optional total count, and deduplicated refs. Requires administrator authority or an API key with workspaceRead.
//	@ID				windowWorkspaceRows
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body	body	TableWindowReq	true	"TableWindow parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RowsWindowResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Permission denied"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/rows/window [post]
func (s *Service) windowWorkspaceRows(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.query")
	if !ok {
		return
	}
	r, err := s.workspace.Window(c.Request.Context(), target, body)
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	basehttp.Success(c, rowsWindowResponse(r))
}

// insertWorkspaceTableRows handles the POST resource.
//
//	@Summary		Insert workspace table rows
//	@Description	Insert 1–1000 rows in input order. Each row receives a new host-assigned ID.
//	@ID				insertWorkspaceTableRows
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableInsertReq	true	"TableInsert parameters"
//	@Param			Idempotency-Key	header	string			false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/rows [post]
func (s *Service) insertWorkspaceTableRows(c *gin.Context) {
	s.rowVerb(c, "table.upsert", s.workspace.Insert)
}

// updateWorkspaceTableRows handles the PATCH resource.
//
//	@Summary		Update workspace table rows
//	@Description	Set or unset only named cells; optional expectations compare canonical values and distinguish missing from null.
//	@ID				updateWorkspaceTableRows
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableUpdateReq	true	"TableUpdate parameters"
//	@Param			Idempotency-Key	header	string			false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/rows [patch]
func (s *Service) updateWorkspaceTableRows(c *gin.Context) {
	s.rowVerb(c, "table.upsert", s.workspace.Update)
}

// deleteWorkspaceTableRows handles the POST resource.
//
//	@Summary		Delete workspace table rows
//	@Description	Delete by exact guarded identities or a bounded predicate. A count mismatch or incoming relation prevents all deletions.
//	@ID				deleteWorkspaceTableRows
//	@Tags			Workspace
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableExactDeleteReq		true	"TableExactDelete parameters"
//	@Param			body			body	TableFilterDeleteReq	true	"TableFilterDelete parameters"
//	@Param			Idempotency-Key	header	string					false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/tables/{id}/rows/delete [post]
func (s *Service) deleteWorkspaceTableRows(c *gin.Context) {
	s.rowVerb(c, "table.delete", s.workspace.Delete)
}

// workspaceBatch handles the POST resource.
//
//	@Summary		Apply workspace batch
//	@Description	Atomically apply ordered document patches, row verbs and checks with one receipt and request ID.
//	@ID				workspaceBatch
//	@Tags			Workspace
//	@Accept			json
//	@Param			body			body	WorkspaceApplyReq	true	"WorkspaceApply parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		400		{object}	FailureResp[WorkspaceErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[WorkspaceErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[WorkspaceErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[WorkspaceErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/batches [post]
func (s *Service) workspaceBatch(c *gin.Context) {
	key, ok := tableKey(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.batch")
	if !ok {
		return
	}
	r, err := s.workspace.ApplyBatch(c.Request.Context(), body, key)
	s.workspaceWriteResponse(c, r, err)
}
