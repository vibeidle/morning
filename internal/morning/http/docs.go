package http

import (
	"bytes"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/scalar"
	"github.com/vibeidle/morning/internal/morning/docs"
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
)

// initDocsRouter registers the embedded Scalar page, scripts, SKILL.md, and instance OpenAPI.
func (s *Service) initDocsRouter() {
	s.engine.GET("/docs", s.handleDocs)
	s.engine.HEAD("/docs", s.handleDocs)
	s.engine.GET("/docs/", s.handleDocs)
	s.engine.HEAD("/docs/", s.handleDocs)
	s.engine.GET("/docs/openapi.json", s.handleOpenAPI)
	s.engine.HEAD("/docs/openapi.json", s.handleOpenAPI)
	s.engine.GET("/SKILL.md", s.handleSkillMarkdown)
	s.engine.HEAD("/SKILL.md", s.handleSkillMarkdown)
	s.engine.StaticFileFS("/docs/scalar-init.js", "scalar-init.js", http.FS(docs.Assets()))
	for _, name := range []string{"scalar.js", "scalar-reference.js", "scalar.LICENSE"} {
		s.engine.StaticFileFS("/docs/"+name, name, http.FS(scalar.Assets()))
	}
}

// handleDocs displays embedded Scalar; public docs and assets do not grant API access.
func (s *Service) handleDocs(c *gin.Context) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Cache-Control", "no-cache")
	c.Header("Vary", "Accept-Language")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	page := docs.Page(c.GetHeader("Accept-Language"))
	http.ServeContent(c.Writer, c.Request, "index.html", time.Time{}, bytes.NewReader(page))
}

// handleOpenAPI returns the OpenAPI 3.1 document matching this service's Cookie configuration.
func (s *Service) handleOpenAPI(c *gin.Context) {
	c.Header("Content-Type", "application/json")
	c.Header("Cache-Control", "no-cache")
	http.ServeContent(c.Writer, c.Request, "openapi.json", time.Time{}, bytes.NewReader(s.openapi))
}

// handleSkillMarkdown serves the embedded official SKILL.md as plain Markdown without authentication.
func (s *Service) handleSkillMarkdown(c *gin.Context) {
	c.Header("Content-Type", "text/markdown; charset=utf-8")
	c.Header("Cache-Control", "no-cache")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	http.ServeContent(c.Writer, c.Request, "SKILL.md", time.Time{}, bytes.NewReader([]byte(morningmcp.SkillMarkdown())))
}
