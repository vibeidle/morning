package http

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	mcpAdminProbeWriteTimeout    = 35 * time.Second
	mcpAdminDiscoverWriteTimeout = 15 * time.Second
)

// MCPCreateInput carries validated fields for creating an MCP server through MCPService.
type MCPCreateInput struct {
	Slug           string
	Name           string
	Description    string
	URL            string
	Mode           string
	ToolModes      map[string]string
	Headers        map[string]string
	TimeoutSeconds int64
}

// MCPProbeInput carries fields for probing an unsaved or stored MCP server through MCPService.
type MCPProbeInput struct {
	ID             base.MCPServerID
	URL            *string
	Headers        *map[string]string
	TimeoutSeconds *int64
}

// MCPService provides administrator-only MCP server management, connectivity probing, syncing,
// resource previewing, and Magpie gateway discovery.
type MCPService interface {
	List(context.Context) ([]MCPServerResp, error)
	Get(context.Context, base.MCPServerID) (MCPServerDetailResp, error)
	Create(context.Context, MCPCreateInput, bool) (MCPServerDetailResp, error)
	Update(context.Context, base.MCPServerID, model.MCPServerChanges) (MCPServerDetailResp, error)
	Delete(context.Context, base.MCPServerID, bool) ([]model.MCPBindingReference, []model.MCPBindingReference, error)
	Probe(context.Context, MCPProbeInput) (mcpclient.ProbeResult, error)
	Sync(context.Context, base.MCPServerID) (MCPServerDetailResp, error)
	PreviewResource(context.Context, base.MCPServerID, string) (mcpclient.ResourcePreviewResult, error)
	DiscoverMagpie(context.Context, string, string) (mcpclient.MagpieDiscoverResult, error)
}

// SetMCP injects the MCP server management service before serving requests.
func (s *Service) SetMCP(v MCPService) { s.mcp = v }

func (s *Service) requireMCP(c *gin.Context) {
	if s.mcp == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("MCP service is unavailable."))
		return
	}
	c.Next()
}

func (s *Service) initMCPRouter(api *gin.RouterGroup) {
	r := api.Group("/mcp-servers", s.requireMCP)
	r.GET("", s.requestTimeout, s.handleListMCPServers)
	r.POST("", s.handleCreateMCPServer)
	r.POST("/probe", s.handleProbeMCPServer)
	r.POST("/discover-magpie", s.handleDiscoverMagpie)
	r.GET("/:id", s.requestTimeout, s.handleGetMCPServer)
	r.PUT("/:id", s.requestTimeout, s.handleUpdateMCPServer)
	r.DELETE("/:id", s.requestTimeout, s.handleDeleteMCPServer)
	r.POST("/:id/sync", s.handleSyncMCPServer)
	r.POST("/:id/resources/read", s.handleReadMCPResource)
}

func mcpPath(c *gin.Context) (base.MCPServerID, bool) {
	var uri MCPServerURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	id := base.MCPServerID(uri.ID)
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", false
	}
	return id, true
}

func extendWriteDeadline(c *gin.Context, d time.Duration) func() {
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Now().Add(d + 5*time.Second))
	return func() {
		_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
	}
}

// handleListMCPServers lists configured MCP servers.
//
//	@Summary		List MCP servers
//	@Description	Administrator only. List all configured external Streamable HTTP MCP servers with masked headers, capability counts, snapshot warnings, sync state, and reference counts.
//	@ID				listMCPServers
//	@Tags			Tool
//	@Produce		json
//	@Success		200		{object}	SuccessResp[MCPServersResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers [get]
func (s *Service) handleListMCPServers(c *gin.Context) {
	items, err := s.mcp.List(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if items == nil {
		items = []MCPServerResp{}
	}
	basehttp.Success(c, MCPServersResp{Items: items})
}

// handleCreateMCPServer creates a new MCP server.
//
//	@Summary		Create an MCP server
//	@Description	Administrator only. Create an external Streamable HTTP MCP server configuration and optionally trigger an immediate capability sync (sync defaults to true; sync failures do not roll back creation and are recorded in lastError).
//	@ID				createMCPServer
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			body	body		CreateMCPServerReq	true	"MCP server configuration"
//	@Success		201		{object}	SuccessResp[MCPServerDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		409		{object}	basehttp.Response	"Slug conflict"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers [post]
func (s *Service) handleCreateMCPServer(c *gin.Context) {
	var req CreateMCPServerReq
	if !readConfigJSON(c, &req) {
		return
	}
	syncNow := true
	if req.Sync != nil {
		syncNow = *req.Sync
	}
	if syncNow {
		reset := extendWriteDeadline(c, mcpAdminProbeWriteTimeout)
		defer reset()
	}
	detail, err := s.mcp.Create(c.Request.Context(), MCPCreateInput{
		Slug:           req.Slug,
		Name:           req.Name,
		Description:    req.Description,
		URL:            req.URL,
		Mode:           req.Mode,
		ToolModes:      req.ToolModes,
		Headers:        req.Headers,
		TimeoutSeconds: req.TimeoutSeconds,
	}, syncNow)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, http.StatusCreated, detail)
}

// handleProbeMCPServer tests connectivity against an unsaved or stored MCP server configuration without side effects.
//
//	@Summary		Probe an MCP server
//	@Description	Administrator only. Perform a stateless Streamable HTTP MCP handshake and capability discovery without mutating stored configurations or the connection pool. When id is provided, stored URL, headers, and timeout serve as defaults overlaid by any supplied fields; changing the URL rejects preserved masked headers.
//	@ID				probeMCPServer
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			body	body		ProbeMCPServerReq	true	"Probe parameters"
//	@Success		200		{object}	SuccessResp[ProbeMCPServerResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or masked header reuse on URL change"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Referenced MCP server not found"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers/probe [post]
func (s *Service) handleProbeMCPServer(c *gin.Context) {
	var req ProbeMCPServerReq
	if !readConfigJSON(c, &req) {
		return
	}
	var id base.MCPServerID
	if req.ID != "" {
		id = base.MCPServerID(req.ID)
		if err := id.Validate(); err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	reset := extendWriteDeadline(c, mcpAdminProbeWriteTimeout)
	defer reset()

	res, err := s.mcp.Probe(c.Request.Context(), MCPProbeInput{
		ID:             id,
		URL:            req.URL,
		Headers:        req.Headers,
		TimeoutSeconds: req.TimeoutSeconds,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, probeMCPServerResp(res))
}

// handleDiscoverMagpie probes a local or remote Magpie gateway for MCP endpoints.
//
//	@Summary		Discover Magpie MCP endpoints
//	@Description	Administrator only. Probe a local or remote Magpie gateway (/v1 and /v1/magpie/mcp) and return discovered standalone servers, OAuth-proxied servers, and the Magpie MCP Hub endpoint, annotating any URLs already registered in Morning. Unreachable or non-Magpie endpoints return 200 with found=false; 401 returns 200 with found=true and requiresKey=true.
//	@ID				discoverMagpieMCP
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			body	body		DiscoverMagpieReq	false	"Optional Magpie gateway base URL and API key"
//	@Success		200		{object}	SuccessResp[DiscoverMagpieResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers/discover-magpie [post]
func (s *Service) handleDiscoverMagpie(c *gin.Context) {
	var req DiscoverMagpieReq
	if c.Request.ContentLength > 0 || c.GetHeader("Content-Type") != "" {
		if !readConfigJSON(c, &req) {
			return
		}
	}
	reset := extendWriteDeadline(c, mcpAdminDiscoverWriteTimeout)
	defer reset()

	res, err := s.mcp.DiscoverMagpie(c.Request.Context(), req.BaseURL, req.APIKey)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, discoverMagpieResp(res))
}

// handleGetMCPServer gets the full detail view of an MCP server.
//
//	@Summary		Get an MCP server
//	@Description	Administrator only. Return one MCP server's configuration (with masked headers and raw toolModes), cached instructions, tools with effective/override modes, resources, resource templates, warnings, and referencing Bots and Automations.
//	@ID				getMCPServer
//	@Tags			Tool
//	@Produce		json
//	@Param			id		path		string	true	"MCP server TypeID (mcp_ prefix)"
//	@Success		200		{object}	SuccessResp[MCPServerDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid MCP server ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"MCP server not found"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers/{id} [get]
func (s *Service) handleGetMCPServer(c *gin.Context) {
	id, ok := mcpPath(c)
	if !ok {
		return
	}
	detail, err := s.mcp.Get(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, detail)
}

// handleUpdateMCPServer updates an MCP server partially.
//
//	@Summary		Update an MCP server
//	@Description	Administrator only. Update an MCP server configuration; omitted top-level fields are preserved and null is rejected. Slug is immutable. When headers is supplied, missing keys are removed and masked values preserve existing secrets unless url changed, in which case masked values are rejected with 400 and cached snapshots are cleared.
//	@ID				updateMCPServer
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"MCP server TypeID (mcp_ prefix)"
//	@Param			body	body		UpdateMCPServerReq	true	"Partial MCP server configuration"
//	@Success		200		{object}	SuccessResp[MCPServerDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or masked header reuse on URL change"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"MCP server not found"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers/{id} [put]
func (s *Service) handleUpdateMCPServer(c *gin.Context) {
	id, ok := mcpPath(c)
	if !ok {
		return
	}
	var req UpdateMCPServerReq
	if !readConfigJSON(c, &req) {
		return
	}
	detail, err := s.mcp.Update(c.Request.Context(), id, model.MCPServerChanges{
		Name:           req.Name,
		Description:    req.Description,
		URL:            req.URL,
		Mode:           req.Mode,
		ToolModes:      req.ToolModes,
		Headers:        req.Headers,
		TimeoutSeconds: req.TimeoutSeconds,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, detail)
}

// handleDeleteMCPServer deletes an MCP server.
//
//	@Summary		Delete an MCP server
//	@Description	Administrator only. Delete an MCP server and close any pooled session. When Bots or Automations still reference the server and force is not true, returns 409 Conflict with detailed Bot and Automation reference lists; force=true atomically strips bindings and deletes the server.
//	@ID				deleteMCPServer
//	@Tags			Tool
//	@Produce		json
//	@Param			id		path		string	true	"MCP server TypeID (mcp_ prefix)"
//	@Param			force	query		bool	false	"Atomically remove referencing Bot and Automation bindings before deleting"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response							"Invalid input"
//	@Failure		401		{object}	basehttp.Response							"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response							"Administrator access required"
//	@Failure		404		{object}	basehttp.Response							"MCP server not found"
//	@Failure		409		{object}	FailureResp[MCPServerDeleteConflictResp]	"MCP server is still referenced by Bots or Automations"
//	@Failure		503		{object}	basehttp.Response							"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response							"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers/{id} [delete]
func (s *Service) handleDeleteMCPServer(c *gin.Context) {
	id, ok := mcpPath(c)
	if !ok {
		return
	}
	forceOpt, ok := queryBool(c, "force")
	if !ok {
		return
	}
	force := forceOpt != nil && *forceOpt
	bots, automations, err := s.mcp.Delete(c.Request.Context(), id, force)
	if err != nil {
		if errors.Is(err, errors.ErrConflict) && (len(bots) > 0 || len(automations) > 0) {
			botIDs := make([]string, 0, len(bots))
			for _, b := range bots {
				botIDs = append(botIDs, b.ID)
			}
			automationIDs := make([]string, 0, len(automations))
			for _, a := range automations {
				automationIDs = append(automationIDs, a.ID)
			}
			basehttp.FailData(c, err, MCPServerDeleteConflictResp{
				BotIDs:        botIDs,
				AutomationIDs: automationIDs,
				Bots:          mcpBindingReferenceResps(bots),
				Automations:   mcpBindingReferenceResps(automations),
			})
			return
		}
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleSyncMCPServer refreshes an MCP server's cached capability snapshot.
//
//	@Summary		Sync an MCP server snapshot
//	@Description	Administrator only. Probe the MCP server and conditionally commit the refreshed snapshot if configVersion has not changed; on failure, preserve the existing cached snapshot and record the redacted error in lastError.
//	@ID				syncMCPServer
//	@Tags			Tool
//	@Produce		json
//	@Param			id		path		string	true	"MCP server TypeID (mcp_ prefix)"
//	@Success		200		{object}	SuccessResp[MCPServerDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid MCP server ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"MCP server not found"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers/{id}/sync [post]
func (s *Service) handleSyncMCPServer(c *gin.Context) {
	id, ok := mcpPath(c)
	if !ok {
		return
	}
	reset := extendWriteDeadline(c, mcpAdminProbeWriteTimeout)
	defer reset()

	detail, err := s.mcp.Sync(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, detail)
}

// handleReadMCPResource reads a bounded preview of one MCP resource or expanded resource template URI.
//
//	@Summary		Read an MCP resource preview
//	@Description	Administrator only. Read a single resource URI from an enabled MCP server for detail-page preview. Rejects ui:// URIs with 400 and disabled servers with 409. Text content across items is UTF-8 head-truncated to 200 KiB total; binary blobs return sizeBytes without raw base64.
//	@ID				readMCPResource
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"MCP server TypeID (mcp_ prefix)"
//	@Param			body	body		ReadMCPResourceReq	true	"Resource URI to read"
//	@Success		200		{object}	SuccessResp[ReadMCPResourceResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid MCP server ID, missing URI, or ui:// URI rejected"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"MCP server or resource not found"
//	@Failure		409		{object}	basehttp.Response	"MCP server is disabled"
//	@Failure		503		{object}	basehttp.Response	"MCP service unavailable or upstream unreachable"
//	@Failure		default	{object}	basehttp.Response	"Storage or upstream error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/mcp-servers/{id}/resources/read [post]
func (s *Service) handleReadMCPResource(c *gin.Context) {
	id, ok := mcpPath(c)
	if !ok {
		return
	}
	var req ReadMCPResourceReq
	if !readConfigJSON(c, &req) {
		return
	}
	reset := extendWriteDeadline(c, mcpCallWriteTimeout)
	defer reset()

	res, err := s.mcp.PreviewResource(c.Request.Context(), id, req.URI)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, readMCPResourceResp(res))
}
