package http

import (
	"encoding/json/jsontext"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"

	"github.com/vibeidle/morning/internal/morning/model"
)

// WorkspaceSearchReq selects objects using plain lexical text and optional pre-ranking restrictions.
type WorkspaceSearchReq struct {
	// Query requires 1..32 analyzed terms; punctuation is data, never backend query syntax.
	Query string `json:"query" binding:"required" maxLength:"4096"`
	// Kinds limits categories; omission searches every currently supported category.
	Kinds []string `json:"kinds,omitempty"`
	// Path limits workspace nodes to this node or its descendants.
	Path string `json:"path,omitempty"`
	// Table limits results to rows of one business table.
	Table *WorkspaceTargetReq `json:"table,omitempty"`
	// Filter applies the shared typed row predicate and requires table.
	Filter jsontext.Value `json:"filter,omitzero" swaggertype:"object" extensions:"x-schema-ref=#/components/schemas/http.TableFilterInput"`
	// After continues forward under unchanged query and corpus semantics.
	After string `json:"after,omitempty" maxLength:"8192"`
	// Before continues backward; END starts from the last result.
	Before string `json:"before,omitempty" maxLength:"8192"`
	// Limit defaults to 100, maximum 500, subject to the 256 KiB result budget.
	Limit int `json:"limit,omitzero" minimum:"1" maximum:"500"`
}

// WorkspaceSearchHitDTO locates a contributing field in an indexed object.
type WorkspaceSearchHitDTO struct {
	// Field is the current field name, or the indexed fragment name such as name or body.
	Field string `json:"field" binding:"required"`
	// FieldID locates a matched table column or indexed row value independently of its display name.
	FieldID string `json:"fieldID,omitempty"`
	// Terms lists normalized query terms contributed by this fragment.
	Terms []string `json:"terms" binding:"required"`
	// Snippet is bounded original text from a matching fragment.
	Snippet string `json:"snippet" binding:"required"`
}

// WorkspaceSearchItemDTO previews one object, with native scores deliberately excluded.
type WorkspaceSearchItemDTO struct {
	// Kind is document, row, table, dashboard, catalog or plugin.
	Kind string `json:"kind" binding:"required"`
	// Title is the current public display title.
	Title string `json:"title" binding:"required"`
	// Path is the current workspace path when the object belongs to the workspace.
	Path string `json:"path,omitempty"`
	// RowID identifies a matched logical row, never a fabricated table-description row.
	RowID string `json:"rowID,omitempty"`
	// Reference is a workspace URI, catalog function name, owning HTTP route or morning://plugins/<package>/docs/<document>; package and the complete relative document path are each one percent-encoded segment, including document slashes. Plugin results omit Path and open on the Plugins page.
	Reference string `json:"reference" binding:"required"`
	// Hits identifies every contributing field and its matching snippets.
	Hits []WorkspaceSearchHitDTO `json:"hits" binding:"required"`
}

// WorkspaceSearchResp pages objects in backend-native relevance order with stable identity ties.
type WorkspaceSearchResp struct {
	// Items contains bounded object previews, with [] for no matches.
	Items []WorkspaceSearchItemDTO `json:"items" binding:"required"`
	// Pagination contains both strict-side availability flags and usable continuation positions.
	Pagination PaginationResp `json:"pagination" binding:"required"`
}

// handleWorkspaceSearch reads the authorized lexical index without invoking models or source searches.
//
//	@Summary		Search workspace content
//	@Description	Requires administrator authority or an API key with workspaceRead (instance links are denied). Plain lexical text matches all terms within one object, including across indexed fields or fragments. Administrators search documents, explicitly selected row text, table descriptions, dashboards, and authorized catalog and plugin documentation; non-administrators with workspaceRead search only document, row, table, and dashboard categories (requesting catalog or plugin returns 403). Source messages and credentials are excluded. Restrictions precede native ranking and bidirectional object paging. Corpus or analyzer changes invalidate cursors. Reads have a five-second deadline and explicit budget errors; no candidate truncation is labeled complete. Offline sources without backups remain unreadable; a source without a search tool permits only an explicitly bounded scan.
//	@ID				searchWorkspaceContent
//	@Tags			Workspace
//	@Accept			json
//	@Produce		json
//	@Param			body	body		WorkspaceSearchReq	true	"Plain search text, restrictions and continuation"
//	@Success		200		{object}	SuccessResp[WorkspaceSearchResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid search or stale cursor"
//	@Failure		401		{object}	basehttp.Response	"Authentication required"
//	@Failure		403		{object}	basehttp.Response	"Workspace access denied"
//	@Failure		default	{object}	basehttp.Response	"Search deadline, budget or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/search [post]
func (s *Service) handleWorkspaceSearch(c *gin.Context) {
	var req WorkspaceSearchReq
	if !readJSON(c, &req) {
		return
	}
	in := model.ContentSearch{Query: req.Query, Kinds: req.Kinds, Path: req.Path, After: req.After, Before: req.Before, Limit: req.Limit}
	if req.Table != nil {
		in.Table = new(workspaceinWorkspaceTarget(*req.Table))
	}
	in.Filter = req.Filter
	ctx := c.Request.Context()
	if p := auth.FromContext(ctx); p != nil && p.IsAdmin() {
		var ok bool
		ctx, ok = s.catalogContext(c)
		if !ok {
			return
		}
	}
	result, err := s.workspace.Search(ctx, in)
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	out := WorkspaceSearchResp{Items: []WorkspaceSearchItemDTO{}, Pagination: paginationResp(result.Pagination)}
	for _, item := range result.Items {
		value := WorkspaceSearchItemDTO{Kind: item.Kind, Title: item.Title, Path: item.Path, RowID: string(item.RowID), Reference: item.Reference, Hits: []WorkspaceSearchHitDTO{}}
		for _, hit := range item.Hits {
			value.Hits = append(value.Hits, WorkspaceSearchHitDTO{Field: hit.Field, FieldID: string(hit.FieldID), Terms: hit.Terms, Snippet: hit.Snippet})
		}
		out.Items = append(out.Items, value)
	}
	basehttp.Success(c, out)
}
