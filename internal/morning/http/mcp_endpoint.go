package http

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
	"github.com/vibeidle/morning/pkg/xlog"
)

type mcpMessageResource struct {
	MessageResp
	URI        string `json:"uri"`
	FromBackup bool   `json:"fromBackup,omitempty"`
}

// MCPSkillResp carries Morning's embedded official SKILL.md content for external agents.
type MCPSkillResp struct {
	// Content is the verbatim SKILL.md markdown text.
	Content string `json:"content" binding:"required"`
}

// handleGetMCPSkill returns Morning's embedded official SKILL.md guide for administrators.
//
//	@Summary		Get built-in MCP skill guide
//	@Description	Administrator only. Returns the verbatim embedded SKILL.md content matching morning skill print.
//	@ID				getMCPSkill
//	@Tags			Tool
//	@Produce		json
//	@Success		200		{object}	SuccessResp[MCPSkillResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/mcp/skill [get]
func (s *Service) handleGetMCPSkill(c *gin.Context) {
	basehttp.Success(c, MCPSkillResp{Content: morningmcp.SkillMarkdown()})
}

type minimalMCPCatalog struct {
	CatalogService
}

func (minimalMCPCatalog) BuiltinDefinitions() []agenttool.ToolDefinition { return nil }
func (minimalMCPCatalog) NormalizeBuiltinName(name string) string        { return name }
func (minimalMCPCatalog) BuiltinAlias(string) (string, bool)             { return "", false }

func (s *Service) initMCPEndpointRouter() {
	s.engine.POST("/mcp", s.requireMCPAdminBearer, s.handleMCPFull)
	s.engine.POST("/mcp/compact", s.requireMCPAdminBearer, s.handleMCPCompact)
}

func (s *Service) requireMCPAdminBearer(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if _, hasOrigin := c.Request.Header["Origin"]; hasOrigin {
		basehttp.Fail(c, errors.ErrPermissionDenied.New("Browser cross-origin requests are not permitted on MCP endpoints."))
		return
	}
	if sites, hasSite := c.Request.Header["Sec-Fetch-Site"]; hasSite && (len(sites) != 1 || sites[0] != "none") {
		basehttp.Fail(c, errors.ErrPermissionDenied.New("Browser cross-site requests are not permitted on MCP endpoints."))
		return
	}
	token, ok := auth.ParseBearer(c.Request.Header.Values("Authorization"), false)
	if !ok {
		c.Header("WWW-Authenticate", `Bearer realm="morning"`)
		basehttp.Fail(c, errors.ErrUnauthenticated)
		return
	}
	if s.auth == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("The credential verifier is not configured."))
		return
	}
	principal, err := s.auth.VerifyBearer(c.Request.Context(), token)
	if err != nil {
		report := errors.Describe(err)
		if report.Kind == errors.Unauthenticated {
			c.Header("WWW-Authenticate", `Bearer realm="morning"`)
		}
		if report.Kind != errors.Unauthenticated && report.Kind != errors.PermissionDenied {
			if report.Kind == errors.Canceled {
				xlog.WithError(zerolog.Ctx(c.Request.Context()).Debug(), err).Msg("MCP authentication canceled by client")
			} else {
				xlog.WithError(zerolog.Ctx(c.Request.Context()).Error(), err).Msg("MCP authentication failed")
			}
		}
		basehttp.Fail(c, err)
		return
	}
	if principal == nil {
		c.Header("WWW-Authenticate", `Bearer realm="morning"`)
		basehttp.Fail(c, errors.ErrUnauthenticated)
		return
	}
	if !principal.IsAdmin() {
		basehttp.Fail(c, model.ErrAuthAdminRequired.Wrap(errors.ErrPermissionDenied, ""))
		return
	}
	ctx := auth.WithPrincipal(c.Request.Context(), principal)
	ctx = morningtool.WithAccess(ctx, morningtool.Access{
		Subject:            principal.Subject,
		Management:         true,
		ExecutionID:        principal.Subject,
		ExcludeExternalMCP: true,
	})
	ctx = model.WithToolCaller(ctx, "mcp", principal.Subject)
	c.Request = c.Request.WithContext(ctx)
	c.Next()
}

func (s *Service) handleMCPFull(c *gin.Context) {
	if s.catalog == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Tool catalog is unavailable"))
		return
	}
	s.mcpFullOnce.Do(func() {
		server := s.buildMCPServer(morningmcp.ModeFull)
		s.mcpFullHandler = morningmcp.NewHTTPHandler(func(*http.Request) *sdkmcp.Server { return server })
	})
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Time{})
	s.mcpFullHandler.ServeHTTP(c.Writer, c.Request)
}

func (s *Service) handleMCPCompact(c *gin.Context) {
	if s.catalog == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Tool catalog is unavailable"))
		return
	}
	s.mcpCompactOnce.Do(func() {
		server := s.buildMCPServer(morningmcp.ModeCompact)
		s.mcpCompactHandler = morningmcp.NewHTTPHandler(func(*http.Request) *sdkmcp.Server { return server })
	})
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Time{})
	s.mcpCompactHandler.ServeHTTP(c.Writer, c.Request)
}

func (s *Service) buildMCPServer(mode morningmcp.Mode) *sdkmcp.Server {
	catalog, ok := s.catalog.(morningmcp.Catalog)
	if !ok {
		catalog = minimalMCPCatalog{s.catalog}
	}
	var logger *zerolog.Logger
	if s.logs != nil {
		logger = &s.logs.Service
	}
	return morningmcp.NewServer(morningmcp.Config{
		Mode:    mode,
		Version: version.Current(),
		Catalog: catalog,
		Logger:  logger,
		Messages: func(ctx context.Context, channelID base.ChannelID, sessionID, messageID string) (any, error) {
			if s.channels == nil {
				return nil, errors.ErrUnavailable.New("Channel service is unavailable.")
			}
			msg, err := s.channels.GetMessage(ctx, channelID, sessionID, messageID)
			if err != nil {
				return nil, err
			}
			resp, err := NewMessageResp(msg)
			if err != nil {
				return nil, err
			}
			return mcpMessageResource{
				MessageResp: resp,
				URI:         morningmcp.FormatMessageURI(string(channelID), msg.SessionID, msg.ID),
				FromBackup:  msg.FromBackup,
			}, nil
		},
	})
}
