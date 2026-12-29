package http

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const pluginViewCallWriteTimeout = 190 * time.Second

// PluginViewService serves installed plugin views without view sessions; every call rechecks live authority and visibility.
type PluginViewService interface {
	ViewDocument(context.Context, string, string, string, string) (*pluginview.PreparedDocument, error)
	CallView(context.Context, string, string, string, jsontext.Value) (string, error)
	CheckActive(context.Context, string) error
	ResolveViewPackage(context.Context, string) (model.PluginViewPackage, error)
	ViewConfig(context.Context, string) (model.PluginViewConfig, error)
	ListViewCatalog(context.Context) ([]model.PluginViewCatalogItem, error)
	ListViewCatalogWithOrder(context.Context) (model.PluginViewCatalogResult, error)
	GetBoard(context.Context, string, string) (model.PluginBoardResult, error)
}

// ViewService serves Channel views and view state with per-request Channel authorization.
type ViewService interface {
	ChannelDocument(context.Context, base.ChannelID, string) (*pluginview.PreparedDocument, error)
	ChannelFile(context.Context, base.ChannelID, string, string) (model.ChannelViewFile, error)
	GetKV(context.Context, string, string) (model.KVEntry, error)
	ListKV(context.Context, string) ([]model.KVEntry, bool, error)
	ListKVPage(context.Context, string, model.KVListOptions) (model.KVListResult, error)
	PutKV(context.Context, string, string, string, int64) (model.KVEntry, error)
	PutKVOverwrite(context.Context, string, string, string) (model.KVEntry, error)
	DeleteKV(context.Context, string, string, int64) (model.KVEntry, error)
	PatchKV(context.Context, string, []model.KVPatchOp) ([]model.KVPatchItemResult, error)
}

// SetPluginViews injects the installed-package view host before serving requests.
func (s *Service) SetPluginViews(v PluginViewService) { s.pluginViews = v }

// initViewRouter registers stateless view routes on the shared authenticated group.
// Plugin routes authorize per package visibility and viewerCallable; Channel and state routes authorize per Channel grant.
func (s *Service) initViewRouter(api *gin.RouterGroup) {
	views := api.Group("/views")
	requirePluginViews := func(c *gin.Context) {
		if p := auth.FromContext(c.Request.Context()); p == nil || (!p.IsAdmin() && !p.CanViewWorkspacePlugins()) {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("Workspace view access is required"))
			return
		}
		if s.pluginViews == nil {
			basehttp.Fail(c, errors.ErrUnavailable.New("Plugin views are unavailable"))
			return
		}
		c.Next()
	}
	views.GET("/plugins", requirePluginViews, s.requestTimeout, s.handleListPluginViews)
	plugins := views.Group("/plugin", requirePluginViews)
	plugins.GET("/:name/:entryID/:sha", s.requestTimeout, s.handlePluginViewDocument)
	plugins.POST("/:name/call", s.handlePluginViewCall)
	plugins.GET("/:name/config", s.requestTimeout, s.handlePluginViewConfig)
	channels := views.Group("/channel", s.requireViews)
	channels.GET("/:channelID/file", s.fileTransfer, s.handleChannelViewFile)
	channels.GET("/:channelID/:sha", s.requestTimeout, s.handleChannelViewDocument)
	channels.POST("/:channelID/call", s.handleChannelViewCall)
	kv := views.Group("/kv", s.requireViews, s.requestTimeout)
	kv.GET("", s.handleGetViewState)
	kv.PUT("", s.handlePutViewState)
	kv.PATCH("", s.handlePatchViewState)
	kv.DELETE("", s.handleDeleteViewState)
}

func (s *Service) pluginViewContext(c *gin.Context) (context.Context, bool) {
	p := auth.FromContext(c.Request.Context())
	if p != nil && p.IsAdmin() && s.catalog != nil {
		return s.catalogContext(c)
	}
	return c.Request.Context(), true
}

func (s *Service) requireViews(c *gin.Context) {
	if s.views == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Views are unavailable"))
		return
	}
	c.Next()
}

// writeViewDocument sends a sandboxed document that cannot run on the console origin, even when opened top-level.
func writeViewDocument(c *gin.Context, document *pluginview.PreparedDocument, scheme string, inlineKit bool) {
	if document == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Cannot prepare Web view"))
		return
	}
	scheme = pluginview.NormalizeScheme(scheme)
	useGzip := acceptsGzipEncoding(c.GetHeader("Accept-Encoding"))
	etag := document.ETag(scheme, inlineKit, useGzip)
	c.Header("Cache-Control", "private, no-cache")
	c.Header("ETag", etag)
	c.Header("Vary", "Accept-Encoding")
	if ifNoneMatchMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	nonce := document.Nonce()
	c.Header("Content-Security-Policy", pluginview.Policy(nonce))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Type", "text/html; charset=utf-8")
	if useGzip {
		gzBytes, err := document.Gzipped(scheme, inlineKit)
		if err != nil {
			basehttp.Fail(c, errors.ErrInternal.Wrap(err, "Cannot compress Web view"))
			return
		}
		c.Header("Content-Encoding", "gzip")
		c.Header("Content-Length", strconv.Itoa(len(gzBytes)))
		c.Status(http.StatusOK)
		if c.Request.Method != http.MethodHead {
			_, _ = c.Writer.Write(gzBytes)
		}
		return
	}
	opts := pluginview.RenderOptions{
		Nonce:     nonce,
		Scheme:    scheme,
		InlineKit: inlineKit,
	}
	c.Header("Content-Length", strconv.Itoa(document.ContentLengthWithOptions(opts)))
	c.Status(http.StatusOK)
	if c.Request.Method != http.MethodHead {
		_, _ = document.WriteResponseWithOptions(c.Writer, opts)
	}
}

// PluginViewURI selects one declared page or panel in an installed package by its whole-package UI snapshot digest.
type PluginViewURI struct {
	Name    string `uri:"name" binding:"required,max=128"`
	EntryID string `uri:"entryID" binding:"required,max=64"`
	SHA     string `uri:"sha" binding:"required,len=64,hexadecimal,lowercase"`
}

// PluginViewQuery holds optional query parameters for GET /api/v1/views/plugin/{name}/{entryID}/{sha}.
type PluginViewQuery struct {
	Reference string `form:"reference"`
	Scheme    string `form:"scheme" binding:"omitempty,oneof=light dark"`
	InlineKit bool   `form:"inlineKit"`
}

// handlePluginViewDocument serves the installed UI page or panel document named by entryID and its whole-package digest.
//
//	@Summary		Get a plugin view document
//	@Description	Administrator only, checked on every request; there is no view session. entryID must match a declared ui.pages or ui.panels id, and sha must equal the whole-package UI digest from GET /api/v1/plugins?management=true (ui.digest); when the package UI snapshot changed it returns 409, and the client reloads with the new digest. Optional reference is the original morning://plugins/<package>/pages/<pageID>/<poolNodeID>/... URI and is validated against the page's reference schema and current pool. Optional scheme selects the initial first-frame color-scheme (light or dark, defaulting to light) injected into @layer morning-base without reloading on subsequent theme switches. Optional inlineKit=1 inlines bridge.js, morning-kit runtime, and kit.css directly instead of referencing immutable /assets/view-kit/{sha8}/ assets. Snapshot assets (including .ts, .tsx, .jsx and imported .css) are bundled without filesystem or network resolution, deduplicated per (package, entryID, digest) and cached within a bounded LRU byte budget. Responses use a stable per-process nonce, pre-compressed gzip when accepted, strong ETag with 304 Not Modified revalidation, private no-cache caching, and the unified opaque-origin view CSP: sandbox allow-scripts (no allow-same-origin), default-src * data: blob:, script-src 'nonce-<nonce>' 'wasm-unsafe-eval' (no blob: in script-src), style-src * 'unsafe-inline' data: blob:, img-src/media-src/font-src/connect-src * data: blob:, worker-src blob:, object-src 'none', form-action 'none', frame-src 'none', base-uri 'none', frame-ancestors 'self', plus nosniff and no-referrer, including when opened top-level.
//	@ID				getPluginViewDocument
//	@Tags			Tool
//	@Param			name		path	string	true	"Installed package name"
//	@Param			entryID		path	string	true	"Declared ui.pages or ui.panels id"
//	@Param			sha			path	string	true	"Current whole-package UI digest: 64 lowercase hex characters"
//	@Param			reference	query	string	false	"Original morning://plugins/<package>/pages/<pageID>/... URI"
//	@Param			scheme		query	string	false	"Initial color scheme for first-frame paint; defaults to light"	Enums(light,dark)	default(light)
//	@Param			inlineKit	query	boolean	false	"Inline bridge and morning-kit assets instead of loading immutable /assets/view-kit assets"
//	@Produce		json
//	@Failure		default	{object}	basehttp.Response
//	@Failure		409		{object}	basehttp.Response	"The view changed; reload with the current digest"
//	@Produce		text/html
//	@Success		200	"Sandboxed bundled view document"
//	@Success		304	"Unchanged view document matching If-None-Match"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/plugin/{name}/{entryID}/{sha} [get]
func (s *Service) handlePluginViewDocument(c *gin.Context) {
	var uri PluginViewURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("A package name, entry ID and 64 lowercase hex digest are required"))
		return
	}
	var query PluginViewQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("scheme must be light or dark"))
		return
	}
	ctx, ok := s.pluginViewContext(c)
	if !ok {
		return
	}
	document, err := s.pluginViews.ViewDocument(ctx, uri.Name, uri.EntryID, uri.SHA, query.Reference)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	writeViewDocument(c, document, query.Scheme, query.InlineKit)
}

// PluginViewCallReq selects one named handler exported by ui.server; the package comes from the path, never from the message.
type PluginViewCallReq struct {
	// Name is a named export of the package's ui.server entry module (never "default").
	Name string `json:"name" binding:"required"`
	// Args is the handler's JSON object input.
	Args jsontext.Value `json:"args" binding:"required" swaggertype:"object" extensions:"x-json-value"`
	// Reference is the original morning://plugins/<package>/pages/<pageID>/<poolNodeID>/... URI the view was opened with, if any.
	Reference string `json:"reference,omitempty"`
}

// PluginViewNameURI selects an installed package.
type PluginViewNameURI struct {
	Name string `uri:"name" binding:"required,max=128"`
}

// handlePluginViewCall executes a named handler exported by the plugin's ui.server module.
//
//	@Summary		Call a plugin ui.server handler
//	@Description	Checks credential and plugin visibility on every request; there is no view session, so revoking the credential denies the next call. The package must be installed, enabled, and declare ui.server. Only a named export of ui.server runs (never "default" or package tools/catalog operations); non-admin workspace viewers may call only handlers declaring explicit viewerCallable: true on workspace-visible plugins, while X-Morning-View-Scope: write=0 independently enforces readOnly: true in read-only slots and screenshot mode. A reference is revalidated against the page's reference schema and the current pool and supplied as morning.context.view. A package update cancels in-flight calls. Execution has a 185-second budget; uncertain writes are never replayed.
//	@ID				callPluginView
//	@Tags			Tool
//	@Param			name	path	string				true	"Installed package name"
//	@Param			body	body	PluginViewCallReq	true	"ui.server handler name and JSON object input"
//	@Accept			json
//	@Produce		json
//	@Success		200		{object}	SuccessResp[CallFunctionResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/plugin/{name}/call [post]
func (s *Service) handlePluginViewCall(c *gin.Context) {
	var uri PluginViewNameURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("A package name is required"))
		return
	}
	if p := auth.FromContext(c.Request.Context()); p != nil && !p.IsAdmin() {
		pkg, err := s.pluginViews.ResolveViewPackage(c.Request.Context(), uri.Name)
		if err != nil {
			if errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable) {
				basehttp.Fail(c, errors.ErrPermissionDenied.New("Administrator access is required for this plugin"))
				return
			}
			basehttp.Fail(c, err)
			return
		}
		if pkg.Row.EffectiveVisibility(pkg.Manifest) != model.PluginVisibilityWorkspace {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("Administrator access is required for this plugin"))
			return
		}
	}
	var in PluginViewCallReq
	if !readJSON(c, &in) {
		return
	}
	ctx, ok := s.pluginViewContext(c)
	if !ok {
		return
	}
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Now().Add(pluginViewCallWriteTimeout))
	out, err := s.pluginViews.CallView(ctx, uri.Name, in.Name, in.Reference, in.Args)
	_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err != nil {
		workspaceError(c, s.publicWorkspaceError(err))
		return
	}
	basehttp.Success(c, CallFunctionResp{Output: out})
}

// PluginViewConfigResp returns the role-filtered, secret-free configuration visible to a plugin view.
type PluginViewConfigResp struct {
	Name        string            `json:"name" binding:"required"`
	Config      jsontext.Value    `json:"config" binding:"required" swaggertype:"object"`
	Templates   map[string]string `json:"templates,omitempty"`
	NeedsConfig bool              `json:"needsConfig" binding:"required"`
}

// handlePluginViewConfig returns role-filtered configuration for a plugin view without exposing writeOnly keys.
//
//	@Summary		Get plugin view configuration
//	@Description	Return role-filtered configuration for an enabled plugin package. writeOnly keys are never returned. Non-administrators receive only keys marked x-morning-public: true on workspace-visible packages.
//	@ID				getPluginViewConfig
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed package name"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginViewConfigResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/plugin/{name}/config [get]
func (s *Service) handlePluginViewConfig(c *gin.Context) {
	var uri PluginViewNameURI
	if c.ShouldBindUri(&uri) != nil || !id.ValidPackageName(uri.Name) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("A valid package name is required"))
		return
	}
	ctx, ok := s.pluginViewContext(c)
	if !ok {
		return
	}
	cfg, err := s.pluginViews.ViewConfig(ctx, uri.Name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginViewConfigResp{Name: cfg.Name, Config: cfg.Config, Templates: cfg.Templates, NeedsConfig: cfg.NeedsConfig})
}

// PluginViewCatalogItemResp exposes minimal UI metadata for a visible enabled plugin package.
type PluginViewCatalogItemResp struct {
	Name           string                    `json:"name" binding:"required"`
	Title          string                    `json:"title,omitempty"`
	Titles         map[string]string         `json:"titles,omitempty"`
	Icon           *PluginIconResp           `json:"icon,omitempty"`
	Description    string                    `json:"description" binding:"required"`
	Descriptions   map[string]string         `json:"descriptions,omitempty"`
	Version        string                    `json:"version"`
	Permissions    []string                  `json:"permissions,omitempty"`
	RiskLevel      string                    `json:"riskLevel" binding:"required" enums:"declarative,sandboxed,standard,elevated"`
	Visibility     string                    `json:"visibility" binding:"required"`
	Origin         string                    `json:"origin,omitempty"`
	UI             *PluginUISummaryResp      `json:"ui,omitzero"`
	PinnedPages    []string                  `json:"pinnedPages,omitempty"`
	AcceptedMounts *PluginAcceptedMountsResp `json:"acceptedMounts,omitempty"`
	ViewError      string                    `json:"viewError,omitempty"`
}

// PluginViewCatalogResp lists visible enabled plugin views for the current caller.
type PluginViewCatalogResp struct {
	Items        []PluginViewCatalogItemResp `json:"items" binding:"required"`
	SidebarOrder []string                    `json:"sidebarOrder,omitempty"`
}

// handleListPluginViews lists minimal UI metadata for enabled plugin views visible to the caller.
//
//	@Summary		List visible plugin views
//	@Description	Return minimal UI metadata (pages, panels, actions, permissions, and UI digest) plus host sidebarOrder for enabled plugin packages visible to the current caller. Non-administrators with workspaceRead or Channel read access receive only workspace-visible packages without admin configuration or writeOnly metadata.
//	@ID				listPluginViews
//	@Tags			Tool
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginViewCatalogResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/plugins [get]
func (s *Service) handleListPluginViews(c *gin.Context) {
	ctx, ok := s.pluginViewContext(c)
	if !ok {
		return
	}
	res, err := s.pluginViews.ListViewCatalogWithOrder(ctx)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]PluginViewCatalogItemResp, 0, len(res.Items))
	for _, row := range res.Items {
		items = append(items, PluginViewCatalogItemResp{
			Name:           row.Name,
			Title:          row.Title,
			Titles:         row.Titles,
			Icon:           pluginIconResp(row.Icon),
			Description:    row.Description,
			Descriptions:   row.Descriptions,
			Version:        row.Version,
			Permissions:    row.Permissions,
			RiskLevel:      row.RiskLevel,
			Visibility:     row.Visibility,
			Origin:         row.Origin,
			UI:             pluginUISummaryResp(row.UI),
			PinnedPages:    row.PinnedPages,
			AcceptedMounts: pluginAcceptedMountsResp(row.AcceptedMounts),
			ViewError:      row.ViewError,
		})
	}
	basehttp.Success(c, PluginViewCatalogResp{Items: items, SidebarOrder: res.SidebarOrder})
}

// ChannelViewURI selects a Channel view by its declared document digest.
type ChannelViewURI struct {
	ChannelID string `uri:"channelID" binding:"required"`
	SHA       string `uri:"sha" binding:"required"`
}

// ChannelViewQuery holds optional query parameters for GET /api/v1/views/channel/{channelID}/{sha}.
type ChannelViewQuery struct {
	Scheme    string `form:"scheme" binding:"omitempty,oneof=light dark"`
	InlineKit bool   `form:"inlineKit"`
}

// handleChannelViewDocument serves a Channel's declared single-document view.
//
//	@Summary		Get a Channel view document
//	@Description	Requires read access to the Channel, checked on every request; there is no view session. sha must equal uiManifest.ui.sha256 from GET /api/v1/channels/{channelID}; otherwise 409 (a remote Channel refreshes its current UI manifest resource through its owner first). Optional scheme selects the initial first-frame color-scheme (light or dark, defaulting to light) injected into @layer morning-base without reloading on subsequent theme switches. Optional inlineKit=1 inlines bridge.js, morning-kit runtime, and kit.css directly instead of referencing immutable /assets/view-kit/{sha8}/ assets. The document is read through the Channel's own per-Channel file route, locally or across links, and its SHA-256 is verified before use: bytes that do not match return 502 and are never served or cached. Verified raw bytes are cached on disk by digest only and re-verified before the host bridge and layered base/morning-kit styles are injected. Responses use a stable per-process nonce, pre-compressed gzip when accepted, strong ETag with 304 Not Modified revalidation, private no-cache caching, and the unified opaque-origin view CSP: sandbox allow-scripts (no allow-same-origin), default-src * data: blob:, script-src 'nonce-<nonce>' 'wasm-unsafe-eval' (no blob: in script-src), style-src * 'unsafe-inline' data: blob:, img-src/media-src/font-src/connect-src * data: blob:, worker-src blob:, object-src 'none', form-action 'none', frame-src 'none', base-uri 'none', frame-ancestors 'self', plus nosniff and no-referrer.
//	@ID				getChannelViewDocument
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel ID"
//	@Param			sha			path	string	true	"Declared document SHA-256: 64 lowercase hex characters"
//	@Param			scheme		query	string	false	"Initial color scheme for first-frame paint; defaults to light"	Enums(light,dark)	default(light)
//	@Param			inlineKit	query	boolean	false	"Inline bridge and morning-kit assets instead of loading immutable /assets/view-kit assets"
//	@Produce		json
//	@Failure		default	{object}	basehttp.Response
//	@Failure		403		{object}	basehttp.Response	"No read access to the Channel"
//	@Failure		404		{object}	basehttp.Response	"Channel or custom view not found"
//	@Failure		409		{object}	basehttp.Response	"The view changed; reload with the current digest"
//	@Failure		502		{object}	basehttp.Response	"The Channel served bytes that do not match the digest"
//	@Produce		text/html
//	@Success		200	"Sandboxed Channel view document"
//	@Success		304	"Unchanged view document matching If-None-Match"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/channel/{channelID}/{sha} [get]
func (s *Service) handleChannelViewDocument(c *gin.Context) {
	var uri ChannelViewURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	var query ChannelViewQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("scheme must be light or dark"))
		return
	}
	document, err := s.views.ChannelDocument(c.Request.Context(), base.ChannelID(uri.ChannelID), uri.SHA)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	writeViewDocument(c, document, query.Scheme, query.InlineKit)
}

// handleChannelViewFile returns one Channel file for bridge.files.get.
//
//	@Summary		Get a Channel view file
//	@Description	Requires read access to the Channel, checked on every request. ref is a valid media://file_<uuidv7> reference read through the Channel's own per-Channel file route (including offline backup fallback), locally or across links. A reference declared in uiManifest.ui (document or assets) must be requested with its declared sha256; any supplied sha256 is verified and cached on disk by digest before a byte is returned (502 otherwise, at most 64 MiB). The response is an attachment with Content-Security-Policy sandbox; default-src 'none' and nosniff, so opening it directly never runs scripts. The parent frame hands the bytes to the view as a Blob.
//	@ID				getChannelViewFile
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel ID"
//	@Param			ref			query	string	true	"media:// reference"
//	@Param			sha256		query	string	false	"Expected SHA-256: 64 lowercase hex characters"
//	@Produce		json
//	@Failure		default	{object}	basehttp.Response
//	@Produce		application/octet-stream
//	@Success		200	"File bytes"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/channel/{channelID}/file [get]
func (s *Service) handleChannelViewFile(c *gin.Context) {
	file, err := s.views.ChannelFile(c.Request.Context(), base.ChannelID(c.Param("channelID")), c.Query("ref"), c.Query("sha256"))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	defer file.Body.Close()
	kind := file.ContentType
	if kind == "" {
		kind = "application/octet-stream"
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Security-Policy", "sandbox; default-src 'none'")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", "attachment")
	c.Header("Content-Type", kind)
	if file.Size >= 0 {
		c.Header("Content-Length", strconv.FormatInt(file.Size, 10))
	}
	c.Status(http.StatusOK)
	if _, err := io.Copy(c.Writer, file.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// ChannelViewCallReq selects one declared Channel tool.
type ChannelViewCallReq struct {
	// Name is a tool declared by the Channel; standard protocol tools are rejected.
	Name string `json:"name" binding:"required"`
	// Args is the argument object; omission means {}.
	Args jsontext.Value `json:"args,omitzero" swaggertype:"object"`
}

// handleChannelViewCall runs one declared Channel tool for a Channel view.
//
//	@Summary		Call a Channel view tool
//	@Description	Requires read access for read-only tools and read-write access for other tools, checked on every request; there is no view session, so revoking the credential denies the next call. The Channel comes from the path, never from the message. Standard protocol tools (sessions, messages, sync, and files) return 403; use morning's own endpoints. Arguments are validated against the declaration and the tool runs once without automatic retries.
//	@ID				callChannelView
//	@Tags			Channel
//	@Param			channelID	path	string				true	"morning Channel ID"
//	@Param			body		body	ChannelViewCallReq	true	"Declared tool and arguments; at most 1 MiB"
//	@Accept			json
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChannelToolResultResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/channel/{channelID}/call [post]
func (s *Service) handleChannelViewCall(c *gin.Context) {
	var in ChannelViewCallReq
	if !readJSON(c, &in) {
		return
	}
	if channelclient.IsStandardTool(in.Name) {
		basehttp.Fail(c, errors.ErrPermissionDenied.New("Standard protocol tools are not available to Channel views."))
		return
	}
	resource, ok := s.toolResource(c, in.Name)
	if !ok {
		return
	}
	principal := auth.FromContext(c.Request.Context())
	request := model.ToolInvocation{ChannelID: resource.ID, Name: in.Name, Arguments: in.Args, CallerKind: principal.Kind, CallerID: principal.Subject}
	if principal.APIKeyID != "" {
		request.CallerKind, request.CallerID = "apikey", principal.APIKeyID
	}
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Now().Add(s.channels.ToolCallTimeout(resource.ID, in.Name) + 5*time.Second))
	result, err := s.channels.CallTool(c.Request.Context(), request, nil)
	_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err != nil {
		writeToolFailure(c, err, result)
		return
	}
	basehttp.Success(c, result)
}

// ViewStateResp is one stored value and its revision.
type ViewStateResp struct {
	Scope     string    `json:"scope" binding:"required"`
	Key       string    `json:"key" binding:"required"`
	Value     string    `json:"value" binding:"required"`
	Revision  int64     `json:"revision" binding:"required"`
	UpdatedAt time.Time `json:"updatedAt" binding:"required"`
}

// ViewStateListResp lists a scope ordered by key.
type ViewStateListResp struct {
	Items []ViewStateResp `json:"items" binding:"required"`
	// NextCursor is the key cursor to pass on the next page when more keys exist.
	NextCursor string `json:"nextCursor,omitempty"`
	// Truncated means more keys exist beyond the returned page.
	Truncated bool `json:"truncated"`
}

// ViewStatePatchOpReq describes one key operation inside a batch CAS KV patch.
type ViewStatePatchOpReq struct {
	// Op is "set" (default) or "delete".
	Op string `json:"op,omitempty" enums:"set,delete"`
	// Key is 1 to 256 bytes.
	Key string `json:"key" binding:"required"`
	// Value is UTF-8 text of at most 65536 bytes for "set" operations.
	Value string `json:"value,omitempty"`
	// ExpectedRevision 0 creates an absent key on set or deletes unconditionally on delete; n requires revision n.
	ExpectedRevision int64 `json:"expectedRevision" minimum:"0"`
}

// ViewStatePatchReq executes up to 200 independent CAS operations within one scope in a single transaction.
type ViewStatePatchReq struct {
	// Scope is "admin", "plugin:<name>[:shared|:u:<viewerKey>]" or "channel:<channelID>".
	Scope string `json:"scope" binding:"required"`
	// Ops is the ordered batch of 1 to 200 operations.
	Ops []ViewStatePatchOpReq `json:"ops" binding:"required"`
}

// ViewStatePatchItemResp reports the per-key result of a batch CAS KV patch.
type ViewStatePatchItemResp struct {
	Key      string         `json:"key" binding:"required"`
	OK       bool           `json:"ok" binding:"required"`
	Version  int64          `json:"version,omitempty"`
	Conflict bool           `json:"conflict,omitempty"`
	Current  *ViewStateResp `json:"current,omitempty"`
	Error    string         `json:"error,omitempty"`
}

// ViewStatePatchResp returns the ordered per-key outcomes of PATCH /api/v1/views/kv.
type ViewStatePatchResp struct {
	Items []ViewStatePatchItemResp `json:"items" binding:"required"`
}

// ViewStatePutReq writes one value unconditionally (when expectedRevision is omitted) or with compare-and-set.
type ViewStatePutReq struct {
	// Scope is "admin", "plugin:<name>" or "channel:<channelID>".
	Scope string `json:"scope" binding:"required"`
	// Key is 1 to 256 bytes.
	Key string `json:"key" binding:"required"`
	// Value is UTF-8 text of at most 65536 bytes.
	Value string `json:"value"`
	// ExpectedRevision omits CAS when nil (unconditional overwrite); 0 creates an absent key; n replaces revision n.
	ExpectedRevision *int64 `json:"expectedRevision,omitempty" minimum:"0"`
}

func viewStateResp(entry model.KVEntry) ViewStateResp {
	return ViewStateResp{Scope: entry.Scope, Key: entry.Key, Value: entry.Value, Revision: entry.Revision, UpdatedAt: entry.UpdatedAt}
}

// failViewState returns the current entry with a 409 so the client can merge and retry.
func failViewState(c *gin.Context, entry model.KVEntry, err error) {
	if errors.Is(err, errors.ErrConflict) && entry.Revision > 0 {
		basehttp.FailData(c, err, viewStateResp(entry))
		return
	}
	basehttp.Fail(c, err)
}

// handleGetViewState reads one key or lists a scope with optional prefix and cursor pagination.
//
//	@Summary		Get view state
//	@Description	Scopes "admin" and "plugin:<name>" require administration; "channel:<channelID>" requires read access to that Channel. Other scopes return 400. With key, return that entry (404 when absent); without key, list the scope ordered by key with optional prefix, limit (1..1000), and cursor pagination.
//	@ID				getViewState
//	@Tags			Channel
//	@Param			scope	query	string	true	"admin, plugin:<name>[:shared|:u:<viewerKey>] or channel:<channelID>"
//	@Param			key		query	string	false	"Key to read; omit to list the scope"
//	@Param			prefix	query	string	false	"Optional key prefix filter when listing"
//	@Param			limit	query	int		false	"Maximum number of entries to return (1..1000)"	minimum(1)	maximum(1000)
//	@Param			cursor	query	string	false	"Exclusive key cursor from a previous nextCursor"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ViewStateResp]
//	@Success		200		{object}	SuccessResp[ViewStateListResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/kv [get]
func (s *Service) handleGetViewState(c *gin.Context) {
	scope := c.Query("scope")
	if key, ok := c.GetQuery("key"); ok {
		entry, err := s.views.GetKV(c.Request.Context(), scope, key)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		basehttp.Success(c, viewStateResp(entry))
		return
	}
	var limit int
	if rawLimit, ok := c.GetQuery("limit"); ok && rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 || parsed > model.KVListLimit {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be an integer between 1 and 1000."))
			return
		}
		limit = parsed
	}
	result, err := s.views.ListKVPage(c.Request.Context(), scope, model.KVListOptions{
		Prefix: c.Query("prefix"),
		Limit:  limit,
		Cursor: c.Query("cursor"),
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := ViewStateListResp{
		Items:      make([]ViewStateResp, 0, len(result.Items)),
		NextCursor: result.NextCursor,
		Truncated:  result.Truncated,
	}
	for _, row := range result.Items {
		out.Items = append(out.Items, viewStateResp(row))
	}
	basehttp.Success(c, out)
}

// handlePatchViewState executes up to 200 independent CAS operations in one DB transaction.
//
//	@Summary		Batch update view state with per-key CAS
//	@Description	Executes 1 to 200 independent compare-and-set set/delete operations within a single scope in one database transaction. Individual key conflicts or missing keys fail only that item while allowing other keys in the batch to succeed. All succeeded changes coalesce into a single view.kv_changed event carrying keys[].
//	@ID				patchViewState
//	@Tags			Channel
//	@Param			body	body	ViewStatePatchReq	true	"Scope and ordered CAS operations"
//	@Accept			json
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ViewStatePatchResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/kv [patch]
func (s *Service) handlePatchViewState(c *gin.Context) {
	var in ViewStatePatchReq
	if !readJSONLimit(c, &in, 16<<20) {
		return
	}
	ops := make([]model.KVPatchOp, len(in.Ops))
	for i, item := range in.Ops {
		ops[i] = model.KVPatchOp{
			Op:               item.Op,
			Key:              item.Key,
			Value:            item.Value,
			ExpectedRevision: item.ExpectedRevision,
		}
	}
	results, err := s.views.PatchKV(c.Request.Context(), in.Scope, ops)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := ViewStatePatchResp{Items: make([]ViewStatePatchItemResp, len(results))}
	for i, r := range results {
		item := ViewStatePatchItemResp{
			Key:      r.Key,
			OK:       r.OK,
			Version:  r.Version,
			Conflict: r.Conflict,
			Error:    r.Error,
		}
		if r.Current != nil {
			cur := viewStateResp(*r.Current)
			item.Current = &cur
		}
		resp.Items[i] = item
	}
	basehttp.Success(c, resp)
}

// handlePutViewState writes one value unconditionally (when expectedRevision is omitted) or with compare-and-set.
//
//	@Summary		Update view state
//	@Description	Scopes "admin" and "plugin:<name>" require administration; "channel:<channelID>" requires read-write access to that Channel. Omitting expectedRevision unconditionally creates or overwrites the key; expectedRevision 0 creates the key only when absent (revision 1); n replaces only revision n and returns revision n+1. A failed condition returns 409 with the current entry in data when the key exists. Values are UTF-8 text of at most 65536 bytes; larger values return 400.
//	@ID				putViewState
//	@Tags			Channel
//	@Param			body	body	ViewStatePutReq	true	"Value and optional expected revision"
//	@Accept			json
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ViewStateResp]
//	@Failure		409		{object}	basehttp.Response	"Revision mismatch; data holds the current entry when the key exists"
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/kv [put]
func (s *Service) handlePutViewState(c *gin.Context) {
	var in ViewStatePutReq
	if !readJSONLimit(c, &in, 6*model.KVMaxValueBytes+4096) {
		return
	}
	var (
		entry model.KVEntry
		err   error
	)
	if in.ExpectedRevision == nil {
		entry, err = s.views.PutKVOverwrite(c.Request.Context(), in.Scope, in.Key, in.Value)
	} else {
		entry, err = s.views.PutKV(c.Request.Context(), in.Scope, in.Key, in.Value, *in.ExpectedRevision)
	}
	if err != nil {
		failViewState(c, entry, err)
		return
	}
	basehttp.Success(c, viewStateResp(entry))
}

// handleDeleteViewState removes one key.
//
//	@Summary		Delete view state
//	@Description	Uses the write authorization of PUT. With expectedRevision n > 0, delete only revision n and return 409 with the current entry otherwise. A missing key returns 404.
//	@ID				deleteViewState
//	@Tags			Channel
//	@Param			scope				query	string	true	"admin, plugin:<name> or channel:<channelID>"
//	@Param			key					query	string	true	"Key to delete"
//	@Param			expectedRevision	query	int		false	"Revision that must still be current"	minimum(0)
//	@Produce		json
//	@Success		200		{object}	basehttp.Response
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/views/kv [delete]
func (s *Service) handleDeleteViewState(c *gin.Context) {
	var expected int64
	if raw, ok := c.GetQuery("expectedRevision"); ok {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("expectedRevision must be a non-negative integer."))
			return
		}
		expected = value
	}
	entry, err := s.views.DeleteKV(c.Request.Context(), c.Query("scope"), c.Query("key"), expected)
	if err != nil {
		failViewState(c, entry, err)
		return
	}
	basehttp.Success(c, nil)
}
