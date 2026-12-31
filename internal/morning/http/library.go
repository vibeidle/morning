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

// LibraryService is the HTTP consumer's business storage boundary.
type LibraryService interface {
	tableResources
	Search(context.Context, model.ContentSearch) (model.ContentSearchResult, error)
	Read(context.Context, model.LibraryTarget) (model.LibraryNodeView, error)
	List(context.Context, model.LibraryTarget, string, int) ([]model.LibraryNodeView, error)
	Summary(context.Context) (model.LibrarySummary, error)
	Backlinks(context.Context, model.LibraryBacklinksInput) (model.LibraryBacklinksPage, error)
	UpdateNodeMeta(context.Context, model.LibraryNodeMetaUpdate) (model.LibraryNodeView, error)
	FindNodes(context.Context, string, int) ([]model.LibraryNodeMatch, error)
	FindNodesByKind(context.Context, string, string, int) ([]model.LibraryNodeMatch, error)
	FindNodesQuery(context.Context, model.LibraryNodeQuery) ([]model.LibraryNodeMatch, error)
	ApplyPatch(context.Context, string) (model.LibraryWriteResult, error)
	WriteFile(context.Context, model.LibraryFileWrite) (model.LibraryWriteResult, error)
	Move(context.Context, model.LibraryMove) (model.LibraryWriteResult, error)
	DeleteSubtree(context.Context, model.LibrarySubtreeDelete, string) (*model.LibrarySubtreePreview, model.LibraryWriteResult, error)
	Receipt(context.Context, string) (model.LibraryWriteResult, error)
	IdentityReferences(context.Context, string, model.Page) ([]model.IdentityReference, error)
	IdentityReferencesMany(context.Context, []string, model.Page) ([]model.IdentityReference, error)
	ResolveRefs(context.Context, []string) (model.LibraryRefs, error)
}

// SetLibrary injects the library before requests are admitted.
func (s *Service) SetLibrary(w LibraryService) {
	s.library = w
}
func (s *Service) requireLibrary(c *gin.Context) {
	if s.library == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

func (s *Service) initLibraryRouter(api *gin.RouterGroup) {
	read := api.Group("/library", s.requireLibraryRead, s.requireLibrary)
	read.POST("/search", s.handleLibrarySearch)
	read.GET("/files", s.handleLibraryRead)
	read.GET("/files/list", s.handleLibraryList)
	read.GET("/nodes", s.handleLibraryNodeSearch)
	read.GET("/summary", s.handleLibrarySummary)
	read.GET("/backlinks", s.handleLibraryBacklinks)

	write := api.Group("/library", s.requireAdmin, s.requireLibrary)
	write.POST("/files/apply-patch", s.handleLibraryPatch)
	write.PUT("/files", s.handleLibraryWriteFile)
	write.PATCH("/files/meta", s.handleLibraryUpdateMeta)
	write.POST("/files/move", s.handleLibraryMove)
	write.DELETE("/files/subtree", s.handleLibraryDeleteSubtree)
	write.GET("/writes/:requestID", s.handleLibraryReceipt)

	s.initTableRouter(read, write)
}
func libraryTarget(c *gin.Context) model.LibraryTarget {
	if id := c.Query("nodeID"); id != "" {
		return model.LibraryTarget{Path: c.Query("path"), Ref: &model.LibraryBinding{NodeID: base.LibraryNodeID(id)}}
	}
	return model.LibraryTarget{Path: c.Query("path")}
}
func libraryError(c *gin.Context, err error) {
	if e, ok := err.(*model.LibraryError); ok {
		desc := errors.Describe(e.PublicDefinition())
		status := errhttp.Status(desc.Kind)
		code := desc.Code
		if e.Code != "" {
			code = "library." + e.Code
		}
		c.Abort()
		basehttp.Write(c, status, basehttp.Response{Code: code, Message: e.Message, Data: libraryoutLibraryError(*e)})
		return
	}
	basehttp.Fail(c, err)
}
func (s *Service) publicLibraryError(err error) error {
	return model.LibraryPublicError(err)
}

func (s *Service) libraryWriteResponse(c *gin.Context, r model.LibraryWriteResult, err error) {
	if err != nil {
		err = s.publicLibraryError(err)
		if _, business := err.(*model.LibraryError); !business && r.RequestID != "" && (r.Status == "partial" || r.Status == "in_progress" || r.Status == "outcome_unknown") {
			basehttp.FailData(c, errors.ErrInternal.New("Write outcome requires receipt verification"), libraryoutLibraryWriteResult(r))
			return
		}
		libraryError(c, err)
		return
	}
	basehttp.Success(c, libraryoutLibraryWriteResult(r))
}

// LibraryNodeResp is a displayed node without persistence internals.
type LibraryNodeResp struct {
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
	Links []LibraryLinkResp `json:"links,omitempty"`
	// Refs contains deduplicated reference summaries for links and channel URIs in this document.
	Refs *LibraryRefsResp `json:"refs,omitempty"`
}

func libraryNodeResponse(v model.LibraryNodeView) LibraryNodeResp {
	tags := model.DecodeLibraryTags(v.Node.Tags)
	if tags == nil {
		tags = []string{}
	}
	out := LibraryNodeResp{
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
		Links:       []LibraryLinkResp{},
		Refs:        libraryRefsResponse(v.Refs),
	}
	if v.Node.Kind == "document" || v.Node.Kind == "dashboard" {
		out.Content = new(v.Node.Content)
	}
	if v.Definition != nil {
		out.Definition = new(tableReadResponse(*v.Definition))
	}
	for _, l := range v.Links {
		out.Links = append(out.Links, libraryoutLibraryLink(l))
	}
	return out
}

// handleLibraryRead reads the current displayed representation.
//
//	@Summary		Get library node
//	@Description	Read displayed Markdown or bounded table metadata. Requires administrator authority or an API key with libraryRead (instance links are denied); missing paths do not create nodes or start execution.
//	@ID				readLibraryNode
//	@Tags			Library
//	@Param			path	query	string	false	"Absolute virtual path; mutually exclusive with nodeID"
//	@Param			nodeID	query	string	false	"Accepted stable node identity; mutually exclusive with path"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryNodeResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/files [get]
func (s *Service) handleLibraryRead(c *gin.Context) {
	v, e := s.library.Read(c.Request.Context(), libraryTarget(c))
	if e != nil {
		libraryError(c, s.publicLibraryError(e))
		return
	}
	basehttp.Success(c, libraryNodeResponse(v))
}

// handleLibraryList reads a bounded direct-child page.
//
//	@Summary		List library directory
//	@Description	List at most 100 direct children in name order under administrator authority or an API key with libraryRead (instance links are denied). Reading never creates folders or tables.
//	@ID				listLibraryNodes
//	@Tags			Library
//	@Param			path	query	string	true	"Absolute directory path"
//	@Param			after	query	string	false	"Exclusive last child name"
//	@Param			limit	query	int		false	"Page size, default 100"	minimum(1)	maximum(100)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[[]LibraryNodeResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/files/list [get]
func (s *Service) handleLibraryList(c *gin.Context) {
	limit := 100
	if raw := c.Query("limit"); raw != "" {
		v, e := strconv.Atoi(raw)
		if e != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument)
			return
		}
		limit = v
	}
	rows, e := s.library.List(c.Request.Context(), libraryTarget(c), c.Query("after"), limit)
	if e != nil {
		libraryError(c, s.publicLibraryError(e))
		return
	}
	out := []LibraryNodeResp{}
	for _, v := range rows {
		item := libraryNodeResponse(v)
		item.Content = nil
		item.Links = nil
		item.Refs = nil
		out = append(out, item)
	}
	basehttp.Success(c, out)
}

type LibraryNodeMatchResp struct {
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

// LibraryNodeMetaReq updates node description and/or tags without incrementing revision or updated_at.
type LibraryNodeMetaReq struct {
	Path        string    `json:"path,omitempty"`
	NodeID      string    `json:"nodeID,omitempty"`
	Description *string   `json:"description,omitempty"`
	Tags        *[]string `json:"tags,omitempty"`
}

// LibrarySummaryCountsResp reports Library navigation counts.
type LibrarySummaryCountsResp struct {
	All      int64 `json:"all" binding:"required"`
	Document int64 `json:"document" binding:"required"`
	Table    int64 `json:"table" binding:"required"`
}

// LibraryTagCountResp reports usage count for one tag across Library nodes.
type LibraryTagCountResp struct {
	Name  string `json:"name" binding:"required"`
	Count int64  `json:"count" binding:"required"`
}

// LibrarySummaryResp carries lightweight navigation counts and tag directory for the Library sidebar.
type LibrarySummaryResp struct {
	Counts LibrarySummaryCountsResp `json:"counts" binding:"required"`
	Tags   []LibraryTagCountResp    `json:"tags" binding:"required"`
}

// LibraryBacklinkItemResp describes one incoming Library reference to a node, table row, or managed file.
type LibraryBacklinkItemResp struct {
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

// LibraryBacklinksResp holds one stably paginated page of incoming Library references.
type LibraryBacklinksResp struct {
	Items     []LibraryBacklinkItemResp `json:"items" binding:"required"`
	Total     int                       `json:"total" binding:"required"`
	HasMore   bool                      `json:"hasMore" binding:"required"`
	NextAfter string                    `json:"nextAfter,omitempty"`
}

// handleLibraryBacklinks returns Library-internal incoming references for a node, table row, or managed file.
//
//	@Summary		List library backlinks
//	@Description	Return stably paginated Library-internal incoming references for a document/table node, specific table row, or managed file. Requires administrator authority or an API key with libraryRead.
//	@ID				listLibraryBacklinks
//	@Tags			Library
//	@Param			targetKind	query	string	true	"Target type"	Enums(node,row,file)
//	@Param			targetID	query	string	true	"Target node ID (node_...) or managed file ID (file_...)"
//	@Param			targetRowID	query	string	false	"Target row ID (row_...), required when targetKind=row and forbidden otherwise"
//	@Param			limit		query	int		false	"Page size (1..100)"	default(50)	minimum(1)	maximum(100)
//	@Param			after		query	string	false	"Opaque cursor from previous page nextAfter"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryBacklinksResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/backlinks [get]
func (s *Service) handleLibraryBacklinks(c *gin.Context) {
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
	page, err := s.library.Backlinks(c.Request.Context(), model.LibraryBacklinksInput{
		TargetKind:  c.Query("targetKind"),
		TargetID:    c.Query("targetID"),
		TargetRowID: base.LibraryRowID(c.Query("targetRowID")),
		Limit:       limit,
		After:       c.Query("after"),
	})
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	items := make([]LibraryBacklinkItemResp, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, LibraryBacklinkItemResp{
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
	basehttp.Success(c, LibraryBacklinksResp{
		Items:     items,
		Total:     page.Total,
		HasMore:   page.HasMore,
		NextAfter: page.NextAfter,
	})
}

// handleLibrarySummary returns lightweight Library counts and tags.
//
//	@Summary		Get library summary
//	@Description	Return document/table counts and sorted tag usage counts for Library navigation. Requires administrator authority or an API key with libraryRead.
//	@ID				getLibrarySummary
//	@Tags			Library
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibrarySummaryResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/summary [get]
func (s *Service) handleLibrarySummary(c *gin.Context) {
	summary, err := s.library.Summary(c.Request.Context())
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	resp := LibrarySummaryResp{
		Counts: LibrarySummaryCountsResp{
			All:      summary.Counts.All,
			Document: summary.Counts.Document,
			Table:    summary.Counts.Table,
		},
		Tags: make([]LibraryTagCountResp, 0, len(summary.Tags)),
	}
	for _, tag := range summary.Tags {
		resp.Tags = append(resp.Tags, LibraryTagCountResp{Name: tag.Name, Count: tag.Count})
	}
	basehttp.Success(c, resp)
}

// handleLibraryUpdateMeta updates a node's description and/or tags without incrementing revision or updated_at.
//
//	@Summary		Update library node metadata
//	@Description	Update description and/or tags on a document, directory, or table without changing revision or updatedAt. Refreshes lexical search index in the same transaction. Administrator only.
//	@ID				updateLibraryNodeMeta
//	@Tags			Library
//	@Accept			json
//	@Param			body	body	LibraryNodeMetaReq	true	"Metadata update parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryNodeResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/files/meta [patch]
func (s *Service) handleLibraryUpdateMeta(c *gin.Context) {
	var in LibraryNodeMetaReq
	if !readJSONLimit(c, &in, model.LibraryEnvelopeLimit("doc.manage")) {
		return
	}
	v, err := s.library.UpdateNodeMeta(c.Request.Context(), model.LibraryNodeMetaUpdate{
		Path:        in.Path,
		NodeID:      base.LibraryNodeID(in.NodeID),
		Description: in.Description,
		Tags:        in.Tags,
	})
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	resp := libraryNodeResponse(v)
	resp.Content = nil
	resp.Links = nil
	resp.Refs = nil
	basehttp.Success(c, resp)
}

// handleLibraryNodeSearch lists Library nodes without reading content.
//
//	@Summary		List library nodes or name matches
//	@Description	List Library nodes with optional case-insensitive substring filter, kind filter, tag filter (repeatable AND), sort order, and nodeID cursor without reading document bodies. Requires administrator authority or an API key with libraryRead (instance links are denied).
//	@ID				listLibraryNodeNameMatches
//	@Tags			Library
//	@Param			nameContains	query	string		false	"Literal substring of the suffixless node name"
//	@Param			q				query	string		false	"Alias for nameContains"
//	@Param			kind			query	string		false	"Optional node kind filter"											Enums(directory,document,table,dashboard)
//	@Param			tag				query	[]string	false	"Repeatable tag filter (AND semantics)"								collectionFormat(multi)
//	@Param			sort			query	string		false	"Sort order (defaults to updated_desc when nameContains is empty)"	Enums(updated_desc,name_asc)
//	@Param			after			query	string		false	"Exclusive last returned nodeID cursor"
//	@Param			limit			query	int			false	"Maximum results (1..200)"	default(100)	minimum(1)	maximum(200)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[[]LibraryNodeMatchResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/nodes [get]
func (s *Service) handleLibraryNodeSearch(c *gin.Context) {
	kind := c.Query("kind")
	queryText := c.Query("nameContains")
	if queryText == "" {
		queryText = c.Query("q")
	}
	tags := c.QueryArray("tag")
	sortMode := c.Query("sort")
	after := base.LibraryNodeID(c.Query("after"))
	limit := 100
	if raw, present := c.GetQueryArray("limit"); present {
		value, err := strconv.Atoi(raw[0])
		if err != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument)
			return
		}
		limit = value
	}
	matches, err := s.library.FindNodesQuery(c.Request.Context(), model.LibraryNodeQuery{
		Kind:         kind,
		NameContains: queryText,
		Tags:         tags,
		Sort:         sortMode,
		After:        after,
		Limit:        limit,
	})
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	out := make([]LibraryNodeMatchResp, 0, len(matches))
	for _, match := range matches {
		matchTags := match.Tags
		if matchTags == nil {
			matchTags = []string{}
		}
		out = append(out, LibraryNodeMatchResp{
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

// handleLibraryPatch receives the same raw grammar used by the custom tool.
//
//	@Summary		Apply raw library patch
//	@Description	Accept one UTF-8 patch, at most 1 MiB. Request ID is required; Atomic:file defaults to independent complete sections, Atomic:patch commits all sections together. Partial is a normal business receipt and never means every write failed. Cookie writes require same origin.
//	@ID				applyLibraryPatch
//	@Tags			Library
//	@Accept			plain
//	@Param			body	body	string	true	"Complete Begin Patch / Request ID / End Patch envelope"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/files/apply-patch [post]
func (s *Service) handleLibraryPatch(c *gin.Context) {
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
		libraryError(c, model.LibraryLimit("patch", "bytes", int(max(int64(len(raw)), c.Request.ContentLength)), limit))
		return
	}
	r, e := s.library.ApplyPatch(c.Request.Context(), string(raw))
	s.libraryWriteResponse(c, r, e)
}

// handleLibraryWriteFile forwards validated HTTP parameters to the shared library service.
//
//	@Summary		Update complete library document
//	@Description	Guarded UTF-8 save; ifMatch updates and ifNoneMatch:* creates without overwriting. Cookie writes require same origin.
//	@ID				libraryWriteFile
//	@Tags			Library
//	@Accept			json
//	@Param			body	body	LibraryFileWriteReq	true	"Library operation parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/files [put]
func (s *Service) handleLibraryWriteFile(c *gin.Context) {
	var in LibraryFileWriteReq
	if !readJSONLimit(c, &in, model.LibraryEnvelopeLimit("doc.write")) {
		return
	}
	r, e := s.library.WriteFile(c.Request.Context(), libraryinLibraryFileWrite(in))
	s.libraryWriteResponse(c, r, e)
}

// handleLibraryMove forwards validated HTTP parameters to the shared library service.
//
//	@Summary		Move library node
//	@Description	Move to an absent destination while retaining stable identity. For a confirmed location send ref, ifMatch, expectedPath and destinationParentID together, without path. A moved source or replaced destination fails with path_conflict; select again rather than substituting new guards. Cookie writes require same origin.
//	@ID				libraryMove
//	@Tags			Library
//	@Accept			json
//	@Param			body	body	LibraryMoveReq	true	"Library operation parameters"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/files/move [post]
func (s *Service) handleLibraryMove(c *gin.Context) {
	var raw jsontext.Value
	if !readJSON(c, &raw) {
		return
	}
	var in LibraryMoveReq
	var members map[string]jsontext.Value
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil || json.Unmarshal(raw, &members) != nil || members == nil || members["expectedPath"].Kind() == 'n' || members["destinationParentID"].Kind() == 'n' {
		libraryError(c, model.LibraryFailure("invalid_field", "Move parameters must match the declared fields; location guards cannot be null"))
		return
	}
	r, e := s.library.Move(c.Request.Context(), libraryinLibraryMove(in))
	s.libraryWriteResponse(c, r, e)
}

// handleLibraryReceipt checks durable facts after a lost response.
//
//	@Summary		Get library write receipt
//	@Description	Read the original receipt under current authority, even if an admission path moved. ETags are commit-time facts. A missing receipt does not establish that an uncertain write failed.
//	@ID				readLibraryReceipt
//	@Tags			Library
//	@Param			requestID	path	string	true	"Original UUIDv7 request ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LibraryWriteResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/library/writes/{requestID} [get]
func (s *Service) handleLibraryReceipt(c *gin.Context) {
	r, e := s.library.Receipt(c.Request.Context(), c.Param("requestID"))
	s.libraryWriteResponse(c, r, e)
}
