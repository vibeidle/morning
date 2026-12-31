package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"mime"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
)

// WorkspaceService is the HTTP consumer's business storage boundary.
type WorkspaceService interface {
	tableResources
	Search(context.Context, model.ContentSearch) (model.ContentSearchResult, error)
	Read(context.Context, model.WorkspaceTarget) (model.WorkspaceNodeView, error)
	List(context.Context, model.WorkspaceTarget, string, int) ([]model.WorkspaceNodeView, error)
	Summary(context.Context) (model.WorkspaceSummary, error)
	Backlinks(context.Context, model.WorkspaceBacklinksInput) (model.WorkspaceBacklinksPage, error)
	UpdateNodeMeta(context.Context, model.WorkspaceNodeMetaUpdate) (model.WorkspaceNodeView, error)
	FindNodes(context.Context, string, int) ([]model.WorkspaceNodeMatch, error)
	FindNodesByKind(context.Context, string, string, int) ([]model.WorkspaceNodeMatch, error)
	FindNodesQuery(context.Context, model.WorkspaceNodeQuery) ([]model.WorkspaceNodeMatch, error)
	ApplyPatch(context.Context, string) (model.WorkspaceWriteResult, error)
	WriteFile(context.Context, model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error)
	Move(context.Context, model.WorkspaceMove) (model.WorkspaceWriteResult, error)
	DeleteSubtree(context.Context, model.WorkspaceSubtreeDelete, string) (*model.WorkspaceSubtreePreview, model.WorkspaceWriteResult, error)
	Receipt(context.Context, string) (model.WorkspaceWriteResult, error)
	IdentityReferences(context.Context, string, model.Page) ([]model.IdentityReference, error)
	IdentityReferencesMany(context.Context, []string, model.Page) ([]model.IdentityReference, error)
	ResolveRefs(context.Context, []string) (model.WorkspaceRefs, error)
}

// SetWorkspace injects the workspace before requests are admitted.
func (s *Service) SetWorkspace(w WorkspaceService) {
	s.workspace = w
}
func (s *Service) requireWorkspace(c *gin.Context) {
	if s.workspace == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

func (s *Service) initWorkspaceRouter(api *gin.RouterGroup) {
	read := api.Group("/workspace", s.requireWorkspaceRead, s.requireWorkspace)
	read.POST("/search", s.handleWorkspaceSearch)
	read.GET("/files", s.handleWorkspaceRead)
	read.GET("/files/list", s.handleWorkspaceList)
	read.GET("/nodes", s.handleWorkspaceNodeSearch)
	read.GET("/summary", s.handleWorkspaceSummary)
	read.GET("/backlinks", s.handleWorkspaceBacklinks)

	write := api.Group("/workspace", s.requireAdmin, s.requireWorkspace)
	write.POST("/files/apply-patch", s.handleWorkspacePatch)
	write.PUT("/files", s.handleWorkspaceWriteFile)
	write.PATCH("/files/meta", s.handleWorkspaceUpdateMeta)
	write.POST("/files/move", s.handleWorkspaceMove)
	write.DELETE("/files/subtree", s.handleWorkspaceDeleteSubtree)
	write.GET("/writes/:requestID", s.handleWorkspaceReceipt)

	s.initTableRouter(read, write)
}
func workspaceTarget(c *gin.Context) model.WorkspaceTarget {
	if id := c.Query("nodeID"); id != "" {
		return model.WorkspaceTarget{Path: c.Query("path"), Ref: &model.WorkspaceBinding{NodeID: base.WorkspaceNodeID(id)}}
	}
	return model.WorkspaceTarget{Path: c.Query("path")}
}
func workspaceError(c *gin.Context, err error) {
	if e, ok := err.(*model.WorkspaceError); ok {
		desc := errors.Describe(e.PublicDefinition())
		status := errhttp.Status(desc.Kind)
		code := desc.Code
		if e.Code != "" {
			code = "workspace." + e.Code
		}
		c.Abort()
		basehttp.Write(c, status, basehttp.Response{Code: code, Message: e.Message, Data: workspaceoutWorkspaceError(*e)})
		return
	}
	basehttp.Fail(c, err)
}
func (s *Service) publicWorkspaceError(err error) error {
	return model.WorkspacePublicError(err)
}

func (s *Service) workspaceWriteResponse(c *gin.Context, r model.WorkspaceWriteResult, err error) {
	if err != nil {
		err = s.publicWorkspaceError(err)
		if _, business := err.(*model.WorkspaceError); !business && r.RequestID != "" && (r.Status == "partial" || r.Status == "in_progress" || r.Status == "outcome_unknown") {
			basehttp.FailData(c, errors.ErrInternal.New("Write outcome requires receipt verification"), workspaceoutWorkspaceWriteResult(r))
			return
		}
		workspaceError(c, err)
		return
	}
	basehttp.Success(c, workspaceoutWorkspaceWriteResult(r))
}

// WorkspaceNodeResp is a displayed node without persistence internals.
type WorkspaceNodeResp struct {
	// ID is stable across moves.
	ID string `json:"id"`
	// Path is the current case-sensitive virtual path.
	Path string `json:"path"`
	// Kind is directory, document, table, or dashboard.
	Kind string `json:"kind"`
	// ETag guards the displayed representation. Omitted for document and dashboard entries in directory listings; read the node first before writing.
	ETag string `json:"etag,omitempty"`
	// Description is an optional summary shared across all node kinds.
	Description string `json:"description"`
	// Tags holds normalized tag labels for this node.
	Tags []string `json:"tags"`
	// CreatedAt records host creation time.
	CreatedAt time.Time `json:"createdAt,omitzero" format:"date-time"`
	// UpdatedAt records last modification time.
	UpdatedAt time.Time `json:"updatedAt,omitzero" format:"date-time"`
	// SizeBytes is the UTF-8 byte length of stored content for document and dashboard nodes.
	SizeBytes *int64 `json:"sizeBytes,omitempty"`
	// ItemCount is the direct child count for directories or row count for tables.
	ItemCount *int64 `json:"itemCount,omitempty"`
	// Content contains displayed Markdown or DashboardSpec JSON, including an empty document.
	Content *string `json:"content,omitempty"`
	// Definition is a bounded logical table description.
	Definition *TableReadResp `json:"definition,omitempty"`
	// Links reports current formal targets and unresolved paths.
	Links []WorkspaceLinkResp `json:"links,omitempty"`
	// Refs contains deduplicated reference summaries for links and channel URIs in this document.
	Refs *WorkspaceRefsResp `json:"refs,omitempty"`
}

func workspaceNodeResponse(v model.WorkspaceNodeView) WorkspaceNodeResp {
	tags := model.DecodeWorkspaceTags(v.Node.Tags)
	if tags == nil {
		tags = []string{}
	}
	out := WorkspaceNodeResp{
		ID:          string(v.Node.ID),
		Path:        v.Path,
		Kind:        v.Node.Kind,
		ETag:        v.ETag,
		Description: v.Node.Description,
		Tags:        tags,
		CreatedAt:   v.Node.CreatedAt,
		UpdatedAt:   v.Node.UpdatedAt,
		SizeBytes:   v.SizeBytes,
		ItemCount:   v.ItemCount,
		Links:       []WorkspaceLinkResp{},
		Refs:        workspaceRefsResponse(v.Refs),
	}
	if v.Node.Kind == "document" || v.Node.Kind == "dashboard" {
		out.Content = new(v.Node.Content)
	}
	if v.Definition != nil {
		out.Definition = new(tableReadResponse(*v.Definition))
	}
	for _, l := range v.Links {
		out.Links = append(out.Links, workspaceoutWorkspaceLink(l))
	}
	return out
}

// handleWorkspaceRead reads the current displayed representation.
//
//	@Summary		Get workspace node
//	@Description	Read displayed Markdown or bounded table metadata. Requires administrator authority or an API key with workspaceRead (instance links are denied); missing paths do not create nodes or start execution.
//	@ID				readWorkspaceNode
//	@Tags			Workspace
//	@Param			path	query	string	false	"Absolute virtual path; mutually exclusive with nodeID"
//	@Param			nodeID	query	string	false	"Accepted stable node identity; mutually exclusive with path"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceNodeResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/files [get]
func (s *Service) handleWorkspaceRead(c *gin.Context) {
	v, e := s.workspace.Read(c.Request.Context(), workspaceTarget(c))
	if e != nil {
		workspaceError(c, s.publicWorkspaceError(e))
		return
	}
	basehttp.Success(c, workspaceNodeResponse(v))
}

// handleWorkspaceList reads a bounded direct-child page.
//
//	@Summary		List workspace directory
//	@Description	List at most 100 direct children in name order under administrator authority or an API key with workspaceRead (instance links are denied). Reading never creates folders or tables.
//	@ID				listWorkspaceNodes
//	@Tags			Workspace
//	@Param			path	query	string	true	"Absolute directory path"
//	@Param			after	query	string	false	"Exclusive last child name"
//	@Param			limit	query	int		false	"Page size, default 100"	minimum(1)	maximum(100)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[[]WorkspaceNodeResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/files/list [get]
func (s *Service) handleWorkspaceList(c *gin.Context) {
	limit := 100
	if raw := c.Query("limit"); raw != "" {
		v, e := strconv.Atoi(raw)
		if e != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument)
			return
		}
		limit = v
	}
	rows, e := s.workspace.List(c.Request.Context(), workspaceTarget(c), c.Query("after"), limit)
	if e != nil {
		workspaceError(c, s.publicWorkspaceError(e))
		return
	}
	out := []WorkspaceNodeResp{}
	for _, v := range rows {
		item := workspaceNodeResponse(v)
		item.Content = nil
		item.Links = nil
		item.Refs = nil
		out = append(out, item)
	}
	basehttp.Success(c, out)
}

type WorkspaceNodeMatchResp struct {
	NodeID      string    `json:"nodeID" binding:"required"`
	ParentID    string    `json:"parentID,omitempty"`
	Path        string    `json:"path" binding:"required"`
	Kind        string    `json:"kind" binding:"required"`
	Name        string    `json:"name" binding:"required"`
	Description string    `json:"description" binding:"required"`
	Tags        []string  `json:"tags" binding:"required"`
	UpdatedAt   time.Time `json:"updatedAt,omitzero" format:"date-time"`
	SizeBytes   *int64    `json:"sizeBytes,omitempty"`
	ItemCount   *int64    `json:"itemCount,omitempty"`
}

// WorkspaceNodeMetaReq updates node description and/or tags without incrementing revision or updated_at.
type WorkspaceNodeMetaReq struct {
	Path        string    `json:"path,omitempty"`
	NodeID      string    `json:"nodeID,omitempty"`
	Description *string   `json:"description,omitempty"`
	Tags        *[]string `json:"tags,omitempty"`
}

// WorkspaceSummaryCountsResp reports Library navigation counts.
type WorkspaceSummaryCountsResp struct {
	All      int64 `json:"all" binding:"required"`
	Document int64 `json:"document" binding:"required"`
	Table    int64 `json:"table" binding:"required"`
}

// WorkspaceTagCountResp reports usage count for one tag across Library nodes.
type WorkspaceTagCountResp struct {
	Name  string `json:"name" binding:"required"`
	Count int64  `json:"count" binding:"required"`
}

// WorkspaceSummaryResp carries lightweight navigation counts and tag directory for the Library sidebar.
type WorkspaceSummaryResp struct {
	Counts WorkspaceSummaryCountsResp `json:"counts" binding:"required"`
	Tags   []WorkspaceTagCountResp    `json:"tags" binding:"required"`
}

// WorkspaceBacklinkItemResp describes one incoming Library reference to a node, table row, or managed file.
type WorkspaceBacklinkItemResp struct {
	SourceKind      string    `json:"sourceKind" binding:"required"`
	SourceNodeID    string    `json:"sourceNodeID" binding:"required"`
	SourcePath      string    `json:"sourcePath" binding:"required"`
	SourceTitle     string    `json:"sourceTitle" binding:"required"`
	SourceRowID     string    `json:"sourceRowID,omitempty"`
	SourceRowTitle  string    `json:"sourceRowTitle,omitempty"`
	SourceFieldName string    `json:"sourceFieldName,omitempty"`
	ReferenceKind   string    `json:"referenceKind" binding:"required" enums:"link,relation,attachment"`
	Excerpt         string    `json:"excerpt" binding:"required"`
	UpdatedAt       time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// WorkspaceBacklinksResp holds one stably paginated page of incoming Library references.
type WorkspaceBacklinksResp struct {
	Items     []WorkspaceBacklinkItemResp `json:"items" binding:"required"`
	Total     int                         `json:"total" binding:"required"`
	HasMore   bool                        `json:"hasMore" binding:"required"`
	NextAfter string                      `json:"nextAfter,omitempty"`
}

// handleWorkspaceBacklinks returns Library-internal incoming references for a node, table row, or managed file.
//
//	@Summary		List workspace backlinks
//	@Description	Return stably paginated Library-internal incoming references for a document/table node, specific table row, or managed file. Requires administrator authority or an API key with workspaceRead.
//	@ID				listWorkspaceBacklinks
//	@Tags			Workspace
//	@Param			targetKind	query	string	true	"Target type"	Enums(node,row,file)
//	@Param			targetID	query	string	true	"Target node ID (node_...) or managed file ID (file_...)"
//	@Param			targetRowID	query	string	false	"Target row ID (row_...), required when targetKind=row and forbidden otherwise"
//	@Param			limit		query	int		false	"Page size (1..100)"	default(50)	minimum(1)	maximum(100)
//	@Param			after		query	string	false	"Opaque cursor from previous page nextAfter"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceBacklinksResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/backlinks [get]
func (s *Service) handleWorkspaceBacklinks(c *gin.Context) {
	limit := 0
	if raw, present := c.GetQueryArray("limit"); present {
		if len(raw) != 1 || raw[0] == "" {
			basehttp.Fail(c, errors.ErrInvalidArgument)
			return
		}
		value, err := strconv.Atoi(raw[0])
		if err != nil || value < 1 || value > 100 {
			basehttp.Fail(c, errors.ErrInvalidArgument)
			return
		}
		limit = value
	}
	page, err := s.workspace.Backlinks(c.Request.Context(), model.WorkspaceBacklinksInput{
		TargetKind:  c.Query("targetKind"),
		TargetID:    c.Query("targetID"),
		TargetRowID: base.WorkspaceRowID(c.Query("targetRowID")),
		Limit:       limit,
		After:       c.Query("after"),
	})
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	items := make([]WorkspaceBacklinkItemResp, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, WorkspaceBacklinkItemResp{
			SourceKind:      item.SourceKind,
			SourceNodeID:    string(item.SourceNodeID),
			SourcePath:      item.SourcePath,
			SourceTitle:     item.SourceTitle,
			SourceRowID:     string(item.SourceRowID),
			SourceRowTitle:  item.SourceRowTitle,
			SourceFieldName: item.SourceFieldName,
			ReferenceKind:   item.ReferenceKind,
			Excerpt:         item.Excerpt,
			UpdatedAt:       item.UpdatedAt,
		})
	}
	basehttp.Success(c, WorkspaceBacklinksResp{
		Items:     items,
		Total:     page.Total,
		HasMore:   page.HasMore,
		NextAfter: page.NextAfter,
	})
}

// handleWorkspaceSummary returns lightweight Library counts and tags.
//
//	@Summary		Get workspace summary
//	@Description	Return document/table counts and sorted tag usage counts for Library navigation. Requires administrator authority or an API key with workspaceRead.
//	@ID				getWorkspaceSummary
//	@Tags			Workspace
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceSummaryResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/summary [get]
func (s *Service) handleWorkspaceSummary(c *gin.Context) {
	summary, err := s.workspace.Summary(c.Request.Context())
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	resp := WorkspaceSummaryResp{
		Counts: WorkspaceSummaryCountsResp{
			All:      summary.Counts.All,
			Document: summary.Counts.Document,
			Table:    summary.Counts.Table,
		},
		Tags: make([]WorkspaceTagCountResp, 0, len(summary.Tags)),
	}
	for _, tag := range summary.Tags {
		resp.Tags = append(resp.Tags, WorkspaceTagCountResp{Name: tag.Name, Count: tag.Count})
	}
	basehttp.Success(c, resp)
}

// handleWorkspaceUpdateMeta updates a node's description and/or tags without incrementing revision or updated_at.
//
//	@Summary		Update workspace node metadata
//	@Description	Update description and/or tags on a document, directory, or table without changing revision or updatedAt. Refreshes lexical search index in the same transaction. Administrator only.
//	@ID				updateWorkspaceNodeMeta
//	@Tags			Workspace
//	@Accept			json
//	@Param			body	body	WorkspaceNodeMetaReq	true	"Metadata update parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceNodeResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/files/meta [patch]
func (s *Service) handleWorkspaceUpdateMeta(c *gin.Context) {
	var in WorkspaceNodeMetaReq
	if !readJSONLimit(c, &in, model.WorkspaceEnvelopeLimit("doc.manage")) {
		return
	}
	v, err := s.workspace.UpdateNodeMeta(c.Request.Context(), model.WorkspaceNodeMetaUpdate{
		Path:        in.Path,
		NodeID:      base.WorkspaceNodeID(in.NodeID),
		Description: in.Description,
		Tags:        in.Tags,
	})
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	resp := workspaceNodeResponse(v)
	resp.Content = nil
	resp.Links = nil
	resp.Refs = nil
	basehttp.Success(c, resp)
}

// handleWorkspaceNodeSearch lists Library nodes without reading content.
//
//	@Summary		List workspace nodes or name matches
//	@Description	List Library nodes with optional case-insensitive substring filter, kind filter, tag filter (repeatable AND), sort order, and nodeID cursor without reading document bodies. Requires administrator authority or an API key with workspaceRead (instance links are denied).
//	@ID				listWorkspaceNodeNameMatches
//	@Tags			Workspace
//	@Param			nameContains	query	string		false	"Literal substring of the suffixless node name"
//	@Param			q				query	string		false	"Alias for nameContains"
//	@Param			kind			query	string		false	"Optional node kind filter"											Enums(directory,document,table,dashboard)
//	@Param			tag				query	[]string	false	"Repeatable tag filter (AND semantics)"								collectionFormat(multi)
//	@Param			sort			query	string		false	"Sort order (defaults to updated_desc when nameContains is empty)"	Enums(updated_desc,name_asc)
//	@Param			after			query	string		false	"Exclusive last returned nodeID cursor"
//	@Param			limit			query	int			false	"Maximum results (1..200)"	default(100)	minimum(1)	maximum(200)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[[]WorkspaceNodeMatchResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/nodes [get]
func (s *Service) handleWorkspaceNodeSearch(c *gin.Context) {
	kind := c.Query("kind")
	queryText := c.Query("nameContains")
	if queryText == "" {
		queryText = c.Query("q")
	}
	tags := c.QueryArray("tag")
	sortMode := c.Query("sort")
	after := base.WorkspaceNodeID(c.Query("after"))
	limit := 100
	if raw, present := c.GetQueryArray("limit"); present {
		value, err := strconv.Atoi(raw[0])
		if err != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument)
			return
		}
		limit = value
	}
	matches, err := s.workspace.FindNodesQuery(c.Request.Context(), model.WorkspaceNodeQuery{
		Kind:         kind,
		NameContains: queryText,
		Tags:         tags,
		Sort:         sortMode,
		After:        after,
		Limit:        limit,
	})
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	out := make([]WorkspaceNodeMatchResp, 0, len(matches))
	for _, match := range matches {
		matchTags := match.Tags
		if matchTags == nil {
			matchTags = []string{}
		}
		out = append(out, WorkspaceNodeMatchResp{
			NodeID:      string(match.NodeID),
			ParentID:    string(match.ParentID),
			Path:        match.Path,
			Kind:        match.Kind,
			Name:        match.Name,
			Description: match.Description,
			Tags:        matchTags,
			UpdatedAt:   match.UpdatedAt,
			SizeBytes:   match.SizeBytes,
			ItemCount:   match.ItemCount,
		})
	}
	basehttp.Success(c, out)
}

// handleWorkspacePatch receives the same raw grammar used by the custom tool.
//
//	@Summary		Apply raw workspace patch
//	@Description	Accept one UTF-8 patch, at most 1 MiB. Request ID is required; Atomic:file defaults to independent complete sections, Atomic:patch commits all sections together. Partial is a normal business receipt and never means every write failed. Cookie writes require same origin.
//	@ID				applyWorkspacePatch
//	@Tags			Workspace
//	@Accept			plain
//	@Param			body	body	string	true	"Complete Begin Patch / Request ID / End Patch envelope"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/files/apply-patch [post]
func (s *Service) handleWorkspacePatch(c *gin.Context) {
	media, _, e := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if e != nil || media != "text/plain" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Expected text/plain"))
		return
	}
	const limit = 1 << 20
	raw, e := io.ReadAll(io.LimitReader(c.Request.Body, limit+1))
	if e != nil {
		tableFailure(c, "invalid_field", "Cannot read patch")
		return
	}
	if len(raw) > limit {
		workspaceError(c, model.WorkspaceLimit("patch", "bytes", int(max(int64(len(raw)), c.Request.ContentLength)), limit))
		return
	}
	r, e := s.workspace.ApplyPatch(c.Request.Context(), string(raw))
	s.workspaceWriteResponse(c, r, e)
}

// handleWorkspaceWriteFile forwards validated HTTP parameters to the shared workspace service.
//
//	@Summary		Update complete workspace document
//	@Description	Guarded UTF-8 save; ifMatch updates and ifNoneMatch:* creates without overwriting. Cookie writes require same origin.
//	@ID				workspaceWriteFile
//	@Tags			Workspace
//	@Accept			json
//	@Param			body	body	WorkspaceFileWriteReq	true	"Workspace operation parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/files [put]
func (s *Service) handleWorkspaceWriteFile(c *gin.Context) {
	var in WorkspaceFileWriteReq
	if !readJSONLimit(c, &in, model.WorkspaceEnvelopeLimit("doc.write")) {
		return
	}
	r, e := s.workspace.WriteFile(c.Request.Context(), workspaceinWorkspaceFileWrite(in))
	s.workspaceWriteResponse(c, r, e)
}

// handleWorkspaceMove forwards validated HTTP parameters to the shared workspace service.
//
//	@Summary		Move workspace node
//	@Description	Move to an absent destination while retaining stable identity. For a confirmed location send ref, ifMatch, expectedPath and destinationParentID together, without path. A moved source or replaced destination fails with path_conflict; select again rather than substituting new guards. Cookie writes require same origin.
//	@ID				workspaceMove
//	@Tags			Workspace
//	@Accept			json
//	@Param			body	body	WorkspaceMoveReq	true	"Workspace operation parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/files/move [post]
func (s *Service) handleWorkspaceMove(c *gin.Context) {
	var raw jsontext.Value
	if !readJSON(c, &raw) {
		return
	}
	var in WorkspaceMoveReq
	var members map[string]jsontext.Value
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil || json.Unmarshal(raw, &members) != nil || members == nil || members["expectedPath"].Kind() == 'n' || members["destinationParentID"].Kind() == 'n' {
		workspaceError(c, model.WorkspaceFailure("invalid_field", "Move parameters must match the declared fields; location guards cannot be null"))
		return
	}
	r, e := s.workspace.Move(c.Request.Context(), workspaceinWorkspaceMove(in))
	s.workspaceWriteResponse(c, r, e)
}

// handleWorkspaceReceipt checks durable facts after a lost response.
//
//	@Summary		Get workspace write receipt
//	@Description	Read the original receipt under current authority, even if an admission path moved. ETags are commit-time facts. A missing receipt does not establish that an uncertain write failed.
//	@ID				readWorkspaceReceipt
//	@Tags			Workspace
//	@Param			requestID	path	string	true	"Original UUIDv7 request ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[WorkspaceWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/workspace/writes/{requestID} [get]
func (s *Service) handleWorkspaceReceipt(c *gin.Context) {
	r, e := s.workspace.Receipt(c.Request.Context(), c.Param("requestID"))
	s.workspaceWriteResponse(c, r, e)
}
