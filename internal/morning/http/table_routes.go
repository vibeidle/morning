package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
)

func (s *Service) initTableRouter(read, write *gin.RouterGroup) {
	write.POST("/tables", s.createLibraryTable)
	read.GET("/tables/:id", s.describeLibraryTable)
	write.PATCH("/tables/:id", s.updateLibraryTableSettings)
	write.DELETE("/tables/:id", s.deleteLibraryTable)
	write.POST("/tables/:id/fields", s.addLibraryTableField)
	write.PATCH("/tables/:id/fields/:fid", s.updateLibraryTableField)
	write.POST("/tables/:id/fields/:fid/convert", s.convertLibraryTableField)
	write.DELETE("/tables/:id/fields/:fid", s.deleteLibraryTableField)
	read.GET("/tables/:id/views", s.listLibraryTableViews)
	write.POST("/tables/:id/views", s.createLibraryTableView)
	read.GET("/tables/:id/views/:vid", s.getLibraryTableView)
	write.PATCH("/tables/:id/views/:vid", s.updateLibraryTableView)
	write.DELETE("/tables/:id/views/:vid", s.deleteLibraryTableView)
	read.POST("/tables/:id/rows/query", s.queryLibraryRows)
	read.POST("/tables/:id/rows/window", s.windowLibraryRows)
	write.POST("/tables/:id/rows", s.insertLibraryTableRows)
	write.PATCH("/tables/:id/rows", s.updateLibraryTableRows)
	write.POST("/tables/:id/rows/delete", s.deleteLibraryTableRows)
	write.POST("/batches", s.libraryBatch)
}

// createLibraryTable handles the POST resource.
//
//	@Summary		Create library table
//	@Description	Create a library table at an absent suffixless path (missing parent directories are created automatically); the receipt identifies the new table, definition and default view.
//	@ID				createLibraryTable
//	@Tags			Library
//	@Accept			json
//	@Param			body			body	TableCreateReq	true	"TableCreate parameters"
//	@Param			Idempotency-Key	header	string			false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables [post]
func (s *Service) createLibraryTable(c *gin.Context) {
	key, ok := tableKey(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.column")
	if !ok {
		return
	}
	r, err := s.library.CreateTable(c.Request.Context(), body, key)
	s.libraryWriteResponse(c, r, err)
}

// describeLibraryTable handles the GET resource.
//
//	@Summary		Get library table
//	@Description	Read the complete field dictionary and default view without scanning rows; other views are summaries. Requires administrator authority or an API key with libraryRead (instance links are denied).
//	@ID				describeLibraryTable
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableReadResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id} [get]
func (s *Service) describeLibraryTable(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	r, err := s.library.ReadTable(c.Request.Context(), target)
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	basehttp.Success(c, tableReadResponse(r))
}

// updateLibraryTableSettings handles the PATCH resource.
//
//	@Summary		Update library table settings
//	@Description	Change only supplied settings under the observed definition version; supplying name renames the table node within its current directory (returning a failed receipt with key_conflict on duplicate name), and clearing the primary does not move the file.
//	@ID				updateLibraryTableSettings
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableSettingsReq	true	"TableSettings parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id} [patch]
func (s *Service) updateLibraryTableSettings(c *gin.Context) {
	s.fieldResource(c, "tableSettings", "name description primary indexes fullText recordPage", "ifDefinitionETag requestID")
}

// deleteLibraryTable handles the DELETE resource.
//
//	@Summary		Delete library table
//	@Description	Preview the current path and effects under both observed guards; the same guards commit deletion.
//	@ID				deleteLibraryTable
//	@Tags			Library
//	@Param			id					path	string	true	"Table node ID"
//	@Param			ifDefinitionETag	query	string	true	"Observed definition version"
//	@Param			ifTableMatch		query	string	true	"Observed whole-table version"
//	@Param			expectedPath		query	string	false	"Observed current path"
//	@Param			preview				query	boolean	false	"Request an impact preview"
//	@Param			Idempotency-Key		header	string	false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableImpactResp]
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id} [delete]
func (s *Service) deleteLibraryTable(c *gin.Context) {
	s.fieldResource(c, "dropTable", "", "ifDefinitionETag ifTableMatch expectedPath preview")
}

// addLibraryTableField handles the POST resource.
//
//	@Summary		Add library table field
//	@Description	Add one typed column before or after an optional neighbor; use the field ID returned in the receipt. Optionally guard the edit with the observed whole-table version in ifTableMatch.
//	@ID				addLibraryTableField
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableAddFieldReq	true	"TableAddField parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/fields [post]
func (s *Service) addLibraryTableField(c *gin.Context) {
	s.fieldResource(c, "add", "field position", "ifDefinitionETag ifTableMatch requestID")
}

// updateLibraryTableField handles the PATCH resource.
//
//	@Summary		Update library table field
//	@Description	Rename or configure one column by ID or once-encoded name. Removing options in use returns force_required with impact unless force:true is supplied; include that preview's tableETag as ifTableMatch with the forced retry.
//	@ID				updateLibraryTableField
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Param			fid	path	string	true	"Field ID or name encoded as one path segment"
//	@Accept			json
//	@Param			body			body	TablePatchFieldReq	true	"TablePatchField parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableImpactResp]
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/fields/{fid} [patch]
func (s *Service) updateLibraryTableField(c *gin.Context) {
	s.fieldResource(c, "configure", "name description config optionOps", "ifDefinitionETag ifTableMatch requestID preview force")
}

// convertLibraryTableField handles the POST resource.
//
//	@Summary		Convert library table field
//	@Description	Apply conversion directly when it preserves all values. Otherwise the receipt reports force_required with the affected-row count and samples; retry with force:true and the reviewed preview tableETag as ifTableMatch to clear only incompatible values.
//	@ID				convertLibraryTableField
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Param			fid	path	string	true	"Field ID or name encoded as one path segment"
//	@Accept			json
//	@Param			body			body	TableConvertFieldReq	true	"TableConvertField parameters"
//	@Param			Idempotency-Key	header	string					false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[TableImpactResp]
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/fields/{fid}/convert [post]
func (s *Service) convertLibraryTableField(c *gin.Context) {
	s.fieldResource(c, "convert", "to replacementPrimary", "ifDefinitionETag ifTableMatch requestID preview force")
}

// deleteLibraryTableField handles the DELETE resource.
//
//	@Summary		Delete library table field
//	@Description	Remove a field with the observed definition version. Removing stored values requires force:true and the reviewed preview tableETag as ifTableMatch; preview is optional and read-only.
//	@ID				deleteLibraryTableField
//	@Tags			Library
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
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/fields/{fid} [delete]
func (s *Service) deleteLibraryTableField(c *gin.Context) {
	s.fieldResource(c, "remove", "replacementPrimary", "ifDefinitionETag ifTableMatch preview force")
}

// listLibraryTableViews handles the GET resource.
//
//	@Summary		List library table views
//	@Description	Return summaries, default first then normalized name and stable identity; use the view resource for layout. Requires administrator authority or an API key with libraryRead (instance links are denied).
//	@ID				listLibraryTableViews
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[[]QViewResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/views [get]
func (s *Service) listLibraryTableViews(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	r, err := s.library.ListViews(c.Request.Context(), target)
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	basehttp.Success(c, tableList(r, qViewResponse))
}

// createLibraryTableView handles the POST resource.
//
//	@Summary		Create library table view
//	@Description	Save a table layout and typed conditions without changing the definition version; use its returned ID and version.
//	@ID				createLibraryTableView
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableCreateViewReq	true	"TableCreateView parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/views [post]
func (s *Service) createLibraryTableView(c *gin.Context) {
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
	r, err := s.library.CreateView(c.Request.Context(), target, body, key)
	s.libraryWriteResponse(c, r, err)
}

// getLibraryTableView handles the GET resource.
//
//	@Summary		Get library table view
//	@Description	Return the complete layout with its actual version, retained expressions and repair diagnostics. Requires administrator authority or an API key with libraryRead (instance links are denied).
//	@ID				getLibraryTableView
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Param			vid	path	string	true	"View ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ViewReadResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/views/{vid} [get]
func (s *Service) getLibraryTableView(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	r, err := s.library.ReadView(c.Request.Context(), target, base.LibraryViewID(c.Param("vid")))
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	basehttp.Success(c, viewReadResponse(r))
}

// updateLibraryTableView handles the PATCH resource.
//
//	@Summary		Update library table view
//	@Description	Replace supplied collections under the observed view ETag. Explicit null clears the filter; omitted members stay unchanged.
//	@ID				updateLibraryTableView
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Param			vid	path	string	true	"View ID"
//	@Accept			json
//	@Param			body			body	TablePatchViewReq	true	"TablePatchView parameters"
//	@Param			Idempotency-Key	header	string				false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/views/{vid} [patch]
func (s *Service) updateLibraryTableView(c *gin.Context) {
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
	r, err := s.library.UpdateView(c.Request.Context(), target, base.LibraryViewID(c.Param("vid")), body, key)
	s.libraryWriteResponse(c, r, err)
}

// deleteLibraryTableView handles the DELETE resource.
//
//	@Summary		Delete library table view
//	@Description	Delete the guarded view, never the last one; identify the surviving default when it changes.
//	@ID				deleteLibraryTableView
//	@Tags			Library
//	@Param			id				path	string	true	"Table node ID"
//	@Param			vid				path	string	true	"View ID"
//	@Param			ifViewETag		query	string	true	"Observed view version"
//	@Param			Idempotency-Key	header	string	false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/views/{vid} [delete]
func (s *Service) deleteLibraryTableView(c *gin.Context) {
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
	r, err := s.library.DeleteView(c.Request.Context(), target, base.LibraryViewID(c.Param("vid")), tag, key)
	s.libraryWriteResponse(c, r, err)
}

// queryLibraryRows handles the POST resource.
//
//	@Summary		Query library table rows
//	@Description	Select one variant: view-aware keyset rows, ordered exact locators, or numeric statistics. Pages default to 100 (maximum 500); one-field cellOnly reads may use 258 KiB. Requires administrator authority or an API key with libraryRead (instance links are denied); identity, message, and session cells from unauthorized Channels are redacted to deterministic morning://redacted/{hmac} placeholders in values and omitted from refs.
//	@ID				queryLibraryRows
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body	body	TableQueryReq	true	"TableQuery parameters"
//	@Param			body	body	TableExactReq	true	"TableExact parameters"
//	@Param			body	body	TableStatsReq	true	"TableStats parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RowsPageResp]
//	@Success		200		{object}	SuccessResp[ExactResultResp]
//	@Success		200		{object}	SuccessResp[StatsPageResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/rows/query [post]
func (s *Service) queryLibraryRows(c *gin.Context) {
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
		libraryError(c, s.publicLibraryError(err))
		return
	}
	ctx := c.Request.Context()
	switch {
	case members["rows"] != nil:
		r, err := s.library.Exact(ctx, target, body)
		if err != nil {
			libraryError(c, s.publicLibraryError(err))
			return
		}
		basehttp.Success(c, exactResultResponse(r))
	case members["aggregate"] != nil:
		r, err := s.library.Stats(ctx, target, body)
		if err != nil {
			libraryError(c, s.publicLibraryError(err))
			return
		}
		basehttp.Success(c, statsPageResponse(r))
	case members["where"] != nil:
		tableFailure(c, "invalid_field", "Use filter for resource queries")
	default:
		r, err := s.library.Rows(ctx, target, body)
		if err != nil {
			libraryError(c, s.publicLibraryError(err))
			return
		}
		basehttp.Success(c, rowsPageResponse(r))
	}
}

// windowLibraryRows handles the POST single-stage viewport window resource.
//
//	@Summary		Read library table rows window
//	@Description	Read an offset-based viewport window in a single request with UTF-8 safe text preview truncation (cellPreviewBytes default 512, 0 disables), linear byte-budget trimming (<= 256 KiB, never returning limit_exceeded), optional total count, and deduplicated refs. Requires administrator authority or an API key with libraryRead.
//	@ID				windowLibraryRows
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body	body	TableWindowReq	true	"TableWindow parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RowsWindowResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Permission denied"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/rows/window [post]
func (s *Service) windowLibraryRows(c *gin.Context) {
	target, ok := tableID(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.query")
	if !ok {
		return
	}
	r, err := s.library.Window(c.Request.Context(), target, body)
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	basehttp.Success(c, rowsWindowResponse(r))
}

// insertLibraryTableRows handles the POST resource.
//
//	@Summary		Insert library table rows
//	@Description	Insert 1–1000 rows in input order. Each row receives a new host-assigned ID.
//	@ID				insertLibraryTableRows
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableInsertReq	true	"TableInsert parameters"
//	@Param			Idempotency-Key	header	string			false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/rows [post]
func (s *Service) insertLibraryTableRows(c *gin.Context) {
	s.rowVerb(c, "table.upsert", s.library.Insert)
}

// updateLibraryTableRows handles the PATCH resource.
//
//	@Summary		Update library table rows
//	@Description	Set or unset only named cells; optional expectations compare canonical values and distinguish missing from null.
//	@ID				updateLibraryTableRows
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableUpdateReq	true	"TableUpdate parameters"
//	@Param			Idempotency-Key	header	string			false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/rows [patch]
func (s *Service) updateLibraryTableRows(c *gin.Context) {
	s.rowVerb(c, "table.upsert", s.library.Update)
}

// deleteLibraryTableRows handles the POST resource.
//
//	@Summary		Delete library table rows
//	@Description	Delete by exact guarded identities or a bounded predicate. A count mismatch or incoming relation prevents all deletions.
//	@ID				deleteLibraryTableRows
//	@Tags			Library
//	@Param			id	path	string	true	"Table node ID"
//	@Accept			json
//	@Param			body			body	TableExactDeleteReq		true	"TableExactDelete parameters"
//	@Param			body			body	TableFilterDeleteReq	true	"TableFilterDelete parameters"
//	@Param			Idempotency-Key	header	string					false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/tables/{id}/rows/delete [post]
func (s *Service) deleteLibraryTableRows(c *gin.Context) {
	s.rowVerb(c, "table.delete", s.library.Delete)
}

// libraryBatch handles the POST resource.
//
//	@Summary		Apply library batch
//	@Description	Atomically apply ordered document patches, row verbs and checks with one receipt and request ID.
//	@ID				libraryBatch
//	@Tags			Library
//	@Accept			json
//	@Param			body			body	LibraryApplyReq	true	"LibraryApply parameters"
//	@Param			Idempotency-Key	header	string			false	"Canonical UUIDv7; must match a supplied body requestID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		400		{object}	FailureResp[LibraryErrorResp]	"Invalid request"
//	@Failure		401		{object}	basehttp.Response				"Authentication required"
//	@Failure		403		{object}	basehttp.Response				"Administrator authority required"
//	@Failure		404		{object}	FailureResp[LibraryErrorResp]	"Resource not found"
//	@Failure		409		{object}	FailureResp[LibraryErrorResp]	"Version or effect conflict"
//	@Failure		413		{object}	FailureResp[LibraryErrorResp]	"Host limit exceeded"
//	@Failure		503		{object}	basehttp.Response				"Read deadline or service unavailable"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/batches [post]
func (s *Service) libraryBatch(c *gin.Context) {
	key, ok := tableKey(c)
	if !ok {
		return
	}
	body, ok := tableBody(c, "table.batch")
	if !ok {
		return
	}
	r, err := s.library.ApplyBatch(c.Request.Context(), body, key)
	s.libraryWriteResponse(c, r, err)
}
